package jsonstrict

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"math/rand"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCheck(t *testing.T) {
	manyMembers := func(last string) string {
		var members []string
		for i := range 40 {
			members = append(members, `"k`+strconv.Itoa(i)+`":0`)
		}
		return `{` + strings.Join(append(members, last), ",") + `}`
	}
	for document, want := range map[string]string{
		`{"a":[{"b":1},{"b":2}],"c":null}`:  "",
		`{"a":{"a":{"a":1}},"b":[{"a":1}]}`: "",
		`{"a":"{\"a\":[,]}","b":"\\"}`:      "",
		`"text"`:                            "",
		" [1]\n":                            "",
		"{\"a\":\"\xff\"}":                  "",
		`{"a":"cut \ud83d"}`:                "",
		manyMembers(`"other":0`):            "",
		`{"a":1,"a":2}`:                     `field "a" occurs more than once`,
		`{"a":{"b":1,"b":2}}`:               `field "a.b" occurs more than once`,
		`{"a":[1,{"b":{"c":1,"c":2}}]}`:     `field "a[1].b.c" occurs more than once`,
		`[{"a":1},{"a":1,"a":1}]`:           `field "[1].a" occurs more than once`,
		`{"a":{"b":1},"a":2}`:               `field "a" occurs more than once`,
		`{"a":1,"\u0061":2}`:                `field "a" occurs more than once`,
		`{"1":1,"1":2}`:                     `field "1" occurs more than once`,
		"{\"\xff\":1,\"\ufffd\":2}":         "field \"\ufffd\" occurs more than once",
		manyMembers(`"k3":0`):               `field "k3" occurs more than once`,
		`{"a":1} {"b":2}`:                   "the document is followed by something else",
		`{"a":1}]`:                          "the document is followed by something else",
		`{"a":`:                             "unexpected EOF",
		`{a:1}`:                             "invalid character 'a'",
		``:                                  "EOF",
		" \n\t":                             "EOF",
	} {
		err := Check([]byte(document))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("Check(%.60s) = %v, want %q", document, err, want)
		}
	}
}

