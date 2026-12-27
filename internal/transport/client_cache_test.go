package transport

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDefaultTransportsKeepEnoughConnections(t *testing.T) {
	transport := DefaultTransport(42 * time.Second)
	if transport.ResponseHeaderTimeout != 42*time.Second || transport.MaxIdleConns < 256 || transport.MaxIdleConnsPerHost < 64 || transport.TLSHandshakeTimeout <= 0 {
		t.Errorf("header timeout = %s, idle connections = %d and %d per host, handshake = %s",
			transport.ResponseHeaderTimeout, transport.MaxIdleConns, transport.MaxIdleConnsPerHost, transport.TLSHandshakeTimeout)
	}
}

// Nobody can reach the connections of an evicted transport any more to close them.
func TestEvictedTransportClosesItsIdleConnections(t *testing.T) {
	closed := make(chan struct{}, 1)
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	server.Start()
	defer server.Close()

	cache := newDefaultTransportCache(1)
	resp, err := (&http.Client{Transport: cache.get(time.Second)}).Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cache.get(2 * time.Second)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the connection is still open")
	}
}

func TestDefaultTransportCacheReusesAndEvictsLeastRecentlyUsed(t *testing.T) {
	cache := newDefaultTransportCache(2)
	first := cache.get(time.Second)
	second := cache.get(2 * time.Second)
	if again := cache.get(time.Second); again != first {
		t.Fatal("cache did not reuse the transport for an identical timeout")
	}

	third := cache.get(3 * time.Second)
	if third == first || third == second {
		t.Fatal("distinct timeout unexpectedly reused another transport")
	}
	if cache.lru.Len() != 2 || len(cache.entries) != 2 {
		t.Fatalf("cache size = list:%d map:%d, want 2/2", cache.lru.Len(), len(cache.entries))
	}
	if _, ok := cache.entries[2*time.Second]; ok {
		t.Fatal("least-recently-used transport was not evicted")
	}
	if again := cache.get(time.Second); again != first {
		t.Fatal("recently used transport was evicted")
	}
	if replacement := cache.get(2 * time.Second); replacement == second {
		t.Fatal("evicted timeout reused its closed idle-pool transport")
	}
}

func TestDefaultTransportCacheHasPositiveMinimumCapacity(t *testing.T) {
	cache := newDefaultTransportCache(0)
	cache.get(time.Second)
	cache.get(2 * time.Second)
	if cache.lru.Len() != 1 || len(cache.entries) != 1 {
		t.Fatalf("minimum cache size = list:%d map:%d, want 1/1", cache.lru.Len(), len(cache.entries))
	}
}
