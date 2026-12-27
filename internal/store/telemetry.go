package store

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/modality"
)

const (
	unknownTelemetryValue = "unknown"

	maxAuditMetadataBytes = 8192
	maxAuditMetadataText  = 1024
	cutAuditMetadata      = `{"truncated":true}`
)

// PrepareRequestLog gives the row an ID that all write attempts share, and fits
// its values to the request_logs table. Clients and providers choose some of
// these values, and none of them may cost the record of a request.
func PrepareRequestLog(entry *RequestLog) {
	prepareIdentity(&entry.ID, &entry.CreatedAt)
	entry.RequestID = fitRequired(entry.RequestID, 256)
	entry.KeyID = fitRequired(entry.KeyID, 128)
	entry.Model = fitRequired(entry.Model, 512)
	entry.Modality = modality.Modality(fitRequired(string(entry.Modality), 64))
	entry.InterfaceFamily = CleanText(entry.InterfaceFamily, 64)
	entry.TokenSource = CleanText(entry.TokenSource, 64)
	entry.CacheStatus = CleanText(entry.CacheStatus, 64)
	entry.FallbackModel = CleanText(entry.FallbackModel, 512)
	entry.TraceID = CleanText(entry.TraceID, 128)
	entry.Toolset = CleanText(entry.Toolset, 256)
	entry.MCPBinding = CleanText(entry.MCPBinding, 256)
	entry.CostSource = CleanText(entry.CostSource, 64)
	entry.ErrorType = CleanText(entry.ErrorType, 256)
	for _, value := range []*int{
		&entry.ProviderLatencyMs, &entry.TotalLatencyMs, &entry.InputTokens, &entry.OutputTokens, &entry.TotalTokens,
		&entry.CachedInputTokens, &entry.CacheWrite5mTokens, &entry.CacheWrite1hTokens,
	} {
		*value = min(max(*value, 0), math.MaxInt32)
	}
	entry.CostNanos = max(entry.CostNanos, 0)
	entry.StatusCode = min(max(entry.StatusCode, 100), 599)
}

// PrepareAuditEvent does for the audit_events table what PrepareRequestLog does
// for request_logs.
func PrepareAuditEvent(event *AuditEvent) {
	prepareIdentity(&event.ID, &event.CreatedAt)
	event.RequestID = CleanText(event.RequestID, 256)
	event.ActorKeyID = CleanText(event.ActorKeyID, 128)
	event.Kind = fitRequired(event.Kind, 128)
	event.ResourceType = fitRequired(event.ResourceType, 128)
	event.ResourceID = fitRequired(event.ResourceID, 256)
	event.MetadataJSON = fitMetadata(event.MetadataJSON)
}

func prepareIdentity(id *string, createdAt *time.Time) {
	if *id == "" {
		*id = NewID()
	}
	*id = CleanText(*id, 128)
	if createdAt.IsZero() {
		*createdAt = time.Now()
	}
	// PostgreSQL stores microseconds.
	*createdAt = createdAt.UTC().Truncate(time.Microsecond)
}

func fitRequired(value string, limit int) string {
	if value = CleanText(value, limit); value == "" {
		return unknownTelemetryValue
	}
	return value
}

// CleanText returns at most limit characters of value, without the bytes that a
// PostgreSQL text column refuses.
func CleanText(value string, limit int) string {
	value = strings.ReplaceAll(strings.ToValidUTF8(value, "\uFFFD"), "\x00", "")
	if len(value) <= limit {
		return value
	}
	characters := 0
	for index := range value {
		if characters == limit {
			return value[:index]
		}
		characters++
	}
	return value
}

// fitMetadata returns a JSON object that the metadata column accepts. It cuts
// long texts one by one, so that nobody can hide the rest of an audit record
// behind one long value.
func fitMetadata(raw string) string {
	if raw == "" {
		return "{}"
	}
	var metadata map[string]any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&metadata); err != nil || metadata == nil {
		return cutAuditMetadata
	}
	encoded, err := json.Marshal(fitTexts(metadata))
	if err != nil {
		return cutAuditMetadata
	}
	fitted := string(encoded)
	// The column limit applies to the text form of jsonb, which has a space
	// after each comma and colon.
	if len(fitted)+strings.Count(fitted, ",")+strings.Count(fitted, ":") > maxAuditMetadataBytes {
		return cutAuditMetadata
	}
	return fitted
}

func fitTexts(value any) any {
	switch value := value.(type) {
	case string:
		return CleanText(value, maxAuditMetadataText)
	case []any:
		for index := range value {
			value[index] = fitTexts(value[index])
		}
	case map[string]any:
		fitted := make(map[string]any, len(value))
		for name, item := range value {
			fitted[CleanText(name, maxAuditMetadataText)] = fitTexts(item)
		}
		return fitted
	}
	return value
}
