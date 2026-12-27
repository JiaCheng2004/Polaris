package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
)

// SSRFClient fetches URLs that a caller or a provider supplied. It accepts only
// the configured schemes, refuses denied hosts and private or reserved
// addresses, and checks an address again when it connects, so a DNS answer that
// changes cannot lead it into the internal network.
type SSRFClient struct {
	client          *http.Client
	allowedScheme   map[string]struct{}
	denyHosts       map[string]struct{}
	targetValidator URLValidator
	lookupIP        func(context.Context, string, string) ([]net.IP, error)
	dialContext     func(context.Context, string, string) (net.Conn, error)
}

// ssrfDialTimeout limits the connection to one address, so that one that does not
// answer leaves time for the others.
const ssrfDialTimeout = 10 * time.Second

// URLValidator adds a destination-specific policy after the generic SSRF
// checks. It is applied to both the initial URL and every redirect target.
type URLValidator func(*url.URL) error

// ErrUnsafeURL identifies a URL rejected by the outbound egress policy. Use
// IsUnsafeURL instead of matching error text; http.Client may wrap this error
// while processing a redirect.
var ErrUnsafeURL = errors.New("unsafe outbound URL")

type unsafeURLError struct {
	reason string
}

func (e *unsafeURLError) Error() string { return "ssrf: " + e.reason }

func (e *unsafeURLError) Unwrap() error { return ErrUnsafeURL }

func unsafeURL(reason string, args ...any) error {
	return &unsafeURLError{reason: fmt.Sprintf(reason, args...)}
}

// IsUnsafeURL reports whether URL validation, redirect validation, or
// dial-time DNS validation rejected an outbound target.
func IsUnsafeURL(err error) bool {
	return errors.Is(err, ErrUnsafeURL)
}

// NewSSRFClient builds a client from the policy for file URLs. A validator, if
// not nil, narrows the policy further, for redirects as well.
func NewSSRFClient(cfg config.FileSSRFConfig, timeout time.Duration, validate URLValidator) *SSRFClient {
	allowedSchemes := cfg.AllowedSchemes
	if len(allowedSchemes) == 0 {
		allowedSchemes = []string{"https"}
	}
	denyHosts := cfg.DenyHosts
	if len(denyHosts) == 0 {
		denyHosts = []string{"169.254.169.254", "metadata.google.internal"}
	}
	client := &SSRFClient{
		allowedScheme:   make(map[string]struct{}, len(allowedSchemes)),
		denyHosts:       make(map[string]struct{}, len(denyHosts)),
		targetValidator: validate,
		lookupIP:        net.DefaultResolver.LookupIP,
	}
	for _, scheme := range allowedSchemes {
		if trimmed := strings.ToLower(strings.TrimSpace(scheme)); trimmed != "" {
			client.allowedScheme[trimmed] = struct{}{}
		}
	}
	for _, host := range denyHosts {
		if trimmed := normalizeSSRFHost(host); trimmed != "" {
			client.denyHosts[trimmed] = struct{}{}
		}
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	dialer := &net.Dialer{Timeout: min(timeout, ssrfDialTimeout), KeepAlive: 30 * time.Second}
	client.dialContext = dialer.DialContext
	tr := &http.Transport{
		// Never use environment proxies for attacker-influenced fetches. A proxy
		// would make the custom dialer validate the proxy address rather than the
		// requested target, bypassing the DNS-rebinding protection below.
		Proxy:                 nil,
		DialContext:           client.dial,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		IdleConnTimeout:       90 * time.Second,
	}
	httpClient := &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return unsafeURL("redirect limit exceeded")
			}
			// Redirects are a new trust boundary. Never forward credentials or a
			// Referer containing a signed source URL, even when the destination is
			// a subdomain that net/http would otherwise consider related.
			stripRedirectSecrets(req.Header)
			return client.ValidateURL(req.URL.String())
		},
	}
	client.client = WrapHTTPClient(httpClient)
	return client
}

func stripRedirectSecrets(header http.Header) {
	// This client issues simple fetches and does not need caller-supplied
	// headers after a redirect. An allow-list would inevitably miss a provider's
	// custom credential header, so clear the complete inherited set.
	for name := range header {
		header.Del(name)
	}
}

// Do validates req.URL then executes it.
func (c *SSRFClient) Do(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, unsafeURL("request URL is required")
	}
	if err := c.ValidateURL(req.URL.String()); err != nil {
		return nil, err
	}
	return DoLongBody(c.client, req)
}

