package v1

import (
	"slices"
	"strings"
	"testing"
)

const completeResponse = `{
	"protocol_version": "v1", "id": "int_1", "status": "completed", "created_at": "2026-07-11T12:00:00Z",
	"requested_model": "m", "resolved_provider": "openai", "resolved_model": "openai/m",
	"output": [{"id": "a", "type": "message", "message": {"role": "assistant", "content": [{"type": "output_text", "text": "x"}]}}],
	"continuation": {"token": "t", "provider": "openai", "resolved_model": "m"},
	"usage": {"completeness": "partial", "missing": ["images"], "provider_raw": 1, "records": [
		{"dimension": "tokens.input.text", "quantity": "1.5", "unit": "token", "billable": true, "source": "provider_reported"},
		{"dimension": "tokens.output.text", "quantity": "0", "unit": "token", "billable": false, "source": "estimated"}]},
	"cost": {"currency": "USD", "total": "0.30", "completeness": "complete", "line_items": [
		{"dimension": "x", "quantity": "1", "unit": "token", "rate": "0.1", "rate_unit": "token", "amount": "0.1", "rate_card_id": "r"},
		{"dimension": "y", "quantity": "2", "unit": "token", "rate": "0.1", "rate_unit": "token", "amount": "0.2", "rate_card_id": "r"}]},
	"capabilities_used": ["text"],
	"warnings": [{"code": "slow", "message": "It was slow."}],
	"extensions": [{"provider": "openai", "kind": "note", "data": 1}],
	"transport_extensions": {"sse": 1}
}`

