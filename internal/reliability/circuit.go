package reliability

import (
	"sync"
	"time"
)

const (
	windowSeconds = 30 // how far a circuit looks back

	// Failures are often known long before successes: a refused request ends at
	// once, a long answer after a minute. Requests younger than this count as
	// successful, or every increase in traffic would look like an outage.
	graceSeconds = 20

	latencyWeight = 0.2 // of a new sample in the moving average
)

// State tells whether a circuit lets requests pass. The zero value is Closed.
type State int

const (
	Closed   State = iota // all requests pass
	Open                  // none passes
	HalfOpen              // a few pass, to find out whether the target has recovered
)

func (s State) String() string {
	switch s {
	case Open:
		return "open"
	case HalfOpen:
		return "half_open"
	default:
		return "closed"
	}
}

// MarshalText implements encoding.TextMarshaler.
func (s State) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// BreakerConfig sets when a circuit opens and closes. Values of zero mean the
// defaults.
type BreakerConfig struct {
	ErrorRate      float64       // share of failed requests that opens the circuit
	MinSamples     int           // how many requests must have ended before it can open
	OpenFor        time.Duration // how long it stays open before it lets probes pass
	HalfOpenProbes int           // how many probes must succeed to close it
}

func (c BreakerConfig) withDefaults() BreakerConfig {
	if c.ErrorRate <= 0 {
		c.ErrorRate = 0.5
	}
	if c.MinSamples <= 0 {
		c.MinSamples = 20
	}
	if c.OpenFor <= 0 {
		c.OpenFor = 30 * time.Second
	}
	if c.HalfOpenProbes <= 0 {
		c.HalfOpenProbes = 3
	}
	return c
}

// circuit keeps requests away from a target while too many of them fail.
//
// Every change of its state begins a new phase, and only requests admitted in
// the current phase count. A request that was sent during an outage and fails
// after it therefore cannot open the circuit again.
type circuit struct {
	provider, model string
	metrics         MetricsSink
	created         time.Time

	mu       sync.Mutex
	state    State
	phase    int
	since    time.Time // when the phase began
	inflight int
	probing  int // probes of this phase that are still undecided
	passed   int // probes of this phase that succeeded

	window    [windowSeconds]second
	latency   time.Duration // moving average over successful requests
	latencyAt int64         // the second of its last sample
}

// second counts the requests of one second since the circuit was created.
type second struct {
	number  int64
	running int // admitted in this second and still undecided
	ended   int
	failed  int
}

// ticket is the permission for one request to pass a circuit, whose lock also
// guards it. The zero value belongs to no circuit.
type ticket struct {
	circuit  *circuit
	phase    int
	admitted int64
	proven   bool // the probe has already passed
	ended    bool
}

// admit lets a request pass, or says why not. A limit of 0 is none.
func (c *circuit) admit(now time.Time, cfg BreakerConfig, limit int) (ticket, refusal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if reason := c.refusal(now, cfg, limit); reason != "" {
		return ticket{}, reason
	}
	if c.state == Open {
		c.enter(HalfOpen, now)
	}
	c.inflight++
	admitted := c.second(now)
	if c.state == HalfOpen {
		c.probing++
	} else {
		c.at(admitted).running++
	}
	return ticket{circuit: c, phase: c.phase, admitted: admitted}, ""
}

// refusal tells why a request sent now would not pass, if so.
func (c *circuit) refusal(now time.Time, cfg BreakerConfig, limit int) refusal {
	switch {
	case c.state == Open && now.Sub(c.since) < cfg.OpenFor,
		// At least one probe must be possible, even if a reload asked for fewer
		// than have passed already.
		c.state == HalfOpen && c.probing >= max(1, cfg.HalfOpenProbes-c.passed):
		return circuitOpen
	case limit > 0 && c.inflight >= limit:
		return providerFull
	}
	return ""
}

