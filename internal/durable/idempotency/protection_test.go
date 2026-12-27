package idempotency

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/identity"
)

func TestProtectedResultRoundTripAndBinding(t *testing.T) {
	t.Parallel()
	// Surrounding space in the active ID must not select a missing pepper.
	peppers := identity.PepperSet{ActiveID: " primary ", Values: map[string][]byte{
		"primary": bytes.Repeat([]byte{0x42}, 32),
	}}
	claim := Claim{
		Record:  Record{ID: "record", ProjectID: "project", Operation: "/v1/api-keys"},
		KeyHash: HashInput([]byte("key")), InputHash: HashInput([]byte("input")),
	}
	result := Result{Status: 201, Headers: json.RawMessage(`{"Content-Type":"application/json"}`), Body: []byte(`{"key":"secret"}`)}
	protected, err := ProtectResult(bytes.NewReader(bytes.Repeat([]byte{0x31}, 12)), peppers, claim, result)
	if err != nil {
		t.Fatalf("ProtectResult() error = %v", err)
	}
	if bytes.Contains(protected.Body, []byte("secret")) || protected.BodyEncoding != BodyEncodingAES256GCMV1 {
		t.Fatalf("protected result retained plaintext: %#v", protected)
	}
	if protected.BodyKeyID != "primary" {
		t.Fatalf("BodyKeyID = %q, want primary", protected.BodyKeyID)
	}
	if _, err := OpenResult(identity.PepperSet{Values: map[string][]byte{"primary": nil}}, claim, protected); err == nil {
		t.Fatal("the result was sealed without a pepper")
	}
	opened, err := OpenResult(peppers, claim, protected)
	if err != nil || !bytes.Equal(opened.Body, result.Body) {
		t.Fatalf("OpenResult() = %q, %v", opened.Body, err)
	}
	tampered := claim
	tampered.Record.ProjectID = "other-project"
	if _, err := OpenResult(peppers, tampered, protected); err == nil {
		t.Fatal("OpenResult accepted a result transplanted to another project")
	}
}
