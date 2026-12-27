package integration

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	durableaudit "github.com/JiaCheng2004/Polaris/internal/durable/audit"
	"github.com/JiaCheng2004/Polaris/internal/durable/budget"
	"github.com/JiaCheng2004/Polaris/internal/durable/controlplane"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/JiaCheng2004/Polaris/internal/modality"
	"github.com/JiaCheng2004/Polaris/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

type budgetFixture struct {
	tenant
	pool    *pgxpool.Pool
	budgets *budget.Repository
}

func newBudgetFixture(t *testing.T, configure ...func(*pgxpool.Config)) *budgetFixture {
	t.Helper()
	pool := productionPool(t, configure...)
	budgets, err := budget.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &budgetFixture{tenant: seedTenant(t, pool), pool: pool, budgets: budgets}
}

// neighbour is the same for the other project of the organization.
func (fixture *budgetFixture) neighbour() *budgetFixture {
	other := *fixture
	other.projectID, other.otherProjectID = fixture.otherProjectID, fixture.projectID
	return &other
}

func (fixture *budgetFixture) reserve(amount int64) (budget.Reservation, error) {
	return fixture.budgets.Reserve(context.Background(), budget.ReserveCommand{
		ID: uuid.New().String(), OrganizationID: fixture.organizationID, ProjectID: fixture.projectID,
		AmountNanos: amount, HoldDuration: 5 * time.Minute,
	})
}

func (fixture *budgetFixture) mustReserve(t *testing.T, amount int64) string {
	t.Helper()
	reservation, err := fixture.reserve(amount)
	if err != nil {
		t.Fatalf("Reserve(%d) error = %v", amount, err)
	}
	return reservation.ID
}

func (fixture *budgetFixture) spend(t *testing.T, amount int64) {
	t.Helper()
	if _, err := fixture.budgets.Settle(context.Background(), fixture.projectID, fixture.mustReserve(t, amount), amount); err != nil {
		t.Fatalf("Settle(%d) error = %v", amount, err)
	}
}

func (fixture *budgetFixture) usage(t *testing.T) budget.PolicyUsage {
	t.Helper()
	usage, err := fixture.budgets.ListPolicyUsage(context.Background(), fixture.organizationID, fixture.projectID, time.Now())
	if err != nil || len(usage) != 1 {
		t.Fatalf("ListPolicyUsage() = %d policies, %v, want one policy", len(usage), err)
	}
	return usage[0]
}

// policy is a new budget of 1,000 per day.
func (fixture *budgetFixture) policy(t *testing.T) budget.Policy {
	t.Helper()
	return budget.Policy{
		ID: seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowDaily), OrganizationID: fixture.organizationID,
		ProjectID: fixture.projectID, Name: "Budget", LimitNanos: 1_000, WindowKind: budget.WindowDaily,
	}
}

func (fixture *budgetFixture) update(policy budget.Policy, version int64) (budget.Policy, error) {
	return fixture.budgets.UpdatePolicyAudited(context.Background(), policy, version, fixture.event("hard_budget.updated", policy.ID))
}

func (fixture *budgetFixture) archive(policyID string, version int64) error {
	return fixture.budgets.ArchivePolicyAudited(context.Background(), fixture.organizationID, fixture.projectID, policyID, version,
		fixture.event("hard_budget.archived", policyID))
}

func (fixture *budgetFixture) event(kind, resourceID string) durableaudit.Event {
	return fixture.tenant.event(kind, "hard_budget", resourceID)
}

// createPolicy adds a budget that is large enough not to refuse anything.
func (fixture *budgetFixture) createPolicy(ctx context.Context, window budget.WindowKind) error {
	completion, err := fixture.completion(ctx, fixture.pool)
	if err != nil {
		return err
	}
	id := uuid.New().String()
	return fixture.budgets.CreatePolicyIdempotent(ctx, budget.Policy{
		ID: id, OrganizationID: fixture.organizationID, ProjectID: fixture.projectID,
		Name: "Budget", LimitNanos: math.MaxInt64, WindowKind: window,
	}, fixture.event("hard_budget.created", id), completion)
}

func (fixture *budgetFixture) expire(t *testing.T, reservationIDs ...string) {
	t.Helper()
	execute(t, fixture.pool, `
		UPDATE hard_budget_reservations
		SET created_at = created_at - interval '2 hours', dispatched_at = dispatched_at - interval '2 hours',
		    expires_at = clock_timestamp() - interval '1 hour'
		WHERE id = ANY($1::uuid[])
	`, reservationIDs)
}

func (fixture *budgetFixture) state(t *testing.T, reservationID string) (budget.ReservationState, *int64) {
	t.Helper()
	var state budget.ReservationState
	var actual *int64
	if err := fixture.pool.QueryRow(context.Background(), `
		SELECT state, actual_nanos FROM hard_budget_reservations WHERE id = $1::uuid
	`, reservationID).Scan(&state, &actual); err != nil {
		t.Fatal(err)
	}
	return state, actual
}

// assertCountersMatchReservations recomputes every window from its reservations.
func (fixture *budgetFixture) assertCountersMatchReservations(t *testing.T) {
	t.Helper()
	wrong := queryValue[int](t, fixture.pool, `
		SELECT count(*)
		FROM hard_budget_windows AS usage_window
		LEFT JOIN LATERAL (
			SELECT COALESCE(sum(reservation.actual_nanos), 0) AS spent,
			       COALESCE(sum(line.reserved_nanos) FILTER (WHERE reservation.state = 'held'), 0) AS reserved
			FROM hard_budget_reservation_lines AS line
			JOIN hard_budget_reservations AS reservation ON reservation.id = line.reservation_id
			WHERE line.budget_id = usage_window.budget_id AND line.window_start = usage_window.window_start
		) AS expected ON true
		WHERE usage_window.spent_nanos <> expected.spent OR usage_window.reserved_nanos <> expected.reserved
	`)
	if wrong != 0 {
		t.Fatalf("%d budget windows differ from the sum of their reservations", wrong)
	}
}

