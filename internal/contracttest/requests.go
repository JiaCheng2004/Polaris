package contracttest

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// SendAll sends requests until every member that the contract describes for JSON bodies has
// been in one, and fails the test if the handler does not know a member. It returns the
// operations, such as "POST /v1/embeddings", that the handler does not have. No requests go to
// those in except.
func SendAll(t testing.TB, handler http.Handler, header http.Header, except ...string) (missing []string) {
	t.Helper()
	contract, err := load()
	if err != nil {
		t.Fatalf("read the contract: %v", err)
	}
	return contract.sendAll(t, handler, header, except)
}

func (d *document) sendAll(t testing.TB, handler http.Handler, header http.Header, except []string) (missing []string) {
	t.Helper()
	paths := d.get(node{d.root, ""}, "paths")
	for _, path := range slices.Sorted(maps.Keys(paths.value)) {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			media, operation := d.get(paths, path, strings.ToLower(method), "requestBody", "content", "application/json"), method+" "+path
			if media.value == nil || slices.Contains(except, operation) {
				continue
			}
			for _, sample := range d.samples(media) {
				if sample.failure != nil {
					t.Errorf("%s: no example shows the member %s: %v", operation, sample.member, sample.failure)
					continue
				}
				request := httptest.NewRequest(method, strings.NewReplacer("{", "", "}", "").Replace(path), bytes.NewReader(sample.body))
				request.Header = header.Clone()
				request.Header.Set("Content-Type", "application/json")
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				text := answer.Body.String()
				if strings.Contains(text, `"route_not_found"`) || strings.HasPrefix(text, "404 page not found") {
					missing = append(missing, operation)
					break
				}
				if answer.Code == http.StatusUnauthorized {
					t.Errorf("%s was not reached: %s", operation, text)
					break
				}
				if strings.Contains(text, `"invalid_json"`) || strings.Contains(text, `"unsupported_field"`) {
					t.Errorf("%s does not know the member %s:\n%s\n%s", operation, sample.member, sample.body, text)
				}
			}
		}
	}
	return missing
}

// sample is a request body, which shows a member.
type sample struct {
	member  string
	body    []byte
	failure error // The schema does not permit the body.
}

// samples returns the example of a body, and others with the members that it lacks.
func (d *document) samples(media node) []sample {
	schema, pointer, example := d.get(media, "schema"), media.pointer+"/schema", d.body(media)
	var all []sample
	add := func(member string, body any) {
		text, _ := json.Marshal(body)
		all = append(all, sample{member, text, d.check(pointer, body)})
	}
	add("(example)", example)
	d.extend(schema, example, "", nil, add)
	return all
}

// body returns the example of a body.
func (d *document) body(media node) any {
	if example, ok := media.value["example"]; ok {
		return example
	}
	return d.example(d.get(media, "schema"), 0)
}

// extend calls add with copies of the value that each have one more of the members, or of the
// alternatives, that the schema describes. The schemas in within are being extended already.
func (d *document) extend(schema node, value any, at string, within []string, add func(string, any)) {
	if slices.Contains(within, schema.pointer) {
		return
	}
	within = append(slices.Clone(within), schema.pointer)
	for _, alternative := range d.alternatives(schema) {
		if !describesValues(alternative) {
			continue
		}
		if d.check(alternative.pointer, value) != nil {
			other := d.example(alternative, 0)
			add(at+" as "+alternative.pointer[strings.LastIndex(alternative.pointer, "/")+1:], other)
			d.extend(alternative, other, at, within, add)
			continue
		}
		d.extend(alternative, value, at, within, add)
	}
	switch value := value.(type) {
	case map[string]any:
		properties := d.get(schema, "properties")
		for _, name := range slices.Sorted(maps.Keys(properties.value)) {
			property, member := d.get(properties, name), strings.TrimPrefix(at+"/"+name, "/")
			whole := value
			if _, ok := value[name]; !ok {
				whole = d.with(schema, value, name, d.example(property, 0))
				add(member, whole)
			}
			d.extend(property, whole[name], member, within, func(member string, changed any) {
				copied := maps.Clone(whole)
				copied[name] = changed
				add(member, copied)
			})
		}
	case []any:
		if items := d.get(schema, "items"); items.value != nil && len(value) > 0 {
			d.extend(items, value[0], at+"/0", within, func(member string, changed any) {
				add(member, append([]any{changed}, value[1:]...))
			})
		}
	}
}

