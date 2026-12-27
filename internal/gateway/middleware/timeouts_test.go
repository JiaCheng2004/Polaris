package middleware

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

const shortTimeout = 150 * time.Millisecond

// serveWithTimeouts starts a server whose read and write timeouts are short.
func serveWithTimeouts(t *testing.T, requestDeadline time.Duration, handler gin.HandlerFunc) string {
	t.Helper()
	cfg := config.Default()
	cfg.Server.ReadTimeout, cfg.Server.WriteTimeout = shortTimeout, shortTimeout
	cfg.Reliability.AttemptBudget.RequestDeadline = requestDeadline
	holder := gwruntime.NewHolder(&cfg, nil)
	engine := gin.New()
	engine.Any("/", Runtime(holder), WriteTimeout(holder), ExecutionScope(nil), BodyLimit(holder), handler)
	server := httptest.NewUnstartedServer(engine)
	server.Config.ReadTimeout, server.Config.WriteTimeout = shortTimeout, shortTimeout
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}

func fetch(t *testing.T, request *http.Request) (status int, body string, err error) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	return response.StatusCode, string(data), err
}

func newRequest(t *testing.T, method, url string, body io.Reader) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

// A model can take much longer than the write timeout.
func TestLateAnswersArrive(t *testing.T) {
	var stream strings.Builder
	for i := range 5 {
		fmt.Fprintf(&stream, "%d\n", i)
	}
	for name, test := range map[string]struct {
		answer func(c *gin.Context)
		status int
		body   string
	}{
		"document": {func(c *gin.Context) { c.JSON(http.StatusOK, map[string]int{"a": 1}) }, http.StatusOK, `{"a":1}`},
		"string":   {func(c *gin.Context) { _, _ = c.Writer.WriteString("late") }, http.StatusOK, "late"},
		"nothing":  {func(c *gin.Context) { c.Status(http.StatusNoContent) }, http.StatusNoContent, ""},
		"headers first": {func(c *gin.Context) {
			c.Header("Content-Length", "4")
			c.Writer.WriteHeaderNow()
			time.Sleep(2 * shortTimeout)
			_, _ = c.Writer.WriteString("late")
		}, http.StatusOK, "late"},
		"stream": {func(c *gin.Context) {
			control := http.NewResponseController(c.Writer)
			for i := range 5 {
				if _, err := fmt.Fprintf(c.Writer, "%d\n", i); err != nil {
					t.Errorf("part %d: %v", i, err)
				}
				if err := control.Flush(); err != nil {
					t.Errorf("part %d: %v", i, err)
				}
				time.Sleep(2 * shortTimeout)
			}
		}, http.StatusOK, stream.String()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url := serveWithTimeouts(t, time.Minute, func(c *gin.Context) {
				time.Sleep(2 * shortTimeout)
				test.answer(c)
			})
			status, body, err := fetch(t, newRequest(t, http.MethodGet, url, nil))
			if err != nil || status != test.status || body != test.body {
				t.Errorf("status = %d, body = %q, error = %v", status, body, err)
			}
		})
	}
}

// A caller who takes nothing must not hold a request forever.
func TestCallerWhoReadsNothing(t *testing.T) {
	ended := make(chan error, 1)
	url := serveWithTimeouts(t, time.Minute, func(c *gin.Context) {
		part := make([]byte, 64<<10)
		var err error
		for range 1 << 16 {
			if _, err = c.Writer.Write(part); err != nil {
				break
			}
		}
		ended <- err
		<-c.Request.Context().Done()
	})
	response, err := http.DefaultClient.Do(newRequest(t, http.MethodGet, url, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("everything was written although the caller read nothing")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the write goes on although the caller reads nothing")
	}
}

// connection notes what is done to it, and how much time there is for that.
type connection struct {
	http.ResponseWriter
	log []string
}

func (c *connection) note(what string) { c.log = append(c.log, what) }

func (c *connection) SetWriteDeadline(at time.Time) error {
	if at.IsZero() {
		c.note("no limit")
	} else {
		c.note(time.Until(at).String())
	}
	return nil
}

func (c *connection) Write(data []byte) (int, error) {
	c.note("write " + string(data))
	return len(data), nil
}

func (c *connection) Flush() { c.note("flush") }

func TestEveryPartHasItsOwnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := config.Default()
		cfg.Server.WriteTimeout = time.Minute
		engine := gin.New()
		engine.GET("/", WriteTimeout(gwruntime.NewHolder(&cfg, nil)), func(c *gin.Context) {
			time.Sleep(time.Hour)
			_, _ = c.Writer.Write([]byte("a"))
			time.Sleep(time.Hour)
			_, _ = c.Writer.WriteString("b")
			c.Writer.Flush()
			time.Sleep(time.Hour)
		})
		caller := &connection{ResponseWriter: httptest.NewRecorder()}
		engine.ServeHTTP(caller, httptest.NewRequest(http.MethodGet, "/", nil))
		if got, want := strings.Join(caller.log, ", "), "no limit, 1m0s, write a, no limit, 1m0s, write b, no limit, 1m0s, flush, no limit, 1m0s"; got != want {
			t.Errorf("the caller saw\n%s, want\n%s", got, want)
		}
	})
}

