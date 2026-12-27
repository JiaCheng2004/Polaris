package config

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The CUE contract describes the same keys and types as the JSON Schema.
func TestCUEMatchesTheJSONSchema(t *testing.T) {
	data, err := os.ReadFile("../../schema/cue/polaris.config.cue")
	if err != nil {
		t.Fatal(err)
	}
	cue := readCUE(string(data))
	schema := readSchema(t)
	comparison := schemaComparison{t: t, definitions: schema["$defs"].(schemaNode)}
	var compare func(path string, schema schemaNode, value *cueValue)
	compare = func(path string, schema schemaNode, value *cueValue) {
		comparison.settings++
		schema = comparison.resolve(schema)
		for value.definition != "" {
			value = cue.fields[value.definition]
		}
		kind, _ := schema["type"].(string)
		if schema["enum"] != nil || schema["const"] != nil {
			kind = "string"
		}
		if path == "version" {
			kind = "integer"
		}
		if value.kind != kind {
			t.Errorf("%s: CUE has the type %s, the JSON Schema %s", path, value.kind, kind)
			return
		}
		if value.kind == "array" {
			compare(path+"[]", schema["items"].(schemaNode), value.element)
			return
		}
		if every, ok := schema["additionalProperties"].(schemaNode); ok {
			if value.element == nil {
				t.Errorf("%s: only the JSON Schema accepts any key", path)
				return
			}
			compare(path+".*", every, value.element)
			return
		}
		properties, _ := schema["properties"].(schemaNode)
		names := slices.DeleteFunc(slices.Collect(maps.Keys(value.fields)), func(name string) bool { return strings.HasPrefix(name, "#") })
		slices.Sort(names)
		if documented := slices.Sorted(maps.Keys(properties)); !slices.Equal(names, documented) {
			t.Errorf("%s: keys differ\nCUE:         %v\nJSON Schema: %v", path, names, documented)
			return
		}
		for name, property := range properties {
			compare(join(path, name), property.(schemaNode), value.fields[name])
		}
	}
	compare("", schema, cue.fields["#Config"])
	if comparison.settings < 200 {
		t.Errorf("only %d values were compared", comparison.settings)
	}
}

// cueValue is the structure of a CUE value, without its constraints.
type cueValue struct {
	kind       string // as in JSON Schema
	fields     map[string]*cueValue
	element    *cueValue // of a list, or of a map with any key
	definition string    // names the definition that the value refers to
}

// readCUE understands the way in which the contract is written: one field per
// line, and conditions in blocks of their own.
func readCUE(text string) *cueValue {
	root := &cueValue{kind: "object", fields: map[string]*cueValue{}}
	open, skipped := []*cueValue{root}, 0
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		opens := strings.HasSuffix(line, "{")
		switch {
		case strings.HasPrefix(line, "}"):
			if skipped > 0 {
				skipped--
			} else {
				open = open[:len(open)-1]
			}
		case skipped > 0 || strings.HasPrefix(line, "if "):
			if opens {
				skipped++
			}
		case strings.Contains(line, ":") && !strings.HasPrefix(line, "_"):
			name, expression, _ := strings.Cut(line, ":")
			value, inner := parseCUE(strings.TrimSpace(expression))
			open[len(open)-1].fields[strings.TrimSuffix(name, "?")] = value
			if opens {
				open = append(open, inner)
			}
		}
	}
	return root
}

var cueInteger = regexp.MustCompile(`\bint\b|^[0-9]+$`)

// parseCUE returns a value and the innermost part of it, which holds the fields
// that follow when the line ends with a brace.
func parseCUE(expression string) (value, inner *cueValue) {
	expression = strings.TrimLeft(expression, "( ")
	if pattern, element, isMap := strings.Cut(expression, "]: "); isMap && strings.HasPrefix(pattern, "[") {
		value = &cueValue{kind: "object"}
		value.element, inner = parseCUE(element)
		return value, inner
	}
	if list, isList := strings.CutPrefix(expression, "["); isList {
		value = &cueValue{kind: "array"}
		value.element, inner = parseCUE(strings.TrimPrefix(list, "..."))
		return value, inner
	}
	value = &cueValue{kind: "string"}
	switch {
	case strings.HasSuffix(expression, "{"):
		value.kind, value.fields = "object", map[string]*cueValue{}
	case strings.HasPrefix(expression, "#"):
		value.definition = strings.TrimRight(expression, "])")
		value.definition, _, _ = strings.Cut(value.definition, ",")
	case cueInteger.MatchString(expression):
		value.kind = "integer"
	case strings.HasPrefix(expression, "number"):
		value.kind = "number"
	case strings.HasSuffix(expression, "bool"):
		value.kind = "boolean"
	}
	return value, value
}