// with adds a member to an object. Where the schema does not permit it next to the others, it
// adds what the member depends on, starts again with the members that are required, or
// chooses other values for the members that say what the object is.
func (d *document) with(schema node, object map[string]any, name string, member any) map[string]any {
	candidates := append([]map[string]any{maps.Clone(object)}, d.smallest(schema)...)
	properties := d.get(schema, "properties")
	dependent, _ := d.get(schema, "dependentRequired").value[name].([]any)
	for _, candidate := range candidates {
		if _, ok := candidate[name]; !ok {
			candidate[name] = member
		}
		for _, other := range dependent {
			other, _ := other.(string)
			candidate[other] = d.example(d.get(properties, other), 0)
		}
	}
	for _, base := range slices.Clone(candidates) {
		for _, other := range slices.Sorted(maps.Keys(properties.value)) {
			values, _ := d.get(properties, other).value["enum"].([]any)
			elements, _ := d.get(properties, other, "items").value["enum"].([]any)
			for _, element := range elements {
				values = append(slices.Clone(values), []any{element})
			}
			for _, value := range values {
				if other != name {
					candidate := maps.Clone(base)
					candidate[other] = value
					candidates = append(candidates, candidate)
				}
			}
		}
	}
	return d.permitted(schema, candidates)
}

// smallest makes objects with the members that the schema and each of its alternatives require.
func (d *document) smallest(schema node) []map[string]any {
	objects := []map[string]any{d.required(schema, schema)}
	for _, alternative := range append(d.alternatives(schema), d.get(schema, "then")) {
		object := d.required(schema, schema)
		maps.Copy(object, d.required(schema, alternative))
		objects = append(objects, object)
	}
	return objects
}

func (d *document) permitted(schema node, candidates []map[string]any) map[string]any {
	for _, candidate := range candidates {
		if d.check(schema.pointer, candidate) == nil {
			return candidate
		}
	}
	return candidates[0]
}

func (d *document) alternatives(schema node) (found []node) {
	for _, kind := range []string{"oneOf", "anyOf", "allOf"} {
		list, _ := schema.value[kind].([]any)
		for i, element := range list {
			value, _ := element.(map[string]any)
			found = append(found, d.follow(node{value, schema.pointer + "/" + kind + "/" + strconv.Itoa(i)}))
		}
	}
	return found
}

// describesValues tells an alternative with values of its own from one that only restricts the
// members of the schema around it.
func describesValues(alternative node) bool {
	for _, key := range []string{"type", "const", "enum", "oneOf", "anyOf", "allOf"} {
		if _, ok := alternative.value[key]; ok {
			return alternative.value["type"] != "null"
		}
	}
	return false
}

// required makes the members that a restriction requires, as the schema describes them.
func (d *document) required(schema, restriction node) map[string]any {
	object := map[string]any{}
	names, _ := restriction.value["required"].([]any)
	for _, name := range names {
		name, _ := name.(string)
		if fixed, ok := d.get(restriction, "properties", name).value["const"]; ok {
			object[name] = fixed
			continue
		}
		object[name] = d.example(d.get(schema, "properties", name), 0)
	}
	for name := range d.get(restriction, "properties").value {
		if fixed, ok := d.get(restriction, "properties", name).value["const"]; ok {
			object[name] = fixed
		}
	}
	return object
}

// example returns a value that fits the schema, if it finds one.
func (d *document) example(schema node, depth int) any {
	for _, key := range []string{"example", "const", "default"} {
		if value, ok := schema.value[key]; ok {
			return value
		}
	}
	if values, _ := schema.value["enum"].([]any); len(values) > 0 {
		return values[0]
	}
	if depth > 16 {
		return nil
	}
	for _, alternative := range d.alternatives(schema) {
		if describesValues(alternative) {
			return d.example(alternative, depth+1)
		}
	}
	kind, _ := schema.value["type"].(string)
	if kinds, _ := schema.value["type"].([]any); len(kinds) > 0 {
		kind, _ = kinds[0].(string)
	}
	var candidates []any
	switch kind {
	case "object":
		return d.permitted(schema, d.smallest(schema))
	case "array":
		if d.check(schema.pointer, []any{}) == nil && schema.value["maxItems"] == json.Number("0") {
			return []any{}
		}
		return []any{d.example(d.get(schema, "items"), depth+1)}
	case "boolean":
		return true
	case "integer", "number":
		candidates = []any{json.Number("1"), json.Number("0"), schema.value["minimum"], schema.value["maximum"]}
	default:
		candidates = []any{
			"text", "https://example.com/file", "image/png", "audio/wav", "video/mp4", "dGV4dA==", "2030-01-01T00:00:00Z",
			"c1b2a390-7d4e-4f60-8a1b-2c3d4e5f6071", "60/min", "1000", "pl_file_1", "data:image/png;base64,dGV4dA==",
			strings.Repeat("0a", 32),
		}
	}
	for _, candidate := range candidates {
		if candidate != nil && d.check(schema.pointer, candidate) == nil {
			return candidate
		}
	}
	return candidates[0]
}
