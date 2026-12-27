package v1

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestClonesShareNothing(t *testing.T) {
	t.Parallel()

	checkClone[InteractionRequest](t, completeRequest)
	checkClone[InteractionResponse](t, completeResponse)
}

// checkClone overwrites all that a copy refers to. The original must stay as it was.
func checkClone[T any](t *testing.T, document string) {
	t.Helper()
	var original T
	if err := json.Unmarshal([]byte(document), &original); err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	copied := clone(original)
	if !reflect.DeepEqual(copied, original) {
		t.Errorf("the copy of %T differs", original)
	}
	overwrite(reflect.ValueOf(&copied).Elem())
	if after, err := json.Marshal(original); err != nil || string(after) != string(before) {
		t.Errorf("%T has changed with its copy (%v)\nbefore: %s\nafter:  %s", original, err, before, after)
	}
}

func overwrite(value reflect.Value) {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			overwrite(value.Elem())
		}
	case reflect.Slice:
		for index := range value.Len() {
			overwrite(value.Index(index))
		}
	case reflect.Map:
		for key, member := range value.Seq2() {
			if member.Kind() == reflect.Slice {
				overwrite(member)
			}
			value.SetMapIndex(key, reflect.Value{})
		}
	case reflect.Struct:
		for index := range value.NumField() {
			if field := value.Field(index); field.CanSet() {
				overwrite(field)
			}
		}
	default:
		value.SetZero()
	}
}
