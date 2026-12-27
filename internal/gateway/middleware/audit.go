package middleware

import (
	"encoding/json"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/gin-gonic/gin"
)

// AuditEvent describes what the caller of a request did to a resource, or could not do.
func AuditEvent(c *gin.Context, kind, resourceType, resourceID string, metadata map[string]any) store.AuditEvent {
	auth := GetAuthContext(c)
	encoded := []byte("{}")
	if len(metadata) > 0 {
		encoded, _ = json.Marshal(metadata)
	}
	return store.AuditEvent{
		OrganizationID: auth.OrganizationID,
		ProjectID:      auth.ProjectID,
		RequestID:      GetRequestID(c),
		ActorKeyID:     auth.KeyID,
		Kind:           kind,
		ResourceType:   resourceType,
		ResourceID:     resourceID,
		MetadataJSON:   string(encoded),
		CreatedAt:      time.Now().UTC(),
	}
}
