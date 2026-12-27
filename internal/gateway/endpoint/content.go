package endpoint

import (
	"io"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/gin-gonic/gin"
)

// Send copies content to the caller and returns how much of it. If the caller has
// gone, the error says so. Other errors are those of the content.
func Send(c *gin.Context, content io.Reader) (int64, error) {
	caller := &callerWriter{writer: c.Writer}
	// Hiding the other methods of the content makes the copy go through the buffer.
	// The caller gets the same time to accept each part, however large it is.
	sent, err := io.CopyBuffer(caller, struct{ io.Reader }{content}, make([]byte, 64<<10))
	if caller.gone {
		err = apierror.Disconnected(err)
	}
	return sent, err
}

type callerWriter struct {
	writer io.Writer
	gone   bool
}

func (w *callerWriter) Write(part []byte) (int, error) {
	n, err := w.writer.Write(part)
	w.gone = err != nil
	return n, err
}