func TestBudgetAdmitsExactlyTheLimitUnderConcurrency(t *testing.T) {
	fixture := newBudgetFixture(t)
	seedBudget(t, fixture.pool, fixture.tenant, 100, budget.WindowDaily)
	seedBudget(t, fixture.pool, fixture.tenant, 250, budget.WindowLifetime)

	const workers = 40
	start := make(chan struct{})
	results := make(chan error, workers)
	for range workers {
		go func() {
			<-start
			_, err := fixture.reserve(10)
			results <- err
		}()
	}
	close(start)
	admitted := 0
	for range workers {
		switch err := <-results; {
		case err == nil:
			admitted++
		case !errors.Is(err, budget.ErrBudgetExceeded):
			t.Errorf("Reserve() error = %v", err)
		}
	}
	if admitted != 10 {
		t.Fatalf("admitted = %d, want 10", admitted)
	}
	// A refused reservation leaves no trace, not even in the budget with room.
	if rows := queryValue[int](t, fixture.pool, `SELECT count(*) FROM hard_budget_reservations`); rows != 10 {
		t.Fatalf("stored reservations = %d, want 10", rows)
	}
	fixture.assertCountersMatchReservations(t)
}

// The first requests of a day create the row of its window, all at the same time.
func TestBudgetWindowsOpenUnderConcurrency(t *testing.T) {
	fixture := newBudgetFixture(t)
	const rounds, workers = 25, 16
	for range rounds {
		owner := seedTenant(t, fixture.pool)
		seedBudget(t, fixture.pool, owner, 1_000, budget.WindowDaily)
		start := make(chan struct{})
		results := make(chan error, workers)
		for range workers {
			go func() {
				<-start
				_, err := fixture.budgets.Reserve(context.Background(), budget.ReserveCommand{
					ID: uuid.New().String(), OrganizationID: owner.organizationID, ProjectID: owner.projectID,
					AmountNanos: 10, HoldDuration: time.Minute,
				})
				results <- err
			}()
		}
		close(start)
		for range workers {
			if err := <-results; err != nil {
				t.Errorf("Reserve() error = %v", err)
			}
		}
	}
	fixture.assertCountersMatchReservations(t)
}

func TestBudgetReservationBounds(t *testing.T) {
	fixture := newBudgetFixture(t)
	if _, err := fixture.reserve(1); !errors.Is(err, budget.ErrNoActivePolicy) {
		t.Fatalf("Reserve(no policy) error = %v, want ErrNoActivePolicy", err)
	}
	if limited, err := fixture.budgets.HasActivePolicy(context.Background(), fixture.organizationID, fixture.projectID); err != nil || limited {
		t.Fatalf("HasActivePolicy() = %t, %v, want false", limited, err)
	}
	seedBudget(t, fixture.pool, fixture.tenant, math.MaxInt64, budget.WindowMonthly)
	if limited, err := fixture.budgets.HasActivePolicy(context.Background(), fixture.organizationID, fixture.projectID); err != nil || !limited {
		t.Fatalf("HasActivePolicy() = %t, %v, want true", limited, err)
	}
	for _, amount := range []int64{0, -1, math.MinInt64} {
		if _, err := fixture.reserve(amount); !errors.Is(err, budget.ErrInvalidAmount) {
			t.Fatalf("Reserve(%d) error = %v, want ErrInvalidAmount", amount, err)
		}
	}
	reservation, err := fixture.reserve(math.MaxInt64)
	if err != nil {
		t.Fatalf("Reserve(maximum) error = %v", err)
	}
	if _, err := fixture.reserve(1); !errors.Is(err, budget.ErrBudgetExceeded) {
		t.Fatalf("Reserve(beyond maximum) error = %v, want ErrBudgetExceeded", err)
	}
	if _, err := fixture.budgets.Settle(context.Background(), fixture.projectID, reservation.ID, math.MaxInt64); err != nil {
		t.Fatalf("Settle(maximum) error = %v", err)
	}
	other := budget.ReserveCommand{
		ID: uuid.New().String(), OrganizationID: fixture.organizationID, ProjectID: fixture.otherProjectID,
		AmountNanos: 1, HoldDuration: time.Minute,
	}
	if _, err := fixture.budgets.Reserve(context.Background(), other); !errors.Is(err, budget.ErrNoActivePolicy) {
		t.Fatalf("a budget of one project limited another: %v", err)
	}
}

func TestBudgetChargesWhatWasSpent(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	charge := func(nanos int64) error {
		return fixture.budgets.Charge(ctx, uuid.New().String(), fixture.organizationID, fixture.projectID, nanos)
	}
	if err := charge(1); !errors.Is(err, budget.ErrNoActivePolicy) {
		t.Fatalf("Charge(no policy) error = %v, want ErrNoActivePolicy", err)
	}
	seedBudget(t, fixture.pool, fixture.tenant, 100, budget.WindowLifetime)
	for _, amount := range []int64{0, -1} {
		if err := charge(amount); !errors.Is(err, budget.ErrInvalidAmount) {
			t.Fatalf("Charge(%d) error = %v, want ErrInvalidAmount", amount, err)
		}
	}
	held := fixture.mustReserve(t, 60)
	if err := charge(41); !errors.Is(err, budget.ErrBudgetExceeded) {
		t.Fatalf("Charge(more than is left) error = %v, want ErrBudgetExceeded", err)
	}
	if usage := fixture.usage(t); usage.SpentNanos != 0 || usage.ReservedNanos != 60 {
		t.Fatalf("a refused charge left %+v", usage)
	}

	const workers = 20
	results := make(chan error, workers)
	for range workers {
		go func() { results <- charge(4) }()
	}
	charged := 0
	for range workers {
		switch err := <-results; {
		case err == nil:
			charged++
		case !errors.Is(err, budget.ErrBudgetExceeded):
			t.Errorf("Charge() error = %v", err)
		}
	}
	if usage := fixture.usage(t); charged != 10 || usage.SpentNanos != 40 || usage.ReservedNanos != 60 {
		t.Fatalf("%d charges left %+v, want 10 charges of 4", charged, usage)
	}
	if _, err := fixture.budgets.Settle(ctx, fixture.projectID, held, 50); err != nil {
		t.Fatal(err)
	}

	// The connection can break when a charge is booked already.
	id := uuid.New().String()
	for range 3 {
		if err := fixture.budgets.Charge(ctx, id, fixture.organizationID, fixture.projectID, 3); err != nil {
			t.Fatalf("repeated Charge() error = %v", err)
		}
	}
	if err := fixture.budgets.Charge(ctx, id, fixture.organizationID, fixture.projectID, 4); !errors.Is(err, budget.ErrConflict) {
		t.Errorf("Charge(another amount) error = %v, want ErrConflict", err)
	}
	if usage := fixture.usage(t); usage.SpentNanos != 93 || usage.ReservedNanos != 0 {
		t.Errorf("repeated charges left %+v, want 93 spent", usage)
	}
	fixture.assertCountersMatchReservations(t)
}

