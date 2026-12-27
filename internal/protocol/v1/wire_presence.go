package v1

import (
	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/JiaCheng2004/Polaris/internal/jsonstrict"
)

// Some members must be there although their zero value means something. The types that
// have one decode themselves, so that an absent member, or one that is null, cannot be
// taken for zero. Whether unknown members are an error is up to the caller's options.

// decodeRequired decodes an object. A field of it named member hides the one of the
// same name in the type itself, and is copied from there.
func decodeRequired[T any](decoder *jsontext.Decoder, object any, name string, member **T, dst *T) error {
	if err := json.UnmarshalDecode(decoder, object); err != nil {
		return err
	}
	if *member == nil {
		return jsonstrict.IsMissing(decoder, name)
	}
	*dst = **member
	return nil
}

// UnmarshalJSONFrom refuses a delta without its sequence number.
func (d *BlobDelta) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	type wire BlobDelta
	*d = BlobDelta{}
	object := struct {
		*wire
		Sequence *uint64 `json:"sequence"`
	}{wire: (*wire)(d)}
	return decodeRequired(decoder, &object, "sequence", &object.Sequence, &d.Sequence)
}

// UnmarshalJSONFrom refuses an event without its sequence number.
func (e *Event) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	type wire Event
	*e = Event{}
	object := struct {
		*wire
		Sequence *uint64 `json:"sequence"`
	}{wire: (*wire)(e)}
	return decodeRequired(decoder, &object, "sequence", &object.Sequence, &e.Sequence)
}

// UnmarshalJSONFrom refuses a call without its index.
func (c *FunctionCall) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	type wire FunctionCall
	*c = FunctionCall{}
	object := struct {
		*wire
		Index *int `json:"index"`
	}{wire: (*wire)(c)}
	return decodeRequired(decoder, &object, "index", &object.Index, &c.Index)
}

// UnmarshalJSONFrom refuses a response without its decision.
func (m *MCPApprovalResponse) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	type wire MCPApprovalResponse
	*m = MCPApprovalResponse{}
	object := struct {
		*wire
		Approved *bool `json:"approved"`
	}{wire: (*wire)(m)}
	return decodeRequired(decoder, &object, "approved", &object.Approved, &m.Approved)
}

// UnmarshalJSONFrom refuses a record that does not say whether it is billed.
func (r *UsageRecord) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	type wire UsageRecord
	*r = UsageRecord{}
	object := struct {
		*wire
		Billable *bool `json:"billable"`
	}{wire: (*wire)(r)}
	return decodeRequired(decoder, &object, "billable", &object.Billable, &r.Billable)
}
