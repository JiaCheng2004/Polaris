package evaluation

import (
	"net/http"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/store"
)

func TestProjects(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	if len(g.list("/v1/projects")) != 0 {
		t.Fatal("a new database has projects")
	}
	created := g.create("/v1/projects", document{"name": " Search ", "description": " Finds things. "})
	g.want(created, document{"name": "Search", "description": "Finds things."}, "id", "created_at")
	if id := created["id"].(string); !strings.HasPrefix(id, "proj_") {
		t.Errorf("id = %s", id)
	}
	g.want(g.create("/v1/projects", project), project, "id", "created_at")
	long := document{"name": strings.Repeat("n", 256), "description": strings.Repeat("界", maxDescriptionChars)}
	g.want(g.create("/v1/projects", long), long, "id", "created_at")

	for name, test := range map[string]struct {
		body        any
		code, param string
	}{
		"no name":            {document{}, "missing_name", "name"},
		"blank name":         {document{"name": " "}, "missing_name", "name"},
		"long name":          {document{"name": strings.Repeat("n", 257)}, "invalid_name", "name"},
		"control characters": {document{"name": "a\x00b"}, "invalid_name", "name"},
		"long description":   {document{"name": "x", "description": strings.Repeat("d", maxDescriptionChars+1)}, "invalid_description", "description"},
		"NUL in description": {document{"name": "x", "description": "a\x00b"}, "invalid_description", "description"},
		"unknown field":      {document{"name": "x", "owner": "me"}, "invalid_json", "owner"},
		"wrong type":         {document{"name": 1}, "invalid_json", "name"},
		"no JSON":            {"{", "invalid_json", ""},
	} {
		t.Log(name)
		g.refuses(g.do(http.MethodPost, "/v1/projects", test.body), http.StatusBadRequest, test.code, test.param)
	}
	g.refuses(g.do(http.MethodGet, "/v1/projects?include_archived=maybe", nil), http.StatusBadRequest, "invalid_include_archived", "include_archived")
	if all := g.list("/v1/projects?include_archived=true"); len(all) != 3 {
		t.Errorf("projects = %s", text(all))
	}
}

func TestPolicies(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	id := g.project()
	minimal := document{"project_id": id, "name": "Default"}
	g.want(g.create("/v1/policies", minimal), with(minimal, "allowed_models", []string{"*"}), "id", "created_at")
	full := document{
		"project_id": id, "name": "Chat only", "description": "No media.",
		"allowed_models": []string{"openai/*", " default-chat ", "openai/*"}, "allowed_modalities": []string{"chat", "chat"},
		"allowed_toolsets": []string{"ts_1"}, "allowed_mcp_bindings": []string{"mcp_1"},
	}
	want := with(with(full, "allowed_models", []string{"openai/*", "default-chat"}), "allowed_modalities", []string{"chat"})
	g.want(g.create("/v1/policies", full), want, "id", "created_at")

	if all := g.list("/v1/policies?project_id=" + id); len(all) != 2 {
		t.Errorf("policies = %s", text(all))
	}
	if all := g.list("/v1/policies?project_id=other"); len(all) != 0 {
		t.Errorf("policies of another project = %s", text(all))
	}
	g.refuses(g.do(http.MethodGet, "/v1/policies?project_id=%00", nil), http.StatusBadRequest, "invalid_project_id", "project_id")
	g.refuses(g.do(http.MethodPost, "/v1/policies", with(minimal, "description", "\x00")), http.StatusBadRequest, "invalid_description", "description")
	refusesScopes(g, "/v1/policies", minimal)
	refusesProjects(g, "/v1/policies", minimal)
}

// refusesScopes checks that no broken list can permit more than the caller wrote.
func refusesScopes(g *gateway, path string, valid document) {
	g.t.Helper()
	for name, test := range map[string]struct {
		value any
		code  string
	}{
		"allowed_models":       {[]string{""}, "invalid_allowed_models"},
		"allowed_modalities":   {[]string{"smell"}, "invalid_allowed_modality"},
		"allowed_toolsets":     {[]string{"ts", " "}, "invalid_allowed_toolsets"},
		"allowed_mcp_bindings": {[]string{"a\x00"}, "invalid_allowed_mcp_bindings"},
	} {
		g.refuses(g.do(http.MethodPost, path, with(valid, name, test.value)), http.StatusBadRequest, test.code, name)
	}
	for _, name := range []string{"allowed_models", "allowed_modalities"} {
		g.refuses(g.do(http.MethodPost, path, with(valid, name, []string{})), http.StatusBadRequest, "invalid_"+name, name)
	}
}

