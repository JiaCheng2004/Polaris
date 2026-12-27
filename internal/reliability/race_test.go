package reliability

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// attempt describes how one candidate behaves.
type attempt struct {
	takes time.Duration
	err   error
	panic bool
}

// raced runs the attempts and records when each started and was asked for.
func raced(ctx context.Context, hedge Hedge, attempts []attempt, start func(candidate int, after error) bool) (log []string, winner int, err error) {
	begun := time.Now()
	entries := make(chan string, 100)
	note := func(format string, args ...any) {
		entries <- fmt.Sprintf("%v ", time.Since(begun)) + fmt.Sprintf(format, args...)
	}
	value, winner, err := Race(ctx, len(attempts), hedge, func(candidate int, after error) bool {
		allowed := start == nil || start(candidate, after)
		if !allowed {
			note("refuse %d after %v", candidate, after)
		}
		return allowed
	}, func(ctx context.Context, candidate int) (int, error) {
		note("try %d", candidate)
		current := attempts[candidate]
		select {
		case <-time.After(current.takes):
		case <-ctx.Done():
			note("cancel %d", candidate)
			return 0, ctx.Err()
		}
		if current.panic {
			panic("adapter bug")
		}
		return candidate, current.err
	})
	if err == nil && value != winner {
		panic("the value does not belong to the winner")
	}
	synctest.Wait()
	for len(entries) > 0 {
		log = append(log, <-entries)
	}
	return log, winner, err
}

func TestRace(t *testing.T) {
	first, second := errors.New("first"), errors.New("second")
	hedged := Hedge{Delay: time.Second, Extra: 1}
	afterErrorsOnly := func(_ int, after error) bool { return after != nil }
	hedgesOnly := func(_ int, after error) bool { return after == nil }
	tests := []struct {
		name     string
		hedge    Hedge
		attempts []attempt
		start    func(int, error) bool
		want     string
		winner   int
		err      error
	}{
		{name: "one candidate", attempts: []attempt{{}}, want: "0s try 0"},
		{name: "one candidate fails", attempts: []attempt{{err: first}}, want: "0s try 0", err: first},
		{name: "failover", attempts: []attempt{{takes: time.Second, err: first}, {}}, want: "0s try 0, 1s try 1", winner: 1},
		{name: "failover without hedges", hedge: Hedge{Delay: time.Millisecond}, attempts: []attempt{{takes: time.Second, err: first}, {}}, want: "0s try 0, 1s try 1", winner: 1},
		{name: "all fail", attempts: []attempt{{err: first}, {err: second}}, want: "0s try 0, 0s try 1", winner: 1, err: second},
		{name: "final failure", attempts: []attempt{{err: first}, {}}, start: hedgesOnly, want: "0s try 0, 0s refuse 1 after first", err: first},

		{name: "hedge not needed", hedge: hedged, attempts: []attempt{{}, {}}, want: "0s try 0"},
		{name: "hedge wins", hedge: hedged, attempts: []attempt{{takes: time.Minute}, {takes: time.Second}}, want: "0s try 0, 1s try 1, 2s cancel 0", winner: 1},
		{name: "hedge loses", hedge: hedged, attempts: []attempt{{takes: 2 * time.Second}, {takes: time.Minute}}, want: "0s try 0, 1s try 1, 2s cancel 1"},
		{name: "one hedge only", hedge: hedged, attempts: []attempt{{takes: 5 * time.Second}, {takes: time.Minute}, {}}, want: "0s try 0, 1s try 1, 5s cancel 1"},
		{name: "more hedges than candidates", hedge: Hedge{Delay: time.Second, Extra: 9}, attempts: []attempt{{takes: 5 * time.Second}, {takes: time.Minute}}, want: "0s try 0, 1s try 1, 5s cancel 1"},
		{
			name: "two hedges", hedge: Hedge{Delay: time.Second, Extra: 2},
			attempts: []attempt{{takes: 5 * time.Second}, {takes: time.Minute}, {takes: time.Second}}, want: "0s try 0, 1s try 1, 2s try 2, 3s cancel 0, 3s cancel 1", winner: 2,
		},
		{
			name: "failure does not wait for the hedge or use it up", hedge: hedged,
			attempts: []attempt{{takes: 500 * time.Millisecond, err: first}, {takes: time.Minute}, {}}, want: "0s try 0, 500ms try 1, 1.5s try 2, 1.5s cancel 1", winner: 2,
		},
		{
			name: "no permission for a hedge", hedge: hedged, start: afterErrorsOnly,
			attempts: []attempt{{takes: 3 * time.Second, err: first}, {}}, want: "0s try 0, 1s refuse 1 after <nil>, 3s try 1", winner: 1,
		},
		{
			name: "final failure while the hedge succeeds", hedge: hedged, start: hedgesOnly,
			attempts: []attempt{{takes: 2 * time.Second, err: first}, {takes: 3 * time.Second}, {}}, want: "0s try 0, 1s try 1, 2s refuse 2 after first", winner: 1,
		},
		{
			name: "final failure outranks a later one", hedge: hedged, start: hedgesOnly,
			attempts: []attempt{{takes: 2 * time.Second, err: first}, {takes: 3 * time.Second, err: second}, {}}, want: "0s try 0, 1s try 1, 2s refuse 2 after first", err: first,
		},
		{name: "all hedged attempts fail", hedge: hedged, attempts: []attempt{{takes: 3 * time.Second, err: first}, {err: second}}, want: "0s try 0, 1s try 1", err: first},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				log, winner, err := raced(t.Context(), test.hedge, test.attempts, test.start)
				if got := strings.Join(log, ", "); got != test.want && !sameCancellations(got, test.want) || winner != test.winner || !errors.Is(err, test.err) {
					t.Fatalf("%s\nwinner %d, error %v\nwant %s\nwinner %d, error %v", got, winner, err, test.want, test.winner, test.err)
				}
			})
		})
	}
}

