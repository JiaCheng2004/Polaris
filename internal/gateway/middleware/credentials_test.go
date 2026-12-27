package middleware

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestTouch(t *testing.T) {
	for name, test := range map[string]struct {
		update func(context.Context) error
		log    string // a part of it
	}{
		"recorded":           {func(context.Context) error { return nil }, ""},
		"revoked meanwhile":  {func(context.Context) error { return fmt.Errorf("update: %w", store.ErrNotFound) }, ""},
		"deleted meanwhile":  {func(context.Context) error { return identity.ErrCredentialNotFound }, ""},
		"failed":             {func(context.Context) error { return errors.New("connection refused") }, "connection refused"},
		"takes far too long": {func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, "deadline exceeded"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var log bytes.Buffer
				a := &authenticator{logger: slog.New(slog.NewTextHandler(&log, nil))}
				a.touch("test key", test.update)
				time.Sleep(time.Minute)
				synctest.Wait()
				if text := log.String(); !strings.Contains(text, test.log) || (test.log == "") != (text == "") {
					t.Errorf("log = %q, want %q", text, test.log)
				}
			})
		})
	}
}

// A slow store must not collect a goroutine for every request.
func TestTouchIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		running, end := make(chan struct{}, 1000), make(chan struct{})
		a := &authenticator{logger: discardLog()}
		for range 1000 {
			a.touch("test key", func(context.Context) error {
				running <- struct{}{}
				<-end
				return nil
			})
		}
		synctest.Wait()
		if len(running) != cap(credentialTouchSlots) {
			t.Errorf("%d updates at the same time, want %d", len(running), cap(credentialTouchSlots))
		}
		close(end)
		synctest.Wait()
		if len(credentialTouchSlots) != 0 {
			t.Errorf("%d places are still taken", len(credentialTouchSlots))
		}
	})
}

func TestProjectKeyPrefix(t *testing.T) {
	peppers, err := identity.NewPepperSet("one", map[string]string{"one": strings.Repeat("p", 32)})
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.GenerateAPIKey(nil, "live", peppers, identity.APIKeyCredential{ProjectID: "project", PrincipalID: "principal"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := projectKeyPrefix(key.Plaintext), "plr_live_"+key.Credential.ID; got != want {
		t.Errorf("prefix = %q, want %q", got, want)
	}
	if got := projectKeyPrefix("polaris-sk-live-0123456789"); got != "polari" {
		t.Errorf("prefix of another key = %q", got)
	}
}
