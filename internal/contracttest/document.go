package contracttest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// read returns one of the files that make up the contract.
func read(name string) ([]byte, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return nil, errors.New("cannot tell where the repository is")
	}
	return os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "spec", filepath.FromSlash(name)))
}

// document is the contract, with its schemas compiled when they are needed first.
type document struct {
	root map[string]any // of the HTTP contract

	mu       sync.Mutex
	compiler *jsonschema.Compiler
	schemas  map[string]*jsonschema.Schema
}

// node is an object of the document, or nothing if value is nil.
type node struct {
	value   map[string]any
	pointer string
}

// The two files of the contract. The second one refers to schemas of the first.
const (
	httpContract      = "openapi/polaris.v1.yaml"
	streamingContract = "asyncapi/polaris.v1.yaml"

	baseURL = "https://contract.example/"
)

var load = sync.OnceValues(func() (*document, error) {
	text, err := read(httpContract)
	if err != nil {
		return nil, err
	}
	contract, err := parse(text)
	if err != nil {
		return nil, err
	}
	if text, err = read(streamingContract); err != nil {
		return nil, err
	}
	_, err = contract.add(streamingContract, text)
	return contract, err
})

func parse(text []byte) (*document, error) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	d := &document{compiler: compiler, schemas: map[string]*jsonschema.Schema{}}
	var err error
	d.root, err = d.add(httpContract, text)
	return d, err
}

// add makes the schemas of a file known.
func (d *document) add(name string, text []byte) (map[string]any, error) {
	var content any
	if err := yaml.Unmarshal(text, &content); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return nil, err
	}
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(string(encoded)))
	if err != nil {
		return nil, err
	}
	root, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("the contract is not an object")
	}
	return root, d.compiler.AddResource(baseURL+name, value)
}

// get descends from n. It follows the references that it meets.
func (d *document) get(n node, keys ...string) node {
	for _, key := range keys {
		child, ok := n.value[key].(map[string]any)
		if !ok {
			return node{}
		}
		n = d.follow(node{child, n.pointer + "/" + escape(key)})
	}
	return n
}

func (d *document) follow(n node) node {
	for range 32 {
		reference, ok := n.value["$ref"].(string)
		if !ok {
			return n
		}
		target := node{d.root, ""}
		for key := range strings.SplitSeq(strings.TrimPrefix(reference, "#/"), "/") {
			child, _ := target.value[unescape(key)].(map[string]any)
			target = node{child, target.pointer + "/" + key}
		}
		n = target
	}
	return node{}
}

// check validates a value against the schema that stands at a pointer.
func (d *document) check(pointer string, value any) error {
	return d.checkIn(httpContract, pointer, value)
}

func (d *document) checkIn(name, pointer string, value any) error {
	place := name + "#" + pointer
	d.mu.Lock()
	schema, ok := d.schemas[place]
	if !ok {
		var err error
		if schema, err = d.compiler.Compile(baseURL + place); err != nil {
			d.mu.Unlock()
			return fmt.Errorf("the schema at %s: %w", place, err)
		}
		d.schemas[place] = schema
	}
	d.mu.Unlock()
	if err := schema.Validate(value); err != nil {
		_, details, _ := strings.Cut(err.Error(), "\n") // The first line only names the schema.
		return errors.New(details)
	}
	return nil
}

// operation finds what the contract says about a request. Of several paths that fit, the one
// with the most fixed segments counts, as in the router.
func (d *document) operation(method, path string) (operation, item node) {
	segments, best := strings.Split(path, "/"), -1
	paths := d.get(node{d.root, ""}, "paths")
	for template := range paths.value {
		fixed := fits(strings.Split(template, "/"), segments)
		if fixed <= best {
			continue
		}
		candidate := d.get(paths, template)
		if found := d.get(candidate, strings.ToLower(method)); found.value != nil {
			operation, item, best = found, candidate, fixed
		}
	}
	return operation, item
}

// fits returns how many segments of the template are fixed, or -1 if the path does not fit. The
// parameter {path} at the end takes the whole rest.
func fits(template, path []string) int {
	fixed := 0
	for i, segment := range template {
		switch {
		case i < len(path) && segment == "{path}" && i == len(template)-1:
			return fixed
		case i >= len(path):
			return -1
		case strings.HasPrefix(segment, "{"):
			if path[i] == "" {
				return -1
			}
		case segment != path[i]:
			return -1
		default:
			fixed++
		}
	}
	if len(path) != len(template) {
		return -1
	}
	return fixed
}

// parameters returns the parameters of an operation that stand in the given place.
func (d *document) parameters(operation, item node, place string) map[string]node {
	found := map[string]node{}
	for _, owner := range []node{item, operation} {
		list, _ := owner.value["parameters"].([]any)
		for index, element := range list {
			value, _ := element.(map[string]any)
			parameter := d.follow(node{value, owner.pointer + "/parameters/" + strconv.Itoa(index)})
			if name, _ := parameter.value["name"].(string); parameter.value["in"] == place {
				found[name] = parameter
			}
		}
	}
	return found
}

// typed returns the JSON value that a text of a form or of a query stands for.
func (d *document) typed(schema node, text string) any {
	types, _ := schema.value["type"].(string)
	if slices.Contains([]string{"integer", "number", "boolean"}, types) {
		if value, err := jsonschema.UnmarshalJSON(strings.NewReader(text)); err == nil {
			return value
		}
	}
	return text
}

func escape(key string) string {
	return strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
}

func unescape(key string) string {
	return strings.NewReplacer("~1", "/", "~0", "~").Replace(key)
}
