package config

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/wildcard"
)

// decoder fills Go values from a document. It records every problem in the
// report and leaves the value of an affected setting unchanged.
type decoder struct {
	report  *report
	lenient bool
}

// decode reads the value of the setting at path into target, which must be
// settable. Values that the document does not mention keep their content.
func (d *decoder) decode(path string, value *node, target reflect.Value) {
	if d.report.unusable[path] {
		return
	}
	d.report.place(path, value.at)
	if raw, ok := target.Addr().Interface().(**node); ok {
		*raw = value
		return
	}
	switch target.Kind() {
	case reflect.Struct:
		d.decodeStruct(path, value, keysOf(target.Type()), target)
	case reflect.Map:
		if !d.expect(path, value, mapNode) {
			return
		}
		if target.IsNil() {
			target.Set(reflect.MakeMapWithSize(target.Type(), len(value.fields)))
		}
		for key, field := range value.fields {
			element := reflect.New(target.Type().Elem()).Elem()
			d.decode(join(path, key), field, element)
			target.SetMapIndex(reflect.ValueOf(key), element)
		}
	case reflect.Slice:
		if !d.expect(path, value, listNode) {
			return
		}
		target.Set(reflect.MakeSlice(target.Type(), len(value.items), len(value.items)))
		for index, element := range value.items {
			d.decode(item(path, index), element, target.Index(index))
		}
	default:
		if !d.expect(path, value, scalarNode) {
			return
		}
		if err := setScalar(target, value); err != nil {
			d.report.fail(path, value.at, "%v", err)
		}
	}
}

// decodeStruct reads a map into the struct fields that keys points to. For a
// field in a nested map, such as credentials.api_key, target stays the same and
// keys becomes the keys of the nested map.
func (d *decoder) decodeStruct(path string, value *node, keys *keySet, target reflect.Value) {
	if !d.expect(path, value, mapNode) {
		return
	}
	for key, field := range value.fields {
		at := join(path, key)
		next, known := keys.nested[key]
		switch {
		case d.retired(at, field):
		case !known:
			d.unknown(path, field, key, keys)
		case next.field != nil:
			d.decode(at, field, target.FieldByIndex(next.field))
		default:
			d.report.place(at, field.at)
			d.decodeStruct(at, field, next, target)
		}
	}
}

func (d *decoder) expect(path string, value *node, kind nodeKind) bool {
	if value.kind != kind {
		d.report.fail(path, value.at, "must be a %s, not a %s", kind, value.kind)
		return false
	}
	return true
}

func (d *decoder) unknown(section string, value *node, key string, keys *keySet) {
	similar := didYouMean(key, slices.Collect(maps.Keys(keys.nested)))
	path := join(section, key)
	if similar == "" && strings.HasSuffix(section, ".credentials") {
		path = join(section, "?") // the key can be the secret, in the wrong place
	}
	if d.lenient {
		d.report.place(path, value.at)
		d.report.warn(path, "is not a known setting and is ignored")
		return
	}
	d.report.fail(path, value.at, "is not a known setting%s", similar)
}

// retiredSetting is a setting that earlier versions accepted and nothing reads.
type retiredSetting struct {
	path string
	// harmless is the value that the examples used, which asked for nothing.
	harmless string
	advice   string
}

var retiredSettings = []retiredSetting{
	{"runtime.auth.admin_key_hash", "", "use bootstrap_admin_key_hash"},
	{"runtime.auth.external.cache_ttl", "0s", "the signature of every request is checked"},
	{"runtime.tools.local", "", "the built-in tools are always available"},
	{"runtime.files.understanding", "", "models that can read a file get the file itself"},
	{"runtime.cache.rate_limit.window", "", "the window of a limit always slides"},
	{"runtime.cache.response_cache.semantic.embedder", "registry", "embedding_model selects the model"},
	{"runtime.guardrails.policies[*].match.modality", "chat", "guardrails apply to chat only"},
	{"providers.*.transport.retry.backoff", "", "the pauses always grow exponentially"},
	{"routing.fallbacks[*].on", "", "a fallback follows every failure that another model may not have"},
}

// retired handles a setting that no longer exists. A value that asked for
// something is an error, because the operator relies on a setting without
// effect. The harmless value only gives a warning.
func (d *decoder) retired(path string, value *node) bool {
	for _, setting := range retiredSettings {
		if !wildcard.Match(setting.path, path) {
			continue
		}
		if d.lenient || (value.text == setting.harmless && len(value.items)+len(value.fields) == 0) {
			d.report.place(path, value.at)
			d.report.warn(path, "has no effect and can be removed: %s", setting.advice)
		} else {
			d.report.fail(path, value.at, "is no longer a setting: %s", setting.advice)
		}
		return true
	}
	return false
}

// keySet describes the keys of a map. Each key leads to a struct field or to a
// nested map with keys of its own.
type keySet struct {
	field  []int
	nested map[string]*keySet
}

// keysOf reads the yaml tags of a struct, including embedded ones. Fields
// without a tag cannot be set in YAML.
func keysOf(structType reflect.Type) *keySet {
	root := &keySet{nested: map[string]*keySet{}}
	for _, field := range reflect.VisibleFields(structType) {
		tag := field.Tag.Get("yaml")
		if tag == "" || tag == "-" {
			continue
		}
		keys := root
		for name := range strings.SplitSeq(tag, ".") {
			if keys.nested[name] == nil {
				keys.nested[name] = &keySet{nested: map[string]*keySet{}}
			}
			keys = keys.nested[name]
		}
		keys.field = field.Index
	}
	return root
}
