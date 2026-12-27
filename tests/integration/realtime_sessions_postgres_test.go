package integration

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
	"uuid"

	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	durablesession "github.com/JiaCheng2004/Polaris/internal/durable/session"
	"github.com/JiaCheng2004/Polaris/internal/identity"
)

type sessionFixture struct {
	*budgetFixture
	sessions     *durablesession.Repository
	principalID  string
	credentialID string
	issued       int
}

func newSessionFixture(t *testing.T) *sessionFixture {
	t.Helper()
	budgets := newBudgetFixture(t)
	seedBudget(t, budgets.pool, budgets.tenant, 10_000, budget.WindowLifetime)
	sessions, err := durablesession.New(budgets.pool, budgets.budgets)
	if err != nil {
		t.Fatal(err)
	}
	principalID := seedServiceAccount(t, budgets.pool, budgets.tenant, identity.ActionRealtimeCreate)
	return &sessionFixture{
		budgetFixture: budgets, sessions: sessions, principalID: principalID,
		credentialID: seedCredential(t, budgets.pool, budgets.tenant, principalID, identity.ActionRealtimeCreate),
	}
}

// claims describes a new session that holds the amount. Zero means no hold.
func (fixture *sessionFixture) claims(t *testing.T, amount int64) durablesession.Claims {
	t.Helper()
	fixture.issued++
	claims := durablesession.Claims{
		JTI: fmt.Sprintf("%048x", fixture.issued), Kind: durablesession.KindRealtimeAudio,
		OrganizationID: fixture.organizationID, ProjectID: fixture.projectID, PrincipalID: fixture.principalID,
		CredentialID: fixture.credentialID, Provider: "openai", Model: "openai/gpt-realtime-2.1", ProviderRevision: "revision",
		ExpiresAt: time.Now().UTC().Add(4 * time.Minute).Truncate(time.Second),
	}
	if amount > 0 {
		claims.BudgetReservationID, claims.BudgetReservationNanos = fixture.mustReserve(t, amount), amount
	}
	return claims
}

func (fixture *sessionFixture) issue(t *testing.T, amount int64) durablesession.Claims {
	t.Helper()
	claims := fixture.claims(t, amount)
	if _, err := fixture.sessions.Issue(context.Background(), claims); err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	return claims
}

func (fixture *sessionFixture) start(t *testing.T, amount int64) (durablesession.Claims, durablesession.Claim) {
	t.Helper()
	claims := fixture.issue(t, amount)
	claim, err := fixture.sessions.Claim(context.Background(), claims)
	if err != nil || claim.FencingToken == "" {
		t.Fatalf("Claim() = %+v, %v", claim, err)
	}
	return claims, claim
}

func (fixture *sessionFixture) dispatch(t *testing.T, claims durablesession.Claims) {
	t.Helper()
	if _, err := fixture.budgets.MarkDispatched(context.Background(), claims.ProjectID, claims.BudgetReservationID); err != nil {
		t.Fatalf("MarkDispatched() error = %v", err)
	}
}

// endedAgo moves the expiry of a session and of its hold into the past.
func (fixture *sessionFixture) endedAgo(t *testing.T, claims durablesession.Claims, ago time.Duration) {
	t.Helper()
	execute(t, fixture.pool, `
		UPDATE realtime_session_claims
		SET created_at = created_at - interval '1 day', activated_at = activated_at - interval '1 day',
		    expires_at = clock_timestamp() - $2::bigint * interval '1 microsecond'
		WHERE jti = $1
	`, claims.JTI, ago.Microseconds())
	if claims.BudgetReservationID != "" {
		fixture.expire(t, claims.BudgetReservationID)
	}
}

func (fixture *sessionFixture) assertBudget(t *testing.T, claims durablesession.Claims, want budget.ReservationState, wantActual int64) {
	t.Helper()
	state, actual := fixture.state(t, claims.BudgetReservationID)
	if state != want || (actual != nil) != (want == budget.ReservationSettled) || actual != nil && *actual != wantActual {
		t.Fatalf("reservation = %s, %v, want %s with %d", state, actual, want, wantActual)
	}
	fixture.assertCountersMatchReservations(t)
}

func (fixture *sessionFixture) sessionState(t *testing.T, claims durablesession.Claims) string {
	t.Helper()
	return queryValue[string](t, fixture.pool, `
		SELECT state || ' ' || COALESCE(terminal_action, 'none') FROM realtime_session_claims WHERE jti = $1
	`, claims.JTI)
}

