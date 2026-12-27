package endpoint

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func query(values string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/test?"+values, nil)
	return c
}

func TestQueryLimit(t *testing.T) {
	for raw, want := range map[string]int{"": 50, "limit=": 50, "limit=1": 1, "limit=100": 100, "limit=%2025%20": 25} {
		if limit, err := QueryLimit(query(raw), 50, 100); err != nil || limit != want {
			t.Errorf("QueryLimit(%q) = %d, %v, want %d", raw, limit, err, want)
		}
	}
	for _, raw := range []string{"0", "-1", "101", "ten", "1.5", "99999999999999999999"} {
		_, err := QueryLimit(query("limit="+raw), 50, 100)
		if problem := assertError(t, err, http.StatusBadRequest, "invalid_limit", "limit"); !strings.Contains(problem.Message, "between 1 and 100") {
			t.Errorf("limit %q is refused with %q", raw, problem.Message)
		}
	}
}

func TestQueryBool(t *testing.T) {
	for raw, want := range map[string]bool{"": false, "all=": false, "all=false": false, "all=0": false, "all=true": true, "all=1": true} {
		if value, err := QueryBool(query(raw), "all"); err != nil || value != want {
			t.Errorf("QueryBool(%q) = %v, %v, want %v", raw, value, err, want)
		}
	}
	_, err := QueryBool(query("all=yes"), "all")
	assertError(t, err, http.StatusBadRequest, "invalid_all", "all")
}

func TestQueryText(t *testing.T) {
	for raw, want := range map[string]string{
		"": "", "kind=": "", "kind=%20api_key.created%20": "api_key.created", "kind=" + url.QueryEscape("größe"): "größe",
		"kind=" + strings.Repeat("%E7%95%8C", 256): strings.Repeat("界", 256),
	} {
		if value, err := QueryText(query(raw), "kind"); err != nil || value != want {
			t.Errorf("QueryText(%q) = %q, %v, want %q", raw, value, err, want)
		}
	}
	// PostgreSQL cannot take part in a comparison with any of these.
	for _, raw := range []string{"a%00b", "%FF", "a%0Ab", strings.Repeat("a", 257)} {
		_, err := QueryText(query("kind="+raw), "kind")
		assertError(t, err, http.StatusBadRequest, "invalid_kind", "kind")
	}
}

func TestQueryRange(t *testing.T) {
	if from, to, err := QueryRange(query("")); from != nil || to != nil || err != nil {
		t.Fatalf("no range = %v, %v, %v", from, to, err)
	}
	from, to, err := QueryRange(query("from=2026-07-01T02:00:00%2B02:00&to=2026-07-01T00:00:00Z"))
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	if err != nil || *from != start || *to != start {
		t.Fatalf("range = %v, %v, %v, want an empty one at %v", from, to, err, start)
	}
	if from, to, err := QueryRange(query("from=2026-07-01T00:00:00Z")); err != nil || *from != start || to != nil {
		t.Fatalf("range without an end = %v, %v, %v", from, to, err)
	}
	if from, to, err := QueryRange(query("to=2026-07-01T00:00:00Z")); err != nil || from != nil || *to != start {
		t.Fatalf("range without a beginning = %v, %v, %v", from, to, err)
	}
	for raw, param := range map[string]string{
		"from=yesterday":                 "from",
		"from=2026-07-01":                "from",
		"to=1751328000":                  "to",
		"from=0000-12-31T00:00:00Z":      "from",
		"to=9999-12-31T23:59:59-00:01":   "to",
		"from=2026-07-01T00:00:00Z&to=x": "to",
	} {
		_, _, err := QueryRange(query(raw))
		assertError(t, err, http.StatusBadRequest, "invalid_"+param, param)
	}
	_, _, err = QueryRange(query("from=2026-07-01T00:00:01Z&to=2026-07-01T00:00:00Z"))
	assertError(t, err, http.StatusBadRequest, "invalid_range", "from")
}

func TestQueryCursor(t *testing.T) {
	entry := func(id string) bool { return strings.HasPrefix(id, "entry-") }
	if cursor, err := QueryCursor(query(""), entry); cursor != nil || err != nil {
		t.Fatalf("first page = %v, %v", cursor, err)
	}
	want := Cursor{CreatedAt: time.Date(2026, 7, 11, 12, 30, 45, 123456000, time.UTC), ID: "entry-9"}
	sent := Cursor{CreatedAt: want.CreatedAt.In(time.FixedZone("", 3600)), ID: want.ID}
	if got, err := QueryCursor(query("cursor="+sent.String()), entry); err != nil || *got != want {
		t.Fatalf("cursor = %v, %v, want %v", got, err, want)
	}
	encode := base64.RawURLEncoding.EncodeToString
	for name, raw := range map[string]string{
		"no Base64":       "%21%21",
		"no JSON":         encode([]byte("entry-9")),
		"nothing in it":   encode([]byte(`{}`)),
		"another version": encode([]byte(`{"v":2,"t":"2026-07-11T12:30:45Z","id":"entry-9"}`)),
		"no time":         encode([]byte(`{"v":1,"id":"entry-9"}`)),
		"a bad time":      encode([]byte(`{"v":1,"t":"noon","id":"entry-9"}`)),
		"a foreign ID":    Cursor{CreatedAt: want.CreatedAt, ID: "other"}.String(),
		"too long":        Cursor{CreatedAt: want.CreatedAt, ID: "entry-" + strings.Repeat("9", 1000)}.String(),
	} {
		if _, err := QueryCursor(query("cursor="+raw), entry); err == nil {
			t.Errorf("a cursor with %s was accepted", name)
		} else {
			assertError(t, err, http.StatusBadRequest, "invalid_cursor", "cursor")
		}
	}
	_, err := QueryCursor(query("cursor="+Cursor{CreatedAt: want.CreatedAt}.String()), Comparable)
	assertError(t, err, http.StatusBadRequest, "invalid_cursor", "cursor")
}