func TestResponseRules(t *testing.T) {
	t.Parallel()

	const call = `{"id": "b", "type": "function_call", "function_call": {"call_id": "c", "index": 0, "name": "f", "arguments": {}}}`
	const hosted = `{"id": "b", "type": "hosted_tool_call", "hosted_tool_call": {"call_id": "c", "tool_name": "f", "arguments": {}}}`
	const approval = `{"id": "b", "type": "mcp_approval_request", "mcp_approval_request": {"approval_id": "c", "server_label": "s", "tool_name": "f", "arguments": {}}}`
	const cut = `[{"id": "a", "type": "message", "status": "incomplete", "message": {"role": "assistant", "content": []}}]`
	checkRules[InteractionResponse](t, "response", "InteractionResponse", completeResponse, []rule{
		{"protocol_version", `"v2"`, "invalid_version"},
		{"id", `"a b"`, "invalid_identifier"},
		{"requested_model", `""`, "required"},
		{"resolved_provider", `""`, "invalid_identifier"},
		{"resolved_model", `""`, "required"},
		{"status", `"queued"`, ""},
		{"status", `"cancelled"`, ""},
		{"status", `"done"`, "invalid_enum"},
		{"output", ``, "required"},
		{"output.0.id", `"a b"`, "invalid_identifier"},
		{"+", `{"output": null, "status": "in_progress"}`, ""},
		{"status", `"requires_action"`, "output action_missing"},
		{"+", `{"status": "requires_action", "output": [` + call + `]}`, ""},
		{"+", `{"status": "requires_action", "output": [` + hosted + `]}`, ""},
		{"+", `{"status": "requires_action", "output": [` + approval + `]}`, ""},
		{"status", `"failed"`, "error required"},
		{"+", `{"status": "failed", "error": {"code": "x", "message": "m"}}`, ""},
		{"+", `{"status": "failed", "error": {"code": "a b", "message": "m"}}`, "error.code invalid_identifier"},
		{"error", `{"code": "x", "message": "m"}`, "forbidden"},
		{"status", `"incomplete"`, "incomplete_details required"},
		{"+", `{"status": "incomplete", "incomplete_details": {"reason": "x"}}`, ""},
		{"+", `{"status": "incomplete", "incomplete_details": {"reason": ""}}`, "incomplete_details.reason required"},
		{"incomplete_details", `{"reason": "x"}`, "forbidden"},
		{"continuation.provider", `""`, "invalid_identifier"},

		{"usage", `{"completeness": "complete"}`, ""},
		{"usage", `{"completeness": "unknown", "missing": ["all"]}`, ""},
		{"usage.completeness", `"some"`, "invalid_enum"},
		{"usage.completeness", `"complete"`, "usage.missing conflict"},
		{"usage.missing", ``, "required"},
		{"usage.missing", `["x", "x"]`, "usage.missing.1 duplicate"},
		{"usage.records.0.dimension", `""`, "required"},
		{"usage.records.0.quantity", `"-1"`, "invalid_decimal"},
		{"usage.records.0.quantity", `"1e3"`, "invalid_decimal"},
		{"usage.records.0.quantity", `"01"`, "invalid_decimal"},
		{"usage.records.0.quantity", `"1."`, "invalid_decimal"},
		{"usage.records.0.unit", `"mile"`, "invalid_enum"},
		{"usage.records.0.source", `"measured"`, ""},
		{"usage.records.0.source", `"guess"`, "invalid_enum"},
		{"usage.records.1", `{"dimension": "tokens.input.text", "quantity": "1.5", "unit": "token", "billable": false, "source": "provider_reported"}`, ""},

		{"cost", ``, ""},
		{"cost", `{"currency": "USD", "completeness": "partial", "missing": ["x"]}`, ""},
		{"cost", `{"currency": "USD", "completeness": "unknown", "missing": ["x"]}`, ""},
		{"cost", `{"currency": "USD", "completeness": "complete", "total": "1"}`, ""},
		{"cost.currency", `"usd"`, "invalid_currency"},
		{"cost.completeness", `"some"`, "invalid_enum, cost.missing required"},
		{"cost.completeness", `"partial"`, "cost.missing required"},
		{"cost.missing", `["x"]`, "conflict"},
		{"cost", `{"currency": "USD", "completeness": "partial", "missing": ["x", "x"]}`, "cost.missing.1 duplicate"},
		{"cost.total", ``, "required"},
		{"cost.total", `"x"`, "invalid_decimal"},
		{"cost.total", `"0.3"`, ""},
		{"cost.line_items.0.dimension", `""`, "required"},
		{"cost.line_items.0.quantity", `"x"`, "invalid_decimal"},
		{"cost.line_items.0.rate", `"x"`, "invalid_decimal"},
		{"cost.line_items.0.amount", `"x"`, "invalid_decimal"},
		{"cost.line_items.0.unit", `""`, "required"},
		{"cost.line_items.0.rate_unit", `""`, "required"},
		{"cost.line_items.0.rate_card_id", `""`, "required"},

		{"capabilities_used", `["x", "x"]`, "capabilities_used.1 duplicate"},
		{"warnings.0.code", `"a b"`, "invalid_identifier"},
		{"warnings.0.message", `""`, "required"},
		{"extensions.0.kind", `""`, "invalid_identifier"},
		{"transport_extensions", `{"Upper": 1}`, "transport_extensions.Upper invalid_namespace"},
	}, []rule{
		{"created_at", `"0001-01-01T00:00:00Z"`, "required"},
		{"output", `[` + call + `, ` + call + `]`, "output.1.id duplicate"},
		{"+", `{"status": "incomplete", "incomplete_details": {"reason": " "}}`, "incomplete_details.reason required"},
		{"warnings.0.message", `" "`, "required"},
		{"usage.records.1", `{"dimension": "tokens.input.text", "quantity": "1", "unit": "token", "billable": true, "source": "provider_reported"}`, "duplicate"},
		{"cost.total", `"0.31"`, "sum_mismatch"},
	})

	// The gateway sends no empty message. But a client that puts the events of a broken
	// stream together can get one.
	broken := rule{at: "+", value: `{"status": "incomplete", "incomplete_details": {"reason": "x"}, "output": ` + cut + `}`}
	if problems, _ := judge[InteractionResponse](t, "response", "InteractionResponse", completeResponse, broken); problems != "" {
		t.Errorf("an incomplete message without content: %s", problems)
	}
}

