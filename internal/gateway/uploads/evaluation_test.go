package uploads

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/JiaCheng2004/Polaris/internal/gateway/middleware"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestProjectsOfEvaluation(t *testing.T) {
	g := newGateway(t, evaluation)
	for owner, want := range map[string]string{"": "legacy-default", "alice": "alice"} {
		g.auth = middleware.AuthContext{Mode: "static", OwnerID: owner}
		if response := g.call(http.MethodGet, "/v1/files"); response.Code != http.StatusOK {
			t.Fatalf("List() = %d %s", response.Code, response.Body)
		}
		if _, err := g.db.GetProject(t.Context(), want); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("reading created the project %s: %v", want, err)
		}
		for range 2 {
			if uploaded := g.upload(form{name: "file", content: "text", key: "-"}); uploaded.Polaris.ProjectID != want {
				t.Fatalf("project = %q, want %q", uploaded.Polaris.ProjectID, want)
			}
			if last := g.db.events[len(g.db.events)-1]; last.Kind != "file.upload" || last.ProjectID != want {
				t.Fatalf("event = %+v, want one of the project %q", last, want)
			}
		}
		if created, err := g.db.GetProject(t.Context(), want); err != nil || created.Name != want || created.Description == "" {
			t.Fatalf("project = %+v, %v", created, err)
		}
	}
}

func TestProjectCreatedByAnotherRequest(t *testing.T) {
	g := newGateway(t, evaluation)
	g.auth.ProjectID = "shared"
	g.db.before = func(method string) error {
		if method == "CreateProject" {
			if err := g.db.Store.CreateProject(t.Context(), store.Project{ID: "shared", Name: "shared"}); err != nil {
				t.Error(err)
			}
		}
		return nil
	}
	g.upload(form{name: "file", content: "text"})
}

func TestBudgetsOfEvaluation(t *testing.T) {
	budget := func(mode store.BudgetMode, bytes, count int64) store.Budget {
		return store.Budget{ID: "budget", ProjectID: project, Name: "files", Mode: mode, LimitFileBytes: bytes, LimitFileCount: count, CreatedAt: time.Now()}
	}
	for name, test := range map[string]struct {
		budget  store.Budget
		refused bool
		audited string
	}{
		"room for both":         {budget: budget(store.BudgetModeHard, 8, 2)},
		"too many bytes":        {budget: budget(store.BudgetModeHard, 7, 0), refused: true, audited: "file.quota_denied"},
		"many bytes, few files": {budget: budget(store.BudgetModeHard, 7, 100), refused: true, audited: "file.quota_denied"},
		"too many files":        {budget: budget(store.BudgetModeHard, 100, 1), refused: true, audited: "file.quota_denied"},
		"soft":                  {budget: budget(store.BudgetModeSoft, 7, 1), audited: "file.quota_warning"},
		"for other things":      {budget: budget(store.BudgetModeHard, 0, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGateway(t, evaluation)
			g.upload(form{name: "file", content: "text"})
			if err := g.db.CreateBudget(t.Context(), test.budget); err != nil {
				t.Fatal(err)
			}
			g.db.events = nil
			second := form{name: "file", content: "text", key: "second"}
			if test.refused {
				if got := wantRefusal(t, g.send(second), http.StatusTooManyRequests, "budget_exceeded", ""); got.Error.Type != "budget_exceeded" {
					t.Fatalf("error = %+v", got.Error)
				}
			} else {
				uploaded := g.upload(second)
				if err := g.db.CreateBudget(t.Context(), store.Budget{ID: "full", ProjectID: project, Name: "full", Mode: store.BudgetModeHard, LimitFileCount: 1}); err != nil {
					t.Fatal(err)
				}
				if g.upload(second).ID != uploaded.ID { // which takes no room
					t.Fatal("the repeated upload is another file")
				}
			}
			var want []string
			if test.audited != "" {
				want = append(want, test.audited)
				var usage map[string]any
				if err := json.Unmarshal([]byte(g.db.events[0].MetadataJSON), &usage); err != nil || usage["budget_id"] != "budget" || usage["budget_name"] != "files" ||
					usage["limit_file_bytes"] != float64(test.budget.LimitFileBytes) || usage["current_file_bytes"] != 4.0 || usage["next_file_bytes"] != 8.0 ||
					usage["limit_file_count"] != float64(test.budget.LimitFileCount) || test.budget.LimitFileCount > 0 && (usage["current_file_count"] != 1.0 || usage["next_file_count"] != 2.0) {
					t.Fatalf("metadata = %s, %v", g.db.events[0].MetadataJSON, err)
				}
			}
			if !test.refused {
				want = append(want, "file.upload")
			}
			if !slices.Equal(g.db.audited(), want) {
				t.Fatalf("audited %q, want %q", g.db.audited(), want)
			}
		})
	}
}

func TestEvaluationStoreOutage(t *testing.T) {
	g := newGateway(t, evaluation)
	if err := g.db.CreateBudget(t.Context(), store.Budget{ID: "budget", ProjectID: project, Name: "files", Mode: store.BudgetModeHard, LimitFileBytes: 100, LimitFileCount: 10}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GetProject", "ListBudgets", "SumProjectFileBytes", "CountProjectFiles"} {
		g.failing(method, errors.New("connection lost"))
		wantRefusal(t, g.send(form{name: "file", content: "text"}), http.StatusServiceUnavailable, "store_unavailable", "")
	}
	g.handler.deps.Evaluation = nil
	wantRefusal(t, g.send(form{name: "file", content: "text"}), http.StatusServiceUnavailable, "evaluation_store_unavailable", "")
}
