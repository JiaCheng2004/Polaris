package projects

import (
	"encoding/json"
	"net/http"

	durableidempotency "github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/gin-gonic/gin"
)

// created stores a new resource and answers with its document. Both are stored in one
// transaction, so that a repeated request gets this answer instead of a second resource.
// The stored copy of a document with a secret is encrypted.
func created(c *gin.Context, document any, secret bool, store func(durableidempotency.Completion) error) error {
	body, err := json.Marshal(document)
	if err != nil {
		return err
	}
	header := c.Writer.Header()
	header.Set("Content-Type", "application/json; charset=utf-8")
	if secret {
		header.Set("Cache-Control", "no-store")
		header.Set("Pragma", "no-cache")
	}
	completion, err := middleware.PrepareDurableIdempotencyCompletion(c, http.StatusCreated, header, body, secret)
	if err != nil {
		return err
	}
	if err := store(completion); err != nil {
		return failure(c.Request.Context(), err)
	}
	middleware.MarkDurableIdempotencyCompleted(c)
	c.Data(http.StatusCreated, header.Get("Content-Type"), body)
	return nil
}
