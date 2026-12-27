package audit

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEventNormalizeRequiresObjectMetadata(t *testing.T) {
	t.Parallel()

	valid := Event{OrganizationID: "organization", ProjectID: "project", Kind: "created", ResourceType: "resource", ResourceID: "id"}
	if err := valid.normalize(); err != nil || valid.ID == "" || valid.CreatedAt.IsZero() || string(valid.Metadata) != "{}" {
		t.Fatalf("normalize(valid) = %#v, %v", valid, err)
	}
	invalid := valid
	invalid.Metadata = json.RawMessage(`[]`)
	if err := invalid.normalize(); err == nil {
		t.Fatal("normalize accepted non-object metadata")
	}
	oversized := valid
	oversized.Metadata = json.RawMessage(`{"value":"` + strings.Repeat("x", MaxMetadataBytes) + `"}`)
	if err := oversized.normalize(); err == nil {
		t.Fatal("normalize accepted oversized metadata")
	}
	longKind := valid
	longKind.Kind = strings.Repeat("k", maxKindChars+1)
	if err := longKind.normalize(); err == nil {
		t.Fatal("normalize accepted an oversized event kind")
	}
}
