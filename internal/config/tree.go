package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	maxExpandedConfigBytes = 8 << 20
	// maxConfigValues and maxConfigNesting stop documents in which aliases
	// multiply or an anchor contains itself.
	maxConfigValues  = 1_000_000
	maxConfigNesting = 64
)

type nodeKind string

const (
	scalarNode nodeKind = "single value"
	listNode   nodeKind = "list"
	mapNode    nodeKind = "map"
)

// node is a value of a configuration document after aliases are resolved and
// ${NAME} references are expanded. A node is not changed once it is part of a
// document, so documents can share nodes.
type node struct {
	at   position
	kind nodeKind
	// tag is the YAML type of a scalar, such as !!int. It is empty for the value
	// of a POLARIS_* variable, which has no type of its own.
	tag  string
	text string
	// written is the scalar as it appears in the file. Errors show this text and
	// never the expanded one, which may be a secret.
	written string
	items   []*node
	fields  map[string]*node
}

// merge lays overlay over base. Maps are merged key by key; any other value
// replaces the one below it.
//
// A map and a different kind of value cannot be combined. Letting either one
// win would drop the other file's settings, authentication among them, because
// of a typing mistake, so this is always an error.
func merge(report *report, path string, base, overlay *node) *node {
	if base.kind != mapNode && overlay.kind != mapNode {
		return overlay
	}
	if base.kind != overlay.kind {
		report.fail(path, overlay.at, "is a %s here but a %s in %s", overlay.kind, base.kind, base.at)
		if base.kind == mapNode {
			return base
		}
		return overlay
	}
	merged := &node{at: overlay.at, kind: mapNode, fields: make(map[string]*node, len(base.fields)+len(overlay.fields))}
	maps.Copy(merged.fields, base.fields)
	for key, value := range overlay.fields {
		if below, ok := base.fields[key]; ok {
			value = merge(report, join(path, key), below, value)
		}
		merged.fields[key] = value
	}
	return merged
}

// parser turns the YAML of one file into a node.
type parser struct {
	file   string
	report *report
	values int
	bytes  int
	err    error
}

// parse reads one YAML document. It reports mistakes in single settings and
// leaves those settings out. The error is set when nothing can be read.
func (p *parser) parse(data []byte) (*node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document, second yaml.Node
	switch err := decoder.Decode(&document); {
	case errors.Is(err, io.EOF):
		return &node{at: position{file: p.file}, kind: mapNode, fields: map[string]*node{}}, nil
	case err != nil:
		return nil, syntaxError(p.file, err)
	}
	switch err := decoder.Decode(&second); {
	case errors.Is(err, io.EOF):
	case err != nil:
		return nil, syntaxError(p.file, err)
	default:
		return nil, fmt.Errorf("%s: starts a second YAML document; a configuration file holds one", position{p.file, second.Line})
	}
	content := document.Content[0]
	if content.Kind != yaml.MappingNode || content.ShortTag() != "!!map" {
		return nil, fmt.Errorf("%s: a configuration file must be a map of settings", position{p.file, content.Line})
	}
	root := p.convert("", content, 0)
	if p.err != nil {
		return nil, p.err
	}
	// The file as a whole has no line.
	root.at.line = 0
	return root, nil
}

var yamlErrorLine = regexp.MustCompile(`^yaml: (?:line (\d+): )?`)

// syntaxError rewrites an error of the YAML library as file:line: text.
func syntaxError(file string, err error) error {
	at := position{file: file}
	text := err.Error()
	if match := yamlErrorLine.FindStringSubmatch(text); match != nil {
		at.line, _ = strconv.Atoi(match[1])
		text = strings.TrimPrefix(text, match[0])
	}
	if strings.HasPrefix(text, "unknown anchor ") {
		// The name can be a secret that begins with an asterisk.
		text = "a text that begins with * has to stand in quotes, unless it names an anchor of the file"
	}
	return fmt.Errorf("%s: invalid YAML: %s", at, text)
}

// convert returns the node for a YAML value, or nil for a value that cannot be
// used, which is then in the report.
func (p *parser) convert(path string, source *yaml.Node, depth int) *node {
	at := position{p.file, source.Line}
	if p.values++; p.values > maxConfigValues {
		p.fail(fmt.Errorf("config %s exceeds %d values", p.file, maxConfigValues))
	}
	if depth > maxConfigNesting {
		p.fail(fmt.Errorf("%s: values are nested more than %d levels deep; an anchor may contain itself", at, maxConfigNesting))
	}
	if p.err != nil {
		return nil
	}
	if tag := source.ShortTag(); !isCoreTag(tag) {
		p.report.fail(path, at, "uses the YAML tag %s, which is not supported", tag)
		return nil
	}
	switch source.Kind {
	case yaml.AliasNode:
		target := p.convert(path, source.Alias, depth+1)
		if target != nil {
			target.at = at
		}
		return target
	case yaml.MappingNode:
		return p.convertMap(path, source, depth)
	case yaml.SequenceNode:
		list := &node{at: at, kind: listNode, items: make([]*node, 0, len(source.Content))}
		for index, element := range source.Content {
			converted := p.convert(item(path, index), element, depth+1)
			if converted == nil {
				// Keep the place so that later items keep their index.
				converted = &node{at: position{p.file, element.Line}, kind: scalarNode, tag: "!!str"}
			}
			list.items = append(list.items, converted)
		}
		return list
	default:
		if source.ShortTag() == "!!null" {
			p.report.fail(path, at, "has no value; set one or remove the key")
			return nil
		}
		return p.scalar(path, at, source)
	}
}

