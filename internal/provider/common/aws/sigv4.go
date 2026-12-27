package aws

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const signatureAlgorithm = "AWS4-HMAC-SHA256"

// Signer authenticates requests with AWS Signature Version 4.
type Signer struct {
	Service         string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string // only for temporary credentials
}

// Sign adds the signature to the headers of a request with the given body. It
// covers every header that is already present, so it has to run last.
func (s Signer) Sign(req *http.Request, body []byte, now time.Time) {
	timestamp := now.UTC().Format("20060102T150405Z")
	bodyHash := hashHex(body)
	req.Header.Set("X-Amz-Date", timestamp)
	req.Header.Set("X-Amz-Content-Sha256", bodyHash)
	if s.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", s.SessionToken)
	}

	headers := map[string]string{"host": req.URL.Host}
	for name, values := range req.Header {
		trimmed := make([]string, len(values))
		for index, value := range values {
			trimmed[index] = strings.Join(strings.Fields(value), " ")
		}
		headers[strings.ToLower(name)] = strings.Join(trimmed, ",")
	}
	// Proxies may rewrite the user agent, and a signature cannot cover itself.
	delete(headers, "user-agent")
	delete(headers, "authorization")
	names := slices.Sorted(maps.Keys(headers))
	var canonicalHeaders strings.Builder
	for _, name := range names {
		canonicalHeaders.WriteString(name + ":" + headers[name] + "\n")
	}
	signedHeaders := strings.Join(names, ";")

	canonicalRequest := strings.Join([]string{
		req.Method, canonicalPath(req.URL), canonicalQuery(req.URL), canonicalHeaders.String(), signedHeaders, bodyHash,
	}, "\n")
	date := timestamp[:len("20060102")]
	scope := strings.Join([]string{date, s.Region, s.Service, "aws4_request"}, "/")
	key := []byte("AWS4" + s.SecretAccessKey)
	for _, part := range []string{date, s.Region, s.Service, "aws4_request"} {
		key = authenticate(key, part)
	}
	signature := authenticate(key, strings.Join([]string{signatureAlgorithm, timestamp, scope, hashHex([]byte(canonicalRequest))}, "\n"))

	req.Header.Set("Authorization", signatureAlgorithm+" Credential="+s.AccessKeyID+"/"+scope+
		", SignedHeaders="+signedHeaders+", Signature="+hex.EncodeToString(signature))
}

// canonicalPath escapes the path a second time. Every AWS service except S3
// expects that, so a model named "nova-lite-v1:0" fails without it.
func canonicalPath(target *url.URL) string {
	segments := strings.Split(target.EscapedPath(), "/")
	for index, segment := range segments {
		segments[index] = url.QueryEscape(segment)
	}
	if path := strings.Join(segments, "/"); path != "" {
		return path
	}
	return "/"
}

func canonicalQuery(target *url.URL) string {
	query := target.Query()
	for _, values := range query {
		slices.Sort(values)
	}
	return strings.ReplaceAll(query.Encode(), "+", "%20")
}

func authenticate(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return mac.Sum(nil)
}

func hashHex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
