package middleware

import (
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/mcp"
)

func TestToolAccessNeedsAGrant(t *testing.T) {
	t.Parallel()

	restricted := AuthContext{
		AllowedMCPBindings: everything(), PolicyMCPBindings: []string{"binding-1"},
		AllowedToolsets: everything(), PolicyToolsets: []string{"toolset-1"},
	}
	tests := []struct {
		name              string
		auth              AuthContext
		binding, toolset  string
		mayBind, mayTools bool
	}{
		{"nothing granted", AuthContext{}, "binding-1", "toolset-1", false, false},
		{"a token without scopes", authContextFromClaims(mcp.Claims{Subject: "user-1"}), "binding-1", "toolset-1", false, false},
		{"a token for one of each", authContextFromClaims(mcp.Claims{Scopes: []string{"profile", "mcp:binding:binding-1", "mcp:toolset:toolset-1"}}), "binding-1", "toolset-1", true, true},
		{"another one", authContextFromClaims(mcp.Claims{Scopes: []string{"mcp:binding:binding-1", "mcp:toolset:toolset-1"}}), "binding-2", "toolset-2", false, false},
		{"a token for all", authContextFromClaims(mcp.Claims{Scopes: []string{"mcp"}}), "binding-1", "toolset-1", true, true},
		{"no ID", AuthContext{AllowedMCPBindings: everything(), AllowedToolsets: everything()}, "", " ", false, false},
		{"allowed by the policy", restricted, "Binding-1", "toolset-1", true, true},
		{"not allowed by the policy", restricted, "binding-2", "toolset-2", false, false},
	}
	for _, test := range tests {
		if got := test.auth.AllowsMCPBinding(test.binding); got != test.mayBind {
			t.Errorf("%s: AllowsMCPBinding(%q) = %t", test.name, test.binding, got)
		}
		if got := test.auth.AllowsToolset(test.toolset); got != test.mayTools {
			t.Errorf("%s: AllowsToolset(%q) = %t", test.name, test.toolset, got)
		}
	}
}