// fail stops the conversion.
func (p *parser) fail(err error) {
	if p.err == nil {
		p.err = err
	}
}

func (p *parser) convertMap(path string, source *yaml.Node, depth int) *node {
	result := &node{at: position{p.file, source.Line}, kind: mapNode, fields: make(map[string]*node, len(source.Content)/2)}
	var inherited []*node
	written := make(map[string]position, len(source.Content)/2)
	for index := 0; index+1 < len(source.Content); index += 2 {
		name, value := source.Content[index], source.Content[index+1]
		at := position{p.file, name.Line}
		key := p.convertKey(path, name)
		if key == nil {
			continue
		}
		if first, exists := written[key.text]; exists {
			p.report.fail(join(path, key.written), at, "is already set in line %d", first.line)
			continue
		}
		written[key.text] = at
		if key.tag == "!!merge" {
			inherited = p.convertInherited(path, value, depth)
			continue
		}
		if name, _, joined := strings.Cut(key.text, ":"); joined && value.ShortTag() == "!!null" {
			p.report.fail(join(path, name), at, "has no value; a space must follow the colon")
			continue
		}
		field := p.convert(join(path, key.text), value, depth+1)
		if field == nil {
			continue
		}
		field.at = at
		result.fields[key.text] = field
	}
	// Keys of this map win over the maps it inherits with <<, and an earlier
	// inherited map wins over a later one.
	for _, base := range inherited {
		for key, field := range base.fields {
			if _, exists := written[key]; exists {
				continue
			}
			written[key] = field.at
			result.fields[key] = field
		}
	}
	return result
}

// convertInherited reads the value of the YAML merge key <<: a map or a list of
// maps.
func (p *parser) convertInherited(path string, source *yaml.Node, depth int) []*node {
	path = join(path, "<<")
	value := p.convert(path, source, depth+1)
	if value == nil {
		return nil
	}
	if value.kind == mapNode {
		return []*node{value}
	}
	notMap := func(n *node) bool { return n.kind != mapNode }
	if value.kind == scalarNode || slices.ContainsFunc(value.items, notMap) {
		p.report.fail(path, value.at, "must refer to a map or a list of maps")
		return nil
	}
	return value.items
}

func (p *parser) convertKey(path string, source *yaml.Node) *node {
	at := position{p.file, source.Line}
	if source.Kind == yaml.AliasNode {
		source = source.Alias
	}
	if tag := source.ShortTag(); source.Kind != yaml.ScalarNode || tag == "!!null" || !isCoreTag(tag) {
		p.report.add(path, at, "has a key that is not text")
		return nil
	}
	return p.scalar(path, at, source)
}

// isCoreTag reports whether a value has one of the types that YAML finds without
// an explicit tag.
func isCoreTag(tag string) bool {
	switch tag {
	case "!!map", "!!seq", "!!str", "!!int", "!!float", "!!bool", "!!null", "!!timestamp", "!!merge":
		return true
	default:
		return false
	}
}

// scalar expands the ${NAME} references of a text and removes the white space around
// it, which quoted texts and variables can have. The type was decided before, so the
// value of a variable cannot change the structure of the document.
func (p *parser) scalar(path string, at position, source *yaml.Node) *node {
	result := &node{at: at, kind: scalarNode, tag: source.ShortTag(), text: source.Value, written: source.Value}
	if result.tag == "!!str" {
		result.text = expandReferences(source.Value, func(name string) { p.report.missingVariable(name, path, at) })
		if hasUnknownReference(source.Value) {
			p.report.place(path, at)
			p.report.warn(path, "contains ${ but only ${NAME} with capital letters, digits, and _ is replaced; the text is used as it is")
		}
	}
	result.text = strings.TrimSpace(result.text)
	if p.bytes += len(result.text); p.bytes > maxExpandedConfigBytes {
		p.fail(fmt.Errorf("expanded config %s exceeds %d bytes", p.file, maxExpandedConfigBytes))
	}
	return result
}

var variableReference = regexp.MustCompile(`\$\{([A-Z0-9_]+)\}`)

// expandReferences replaces ${NAME} with the value of the environment variable.
// A variable that is not set becomes an empty text and is passed to missing.
func expandReferences(text string, missing func(name string)) string {
	return variableReference.ReplaceAllStringFunc(text, func(reference string) string {
		name := reference[len("${") : len(reference)-len("}")]
		value, ok := os.LookupEnv(name)
		if !ok {
			missing(name)
		}
		return value
	})
}

// hasUnknownReference finds forms such as ${name} and ${NAME:-default}, which
// other tools expand and this loader does not.
func hasUnknownReference(text string) bool {
	return strings.Contains(variableReference.ReplaceAllString(text, ""), "${")
}