func TestEventRules(t *testing.T) {
	t.Parallel()

	const (
		text     = `{"id": "i", "type": "message", "message": {"role": "assistant", "content": [{"type": "output_text", "text": "x"}]}}`
		empty    = `{"id": "i", "type": "message", "message": {"role": "assistant", "content": []}}`
		listed   = `{"id": "i", "type": "mcp_list_tools", "mcp_list_tools": {"server_label": "s", "tools": []}}`
		request  = `{"id": "i", "type": "mcp_approval_request", "mcp_approval_request": {"approval_id": "a", "server_label": "s", "tool_name": "f", "arguments": {}}}`
		resolved = `{"id": "i", "type": "mcp_approval_response", "mcp_approval_response": {"approval_id": "a", "approved": true}}`
		called   = `{"id": "i", "type": "mcp_call", "mcp_call": {"call_id": "c", "server_label": "s", "tool_name": "f", "arguments": {}}}`
		calling  = `{"id": "i", "type": "mcp_call", "mcp_call": {"call_id": "c", "server_label": "s", "tool_name": "f", "arguments": null}}`
		asking   = `{"id": "i", "type": "mcp_approval_request", "mcp_approval_request": {"approval_id": "a", "server_label": "s", "tool_name": "f", "arguments": null}}`
		hosted   = `{"id": "i", "type": "hosted_tool_call", "hosted_tool_call": {"call_id": "c", "tool_name": "f", "arguments": null}}`
		acting   = `{"id": "i", "type": "computer_action", "computer_action": {"call_id": "c", "action": null}}`
		function = `{"id": "i", "type": "function_call", "function_call": {"call_id": "c", "index": 0, "name": "f", "arguments": null}}`
	)
	state := func(status string) string { return `"state": {"status": "` + status + `"}` }
	item := func(item string) string { return `"item_id": "i", "output_index": 0, "item": ` + item }
	failure := `"error": {"code": "x", "message": "m"}`
	with := func(rules []rule, more ...rule) []rule { return slices.Concat(rules, more) }
	const delta = `"item_id": "i", "output_index": 0, "content_index": 0, "delta": "x"`
	noItem := []rule{{"item", ``, "+ payload_mismatch, required"}, {"item_id", ``, "id_mismatch"}, {"item.id", `"a b"`, "invalid_identifier, item_id id_mismatch"}}
	otherItem := with(noItem, rule{"item", text, "item.type type_mismatch"})
	noDelta := []rule{{"delta", ``, "+ payload_mismatch, required"}, {"delta", `""`, ""}, {"item_id", ``, "invalid_identifier"}}

	for kind, test := range map[string]struct {
		payload string
		rules   []rule
	}{
		"interaction.created": {
			`"provider": "openai", "model": "openai/m", "state": {"status": "created", "requested_model": "m", "resolved_provider": "openai", "resolved_model": "openai/m", "created_at": "2026-07-11T12:00:00Z"}`,
			[]rule{
				{"state.requested_model", ``, "state required"}, {"state.resolved_model", ``, "model identity_mismatch, state required"},
				{"state.resolved_provider", ``, "provider identity_mismatch, invalid_identifier"}, {"state.created_at", ``, "required"},
			},
		},
		"interaction.queued":          {state("queued"), nil},
		"interaction.in_progress":     {state("in_progress"), nil},
		"interaction.requires_action": {state("requires_action"), nil},
		"interaction.completed": {state("completed"), []rule{
			{"state.status", `"done"`, "status_mismatch, invalid_enum"},
			{"state.incomplete_details", `{"reason": "x"}`, "forbidden"},
		}},
		"interaction.incomplete": {`"state": {"status": "incomplete", "incomplete_details": {"reason": "x"}}`, []rule{
			{"state.incomplete_details", ``, "required"}, {"state.incomplete_details.reason", `""`, "state.incomplete_details required"},
		}},
		"interaction.cancelled": {state("cancelled"), nil},
		"interaction.failed": {state("failed") + ", " + failure, []rule{
			{"error", ``, "+ payload_mismatch, required"}, {"error.code", `"a b"`, "invalid_identifier"},
		}},
		"output_item.added": {item(empty), with(noItem, rule{"item", text, ""},
			rule{"item", function, ""}, rule{"item", calling, ""}, rule{"item", asking, ""}, rule{"item", hosted, ""}, rule{"item", acting, ""},
			rule{"item", strings.Replace(calling, "null", "[]", 1), "item.mcp_call.arguments invalid_json_object"},
			rule{"item", strings.Replace(asking, "null", "[]", 1), "item.mcp_approval_request.arguments invalid_json_object"},
			rule{"item", strings.Replace(hosted, "null", "[]", 1), "item.hosted_tool_call.arguments invalid_json_object"},
			rule{"item", strings.Replace(acting, "null", "[]", 1), "item.computer_action.action invalid_json_object"},
		)},
		"output_item.completed": {item(text), with(noItem, rule{"item", empty, "item.message.content required"},
			rule{"item", calling, "item.mcp_call.arguments invalid_json_object"}, rule{"item", asking, "item.mcp_approval_request.arguments invalid_json_object"},
			rule{"item", hosted, "item.hosted_tool_call.arguments invalid_json_object"}, rule{"item", acting, "item.computer_action.action invalid_json_object"},
			rule{"item", function, "item.function_call.arguments invalid_json_object"},
		)},
		"content_part.added":      {`"item_id": "i", "output_index": 0, "content_index": 0, "part": {"type": "output_text", "text": ""}`, []rule{{"part", ``, "+ payload_mismatch, required"}, {"part.type", `"smell"`, "invalid_enum"}, {"item_id", ``, "invalid_identifier"}}},
		"content_part.completed":  {`"item_id": "i", "output_index": 0, "content_index": 0, "part": {"type": "output_text", "text": "x"}`, []rule{{"part", ``, "+ payload_mismatch, required"}, {"part.type", `"smell"`, "invalid_enum"}, {"item_id", ``, "invalid_identifier"}}},
		"text.delta":              {delta, noDelta},
		"refusal.delta":           {delta, noDelta},
		"reasoning_summary.delta": {delta, noDelta},
		"function_arguments.delta": {`"item_id": "i", "output_index": 0, "tool_call_index": 0, "delta": "x"`, with(noDelta, rule{"tool_call_index", `1`, ""},
			rule{"tool_call_index", `-1`, "+ out_of_range"}, rule{"output_index", `-1`, "+ out_of_range"})},
		"audio.delta": {`"item_id": "i", "output_index": 0, "content_index": 0, "blob_delta": {"sequence": 0, "data": "aA=="}`, []rule{
			{"blob_delta", ``, "+ payload_mismatch, required"}, {"blob_delta.data", `""`, "required"}, {"item_id", ``, "invalid_identifier"},
			{"output_index", `1`, ""}, {"content_index", `1`, ""}, {"content_index", `-1`, "+ out_of_range"}, {"tool_call_index", `1`, "+ unexpected_index"},
		}},
		"mcp.tools.listed":       {item(listed), otherItem},
		"mcp.approval.requested": {item(request), with(otherItem, rule{"item", asking, "item.mcp_approval_request.arguments invalid_json_object"})},
		"mcp.approval.resolved":  {item(resolved), otherItem},
		"mcp.call.started":       {item(calling), with(otherItem, rule{"item", called, ""})},
		"mcp.call.completed":     {item(called), with(otherItem, rule{"item", calling, "item.mcp_call.arguments invalid_json_object"})},
		"mcp.call.failed":        {item(called), otherItem},
		"continuation.updated": {`"continuation": {"token": "t", "provider": "openai", "resolved_model": "m"}`, []rule{
			{"continuation", ``, "+ payload_mismatch, required"}, {"continuation.token", `""`, "required"},
		}},
		"usage.delta": {`"usage": {"completeness": "complete"}`, []rule{{"usage", ``, "+ payload_mismatch, required"}, {"usage.completeness", `"partial"`, "usage.missing required"}}},
		"usage.final": {`"usage": {"completeness": "complete"}`, []rule{{"usage", ``, "+ payload_mismatch, required"}, {"output_index", `1`, "+ unexpected_index"}}},
		"warning":     {`"warning": {"code": "x", "message": "m"}`, []rule{{"warning", ``, "+ payload_mismatch, required"}, {"warning.code", `"a b"`, "invalid_identifier"}}},
		"provider_extension": {`"extension": {"provider": "openai", "kind": "note", "data": 1}`, []rule{
			{"extension", ``, "+ payload_mismatch, required"}, {"extension.kind", `""`, "invalid_identifier"},
		}},
		"error": {failure, []rule{{"error", ``, "+ payload_mismatch, required"}, {"error.message", `""`, "required"}}},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rules := with(test.rules,
				rule{"protocol_version", `"v2"`, "invalid_version"},
				rule{"id", `"a b"`, "invalid_identifier"},
				rule{"interaction_id", `"a b"`, "invalid_identifier"},
				rule{"warning", `{"code": "y", "message": "m"}`, "+ payload_mismatch"},
			)
			if kind == "warning" {
				rules[len(rules)-1] = rule{"delta", `"x"`, "+ payload_mismatch"}
			}
			if status, lifecycle := strings.CutPrefix(kind, "interaction."); lifecycle {
				// The state in the event has the status that its type names.
				other, mismatch := "queued", "state.status status_mismatch"
				switch status {
				case "queued":
					other = "in_progress"
				case "created":
					mismatch += ", provider identity_mismatch, model identity_mismatch"
				}
				rules = append(rules, rule{"state", ``, "+ payload_mismatch, required"}, rule{"state", `{"status": "` + other + `"}`, mismatch})
			}
			checkRules[Event](t, "event", "CanonicalEvent",
				`{"protocol_version": "v1", "id": "e", "sequence": 1, "type": "`+kind+`", "timestamp": "2026-07-11T12:00:00Z", "interaction_id": "int_1", `+test.payload+`}`,
				rules, []rule{{"timestamp", `"0001-01-01T00:00:00Z"`, "required"}})
		})
	}
}
