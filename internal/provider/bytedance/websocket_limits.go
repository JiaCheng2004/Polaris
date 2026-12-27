package bytedance

import (
	"context"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxProviderWebSocketMessageBytes int64 = 2 << 20
	providerWebSocketIdleTimeout           = 90 * time.Second
	providerWebSocketWriteTimeout          = 10 * time.Second
)

func configureProviderWebSocket(conn *websocket.Conn, idleTimeout time.Duration) error {
	if conn == nil {
		return nil
	}
	if idleTimeout <= 0 {
		idleTimeout = providerWebSocketIdleTimeout
	}
	conn.SetReadLimit(maxProviderWebSocketMessageBytes)
	if err := refreshProviderWebSocketDeadline(conn, idleTimeout); err != nil {
		return err
	}
	conn.SetPongHandler(func(string) error { return refreshProviderWebSocketDeadline(conn, idleTimeout) })
	return nil
}

func runProviderWebSocketHeartbeat(ctx context.Context, done <-chan struct{}, conn *websocket.Conn, idleTimeout time.Duration) {
	if conn == nil {
		return
	}
	if idleTimeout <= 0 {
		idleTimeout = providerWebSocketIdleTimeout
	}
	interval := max(min(idleTimeout/2, 30*time.Second), time.Second)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(providerWebSocketWriteTimeout)); err != nil {
				_ = conn.Close()
				return
			}
		}
	}
}

func refreshProviderWebSocketDeadline(conn *websocket.Conn, idleTimeout time.Duration) error {
	if idleTimeout <= 0 {
		idleTimeout = providerWebSocketIdleTimeout
	}
	return conn.SetReadDeadline(time.Now().Add(idleTimeout))
}
