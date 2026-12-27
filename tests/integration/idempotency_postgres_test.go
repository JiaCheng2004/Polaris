package integration

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/durable/idempotency"
	"github.com/jackc/pgx/v5/pgxpool"
)

type idempotencyFixture struct {
	tenant
	pool *pgxpool.Pool
	keys *idempotency.Repository
}

func newIdempotencyFixture(t *testing.T) *idempotencyFixture {
	t.Helper()
	pool := productionPool(t)
	keys, err := idempotency.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &idempotencyFixture{tenant: seedTenant(t, pool), pool: pool, keys: keys}
}

func (fixture *idempotencyFixture) claim(t *testing.T, key, input string, want idempotency.Outcome) idempotency.Claim {
	t.Helper()
	claim, err := fixture.keys.Claim(context.Background(), claimCommand(fixture.projectID, key, input))
	if err != nil || claim.Outcome != want {
		t.Fatalf("Claim(%s) = %s, %v, want %s", key, claim.Outcome, err, want)
	}
	if owner := claim.Record.ClaimToken != ""; owner != (want == idempotency.OutcomeAcquired) {
		t.Fatalf("Claim(%s) = %s, owner token = %t", key, claim.Outcome, owner)
	}
	return claim
}

func (fixture *idempotencyFixture) expireLease(t *testing.T, key idempotency.Claim) {
	t.Helper()
	execute(t, fixture.pool, `
		UPDATE idempotency_records SET lease_expires_at = clock_timestamp() - interval '1 second' WHERE id = $1::uuid
	`, key.Record.ID)
}

func (fixture *idempotencyFixture) expireRetention(t *testing.T, keys ...idempotency.Claim) {
	t.Helper()
	for _, key := range keys {
		execute(t, fixture.pool, `
			UPDATE idempotency_records
			SET created_at = clock_timestamp() - interval '2 days', expires_at = clock_timestamp() - interval '1 day'
			WHERE id = $1::uuid
		`, key.Record.ID)
	}
}

func TestIdempotencyKeyHasOneOwnerAndReplaysItsResponse(t *testing.T) {
	fixture := newIdempotencyFixture(t)
	ctx := context.Background()
	const contenders = 32
	start, claims := make(chan struct{}), make(chan idempotency.Claim, contenders)
	for range contenders {
		go func() {
			<-start
			claim, err := fixture.keys.Claim(ctx, claimCommand(fixture.projectID, "shared", "input"))
			if err != nil {
				t.Errorf("Claim() error = %v", err)
			}
			claims <- claim
		}()
	}
	close(start)
	var owner, observer idempotency.Claim
	owners := 0
	for range contenders {
		claim := <-claims
		if claim.Record.ClaimToken != "" {
			owner = claim
			owners++
			continue
		}
		observer = claim
		if claim.Outcome != idempotency.OutcomeInProgress {
			t.Errorf("outcome without ownership = %s, want in_progress", claim.Outcome)
		}
	}
	if owners != 1 {
		t.Fatalf("owners = %d, want 1", owners)
	}
	response := idempotency.Result{Status: 201, Headers: []byte(`{"Content-Type": "application/json"}`), Body: []byte(`{"id":"1"}`)}
	for action, err := range map[string]error{
		"dispatch": fixture.keys.MarkDispatched(ctx, observer),
		"complete": fixture.keys.Complete(ctx, observer, response),
		"give up":  fixture.keys.MarkIndeterminate(ctx, observer, "failed"),
		"release":  fixture.keys.Release(ctx, observer),
	} {
		if !errors.Is(err, idempotency.ErrClaimLost) {
			t.Fatalf("%s without ownership: %v, want ErrClaimLost", action, err)
		}
	}
	if err := fixture.keys.Complete(ctx, owner, response); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if err := fixture.keys.Complete(ctx, owner, response); !errors.Is(err, idempotency.ErrClaimLost) {
		t.Fatalf("Complete(again) error = %v, want ErrClaimLost", err)
	}
	replay := fixture.claim(t, "shared", "input", idempotency.OutcomeReplay)
	if replay.Record.ID != owner.Record.ID || replay.Record.Result.Status != 201 ||
		string(replay.Record.Result.Body) != string(response.Body) || string(replay.Record.Result.Headers) != string(response.Headers) {
		t.Fatalf("replayed record = %+v", replay.Record)
	}
	if _, err := fixture.keys.Claim(ctx, claimCommand(fixture.projectID, "shared", "other input")); !errors.Is(err, idempotency.ErrInputConflict) {
		t.Fatalf("Claim(other input) error = %v, want ErrInputConflict", err)
	}
	if claim, err := fixture.keys.Claim(ctx, claimCommand(fixture.otherProjectID, "shared", "input")); err != nil || claim.Outcome != idempotency.OutcomeAcquired {
		t.Fatalf("the key of one project is visible in another: %s, %v", claim.Outcome, err)
	}
}

