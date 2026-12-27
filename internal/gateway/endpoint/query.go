package endpoint

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/gin-gonic/gin"
)

// QueryLimit returns the query parameter that sets the size of a page.
func QueryLimit(c *gin.Context, standard, maximum int) (int, error) {
	raw := strings.TrimSpace(c.Query("limit"))
	if raw == "" {
		return standard, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > maximum {
		return 0, invalidQuery("limit", fmt.Sprintf("must be between 1 and %d", maximum))
	}
	return limit, nil
}

// QueryBool returns a query parameter that is true or false, which is the default.
func QueryBool(c *gin.Context, name string) (bool, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return false, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, invalidQuery(name, "must be true or false")
	}
	return value, nil
}

// maxTextRunes is more than any name or ID that a list can be filtered by has.
const maxTextRunes = 256

// Comparable says whether a text can be compared with stored names and IDs. PostgreSQL
// fails for some others.
func Comparable(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl) && utf8.RuneCountInString(text) <= maxTextRunes
}

// QueryText returns a query parameter that is compared with a stored name or ID.
func QueryText(c *gin.Context, name string) (string, error) {
	value := strings.TrimSpace(c.Query(name))
	if !Comparable(value) {
		return "", invalidQuery(name, fmt.Sprintf("must be text of at most %d characters", maxTextRunes))
	}
	return value, nil
}

// QueryRange returns the period between the query parameters from, which belongs to it,
// and to, which does not. A bound that the request does not set is nil.
func QueryRange(c *gin.Context) (from, to *time.Time, err error) {
	if from, err = queryTime(c, "from"); err != nil {
		return nil, nil, err
	}
	if to, err = queryTime(c, "to"); err != nil {
		return nil, nil, err
	}
	if from != nil && to != nil && from.After(*to) {
		return nil, nil, apierror.InvalidRequest("invalid_range", "from", "Query parameter 'from' must not be later than 'to'.")
	}
	return from, to, nil
}

func queryTime(c *gin.Context, name string) (*time.Time, error) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return nil, nil
	}
	value, err := time.Parse(time.RFC3339, raw)
	value = value.UTC()
	if err != nil || value.Year() < 1 || value.Year() > 9999 { // JSON has no other years
		return nil, invalidQuery(name, "must be a time in the format of RFC 3339")
	}
	return &value, nil
}

func invalidQuery(name, rule string) error {
	return apierror.InvalidRequest("invalid_"+name, name, fmt.Sprintf("Query parameter '%s' %s.", name, rule))
}

const (
	cursorVersion  = 1
	maxCursorBytes = 1024
)

// Cursor is a position in a list that begins with the newest entries: behind the entry
// with this ID. Callers get it as a text that they send back to read on.
type Cursor struct {
	CreatedAt time.Time
	ID        string
}

type wireCursor struct {
	Version   int       `json:"v"`
	CreatedAt time.Time `json:"t"`
	ID        string    `json:"id"`
}

func (cursor Cursor) String() string {
	encoded, _ := json.Marshal(wireCursor{cursorVersion, cursor.CreatedAt.UTC(), cursor.ID})
	return base64.RawURLEncoding.EncodeToString(encoded)
}

// QueryCursor returns the query parameter that says where a page begins, or nil for the
// first page. Callers can send any text, so validID has to refuse IDs that the database
// could not even compare; Comparable does for IDs that are stored as text.
func QueryCursor(c *gin.Context, validID func(id string) bool) (*Cursor, error) {
	raw := strings.TrimSpace(c.Query("cursor"))
	if raw == "" {
		return nil, nil
	}
	invalid := invalidQuery("cursor", "must be the 'next_cursor' of an earlier page")
	if len(raw) > maxCursorBytes {
		return nil, invalid
	}
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, invalid
	}
	var cursor wireCursor
	if json.Unmarshal(decoded, &cursor) != nil || cursor.Version != cursorVersion || cursor.CreatedAt.IsZero() || cursor.ID == "" || !validID(cursor.ID) {
		return nil, invalid
	}
	return &Cursor{CreatedAt: cursor.CreatedAt.UTC(), ID: cursor.ID}, nil
}