// Request bodies are attacker controlled, so neither the check nor its error may need
// much more memory than the document.
// Text can contain any number of brackets, but a document has a limit.
func TestTooManyContainers(t *testing.T) {
	list := func(count int) string { return "[" + strings.Repeat("{},", count-2) + "{}]" }
	text := `{"name":"` + strings.Repeat(`{[\"`, maxContainers) + `"}`
	for name, test := range map[string]struct {
		document string
		refused  bool
	}{
		"just enough": {list(maxContainers), false},
		"one more":    {list(maxContainers + 1), true},
		"arrays":      {strings.Repeat("[],", maxContainers) + "[]", true},
		"text":        {text, false},
	} {
		if refused := explains(Check([]byte(test.document)), Excessive); refused != test.refused {
			t.Errorf("Check(%s): refused = %t", name, refused)
		}
		var decoded any
		err := Unmarshal([]byte(test.document), &decoded)
		if refused := explains(err, Excessive); refused != test.refused {
			t.Errorf("Unmarshal(%s): refused = %t", name, refused)
		}
		if test.refused && err.Error() != "the document must not have more than 100000 objects and arrays" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func explains(err error, problem Problem) bool {
	var defect *Error
	return errors.As(err, &defect) && defect.Problem == problem
}

func TestCheckUsesMemoryProportionalToInput(t *testing.T) {
	const depth = 9_000
	for name, document := range map[string]string{
		"nested objects":    strings.Repeat(`{"k":`, depth) + "1" + strings.Repeat("}", depth),
		"nested arrays":     strings.Repeat("[", depth) + strings.Repeat("]", depth),
		"unterminated":      strings.Repeat("[", depth),
		"nested duplicates": strings.Repeat(`{"k":`, depth) + `{"a":1,"a":2}` + strings.Repeat("}", depth),
		"long name":         `{"` + strings.Repeat("a", depth) + `":1,"` + strings.Repeat("a", depth) + `":2}`,
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		err := Check([]byte(document))
		runtime.ReadMemStats(&after)
		if allocated, limit := after.TotalAlloc-before.TotalAlloc, uint64(100*len(document)); allocated > limit {
			t.Errorf("%s: allocated %d bytes for %d, want at most %d", name, allocated, len(document), limit)
		}
		var defect *Error
		if errors.As(err, &defect) && len(defect.Path) > maxPath {
			t.Errorf("%s: the path has %d bytes", name, len(defect.Path))
		}
	}
}

func TestCheckMatchesTokenWalk(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	for range 20_000 {
		var document strings.Builder
		writeRandomValue(random, &document, 5)
		assertMatchesTokenWalk(t, document.String())
	}
}

func FuzzCheck(f *testing.F) {
	for _, seed := range []string{`{"a":1,"a":2}`, `[{"a":[]},{"a":{}}]`, `{"\u0061":0,"a":0}`, `{"a\"":0}`, "{\"\xff\":0,\"\xfe\":0}", `{"a":1}{`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, document string) { assertMatchesTokenWalk(t, document) })
}

func assertMatchesTokenWalk(t *testing.T, document string) {
	t.Helper()
	got := Check([]byte(document))
	if !json.Valid([]byte(document)) {
		if got == nil {
			t.Fatalf("Check(%q) accepted invalid JSON", document)
		}
		return
	}
	want := walkTokens(json.NewDecoder(strings.NewReader(document)))
	if duplicate := got != nil; duplicate != want {
		t.Fatalf("Check(%q) = %v, token walk found duplicate = %t", document, got, want)
	}
}

// walkTokens is the straightforward implementation the scanner must agree with.
func walkTokens(decoder *json.Decoder) bool {
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	duplicate := false
	switch token {
	case json.Delim('{'):
		seen := map[any]bool{}
		for decoder.More() {
			name, _ := decoder.Token()
			duplicate = duplicate || seen[name]
			seen[name] = true
			duplicate = walkTokens(decoder) || duplicate
		}
		_, _ = decoder.Token()
	case json.Delim('['):
		for decoder.More() {
			duplicate = walkTokens(decoder) || duplicate
		}
		_, _ = decoder.Token()
	}
	return duplicate
}

func writeRandomValue(random *rand.Rand, document *strings.Builder, depth int) {
	names := []string{`"a"`, `"b"`, `"\u0061"`, `"a\"b"`, `"a\\"`, `"é"`, `"\u00e9"`, `""`, `"{"`, `"[,:"`, `"c"`, `"d"`}
	switch kind := random.Intn(6); {
	case kind < 2 && depth > 0:
		document.WriteByte('{')
		for i := range random.Intn(4) {
			if i > 0 {
				document.WriteString(" , ")
			}
			document.WriteString(names[random.Intn(len(names))])
			document.WriteByte(':')
			writeRandomValue(random, document, depth-1)
		}
		document.WriteByte('}')
	case kind < 4 && depth > 0:
		document.WriteByte('[')
		for i := range random.Intn(4) {
			if i > 0 {
				document.WriteByte(',')
			}
			writeRandomValue(random, document, depth-1)
		}
		document.WriteByte(']')
	default:
		scalars := []string{"1", "-2.5e3", "true", "null", `"x"`, `"a,b:{}[]"`, `"q\"uote"`, `"back\\"`}
		document.WriteString(scalars[random.Intn(len(scalars))])
	}
}

// counted needs its count, although 0 is a valid one.
type counted struct {
	Count int    `json:"count"`
	Name  string `json:"name"`
}

func (c *counted) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	type wire counted
	object := struct {
		*wire
		Count *int `json:"count"`
	}{wire: (*wire)(c)}
	if err := jsonv2.UnmarshalDecode(decoder, &object); err != nil {
		return err
	}
	if object.Count == nil {
		return IsMissing(decoder, "count")
	}
	c.Count = *object.Count
	return nil
}

type document struct {
	Common
	Name   string          `json:"name"`
	Ratio  float64         `json:"ratio"`
	On     *bool           `json:"on"`
	At     time.Time       `json:"at"`
	Data   []byte          `json:"data"`
	List   []counted       `json:"list"`
	Limits map[string]int  `json:"limits"`
	Raw    json.RawMessage `json:"raw"`
}

type Common struct {
	Limit int `json:"limit"`
}