func TestIdempotencyKeyIsFreeAgainAfterRelease(t *testing.T) {
	fixture := newIdempotencyFixture(t)
	var owners atomic.Int32
	var acquired atomic.Int32
	var workers sync.WaitGroup
	for range 12 {
		workers.Go(func() {
			for range 40 {
				claim, err := fixture.keys.Claim(context.Background(), claimCommand(fixture.projectID, "contended", "input"))
				if err != nil {
					t.Errorf("Claim() error = %v", err)
					return
				}
				if claim.Outcome != idempotency.OutcomeAcquired {
					continue
				}
				acquired.Add(1)
				if owners.Add(1) != 1 {
					t.Error("two requests own the key")
				}
				owners.Add(-1)
				if err := fixture.keys.Release(context.Background(), claim); err != nil {
					t.Errorf("Release() error = %v", err)
					return
				}
			}
		})
	}
	workers.Wait()
	if acquired.Load() < 2 {
		t.Fatalf("the key was acquired %d times", acquired.Load())
	}
}

func TestIdempotencyLeaseTakeover(t *testing.T) {
	fixture := newIdempotencyFixture(t)
	ctx := context.Background()
	response := idempotency.Result{Status: 200}

	lost := fixture.claim(t, "before dispatch", "input", idempotency.OutcomeAcquired)
	fixture.expireLease(t, lost)
	if _, err := fixture.keys.Claim(ctx, claimCommand(fixture.projectID, "before dispatch", "other input")); !errors.Is(err, idempotency.ErrInputConflict) {
		t.Fatalf("take over with other input: %v, want ErrInputConflict", err)
	}
	owner := fixture.claim(t, "before dispatch", "input", idempotency.OutcomeAcquired)
	for name, err := range map[string]error{
		"complete": fixture.keys.Complete(ctx, lost, response),
		"dispatch": fixture.keys.MarkDispatched(ctx, lost),
		"release":  fixture.keys.Release(ctx, lost),
		"give up":  fixture.keys.MarkIndeterminate(ctx, lost, "code"),
	} {
		if !errors.Is(err, idempotency.ErrClaimLost) {
			t.Errorf("%s by the former owner: %v, want ErrClaimLost", name, err)
		}
	}
	if err := fixture.keys.Complete(ctx, owner, response); err != nil {
		t.Fatalf("Complete(new owner) error = %v", err)
	}

	dispatched := fixture.claim(t, "after dispatch", "input", idempotency.OutcomeAcquired)
	if err := fixture.keys.MarkDispatched(ctx, dispatched); err != nil {
		t.Fatalf("MarkDispatched() error = %v", err)
	}
	fixture.expireLease(t, dispatched)
	fixture.claim(t, "after dispatch", "input", idempotency.OutcomeIndeterminate)
	fixture.claim(t, "after dispatch", "input", idempotency.OutcomeIndeterminate)
	for name, err := range map[string]error{
		"complete": fixture.keys.Complete(ctx, dispatched, response),
		"release":  fixture.keys.Release(ctx, dispatched),
	} {
		if !errors.Is(err, idempotency.ErrClaimLost) {
			t.Fatalf("%s after an observer gave up: %v, want ErrClaimLost", name, err)
		}
	}

	unsent := fixture.claim(t, "never sent", "input", idempotency.OutcomeAcquired)
	if err := fixture.keys.MarkDispatched(ctx, unsent); err != nil {
		t.Fatalf("MarkDispatched() error = %v", err)
	}
	if err := fixture.keys.Release(ctx, unsent); err != nil {
		t.Fatalf("Release(never sent) error = %v", err)
	}
	fixture.claim(t, "never sent", "input", idempotency.OutcomeAcquired)
}

// A slow request must not lose its result only because its lease ran out.
func TestIdempotencyOwnerFinishesAfterItsLease(t *testing.T) {
	fixture := newIdempotencyFixture(t)
	ctx := context.Background()

	completed := fixture.claim(t, "complete", "input", idempotency.OutcomeAcquired)
	fixture.expireLease(t, completed)
	if err := fixture.keys.MarkDispatched(ctx, completed); err != nil {
		t.Fatalf("MarkDispatched(expired lease) error = %v", err)
	}
	if err := fixture.keys.Complete(ctx, completed, idempotency.Result{Status: 200, Body: []byte("late")}); err != nil {
		t.Fatalf("Complete(expired lease) error = %v", err)
	}
	if replay := fixture.claim(t, "complete", "input", idempotency.OutcomeReplay); string(replay.Record.Result.Body) != "late" {
		t.Fatalf("replayed body = %q", replay.Record.Result.Body)
	}

	uncertain := fixture.claim(t, "uncertain", "input", idempotency.OutcomeAcquired)
	fixture.expireLease(t, uncertain)
	if err := fixture.keys.MarkIndeterminate(ctx, uncertain, "provider_outcome_unknown"); err != nil {
		t.Fatalf("MarkIndeterminate(expired lease) error = %v", err)
	}
	fixture.claim(t, "uncertain", "input", idempotency.OutcomeIndeterminate)

	released := fixture.claim(t, "release", "input", idempotency.OutcomeAcquired)
	fixture.expireLease(t, released)
	if err := fixture.keys.Release(ctx, released); err != nil {
		t.Fatalf("Release(expired lease) error = %v", err)
	}
}

