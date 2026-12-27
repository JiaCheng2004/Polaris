package reliability

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"
)

// Hedge starts further attempts while earlier ones are still running. That hides
// slow answers at the price of paying for two.
type Hedge struct {
	Delay time.Duration // how long to wait for an answer before each further attempt
	Extra int           // how many of those there may be; 0 means no hedging
}

// Race tries candidates, numbered from 0, until one succeeds, and returns its
// value and number. Before every candidate but the first it asks start, naming
// the error that makes the candidate necessary, or nil for a hedge. If start
// refuses after an error, no candidate starts any more, and that error is the
// result unless an attempt that is still running succeeds. None starts either
// once ctx has ended.
//
// Without a hedge the attempts run one after the other in the calling goroutine,
// and the value may go on using ctx, as a stream does. With one they run
// concurrently, and what they started ends when Race returns.
func Race[T any](ctx context.Context, candidates int, hedge Hedge, start func(candidate int, after error) bool, try func(ctx context.Context, candidate int) (T, error)) (T, int, error) {
	if hedge.Extra > 0 {
		return raceHedged(ctx, candidates, hedge, start, try)
	}
	for candidate := 0; ; candidate++ {
		value, err := try(ctx, candidate)
		if err == nil || candidate+1 >= candidates || ctx.Err() != nil || !start(candidate+1, err) {
			return value, candidate, err
		}
	}
}

type raceResult[T any] struct {
	value     T
	candidate int
	err       error
	panicked  error
}

func raceHedged[T any](ctx context.Context, candidates int, hedge Hedge, start func(int, error) bool, try func(context.Context, int) (T, error)) (T, int, error) {
	attempts, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan raceResult[T], candidates) // so that losers can always finish
	started, running := 0, 0
	launch := func() {
		result := raceResult[T]{candidate: started, err: errors.New("the attempt ended without a result")}
		started++
		running++
		go func() {
			defer func() {
				if reason := recover(); reason != nil {
					result.panicked = fmt.Errorf("%v\n\n%s", reason, debug.Stack())
				}
				results <- result
			}()
			result.value, result.err = try(attempts, result.candidate)
		}()
	}

	launch()
	timer := time.NewTimer(hedge.Delay)
	defer timer.Stop()
	var refused *raceResult[T]
	another := func() bool { return refused == nil && started < candidates && ctx.Err() == nil }
	for {
		select {
		case <-timer.C:
			if hedge.Extra > 0 && another() && start(started, nil) {
				hedge.Extra--
				launch()
				timer.Reset(hedge.Delay)
			}
		case result := <-results:
			running--
			switch {
			case result.panicked != nil:
				panic(result.panicked) //nolint:forbidigo // of another goroutine, here the caller can recover from it
			case result.err == nil:
				return result.value, result.candidate, nil
			case !another():
			case start(started, result.err):
				launch()
				timer.Reset(hedge.Delay)
			default:
				refused = &result
			}
			if running == 0 {
				if refused != nil {
					result = *refused
				}
				return result.value, result.candidate, result.err
			}
		}
	}
}
