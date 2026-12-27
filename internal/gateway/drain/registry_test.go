package drain

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

func TestDrainWaitsUntilEverySessionHasLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewRegistry()
		for n := range 100 {
			stop, leave := registry.Join()
			go func() {
				<-stop
				time.Sleep(time.Duration(n) * time.Millisecond) // the session settles
				leave()
				leave()
			}()
		}
		synctest.Wait()
		if registry.Draining() || registry.Sessions() != 100 {
			t.Fatalf("draining = %v with %d sessions", registry.Draining(), registry.Sessions())
		}
		start := time.Now()
		registry.Drain(t.Context())
		if took := time.Since(start); took != 99*time.Millisecond || registry.Sessions() != 0 {
			t.Errorf("Drain() returned after %v with %d sessions left", took, registry.Sessions())
		}
		if !registry.Draining() {
			t.Error("Draining() = false after Drain()")
		}

		stop, leave := registry.Join()
		select {
		case <-stop:
		default:
			t.Error("a session that joins too late is not told to end")
		}
		go func() {
			time.Sleep(time.Second)
			leave()
		}()
		start = time.Now()
		if registry.Drain(t.Context()); time.Since(start) != time.Second {
			t.Errorf("the second Drain() returned after %v", time.Since(start))
		}
	})
}

func TestDrainGivesUpWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewRegistry()
		registry.Join()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		if registry.Drain(ctx); time.Since(start) != time.Second {
			t.Errorf("Drain() returned after %v", time.Since(start))
		}
	})
}

func TestSetDrainingLeavesSessionsAlone(t *testing.T) {
	registry := NewRegistry()
	stop, leave := registry.Join()
	registry.SetDraining()
	select {
	case <-stop:
		t.Error("the session was told to end")
	default:
	}
	leave()
	if !registry.Draining() || registry.Sessions() != 0 {
		t.Errorf("draining = %v with %d sessions", registry.Draining(), registry.Sessions())
	}
	registry.Drain(t.Context())
}