func TestIdempotencyChangesOneKeyOnly(t *testing.T) {
	fixture := newIdempotencyFixture(t)
	ctx := context.Background()
	response := idempotency.Result{Status: 200}
	var others []string
	for _, projectID := range []string{fixture.projectID, fixture.otherProjectID} {
		for _, state := range []string{"open", "abandoned", "complete"} {
			claim, err := fixture.keys.Claim(ctx, claimCommand(projectID, "another "+state, "input"))
			if err != nil {
				t.Fatal(err)
			}
			switch state {
			case "abandoned":
				fixture.expireLease(t, claim)
			case "complete":
				if err := fixture.keys.Complete(ctx, claim, response); err != nil {
					t.Fatal(err)
				}
			}
			others = append(others, claim.Record.ID)
		}
	}
	unchanged := bystanders(t, fixture.pool, "idempotency_records", "id = ANY($1::uuid[])", others)

	for _, step := range []struct {
		name   string
		change func(idempotency.Claim) error
	}{
		{"release", func(claim idempotency.Claim) error { return fixture.keys.Release(ctx, claim) }},
		{"complete", func(claim idempotency.Claim) error { return fixture.keys.Complete(ctx, claim, response) }},
		{"give up", func(claim idempotency.Claim) error { return fixture.keys.MarkIndeterminate(ctx, claim, "code") }},
		{"dispatch", func(claim idempotency.Claim) error { return fixture.keys.MarkDispatched(ctx, claim) }},
		{"take over", func(claim idempotency.Claim) error {
			fixture.expireLease(t, claim)
			taken := fixture.claim(t, "take over", "input", idempotency.OutcomeAcquired)
			if err := fixture.keys.MarkDispatched(ctx, taken); err != nil {
				return err
			}
			fixture.expireLease(t, taken)
			fixture.claim(t, "take over", "input", idempotency.OutcomeIndeterminate)
			return nil
		}},
	} {
		if err := step.change(fixture.claim(t, step.name, "input", idempotency.OutcomeAcquired)); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		unchanged(step.name)
	}
	if purged, err := fixture.keys.PurgeExpired(ctx, 10); err != nil || purged != 0 {
		t.Errorf("PurgeExpired() = %d, %v before any retention is over", purged, err)
	}
}

func TestIdempotencyRetention(t *testing.T) {
	fixture := newIdempotencyFixture(t)
	ctx := context.Background()

	reused := fixture.claim(t, "reused", "input", idempotency.OutcomeAcquired)
	if err := fixture.keys.Complete(ctx, reused, idempotency.Result{Status: 200}); err != nil {
		t.Fatal(err)
	}
	fixture.expireRetention(t, reused)
	fixture.claim(t, "reused", "other input", idempotency.OutcomeAcquired)

	completed := fixture.claim(t, "completed", "input", idempotency.OutcomeAcquired)
	if err := fixture.keys.Complete(ctx, completed, idempotency.Result{Status: 200}); err != nil {
		t.Fatal(err)
	}
	indeterminate := fixture.claim(t, "indeterminate", "input", idempotency.OutcomeAcquired)
	if err := fixture.keys.MarkIndeterminate(ctx, indeterminate, "code"); err != nil {
		t.Fatal(err)
	}
	outdated := []idempotency.Claim{completed, indeterminate}
	for range 5 {
		abandoned := fixture.claim(t, uuid.New().String(), "input", idempotency.OutcomeAcquired)
		fixture.expireLease(t, abandoned)
		outdated = append(outdated, abandoned)
	}
	running := fixture.claim(t, "running", "input", idempotency.OutcomeAcquired)
	fixture.expireRetention(t, append(outdated, running)...)

	if purged, err := fixture.keys.PurgeExpired(ctx, 3); err != nil || purged != int64(len(outdated)) {
		t.Fatalf("PurgeExpired(batches of 3) = %d, %v, want %d", purged, err, len(outdated))
	}
	if err := fixture.keys.Complete(ctx, running, idempotency.Result{Status: 200}); err != nil {
		t.Fatalf("the purge deleted a claim whose owner is still working: %v", err)
	}
	if remaining := queryValue[int](t, fixture.pool, `SELECT count(*) FROM idempotency_records`); remaining != 2 {
		t.Fatalf("remaining records = %d, want 2", remaining)
	}
}
