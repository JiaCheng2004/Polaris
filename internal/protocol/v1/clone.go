package v1

import "reflect"

// clone returns a copy of value that shares no memory with it, so that neither the
// owner of an event nor the owner of a response can change what a reducer holds.
func clone[T any](value T) T {
	detach(reflect.ValueOf(&value).Elem())
	return value
}

// detach replaces all that value refers to by copies. It leaves out unexported fields,
// which only time.Time has here.
func detach(value reflect.Value) {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			target := reflect.New(value.Type().Elem())
			target.Elem().Set(value.Elem())
			detach(target.Elem())
			value.Set(target)
		}
	case reflect.Slice:
		if !value.IsNil() {
			elements := reflect.MakeSlice(value.Type(), value.Len(), value.Len())
			reflect.Copy(elements, value)
			value.Set(elements)
			if value.Type().Elem().Kind() == reflect.Struct {
				for index := range value.Len() {
					detach(value.Index(index))
				}
			}
		}
	case reflect.Map:
		if !value.IsNil() {
			members := reflect.MakeMapWithSize(value.Type(), value.Len())
			for key, member := range value.Seq2() {
				detached := reflect.New(member.Type()).Elem()
				detached.Set(member)
				detach(detached)
				members.SetMapIndex(key, detached)
			}
			value.Set(members)
		}
	case reflect.Struct:
		for index := range value.NumField() {
			if field := value.Field(index); field.CanSet() {
				detach(field)
			}
		}
	}
}