func TestSessionCapabilityWorksOnce(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()
	claims := fixture.issue(t, 100)
	if _, err := fixture.sessions.Issue(ctx, claims); !errors.Is(err, durablesession.ErrConflict) {
		t.Fatalf("Issue(same capability) error = %v, want ErrConflict", err)
	}

	found := make([]durablesession.Claim, 8)
	var contenders []func() error
	for index := range found {
		contenders = append(contenders, func() (err error) {
			found[index], err = fixture.sessions.Claim(ctx, claims)
			return err
		})
	}
	var owners []durablesession.Claim
	for index, err := range collide(t, fixture.pool, "realtime_session_claims WHERE jti = '"+claims.JTI+"'", contenders...) {
		if err == nil {
			owners = append(owners, found[index])
		} else if !errors.Is(err, durablesession.ErrAlreadyClaimed) {
			t.Errorf("Claim() error = %v, want ErrAlreadyClaimed", err)
		}
	}
	if len(owners) != 1 {
		t.Fatalf("%d callers own the session, want 1", len(owners))
	}

	fixture.dispatch(t, claims)
	stranger := owners[0]
	stranger.FencingToken = uuid.New().String()
	if _, err := fixture.sessions.Complete(ctx, stranger, 37); !errors.Is(err, durablesession.ErrConflict) {
		t.Fatalf("Complete(other token) error = %v, want ErrConflict", err)
	}
	for attempt := range 2 {
		record, err := fixture.sessions.Complete(ctx, owners[0], 37)
		if err != nil || record.State != durablesession.StateCompleted || *record.ActualNanos != 37 || record.Replayed != (attempt == 1) {
			t.Fatalf("Complete(attempt %d) = %+v, %v", attempt+1, record, err)
		}
	}
	if _, err := fixture.sessions.Complete(ctx, owners[0], 38); !errors.Is(err, durablesession.ErrConflict) {
		t.Fatalf("Complete(other cost) error = %v, want ErrConflict", err)
	}
	if _, err := fixture.sessions.FailPreConnect(ctx, owners[0]); !errors.Is(err, durablesession.ErrConflict) {
		t.Fatalf("FailPreConnect(completed session) error = %v, want ErrConflict", err)
	}
	fixture.assertBudget(t, claims, budget.ReservationSettled, 37)
}

func TestSessionFailureEndsItsHold(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()

	early, claim := fixture.start(t, 100)
	for range 2 {
		if record, err := fixture.sessions.FailPreConnect(ctx, claim); err != nil || record.State != durablesession.StateFailed {
			t.Fatalf("FailPreConnect() = %+v, %v", record, err)
		}
	}
	fixture.assertBudget(t, early, budget.ReservationReleased, 0)

	late, claim := fixture.start(t, 80)
	fixture.dispatch(t, late)
	if _, err := fixture.sessions.FailAfterConnect(ctx, claim, 80); err != nil {
		t.Fatalf("FailAfterConnect() error = %v", err)
	}
	fixture.assertBudget(t, late, budget.ReservationSettled, 80)

	_, claim = fixture.start(t, 0)
	if _, err := fixture.sessions.Complete(ctx, claim, 1); !errors.Is(err, durablesession.ErrInvalid) {
		t.Fatalf("Complete(cost without a hold) error = %v, want ErrInvalid", err)
	}
	if record, err := fixture.sessions.Complete(ctx, claim, 0); err != nil || record.TerminalAction != durablesession.TerminalSettled {
		t.Fatalf("Complete(no hold) = %+v, %v", record, err)
	}
}

func TestSessionRequiresCurrentAuthority(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()

	shortHold := fixture.claims(t, 90)
	shortHold.ExpiresAt = time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	if _, err := fixture.sessions.Issue(ctx, shortHold); !errors.Is(err, durablesession.ErrInvalid) {
		t.Fatalf("Issue(hold ends before the session) error = %v, want ErrInvalid", err)
	}

	own := account{fixture.tenant, fixture.principalID, fixture.credentialID, identity.ActionRealtimeCreate}
	for _, withdrawal := range own.elsewhere(seedNeighbours(t, fixture.pool, own)) {
		waiting := fixture.issue(t, 0)
		execute(t, fixture.pool, withdrawal.end)
		if _, err := fixture.sessions.Claim(ctx, waiting); err != nil {
			t.Errorf("%s of a neighbour: Claim() error = %v", withdrawal.name, err)
		}
		fixture.issue(t, 0)
		execute(t, fixture.pool, withdrawal.renew)
	}
	for _, withdrawal := range own.withdrawals() {
		waiting := fixture.issue(t, 0)
		execute(t, fixture.pool, withdrawal.end)
		if _, err := fixture.sessions.Claim(ctx, waiting); !errors.Is(err, durablesession.ErrNotFound) {
			t.Errorf("%s: Claim() error = %v, want ErrNotFound", withdrawal.name, err)
		}
		if _, err := fixture.sessions.Issue(ctx, fixture.claims(t, 0)); !errors.Is(err, durablesession.ErrInvalid) {
			t.Errorf("%s: Issue() error = %v, want ErrInvalid", withdrawal.name, err)
		}
		execute(t, fixture.pool, withdrawal.renew)
		if _, err := fixture.sessions.Claim(ctx, waiting); err != nil {
			t.Errorf("%s, renewed: Claim() error = %v", withdrawal.name, err)
		}
	}

	// An administrator of the project may do everything.
	execute(t, fixture.pool, `UPDATE project_membership_actions SET action = 'project:admin'`)
	execute(t, fixture.pool, `UPDATE api_key_credentials SET actions = '{project:admin}'`)
	fixture.start(t, 0)
}

