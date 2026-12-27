package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/JiaCheng2004/Polaris/internal/provider/catalog"
	"github.com/JiaCheng2004/Polaris/internal/wildcard"
)

// schemaNode is a JSON Schema, or a part of one.
type schemaNode = map[string]any

func readSchema(t testing.TB) schemaNode {
	t.Helper()
	data, err := os.ReadFile("../../schema/polaris.config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema schemaNode
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	return schema
}

// The JSON Schema describes the same files as the types of this package. The
// test fails when a setting is missing from one side or has another type there,
// when it lacks a description, and when its documented default is wrong.
func TestJSONSchemaMatchesTheSettings(t *testing.T) {
	schema := readSchema(t)
	comparison := schemaComparison{t: t, definitions: schema["$defs"].(schemaNode), documented: true}
	comparison.value("", schema, reflect.ValueOf(document{Config: Default()}))
	if comparison.settings < 200 {
		t.Errorf("only %d settings were compared", comparison.settings)
	}
}

type schemaComparison struct {
	t           *testing.T
	definitions schemaNode
	// documented asks for descriptions and defaults.
	documented bool
	settings   int
}

func (c *schemaComparison) errorf(path, format string, args ...any) {
	c.t.Helper()
	c.t.Errorf("%s: %s", path, fmt.Sprintf(format, args...))
}

func (c *schemaComparison) resolve(schema schemaNode) schemaNode {
	for {
		name, ok := schema["$ref"].(string)
		if !ok {
			return schema
		}
		schema = c.definitions[strings.TrimPrefix(name, "#/$defs/")].(schemaNode)
	}
}

// property follows a path of keys through the schema.
func (c *schemaComparison) property(schema schemaNode, path ...string) schemaNode {
	for _, name := range path {
		schema = c.resolve(c.resolve(schema)["properties"].(schemaNode)[name].(schemaNode))
	}
	return schema
}

// value compares the schema of the setting at path with the Go value it is read
// into, which holds the default.
func (c *schemaComparison) value(path string, schema schemaNode, value reflect.Value) {
	if value.Type() == reflect.TypeFor[*node]() {
		value = reflect.ValueOf(ModelConfig{})
	}
	isDuration := schema["$ref"] == "#/$defs/duration"
	schema = c.resolve(schema)
	if isDuration != (value.Type() == reflect.TypeFor[time.Duration]()) {
		c.errorf(path, "only one side reads a duration; Go has %s", value.Type())
		return
	}
	switch value.Kind() {
	case reflect.Struct:
		c.keys(path, schema, keysOf(value.Type()), value)
	case reflect.Slice:
		c.expectType(path, schema, "array")
		c.value(path+"[]", schema["items"].(schemaNode), reflect.Zero(value.Type().Elem()))
	case reflect.Map:
		c.mapValue(path, schema, reflect.Zero(value.Type().Elem()))
	case reflect.Bool:
		c.expectType(path, schema, "boolean")
	case reflect.Int, reflect.Int64:
		if path != "version" && !isDuration {
			c.expectType(path, schema, "integer")
		}
	case reflect.Float64:
		c.expectType(path, schema, "number")
	case reflect.String:
		values, isEnum := schema["enum"].([]any)
		if constant, ok := schema["const"]; ok {
			values, isEnum = []any{constant}, true
		}
		notText := func(value any) bool { _, ok := value.(string); return !ok }
		if !isEnum {
			c.expectType(path, schema, "string")
		} else if slices.ContainsFunc(values, notText) {
			c.errorf(path, "allows %v, but Go reads text", values)
		}
	default:
		c.errorf(path, "has the unexpected type %s", value.Type())
	}
}

func (c *schemaComparison) expectType(path string, schema schemaNode, want string) {
	if schema["type"] != want {
		c.errorf(path, "has the type %v in the schema, but Go reads a value of the type %s", schema["type"], want)
	}
}

// keys compares the properties of a map with the keys that the decoder knows. The
// schema does not have the settings that the decoder only knows to reject them.
func (c *schemaComparison) keys(path string, schema schemaNode, keys *keySet, value reflect.Value) {
	c.expectType(path, schema, "object")
	if schema["additionalProperties"] != false {
		c.errorf(path, "accepts unknown keys")
	}
	properties, _ := schema["properties"].(schemaNode)
	inCode := slices.DeleteFunc(slices.Collect(maps.Keys(keys.nested)), func(name string) bool {
		return slices.ContainsFunc(retiredSettings, func(setting retiredSetting) bool { return wildcard.Match(setting.path, join(path, name)) })
	})
	c.sameNames(path, slices.Collect(maps.Keys(properties)), inCode)
	c.known(path, properties, keys, value)
}

func (c *schemaComparison) known(path string, properties schemaNode, keys *keySet, value reflect.Value) {
	for name, property := range properties {
		next, schema := keys.nested[name], property.(schemaNode)
		switch path := join(path, name); {
		case next == nil:
			// sameNames reported it.
		case next.field == nil:
			c.keys(path, c.resolve(schema), next, value)
		default:
			field := value.FieldByIndex(next.field)
			if c.documented {
				c.annotations(path, schema, field)
			}
			c.value(path, schema, field)
		}
	}
}

func (c *schemaComparison) sameNames(path string, schema, code []string) {
	slices.Sort(schema)
	slices.Sort(code)
	if !slices.Equal(schema, code) {
		c.errorf(path, "keys differ\nschema: %v\nGo:     %v", schema, code)
	}
}

// mapValue compares a map whose keys the operator chooses. A schema can also list
// the possible keys, and each of them may then use a part of the settings.
func (c *schemaComparison) mapValue(path string, schema schemaNode, element reflect.Value) {
	c.expectType(path, schema, "object")
	if every, ok := schema["additionalProperties"].(schemaNode); ok {
		c.value(path+".*", every, element)
		return
	}
	used := schemaNode{}
	for name, property := range schema["properties"].(schemaNode) {
		properties := c.resolve(property.(schemaNode))["properties"].(schemaNode)
		c.known(join(path, name), properties, keysOf(element.Type()), element)
		maps.Copy(used, properties)
	}
	c.sameNames(path+".*", slices.Collect(maps.Keys(used)), slices.Collect(maps.Keys(keysOf(element.Type()).nested)))
}

// annotations checks what the schema tells the reader about a single setting.
func (c *schemaComparison) annotations(path string, schema schemaNode, field reflect.Value) {
	element := field.Type()
	for element.Kind() == reflect.Slice || element.Kind() == reflect.Map {
		element = element.Elem()
	}
	if element.Kind() == reflect.Struct || element == reflect.TypeFor[*node]() {
		return // a section, whose settings have their own descriptions
	}
	c.settings++
	if text, _ := schema["description"].(string); text == "" {
		c.errorf(path, "has no description")
	}
	written, documented := schema["default"]
	if !documented {
		if !field.IsZero() && field.Kind() != reflect.Map && (field.Kind() != reflect.Slice || field.Len() > 0) {
			c.errorf(path, "does not document its default %v", field)
		}
		return
	}
	want := field.Interface()
	if duration, ok := want.(time.Duration); ok {
		if parsed, err := time.ParseDuration(fmt.Sprint(written)); err != nil || parsed != duration {
			c.errorf(path, "documents the default %v instead of %s", written, duration)
		}
		return
	}
	if fmt.Sprint(written) != fmt.Sprint(want) && fmt.Sprintf("%.0f", written) != fmt.Sprint(want) {
		c.errorf(path, "documents the default %v instead of %v", written, want)
	}
}

// Whatever the schema accepts as a duration, a rate limit, or a model pattern,
// the loader must be able to read.
func TestJSONSchemaPatternsMatchTheLoader(t *testing.T) {
	definitions := readSchema(t)["$defs"].(schemaNode)
	t.Setenv("SOME_NAME", "")
	for name, test := range map[string]struct {
		valid, invalid []string
		read           func(string) error
	}{
		"duration": {
			valid:   []string{"0", "0s", "30s", "1.5h", ".5s", "1.s", "1h30m", "100us", "100µs", "100μs", "10ms", "5ns", "1h2m3.5s"},
			invalid: []string{"", "30", "s", "-", ".", ".s", "1 h", "1d", "1h30", "1h 30m", "ten", "1.2.3s", "30S"},
			read:    func(text string) error { _, err := time.ParseDuration(text); return err },
		},
		"rateLimit": {
			valid:   []string{"60/min", "1/s", "10/second", "007/h", "5/day", "9/m", "9/hour", "9/sec", "9/minute", "9/d"},
			invalid: []string{"", "60", "0/min", "000/min", "-1/min", "1.5/min", "60/", "/min", "60/year", "60/min/s", "60 / min"},
			read:    func(text string) error { _, _, err := ParseRateLimit(text); return err },
		},
		"modelPattern": {
			valid:   []string{"*", "openai/*", "openai/gpt-6.2-sol", "*/glm-*", "accounts/fireworks/models/*", "a+b(c)|d.e^f$", "模型/*"},
			invalid: []string{"", "openai/gpt-?", "openai/[a-z]*", "openai/{a,b}", `openai\/x`, " openai/*", "openai/* ", "a\tb"},
			read:    wildcard.Validate,
		},
	} {
		pattern := regexp.MustCompile(definitions[name].(schemaNode)["pattern"].(string))
		for _, text := range test.valid {
			if !pattern.MatchString(text) || test.read(text) != nil {
				t.Errorf("%s %q: schema accepts: %t, loader: %v", name, text, pattern.MatchString(text), test.read(text))
			}
		}
		for _, text := range test.invalid {
			if pattern.MatchString(text) || test.read(text) == nil {
				t.Errorf("%s %q: schema accepts: %t, loader: %v", name, text, pattern.MatchString(text), test.read(text))
			}
		}
		if !pattern.MatchString("${SOME_NAME}") {
			t.Errorf("%s: the schema rejects a reference", name)
		}
	}
}

// The schema lists the possible values of a setting, and so does the loader. The
// test writes every listed value and a wrong one to a file.
func TestJSONSchemaValuesMatchTheLoader(t *testing.T) {
	schema := readSchema(t)
	// Some rules apply only in a certain context, which this file sets up.
	const surroundings = `version: 3
runtime: {auth: {mode: external}}
providers: {any: {models: {overrides: {any: {modality: audio, realtime_session: {transport: bytedance_dialog}}}}}}
`
	accepted := regexp.MustCompile(`expected (.*)$`)
	checked := 0
	check := func(path string, values []any) {
		checked++
		problem := func(value string) string {
			content := nestSetting(path, fmt.Sprintf("%q", value))
			_, _, problems := loadFiles(t, map[string]string{"polaris.yaml": "version: 3\nimports: [base.yaml]\n" + content, "base.yaml": surroundings})
			concrete := strings.NewReplacer("[]", "[0]", "*", "any").Replace(path)
			for line := range strings.Lines(problems) {
				if strings.Contains(line, " "+concrete+fmt.Sprintf(" %q is invalid", value)) {
					return strings.TrimSpace(line)
				}
			}
			return ""
		}
		var names []string
		for _, value := range values {
			if value == "" {
				continue // means that the setting is not used
			}
			names = append(names, value.(string))
			if found := problem(value.(string)); found != "" {
				t.Errorf("the schema allows %s: %v, but: %s", path, value, found)
			}
		}
		found := problem("bogus")
		if found == "" {
			t.Errorf("%s: the loader accepts any value, the schema only %v", path, names)
			return
		}
		if match := accepted.FindStringSubmatch(found); match != nil {
			listed := strings.Split(strings.ReplaceAll(match[1], " or ", ", "), ", ")
			slices.Sort(listed)
			slices.Sort(names)
			if !slices.Equal(listed, names) {
				t.Errorf("%s: the loader accepts %v, the schema %v", path, listed, names)
			}
		}
	}
	visitSettings(schema, func(path string, node schemaNode) {
		if values, ok := node["enum"].([]any); ok {
			check(path, values)
		} else if value, ok := node["const"].(string); ok {
			check(path, []any{value})
		}
	})
	if checked < 25 {
		t.Errorf("only %d lists of values were checked", checked)
	}

	definitions := schema["$defs"].(schemaNode)
	comparison := schemaComparison{t: t, definitions: definitions}
	reservations := comparison.property(schema, "runtime", "control_plane", "admission", "operation_reservations")
	var operations []string
	for _, name := range reservations["propertyNames"].(schemaNode)["enum"].([]any) {
		operations = append(operations, name.(string))
	}
	comparison.sameNames("operation_reservations", operations, slices.Clone(admissionOperations))

	models, err := catalog.Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range models.Entries() {
		if !slices.Contains(definitions["modality"].(schemaNode)["enum"].([]any), any(string(model.Modality))) {
			t.Errorf("the schema does not know the modality %s of %s", model.Modality, model.ModelID)
		}
		for _, capability := range model.Capabilities {
			if !slices.Contains(definitions["capability"].(schemaNode)["enum"].([]any), any(string(capability))) {
				t.Errorf("the schema does not know the capability %s of %s", capability, model.ModelID)
			}
		}
	}
}

// What the schema refuses because of a limit must not get through the loader either. An
// empty text can, because the loader takes it for a setting that is missing.
func TestJSONSchemaLimitsMatchTheLoader(t *testing.T) {
	t.Parallel()
	schema := readSchema(t)
	document := completeEvaluation
	tree := changed(t, document, rule{at: "+", value: "{}"})
	checked := 0
	visitSettings(schema, func(path string, node schemaNode) {
		if strings.HasPrefix(path, "imports") {
			return // no setting, and gone when the settings are checked
		}
		refuse := func(limit, value string) {
			checked++
			at := placeOf(tree, path)
			if at == "" {
				t.Errorf("the complete document lacks %s", path)
				return
			}
			encoded, err := yaml.Marshal(changed(t, document, rule{at: at, value: value}))
			if err != nil {
				t.Fatal(err)
			}
			if _, warnings, problems := loadText(t, string(encoded)); warnings+problems == "" {
				t.Errorf("%s: %s: the schema refuses it because of %s, but the loader says nothing", at, value, limit)
			}
		}
		if limit, ok := node["minimum"].(float64); ok {
			refuse("minimum", strconv.FormatFloat(limit-1, 'f', -1, 64))
		}
		if limit, ok := node["exclusiveMinimum"].(float64); ok {
			refuse("exclusiveMinimum", strconv.FormatFloat(limit, 'f', -1, 64))
		}
		if limit, ok := node["maximum"].(float64); ok {
			refuse("maximum", strconv.FormatFloat(limit+1, 'f', -1, 64))
		}
		if node["minLength"] != nil && strings.HasSuffix(path, "[]") {
			refuse("minLength", `""`)
		}
		if node["pattern"] != nil {
			refuse("pattern", `"?"`)
		}
		if node["minItems"] != nil {
			refuse("minItems", "[]")
		}
		if node["uniqueItems"] == true {
			item := (&schemaComparison{definitions: schema["$defs"].(schemaNode)}).resolve(node["items"].(schemaNode))
			example := "https://a/b" // is a name, an address, and the name of a model
			if values, ok := item["enum"].([]any); ok {
				example = values[0].(string)
			}
			if item["type"] != "object" { // an object has an ID that must be unique
				refuse("uniqueItems", fmt.Sprintf("[%q, %[1]q]", example))
			}
		}
	})
	if checked < 100 {
		t.Errorf("only %d limits were checked", checked)
	}
}

// placeOf returns where a setting of the schema stands in a part of a document, or "" if it
// is missing. In the path, [] is any item of a list and * any key of a map.
func placeOf(part any, path string) string {
	key, rest, more := strings.Cut(strings.ReplaceAll(path, "[]", ".*"), ".")
	parts := map[string]any{}
	switch container := part.(type) {
	case map[string]any:
		parts = container
	case []any:
		for index, item := range container {
			parts[strconv.Itoa(index)] = item
		}
	}
	for _, name := range slices.Sorted(maps.Keys(parts)) {
		if key != "*" && key != name {
			continue
		}
		if !more {
			return name
		}
		if place := placeOf(parts[name], rest); place != "" {
			return name + "." + place
		}
	}
	return ""
}

// visitSettings calls visit with every setting that the schema describes.
func visitSettings(schema schemaNode, visit func(path string, node schemaNode)) {
	definitions := schemaComparison{definitions: schema["$defs"].(schemaNode)}
	var walk func(path string, node schemaNode)
	walk = func(path string, node schemaNode) {
		node = definitions.resolve(node)
		visit(path, node)
		properties, _ := node["properties"].(schemaNode)
		for name, property := range properties {
			// A retained connection has the same definitions as the active one, and a
			// rule of its own for the few models that it may have.
			if name != "runtime_authorities" {
				walk(join(path, name), property.(schemaNode))
			}
		}
		if items, ok := node["items"].(schemaNode); ok {
			walk(path+"[]", items)
		}
		if every, ok := node["additionalProperties"].(schemaNode); ok {
			walk(join(path, "*"), every)
		}
	}
	walk("", schema)
}

// The schema gives each detector the options that the loader accepts for it.
func TestJSONSchemaDetectorOptionsMatchTheLoader(t *testing.T) {
	schema := readSchema(t)
	comparison := schemaComparison{t: t, definitions: schema["$defs"].(schemaNode)}
	examples := map[string]string{
		"types": "[email]", "terms": "[x]", "threshold": "0.5", "url": "https://x.example",
		"timeout_ms": "5", "model": "a/b", "prompt": "x",
	}
	options := slices.Sorted(maps.Keys(keysOf(reflect.TypeFor[GuardrailDetectorConfig]()).nested))
	comparison.sameNames("examples", slices.Collect(maps.Keys(examples)), slices.Clone(options))
	const detectors = "runtime.guardrails.policies[].detectors"
	policies := comparison.property(schema, "runtime", "guardrails", "policies")
	documented := comparison.property(policies["items"].(schemaNode), "detectors")["properties"].(schemaNode)
	for detector, schema := range documented {
		path := join(detectors, detector)
		var accepted []string
		for _, option := range options {
			_, _, problems := loadText(t, "version: 3\n"+nestSetting(join(path, option), examples[option]))
			if !strings.Contains(problems, option+" is not supported by this detector") {
				accepted = append(accepted, option)
			}
		}
		properties := comparison.resolve(schema.(schemaNode))["properties"].(schemaNode)
		comparison.sameNames(path, slices.Collect(maps.Keys(properties)), accepted)
	}

	_, _, problems := loadText(t, "version: 3\n"+nestSetting(join(detectors, "bogus"), "{}"))
	_, known, _ := strings.Cut(problems, "is an unknown detector; expected ")
	known, _, _ = strings.Cut(known, "\n")
	comparison.sameNames(detectors, slices.Collect(maps.Keys(documented)), strings.Split(strings.ReplaceAll(known, ", or ", ", "), ", "))
}

// nestSetting writes the setting at a schema path, in which [] is a list and *
// any key of a map.
func nestSetting(path, value string) string {
	for segment := range backwards(strings.Split(path, ".")) {
		name, isList := strings.CutSuffix(segment, "[]")
		if isList {
			value = "[" + value + "]"
		}
		value = "{" + strings.ReplaceAll(name, "*", "any") + ": " + value + "}"
	}
	return strings.TrimSuffix(strings.TrimPrefix(value, "{"), "}") + "\n"
}

func backwards(values []string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for _, value := range slices.Backward(values) {
			if !yield(value) {
				return
			}
		}
	}
}
