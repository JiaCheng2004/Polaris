package realtime

import (
	"encoding/base64"
	"errors"
	"net/http"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	gwruntime "github.com/JiaCheng2004/Polaris/internal/gateway/runtime"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

const (
	maxMessageBytes = 8 << 20
	pongWait        = 45 * time.Second
	pingInterval    = 20 * time.Second
	writeWait       = 10 * time.Second
	closeWait       = time.Second // for the client to confirm that it has read everything
)

// checkUpgrade refuses requests that cannot become a WebSocket. It comes before
// anything else, because a secret works only once: a proxy that drops the upgrade
// headers would use up every session.
func checkUpgrade(c *gin.Context, runtime *gwruntime.Holder) error {
	header := c.Request.Header
	key, err := base64.StdEncoding.DecodeString(header.Get("Sec-WebSocket-Key"))
	if !websocket.IsWebSocketUpgrade(c.Request) || header.Get("Sec-WebSocket-Version") != "13" || err != nil || len(key) != 16 {
		c.Header("Connection", "Upgrade")
		c.Header("Upgrade", "websocket")
		c.Header("Sec-WebSocket-Version", "13")
		return apierror.NewError(http.StatusUpgradeRequired, "invalid_request_error", "websocket_upgrade_required", "", "This endpoint accepts WebSocket connections only.")
	}
	if !middleware.WebSocketOriginAllowed(c, runtime) {
		return apierror.NewError(http.StatusForbidden, "permission_error", "cors_origin_not_allowed", "", "The origin of the WebSocket is not allowed.")
	}
	return nil
}

// socket is the connection to a client. One goroutine reads from it and one
// writes to it.
type socket struct{ conn *websocket.Conn }

func accept(c *gin.Context) (*socket, error) {
	upgrader := websocket.Upgrader{
		CheckOrigin: func(*http.Request) bool { return true },                // checkUpgrade has done that
		Error:       func(http.ResponseWriter, *http.Request, int, error) {}, // left to the caller
	}
	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(maxMessageBytes)
	extend := func(string) error { return conn.SetReadDeadline(time.Now().Add(pongWait)) }
	conn.SetPongHandler(extend)
	_ = extend("")
	return &socket{conn}, nil
}

func (s *socket) read() ([]byte, error) {
	_, message, err := s.conn.ReadMessage()
	return message, err
}

func (s *socket) write(event any) error {
	_ = s.conn.SetWriteDeadline(time.Now().Add(writeWait))
	return s.conn.WriteJSON(event)
}

func (s *socket) ping() error {
	return s.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait))
}

// sayGoodbye tells the client that nothing will follow.
func (s *socket) sayGoodbye(code int, reason string) {
	_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(writeWait))
}

// awaitGoodbye reads until the client has closed its side, too.
func (s *socket) awaitGoodbye() {
	for {
		if _, err := s.read(); err != nil {
			return
		}
	}
}

func (s *socket) close() { _ = s.conn.Close() }

// clientLeft explains an error from read.
func clientLeft(err error) ending {
	switch {
	case websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseNoStatusReceived):
		return ending{gone: true}
	case errors.Is(err, websocket.ErrReadLimit):
		return ending{gone: true, failure: inputLimitExceeded()} // the socket has told the client
	default:
		return ending{gone: true, failure: apierror.Disconnected(err)}
	}
}
