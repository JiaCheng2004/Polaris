package middleware

import (
	"net/http"
	"time"

	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
)

// WriteTimeout limits how long a caller may take to accept each part of an answer.
// The write timeout of http.Server counts from the arrival of the request instead,
// so it would cut off every answer that a model takes longer to write. It belongs
// before all middleware that can answer.
func WriteTimeout(runtime *gwruntime.Holder) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit := RuntimeSnapshot(c, runtime).Config.Server.WriteTimeout
		writer := &timedWriter{ResponseWriter: c.Writer, control: http.NewResponseController(c.Writer), limit: limit}
		writer.stop()
		c.Writer = writer
		c.Next()
		writer.start() // The server sends what is still buffered, often the whole answer.
	}
}

// timedWriter runs the clock only while the caller is being sent something. A
// deadline that passes in between could not be extended any more.
type timedWriter struct {
	gin.ResponseWriter
	control *http.ResponseController
	limit   time.Duration
}

func (w *timedWriter) start() { _ = w.control.SetWriteDeadline(time.Now().Add(w.limit)) }
func (w *timedWriter) stop()  { _ = w.control.SetWriteDeadline(time.Time{}) }

func (w *timedWriter) Write(data []byte) (int, error) {
	w.start()
	defer w.stop()
	return w.ResponseWriter.Write(data)
}

func (w *timedWriter) WriteString(data string) (int, error) {
	w.start()
	defer w.stop()
	return w.ResponseWriter.WriteString(data)
}

func (w *timedWriter) Flush() {
	w.start()
	defer w.stop()
	w.ResponseWriter.Flush()
}

// Unwrap is for http.ResponseController.
func (w *timedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
