package transport

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
)

func TestURLsOfUnsafeTargets(t *testing.T) {
	configured := NewSSRFClient(config.FileSSRFConfig{
		AllowedSchemes: []string{" HTTPS "}, DenyHosts: []string{"Files.Internal.", " "},
	}, time.Second, func(target *url.URL) error {
		if target.Hostname() == "foreign.example.com" {
			return errors.New("not our host")
		}
		return nil
	})
	standard := NewSSRFClient(config.FileSSRFConfig{}, time.Second, nil)
	for _, test := range []struct {
		client *SSRFClient
		url    string
		want   string // the reason of the refusal
	}{
		{configured, "https://api.example.com/v1?signature=x", ""},
		{configured, "HTTPS://api.example.com", ""},
		{configured, "https://8.8.8.8/", ""},
		{configured, "https://[2606:4700:4700::1111]:8443/", ""},
		{configured, "http://api.example.com", `scheme "http" is not allowed`},
		{configured, "file:///etc/passwd", "invalid url"},
		{configured, "gopher://api.example.com", `scheme "gopher" is not allowed`},
		{configured, "https://files.internal/x", `host "files.internal" is denied`},
		{configured, "https://FILES.INTERNAL./x", `host "files.internal" is denied`},
		{configured, "https://foreign.example.com/x", "target is not allowed by the destination policy"},
		{configured, "https://10.0.0.1/", "private or reserved IP is not allowed"},
		{configured, "https://[::1]/", "private or reserved IP is not allowed"},
		{configured, "https://[::ffff:169.254.169.254]/", "private or reserved IP is not allowed"},
		{configured, "https://user:secret@example.com/path", "URL userinfo is not allowed"},
		{configured, "https://example.com/path#secret", "URL fragments are not allowed"},
		{configured, "://nope", "invalid url"},
		{configured, "https://", "invalid url"},
		{configured, "https://:443/", "host is required"},
		{configured, "https://./", "host is required"},
		{standard, "https://example.com", ""},
		{standard, "https://files.internal/x", ""},
		{standard, "http://example.com", `scheme "http" is not allowed`},
		{standard, "https://metadata.google.internal./latest", `host "metadata.google.internal" is denied`},
		{standard, "https://169.254.169.254/", `host "169.254.169.254" is denied`},
	} {
		err := test.client.ValidateURL(test.url)
		if test.want == "" && err == nil {
			continue
		}
		if !IsUnsafeURL(err) || err.Error() != "ssrf: "+test.want {
			t.Errorf("%s: %v, want %q", test.url, err, test.want)
		}
		if _, sent := test.client.Get(t.Context(), test.url); !IsUnsafeURL(sent) {
			t.Errorf("Get(%s) = %v", test.url, sent)
		}
	}
	if _, err := standard.Do(nil); !IsUnsafeURL(err) {
		t.Errorf("Do(nil) = %v", err)
	}
	if _, err := standard.Do(&http.Request{}); !IsUnsafeURL(err) {
		t.Errorf("a request without an address gives %v", err)
	}
}