func TestBudgetReservationTransitions(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowDaily)

	settled := fixture.mustReserve(t, 10)
	if _, err := fixture.budgets.Settle(ctx, fixture.projectID, settled, -1); !errors.Is(err, budget.ErrInvalidAmount) {
		t.Fatalf("Settle(negative) error = %v", err)
	}
	if reservation, err := fixture.budgets.Settle(ctx, fixture.projectID, settled, 7); err != nil || reservation.State != budget.ReservationSettled || *reservation.ActualNanos != 7 {
		t.Fatalf("Settle() = %+v, %v", reservation, err)
	}
	if reservation, err := fixture.budgets.Settle(ctx, fixture.projectID, settled, 7); err != nil || !reservation.Replayed {
		t.Fatalf("Settle(again) = %+v, %v, want a replay", reservation, err)
	}
	if _, err := fixture.budgets.Settle(ctx, fixture.projectID, settled, 6); !errors.Is(err, budget.ErrConflict) {
		t.Fatalf("Settle(another amount) error = %v, want ErrConflict", err)
	}
	if _, err := fixture.budgets.MarkDispatched(ctx, fixture.projectID, settled); !errors.Is(err, budget.ErrConflict) {
		t.Fatalf("MarkDispatched(settled) error = %v, want ErrConflict", err)
	}

	released := fixture.mustReserve(t, 10)
	if reservation, err := fixture.budgets.Release(ctx, fixture.projectID, released); err != nil || reservation.State != budget.ReservationReleased {
		t.Fatalf("Release() = %+v, %v", reservation, err)
	}
	if reservation, err := fixture.budgets.Release(ctx, fixture.projectID, released); err != nil || !reservation.Replayed {
		t.Fatalf("Release(again) = %+v, %v, want a replay", reservation, err)
	}
	if _, err := fixture.budgets.Settle(ctx, fixture.projectID, released, 1); !errors.Is(err, budget.ErrConflict) {
		t.Fatalf("Settle(released) error = %v, want ErrConflict", err)
	}

	dispatched := fixture.mustReserve(t, 10)
	if reservation, err := fixture.budgets.MarkDispatched(ctx, fixture.projectID, dispatched); err != nil || reservation.DispatchedAt == nil || reservation.Replayed {
		t.Fatalf("MarkDispatched() = %+v, %v", reservation, err)
	}
	if reservation, err := fixture.budgets.MarkDispatched(ctx, fixture.projectID, dispatched); err != nil || !reservation.Replayed {
		t.Fatalf("MarkDispatched(again) = %+v, %v, want a replay", reservation, err)
	}
	if _, err := fixture.budgets.Release(ctx, fixture.projectID, dispatched); !errors.Is(err, budget.ErrConflict) {
		t.Fatalf("Release(dispatched) error = %v, want ErrConflict", err)
	}

	for name, err := range map[string]error{
		"settle in another project": second(fixture.budgets.Settle(ctx, fixture.otherProjectID, dispatched, 1)),
		"dispatch an unknown id":    second(fixture.budgets.MarkDispatched(ctx, fixture.projectID, uuid.New().String())),
		"release an unknown id":     second(fixture.budgets.Release(ctx, fixture.projectID, uuid.New().String())),
	} {
		if !errors.Is(err, budget.ErrNotFound) {
			t.Errorf("%s: error = %v, want ErrNotFound", name, err)
		}
	}
	fixture.assertCountersMatchReservations(t)
}

func second[T any](_ T, err error) error { return err }

// An operation can cost more than it had reserved. Every budget books as much of
// that as it has room for, beside what other operations still hold.
func TestBudgetSettlesMoreThanWasReserved(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowLifetime)
	small := seedBudget(t, fixture.pool, fixture.tenant, 100, budget.WindowDaily)
	seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowMonthly)
	expect := func(smallSpent, largeSpent, reserved int64) {
		t.Helper()
		usage, err := fixture.budgets.ListPolicyUsage(ctx, fixture.organizationID, fixture.projectID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, window := range usage {
			want := largeSpent
			if window.Policy.ID == small {
				want = smallSpent
			}
			if window.SpentNanos != want || window.ReservedNanos != reserved {
				t.Fatalf("budget of %d: spent %d and reserved %d, want %d and %d", window.Policy.LimitNanos, window.SpentNanos, window.ReservedNanos, want, reserved)
			}
		}
	}
	settle := func(reservation string, actual int64) {
		t.Helper()
		if settled, err := fixture.budgets.Settle(ctx, fixture.projectID, reservation, actual); err != nil || *settled.ActualNanos != actual {
			t.Fatalf("Settle(%d) = %+v, %v", actual, settled, err)
		}
	}

	settle(fixture.mustReserve(t, 10), 20)
	expect(20, 20, 0)

	other, expensive := fixture.mustReserve(t, 30), fixture.mustReserve(t, 10)
	settle(expensive, 500)
	expect(70, 520, 30)
	if _, err := fixture.reserve(1); !errors.Is(err, budget.ErrBudgetExceeded) {
		t.Fatalf("Reserve() error = %v, want ErrBudgetExceeded", err)
	}
	settle(other, 5)
	expect(75, 525, 0)

	settle(fixture.mustReserve(t, 25), math.MaxInt64)
	expect(100, 1_000, 0)
}