// began records that the target has begun to answer. That is enough for a probe,
// whose answer can take minutes to end.
func (t *ticket) began(now time.Time, cfg BreakerConfig) {
	c := t.circuit
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !t.ended && t.phase == c.phase && c.state == HalfOpen {
		t.pass(now, cfg)
	}
}

// settle ends the request. Only the first call counts. A latency of 0 is
// unknown.
func (t *ticket) settle(result verdict, latency time.Duration, now time.Time, cfg BreakerConfig) {
	c := t.circuit
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.ended {
		return
	}
	t.ended = true
	c.inflight--
	switch {
	case t.phase != c.phase:
	case c.state == Closed:
		if s := &c.window[t.admitted%windowSeconds]; s.number == t.admitted {
			s.running--
		}
		c.record(result, latency, now, cfg)
	case result == failed:
		c.enter(Open, now)
	case result == unknown && !t.proven:
		c.probing--
	case result != unknown:
		t.pass(now, cfg)
	}
}

// pass counts a successful probe once.
func (t *ticket) pass(now time.Time, cfg BreakerConfig) {
	if t.proven {
		return
	}
	t.proven = true
	c := t.circuit
	c.probing--
	c.passed++
	if c.passed >= cfg.HalfOpenProbes {
		c.enter(Closed, now)
	}
}

func (c *circuit) record(result verdict, latency time.Duration, now time.Time, cfg BreakerConfig) {
	current := c.second(now)
	switch result {
	case succeeded:
		c.at(current).ended++
		if latency > 0 {
			if c.latency == 0 || current-c.latencyAt >= windowSeconds {
				c.latency = latency
			}
			c.latency += time.Duration(latencyWeight * float64(latency-c.latency))
			c.latencyAt = current
		}
	case failed:
		s := c.at(current)
		s.ended++
		s.failed++
		if ended, errorRate := c.rate(current); ended >= cfg.MinSamples && errorRate >= cfg.ErrorRate {
			c.enter(Open, now)
		}
	}
}

func (c *circuit) enter(state State, now time.Time) {
	c.metrics.IncBreakerTransition(c.provider, c.model, c.state.String(), state.String())
	c.state, c.since = state, now
	c.phase++
	c.probing, c.passed = 0, 0
	if state == Closed {
		c.window = [windowSeconds]second{}
	}
}

func (c *circuit) second(now time.Time) int64 { return int64(now.Sub(c.created) / time.Second) }

// at returns the counters of a second, which replaces the one before the window.
func (c *circuit) at(number int64) *second {
	s := &c.window[number%windowSeconds]
	if s.number != number {
		*s = second{number: number}
	}
	return s
}

// rate returns how many requests have ended within the window, and the share of
// requests that failed.
func (c *circuit) rate(current int64) (ended int, errorRate float64) {
	var all, failures int
	for _, s := range c.window {
		age := current - s.number
		if age >= windowSeconds {
			continue
		}
		ended += s.ended
		failures += s.failed
		all += s.ended
		if age < graceSeconds {
			all += s.running
		}
	}
	if all == 0 {
		return ended, 0
	}
	return ended, float64(failures) / float64(all)
}

// reading is what a circuit shows at one moment.
type reading struct {
	state     State
	refusal   refusal
	samples   int
	errorRate float64
	latency   time.Duration
	inflight  int
}

// read works on a nil circuit, which nothing has passed yet.
func (c *circuit) read(now time.Time, cfg BreakerConfig, limit int) reading {
	if c == nil {
		return reading{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.second(now)
	r := reading{state: c.state, refusal: c.refusal(now, cfg, limit), inflight: c.inflight}
	if c.state == Open && now.Sub(c.since) >= cfg.OpenFor {
		r.state = HalfOpen // The next request is a probe.
	}
	r.samples, r.errorRate = c.rate(current)
	if current-c.latencyAt < windowSeconds {
		r.latency = c.latency
	}
	return r
}
