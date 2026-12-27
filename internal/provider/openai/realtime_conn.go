package openai

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/execution"
	"github.com/JiaCheng2004/Polaris/internal/transport"
	"github.com/gorilla/websocket"
)

const (
	realtimeHandshakeTimeout = 10 * time.Second
	realtimeWriteTimeout     = 10 * time.Second
	realtimeCloseTimeout     = time.Second
	realtimeIdleTimeout      = 90 * time.Second // outside a gateway request
	realtimePingInterval     = 30 * time.Second
	maxRealtimeMessageBytes  = 2 << 20
)

// realtimeConn is the connection of one session. One goroutine may read while
// another writes; close may be called at any time.
type realtimeConn struct {
	socket      *websocket.Conn
	attempt     *execution.Attempt
	idleTimeout time.Duration
	closing     sync.Once
	closed      chan struct{}
}

func (a *realtimeAdapter) dial(ctx context.Context) (*realtimeConn, error) {
	dialer := websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: realtimeHandshakeTimeout}
	header := http.Header{"Authorization": {"Bearer " + a.client.APIKey()}}
	socket, attempt, resp, err := transport.DialWebSocket(ctx, "openai", &dialer, a.address, header)
	if err != nil {
		if resp != nil && resp.StatusCode >= http.StatusBadRequest {
			return nil, a.client.ResponseError(resp)
		}
		return nil, apierror.ProviderTransportError(err, realtimeProvider)
	}
	conn := &realtimeConn{socket: socket, attempt: attempt, idleTimeout: execution.StreamIdleTimeout(ctx), closed: make(chan struct{})}
	if conn.idleTimeout <= 0 {
		conn.idleTimeout = realtimeIdleTimeout
	}
	socket.SetReadLimit(maxRealtimeMessageBytes)
	socket.SetPongHandler(func(string) error { return conn.extendDeadline() })
	return conn, nil
}

func (c *realtimeConn) extendDeadline() error {
	return c.socket.SetReadDeadline(time.Now().Add(c.idleTimeout))
}

func (c *realtimeConn) read() ([]byte, error) {
	if err := c.extendDeadline(); err != nil {
		return nil, err
	}
	_, message, err := c.socket.ReadMessage()
	return message, err
}

func (c *realtimeConn) write(message any) error {
	if err := c.socket.SetWriteDeadline(time.Now().Add(realtimeWriteTimeout)); err != nil {
		return err
	}
	return c.socket.WriteJSON(message)
}

// fail counts err against the model. The attempt keeps only the first failure,
// so a mistake of the client, which the session survives, must not take the place
// of a real one.
func (c *realtimeConn) fail(err error) {
	if apierror.From(err).Class() != apierror.ClassFinal {
		c.attempt.Fail(err)
	}
}

// keepAlive pings OpenAI until the connection closes. The answers extend the
// read deadline while the client is silent, which can take any length of time.
func (c *realtimeConn) keepAlive() {
	ticker := time.NewTicker(min(max(c.idleTimeout/3, time.Millisecond), realtimePingInterval))
	defer ticker.Stop()
	for {
		select {
		case <-c.closed:
			return
		case <-ticker.C:
			// If this fails, so does the read that waits for the answer.
			_ = c.socket.WriteControl(websocket.PingMessage, nil, time.Now().Add(realtimeWriteTimeout))
		}
	}
}

// close ends the connection and reports its outcome. It cuts off a write that
// hangs.
func (c *realtimeConn) close() {
	c.closing.Do(func() {
		close(c.closed)
		_ = c.socket.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(realtimeCloseTimeout))
		_ = c.socket.Close()
		c.attempt.Finish()
	})
}
