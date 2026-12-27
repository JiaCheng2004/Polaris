package client

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
)

const testRequestID = "req_test"

func newTestClient(t *testing.T, baseURL string, opts ...Option) *Client {
	t.Helper()

	client, err := New(baseURL, opts...)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return client
}

// newTestServer answers every request with handler and stops with the test.
func newTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

// memoryNetwork connects clients to a server in the same process.
type memoryNetwork struct {
	connections chan net.Conn
	closed      chan struct{}
	dialed      int
}

func (n *memoryNetwork) Accept() (net.Conn, error) {
	select {
	case conn := <-n.connections:
		return conn, nil
	case <-n.closed:
		return nil, net.ErrClosed
	}
}

func (n *memoryNetwork) Close() error   { close(n.closed); return nil }
func (n *memoryNetwork) Addr() net.Addr { return &net.IPAddr{} }

func (n *memoryNetwork) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case n.connections <- server:
		n.dialed++
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// testWithFakeClock runs test against handler. Time passes only while every
// goroutine waits, so a test of a long timeout is fast and exact.
func testWithFakeClock(t *testing.T, handler http.HandlerFunc, test func(*testing.T, *memoryNetwork, *http.Transport)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		network := &memoryNetwork{connections: make(chan net.Conn), closed: make(chan struct{})}
		server := &http.Server{Handler: handler}
		go func() { _ = server.Serve(network) }()
		transport := &http.Transport{DialContext: network.dial}
		test(t, network, transport)
		transport.CloseIdleConnections()
		_ = server.Close()
	})
}

// testEventStream returns a stream that reads wire.
func testEventStream(wire io.Reader) eventStream {
	return newEventStream(&http.Response{
		Request: httptest.NewRequest(http.MethodPost, "/v1/test", nil),
		Header:  http.Header{"X-Request-Id": {testRequestID}},
		Body:    io.NopCloser(wire),
	})
}
