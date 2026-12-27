package config

import (
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

// A rule is a change to a valid configuration, and all problems that the loader has to
// report then.
type rule struct {
	// at is the place of the change, such as runtime.server.port. With a + at its end, the
	// keys of value are added to the section there; those that are null are removed.
	at string
	// value is the new value, as YAML. Without one, the setting is removed.
	value string
	// problems holds the beginning of each problem, separated by " & ". A problem of
	// another setting begins with its name.
	problems string
}

// checkRules compares the loader with rules, and the rules with the JSON Schema. The
// schema cannot state the rules in beyond.
func checkRules(t *testing.T, document string, stated, beyond []rule) {
	t.Helper()
	t.Parallel()
	schema := compileSchema(t)
	if problems, inSchema := judge(t, schema, document, rule{at: "+", value: "{}"}); len(problems) > 0 || inSchema != nil {
		t.Fatalf("the document itself has problems: %q\n%v", problems, inSchema)
	}
	check := func(rule rule, isStated bool) {
		problems, inSchema := judge(t, schema, document, rule)
		if !rule.matches(problems) {
			t.Errorf("%s: %s\nproblems: %s\nwant:     %s", rule.at, rule.value, strings.Join(problems, " & "), rule.problems)
		}
		if refused := inSchema != nil; refused != (isStated && rule.problems != "") {
			t.Errorf("%s: %s\nwant:   %s\nschema: %v", rule.at, rule.value, rule.problems, inSchema)
		}
	}
	for _, rule := range stated {
		check(rule, true)
	}
	for _, rule := range beyond {
		check(rule, false)
	}
}

// judge returns what the loader and the schema say about a document with a change.
func judge(t *testing.T, schema *jsonschema.Schema, document string, rule rule) (problems []string, inSchema error) {
	t.Helper()
	tree := changed(t, document, rule)
	encoded, err := yaml.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	_, _, found := loadText(t, string(encoded))
	return rule.found(found), schema.Validate(asJSON(t, tree))
}

// The loader takes an empty value for a setting that is missing, because an environment
// variable that is not set leaves one, and it reads names in upper case. Whoever writes
// that into a file is told by the schema.
func TestTheSchemaIsStricterThanTheLoader(t *testing.T) {
	schema := compileSchema(t)
	for _, rule := range []rule{
		{at: "runtime.security.token_signing", value: `{active_key_id: "", keys: {}}`},
		{at: "runtime.cache.rate_limit.fail_mode", value: `""`},
		{at: "runtime.cache.rate_limit", value: `{enabled: false, default: ""}`},
		{at: "runtime.observability.metrics.listen_address", value: `""`},
		{at: "runtime.observability.logging.level", value: `""`},
		{at: "runtime.observability.logging.level", value: "INFO"},
		{at: "runtime.files.storage+", value: `{blob_store: none, deployment_id: "", retained_authorities: null}`},
		{at: "runtime.files.storage+", value: `{blob_store: "", deployment_id: "", retained_authorities: null}`},
		{at: "runtime.files.ssrf.allowed_schemes", value: "[HTTPS]"},
		{at: "routing.policies.0.match.model", value: `""`},
		{at: "routing.policies.0.match.modality", value: `""`},
		{at: "routing.policies.0.strategy", value: `""`},
		{at: "providers.openai.deployment_id", value: `""`},
	} {
		problems, inSchema := judge(t, schema, completeEvaluation, rule)
		if len(problems) > 0 || inSchema == nil {
			t.Errorf("%s: %s\nproblems: %q\nschema:   %v", rule.at, rule.value, problems, inSchema)
		}
	}
}

func (r rule) matches(problems []string) bool {
	var want []string
	if r.problems != "" {
		want = strings.Split(r.problems, " & ")
	}
	if len(problems) != len(want) {
		return false
	}
	for index, problem := range problems {
		if !strings.HasPrefix(problem, want[index]) {
			return false
		}
	}
	return true
}

var (
	problemPlace = regexp.MustCompile(`^polaris\.yaml:\d+: `)
	listIndex    = regexp.MustCompile(`\[(\d+)\]`)
)

// found lists the problems like the rules do.
func (r rule) found(problems string) []string {
	var found []string
	place := strings.TrimSuffix(strings.TrimSuffix(r.at, "+"), ".")
	for line := range strings.Lines(problems) {
		if strings.HasPrefix(line, "the configuration has ") {
			continue
		}
		problem := problemPlace.ReplaceAllString(strings.TrimSpace(line), "")
		path, text, _ := strings.Cut(problem, " ")
		if path = listIndex.ReplaceAllString(path, ".$1"); path != place {
			text = path + " " + text
		}
		found = append(found, text)
	}
	return found
}

func changed(t *testing.T, document string, rule rule) any {
	t.Helper()
	soon := time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	read := func(text string) any {
		var value any
		if err := yaml.Unmarshal([]byte(strings.ReplaceAll(text, "SOON", soon)), &value); err != nil {
			t.Fatalf("%v in %s", err, text)
		}
		return value
	}
	tree, value := read(document), read(rule.value)
	place, merge := strings.CutSuffix(rule.at, "+")
	keys := strings.FieldsFunc(place, func(char rune) bool { return char == '.' })
	parent := tree
	for index, key := range keys {
		last := index == len(keys)-1 && !merge
		switch container := parent.(type) {
		case map[string]any:
			switch {
			case last && rule.value == "":
				delete(container, key)
			case last:
				container[key] = value
			default:
				parent = container[key]
			}
		case []any:
			position, err := strconv.Atoi(key)
			if err != nil || position >= len(container) {
				t.Fatalf("no %s in the document", rule.at)
			}
			if last {
				container[position] = value
			} else {
				parent = container[position]
			}
		default:
			t.Fatalf("no %s in the document", rule.at)
		}
	}
	if merge {
		section := parent.(map[string]any)
		maps.Copy(section, value.(map[string]any))
		maps.DeleteFunc(section, func(_ string, setting any) bool { return setting == nil })
	}
	return tree
}

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	file, err := os.Open("../../schema/polaris.config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	document, err := jsonschema.UnmarshalJSON(file)
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("schema.json", document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// asJSON turns a YAML tree into one that the schema can be applied to.
func asJSON(t *testing.T, tree any) any {
	t.Helper()
	encoded, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(string(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	return value
}