// Whoever has the ID of a session must also know everything else about it.
func TestSessionBelongsToWhoeverItWasIssuedTo(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()
	other := fixture.issue(t, 50)
	for name, change := range map[string]func(*durablesession.Claims){
		"kind":         func(claims *durablesession.Claims) { claims.Kind = durablesession.KindStreamingTranscription },
		"organization": func(claims *durablesession.Claims) { claims.OrganizationID = uuid.New().String() },
		"project":      func(claims *durablesession.Claims) { claims.ProjectID = fixture.otherProjectID },
		"principal":    func(claims *durablesession.Claims) { claims.PrincipalID = uuid.New().String() },
		"credential":   func(claims *durablesession.Claims) { claims.CredentialID = "ponmlkjihgfedcba" },
		"provider":     func(claims *durablesession.Claims) { claims.Provider = "azure" },
		"model":        func(claims *durablesession.Claims) { claims.Model = "openai/other" },
		"revision":     func(claims *durablesession.Claims) { claims.ProviderRevision = "other" },
		"hold":         func(claims *durablesession.Claims) { claims.BudgetReservationID = other.BudgetReservationID },
		"amount":       func(claims *durablesession.Claims) { claims.BudgetReservationNanos++ },
		"expiry":       func(claims *durablesession.Claims) { claims.ExpiresAt = claims.ExpiresAt.Add(-time.Second) },
	} {
		issued := fixture.issue(t, 50)
		claims := issued
		change(&claims)
		if _, err := fixture.sessions.Claim(ctx, claims); !errors.Is(err, durablesession.ErrNotFound) {
			t.Errorf("Claim(other %s) error = %v, want ErrNotFound", name, err)
		}
		claims.JTI = fixture.claims(t, 0).JTI
		switch name {
		case "organization", "project", "principal", "credential", "amount":
			if _, err := fixture.sessions.Issue(ctx, claims); !errors.Is(err, durablesession.ErrInvalid) {
				t.Errorf("Issue(other %s) error = %v, want ErrInvalid", name, err)
			}
		}
		if _, err := fixture.sessions.Claim(ctx, issued); err != nil {
			t.Errorf("Claim(after a claim with another %s) error = %v", name, err)
		}
	}

	own := account{fixture.tenant, fixture.principalID, fixture.credentialID, identity.ActionRealtimeCreate}
	for _, neighbour := range seedNeighbours(t, fixture.pool, own) {
		claims := fixture.claims(t, 0)
		claims.CredentialID = neighbour.credentialID
		if _, err := fixture.sessions.Issue(ctx, claims); !errors.Is(err, durablesession.ErrInvalid) {
			t.Errorf("Issue(key of project %s and account %s) error = %v, want ErrInvalid", neighbour.projectID, neighbour.principalID, err)
		}
	}

	expired := fixture.issue(t, 0)
	fixture.endedAgo(t, expired, time.Second)
	expired.ExpiresAt = queryValue[time.Time](t, fixture.pool, `SELECT expires_at FROM realtime_session_claims WHERE jti = $1`, expired.JTI)
	if _, err := fixture.sessions.Claim(ctx, expired); !errors.Is(err, durablesession.ErrExpired) {
		t.Errorf("Claim(expired) error = %v, want ErrExpired", err)
	}
}

