package conversation

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/endpoint"
	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	protocolv1 "github.com/JiaCheng2004/Polaris/internal/protocol/v1"
)

// parsed is a request that a surface has read.
type parsed struct {
	request *modality.ChatRequest
	// native is the request for a provider that speaks the format itself. It is nil if
	// the request uses a notation that only Polaris knows.
	native json.RawMessage
	// nativeOnly lists what the normalized request has lost. The request must go to a
	// provider that speaks the format itself, or to none.
	nativeOnly *apierror.APIError
}

// decoder reads a request in one of the compatibility formats. The code that reads
// an object names all members that it can have. Any other is collected with its
// path, and so is one with a value that asks for something Polaris cannot do: the
// caller learns about all of them at once, and none is dropped silently.
type decoder struct {
	source     string // the format, as translation plans name it
	rejected   []protocolv1.UnsupportedFeature
	nativeOnly []protocolv1.UnsupportedFeature
}

// value is a JSON value of a request and where it stands there.
type value struct {
	raw  json.RawMessage
	path string // such as messages[0].content; empty for the request itself
}

// fields says how to read the members of an object.
type fields map[string]func(value) error

// decode reads the body of a request.
func (d *decoder) decode(body []byte, known fields) error {
	if err := jsonstrict.Check(body); err != nil {
		field, message := endpoint.ExplainJSON(err)
		if field != "" {
			return invalid("duplicate_json_key", field, message)
		}
		return invalid("invalid_json", "", message)
	}
	if err := d.object(value{raw: body}, known); err != nil {
		return err
	}
	if len(d.rejected) > 0 {
		return d.refusal(d.rejected)
	}
	return nil
}

// lossless returns the error for a target that needs the request translated, or nil
// if translating it loses nothing.
func (d *decoder) lossless() *apierror.APIError {
	if len(d.nativeOnly) == 0 {
		return nil
	}
	return d.refusal(d.nativeOnly)
}

func (d *decoder) refusal(features []protocolv1.UnsupportedFeature) *apierror.APIError {
	return apierror.NewError(http.StatusUnprocessableEntity, "invalid_request_error", "compatibility_projection_not_supported",
		strings.TrimPrefix(features[0].Path, "request."),
		"The request contains semantics that cannot be preserved by this compatibility projection.",
	).WithDetails(map[string]any{
		"translation_plan": protocolv1.TranslationPlan{Source: d.source, Target: "polaris.interactions.v1", Rejected: features},
	})
}

func feature(v value, code, message string) protocolv1.UnsupportedFeature {
	return protocolv1.UnsupportedFeature{Path: "request." + v.path, Code: code, Message: message}
}

// reject notes that Polaris cannot do what a value asks for.
func (d *decoder) reject(v value, code, message string) {
	d.rejected = append(d.rejected, feature(v, code, message))
}

// hopeless returns the refusal once it names so much that nobody would read more.
func (d *decoder) hopeless() error {
	if len(d.rejected) < protocolv1.MaxIssues {
		return nil
	}
	return d.refusal(d.rejected)
}

// object reads the members of an object. One that is null counts as absent, because
// many clients write the options that they do not use in this way.
func (d *decoder) object(v value, known fields) error {
	if v.kind() != '{' {
		return v.mustBe("an object")
	}
	for name, raw := range jsonstrict.Members(v.raw) {
		if string(raw) == "null" {
			continue
		}
		if err := d.hopeless(); err != nil {
			return err
		}
		member := value{raw: raw, path: strings.TrimPrefix(v.path+"."+name, ".")}
		read, ok := known[name]
		if !ok {
			d.reject(member, "unsupported_field", "the compatibility projection does not define this field")
			continue
		}
		if err := read(member); err != nil {
			return err
		}
	}
	return nil
}

// list reads the elements of an array.
func (d *decoder) list(read func(value) error) func(value) error {
	return func(v value) error {
		if v.kind() != '[' {
			return v.mustBe("an array")
		}
		i := 0
		for raw := range jsonstrict.Elements(v.raw) {
			if err := d.hopeless(); err != nil {
				return err
			}
			if err := read(value{raw: raw, path: fmt.Sprintf("%s[%d]", v.path, i)}); err != nil {
				return err
			}
			i++
		}
		return nil
	}
}

