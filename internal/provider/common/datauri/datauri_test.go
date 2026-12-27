package datauri

import (
	"encoding/base64"
	"testing"
)

func TestParse(t *testing.T) {
	for name, tc := range map[string]struct {
		uri, mediaType, content string
	}{
		"base64":              {"data:image/png;base64,aGk=", "image/png", "hi"},
		"without padding":     {"data:image/png;base64,aGk", "image/png", "hi"},
		"escaped padding":     {"data:image/png;base64,aGk%3D", "image/png", "hi"},
		"URL-safe alphabet":   {"data:image/png;base64,-_-_", "image/png", "\xfb\xff\xbf"},
		"upper case":          {"DATA:IMAGE/PNG;BASE64,aGk=", "image/png", "hi"},
		"extra parameters":    {"data:text/plain;charset=utf-8;base64,aGk=", "text/plain", "hi"},
		"escaped text":        {"data:text/plain,a%20b%2Cc", "text/plain", "a b,c"},
		"no media type":       {"data:,hi", "", "hi"},
		"base64 without type": {"data:;base64,aGk=", "", "hi"},
	} {
		t.Run(name, func(t *testing.T) {
			mediaType, encoded, err := Parse(tc.uri)
			if err != nil {
				t.Fatal(err)
			}
			content, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				t.Fatalf("result is not standard base64: %v", err)
			}
			if mediaType != tc.mediaType || string(content) != tc.content {
				t.Fatalf("Parse() = %q, %q", mediaType, content)
			}
		})
	}
	for name, uri := range map[string]string{
		"empty":            "",
		"remote":           "https://example.com/a.png",
		"no comma":         "data:image/png;base64",
		"no content":       "data:image/png;base64,",
		"bad base64":       "data:image/png;base64,@@@",
		"bad escape":       "data:text/plain,%zz",
		"bad media type":   "data:image/;base64,aGk=",
		"truncated scheme": "data",
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := Parse(uri); err == nil {
				t.Fatal("malformed URI was accepted")
			}
		})
	}
}

func FuzzParse(f *testing.F) {
	f.Add("data:image/png;base64,aGk=")
	f.Add("data:,%")
	f.Fuzz(func(t *testing.T, uri string) {
		if _, encoded, err := Parse(uri); err == nil {
			if _, err := base64.StdEncoding.DecodeString(encoded); err != nil {
				t.Fatalf("Parse(%q) returned invalid base64", uri)
			}
		}
	})
}