func TestSessionNeedsAnOpenHoldOfItsProject(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()
	neighbour := fixture.neighbour()
	seedBudget(t, fixture.pool, neighbour.tenant, 1_000, budget.WindowLifetime)

	foreign := fixture.claims(t, 0)
	foreign.BudgetReservationID, foreign.BudgetReservationNanos = neighbour.mustReserve(t, 50), 50
	released := fixture.claims(t, 50)
	if _, err := fixture.budgets.Release(ctx, fixture.projectID, released.BudgetReservationID); err != nil {
		t.Fatal(err)
	}
	for name, claims := range map[string]durablesession.Claims{"another project's hold": foreign, "released hold": released} {
		if _, err := fixture.sessions.Issue(ctx, claims); !errors.Is(err, durablesession.ErrInvalid) {
			t.Errorf("Issue(%s) error = %v, want ErrInvalid", name, err)
		}
	}
}

// Its gateway may still report the end of a session while another one recovers it.
func TestSessionEndsOnce(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()
	for _, held := range []int64{0, 100} {
		started, claim := fixture.start(t, held)
		if held > 0 {
			fixture.dispatch(t, started)
		}
		fixture.endedAgo(t, started, 3*time.Minute)
		version := `SELECT version FROM realtime_session_claims WHERE jti = $1`
		before := queryValue[int64](t, fixture.pool, version, started.JTI)
		collide(t, fixture.pool, "realtime_session_claims WHERE jti = '"+started.JTI+"'",
			func() error { return second(fixture.sessions.Complete(ctx, claim, held/2)) },
			func() error { return second(fixture.sessions.FailAfterConnect(ctx, claim, held)) },
			func() error { return second(fixture.sessions.RecoverExpired(ctx, 10)) },
		)
		if after := queryValue[int64](t, fixture.pool, version, started.JTI); after != before+1 {
			t.Errorf("a session with %d on hold has changed %d times, want 1", held, after-before)
		}
		if held == 0 {
			continue
		}
		paid := queryValue[int64](t, fixture.pool, `SELECT actual_nanos FROM realtime_session_claims WHERE jti = $1`, started.JTI)
		fixture.assertBudget(t, started, budget.ReservationSettled, paid)
	}
}

func TestSessionEndsAlone(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()
	var others []string
	for range 2 {
		started, _ := fixture.start(t, 10)
		others = append(others, started.JTI, fixture.issue(t, 10).JTI)
	}
	unchanged := bystanders(t, fixture.pool, "realtime_session_claims", "jti = ANY($1)", others)

	completed, claim := fixture.start(t, 10)
	stranger := claim
	stranger.ProjectID = fixture.otherProjectID
	if _, err := fixture.sessions.Complete(ctx, stranger, 5); !errors.Is(err, durablesession.ErrNotFound) {
		t.Errorf("Complete(other project) error = %v, want ErrNotFound", err)
	}
	if _, err := fixture.sessions.Complete(ctx, claim, 5); err != nil {
		t.Fatal(err)
	}
	abandoned := fixture.issue(t, 10)
	fixture.endedAgo(t, abandoned, time.Minute)
	if recovered, err := fixture.sessions.RecoverExpired(ctx, 10); err != nil || recovered != 1 {
		t.Fatalf("RecoverExpired() = %d, %v, want 1", recovered, err)
	}
	unchanged("the end of other sessions")
	fixture.assertBudget(t, completed, budget.ReservationSettled, 5)
}

// A live session ends exactly at its expiry, and its gateway needs a moment to
// store the real cost. Recovery must not charge the full hold in between.
func TestSessionRecoveryLeavesLiveSessionsTimeToFinish(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()
	live, claim := fixture.start(t, 140)
	fixture.dispatch(t, live)
	fixture.endedAgo(t, live, 10*time.Second)
	abandoned := fixture.mustReserve(t, 10)
	fixture.expire(t, abandoned)

	if recovered, err := fixture.sessions.RecoverExpired(ctx, 10); err != nil || recovered != 0 {
		t.Fatalf("RecoverExpired() = %d, %v, want 0", recovered, err)
	}
	// The generic recovery of holds must leave it alone as well, but no other hold of the project.
	if finalized, err := fixture.budgets.FinalizeExpired(ctx, 10); err != nil || finalized != 1 {
		t.Fatalf("FinalizeExpired() = %d, %v, want 1", finalized, err)
	}
	if state, _ := fixture.state(t, abandoned); state != budget.ReservationReleased {
		t.Errorf("the abandoned hold is %s", state)
	}
	if _, err := fixture.sessions.Complete(ctx, claim, 20); err != nil {
		t.Fatalf("Complete(shortly after expiry) error = %v", err)
	}
	fixture.assertBudget(t, live, budget.ReservationSettled, 20)
}

