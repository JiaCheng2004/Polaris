package jsonstrict

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func members(object string) (found []string) {
	for name, value := range Members([]byte(object)) {
		found = append(found, name+"="+string(value))
	}
	return found
}

func TestMembers(t *testing.T) {
	for object, want := range map[string][]string{
		`{}`:                        nil,
		" \n{ } ":                   nil,
		`{"a":1}`:                   {"a=1"},
		`{"a":1,"b":null,"c":-2e3}`: {"a=1", "b=null", "c=-2e3"},
		" { \"a\" : \"x,}\" ,\n\"b\": [1, {\"c\":\"]\"}] , \"d\":{} } ": {`a="x,}"`, `b=[1, {"c":"]"}]`, "d={}"},
		`{"a\"b":"\\","\u0061":"\""}`:                                   {`a"b="\\"`, `a="\""`},
		`{"":true}`:                                                     {"=true"},
		`[1]`:                                                           nil,
		`"{}"`:                                                          nil,
		`null`:                                                          nil,
		``:                                                              nil,
	} {
		if got := members(object); !slices.Equal(got, want) {
			t.Errorf("Members(%s) = %q, want %q", object, got, want)
		}
	}
}

func TestElements(t *testing.T) {
	for array, want := range map[string][]string{
		`[]`:                      nil,
		` [ ] `:                   nil,
		`[1,"a,]",[2,3],{"b":4}]`: {"1", `"a,]"`, "[2,3]", `{"b":4}`},
		" [ true ,\tnull ] ":      {"true", "null"},
		`{"a":1}`:                 nil,
		``:                        nil,
	} {
		var got []string
		for element := range Elements([]byte(array)) {
			got = append(got, string(element))
		}
		if !slices.Equal(got, want) {
			t.Errorf("Elements(%s) = %q, want %q", array, got, want)
		}
	}
}

func TestSplittingCanStopEarly(t *testing.T) {
	for name := range Members([]byte(`{"a":1,"b":2}`)) {
		if name != "a" {
			t.Fatalf("read %q after the loop ended", name)
		}
		break
	}
	for element := range Elements([]byte(`[1,2]`)) {
		if string(element) != "1" {
			t.Fatalf("read %s after the loop ended", element)
		}
		break
	}
}

// Appending to a value must not overwrite what follows it in the document.
func TestValuesCannotGrowIntoTheDocument(t *testing.T) {
	document := []byte(`{"a":[1],"b":2}`)
	for _, value := range Members(document) {
		_ = append(value, "!!!!"...)
	}
	if string(document) != `{"a":[1],"b":2}` {
		t.Fatalf("document = %s", document)
	}
}

// rebuild reads a document through Members and Elements only.
func rebuild(value []byte) any {
	switch value[0] {
	case '{':
		object := map[string]any{}
		for name, member := range Members(value) {
			object[name] = rebuild(member)
		}
		return object
	case '[':
		array := []any{}
		for element := range Elements(value) {
			array = append(array, rebuild(element))
		}
		return array
	default:
		scalar, err := decodeAny(value)
		if err != nil {
			return fmt.Sprintf("invalid scalar %q", value)
		}
		return scalar
	}
}

// decodeAny keeps numbers as they are written, whatever their size.
func decodeAny(document []byte) (value any, err error) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	return value, decoder.Decode(&value)
}

func FuzzSplitAgreesWithEncodingJSON(f *testing.F) {
	for _, seed := range []string{
		`{"a":[1,{"b":"c\\\""}],"d":{}}`, ` [ [ ] , { } , "\u007d" , -1.5e+3 ] `, `{"a":"b"}`, `"text"`, `[[[[]]]]`, "{\"\xff\":1}",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, document []byte) {
		if Check(document) != nil {
			t.Skip()
		}
		want, err := decodeAny(document)
		if err != nil {
			t.Fatalf("accepted %q: %v", document, err)
		}
		if got := rebuild(bytes.TrimSpace(document)); !reflect.DeepEqual(got, want) {
			t.Fatalf("read %#v from %q, want %#v", got, document, want)
		}
	})
}

func BenchmarkMembersOfLargeValue(b *testing.B) {
	document := []byte(`{"messages":[{"content":[{"image_url":{"url":"data:image/png;base64,` + strings.Repeat("QUJD", 1<<18) + `"}}]}]}`)
	b.SetBytes(int64(len(document)))
	b.ReportAllocs()
	for b.Loop() {
		for range Members(document) {
			continue
		}
	}
}