func refusesProjects(g *gateway, path string, valid document) {
	g.t.Helper()
	g.refuses(g.do(http.MethodPost, path, with(valid, "project_id", "proj_unknown")), http.StatusBadRequest, "unknown_project", "project_id")
	g.refuses(g.do(http.MethodPost, path, with(valid, "project_id", "")), http.StatusBadRequest, "missing_project_id", "project_id")
	g.refuses(g.do(http.MethodPost, path, with(valid, "name", "")), http.StatusBadRequest, "missing_name", "name")
	g.refuses(g.do(http.MethodPost, path, "[]"), http.StatusBadRequest, "invalid_json", "")
}

func TestBudgets(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	id := g.project()
	body := document{"project_id": id, "name": "Limit", "mode": "hard", "limit_usd": 2.5}
	want := document{
		"project_id": id, "name": "Limit", "mode": "hard", "window": "monthly",
		"limit_usd": 2.5, "limit_requests": 0, "limit_file_bytes": 0, "limit_file_count": 0,
	}
	g.want(g.create("/v1/budgets", body), want, "id", "created_at")
	for _, name := range []string{"limit_requests", "limit_file_bytes", "limit_file_count"} {
		g.create("/v1/budgets", document{"project_id": id, "name": name, "mode": "soft", name: 1, "window": "daily"})
	}
	if all := g.list("/v1/budgets?project_id=" + id); len(all) != 4 {
		t.Errorf("budgets = %s", text(all))
	}
	g.refuses(g.do(http.MethodGet, "/v1/budgets?project_id=%00", nil), http.StatusBadRequest, "invalid_project_id", "project_id")

	for name, test := range map[string]struct {
		field string
		value any
		code  string
		param string
	}{
		"mode":           {"mode", "firm", "invalid_mode", "mode"},
		"no mode":        {"mode", "", "invalid_mode", "mode"},
		"window":         {"window", "weekly", "invalid_window", "window"},
		"no limit":       {"limit_usd", 0, "missing_limit", ""},
		"negative":       {"limit_usd", -1, "invalid_limit", ""},
		"negative count": {"limit_file_count", -1, "invalid_limit", ""},
		"negative bytes": {"limit_file_bytes", -1, "invalid_limit", ""},
		"negative calls": {"limit_requests", -1, "invalid_limit", ""},
	} {
		t.Log(name)
		g.refuses(g.do(http.MethodPost, "/v1/budgets", with(body, test.field, test.value)), http.StatusBadRequest, test.code, test.param)
	}
	refusesProjects(g, "/v1/budgets", body)
}

func TestTools(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	body := document{"name": "Echo", "implementation": "echo"}
	want := document{"name": "Echo", "implementation": "echo", "enabled": true, "input_schema": `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`}
	g.want(g.create("/v1/tools", body), want, "id", "created_at")
	g.want(g.create("/v1/tools", with(with(with(body, "input_schema", nil), "enabled", true), "name", "Null")), with(want, "name", "Null"), "id", "created_at")
	g.refuses(g.do(http.MethodPost, "/v1/tools", body), http.StatusConflict, "resource_conflict", "name")
	own := document{"name": "Own", "implementation": "echo", "input_schema": document{"type": "object"}, "enabled": false, "description": "Repeats."}
	g.want(g.create("/v1/tools", own), with(own, "input_schema", `{"type":"object"}`), "id", "created_at")
	untyped := with(own, "input_schema", document{"required": []any{"text"}})
	g.want(g.create("/v1/tools", with(untyped, "name", "Untyped")), with(with(own, "name", "Untyped"), "input_schema", `{"type":"object","required":["text"]}`), "id", "created_at")

	for name, test := range map[string]struct {
		field string
		value any
		code  string
	}{
		"no name":                {"name", "", "missing_name"},
		"description":            {"description", "\x00", "invalid_description"},
		"no implementation":      {"implementation", "", "missing_implementation"},
		"unknown implementation": {"implementation", "shell", "unknown_tool_implementation"},
		"schema":                 {"input_schema", "text", "invalid_input_schema"},
		"boolean schema":         {"input_schema", true, "invalid_input_schema"},
		"schema for a text":      {"input_schema", document{"type": "string"}, "invalid_input_schema"},
		"wrong type":             {"enabled", "yes", "invalid_json"},
	} {
		t.Log(name)
		g.refuses(g.do(http.MethodPost, "/v1/tools", with(body, test.field, test.value)), http.StatusBadRequest, test.code, test.field)
	}
}