func TestSessionRecoveryEndsEveryAbandonedSession(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()

	unused := fixture.issue(t, 120)
	fixture.endedAgo(t, unused, time.Second)
	unconnected, _ := fixture.start(t, 130)
	connected, _ := fixture.start(t, 140)
	fixture.dispatch(t, connected)
	free, _ := fixture.start(t, 0)
	for _, claims := range []durablesession.Claims{unconnected, connected, free} {
		fixture.endedAgo(t, claims, 3*time.Minute)
	}
	running, _ := fixture.start(t, 150)

	if recovered, err := fixture.sessions.RecoverExpired(ctx, 1); err != nil || recovered != 4 {
		t.Fatalf("RecoverExpired(batches of 1) = %d, %v, want 4", recovered, err)
	}
	fixture.assertBudget(t, unused, budget.ReservationReleased, 0)
	fixture.assertBudget(t, unconnected, budget.ReservationReleased, 0)
	fixture.assertBudget(t, connected, budget.ReservationSettled, 140)
	fixture.assertBudget(t, running, budget.ReservationHeld, 0)
	for claims, want := range map[*durablesession.Claims]string{
		&unused: "expired released", &unconnected: "expired released", &connected: "expired settled",
		&free: "expired released", &running: "active none",
	} {
		if state := fixture.sessionState(t, *claims); state != want {
			t.Errorf("session %s = %s, want %s", claims.JTI[44:], state, want)
		}
	}
	if recovered, err := fixture.sessions.RecoverExpired(ctx, 1); err != nil || recovered != 0 {
		t.Fatalf("RecoverExpired(again) = %d, %v, want 0", recovered, err)
	}
}

func TestSessionRecoverySkipsARowThatCannotBeRecovered(t *testing.T) {
	fixture := newSessionFixture(t)
	broken, _ := fixture.start(t, 100)
	fixture.dispatch(t, broken)
	fixture.endedAgo(t, broken, time.Hour)
	holds := func(nanos int) {
		execute(t, fixture.pool, `UPDATE hard_budget_reservation_lines SET reserved_nanos = $2 WHERE reservation_id = $1::uuid`, broken.BudgetReservationID, nanos)
	}
	holds(1_000) // more than its budget can give back
	healthy := fixture.issue(t, 100)
	fixture.endedAgo(t, healthy, time.Minute)

	recovered, err := fixture.sessions.RecoverExpired(context.Background(), 1)
	if err == nil || recovered != 1 {
		t.Fatalf("RecoverExpired() = %d, %v, want 1 and an error for the broken session", recovered, err)
	}
	if state := fixture.sessionState(t, healthy); state != "expired released" {
		t.Fatalf("the broken session kept a later one from being recovered: %s", state)
	}
	holds(100)
	fixture.assertBudget(t, broken, budget.ReservationHeld, 0)
}

func TestSessionPurgeRemovesOnlyOldEndedSessions(t *testing.T) {
	fixture := newSessionFixture(t)
	ctx := context.Background()
	for range 5 {
		claims, claim := fixture.start(t, 10)
		if _, err := fixture.sessions.Complete(ctx, claim, 0); err != nil {
			t.Fatal(err)
		}
		fixture.expire(t, claims.BudgetReservationID)
	}
	execute(t, fixture.pool, `
		UPDATE realtime_session_claims
		SET created_at = created_at - interval '8 days', activated_at = activated_at - interval '8 days',
		    expires_at = expires_at - interval '8 days', terminal_at = terminal_at - interval '8 days'
	`)
	recent, claim := fixture.start(t, 0)
	if _, err := fixture.sessions.Complete(ctx, claim, 0); err != nil {
		t.Fatal(err)
	}
	open := fixture.issue(t, 0)

	purgeHolds := func(want int64) {
		t.Helper()
		purged, err := fixture.budgets.PurgeFinished(ctx, time.Now().Add(-30*time.Minute), 2)
		if err != nil || purged != want {
			t.Fatalf("PurgeFinished(batches of 2) = %d, %v, want %d", purged, err, want)
		}
	}
	purgeHolds(0) // A hold stays as long as a session refers to it.
	if purged, err := fixture.sessions.PurgeTerminal(ctx, time.Now().Add(-7*24*time.Hour), 2); err != nil || purged != 5 {
		t.Fatalf("PurgeTerminal(batches of 2) = %d, %v, want 5", purged, err)
	}
	purgeHolds(5)
	if left := queryValue[int](t, fixture.pool, `SELECT count(*) FROM realtime_session_claims WHERE jti IN ($1, $2)`, recent.JTI, open.JTI); left != 2 {
		t.Fatalf("recent and open sessions left = %d, want 2", left)
	}
}