// Get validates rawURL then issues a GET.
func (c *SSRFClient) Get(ctx context.Context, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, unsafeURL("invalid url")
	}
	return c.Do(req)
}

// CloseIdleConnections frees what a client that is no longer needed would keep open.
func (c *SSRFClient) CloseIdleConnections() { c.client.CloseIdleConnections() }

// ValidateURL enforces the scheme allow-list, host deny-list, and literal-IP
// block.
func (c *SSRFClient) ValidateURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed == nil || parsed.Host == "" {
		return unsafeURL("invalid url")
	}
	if parsed.User != nil {
		return unsafeURL("URL userinfo is not allowed")
	}
	if parsed.Fragment != "" {
		return unsafeURL("URL fragments are not allowed")
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if _, ok := c.allowedScheme[scheme]; !ok {
		return unsafeURL("scheme %q is not allowed", scheme)
	}
	host := normalizeSSRFHost(parsed.Hostname())
	if host == "" {
		return unsafeURL("host is required")
	}
	if _, denied := c.denyHosts[host]; denied {
		return unsafeURL("host %q is denied", host)
	}
	if ip := net.ParseIP(host); ip != nil && blockedIP(ip) {
		return unsafeURL("private or reserved IP is not allowed")
	}
	if c.targetValidator != nil {
		if err := c.targetValidator(parsed); err != nil {
			return unsafeURL("target is not allowed by the destination policy")
		}
	}
	return nil
}

// dial connects to the first address of the host that answers. It uses only
// addresses that resolve has just checked.
func (c *SSRFClient) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := c.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	var failures error
	for _, ip := range ips {
		conn, err := c.dialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		failures = errors.Join(failures, err)
	}
	return nil, failures
}

// resolve returns the addresses of host, unless one of them is not allowed.
func (c *SSRFClient) resolve(ctx context.Context, host string) ([]net.IP, error) {
	host = normalizeSSRFHost(host)
	if _, denied := c.denyHosts[host]; denied || host == "" {
		return nil, unsafeURL("host %q is denied", host)
	}
	ips := []net.IP{net.ParseIP(host)}
	if ips[0] == nil {
		var err error
		if ips, err = c.lookupIP(ctx, "ip", host); err != nil {
			return nil, err
		}
	}
	if len(ips) == 0 {
		return nil, unsafeURL("host resolved to no addresses")
	}
	if slices.ContainsFunc(ips, blockedIP) {
		return nil, unsafeURL("private or reserved IP is not allowed")
	}
	return ips, nil
}

// blockedIP reports whether an address is not part of the public Internet.
func blockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if addr.Is6() && !publicIPv6.Contains(addr) {
		return true
	}
	return slices.ContainsFunc(reservedPrefixes, func(prefix netip.Prefix) bool { return prefix.Contains(addr) })
}

func normalizeSSRFHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

// publicIPv6 is the only part of the IPv6 space from which IANA assigns public
// unicast addresses. All of the rest is refused: loopback, link-local, private,
// multicast, and the prefixes that translate to IPv4 addresses.
var publicIPv6 = netip.MustParsePrefix("2000::/3")

var reservedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // this network
	netip.MustParsePrefix("10.0.0.0/8"),      // private
	netip.MustParsePrefix("100.64.0.0/10"),   // shared by the customers of a carrier
	netip.MustParsePrefix("127.0.0.0/8"),     // loopback
	netip.MustParsePrefix("169.254.0.0/16"),  // link-local, metadata of cloud machines
	netip.MustParsePrefix("172.16.0.0/12"),   // private
	netip.MustParsePrefix("192.0.0.0/24"),    // protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation
	netip.MustParsePrefix("192.88.99.0/24"),  // former 6to4 relays
	netip.MustParsePrefix("192.168.0.0/16"),  // private
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarks
	netip.MustParsePrefix("198.51.100.0/24"), // documentation
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation
	netip.MustParsePrefix("224.0.0.0/3"),     // multicast, reserved, and broadcast
	netip.MustParsePrefix("2001::/23"),       // protocol assignments
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4, contains an IPv4 address
	netip.MustParsePrefix("3ffe::/16"),       // former 6bone
	netip.MustParsePrefix("3fff::/20"),       // documentation
}
