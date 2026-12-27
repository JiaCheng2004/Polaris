package endpoint

import (
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/gin-gonic/gin"
)

type closedWriter struct{ *httptest.ResponseRecorder }

func (closedWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// Whether the caller or the source has failed decides whom the logs blame.
func TestSend(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	if sent, err := Send(c, strings.NewReader("content")); sent != 7 || err != nil || recorder.Body.String() != "content" {
		t.Errorf("Send() = %d, %v after %q", sent, err, recorder.Body)
	}

	broken := errors.New("the storage is down")
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	if sent, err := Send(c, io.MultiReader(strings.NewReader("con"), iotest.ErrReader(broken))); sent != 3 || !errors.Is(err, broken) {
		t.Errorf("Send() = %d, %v from a broken source", sent, err)
	}

	c, _ = gin.CreateTestContext(closedWriter{httptest.NewRecorder()})
	_, err := Send(c, strings.NewReader("content"))
	var failure *apierror.APIError
	if !errors.As(err, &failure) || failure.Status != 499 || failure.Type != apierror.ClientDisconnected {
		t.Errorf("Send() = %v to a caller who has gone", err)
	}
}