func TestReservedAddresses(t *testing.T) {
	refused := func(addr netip.Addr) bool { return blockedIP(addr.AsSlice()) }
	for _, prefix := range reservedPrefixes {
		first := prefix.Masked().Addr()
		last := first.AsSlice()
		for bit := prefix.Bits(); bit < len(last)*8; bit++ {
			last[bit/8] |= 0x80 >> (bit % 8)
		}
		end, _ := netip.AddrFromSlice(last)
		if !refused(first) || !refused(end) {
			t.Errorf("%s: %s = %t, %s = %t", prefix, first, refused(first), end, refused(end))
		}
		if first.Is4() && !blockedIP(net.IP(first.AsSlice()).To16()) {
			t.Errorf("%s is not refused in its IPv6 form", first)
		}
	}
	for _, address := range []string{
		"0.0.0.0", "10.1.2.3", "100.64.0.1", "127.0.0.1", "127.255.255.254", "169.254.169.254", "172.16.0.1", "172.31.255.255",
		"192.0.0.171", "192.168.1.1", "198.19.0.1", "224.0.0.1", "239.1.1.1", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::10.0.0.1", "64:ff9b::169.254.169.254", "64:ff9b:1::10.0.0.1", "100::1", "5f00::1", "fc00::1", "fd12::1",
		"fe80::1", "fec0::1", "ff02::1", "2001::1", "2002:a00:1::", "4000::1",
	} {
		if !refused(netip.MustParseAddr(address)) {
			t.Errorf("%s is not refused", address)
		}
	}
	for _, address := range []string{
		"1.1.1.1", "8.8.8.8", "9.255.255.255", "11.0.0.0", "100.63.255.255", "100.128.0.0", "126.255.255.255", "128.0.0.0",
		"169.253.255.255", "169.255.0.0", "172.15.255.255", "172.32.0.0", "191.255.255.255", "192.0.1.0", "192.0.3.0", "192.167.255.255",
		"192.169.0.0", "198.17.255.255", "198.20.0.0", "203.0.112.255", "203.0.114.0", "223.255.255.255",
		"2001:200::1", "2001:4860:4860::8888", "2003::1", "2606:4700:4700::1111", "3ffd::1", "3fff:1000::1",
	} {
		if refused(netip.MustParseAddr(address)) {
			t.Errorf("%s is refused", address)
		}
	}
	for _, unusable := range []net.IP{nil, {}, {8, 8, 8}} {
		if !blockedIP(unusable) {
			t.Errorf("%v is not refused", unusable)
		}
	}
}

// outside is a client for which every name leads to handler. What the name resolves to
// comes from names.
func outside(t *testing.T, names map[string]string, validate URLValidator, handler http.HandlerFunc) *SSRFClient {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewSSRFClient(config.FileSSRFConfig{AllowedSchemes: []string{"http"}}, time.Second, validate)
	t.Cleanup(client.CloseIdleConnections)
	client.lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		address, known := names[host]
		if !known {
			return nil, errors.New("no such host " + host)
		}
		if address == "" {
			return nil, nil
		}
		return []net.IP{net.ParseIP(address)}, nil
	}
	client.dialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	return client
}

