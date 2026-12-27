package audiohelper

import (
	"errors"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

func TestContainedTurnsPanicsIntoErrors(t *testing.T) {
	err := Contained("Example", func() error { panic("secret detail") })
	var reported *apierror.APIError
	if !errors.As(err, &reported) || reported.Code != "provider_invalid_response" {
		t.Fatalf("error = %#v", err)
	}
	if strings.Contains(reported.Message, "secret") {
		t.Fatalf("the panic value reaches the client: %q", reported.Message)
	}
}

func TestContainedPassesResultsThrough(t *testing.T) {
	failure := errors.New("expected")
	if err := Contained("Example", func() error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("error = %v", err)
	}
	if err := Contained("Example", func() error { return nil }); err != nil {
		t.Fatalf("error = %v", err)
	}
}
