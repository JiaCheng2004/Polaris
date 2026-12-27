package v1

import (
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/contracttest"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

// A rule is a change to a valid document, and all problems that have to be reported then.
type rule struct {
	// at is the place of the change, such as input.0.message.role. With a + at its end,
	// the members of value are added to the object there; those that are null are removed.
	at string
	// value is the new value, as JSON. Without one, the member is removed.
	value string
	// problems lists the code of each problem, behind its place if that is another one.
	// The place of the document itself is +.
	problems string
}

// checkRules compares the validation of a type with rules, and the rules with the schema
// that describes the type in the contract. The contract cannot state the rules in beyond.
func checkRules[T interface{ Validate() error }](t *testing.T, root, schema, document string, stated, beyond []rule) {
	t.Helper()
	if problems, inContract := judge[T](t, root, schema, document, rule{at: "+", value: "{}"}); problems != "" || inContract != nil {
		t.Fatalf("the document itself has problems: %s\n%v", problems, inContract)
	}
	for _, rule := range stated {
		problems, inContract := judge[T](t, root, schema, document, rule)
		if problems != rule.problems {
			t.Errorf("%s = %s\nproblems: %s\nwant:     %s", rule.at, rule.value, problems, rule.problems)
		}
		if (inContract == nil) != (rule.problems == "") {
			t.Errorf("%s = %s\nwant:     %s\ncontract: %v", rule.at, rule.value, rule.problems, inContract)
		}
	}
	for _, rule := range beyond {
		problems, inContract := judge[T](t, root, schema, document, rule)
		if problems != rule.problems {
			t.Errorf("%s = %s\nproblems: %s\nwant:     %s", rule.at, rule.value, problems, rule.problems)
		}
		if inContract != nil {
			t.Errorf("%s = %s\nis stated by the contract: %v", rule.at, rule.value, inContract)
		}
	}
}

var listIndex = regexp.MustCompile(`\[(\d+)\]`)

func judge[T interface{ Validate() error }](t *testing.T, root, schema, document string, rule rule) (problems string, inContract error) {
	t.Helper()
	changed := changed(t, document, rule)
	var value T
	if err := jsonstrict.Unmarshal(changed, &value); err != nil {
		return "unreadable: " + err.Error(), contracttest.Value(schema, changed)
	}
	return rule.found(root, value.Validate()), contracttest.Value(schema, changed)
}

// found lists the problems like the rules do.
func (r rule) found(root string, err error) string {
	var invalid *ValidationError
	if !errors.As(err, &invalid) {
		return ""
	}
	var found []string
	for _, issue := range invalid.Issues {
		place := listIndex.ReplaceAllString(strings.TrimPrefix(strings.TrimPrefix(issue.Path, root), "."), ".$1")
		switch place {
		case strings.TrimSuffix(strings.TrimSuffix(r.at, "+"), "."):
			found = append(found, issue.Code)
		case "":
			found = append(found, "+ "+issue.Code)
		default:
			found = append(found, place+" "+issue.Code)
		}
	}
	return strings.Join(found, ", ")
}

func changed(t *testing.T, document string, rule rule) []byte {
	t.Helper()
	var tree, value any
	if err := json.Unmarshal([]byte(document), &tree); err != nil {
		t.Fatalf("%v in %s", err, document)
	}
	if rule.value != "" {
		if err := json.Unmarshal([]byte(rule.value), &value); err != nil {
			t.Fatalf("%s: %v in %s", rule.at, err, rule.value)
		}
	}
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
		object := parent.(map[string]any)
		maps.Copy(object, value.(map[string]any))
		maps.DeleteFunc(object, func(_ string, member any) bool { return member == nil })
	}
	encoded, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