// A name can lead to another address each time it is looked up, so the address counts to
// which the client really connects.
func TestNamesThatLeadToPrivateAddresses(t *testing.T) {
	client := outside(t, map[string]string{
		"public.test": "8.8.8.8", "private.test": "10.0.0.1", "local.test": "127.0.0.1", "translated.test": "64:ff9b::169.254.169.254", "nowhere.test": "",
	}, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "public.test" {
			t.Errorf("a request for %s was sent", r.Host)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for host, safe := range map[string]bool{"public.test": true, "private.test": false, "local.test": false, "translated.test": false, "nowhere.test": false} {
		resp, err := client.Get(t.Context(), "http://"+host+"/")
		if resp != nil {
			_ = resp.Body.Close()
		}
		if safe != (err == nil) || !safe && !IsUnsafeURL(err) {
			t.Errorf("%s: %v", host, err)
		}
	}
	if _, err := client.Get(t.Context(), "http://unknown.test/"); err == nil || IsUnsafeURL(err) {
		t.Errorf("a name that nobody knows gives %v", err)
	}
	// The transport dials names that no URL check has seen, for example of a proxy.
	for _, address := range []string{"metadata.google.internal:80", ":80", "10.0.0.1:80"} {
		if _, err := client.dial(t.Context(), "tcp", address); !IsUnsafeURL(err) {
			t.Errorf("dial(%s) = %v", address, err)
		}
	}
	if _, err := client.dial(t.Context(), "tcp", "public.test"); err == nil {
		t.Error("an address without a port was dialled")
	}
}

func TestRedirectsAreCheckedLikeTheFirstAddress(t *testing.T) {
	var visited []string
	client := outside(t, map[string]string{"public.test": "8.8.8.8", "private.test": "127.0.0.1", "foreign.test": "8.8.4.4"}, func(target *url.URL) error {
		if target.Hostname() == "foreign.test" {
			return errors.New("not our host")
		}
		return nil
	}, func(w http.ResponseWriter, r *http.Request) {
		visited = append(visited, r.Host+r.URL.Path)
		if target := r.URL.Query().Get("to"); target != "" {
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusFound)
			return
		}
		if left, more := strings.CutPrefix(r.URL.Path, "/x"); more {
			w.Header().Set("Location", left)
			w.WriteHeader(http.StatusFound)
		}
	})
	get := func(target string) error {
		visited = nil
		resp, err := client.Get(t.Context(), target)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	}
	for _, target := range []string{"http://private.test/", "http://foreign.test/", "http://10.0.0.1/", "https://public.test/", "file:///etc/passwd"} {
		if err := get("http://public.test/?to=" + url.QueryEscape(target)); !IsUnsafeURL(err) || len(visited) != 1 {
			t.Errorf("a redirect to %s gives %v after %q", target, err, visited)
		}
	}
	if err := get("http://public.test/x/x/x/x/end"); err != nil || len(visited) != 5 {
		t.Errorf("four redirects give %v after %q", err, visited)
	}
	if err := get("http://public.test/x/x/x/x/x/end"); !IsUnsafeURL(err) || len(visited) != 5 {
		t.Errorf("five redirects give %v after %q", err, visited)
	}
}

func TestRedirectsCarryNoSecrets(t *testing.T) {
	client := outside(t, map[string]string{"public.test": "8.8.8.8"}, nil, func(w http.ResponseWriter, r *http.Request) {
		secrets := []string{r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.Header.Get("Cookie"), r.Header.Get("Referer")}
		if r.URL.Path == "/start" {
			if !slices.Equal(secrets, []string{"Bearer a", "b", "c=d", ""}) {
				t.Errorf("the first request had the headers %q", secrets)
			}
			w.Header().Set("Location", "/end")
			w.WriteHeader(http.StatusFound)
		} else if strings.Join(secrets, "") != "" {
			t.Errorf("the redirect leaked %q", secrets)
		}
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://public.test/start?signature=secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = http.Header{"Authorization": {"Bearer a"}, "X-Api-Key": {"b"}, "Cookie": {"c=d"}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

func TestEveryAddressOfAHostIsTried(t *testing.T) {
	client := outside(t, nil, nil, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	answers := []net.IP{net.ParseIP("2606:4700:4700::1111"), net.ParseIP("8.8.8.8")}
	client.lookupIP = func(context.Context, string, string) ([]net.IP, error) { return answers, nil }
	var dialled []string
	connect := client.dialContext
	broken := errors.New("no route to host")
	client.dialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		dialled = append(dialled, address)
		if strings.HasPrefix(address, "[2606:") {
			return nil, broken
		}
		return connect(ctx, network, address)
	}
	resp, err := client.Get(t.Context(), "http://dual.test/file")
	if err != nil {
		t.Fatalf("%v after dialling %q", err, dialled)
	}
	_ = resp.Body.Close()
	if want := []string{"[2606:4700:4700::1111]:80", "8.8.8.8:80"}; !slices.Equal(dialled, want) {
		t.Errorf("dialled %q, want %q", dialled, want)
	}

	// One private address among several is enough to refuse the host.
	answers, dialled = append(answers, net.ParseIP("10.0.0.1")), nil
	if _, err := client.dial(t.Context(), "tcp", "dual.test:80"); !IsUnsafeURL(err) || len(dialled) != 0 {
		t.Errorf("%v after dialling %q, want a refusal", err, dialled)
	}
	answers = answers[:1]
	if _, err := client.dial(t.Context(), "tcp", "dual.test:80"); !errors.Is(err, broken) {
		t.Errorf("no address answers: %v", err)
	}
}

func TestSafeClientLimitsItsWaiting(t *testing.T) {
	for configured, want := range map[time.Duration]time.Duration{0: 30 * time.Second, -1: 30 * time.Second, time.Minute: time.Minute} {
		client := NewSSRFClient(config.FileSSRFConfig{}, configured, nil)
		if got := client.client.Transport.(*attemptRoundTripper).timeout; got != want {
			t.Errorf("a timeout of %s became %s", configured, got)
		}
	}
	// The tests above replace the dialer, because it reaches public addresses only.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	conn, err := NewSSRFClient(config.FileSSRFConfig{}, time.Second, nil).dialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
}
