package transport

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

type responseMarkerReader struct {
	io.Reader
	failure error
}

func (r *responseMarkerReader) MarkProviderResponseFailure(err error) { r.failure = err }

// A provider that sends something unusable has failed, although its status was 200.
func TestUnusableResponses(t *testing.T) {
	const limit = 32
	fits := `{"text":"` + strings.Repeat("x", limit-len(`{"text":""}`)) + `"}`
	broken := errors.New("connection reset")
	for name, test := range map[string]struct {
		body   io.Reader
		length int64
		want   string // the code of the failure
		detail string // in the log
	}{
		"as large as permitted":  {strings.NewReader(fits), limit, "", ""},
		"of unknown length":      {strings.NewReader(fits), -1, "", ""},
		"too large":              {strings.NewReader(fits + " "), -1, "provider_response_too_large", ""},
		"announced as too large": {strings.NewReader(`{}`), limit + 1, "provider_response_too_large", ""},
		"not JSON":               {strings.NewReader("<html>"), -1, "provider_invalid_response", "invalid character '<'"},
		"empty":                  {strings.NewReader(""), 0, "provider_invalid_response", "unexpected end of JSON input"},
		"repeated name":          {strings.NewReader(`{"id":"a","id":"b"}`), -1, "provider_invalid_response", "duplicate object member name"},
		"text behind":            {strings.NewReader(`{}{}`), -1, "provider_invalid_response", "after top-level value"},
		"broken off":             {io.MultiReader(strings.NewReader(`{"text"`), iotest.ErrReader(broken)), -1, "provider_invalid_response", "connection reset"},
	} {
		reader := &responseMarkerReader{Reader: test.body}
		var decoded map[string]any
		err := DecodeJSONResponse(reader, test.length, limit, &decoded, "Example")
		if test.want == "" {
			if err != nil || reader.failure != nil {
				t.Errorf("%s: %v, marked %v", name, err, reader.failure)
			}
			continue
		}
		failure, _ := errors.AsType[*apierror.APIError](err)
		if failure == nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if failure.Code != test.want || !strings.Contains(failure.Upstream, test.detail) || strings.Contains(failure.Message, test.detail) != (test.detail == "") {
			t.Errorf("%s: %v, detail %q", name, err, failure.Upstream)
		}
		if reader.failure != err {
			t.Errorf("%s: the attempt was marked with %v", name, reader.failure)
		}
	}
}