func TestUnmarshal(t *testing.T) {
	for text, want := range map[string]Error{
		`{"name":"a","name":"b"}`:                  {Problem: Repeated, Path: "name"},
		`{"raw":{"b":[{"c":1,"c":2}]}}`:            {Problem: Repeated, Path: "raw.b[0].c"},
		`{"nome":"a"}`:                             {Problem: Unknown, Path: "nome"},
		`{"Name":"a"}`:                             {Problem: Unknown, Path: "Name"},
		`{"list":[{"count":0},{"count":0,"x":1}]}`: {Problem: Unknown, Path: "list[1].x"},
		`{"list":[{"count":0},{"name":"a"}]}`:      {Problem: Missing, Path: "list[1].count"},
		`{"list":[{"count":null}]}`:                {Problem: Missing, Path: "list[0].count"},
		`{"list":[null]}`:                          {Problem: Missing, Path: "list[0].count"},
		`{"name":1}`:                               {Problem: Mismatch, Path: "name", Want: "a string"},
		`{"limit":"1"}`:                            {Problem: Mismatch, Path: "limit", Want: "an integer"},
		`{"limit":1.5}`:                            {Problem: Mismatch, Path: "limit", Want: "an integer"},
		`{"limit":1e99}`:                           {Problem: Mismatch, Path: "limit", Want: "an integer"},
		`{"ratio":"1"}`:                            {Problem: Mismatch, Path: "ratio", Want: "a number"},
		`{"on":"yes"}`:                             {Problem: Mismatch, Path: "on", Want: "a boolean"},
		`{"list":{}}`:                              {Problem: Mismatch, Path: "list", Want: "an array"},
		`{"list":[1]}`:                             {Problem: Mismatch, Path: "list[0]", Want: "an object"},
		`{"list":[{"count":"1"}]}`:                 {Problem: Mismatch, Path: "list[0].count", Want: "an integer"},
		`{"limits":{"a/b~c":"1"}}`:                 {Problem: Mismatch, Path: "limits.a/b~c", Want: "an integer"},
		`{"at":"noon"}`:                            {Problem: Mismatch, Path: "at", Want: "a time in the format of RFC 3339, such as 2026-07-11T12:00:00Z"},
		`{"at":5}`:                                 {Problem: Mismatch, Path: "at", Want: "a time in the format of RFC 3339, such as 2026-07-11T12:00:00Z"},
		`{"data":"?"}`:                             {Problem: Mismatch, Path: "data", Want: "a string in Base64"},
		`[]`:                                       {Problem: Mismatch, Want: "an object"},
		`{"name":"a"} {}`:                          {Problem: Malformed},
		`{"name":"a"`:                              {Problem: Malformed},
		``:                                         {Problem: Malformed},
	} {
		var defect *Error
		if err := Unmarshal([]byte(text), new(document)); !errors.As(err, &defect) {
			t.Errorf("Unmarshal(%s) = %v", text, err)
		} else if defect.Problem != want.Problem || defect.Path != want.Path || defect.Want != want.Want {
			t.Errorf("Unmarshal(%s) = %+v, want %+v", text, defect, want)
		}
	}

	var decoded document
	const valid = ` {"name":"cut \ud83d","limit":2,"on":null,"data":"aGVs\nbG8=","list":[{"count":0,"name":"b"}],"raw":{ "a" : 1 }} `
	if err := Unmarshal([]byte(valid), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Name != "cut \ufffd" || decoded.Limit != 2 || decoded.On != nil || string(decoded.Data) != "hello" ||
		len(decoded.List) != 1 || decoded.List[0] != (counted{Name: "b"}) || string(decoded.Raw) != `{ "a" : 1 }` {
		t.Errorf("Unmarshal() = %+v", decoded)
	}
}

func TestErrorsReadWell(t *testing.T) {
	for text, want := range map[string]string{
		`{"list":[{"x":1,"count":1}]}`: `field "list[0].x" is not supported`,
		`{"list":[{}]}`:                `field "list[0].count" is required`,
		`{"limit":true}`:               `field "limit" must be an integer`,
		`5`:                            `the document must be an object`,
	} {
		if err := Unmarshal([]byte(text), new(document)); err == nil || err.Error() != want {
			t.Errorf("Unmarshal(%s) = %v, want %s", text, err, want)
		}
	}
	if got := (&Error{}).Predicate(); got != "is not valid JSON" {
		t.Errorf("Predicate() = %q", got)
	}
}

func TestUnmarshalKnown(t *testing.T) {
	var decoded document
	if err := UnmarshalKnown([]byte(`{"NAME":"a","more":1,"list":[{"count":3,"more":{}}]}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Name != "a" || decoded.List[0].Count != 3 {
		t.Errorf("UnmarshalKnown() = %+v", decoded)
	}
	for _, text := range []string{`{"name":"a","name":"b"}`, `{"more":{"a":1,"a":2}}`, `{"name":5}`, `{} {}`, `{`, ``, `{"list":[{}]}`} {
		if UnmarshalKnown([]byte(text), new(document)) == nil {
			t.Errorf("UnmarshalKnown(%s) succeeded", text)
		}
	}
}
