package execution

import (
	"context"
	"net/http"
	"sync"
)

// Exposure tells what calls to models can have set off at providers.
type Exposure int

const (
	// Exposed means that a provider may have worked, and may charge for it.
	Exposed Exposure = iota
	// Refused means that every call was answered with an error, for which providers
	// do not charge.
	Refused
	// Unsent means that no call reached a provider: its circuit was open, or no
	// connection could be made.
	Unsent
)

// Calls follows calls to models. The zero value has followed none yet.
type Calls struct {
	mu      sync.Mutex
	exposed int
	refused int
	lost    bool
}

type callsKey struct{}

// Follow makes c follow the calls made with the returned context to the model that
// the context names. Requests that serve no model, such as file uploads and those for
// access tokens, do not count.
func (c *Calls) Follow(ctx context.Context) context.Context {
	return context.WithValue(ctx, callsKey{}, c)
}

// Exposure returns the worst that the calls can have set off so far. One that has not
// ended yet counts as exposed.
func (c *Calls) Exposure() Exposure {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.exposed > 0:
		return Exposed
	case c.refused > 0:
		return Refused
	default:
		return Unsent
	}
}

func (c *Calls) begin() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.exposed++
}

func (c *Calls) end(outcome Outcome) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case outcome.Unreachable:
		c.exposed--
	case refusal(outcome.Status):
		c.exposed--
		c.refused++
	case outcome.Err != nil || outcome.Status >= http.StatusBadRequest:
		c.lost = true
	}
}

// Lost reports whether a call has failed for which a provider may charge all the same. What
// it used is not known, even if the call was repeated and then answered.
func (c *Calls) Lost() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lost
}

// refusal reports whether a response with this status means that the provider has not
// served the request. With some, a server in between only says that it did not get the
// answer, for which the model may have worked.
func refusal(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusBadGateway, http.StatusGatewayTimeout:
		return false
	case 529: // overloaded
		return true
	}
	return status >= http.StatusMultipleChoices && status < 520 // from there on Cloudflare lost the answer
}
