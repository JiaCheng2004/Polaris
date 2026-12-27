package contracttest

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const shapes = `
paths:
  /shapes/{id}:
    get: {responses: {}}
    post:
      requestBody:
        content:
          application/json:
            example: {kind: circle, radius: 1}
            schema: {$ref: "#/components/schemas/Shape"}
  /gone:
    delete:
      requestBody:
        content:
          application/json: {schema: {type: object, properties: {reason: {type: string}}}}
components:
  schemas:
    Shape:
      type: object
      additionalProperties: false
      required: [kind]
      properties:
        kind: {type: string, enum: [circle, square]}
        radius: {type: integer, minimum: 1}
        side: {type: number, maximum: 0.5}
        unit: {type: string, pattern: "^[0-9a]{64}$"}
        color: {oneOf: [{const: red}, {$ref: "#/components/schemas/Mixture"}]}
        parts: {type: array, items: {$ref: "#/components/schemas/Shape"}}
        notes: {type: array, maxItems: 0}
        width: {type: integer, default: 7}
        height: {type: [integer, "null"]}
      dependentRequired: {width: [height]}
      if: {properties: {kind: {const: circle}}}
      then: {required: [radius], not: {required: [side]}}
      else: {required: [side], not: {required: [radius]}}
    Mixture:
      type: object
      additionalProperties: false
      required: [first]
      properties: {first: {type: string}, second: {type: string}, equal: {type: boolean}}
`

func TestSendAll(t *testing.T) {
	d, err := parse([]byte(shapes))
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/gone":
			_, _ = io.WriteString(w, `{"error":{"code":"route_not_found"}}`)
		case r.URL.Path != "/shapes/id" || r.Method != http.MethodPost || r.Header.Get("X-Key") != "1":
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		case strings.Contains(string(body), `"second"`):
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_json"}}`)
		}
		bodies = append(bodies, string(body))
	})
	reports := &recorder{TB: t}
	missing := d.sendAll(reports, handler, http.Header{"X-Key": {"1"}}, nil)
	if !slices.Equal(missing, []string{"DELETE /gone"}) {
		t.Errorf("missing = %q", missing)
	}
	if len(reports.reports) != 1 || !strings.Contains(reports.reports[0], "POST /shapes/{id} does not know the member color/second") {
		t.Errorf("reports = %q", reports.reports)
	}
	for _, want := range []string{
		`{"kind":"circle","radius":1}`,
		`{"kind":"square","side":0}`,
		`{"height":1,"kind":"circle","radius":1,"width":7}`,
		`{"kind":"circle","notes":[],"radius":1}`,
		`{"kind":"circle","radius":1,"unit":"` + strings.Repeat("0a", 32) + `"}`,
		`{"color":"red","kind":"circle","radius":1}`,
		`{"color":{"equal":true,"first":"text"},"kind":"circle","radius":1}`,
		`{"kind":"circle","parts":[{"kind":"circle","radius":1}],"radius":1}`,
	} {
		if !slices.Contains(bodies, want) {
			t.Errorf("%s was not sent, only %s", want, strings.Join(bodies, "\n"))
		}
	}

	if missing := d.sendAll(reports, handler, nil, []string{"DELETE /gone", "POST /shapes/{id}"}); missing != nil {
		t.Errorf("missing = %q", missing)
	}
}

func TestSendAllNeedsExamples(t *testing.T) {
	d, err := parse([]byte(strings.Replace(shapes, `"^[0-9a]{64}$"`, `"^rare$"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	reports := &recorder{TB: t}
	d.sendAll(reports, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), http.Header{}, nil)
	if len(reports.reports) == 0 || !strings.Contains(reports.reports[0], "POST /shapes/{id}: no example shows the member unit") {
		t.Errorf("reports = %q", reports.reports)
	}
}

// The examples are what people copy, so they have to be right.
func TestExamplesOfTheContract(t *testing.T) {
	d, err := load()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	var walk func(value any, pointer string)
	walk = func(value any, pointer string) {
		switch value := value.(type) {
		case []any:
			for i, element := range value {
				walk(element, pointer+"/"+strconv.Itoa(i))
			}
		case map[string]any:
			schema := pointer
			if value["schema"] != nil {
				schema = pointer + "/schema"
			}
			examples, _ := value["examples"].(map[string]any)
			shown := []any{}
			if example, ok := value["example"]; ok {
				shown = append(shown, example)
			}
			for _, name := range slices.Sorted(maps.Keys(examples)) {
				if example, _ := examples[name].(map[string]any); example != nil {
					shown = append(shown, example["value"])
				}
			}
			for _, example := range shown {
				count++
				if err := d.check(schema, example); err != nil {
					text, _ := json.Marshal(example)
					t.Errorf("the example at %s:\n%v\n%s", pointer, err, text)
				}
			}
			for name, member := range value {
				if name != "example" && name != "examples" {
					walk(member, pointer+"/"+escape(name))
				}
			}
		}
	}
	walk(d.root, "")
	if count < 100 {
		t.Errorf("only %d examples were found", count)
	}
}
