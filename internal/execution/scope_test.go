package execution

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestScopeSharesConcurrentAttemptBudget(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 3, time.Second, time.Second)
	defer cancel()

	results := make(chan error, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			results <- AcquireOutboundAttempt(ctx)
		})
	}
	wg.Wait()
	close(results)

	var admitted, rejected int
	for err := range results {
		switch {
		case err == nil:
			admitted++
		case errors.Is(err, ErrAttemptBudgetExhausted):
			rejected++
		default:
			t.Fatalf("unexpected acquisition error: %v", err)
		}
	}
	if admitted != 3 || rejected != 5 {
		t.Fatalf("admitted=%d rejected=%d, want 3 and 5", admitted, rejected)
	}
	if got := Attempts(ctx); got != 3 {
		t.Fatalf("Attempts() = %d, want 3", got)
	}
}

func TestReservationIsAtomicAndReturnsUnusedCredits(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 3, time.Second, time.Second)
	defer cancel()
	reserved, release, err := ReserveOutboundAttempts(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReserveOutboundAttempts(ctx, 2); !errors.Is(err, ErrAttemptBudgetExhausted) {
		t.Fatalf("overlapping reservation = %v, want exhausted", err)
	}
	if err := AcquireOutboundAttempt(reserved); err != nil {
		t.Fatal(err)
	}
	release()
	if got := Attempts(ctx); got != 1 {
		t.Fatalf("Attempts() after release = %d, want 1", got)
	}
	if _, release, err := ReserveOutboundAttempts(ctx, 2); err != nil {
		t.Fatalf("reservation after unused release failed: %v", err)
	} else {
		release()
	}
}

func TestNestedReservationReusesAndTopsUpOuterAllowance(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 3, time.Second, time.Second)
	defer cancel()
	outer, releaseOuter, err := ReserveOutboundAttempts(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOuter()
	inner, releaseInner, err := ReserveOutboundAttempts(outer, 3)
	if err != nil {
		t.Fatalf("nested reservation: %v", err)
	}
	defer releaseInner()
	if got := Attempts(ctx); got != 3 {
		t.Fatalf("reserved attempts = %d, want 3 (no double reservation)", got)
	}
	for index := range 3 {
		if err := AcquireOutboundAttempt(inner); err != nil {
			t.Fatalf("acquire %d: %v", index+1, err)
		}
	}
	if err := AcquireOutboundAttempt(inner); !errors.Is(err, ErrAttemptBudgetExhausted) {
		t.Fatalf("fourth acquire = %v, want exhausted", err)
	}
}

// Reserved attempts belong to one scope, and only until they are given back.
func TestReservedAttemptsCannotBeSpentElsewhere(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 2, time.Second, time.Second)
	defer cancel()
	reserved, release, err := ReserveOutboundAttempts(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	child, cancelChild := WithChildScope(reserved)
	defer cancelChild()
	if err := AcquireOutboundAttempt(child); err != nil || Attempts(child) != 1 {
		t.Errorf("the child has used %d attempts of its own, %v", Attempts(child), err)
	}
	if _, _, err := ReserveOutboundAttempts(child, 1); err != nil || Attempts(child) != 2 {
		t.Errorf("the child has reserved %d attempts of its own, %v", Attempts(child), err)
	}
	release()
	for want := 1; want <= 2; want++ {
		if err := AcquireOutboundAttempt(reserved); err != nil || Attempts(ctx) != want {
			t.Errorf("%d attempts used, want %d: %v", Attempts(ctx), want, err)
		}
	}
	if err := AcquireOutboundAttempt(reserved); !errors.Is(err, ErrAttemptBudgetExhausted) {
		t.Errorf("a third attempt = %v, want an exhausted budget", err)
	}
}

func TestChildScopeResetsAttemptsButRetainsDeadline(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 1, time.Second, time.Second)
	defer cancel()
	if err := AcquireOutboundAttempt(ctx); err != nil {
		t.Fatal(err)
	}
	child, childCancel := WithChildScope(ctx)
	defer childCancel()
	if err := AcquireOutboundAttempt(child); err != nil {
		t.Fatalf("child first attempt failed: %v", err)
	}
	parentDeadline, _ := ctx.Deadline()
	childDeadline, _ := child.Deadline()
	if !parentDeadline.Equal(childDeadline) {
		t.Fatalf("child deadline %s differs from parent %s", childDeadline, parentDeadline)
	}
}

func TestScopeAppliesAbsoluteDeadline(t *testing.T) {
	parent, cancelParent := context.WithTimeout(context.Background(), time.Hour)
	defer cancelParent()
	ctx, cancel := WithScope(parent, 1, 10*time.Millisecond, time.Second)
	defer cancel()
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("context error = %v, want deadline exceeded", ctx.Err())
	}
	if err := AcquireOutboundAttempt(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AcquireOutboundAttempt() = %v, want deadline exceeded", err)
	}
}

func TestWithoutCancelCannotEvadeScopeDeadline(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 2, 10*time.Millisecond, time.Second)
	defer cancel()
	detached := context.WithoutCancel(ctx)
	time.Sleep(20 * time.Millisecond)
	if detached.Err() != nil {
		t.Fatalf("WithoutCancel context unexpectedly cancelled: %v", detached.Err())
	}
	if err := AcquireOutboundAttempt(detached); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AcquireOutboundAttempt() = %v, want retained scope deadline", err)
	}
}

func TestBoundContextRestoresScopeDeadline(t *testing.T) {
	ctx, cancel := WithScope(context.Background(), 1, time.Second, time.Second)
	defer cancel()
	detached := context.WithoutCancel(ctx)
	bounded, boundedCancel := BoundContext(detached)
	defer boundedCancel()
	if _, ok := detached.Deadline(); ok {
		t.Fatal("detached context unexpectedly retained deadline")
	}
	if _, ok := bounded.Deadline(); !ok {
		t.Fatal("BoundContext() did not restore scope deadline")
	}
}

func TestScopeCannotExtendParentDeadlineAfterWithoutCancel(t *testing.T) {
	parent, parentCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer parentCancel()
	ctx, cancel := WithScope(parent, 1, time.Hour, time.Second)
	defer cancel()
	detached := context.WithoutCancel(ctx)
	time.Sleep(30 * time.Millisecond)
	if err := AcquireOutboundAttempt(detached); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("AcquireOutboundAttempt() = %v, want original parent deadline", err)
	}
}
