package execution

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestExposureIsTheWorstThatCallsCanHaveSetOff(t *testing.T) {
	answered := func(status int) func(*Attempt) { return func(a *Attempt) { a.Responded(status) } }
	unreachable := func(a *Attempt) { a.FailUnreachable(errors.New("connection refused")) }
	broken := func(a *Attempt) { a.Fail(errors.New("connection reset")) }
	for name, test := range map[string]struct {
		calls []func(*Attempt)
		want  Exposure
		lost  bool
	}{
		"none":                       {nil, Unsent, false},
		"unreachable":                {[]func(*Attempt){unreachable, unreachable}, Unsent, false},
		"answered":                   {[]func(*Attempt){answered(200)}, Exposed, false},
		"connection without answer":  {[]func(*Attempt){broken}, Exposed, true},
		"ended without a reason":     {[]func(*Attempt){func(*Attempt) {}}, Exposed, false},
		"redirect":                   {[]func(*Attempt){answered(302)}, Refused, false},
		"bad request":                {[]func(*Attempt){answered(400)}, Refused, false},
		"rate limit":                 {[]func(*Attempt){answered(429)}, Refused, false},
		"server error":               {[]func(*Attempt){answered(500)}, Refused, false},
		"unavailable":                {[]func(*Attempt){answered(503)}, Refused, false},
		"overloaded":                 {[]func(*Attempt){answered(529)}, Refused, false},
		"request timeout":            {[]func(*Attempt){answered(408)}, Exposed, true},
		"proxy without an answer":    {[]func(*Attempt){answered(502)}, Exposed, true},
		"proxy that gave up":         {[]func(*Attempt){answered(504)}, Exposed, true},
		"Cloudflare without answer":  {[]func(*Attempt){answered(524)}, Exposed, true},
		"error body cut off":         {[]func(*Attempt){func(a *Attempt) { a.Responded(500); broken(a) }}, Refused, false},
		"answer cut off":             {[]func(*Attempt){func(a *Attempt) { a.Responded(200); broken(a) }}, Exposed, true},
		"unreachable, then refused":  {[]func(*Attempt){unreachable, answered(500)}, Refused, false},
		"refused, then answered":     {[]func(*Attempt){answered(500), answered(200)}, Exposed, false},
		"lost, then answered":        {[]func(*Attempt){answered(502), answered(200)}, Exposed, true},
		"answered, then unreachable": {[]func(*Attempt){answered(200), unreachable}, Exposed, false},
	} {
		t.Run(name, func(t *testing.T) {
			var calls Calls
			ctx := calls.Follow(WithModel(context.Background(), "acme/large"))
			for _, end := range test.calls {
				attempt := begin(t, ctx)
				if got := calls.Exposure(); got != Exposed {
					t.Fatalf("exposure during a call = %d, want %d", got, Exposed)
				}
				end(attempt)
				attempt.Finish()
				attempt.Finish()
			}
			if got := calls.Exposure(); got != test.want {
				t.Fatalf("exposure = %d, want %d", got, test.want)
			}
			if calls.Lost() != test.lost {
				t.Errorf("lost = %t", calls.Lost())
			}
		})
	}
}

func TestOnlyCallsToModelsAreFollowed(t *testing.T) {
	var calls Calls
	followed := calls.Follow(WithModel(context.Background(), "acme/large"))
	for name, ctx := range map[string]context.Context{
		"no model":         WithModel(followed, ""),
		"other context":    WithModel(context.Background(), "acme/large"),
		"refused":          WithGate(followed, &fakeGate{refusal: errors.New("circuit open")}),
		"after a shutdown": cancelled(followed),
	} {
		if attempt, err := Begin(ctx, "acme"); err == nil {
			defer attempt.Finish()
		}
		if got := calls.Exposure(); got != Unsent {
			t.Fatalf("%s: exposure = %d, want %d", name, got, Unsent)
		}
	}
	attempt, err := Begin(followed, "")
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Finish()
	if got := calls.Exposure(); got != Unsent {
		t.Fatalf("download for no provider: exposure = %d, want %d", got, Unsent)
	}
}

func cancelled(ctx context.Context) context.Context {
	ctx, cancel := WithScope(ctx, 1, time.Minute, time.Minute)
	cancel()
	return ctx
}