// An owner can raise a limit while a request is under way.
func TestBudgetBooksUpToARaisedLimit(t *testing.T) {
	fixture := newBudgetFixture(t)
	policy := budget.Policy{
		ID: seedBudget(t, fixture.pool, fixture.tenant, 100, budget.WindowDaily), OrganizationID: fixture.organizationID, ProjectID: fixture.projectID,
		Name: "Budget", LimitNanos: 1000, WindowKind: budget.WindowDaily,
	}
	reservation := fixture.mustReserve(t, 50)
	if _, err := fixture.update(policy, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.budgets.Settle(t.Context(), fixture.projectID, reservation, 500); err != nil {
		t.Fatal(err)
	}
	if usage := fixture.usage(t); usage.SpentNanos != 500 || usage.ReservedNanos != 0 {
		t.Errorf("spent %d and reserved %d, want 500 and 0", usage.SpentNanos, usage.ReservedNanos)
	}
	fixture.assertCountersMatchReservations(t)
}

func TestBudgetRequestTakesOneStatementPerTransition(t *testing.T) {
	counter := &statementCounter{}
	fixture := newBudgetFixture(t, counter.attach)
	ctx := context.Background()
	for range 3 {
		seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowDaily)
	}
	counter.count.Store(0)
	id := fixture.mustReserve(t, 10)
	if _, err := fixture.budgets.MarkDispatched(ctx, fixture.projectID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.budgets.Settle(ctx, fixture.projectID, id, 5); err != nil {
		t.Fatal(err)
	}
	if statements := counter.count.Load(); statements != 3 {
		t.Fatalf("a billable request took %d budget statements, want 3", statements)
	}
	fixture.assertCountersMatchReservations(t)
}

// PostgreSQL lets new share locks overtake a waiting FOR UPDATE, so billable
// traffic must not take any lock that conflicts with the quota locks.
func TestBudgetTrafficDoesNotStarveQuotaWriters(t *testing.T) {
	fixture := newBudgetFixture(t, withConnections(24))
	ctx := context.Background()
	budgetID := seedBudget(t, fixture.pool, fixture.tenant, math.MaxInt64, budget.WindowMonthly)

	// An open transaction with a row that refers to the project.
	telemetry, err := fixture.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = telemetry.Rollback(ctx) }()
	if _, err := telemetry.Exec(ctx, `
		INSERT INTO audit_events (id, organization_id, project_id, request_id, kind, resource_type, resource_id, metadata_json)
		VALUES ('open', $1::uuid, $2::uuid, 'request', 'test', 'test', 'test', '{}')
	`, fixture.organizationID, fixture.projectID); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var traffic sync.WaitGroup
	for range 16 {
		traffic.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				reservation, err := fixture.reserve(1)
				if err == nil {
					_, err = fixture.budgets.Settle(ctx, fixture.projectID, reservation.ID, 1)
				}
				if err != nil {
					t.Errorf("billable request failed: %v", err)
					return
				}
			}
		})
	}
	time.Sleep(200 * time.Millisecond)

	tenants, err := controlplane.New(fixture.pool)
	if err != nil {
		t.Fatal(err)
	}
	accounts := &controlPlaneFixture{tenant: fixture.tenant, pool: fixture.pool, controlPlane: tenants}
	keyOwner := seedServiceAccount(t, fixture.pool, fixture.tenant)
	files := storeOnPool(t, fixture.pool)
	policy := budget.Policy{
		ID: budgetID, OrganizationID: fixture.organizationID, ProjectID: fixture.projectID,
		Name: "Renamed", LimitNanos: math.MaxInt64, WindowKind: budget.WindowMonthly,
	}
	for round := range 5 {
		for _, writer := range []struct {
			name  string
			write func(ctx context.Context) error
		}{
			{"update budget", func(ctx context.Context) error {
				_, err := fixture.budgets.UpdatePolicyAudited(ctx, policy, int64(round+1), fixture.event("hard_budget.updated", budgetID))
				return err
			}},
			{"create budget", func(ctx context.Context) error { return fixture.createPolicy(ctx, budget.WindowDaily) }},
			{"create service account", func(ctx context.Context) error {
				return accounts.createServiceAccount(ctx, accounts.serviceAccount())
			}},
			{"create API key", func(ctx context.Context) error {
				_, err := accounts.createAPIKey(ctx, keyOwner, nil)
				return err
			}},
			{"store file", func(ctx context.Context) error {
				return files.CreateFile(ctx, store.File{
					PolarisID: uuid.New().String(), OrganizationID: fixture.organizationID, ProjectID: fixture.projectID, KeyID: "key",
					Sha256: strings.Repeat("0", 64), Size: 1, MimeType: "text/plain", OriginalFilename: "a.txt",
					Purpose: modality.FilePurposeUserData, InlineBytes: []byte("a"),
				})
			}},
		} {
			attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
			if err := writer.write(attempt); err != nil {
				t.Errorf("%s under load: %v", writer.name, err)
			}
			cancel()
		}
		if t.Failed() {
			break
		}
	}
	close(stop)
	traffic.Wait()
	fixture.assertCountersMatchReservations(t)
}

