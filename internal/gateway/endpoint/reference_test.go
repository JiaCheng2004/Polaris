package endpoint

import (
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
)

func TestCheckReference(t *testing.T) {
	for _, reference := range []string{
		"", "iVBORw0KGgo=", "data:image/png;base64,iVBORw0KGgo=", " DATA:,a", "https://example.com/a.png", "HTTP://example.com:8080/a?b=s3://c",
		"https://storage.googleapis.com/public/a.png", "https://api.replicate.com.example/a.png", strings.Repeat("a", 70) + ":",
	} {
		if err := CheckReference("image", reference); err != nil {
			t.Errorf("%s: %v", reference, err)
		}
	}
	for _, reference := range []string{
		"s3://bucket/private.png", "gs://bucket/private.png", " GS://bucket/private.png", "asset://private", "file:///etc/passwd", "https:///private.png",
		"https://generativelanguage.googleapis.com/v1beta/files/abc", "https://GenerativeLanguage.googleapis.com.:443/v1beta/files/abc",
		"https://generativelanguage%2Egoogleapis.com/v1beta/files/abc", "https://api.replicate.com/v1/files/abc/download", ":private",
	} {
		err := apierror.From(CheckReference("image", reference))
		if err.Status != http.StatusBadRequest || err.Code != "media_url_not_allowed" || err.Param != "image" {
			t.Errorf("%s: %+v", reference, err)
		}
	}
}
