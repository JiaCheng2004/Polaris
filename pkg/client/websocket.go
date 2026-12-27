package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/gorilla/websocket"
)

// dialSession connects to a realtime session with the secret of that session.
// Without a websocketURL, it derives the URL from the path and the session ID.
func (c *Client) dialSession(ctx context.Context, websocketURL string, path string, id string, secret string) (*websocket.Conn, error) {
	if strings.TrimSpace(secret) == "" {
		return nil, fmt.Errorf("session client secret is required")
	}
	if strings.TrimSpace(websocketURL) == "" {
		if strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("session id is required when websocket_url is absent")
		}
		websocketURL = path + "/" + url.PathEscape(id) + "/ws"
	}
	target, err := c.webSocketTarget(websocketURL)
	if err != nil {
		return nil, err
	}
	header := http.Header{"Authorization": {"Bearer " + secret}}
	conn, resp, err := c.webSocketDialer().DialContext(ctx, target.String(), header)
	switch {
	case err == nil:
		return conn, nil
	case resp != nil:
		return nil, readAPIError(resp)
	default:
		return nil, &RequestError{Method: http.MethodGet, Path: target.Path, Err: withoutURL(err)}
	}
}

// webSocketTarget returns the absolute URL of a session. The secret must not
// leave the gateway, so another origin is an error.
func (c *Client) webSocketTarget(rawURL string) (*url.URL, error) {
	target, err := c.resolveURL(rawURL)
	if err != nil {
		return nil, err
	}
	if !c.sameGatewayOrigin(target) {
		return nil, fmt.Errorf("websocket URL origin does not match the Polaris gateway")
	}
	if normalizedGatewayScheme(target.Scheme) == "https" {
		target.Scheme = "wss"
	} else {
		target.Scheme = "ws"
	}
	return target, nil
}

// webSocketDialer uses the proxy, dial, and TLS settings of the HTTP transport.
func (c *Client) webSocketDialer() *websocket.Dialer {
	dialer := &websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: c.timeout}
	roundTripper := c.httpClient.Transport
	if roundTripper == nil {
		roundTripper = http.DefaultTransport
	}
	shared, ok := roundTripper.(*http.Transport)
	if !ok {
		return dialer
	}
	// The clone is needed because the transport changes its TLS settings itself.
	transport := shared.Clone()
	dialer.Proxy = transport.Proxy
	dialer.NetDialContext = transport.DialContext
	dialer.NetDialTLSContext = transport.DialTLSContext
	if transport.TLSClientConfig != nil {
		dialer.TLSClientConfig = transport.TLSClientConfig
		// A WebSocket handshake is an HTTP/1.1 request.
		dialer.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	return dialer
}
