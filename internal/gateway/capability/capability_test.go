package capability

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/config"
)

type claims struct {
	Project string `json:"p"`
	Size    int    `json:"s,omitempty"`
}

var (
	oldKey, newKey = strings.Repeat("o", 32), strings.Repeat("n", 32)
	keys           = config.KeySetConfig{ActiveKeyID: "old", Keys: map[string]string{"old": oldKey, "short": "secret"}}
	issued         = claims{Project: "acme", Size: 7}
)

func issue(t *testing.T, kind string, lifetime time.Duration) string {
	t.Helper()
	token, err := Issue(keys, kind, issued, time.Now().Add(lifetime))
	if err != nil || !strings.HasPrefix(token, kind) {
		t.Fatalf("Issue() = %q, %v", token, err)
	}
	return token
}

func TestTokenComesBackUnchanged(t *testing.T) {
	token := issue(t, "flt_", time.Minute)
	got, expiresAt, err := Open[claims](keys, "flt_", token)
	if err != nil || got != issued {
		t.Fatalf("Open() = %+v, %v", got, err)
	}
	if left := time.Until(expiresAt); left <= 58*time.Second || left > time.Minute {
		t.Errorf("the token expires in %v", left)
	}
	rotated := config.KeySetConfig{ActiveKeyID: "new", Keys: map[string]string{"new": newKey, "old": oldKey}}
	if _, _, err := Open[claims](rotated, "flt_", token); err != nil {
		t.Errorf("Open() after a rotation: %v", err)
	}
	delete(rotated.Keys, "old")
	if _, _, err := Open[claims](rotated, "flt_", token); !errors.Is(err, ErrInvalid) {
		t.Errorf("Open() without the key: %v", err)
	}
}

// The ID of a session is part of a URL, so it ends up in logs. It must not be
// possible to make the secret of the session from it.
func TestKindOfATokenIsSigned(t *testing.T) {
	token := issue(t, "audsess_", time.Minute)
	for _, kind := range []string{"audsec_", "aud", ""} {
		forged := kind + strings.TrimPrefix(token, "audsess_")
		if _, _, err := Open[claims](keys, kind, forged); !errors.Is(err, ErrInvalid) {
			t.Errorf("a token of another kind opens as %q: %v", kind, err)
		}
	}
	if _, _, err := Open[claims](keys, "audsec_", token); !errors.Is(err, ErrInvalid) {
		t.Errorf("Open() = %v", err)
	}
}

func TestChangedTokensAreRefused(t *testing.T) {
	token := issue(t, "flt_", time.Minute)
	payload, signed, _ := strings.Cut(strings.TrimPrefix(token, "flt_"), ".")
	resigned := func(key, keyID string) string {
		document, _ := json.Marshal(envelope[claims]{KeyID: keyID, ExpiresAt: time.Now().Add(time.Hour).Unix(), Claims: issued})
		payload := base64.RawURLEncoding.EncodeToString(document)
		return "flt_" + payload + "." + signature(key, "flt_", payload)
	}
	if _, _, err := Open[claims](keys, "flt_", resigned(oldKey, "old")); err != nil {
		t.Fatalf("the test does not make valid tokens: %v", err)
	}
	unreadable := base64.RawURLEncoding.EncodeToString([]byte(`{"k":"old","e":9999999999,"c":"acme"}`))
	for name, changed := range map[string]string{
		"empty":              "",
		"only the kind":      "flt_",
		"no signature":       "flt_" + payload,
		"an empty one":       "flt_" + payload + ".",
		"half of it":         "flt_" + payload + "." + signed[:20],
		"more of it":         token + "A",
		"a line break":       "flt_" + payload + "\n." + signed,
		"another payload":    "flt_" + payload[1:] + "." + signed,
		"no base64":          "flt_%%%." + signed,
		"no document":        "flt_AAAA." + signature(oldKey, "flt_", "AAAA"),
		"an unknown key":     resigned(oldKey, "unknown"),
		"no key":             resigned("", ""),
		"another key":        resigned(newKey, "old"),
		"a key that is weak": resigned("secret", "short"),
		"other claims":       "flt_" + unreadable + "." + signature(oldKey, "flt_", unreadable),
	} {
		if got, _, err := Open[claims](keys, "flt_", changed); !errors.Is(err, ErrInvalid) || got != (claims{}) {
			t.Errorf("%s: Open() = %+v, %v", name, got, err)
		}
	}
}

func TestTokensExpire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		token := issue(t, "flt_", time.Minute)
		time.Sleep(time.Minute - time.Second)
		if _, _, err := Open[claims](keys, "flt_", token); err != nil {
			t.Errorf("Open() before the end: %v", err)
		}
		time.Sleep(time.Second)
		if got, _, err := Open[claims](keys, "flt_", token); !errors.Is(err, ErrExpired) || got != (claims{}) {
			t.Errorf("Open() at the end = %+v, %v", got, err)
		}
		if _, _, err := Open[claims](keys, "flt_", token+"A"); !errors.Is(err, ErrInvalid) {
			t.Errorf("a forged token is called expired: %v", err)
		}
	})
}

func TestIssueNeedsAKey(t *testing.T) {
	for name, keys := range map[string]config.KeySetConfig{
		"none":    {},
		"unknown": {ActiveKeyID: "unknown", Keys: map[string]string{"old": oldKey}},
		"weak":    {ActiveKeyID: "short", Keys: map[string]string{"short": "secret"}},
	} {
		if token, err := Issue(keys, "flt_", issued, time.Now()); !errors.Is(err, ErrNoKey) || token != "" {
			t.Errorf("%s: Issue() = %q, %v", name, token, err)
		}
		if err := Ready(keys); !errors.Is(err, ErrNoKey) {
			t.Errorf("%s: Ready() = %v", name, err)
		}
	}
	if err := Ready(keys); err != nil {
		t.Errorf("Ready() = %v", err)
	}
	if _, err := Issue(keys, "flt_", make(chan int), time.Now()); err == nil {
		t.Error("claims that JSON cannot express were signed")
	}
}

func FuzzOpen(f *testing.F) {
	valid, _ := Issue(keys, "flt_", issued, time.Now().Add(time.Hour))
	f.Add(valid)
	f.Add("flt_e30.e30")
	f.Fuzz(func(t *testing.T, token string) {
		if _, _, err := Open[claims](keys, "flt_", token); err == nil && token != valid {
			t.Errorf("%q is valid", token)
		}
	})
}