func TestToolsets(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	tool := func(name string) any {
		return g.create("/v1/tools", document{"name": name, "implementation": "echo"})["id"]
	}
	echo, again, sum := tool("Echo"), tool("echo"), tool("sum")
	body := document{"name": "Basics", "description": "Two tools.", "tool_ids": []any{echo, sum, echo}}
	g.want(g.create("/v1/toolsets", body), with(body, "tool_ids", []any{echo, sum}), "id", "created_at")
	g.refuses(g.do(http.MethodPost, "/v1/toolsets", body), http.StatusConflict, "resource_conflict", "name")

	for name, test := range map[string]struct {
		field string
		value any
		code  string
	}{
		"no name":     {"name", "", "missing_name"},
		"description": {"description", "\x00", "invalid_description"},
		"no tools":    {"tool_ids", []any{}, "missing_tool_ids"},
		"empty ID":    {"tool_ids", []any{""}, "invalid_tool_ids"},
		"same name":   {"tool_ids", []any{echo, again}, "invalid_tool_ids"},
		"unknown":     {"tool_ids", []any{echo, "tool_unknown"}, "unknown_tool"},
		"wrong type":  {"tool_ids", "all", "invalid_json"},
	} {
		t.Log(name)
		g.refuses(g.do(http.MethodPost, "/v1/toolsets", with(body, test.field, test.value)), http.StatusBadRequest, test.code, test.field)
	}
}

func TestMCPBindings(t *testing.T) {
	g := newGateway(t, config.AuthModeVirtualKeys)
	tool := g.create("/v1/tools", document{"name": "echo", "implementation": "echo"})["id"]
	set := g.create("/v1/toolsets", document{"name": "Basics", "tool_ids": []any{tool}})["id"]
	local := document{"name": "Local", "kind": "local_toolset", "toolset_id": set}
	g.want(g.create("/v1/mcp/bindings", local), with(with(local, "enabled", true), "headers_configured", false), "id", "created_at")
	enabled := with(with(local, "name", "Enabled"), "enabled", true)
	g.want(g.create("/v1/mcp/bindings", enabled), with(enabled, "headers_configured", false), "id", "created_at")
	proxy := document{"name": "Remote", "kind": "upstream_proxy", "upstream_url": "https://tools.example/mcp", "enabled": false}
	g.want(g.create("/v1/mcp/bindings", proxy), with(proxy, "headers_configured", false), "id", "created_at")

	g.refuses(g.do(http.MethodPost, "/v1/mcp/bindings", proxy), http.StatusConflict, "resource_conflict", "name")

	proxy["name"] = "Private"
	secret := g.do(http.MethodPost, "/v1/mcp/bindings", with(proxy, "headers", document{"Authorization": "Bearer top-secret"}))
	created := g.decode(secret)
	g.want(created, with(proxy, "headers_configured", true), "id", "created_at")
	if shown := secret.Body.String() + text(g.list("/v1/mcp/bindings")) + text(g.db.events); strings.Contains(shown, "top-secret") {
		t.Errorf("the credential is shown: %s", shown)
	}
	stored, err := g.db.GetMCPBinding(t.Context(), created["id"].(string))
	if err != nil || stored.HeadersJSON != `{"Authorization":"Bearer top-secret"}` {
		t.Errorf("binding = %+v, %v", stored, err)
	}

	for name, test := range map[string]struct {
		body        document
		code, param string
	}{
		"no name":              {with(local, "name", ""), "missing_name", "name"},
		"kind":                 {with(local, "kind", "magic"), "invalid_kind", "kind"},
		"no toolset":           {with(local, "toolset_id", ""), "missing_toolset_id", "toolset_id"},
		"unknown toolset":      {with(local, "toolset_id", "ts_unknown"), "unknown_toolset", "toolset_id"},
		"local with URL":       {with(local, "upstream_url", "https://tools.example"), "invalid_binding", ""},
		"local with headers":   {with(local, "headers", document{"X-Key": "1"}), "invalid_binding", ""},
		"no URL":               {with(proxy, "upstream_url", " "), "missing_upstream_url", "upstream_url"},
		"credentials in URL":   {with(proxy, "upstream_url", "https://a:b@tools.example"), "invalid_upstream_url", "upstream_url"},
		"proxy with toolset":   {with(proxy, "toolset_id", set), "invalid_binding", "toolset_id"},
		"header of connection": {with(proxy, "headers", document{"host": "x"}), "invalid_upstream_headers", "headers"},
		"wrong type":           {with(proxy, "headers", []string{}), "invalid_json", "headers"},
	} {
		t.Log(name)
		g.refuses(g.do(http.MethodPost, "/v1/mcp/bindings", test.body), http.StatusBadRequest, test.code, test.param)
	}

	for headers, want := range map[string]bool{"": false, "{}": false, "null": false, `{"a":"b"}`: true} {
		if got := describeBinding(store.MCPBinding{HeadersJSON: headers}).HeadersConfigured; got != want {
			t.Errorf("headers %q configured = %t", headers, got)
		}
	}
}
