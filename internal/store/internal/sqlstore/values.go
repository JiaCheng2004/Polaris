package sqlstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
)

// NullString stores an empty string as NULL.
func NullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// NullBytes stores empty content as NULL.
func NullBytes(value []byte) any {
	if len(value) == 0 {
		return nil
	}
	return value
}

// Time returns the instant as both databases store it: in UTC, with
// microseconds.
func Time(value time.Time) time.Time {
	return value.UTC().Truncate(time.Microsecond)
}

// NullTime stores nil as NULL.
func NullTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return Time(*value)
}

// TimeOrNow is Time with the current instant for a zero value.
func TimeOrNow(value time.Time) time.Time {
	if value.IsZero() {
		value = time.Now()
	}
	return Time(value)
}

// JSON stores a value as JSON text.
func JSON(value any) driver.Valuer { return jsonValue{value} }

type jsonValue struct{ value any }

func (j jsonValue) Value() (driver.Value, error) {
	encoded, err := json.Marshal(j.value)
	return string(encoded), err
}

// Models stores the models that a key may use. No models means all of them.
func Models(models []string) driver.Valuer {
	if len(models) == 0 {
		models = []string{"*"}
	}
	return JSON(models)
}

// Metadata stores file metadata, which is an object also when it is empty.
func Metadata(metadata map[string]string) driver.Valuer {
	if metadata == nil {
		metadata = map[string]string{}
	}
	return JSON(metadata)
}

// LastError stores why a cleanup task failed.
func LastError(reason string) any {
	return NullString(store.CleanText(strings.TrimSpace(reason), 256))
}

// Detach returns a short-lived context for work that must happen although the
// request has ended.
func Detach(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

// FromJSON reads JSON text into target.
func FromJSON(target any) sql.Scanner { return jsonTarget{target} }

type jsonTarget struct{ target any }

func (j jsonTarget) Scan(source any) error {
	switch source := source.(type) {
	case []byte:
		return json.Unmarshal(source, j.target)
	case string:
		return json.Unmarshal([]byte(source), j.target)
	default:
		return fmt.Errorf("JSON column holds %T", source)
	}
}