func TestBudgetUpdateKeepsSpend(t *testing.T) {
	for _, window := range []budget.WindowKind{budget.WindowDaily, budget.WindowMonthly, budget.WindowLifetime} {
		t.Run(string(window), func(t *testing.T) {
			fixture := newBudgetFixture(t)
			budgetID := seedBudget(t, fixture.pool, fixture.tenant, 100, window)
			fixture.spend(t, 60)
			open := fixture.mustReserve(t, 30)
			policy := budget.Policy{
				ID: budgetID, OrganizationID: fixture.organizationID, ProjectID: fixture.projectID,
				Name: "Renamed", LimitNanos: 100, WindowKind: window,
			}

			updated, err := fixture.update(policy, 1)
			if err != nil || updated.ID != budgetID || updated.Version != 2 || updated.Name != "Renamed" || updated.CreatedAt.IsZero() {
				t.Fatalf("UpdatePolicyAudited(name) = %+v, %v", updated, err)
			}
			if _, err := fixture.reserve(11); !errors.Is(err, budget.ErrBudgetExceeded) {
				t.Fatalf("a new name reset the budget: %v", err)
			}

			policy.LimitNanos = 150
			if _, err := fixture.update(policy, 2); err != nil {
				t.Fatalf("raise the limit: %v", err)
			}
			raised := fixture.mustReserve(t, 60)

			// 150 are used now. The limit may still be lowered below that.
			policy.LimitNanos = 80
			if _, err := fixture.update(policy, 3); err != nil {
				t.Fatalf("lower the limit below the spend: %v", err)
			}
			if usage := fixture.usage(t); usage.Policy.LimitNanos != 80 || usage.SpentNanos != 60 || usage.ReservedNanos != 90 || usage.RemainingNanos != 0 {
				t.Fatalf("usage after lowering the limit = %+v", usage)
			}
			if _, err := fixture.reserve(1); !errors.Is(err, budget.ErrBudgetExceeded) {
				t.Fatalf("Reserve(over the lowered limit) error = %v", err)
			}
			for _, id := range []string{open, raised} {
				if _, err := fixture.budgets.Settle(context.Background(), fixture.projectID, id, 5); err != nil {
					t.Fatalf("settle a hold made under the old limit: %v", err)
				}
			}
			if usage := fixture.usage(t); usage.SpentNanos != 70 || usage.ReservedNanos != 0 || usage.RemainingNanos != 10 {
				t.Fatalf("usage after settling = %+v", usage)
			}
			fixture.mustReserve(t, 10)
			fixture.assertCountersMatchReservations(t)
		})
	}
}

func TestBudgetUpdateAndArchiveRefuseStaleInput(t *testing.T) {
	fixture := newBudgetFixture(t)
	budgetID := seedBudget(t, fixture.pool, fixture.tenant, 100, budget.WindowDaily)
	policy := budget.Policy{
		ID: budgetID, OrganizationID: fixture.organizationID, ProjectID: fixture.projectID,
		Name: "Budget", LimitNanos: 100, WindowKind: budget.WindowDaily,
	}
	if _, err := fixture.update(policy, 2); !errors.Is(err, budget.ErrConflict) || errors.Is(err, budget.ErrWindowChange) {
		t.Fatalf("update with a stale version: %v, want ErrConflict", err)
	}
	monthly := policy
	monthly.WindowKind = budget.WindowMonthly
	if _, err := fixture.update(monthly, 1); !errors.Is(err, budget.ErrWindowChange) || !errors.Is(err, budget.ErrConflict) {
		t.Fatalf("change the window: %v, want ErrWindowChange", err)
	}
	foreign := policy
	foreign.ProjectID = fixture.otherProjectID
	if _, err := fixture.update(foreign, 1); !errors.Is(err, budget.ErrNotFound) {
		t.Fatalf("update from another project: %v, want ErrNotFound", err)
	}
	if err := fixture.archive(budgetID, 7); !errors.Is(err, budget.ErrConflict) {
		t.Fatalf("archive with a stale version: %v, want ErrConflict", err)
	}
	if events := queryValue[int](t, fixture.pool, `SELECT count(*) FROM audit_events`); events != 0 {
		t.Fatalf("refused changes wrote %d audit events", events)
	}
	open := fixture.mustReserve(t, 40)
	if err := fixture.archive(budgetID, 1); err != nil {
		t.Fatalf("ArchivePolicyAudited() error = %v", err)
	}
	if _, err := fixture.reserve(1); !errors.Is(err, budget.ErrNoActivePolicy) {
		t.Fatalf("Reserve(archived) error = %v, want ErrNoActivePolicy", err)
	}
	if _, err := fixture.budgets.Settle(context.Background(), fixture.projectID, open, 30); err != nil {
		t.Fatalf("settle against an archived budget: %v", err)
	}
	for name, err := range map[string]error{
		"update":  second(fixture.update(policy, 2)),
		"archive": fixture.archive(budgetID, 2),
	} {
		if !errors.Is(err, budget.ErrNotFound) {
			t.Errorf("%s an archived budget: %v, want ErrNotFound", name, err)
		}
	}
	fixture.assertCountersMatchReservations(t)
}

// Of several changes that were made from the same version, one counts. The others are told.
func TestBudgetUpdatesDoNotOverwriteEachOther(t *testing.T) {
	fixture := newBudgetFixture(t)
	first, second := fixture.policy(t), fixture.policy(t)
	if _, err := fixture.update(first, 1); err != nil {
		t.Fatal(err)
	}
	var writers []func() error
	for index := range 8 {
		change := second
		change.LimitNanos += int64(index)
		writers = append(writers, func() error {
			_, err := fixture.update(change, 1)
			return err
		})
	}
	writers = append(writers, func() error { return fixture.archive(second.ID, 1) })
	changed := 0
	for index, err := range collide(t, fixture.pool, "hard_budget_policies WHERE id = '"+second.ID+"'", writers...) {
		switch {
		case err == nil:
			changed++
		case !errors.Is(err, budget.ErrConflict) && !errors.Is(err, budget.ErrNotFound): // changed or archived
			t.Errorf("change %d of an old version: %v", index, err)
		}
	}
	if changed != 1 {
		t.Errorf("%d changes of the same version have succeeded, want 1", changed)
	}
}

