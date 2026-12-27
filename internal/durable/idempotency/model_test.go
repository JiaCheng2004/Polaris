package idempotency

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestClaimCommandValidation(t *testing.T) {
	t.Parallel()

	command := ClaimCommand{
		RecordID:      "record",
		ProjectID:     "project",
		Operation:     "job.submit",
		Key:           "client-key",
		InputHash:     HashInput([]byte("input")),
		LeaseDuration: time.Minute,
		Retention:     24 * time.Hour,
	}
	if err := command.validate(); err != nil {
		t.Fatalf("validate() error = %v", err)
	}
	command.Retention = time.Second
	if err := command.validate(); err == nil {
		t.Fatal("expected retention shorter than lease to fail")
	}
	command.Retention = 24 * time.Hour
	command.InputHash = [32]byte{}
	if err := command.validate(); err == nil {
		t.Fatal("expected an empty canonical input hash to fail")
	}
}

func TestResultValidation(t *testing.T) {
	t.Parallel()

	valid := Result{Status: 202, Headers: []byte(`{"content-type":"application/json"}`), Body: []byte(`{"id":"job"}`)}
	if err := valid.validate(); err != nil {
		t.Fatalf("validate() error = %v", err)
	}
	invalid := valid
	invalid.Headers = []byte(`[]`)
	if err := invalid.validate(); !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("invalid headers error = %v", err)
	}
	invalid = valid
	invalid.Headers = []byte(`{"content-type":"application/json","content-type":"text/plain"}`)
	if err := invalid.validate(); !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("duplicate headers error = %v", err)
	}
	invalid = valid
	invalid.Headers = headersOfSize(maxResponseHeaderJSONBytes - jsonbSpacesPerMember + 1)
	if err := invalid.validate(); !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("oversized headers error = %v", err)
	}
	largest := valid
	largest.Headers = headersOfSize(maxResponseHeaderJSONBytes - jsonbSpacesPerMember)
	if err := largest.validate(); err != nil {
		t.Fatalf("largest headers error = %v", err)
	}
	invalid = valid
	invalid.Body = make([]byte, maxResponseBodyBytes+1)
	if err := invalid.validate(); !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("oversized body error = %v", err)
	}
}

func headersOfSize(size int) []byte {
	return []byte(`{"x":"` + strings.Repeat("a", size-len(`{"x":""}`)) + `"}`)
}

func TestHashInput(t *testing.T) {
	t.Parallel()

	if HashInput([]byte("one")) == HashInput([]byte("two")) {
		t.Fatal("different inputs must not share a hash")
	}
}
