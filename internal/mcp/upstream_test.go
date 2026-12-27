package mcp

import (
	"fmt"
	"path"
	"strings"
	"testing"
)

func TestCheckUpstreamURL(t *testing.T) {
	for _, address := range []string{"https://tools.example", "http://10.0.0.1:8080/mcp/", "https://tools.example/a%2Fb"} {
		if err := CheckUpstreamURL(address); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	for _, address := range []string{
		"", "tools.example/mcp", "/mcp", "ftp://tools.example/mcp", "https://", "https:///mcp", "https://tools.example/%zz",
		"https://user@tools.example/mcp", "https://user:secret@tools.example/mcp",
		"https://tools.example/mcp?key=secret", "https://tools.example/mcp?", "https://tools.example/mcp#part",
	} {
		if err := CheckUpstreamURL(address); err == nil {
			t.Errorf("%q was accepted", address)
		}
	}
}

func TestCheckUpstreamHeaders(t *testing.T) {
	many := map[string]string{}
	for i := range maxUpstreamHeaders {
		many[fmt.Sprintf("X-%d", i)] = strings.Repeat("x", 900)
	}
	for _, headers := range []map[string]string{nil, {"Authorization": "Bearer x", "x-tenant": ""}, {"X": strings.Repeat("x", maxUpstreamHeaderBytes)}, many} {
		if err := CheckUpstreamHeaders(headers); err != nil {
			t.Errorf("%d headers: %v", len(headers), err)
		}
	}
	tooMany := map[string]string{"X-More": ""}
	tooLarge := map[string]string{}
	for i := range maxUpstreamHeaders {
		tooMany[fmt.Sprintf("X-%d", i)] = ""
		tooLarge[fmt.Sprintf("X-%d", i)] = strings.Repeat("x", 1<<10)
	}
	for want, headers := range map[string][]map[string]string{
		"more than 32 entries": {tooMany},
		"valid HTTP headers":   {{"": "x"}, {"a b": "x"}, {"X": "a\nb"}, {"X\r\nY": "x"}},
		"to the connection":    {{"host": "x"}, {"Transfer-Encoding": "chunked"}, {"connection": "close"}},
		"to the protocol":      {{"MCP-Protocol-Version": ProtocolVersionLatest}, {"mcp-param-tenant": "x"}},
		"twice":                {{"X-Key": "a", "x-key": "b"}},
		"so large":             {{"X": strings.Repeat("x", maxUpstreamHeaderBytes+1)}, tooLarge},
	} {
		for _, header := range headers {
			if err := CheckUpstreamHeaders(header); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%d headers: %v, want %q", len(header), err, want)
			}
		}
	}
}

func TestUpstreamURL(t *testing.T) {
	const base = "https://tools.example/tenant-a/mcp"
	for _, test := range []struct{ base, path, want string }{
		{base, "", base},
		{base, "/", base + "/"},
		{base, "/rpc", base + "/rpc"},
		{base, "rpc", base + "/rpc"},
		{base, "/a/b.c/~d_e-f/", base + "/a/b.c/~d_e-f/"},
		{base, "/a:b@c=d+e,f", base + "/a:b@c=d+e,f"},
		{base, "/...", base + "/..."},
		{base + "/", "", base + "/"},
		{base + "/", "/rpc", base + "/rpc"},
		{"https://tools.example", "/rpc", "https://tools.example/rpc"},
		{"https://tools.example/a%2Fb/", "/rpc", "https://tools.example/a%2Fb/rpc"},
		{base + "?key=1", "/rpc", base + "/rpc?key=1"},
	} {
		got, err := UpstreamURL(test.base, test.path)
		if err != nil || got.String() != test.want {
			t.Errorf("UpstreamURL(%q, %q) = %v, %v, want %s", test.base, test.path, got, err, test.want)
		}
	}
	for _, path := range []string{
		"/../../admin", "/..", "/.", "/a/../b", "/a/..", "..", "/%2e%2e/admin", "/%2E./admin", "/a%2f..", "//evil.example", "/a//b", "//",
		`/..\admin`, `/a\..\..\admin`, "/..;/admin", "/a?admin=1", "/a#b", "/a b", "/a\x00", "/a\nb", "/\u2024\u2024/admin", "/é",
	} {
		if got, err := UpstreamURL(base, path); err == nil {
			t.Errorf("UpstreamURL(%q) = %s", path, got)
		}
	}
	if _, err := UpstreamURL("https://tools.example/%zz", "/rpc"); err == nil {
		t.Error("accepted an invalid base")
	}
}

func FuzzUpstreamURL(f *testing.F) {
	for _, path := range []string{"", "/", "/rpc", "/../x", "/a/./b", "/%2e%2e/x", "/a//b", "/..;/x", `\..\`} {
		f.Add(path)
	}
	f.Fuzz(func(t *testing.T, subpath string) {
		target, err := UpstreamURL("https://tools.example/tenant-a/mcp", subpath)
		if err != nil {
			return
		}
		decoded := target.Path
		for range 3 { // however often a server decodes the path
			if cleaned := path.Clean(decoded); cleaned != "/tenant-a/mcp" && !strings.HasPrefix(cleaned, "/tenant-a/mcp/") {
				t.Fatalf("%q leads to %q", subpath, cleaned)
			}
			decoded = strings.NewReplacer("%2e", ".", "%2E", ".", "%2f", "/", "%2F", "/", "%25", "%", `\`, "/").Replace(decoded)
		}
		if target.Host != "tools.example" || target.RawQuery != "" || target.Fragment != "" {
			t.Fatalf("%q leads to %s", subpath, target)
		}
	})
}