// trickle returns one byte at a time with a pause before each.
type trickle struct {
	bytes int
	pause time.Duration
}

func (r *trickle) Read(p []byte) (int, error) {
	if r.bytes == 0 {
		return 0, io.EOF
	}
	time.Sleep(r.pause)
	r.bytes--
	p[0] = 'a'
	return 1, nil
}

func echoLength(c *gin.Context) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		apiErr := apierror.From(err)
		c.String(apiErr.Status, apiErr.Code)
		return
	}
	// The end of the body must not have left a deadline behind: the server reads on,
	// and would take its expiry for a caller who hangs up.
	_, _ = c.Request.Body.Read(make([]byte, 1))
	select {
	case <-c.Request.Context().Done():
		c.String(http.StatusInternalServerError, "canceled")
	case <-time.After(3 * shortTimeout):
		c.String(http.StatusOK, "%d", len(body))
	}
}

// An upload may take longer than the read timeout as long as it makes progress.
func TestSlowUploads(t *testing.T) {
	const progress = shortTimeout / 3
	for name, test := range map[string]struct {
		deadline time.Duration
		body     io.Reader
		length   int64
		status   int
		answer   string
	}{
		"steady":         {time.Minute, &trickle{8, progress}, 8, http.StatusOK, "8"},
		"steady chunks":  {time.Minute, &trickle{8, progress}, -1, http.StatusOK, "8"},
		"empty":          {time.Minute, nil, 0, http.StatusOK, "0"},
		"stalled":        {time.Minute, &trickle{8, 4 * shortTimeout}, 8, http.StatusRequestTimeout, "request_body_timeout"},
		"until deadline": {3 * shortTimeout, &trickle{1000, progress}, 1000, http.StatusRequestTimeout, "request_body_timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := newRequest(t, http.MethodPost, serveWithTimeouts(t, test.deadline, echoLength), test.body)
			request.ContentLength = test.length
			status, body, err := fetch(t, request)
			if err != nil || status != test.status || body != test.answer {
				t.Errorf("status = %d, body = %q, error = %v", status, body, err)
			}
		})
	}
}

func TestUploadThatBreaksOff(t *testing.T) {
	failure := make(chan error, 1)
	url := serveWithTimeouts(t, time.Minute, func(c *gin.Context) {
		_, err := io.ReadAll(c.Request.Body)
		failure <- err
	})
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 100\r\n\r\nhalf")
	time.Sleep(shortTimeout / 3)
	_ = conn.Close()
	if err := <-failure; apierror.From(err).Type != apierror.ClientDisconnected {
		t.Errorf("error = %v", err)
	}
}

func TestMalformedBodyIsNotADisconnect(t *testing.T) {
	failure := make(chan error, 1)
	url := serveWithTimeouts(t, time.Minute, func(c *gin.Context) {
		_, err := io.ReadAll(c.Request.Body)
		failure <- err
	})
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\n\r\nno chunk\r\n")
	var known *apierror.APIError
	if err := <-failure; err == nil || errors.As(err, &known) {
		t.Errorf("error = %v", err)
	}
	if response, err := http.ReadResponse(bufio.NewReader(conn), nil); err != nil || !response.Close {
		t.Errorf("the connection stays open after a malformed body: %+v, %v", response, err)
	}
}

// A connection that becomes a WebSocket has deadlines of its own.
func TestTimeoutsAllowTakingOverTheConnection(t *testing.T) {
	url := serveWithTimeouts(t, time.Minute, func(c *gin.Context) {
		conn, _, err := http.NewResponseController(c.Writer).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		time.Sleep(2 * shortTimeout)
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	})
	if status, body, err := fetch(t, newRequest(t, http.MethodGet, url, nil)); err != nil || status != http.StatusOK || body != "ok" {
		t.Errorf("status = %d, body = %q, error = %v", status, body, err)
	}
}
