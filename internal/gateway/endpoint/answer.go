package endpoint

import "time"

// Page is a part of a list, as callers get it. NextCursor is empty on the last page, and
// in lists that have no cursors.
type Page[T any] struct {
	Object     string `json:"object"`
	Data       []T    `json:"data"`
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// Slice returns the values, but never nil, which JSON would show as null.
func Slice[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

// UTC returns an optional time as callers see it: in UTC, whatever the server's zone is.
func UTC(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}