func TestBudgetNeedsAnActiveProject(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	own := seedAccount(t, fixture.pool, fixture.tenant, identity.ActionInteract)
	for _, withdrawal := range own.elsewhere(seedNeighbours(t, fixture.pool, own)) {
		execute(t, fixture.pool, withdrawal.end)
		if err := fixture.createPolicy(ctx, budget.WindowDaily); err != nil {
			t.Errorf("%s of a neighbour: %v", withdrawal.name, err)
		}
		execute(t, fixture.pool, withdrawal.renew)
		execute(t, fixture.pool, `DELETE FROM hard_budget_policies`)
	}
	for _, withdrawal := range own.withdrawals()[:2] {
		execute(t, fixture.pool, withdrawal.end)
		if err := fixture.createPolicy(ctx, budget.WindowDaily); !errors.Is(err, budget.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", withdrawal.name, err)
		}
		execute(t, fixture.pool, withdrawal.renew)
	}
	stranger := *fixture
	stranger.organizationID = seedTenant(t, fixture.pool).organizationID
	if err := stranger.createPolicy(ctx, budget.WindowDaily); !errors.Is(err, budget.ErrNotFound) {
		t.Errorf("project of another organization: %v, want ErrNotFound", err)
	}
}

func TestBudgetsBelongToOneProject(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	neighbour := fixture.neighbour()
	theirs := neighbour.policy(t)
	neighbour.spend(t, 10)
	open := neighbour.mustReserve(t, 20)
	var unchanged []func(string)
	for _, table := range []string{"hard_budget_policies", "hard_budget_windows", "hard_budget_reservations", "hard_budget_reservation_lines"} {
		unchanged = append(unchanged, bystanders(t, fixture.pool, table, "project_id = $1::uuid", neighbour.projectID))
	}
	isUnlimited := func(name, organizationID, projectID string) {
		t.Helper()
		if limited, err := fixture.budgets.HasActivePolicy(ctx, organizationID, projectID); err != nil || limited {
			t.Errorf("%s: HasActivePolicy() = %t, %v", name, limited, err)
		}
		if usage, err := fixture.budgets.ListPolicyUsage(ctx, organizationID, projectID, time.Now()); err != nil || len(usage) != 0 {
			t.Errorf("%s: ListPolicyUsage() = %+v, %v", name, usage, err)
		}
		if _, err := fixture.budgets.Reserve(ctx, budget.ReserveCommand{
			ID: uuid.New().String(), OrganizationID: organizationID, ProjectID: projectID, AmountNanos: 1, HoldDuration: time.Minute,
		}); !errors.Is(err, budget.ErrNoActivePolicy) {
			t.Errorf("%s: Reserve() error = %v, want ErrNoActivePolicy", name, err)
		}
	}
	isUnlimited("only another project has a budget", fixture.organizationID, fixture.projectID)
	isUnlimited("project of another organization", uuid.New().String(), neighbour.projectID)
	if err := fixture.archive(fixture.policy(t).ID, 1); err != nil {
		t.Fatal(err)
	}
	isUnlimited("the budget of the project is archived", fixture.organizationID, fixture.projectID)

	stranger := theirs
	stranger.OrganizationID = uuid.New().String()
	for name, err := range map[string]error{
		"dispatch":                         second(fixture.budgets.MarkDispatched(ctx, fixture.projectID, open)),
		"settle":                           second(fixture.budgets.Settle(ctx, fixture.projectID, open, 1)),
		"release":                          second(fixture.budgets.Release(ctx, fixture.projectID, open)),
		"archive":                          fixture.archive(theirs.ID, 1),
		"update from another organization": second(fixture.update(stranger, 1)),
	} {
		if !errors.Is(err, budget.ErrNotFound) {
			t.Errorf("%s: error = %v, want ErrNotFound", name, err)
		}
	}

	mine, spare := fixture.policy(t), fixture.policy(t).ID
	execute(t, fixture.pool, `
		INSERT INTO hard_budget_windows (project_id, budget_id, window_start, window_end, limit_nanos, spent_nanos, reserved_nanos)
		VALUES ($1::uuid, $2::uuid, '2026-01-01Z', '2026-01-02Z', 1000, 500, 500)
	`, fixture.projectID, mine.ID)
	unchanged = append(unchanged,
		bystanders(t, fixture.pool, "hard_budget_policies", "id = $1::uuid", spare),
		bystanders(t, fixture.pool, "hard_budget_windows", "window_start < '2026-02-01Z'"))

	fixture.spend(t, 7)
	if _, err := fixture.budgets.Release(ctx, fixture.projectID, fixture.mustReserve(t, 5)); err != nil {
		t.Fatal(err)
	}
	dispatched, abandoned := fixture.mustReserve(t, 4), fixture.mustReserve(t, 3)
	if _, err := fixture.budgets.MarkDispatched(ctx, fixture.projectID, dispatched); err != nil {
		t.Fatal(err)
	}
	if err := fixture.budgets.Charge(ctx, uuid.New().String(), fixture.organizationID, fixture.projectID, 2); err != nil {
		t.Fatal(err)
	}
	fixture.expire(t, abandoned)
	if finalized, err := fixture.budgets.FinalizeExpired(ctx, 10); err != nil || finalized != 1 {
		t.Fatalf("FinalizeExpired() = %d, %v, want 1", finalized, err)
	}
	if purged, err := fixture.budgets.PurgeFinished(ctx, time.Now().Add(-time.Minute), 10); err != nil || purged != 1 {
		t.Fatalf("PurgeFinished() = %d, %v, want 1", purged, err)
	}
	if _, err := fixture.update(mine, 1); err != nil {
		t.Fatal(err)
	}
	if err := fixture.archive(mine.ID, 2); err != nil {
		t.Fatal(err)
	}
	if usage := fixture.usage(t); usage.Policy.ID != spare || usage.SpentNanos != 9 || usage.ReservedNanos != 4 {
		t.Errorf("usage = %+v, want 9 spent and 4 reserved", usage)
	}
	for _, check := range unchanged {
		check("work with one budget")
	}
}

