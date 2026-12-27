//go:build unix

package main

import (
	"net"
	"os"
	"sync"
	"syscall"
	"testing"
)

// What happens to the configuration after the gateway has read it must not be missed,
// even if the gateway is not running yet, and a signal must not end the process.
func TestGatewayNoticesChangesWhileItStarts(t *testing.T) {
	cache, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close() }()
	i := install(t, pong, "drain_delay: 0s")
	t.Setenv("POLARIS_CACHE_DRIVER", "redis")
	t.Setenv("POLARIS_CACHE_URL", "redis://"+cache.Addr().String()+"/0")
	var once sync.Once
	go func() {
		for {
			connection, err := cache.Accept()
			if err != nil {
				return
			}
			once.Do(func() { // the gateway has read its configuration and is starting
				i.configure("drain_delay: 0s", "routing: {aliases: {fresh: openai/gpt-6.2-sol}}\n")
				if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
					t.Error(err)
				}
			})
			_ = connection.Close()
		}
	}()

	i.launch()
	i.eventually("the signal reloads the configuration", i.logged(`"trigger":"signal:hangup"`))
	i.eventually("so does the changed file", i.logged(`"trigger":"fsnotify:`))
	i.answers("fresh")
}