// into reads a value as a whole.
func into[T any](dst *T) func(value) error {
	return func(v value) error {
		err := jsonstrict.Unmarshal(v.raw, dst)
		var defect *jsonstrict.Error
		if !errors.As(err, &defect) {
			return err
		}
		if defect.Path != "" && defect.Path[0] != '[' {
			v.path += "."
		}
		v.path += defect.Path
		return v.mustBe(cmp.Or(defect.Want, "valid"))
	}
}

// raw keeps a value as it is.
func raw(dst *json.RawMessage) func(value) error {
	return func(v value) error {
		*dst = v.raw
		return nil
	}
}

// only accepts the values that change nothing, which are given as compact JSON.
// Clients like to spell out defaults.
func (d *decoder) only(neutral ...string) func(value) error {
	return func(v value) error {
		var decoded any
		_ = json.Unmarshal(v.raw, &decoded)
		canonical, _ := json.Marshal(decoded)
		if !slices.Contains(neutral, string(canonical)) {
			d.reject(v, "unsupported_value", "the compatibility projection supports only the default of this field")
		}
		return nil
	}
}

// native accepts a member that only a provider with the same format can honor.
func (d *decoder) native(v value) error {
	d.onlyNatively(v, "native_provider_required", "only a provider that speaks this format can honor this field")
	return nil
}

// unless is native for all values but the given ones, which change nothing.
func (d *decoder) unless(neutral ...string) func(value) error {
	return func(v value) error {
		if !slices.Contains(neutral, string(v.raw)) {
			return d.native(v)
		}
		return nil
	}
}

func (d *decoder) onlyNatively(v value, code, message string) {
	if len(d.nativeOnly) < protocolv1.MaxIssues {
		d.nativeOnly = append(d.nativeOnly, feature(v, code, message))
	}
}

// skip ignores a member that was read before, or that is bookkeeping of the original
// API and says nothing to a model.
func skip(value) error { return nil }

// kind returns the first character of the value, which tells its type.
func (v value) kind() byte {
	if trimmed := bytes.TrimSpace(v.raw); len(trimmed) > 0 {
		return trimmed[0]
	}
	return 0
}

// member returns a member of an object, for a decision that has to be made before
// the object is read. It has no kind if the member is absent or null.
func (v value) member(name string) value {
	for member, raw := range jsonstrict.Members(v.raw) {
		if member == name && string(raw) != "null" {
			return value{raw: raw, path: v.path + "." + name}
		}
	}
	return value{}
}

// text returns a member that is a string, or "" if it is none.
func (v value) text(name string) string {
	var text string
	_ = json.Unmarshal(v.member(name).raw, &text)
	return text
}

func (v value) mustBe(kind string) error {
	if v.path == "" {
		return invalid("invalid_json", "", "Request body must be a JSON object.")
	}
	return invalid("invalid_json", v.path, fmt.Sprintf("Field '%s' must be %s.", v.path, kind))
}

// tokenLimit reads the largest number of tokens for the answer.
func tokenLimit(dst *int) func(value) error {
	return func(v value) error {
		if err := into(dst)(v); err != nil {
			return err
		}
		if *dst <= 0 {
			return invalid("invalid_"+v.path, v.path, fmt.Sprintf("Field '%s' must be greater than zero.", v.path))
		}
		return nil
	}
}

func (d *decoder) routing(dst **modality.RoutingOptions) func(value) error {
	return func(v value) error {
		options := new(modality.RoutingOptions)
		*dst = options
		return d.object(v, fields{
			"providers":            into(&options.Providers),
			"exclude_providers":    into(&options.ExcludeProviders),
			"capabilities":         into(&options.Capabilities),
			"statuses":             into(&options.Statuses),
			"verification_classes": into(&options.VerificationClasses),
			"prefer":               into(&options.Prefer),
			"cost_tier":            into(&options.CostTier),
			"latency_tier":         into(&options.LatencyTier),
		})
	}
}

// withoutRouting returns the request without the member that only Polaris reads, and
// without those that count as absent.
func withoutRouting(body []byte) json.RawMessage {
	document := bytes.NewBufferString("{")
	for name, raw := range jsonstrict.Members(body) {
		if name == "routing" || string(raw) == "null" {
			continue
		}
		if document.Len() > 1 {
			document.WriteByte(',')
		}
		quoted, _ := json.Marshal(name)
		document.Write(quoted)
		document.WriteByte(':')
		document.Write(raw)
	}
	document.WriteByte('}')
	return document.Bytes()
}