// sameCancellations accepts that losers notice their end in any order.
func sameCancellations(got, want string) bool {
	swapped := strings.NewReplacer("cancel 0", "cancel 1", "cancel 1", "cancel 0").Replace(got)
	return strings.Contains(want, "cancel 0") && strings.Contains(want, "cancel 1") && swapped == want
}

func TestRaceStartsNothingAfterItsEnd(t *testing.T) {
	for _, hedge := range []Hedge{{}, {Delay: 10 * time.Second, Extra: 1}, {Delay: time.Second, Extra: 1}} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			log, _, err := raced(ctx, hedge, []attempt{{takes: time.Minute}, {takes: time.Minute}, {}}, nil)
			if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(strings.Join(log, ", "), "3s try") {
				t.Fatalf("%v: %q, %v", hedge, log, err)
			}
		})
	}
}

// A stream goes on after the race for its first event.
func TestRaceKeepsTheContextOfASequentialWinner(t *testing.T) {
	stream, _, err := Race(t.Context(), 2, Hedge{}, func(int, error) bool { return true }, func(ctx context.Context, candidate int) (context.Context, error) {
		if candidate == 0 {
			return nil, errors.New("overloaded")
		}
		return ctx, nil
	})
	if err != nil || stream.Err() != nil {
		t.Fatalf("Race() = %v, context %v", err, stream.Err())
	}
}

func TestRacePanicsInTheGoroutineOfItsCaller(t *testing.T) {
	for _, hedge := range []Hedge{{}, {Delay: time.Second, Extra: 1}} {
		synctest.Test(t, func(t *testing.T) {
			defer func() {
				if reason := fmt.Sprint(recover()); !strings.Contains(reason, "adapter bug") {
					t.Errorf("%v: recovered %q", hedge, reason)
				}
			}()
			_, _, err := raced(t.Context(), hedge, []attempt{{panic: true}, {}}, nil)
			t.Errorf("%v: Race() returned with %v", hedge, err)
		})
	}
}