func TestBudgetQuotaCountsActiveBudgetsOfTheProject(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	for range budget.MaxActivePoliciesPerProject {
		seedBudget(t, fixture.pool, fixture.neighbour().tenant, 1, budget.WindowDaily)
		if err := fixture.archive(seedBudget(t, fixture.pool, fixture.tenant, 1, budget.WindowDaily), 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.createPolicy(ctx, budget.WindowDaily); err != nil {
		t.Errorf("a budget next to archived ones and those of another project: %v", err)
	}
	for _, table := range []string{"projects", "organizations"} {
		execute(t, fixture.pool, `UPDATE `+table+` SET state = 'archived', archived_at = clock_timestamp()`)
		if err := fixture.createPolicy(ctx, budget.WindowDaily); !errors.Is(err, budget.ErrNotFound) {
			t.Errorf("a new budget with archived %s: %v, want ErrNotFound", table, err)
		}
		execute(t, fixture.pool, `UPDATE `+table+` SET state = 'active', archived_at = NULL`)
	}
	stranger := *fixture
	stranger.organizationID = uuid.New().String()
	if err := stranger.createPolicy(ctx, budget.WindowDaily); !errors.Is(err, budget.ErrNotFound) {
		t.Errorf("a budget for a project of another organization: %v, want ErrNotFound", err)
	}
}

// Editing a budget must never fail a request that is being admitted.
func TestBudgetEditsDuringTraffic(t *testing.T) {
	fixture := newBudgetFixture(t)
	budgetID := seedBudget(t, fixture.pool, fixture.tenant, 1_000_000, budget.WindowMonthly)
	seedBudget(t, fixture.pool, fixture.tenant, 1_000_000, budget.WindowDaily)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for version := int64(1); version <= 40; version++ {
			if _, err := fixture.update(budget.Policy{
				ID: budgetID, OrganizationID: fixture.organizationID, ProjectID: fixture.projectID,
				Name: "Budget", LimitNanos: 1_000_000 + version%2, WindowKind: budget.WindowMonthly,
			}, version); err != nil {
				t.Errorf("update version %d: %v", version, err)
				return
			}
		}
		if err := fixture.archive(budgetID, 41); err != nil {
			t.Errorf("archive: %v", err)
		}
	}()
	var traffic sync.WaitGroup
	for range 8 {
		traffic.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				reservation, err := fixture.reserve(10)
				if err == nil {
					_, err = fixture.budgets.Settle(context.Background(), fixture.projectID, reservation.ID, 3)
				}
				if err != nil {
					t.Errorf("request during an edit: %v", err)
					return
				}
			}
		})
	}
	traffic.Wait()
	fixture.assertCountersMatchReservations(t)
}

// Finalizing several windows at once must neither deadlock nor lose an update.
func TestBudgetConcurrentTransitionsKeepExactCounters(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	for _, window := range []budget.WindowKind{budget.WindowDaily, budget.WindowMonthly, budget.WindowLifetime} {
		seedBudget(t, fixture.pool, fixture.tenant, 400, window)
	}
	var workers sync.WaitGroup
	for range 12 {
		workers.Go(func() {
			for range 40 {
				reservation, err := fixture.reserve(2 + rand.Int64N(60))
				if errors.Is(err, budget.ErrBudgetExceeded) {
					continue
				}
				if err != nil {
					t.Errorf("Reserve() error = %v", err)
					return
				}
				switch rand.IntN(4) {
				case 0:
					_, err = fixture.budgets.Settle(ctx, fixture.projectID, reservation.ID, rand.Int64N(3))
				case 1:
					if _, err = fixture.budgets.MarkDispatched(ctx, fixture.projectID, reservation.ID); err == nil {
						_, err = fixture.budgets.Settle(ctx, fixture.projectID, reservation.ID, 0)
					}
				case 2:
					if _, err = fixture.pool.Exec(ctx, `
						UPDATE hard_budget_reservations
						SET created_at = clock_timestamp() - interval '2 hours', expires_at = clock_timestamp() - interval '1 hour'
						WHERE id = $1::uuid
					`, reservation.ID); err == nil {
						_, err = fixture.budgets.FinalizeExpired(ctx, 5)
					}
				default:
					_, err = fixture.budgets.Release(ctx, fixture.projectID, reservation.ID)
				}
				if err != nil {
					t.Errorf("transition error = %v", err)
					return
				}
			}
		})
	}
	workers.Wait()
	if held := queryValue[int](t, fixture.pool, `SELECT count(*) FROM hard_budget_reservations WHERE state = 'held'`); held != 0 {
		t.Fatalf("%d reservations are still held", held)
	}
	fixture.assertCountersMatchReservations(t)
}

