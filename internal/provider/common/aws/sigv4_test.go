package aws

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The signatures come from the official SDK, aws-sdk-go-v2/aws/signer/v4. Only
// the server can tell a wrong signature from a right one, so nothing less than
// a comparison with that implementation is evidence.
func TestSignMatchesTheOfficialSDK(t *testing.T) {
	now := time.Date(2026, time.April, 22, 18, 30, 0, 0, time.UTC)
	for path, signature := range map[string]string{
		"/model/amazon.nova-2-lite-omni-v1/converse": "108ee88d0929cab68787938447c0e8b2200108e9c51959443f325d4ab30b352b",
		"/model/amazon.nova-2-lite-v1:0/converse":    "177e6f26eb2240955f172f3c9e21c5d23d5faed935adbbdf2f54623616bdb799",
		"/model/amazon.titan-embed-text-v2:0/invoke": "7950e7b6b20261f7895251e2bda48ba2bfd372b3fbdda68fdbc2f59660678bcc",
	} {
		req, err := http.NewRequest(http.MethodPost, "https://bedrock-runtime.us-east-1.amazonaws.com"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "not signed")
		signer := Signer{Service: "bedrock", Region: "us-east-1", AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "secret", SessionToken: "session-token"}
		// Signing again replaces the first signature instead of covering it.
		signer.Sign(req, []byte(`{"messages":[]}`), now.Add(-time.Hour))
		signer.Sign(req, []byte(`{"messages":[]}`), now)
		want := "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/20260422/us-east-1/bedrock/aws4_request, " +
			"SignedHeaders=accept;content-type;host;x-amz-content-sha256;x-amz-date;x-amz-security-token, Signature=" + signature
		if got := req.Header.Get("Authorization"); got != want {
			t.Errorf("%s: Authorization =\n%s\nwant\n%s", path, got, want)
		}
	}
}

func TestSignWithoutSessionToken(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	Signer{Service: "bedrock", Region: "us-east-1", AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "secret"}.Sign(req, nil, time.Now())
	if _, sent := req.Header["X-Amz-Security-Token"]; sent || strings.Contains(req.Header.Get("Authorization"), "security-token") {
		t.Errorf("headers = %v, want no session token", req.Header)
	}
}

func TestCanonicalURL(t *testing.T) {
	for raw, want := range map[string][2]string{
		"https://example.com":                         {"/", ""},
		"https://example.com/":                        {"/", ""},
		"https://example.com/model/a:b/converse":      {"/model/a%3Ab/converse", ""},
		"https://example.com/model/a%2Fb/converse":    {"/model/a%252Fb/converse", ""},
		"https://example.com/x?b=2&a=2&a=1&c=d e&f=~": {"/x", "a=1&a=2&b=2&c=d%20e&f=~"},
	} {
		target, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if path, query := canonicalPath(target), canonicalQuery(target); path != want[0] || query != want[1] {
			t.Errorf("%s: canonical path %q and query %q, want %q", raw, path, query, want)
		}
	}
}
