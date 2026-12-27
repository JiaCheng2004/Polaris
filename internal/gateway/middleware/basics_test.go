package middleware

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func discardLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestRequestIDMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID())
	var id string
	r.GET("/x", func(c *gin.Context) {
		id = GetRequestID(c)
		c.Status(http.StatusOK)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	if id == "" {
		t.Fatal("RequestID did not set a request id")
	}
}

func TestRequestIDHonorsInboundHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID())
	var id string
	r.GET("/x", func(c *gin.Context) { id = GetRequestID(c); c.Status(http.StatusOK) })
	for _, inbound := range []string{"abc123", "azAZ09-_.:", strings.Repeat("a", maxRequestIDBytes)} {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("X-Request-ID", inbound)
		r.ServeHTTP(httptest.NewRecorder(), req)
		if id != inbound {
			t.Errorf("request id = %q, want the inbound %q", id, inbound)
		}
	}
}

func TestRequestIDReplacesUntrustedInboundValue(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(RequestID())
	var id string
	r.GET("/x", func(c *gin.Context) { id = GetRequestID(c); c.Status(http.StatusOK) })

	inbounds := []string{strings.Repeat("a", maxRequestIDBytes+1), "contains spaces", "unicode-雪"}
	for _, neighbour := range "`{@[/;,+" { // of the permitted characters
		inbounds = append(inbounds, "a"+string(neighbour))
	}
	for _, inbound := range inbounds {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("X-Request-ID", inbound)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if id == inbound || !validInboundRequestID(id) {
			t.Fatalf("request id %q was not replaced with a bounded safe value", inbound)
		}
		if got := w.Header().Get("X-Request-ID"); got != id {
			t.Fatalf("response request id = %q, context id = %q", got, id)
		}
	}
}

func TestRecoveryMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Recovery(discardLog()))
	r.GET("/panic", func(c *gin.Context) { panic("boom") })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/panic", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("recovered panic status = %d, want 500", w.Code)
	}
}