func TestBudgetWindowsFollowUTC(t *testing.T) {
	for _, zone := range []string{"UTC", "America/New_York", "Asia/Shanghai", "Pacific/Kiritimati"} {
		t.Run(strings.ReplaceAll(zone, "/", "-"), func(t *testing.T) {
			fixture := newBudgetFixture(t, inTimeZone(zone))
			for _, window := range []budget.WindowKind{budget.WindowDaily, budget.WindowMonthly, budget.WindowLifetime} {
				seedBudget(t, fixture.pool, fixture.tenant, 1_000, window)
			}
			before := time.Now().UTC()
			fixture.spend(t, 900)
			after := time.Now().UTC()
			if before.Day() != after.Day() {
				t.Skip("the test ran across midnight UTC")
			}
			usage, err := fixture.budgets.ListPolicyUsage(context.Background(), fixture.organizationID, fixture.projectID, after)
			if err != nil || len(usage) != 3 {
				t.Fatalf("ListPolicyUsage() = %d policies, %v", len(usage), err)
			}
			day := time.Date(after.Year(), after.Month(), after.Day(), 0, 0, 0, 0, time.UTC)
			month := time.Date(after.Year(), after.Month(), 1, 0, 0, 0, 0, time.UTC)
			for _, item := range usage {
				if item.SpentNanos != 900 || item.RemainingNanos != 100 {
					t.Errorf("%s: spent = %d, remaining = %d, want 900 and 100", item.Policy.WindowKind, item.SpentNanos, item.RemainingNanos)
				}
				start, end := item.Policy.CreatedAt, time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
				switch item.Policy.WindowKind {
				case budget.WindowDaily:
					start, end = day, day.AddDate(0, 0, 1)
				case budget.WindowMonthly:
					start, end = month, month.AddDate(0, 1, 0)
				}
				if !item.WindowStart.Equal(start) || !item.WindowEnd.Equal(end) {
					t.Errorf("%s window = %s to %s, want %s to %s", item.Policy.WindowKind, item.WindowStart, item.WindowEnd, start, end)
				}
			}
			tomorrow, err := fixture.budgets.ListPolicyUsage(context.Background(), fixture.organizationID, fixture.projectID, day.AddDate(0, 0, 1))
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range tomorrow {
				if item.Policy.WindowKind == budget.WindowDaily && (item.SpentNanos != 0 || !item.WindowStart.Equal(day.AddDate(0, 0, 1))) {
					t.Errorf("the daily window did not end at midnight UTC: %+v", item)
				}
			}
		})
	}
}

func TestBudgetRecoveryFinalizesTheWholeBacklog(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowLifetime)
	live := fixture.mustReserve(t, 1)
	var dispatched, held []string
	for index := range 25 {
		id := fixture.mustReserve(t, 10)
		if index%5 == 0 {
			if _, err := fixture.budgets.MarkDispatched(ctx, fixture.projectID, id); err != nil {
				t.Fatal(err)
			}
			dispatched = append(dispatched, id)
			continue
		}
		held = append(held, id)
	}
	fixture.expire(t, append(append([]string{}, dispatched...), held...)...)
	if finalized, err := fixture.budgets.FinalizeExpired(ctx, 10); err != nil || finalized != 25 {
		t.Fatalf("FinalizeExpired(batches of 10) = %d, %v, want all 25", finalized, err)
	}
	for _, id := range dispatched {
		if state, actual := fixture.state(t, id); state != budget.ReservationSettled || actual == nil || *actual != 10 {
			t.Fatalf("a dispatched reservation is %s with %v, want settled in full", state, actual)
		}
	}
	for _, id := range held {
		if state, actual := fixture.state(t, id); state != budget.ReservationReleased || actual != nil {
			t.Fatalf("an undispatched reservation is %s with %v, want released", state, actual)
		}
	}
	if state, _ := fixture.state(t, live); state != budget.ReservationHeld {
		t.Fatalf("a live reservation is %s", state)
	}
	fixture.assertCountersMatchReservations(t)
}

func TestBudgetRecoverySkipsARowThatCannotBeFinalized(t *testing.T) {
	fixture := newBudgetFixture(t)
	damagedBudget := seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowLifetime)
	damaged := fixture.mustReserve(t, 10)
	fixture.expire(t, damaged)
	if err := fixture.archive(damagedBudget, 1); err != nil {
		t.Fatal(err)
	}
	execute(t, fixture.pool, `UPDATE hard_budget_windows SET reserved_nanos = 0`)
	seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowLifetime)
	var healthy []string
	for range 7 {
		healthy = append(healthy, fixture.mustReserve(t, 10))
	}
	fixture.expire(t, healthy...)

	finalized, err := fixture.budgets.FinalizeExpired(context.Background(), 1)
	if finalized != len(healthy) {
		t.Fatalf("FinalizeExpired() = %d, want the %d healthy reservations", finalized, len(healthy))
	}
	if err == nil || !strings.Contains(err.Error(), damaged) {
		t.Fatalf("FinalizeExpired() error = %v, want the id %s", err, damaged)
	}
}

func TestBudgetPurgeRemovesOnlyOldFinishedReservations(t *testing.T) {
	fixture := newBudgetFixture(t)
	ctx := context.Background()
	seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowLifetime)
	seedBudget(t, fixture.pool, fixture.tenant, 1_000, budget.WindowMonthly)
	var old []string
	for range 12 {
		id := fixture.mustReserve(t, 10)
		if _, err := fixture.budgets.Settle(ctx, fixture.projectID, id, 4); err != nil {
			t.Fatal(err)
		}
		old = append(old, id)
	}
	heldTooLong := fixture.mustReserve(t, 10)
	fixture.expire(t, append(old, heldTooLong)...)
	fixture.spend(t, 5)

	purged, err := fixture.budgets.PurgeFinished(ctx, time.Now().Add(-30*time.Minute), 5)
	if err != nil || purged != 12 {
		t.Fatalf("PurgeFinished(batches of 5) = %d, %v, want 12", purged, err)
	}
	reservations := queryValue[int](t, fixture.pool, `SELECT count(*) FROM hard_budget_reservations`)
	lines := queryValue[int](t, fixture.pool, `SELECT count(*) FROM hard_budget_reservation_lines`)
	if reservations != 2 || lines != 4 {
		t.Fatalf("%d reservations with %d lines remain, want 2 with 4", reservations, lines)
	}
	if usage, err := fixture.budgets.ListPolicyUsage(ctx, fixture.organizationID, fixture.projectID, time.Now()); err != nil || usage[0].SpentNanos != 53 || usage[1].SpentNanos != 53 {
		t.Fatalf("the purge changed the totals: %+v, %v", usage, err)
	}
}
