// Package httputil turns handlers that return errors into gin handlers, and
// renders the errors of the gateway.
package httputil

import (
	"strconv"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/gin-gonic/gin"
)

// Handler answers a request, or returns the error to answer it with. It may also
// return an error after it has begun to answer.
type Handler func(c *gin.Context) error

// Handle turns h into a gin handler.
func Handle(h Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := h(c); err != nil {
			WriteError(c, err)
		}
	}
}

// WriteError renders err as the error envelope and aborts the request. An error
// that is not canonical becomes a generic 500. The access log reports err itself. If
// the answer has begun, only a broken connection can still tell the caller.
func WriteError(c *gin.Context, err error) {
	apiErr := apierror.From(err)
	if err == nil {
		err = apiErr
	}
	_ = c.Error(err)
	if c.Writer.Written() {
		AbortCommittedResponse()
	}
	if wait := apiErr.RetryAfter; wait > 0 {
		seconds := (wait + time.Second - 1) / time.Second
		c.Header("Retry-After", strconv.FormatInt(int64(seconds), 10))
	}
	c.AbortWithStatusJSON(apiErr.Status, apiErr.Envelope())
}
