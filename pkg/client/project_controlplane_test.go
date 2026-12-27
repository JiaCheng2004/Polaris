package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestProductionProjectControlPlane(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case http.MethodGet + " /v1/project":
			_, _ = w.Write([]byte(`{"id":"018f-project","organization_id":"018f-org","slug":"acme","name":"Acme","version":1,"created_at":"2026-07-11T12:00:00Z","archived_at":null}`))
		case http.MethodGet + " /v1/auth/me":
			_, _ = w.Write([]byte(`{"object":"principal","authenticated":true,"organization_id":"018f-org","project_id":"018f-project","principal_id":"018f-principal","principal_kind":"service_account","credential_id":"018f-key","key_prefix":"plr_prod_018f","roles":["admin"],"actions":["project:admin"],"auth_mode":"project","token_source":"project_api_key"}`))
		case http.MethodPost + " /v1/service-accounts":
			if r.Header.Get("Idempotency-Key") != "service-account-attempt-1" {
				t.Fatalf("unexpected service-account idempotency key %q", r.Header.Get("Idempotency-Key"))
			}
			var payload CreateServiceAccountRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode service account: %v", err)
			}
			if payload.DisplayName != "worker" || len(payload.Actions) != 1 || payload.Actions[0] != ProjectAction("interaction:create") {
				t.Fatalf("unexpected service-account payload %#v", payload)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"018f-service","organization_id":"018f-org","project_id":"018f-project","display_name":"worker","roles":null,"actions":["interaction:create"],"version":1,"created_at":"2026-07-11T12:00:00Z","revoked_at":null}`))
		case http.MethodGet + " /v1/service-accounts":
			if r.URL.Query().Get("limit") != "37" || r.URL.Query().Get("cursor") != "sa-cursor" {
				t.Fatalf("unexpected service account query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"018f-service","organization_id":"018f-org","project_id":"018f-project","display_name":"worker","roles":null,"actions":["interaction:create"],"version":1,"created_at":"2026-07-11T12:00:00Z","revoked_at":null}],"has_more":false}`))
		case http.MethodDelete + " /v1/service-accounts/018f-service":
			w.WriteHeader(http.StatusNoContent)
		case http.MethodPost + " /v1/api-keys":
			if r.Header.Get("Idempotency-Key") == "" {
				t.Fatal("API-key create omitted Idempotency-Key")
			}
			var payload CreateProjectAPIKeyRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode API key: %v", err)
			}
			if payload.Name != "production" || payload.PrincipalID != "018f-service" {
				t.Fatalf("unexpected API-key payload %#v", payload)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"018f-key","name":"production","project_id":"018f-project","principal_id":"018f-service","key":"plr_prod_018f_secret","key_prefix":"plr_prod_018f","roles":null,"actions":["interaction:create"],"expires_at":null}`))
		case http.MethodGet + " /v1/api-keys":
			if r.URL.Query().Get("include_revoked") != "true" || r.URL.Query().Get("limit") != "50" || r.URL.Query().Get("cursor") != "key-cursor" {
				t.Fatalf("unexpected API key query %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"018f-key","name":"production","project_id":"018f-project","principal_id":"018f-service","key_prefix":"plr_prod_018f","roles":null,"actions":["interaction:create"],"created_at":"2026-07-11T12:00:00Z","expires_at":null,"revoked_at":null,"last_used_at":null}],"has_more":false}`))
		case http.MethodDelete + " /v1/api-keys/018f-key":
			w.WriteHeader(http.StatusNoContent)
		case http.MethodPost + " /v1/budgets":
			if r.Header.Get("Idempotency-Key") != "budget-attempt-1" {
				t.Fatalf("unexpected budget idempotency key %q", r.Header.Get("Idempotency-Key"))
			}
			var payload CreateHardBudgetRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode budget: %v", err)
			}
			if payload.LimitNanos != NanoUSD("9007199254740993") {
				t.Fatalf("nano-USD lost precision: %q", payload.LimitNanos)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"018f-budget","organization_id":"018f-org","project_id":"018f-project","name":"monthly","limit_nanos":"9007199254740993","currency":"USD","window":"monthly","version":1,"created_at":"2026-07-11T12:00:00Z"}`))
		case http.MethodGet + " /v1/budgets":
			if r.URL.RawQuery != "" {
				t.Fatalf("production budget list must not send caller project scope: %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"018f-budget","organization_id":"018f-org","project_id":"018f-project","name":"monthly","limit_nanos":"9007199254740993","currency":"USD","window":"monthly","version":1,"created_at":"2026-07-11T12:00:00Z","usage":{"window_start":"2026-07-01T00:00:00Z","window_end":"2026-08-01T00:00:00Z","spent_nanos":"1","reserved_nanos":"2","remaining_nanos":"9007199254740990"}}]}`))
		case http.MethodPatch + " /v1/budgets/018f-budget":
			var payload UpdateHardBudgetRequest
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode replacement: %v", err)
			}
			if payload.ExpectedVersion != 1 || payload.LimitNanos != NanoUSD("9223372036854775807") {
				t.Fatalf("unexpected replacement %#v", payload)
			}
			_, _ = w.Write([]byte(`{"id":"018f-budget","organization_id":"018f-org","project_id":"018f-project","name":"monthly-v2","limit_nanos":"9223372036854775807","currency":"USD","window":"monthly","version":2,"created_at":"2026-07-11T12:00:00Z"}`))
		case http.MethodDelete + " /v1/budgets/018f-budget":
			if r.URL.Query().Get("expected_version") != "2" {
				t.Fatalf("unexpected archive query %q", r.URL.RawQuery)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Fatalf("unexpected route %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	client := newTestClient(t, server.URL)
	ctx := context.Background()
	project, err := client.GetCurrentProject(ctx)
	if err != nil || project.Slug != "acme" {
		t.Fatalf("GetCurrentProject() = %#v, %v", project, err)
	}
	principal, err := client.GetCurrentPrincipal(ctx)
	if err != nil || !principal.Authenticated || principal.Actions[0] != ProjectAction("project:admin") {
		t.Fatalf("GetCurrentPrincipal() = %#v, %v", principal, err)
	}
	account, err := client.CreateServiceAccountWithOptions(ctx, &CreateServiceAccountRequest{DisplayName: "worker", Actions: []ProjectAction{ProjectActionInteractionCreate}}, &ControlPlaneCreateOptions{IdempotencyKey: "service-account-attempt-1"})
	if err != nil || account.ID != "018f-service" {
		t.Fatalf("CreateServiceAccount() = %#v, %v", account, err)
	}
	accounts, err := client.ListServiceAccountsPage(ctx, &ListServiceAccountsParams{Limit: 37, Cursor: "sa-cursor"})
	if err != nil || len(accounts.Data) != 1 {
		t.Fatalf("ListServiceAccounts() = %#v, %v", accounts, err)
	}
	if err := client.RevokeServiceAccount(ctx, account.ID); err != nil {
		t.Fatalf("RevokeServiceAccount() error = %v", err)
	}
	createdKey, err := client.CreateProjectAPIKey(ctx, &CreateProjectAPIKeyRequest{Name: "production", PrincipalID: account.ID})
	if err != nil || createdKey.Key != "plr_prod_018f_secret" {
		t.Fatalf("CreateProjectAPIKey() = %#v, %v", createdKey, err)
	}
	keys, err := client.ListProjectAPIKeys(ctx, &ListProjectAPIKeysParams{IncludeRevoked: new(true), Limit: 50, Cursor: "key-cursor"})
	if err != nil || len(keys.Data) != 1 {
		t.Fatalf("ListProjectAPIKeys() = %#v, %v", keys, err)
	}
	if err := client.RevokeProjectAPIKey(ctx, createdKey.ID); err != nil {
		t.Fatalf("RevokeProjectAPIKey() error = %v", err)
	}
	createdBudget, err := client.CreateHardBudgetWithOptions(ctx, &CreateHardBudgetRequest{Name: "monthly", LimitNanos: "9007199254740993", Window: BudgetWindowMonthly}, &ControlPlaneCreateOptions{IdempotencyKey: "budget-attempt-1"})
	if err != nil || createdBudget.LimitNanos != NanoUSD("9007199254740993") {
		t.Fatalf("CreateHardBudget() = %#v, %v", createdBudget, err)
	}
	budgets, err := client.ListHardBudgets(ctx)
	if err != nil || budgets.Data[0].Usage == nil || budgets.Data[0].Usage.ReservedNanos != NanoUSD("2") {
		t.Fatalf("ListHardBudgets() = %#v, %v", budgets, err)
	}
	changedBudget, err := client.UpdateHardBudget(ctx, createdBudget.ID, &UpdateHardBudgetRequest{Name: "monthly-v2", LimitNanos: "9223372036854775807", Window: BudgetWindowMonthly, ExpectedVersion: 1})
	if err != nil || changedBudget.ID != createdBudget.ID || changedBudget.Version != 2 {
		t.Fatalf("UpdateHardBudget() = %#v, %v", changedBudget, err)
	}
	if err := client.ArchiveHardBudget(ctx, changedBudget.ID, changedBudget.Version); err != nil {
		t.Fatalf("ArchiveHardBudget() error = %v", err)
	}
}

func TestHardBudgetValidation(t *testing.T) {
	client := newTestClient(t, "https://gateway.invalid")
	for _, limit := range []NanoUSD{"", "0", "01", "+1", "-1", "1.5", "1 ", " 1", "9223372036854775808"} {
		request := &CreateHardBudgetRequest{Name: "bad", LimitNanos: limit, Window: BudgetWindowMonthly}
		if err := validateHardBudget(request); err == nil {
			t.Errorf("validateHardBudget(limit_nanos=%q) unexpectedly succeeded", limit)
		}
	}
	for _, limit := range []NanoUSD{"1", "9007199254740993", "9223372036854775807"} {
		request := &CreateHardBudgetRequest{Name: "valid", LimitNanos: limit, Window: BudgetWindowMonthly}
		if err := validateHardBudget(request); err != nil {
			t.Errorf("validateHardBudget(limit_nanos=%q) error = %v", limit, err)
		}
	}
	if _, err := client.UpdateHardBudget(context.Background(), "budget", &UpdateHardBudgetRequest{Name: "bad", LimitNanos: "1", Window: BudgetWindowMonthly}); err == nil {
		t.Fatal("UpdateHardBudget(expected_version=0) unexpectedly succeeded")
	}
	if err := client.ArchiveHardBudget(context.Background(), "budget", 0); err == nil {
		t.Fatal("ArchiveHardBudget(expected_version=0) unexpectedly succeeded")
	}
}

// The client checks what the contract states, so that a mistake costs no request.
func TestControlPlaneRequestsAreChecked(t *testing.T) {
	sent := 0
	client := newTestClient(t, "https://gateway.invalid", WithHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		sent++
		return nil, errors.New("sent")
	})}))
	names := func(count int) []string {
		roles := make([]string, count)
		for index := range roles {
			roles[index] = "role-" + strconv.Itoa(index)
		}
		return roles
	}
	account := func(name string, roles ...string) func() error {
		return func() error {
			_, err := client.CreateServiceAccount(t.Context(), &CreateServiceAccountRequest{DisplayName: name, Roles: roles})
			return err
		}
	}
	key := func(name, principal string, actions ...ProjectAction) func() error {
		return func() error {
			_, err := client.CreateProjectAPIKey(t.Context(), &CreateProjectAPIKeyRequest{Name: name, PrincipalID: principal, Actions: actions})
			return err
		}
	}
	budget := func(name, idempotencyKey string) func() error {
		return func() error {
			_, err := client.CreateHardBudgetWithOptions(t.Context(), &CreateHardBudgetRequest{Name: name, LimitNanos: "1", Window: BudgetWindowLifetime}, &ControlPlaneCreateOptions{IdempotencyKey: idempotencyKey})
			return err
		}
	}
	page := func(limit int, cursor string) func() error {
		return func() error {
			_, accounts := client.ListServiceAccountsPage(t.Context(), &ListServiceAccountsParams{Limit: limit, Cursor: cursor})
			_, keys := client.ListProjectAPIKeys(t.Context(), &ListProjectAPIKeysParams{Limit: limit, Cursor: cursor})
			if (accounts == nil) != (keys == nil) || accounts.Error() != keys.Error() && !strings.HasSuffix(keys.Error(), "sent") {
				t.Errorf("limit %d, cursor %.20q: %v and %v", limit, cursor, accounts, keys)
			}
			return accounts
		}
	}
	files := func(limit int) func() error {
		return func() error {
			_, err := client.ListFiles(t.Context(), &ListFilesParams{Limit: limit})
			return err
		}
	}
	events := func(limit int) func() error {
		return func() error {
			_, err := client.ListAuditEvents(t.Context(), &ListAuditEventsParams{Limit: limit})
			return err
		}
	}
	wide := strings.Repeat("名", 200)
	for name, test := range map[string]struct {
		call func() error
		want string // the reason of the refusal
	}{
		"account":                   {account(wide, names(32)...), ""},
		"account, long name":        {account(wide+"x", "reader"), "display_name must contain 1 to 200 characters"},
		"account, no name":          {account(" ", "reader"), "display_name must contain 1 to 200 characters"},
		"account, 33 roles":         {account("n", names(33)...), "roles must contain at most 32 unique values"},
		"account, long role":        {account("n", strings.Repeat("名", 128)), ""},
		"account, too long role":    {account("n", strings.Repeat("x", 129)), "roles must contain values of 1 to 128 characters"},
		"account, blank role":       {account("n", ""), "roles must contain values of 1 to 128 characters"},
		"account, spaced role":      {account("n", " reader"), "roles must contain values of 1 to 128 characters"},
		"account, repeated role":    {account("n", "reader", "reader"), "roles must contain unique values"},
		"key":                       {key(wide, "p", ProjectActionProjectRead, ProjectActionFileRead), ""},
		"key, long name":            {key(wide+"x", "p"), "name must contain 1 to 200 characters"},
		"key, no name":              {key("", "p"), "name must contain 1 to 200 characters"},
		"key, no account":           {key("n", " "), "principal_id is required"},
		"key, repeated action":      {key("n", "p", ProjectActionProjectRead, ProjectActionProjectRead), "actions must contain unique values"},
		"key, unknown action":       {key("n", "p", "unknown:action"), `actions contains unrecognized value "unknown:action"`},
		"budget":                    {budget(wide, "k"), ""},
		"budget, long name":         {budget(wide+"x", "k"), "name must contain 1 to 200 characters"},
		"budget, blank idempotency": {budget("n", " "), "idempotency key"},
		"page":                      {page(100, strings.Repeat("c", 1024)), ""},
		"page, first":               {page(1, ""), ""},
		"page, 101":                 {page(101, ""), "limit must be between 1 and 100"},
		"page, negative":            {page(-1, ""), "limit must be between 1 and 100"},
		"page, blank cursor":        {page(0, " "), "cursor must contain 1 to 1024 bytes"},
		"page, long cursor":         {page(0, strings.Repeat("c", 1025)), "cursor must contain 1 to 1024 bytes"},
		"files":                     {files(100), ""},
		"files, 101":                {files(101), "limit must be between 1 and 100"},
		"files, negative":           {files(-1), "limit must be between 1 and 100"},
		"events":                    {events(100), ""},
		"events, 101":               {events(101), "limit must be between 1 and 100"},
		"events, negative":          {events(-1), "limit must be between 1 and 100"},
	} {
		sent = 0
		err := test.call()
		if test.want == "" && sent == 0 {
			t.Errorf("%s: not sent, %v", name, err)
		}
		if test.want != "" && (sent != 0 || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
}
