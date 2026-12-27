package v1

import (
	"strings"
	"testing"
)

const completeRequest = `{
	"protocol_version": "v1", "model": "openai/gpt-test",
	"instructions": [{"type": "input_text", "text": "Be brief."}],
	"input": [
		{"id": "user", "type": "message", "status": "completed", "message": {"role": "user", "content": [
			{"type": "input_text", "text": "Hello"},
			{"type": "input_image", "blob": {"source": "url", "url": "https://example.com/a.png"}},
			{"type": "input_file", "blob": {"source": "inline", "data": "aGVsbG8=", "media_type": "text/plain", "size_bytes": 5,
				"sha256": "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"}},
			{"type": "input_file", "blob": {"source": "file", "file_id": "pl_file_1"}},
			{"type": "input_file", "blob": {"source": "provider_file", "provider": "openai", "provider_file_id": "file-1"}},
			{"type": "provider_extension", "provider_extension": {"provider": "openai", "kind": "note", "data": 1}}]}},
		{"id": "assistant", "type": "message", "message": {"role": "assistant", "content": [
			{"type": "output_text", "text": ""},
			{"type": "citation", "citation": {"uri": "https://example.com", "start_index": 0, "end_index": 5}},
			{"type": "annotation", "annotation": {"kind": "note", "data": null}},
			{"type": "safety_result", "safety_result": {"category": "violence", "action": "allow", "score": 0.5}}]}},
		{"id": "system", "type": "message", "message": {"role": "system", "content": [{"type": "input_text", "text": "Be kind."}]}},
		{"id": "call", "type": "function_call", "function_call": {"call_id": "c1", "index": 0, "name": "lookup", "arguments": {}}},
		{"id": "result", "type": "function_result", "function_result": {"call_id": "c1", "content": [{"type": "input_text", "text": "x"}]}},
		{"id": "tools", "type": "mcp_list_tools", "mcp_list_tools": {"server_label": "calendar", "tools": [{"name": "read", "input_schema": {}}]}},
		{"id": "ask", "type": "mcp_approval_request", "mcp_approval_request": {"approval_id": "a1", "server_label": "calendar", "tool_name": "write", "arguments": {}}},
		{"id": "answer", "type": "mcp_approval_response", "mcp_approval_response": {"approval_id": "a1", "approved": false, "reason": "no"}},
		{"id": "mcp", "type": "mcp_call", "mcp_call": {"call_id": "c2", "server_label": "calendar", "tool_name": "read", "arguments": {},
			"output": [{"type": "input_text", "text": "x"}], "error": {"code": "failed", "message": "It failed.", "details": 1}}},
		{"id": "hosted", "type": "hosted_tool_call", "hosted_tool_call": {"call_id": "c3", "tool_name": "web_search", "arguments": {}}},
		{"id": "found", "type": "hosted_tool_result", "hosted_tool_result": {"call_id": "c3", "content": [{"type": "input_text", "text": "x"}]}},
		{"id": "click", "type": "computer_action", "computer_action": {"call_id": "c4", "action": {}}},
		{"id": "clicked", "type": "computer_result", "computer_result": {"call_id": "c4", "content": [{"type": "input_text", "text": "x"}]}},
		{"id": "code", "type": "code_execution", "code_execution": {"call_id": "c5", "language": "go", "code": "x"}},
		{"id": "ran", "type": "code_result", "code_result": {"call_id": "c5", "exit_code": 0, "assets": [{"source": "file", "file_id": "pl_file_1"}]}},
		{"id": "extension", "type": "provider_extension", "provider_extension": {"provider": "openai", "kind": "note", "data": 1}}],
	"tools": [
		{"type": "function", "function": {"name": "lookup", "input_schema": {}}},
		{"type": "mcp", "mcp": {"server_label": "calendar", "server_url": "https://mcp.example.com", "auth_ref": "secret",
			"allowed_tools": ["read"], "denied_tools": ["write"], "approval": "always", "execution": "gateway"}},
		{"type": "provider", "provider": {"provider": "openai", "name": "web_search", "config": {}}}],
	"tool_choice": {"mode": "named", "type": "function", "name": "lookup"},
	"output": {"modalities": ["text", "image", "audio", "video"],
		"text": {"format": "json_schema", "name": "answer", "schema": {}, "strict": true},
		"image": {"media_type": "image/png", "width": 1, "height": 1},
		"audio": {"media_type": "audio/wav", "sample_rate": 1, "channels": 1},
		"video": {"media_type": "video/mp4", "width": 1, "height": 1, "fps": 1}},
	"generation": {"temperature": 1, "top_p": 1, "max_output_tokens": 1, "stop": ["x"], "presence_penalty": 0, "frequency_penalty": 0},
	"reasoning": {"mode": "enabled", "effort": "high", "budget_tokens": 1, "summary": "auto"},
	"continuation": {"token": "t", "provider": "openai", "resolved_model": "m", "required_for": ["reasoning"]},
	"execution": {"loss": {"mode": "allow_listed", "accepted_codes": ["x"]}},
	"metadata": {"key": "value"},
	"extensions": {"openai": 1}
}`

func TestRequestRules(t *testing.T) {
	t.Parallel()

	many := func(count int) string {
		members := make([]string, count)
		for index := range members {
			members[index] = `"k` + strings.Repeat("0", index) + `":"v"`
			if index >= 60 {
				members[index] = `"l` + strings.Repeat("0", index-60) + `":"v"`
			}
		}
		return "{" + strings.Join(members, ",") + "}"
	}
	long := func(length int) string { return strings.Repeat("a", length) }

	checkRules[InteractionRequest](t, "request", "InteractionRequest", completeRequest, []rule{
		{"protocol_version", `"v2"`, "invalid_version"},
		{"model", `""`, "required"},
		{"input", ``, ""},
		{"continuation", ``, ""},
		{"+", `{"input": null, "continuation": null}`, "input required"},
		{"instructions.0.text", `""`, "required"},
		{"instructions.0", `{"type": "output_text", "text": "x"}`, "instructions.0.type unsupported_instruction_part"},

		{"+", `{"tools": null, "tool_choice": null}`, ""},
		{"+", `{"tools": null, "tool_choice": {"mode": "none"}}`, ""},
		{"tool_choice", `{"mode": "none"}`, ""},
		{"tool_choice", `{"mode": "auto"}`, ""},
		{"tool_choice", `{"mode": "required"}`, ""},
		{"tool_choice", `{"mode": "named", "type": "mcp", "name": "calendar"}`, ""},
		{"tool_choice", `{"mode": "named", "type": "provider", "name": "web_search"}`, ""},
		{"tool_choice", `{"mode": "always"}`, "tool_choice.mode invalid_enum"},
		{"tool_choice", `{"mode": "auto", "name": "lookup"}`, "conflict"},
		{"tool_choice", `{"mode": "auto", "type": "function"}`, "conflict"},
		{"tool_choice.type", `"other"`, "invalid_enum, tool_type_mismatch"},
		{"tool_choice.name", `"a b"`, "invalid_identifier, unknown_tool"},
		{"tool_choice", `{"mode": "named", "type": "mcp", "name": "a b"}`, "tool_choice.name invalid_identifier, tool_choice.name unknown_tool"},

		{"output.modalities", `[]`, "required, output.text unexpected, output.image unexpected, output.audio unexpected, output.video unexpected"},
		{"output.modalities", `["text", "image", "audio", "video", "text"]`, "output.modalities.4 duplicate"},
		{"output.modalities", `["text", "image", "audio", "video", "smell"]`, "output.modalities.4 invalid_enum"},
		{"output.modalities", `["image", "audio", "video"]`, "output.text unexpected"},
		{"output.modalities", `["text", "audio", "video"]`, "output.image unexpected"},
		{"output.modalities", `["text", "image", "video"]`, "output.audio unexpected"},
		{"output.modalities", `["text", "image", "audio"]`, "output.video unexpected"},
		{"output.text", ``, ""},
		{"output.image", ``, ""},
		{"output.audio", ``, "required"},
		{"output.video", ``, "required"},
		{"output.text", `{"format": "text"}`, ""},
		{"output.text", `{"format": "json_object"}`, ""},
		{"output.text", `{"format": "xml"}`, "output.text.format invalid_enum"},
		{"output.text", `{"format": "text", "name": "x"}`, "conflict"},
		{"output.text", `{"format": "text", "schema": {}}`, "conflict"},
		{"output.text", `{"format": "json_object", "strict": true}`, "conflict"},
		{"output.text.name", ``, "required"},
		{"output.text.schema", ``, "invalid_json"},
		{"output.text.schema", `[]`, "invalid_json_object"},
		{"output.image", `{}`, ""},
		{"output.image.width", ``, "output.image conflict"},
		{"output.image.height", ``, "output.image conflict"},
		{"output.image.width", `-1`, "output.image out_of_range"},
		{"output.image.height", `-1`, "output.image out_of_range"},
		{"output.image.media_type", `"audio/wav"`, "invalid_media_type"},
		{"output.audio", `{"media_type": "audio/wav"}`, ""},
		{"output.audio.media_type", ``, "required"},
		{"output.audio.media_type", `"image/png"`, "invalid_media_type"},
		{"output.audio.sample_rate", `-1`, "output.audio out_of_range"},
		{"output.audio.channels", `-1`, "output.audio out_of_range"},
		{"output.video", `{"media_type": "video/mp4"}`, ""},
		{"output.video.media_type", ``, "required"},
		{"output.video.media_type", `"image/png"`, "invalid_media_type"},
		{"output.video.width", ``, "output.video conflict"},
		{"output.video.height", ``, "output.video conflict"},
		{"output.video.width", `-1`, "output.video out_of_range"},
		{"output.video.height", `-1`, "output.video out_of_range"},
		{"output.video.fps", `-1`, "output.video out_of_range"},

		{"generation", `{}`, ""},
		{"generation", `{"temperature": 0, "top_p": 0, "presence_penalty": -2, "frequency_penalty": -2}`, ""},
		{"generation", `{"temperature": 2, "presence_penalty": 2, "frequency_penalty": 2}`, ""},
		{"generation.temperature", `-0.1`, "out_of_range"},
		{"generation.temperature", `2.1`, "out_of_range"},
		{"generation.top_p", `-0.1`, "out_of_range"},
		{"generation.top_p", `1.1`, "out_of_range"},
		{"generation.max_output_tokens", `0`, "out_of_range"},
		{"generation.presence_penalty", `-2.1`, "out_of_range"},
		{"generation.presence_penalty", `2.1`, "out_of_range"},
		{"generation.frequency_penalty", `-2.1`, "out_of_range"},
		{"generation.frequency_penalty", `2.1`, "out_of_range"},
		{"generation.stop", `["x", "\n", "\n\n"]`, ""},
		{"generation.stop", `["x", "x"]`, "generation.stop.1 duplicate"},
		{"generation.stop.0", `""`, "required"},

		{"reasoning", ``, ""},
		{"reasoning", `{"mode": "auto"}`, ""},
		{"reasoning", `{"mode": "disabled"}`, ""},
		{"reasoning", `{"mode": "disabled", "summary": "none"}`, ""},
		{"reasoning", `{"mode": "disabled", "effort": "low"}`, "conflict"},
		{"reasoning", `{"mode": "disabled", "budget_tokens": 1}`, "conflict"},
		{"reasoning", `{"mode": "disabled", "summary": "auto"}`, "conflict"},
		{"reasoning.mode", `"sometimes"`, "invalid_enum"},
		{"reasoning.effort", `"huge"`, "invalid_enum"},
		{"reasoning.budget_tokens", `0`, "out_of_range"},
		{"reasoning.summary", `"long"`, "invalid_enum"},

		{"continuation.token", `""`, "required"},
		{"continuation.provider", `""`, "invalid_identifier"},
		{"continuation.resolved_model", `""`, "required"},
		{"continuation.required_for", `["x", "x"]`, "continuation.required_for.1 duplicate"},
		{"execution.loss", `{}`, ""},
		{"execution.loss", `{"mode": "error"}`, ""},
		{"execution.loss.mode", `"some"`, "invalid_enum, execution.loss.accepted_codes forbidden"},
		{"execution.loss.mode", `"error"`, "execution.loss.accepted_codes forbidden"},
		{"execution.loss.accepted_codes", ``, "required"},
		{"execution.loss.accepted_codes", `["x", "x"]`, "execution.loss.accepted_codes.1 duplicate"},

		{"metadata", `{"` + long(64) + `": "` + long(1024) + `"}`, ""},
		{"metadata", `{"` + long(65) + `": ""}`, "metadata." + long(65) + " invalid_key"},
		{"metadata", `{"Upper": ""}`, "metadata.Upper invalid_key"},
		{"metadata", `{"": ""}`, "metadata. invalid_key"},
		{"metadata.key", `"` + long(1025) + `"`, "too_long"},
		{"metadata", many(64), ""},
		{"metadata", many(65), "too_many"},
		{"extensions", `{"Upper": 1}`, "extensions.Upper invalid_namespace"},
	}, []rule{
		{"model", `" "`, "required"},
		{"input.1.id", `"user"`, "duplicate"},
		{"tools.1.mcp.server_label", `"lookup"`, "tools.1 duplicate, tool_choice.type tool_type_mismatch"},
		{"tools", ``, "tool_choice tool_missing, tool_choice.name unknown_tool"},
		{"tool_choice.name", `"other"`, "unknown_tool"},
		{"tool_choice.type", `"mcp"`, "tool_type_mismatch"},
		{"output.text.name", `" "`, "required"},
		{"continuation.token", `" "`, "required"},
		{"continuation.resolved_model", `" "`, "required"},
	})
}

func TestToolRules(t *testing.T) {
	t.Parallel()

	// The tool choice of the complete request names the first tool.
	const document = `{"protocol_version": "v1", "model": "m", "continuation": {"token": "t", "provider": "openai", "resolved_model": "m"},
		"output": {"modalities": ["text"]}, "generation": {}, "execution": {"loss": {}}, "tools": [
			{"type": "function", "function": {"name": "lookup", "input_schema": {}}},
			{"type": "mcp", "mcp": {"server_label": "calendar", "server_url": "https://mcp.example.com", "auth_ref": "secret",
				"allowed_tools": ["read"], "denied_tools": ["write"], "approval": "always", "execution": "gateway"}},
			{"type": "provider", "provider": {"provider": "openai", "name": "web_search", "config": {}}}]}`
	checkRules[InteractionRequest](t, "request", "InteractionRequest", document, []rule{
		{"tools.0.type", `"other"`, "invalid_enum"},
		{"tools.0.type", `"mcp"`, "tools.0.mcp required"},
		{"tools.0.type", `"provider"`, "tools.0.provider required"},
		{"tools.1.type", `"function"`, "tools.1.function required"},
		{"tools.0.function", ``, "tools.0 one_of, required"},
		{"tools.0.provider", `{"provider": "openai", "name": "x"}`, "tools.0 one_of"},
		{"tools.0.function.name", `"a/b"`, "invalid_identifier"},
		{"tools.0.function.input_schema", `[]`, "invalid_json_object"},
		{"tools.1.mcp.server_label", `"a b"`, "invalid_identifier"},
		{"tools.1.mcp", `{"server_label": "a/b", "binding_id": "b", "approval": "never", "execution": "gateway"}`, ""},
		{"tools.1.mcp.server_url", ``, "tools.1.mcp one_of"},
		{"tools.1.mcp.binding_id", `"b"`, "tools.1.mcp one_of"},
		{"tools.1.mcp+", `{"server_url": null, "binding_id": "a b"}`, "tools.1.mcp.binding_id invalid_identifier"},
		{"tools.1.mcp.server_url", `"http://mcp.example.com"`, "invalid_url"},
		{"tools.1.mcp.server_url", `"https://"`, "invalid_url"},
		{"tools.1.mcp.server_url", `":"`, "invalid_url"},
		{"tools.1.mcp.auth_ref", ``, ""},
		{"tools.1.mcp.auth_ref", `"a b"`, "invalid_identifier"},
		{"tools.1.mcp.allowed_tools", `["x", "x"]`, "tools.1.mcp.allowed_tools.1 duplicate"},
		{"tools.1.mcp.denied_tools", `["x", "x"]`, "tools.1.mcp.denied_tools.1 duplicate"},
		{"tools.1.mcp.approval", `"per_tool"`, ""},
		{"tools.1.mcp.approval", `"maybe"`, "invalid_enum"},
		{"tools.1.mcp.execution", `"provider"`, ""},
		{"tools.1.mcp.execution", `"cloud"`, "invalid_enum"},
		{"tools.1.mcp+", `{"server_url": null, "binding_id": "b", "execution": "provider"}`, "tools.1.mcp.binding_id conflict"},
		{"tools.2.provider.provider", `"a b"`, "invalid_identifier"},
		{"tools.2.provider.name", `"a/b"`, "invalid_identifier"},
		{"tools.2.provider.config", ``, ""},
		{"tools.2.provider.config", `[]`, "invalid_json_object"},
	}, []rule{
		{"tools.1.mcp.server_label", `"lookup"`, "tools.1 duplicate"},
		{"tools.1.mcp.denied_tools.0", `"read"`, "conflict"},
	})
}

func TestItemRules(t *testing.T) {
	t.Parallel()

	const upper = `"2CF24DBA5FB0A30E26E83B2AC5B9E29E1B161E5C1FA7425E73043362938B9824"`
	const other = `"0000000000000000000000000000000000000000000000000000000000000000"`
	checkRules[InteractionRequest](t, "request", "InteractionRequest", completeRequest, []rule{
		{"input.0.id", `"a b"`, "invalid_identifier"},
		{"input.0.type", `"letter"`, "invalid_enum"},
		{"input.0.type", `"function_call"`, "input.0 type_mismatch"},
		{"input.0.status", `"incomplete"`, ""},
		{"input.0.status", `"done"`, "invalid_enum"},
		{"input.0.message", ``, "input.0 one_of, input.0 type_mismatch"},
		{"input.0.code_execution", `{"call_id": "c", "language": "go", "code": "x"}`, "input.0 one_of"},

		{"input.2.message.role", `"robot"`, "invalid_enum, input.2.message.content.0.type role_mismatch"},
		{"input.2.message.content", ``, "required"},
		{"input.2.message.content", `[]`, "required"},
		{"input.0.message.content.0.type", `"smell"`, "invalid_enum, role_mismatch"},
		{"input.0.message.content.0.text", ``, "input.0.message.content.0 one_of, required"},
		{"input.0.message.content.0.text", `""`, "required"},
		{"input.0.message.content.1.text", `"x"`, "input.0.message.content.1 one_of"},
		{"input.0.message.content.1.blob", ``, "input.0.message.content.1 one_of, required"},
		{"input.0.message.content.5.provider_extension", ``, "input.0.message.content.5 one_of, required"},
		{"input.1.message.content.1.citation", ``, "input.1.message.content.1 one_of, required"},
		{"input.1.message.content.2.annotation", ``, "input.1.message.content.2 one_of, required"},
		{"input.1.message.content.3.safety_result", ``, "input.1.message.content.3 one_of, required"},

		{"input.1.message.content.1.citation", `{"file_id": "pl_file_1"}`, ""},
		{"input.1.message.content.1.citation", `{"title": "x"}`, "required"},
		{"input.1.message.content.1.citation.uri", `"example.com"`, "invalid_uri"},
		{"input.1.message.content.1.citation.uri", `":"`, "invalid_uri"},
		{"input.1.message.content.1.citation.start_index", ``, ""},
		{"input.1.message.content.1.citation.end_index", ``, ""},
		{"input.1.message.content.1.citation.start_index", `5`, ""},
		{"input.1.message.content.1.citation.start_index", `-1`, "out_of_range"},
		{"input.1.message.content.1.citation+", `{"start_index": null, "end_index": -1}`, "input.1.message.content.1.citation.end_index out_of_range"},
		{"input.1.message.content.2.annotation.kind", `""`, "invalid_identifier"},
		{"input.1.message.content.2.annotation.data", ``, "invalid_json"},
		{"input.1.message.content.3.safety_result.category", `""`, "invalid_identifier"},
		{"input.1.message.content.3.safety_result.action", `""`, "invalid_identifier"},
		{"input.1.message.content.3.safety_result.score", ``, ""},
		{"input.1.message.content.3.safety_result.score", `0`, ""},
		{"input.1.message.content.3.safety_result.score", `1`, ""},
		{"input.1.message.content.3.safety_result.score", `-0.1`, "out_of_range"},
		{"input.1.message.content.3.safety_result.score", `1.1`, "out_of_range"},

		{"input.0.message.content.3.blob.source", `"ftp"`, "invalid_enum"},
		{"input.0.message.content.3.blob.size_bytes", `0`, ""},
		{"input.0.message.content.3.blob.size_bytes", `-1`, "out_of_range"},
		{"input.0.message.content.3.blob.sha256", other, ""},
		{"input.0.message.content.3.blob.sha256", upper, "invalid_sha256"},
		{"input.0.message.content.3.blob.sha256", `"abcd"`, "invalid_sha256"},
		{"input.0.message.content.3.blob.file_id", `""`, "invalid_identifier"},
		{"input.0.message.content.3.blob.data", `"aGVsbG8="`, "input.0.message.content.3.blob one_of"},
		{"input.0.message.content.3.blob.url", `"https://example.com"`, "input.0.message.content.3.blob one_of"},
		{"input.0.message.content.3.blob.provider", `"openai"`, "input.0.message.content.3.blob one_of"},
		{"input.0.message.content.3.blob.provider_file_id", `"file-1"`, "input.0.message.content.3.blob one_of"},
		{"input.0.message.content.2.blob+", `{"size_bytes": null, "sha256": null}`, ""},
		{"input.0.message.content.2.blob.data", ``, "required"},
		{"input.0.message.content.2.blob.media_type", ``, "required"},
		{"input.0.message.content.2.blob.file_id", `"pl_file_1"`, "input.0.message.content.2.blob one_of"},
		{"input.0.message.content.2.blob.url", `"https://example.com"`, "input.0.message.content.2.blob one_of"},
		{"input.0.message.content.2.blob.provider", `"openai"`, "input.0.message.content.2.blob one_of"},
		{"input.0.message.content.2.blob.provider_file_id", `"file-1"`, "input.0.message.content.2.blob one_of"},
		{"input.0.message.content.1.blob.url", ``, "invalid_url"},
		{"input.0.message.content.1.blob.url", `"http://example.com"`, "invalid_url"},
		{"input.0.message.content.1.blob.url", `"https:///a.png"`, "invalid_url"},
		{"input.0.message.content.1.blob.url", `":"`, "invalid_url"},
		{"input.0.message.content.1.blob.file_id", `"pl_file_1"`, "input.0.message.content.1.blob one_of"},
		{"input.0.message.content.1.blob.data", `"aGVsbG8="`, "input.0.message.content.1.blob one_of"},
		{"input.0.message.content.1.blob.provider", `"openai"`, "input.0.message.content.1.blob one_of"},
		{"input.0.message.content.1.blob.provider_file_id", `"file-1"`, "input.0.message.content.1.blob one_of"},
		{"input.0.message.content.4.blob.provider", `""`, "invalid_identifier"},
		{"input.0.message.content.4.blob.provider_file_id", `""`, "required"},
		{"input.0.message.content.4.blob.file_id", `"pl_file_1"`, "input.0.message.content.4.blob one_of"},
		{"input.0.message.content.4.blob.data", `"aGVsbG8="`, "input.0.message.content.4.blob one_of"},
		{"input.0.message.content.4.blob.url", `"https://example.com"`, "input.0.message.content.4.blob one_of"},

		{"input.3.function_call.call_id", `"a b"`, "invalid_identifier"},
		{"input.3.function_call.index", `-1`, "out_of_range"},
		{"input.3.function_call.name", `"a/b"`, "invalid_identifier"},
		{"input.3.function_call.arguments", ``, "invalid_json"},
		{"input.3.function_call.arguments", `[]`, "invalid_json_object"},
		{"input.3.function_call.provider_state", `{}`, ""},
		{"input.3.function_call.provider_state", `[]`, "invalid_json_object"},
		{"input.4.function_result.call_id", `"a b"`, "invalid_identifier"},
		{"input.4.function_result.content", `[]`, "required"},
		{"input.4.function_result.content.0.text", `""`, "required"},
		{"input.4.function_result.content.0.type", `"output_text"`, "invalid_tool_result"},
		{"input.4.function_result.content.0", `{"type": "input_image", "blob": {"source": "file", "file_id": "pl_file_1"}}`, ""},
		{"input.4.function_result.content.0", `{"type": "input_audio", "blob": {"source": "file", "file_id": "pl_file_1"}}`, ""},
		{"input.4.function_result.content.0", `{"type": "input_video", "blob": {"source": "file", "file_id": "pl_file_1"}}`, ""},
		{"input.4.function_result.content.0", `{"type": "input_file", "blob": {"source": "file", "file_id": "pl_file_1"}}`, ""},
		{"input.5.mcp_list_tools.server_label", `"a b"`, "invalid_identifier"},
		{"input.5.mcp_list_tools.tools", ``, "required"},
		{"input.5.mcp_list_tools.tools", `[]`, ""},
		{"input.5.mcp_list_tools.tools.0.name", `"a/b"`, "invalid_identifier"},
		{"input.5.mcp_list_tools.tools.0.input_schema", `[]`, "invalid_json_object"},
		{"input.6.mcp_approval_request.approval_id", `"a b"`, "invalid_identifier"},
		{"input.6.mcp_approval_request.server_label", `"a b"`, "invalid_identifier"},
		{"input.6.mcp_approval_request.tool_name", `"a/b"`, "invalid_identifier"},
		{"input.6.mcp_approval_request.arguments", ``, "invalid_json"},
		{"input.6.mcp_approval_request.arguments", `[]`, "invalid_json_object"},
		{"input.7.mcp_approval_response.approval_id", `"a b"`, "invalid_identifier"},
		{"input.7.mcp_approval_response.reason", ``, "required"},
		{"input.7.mcp_approval_response", `{"approval_id": "a1", "approved": true}`, ""},
		{"input.8.mcp_call.call_id", `"a b"`, "invalid_identifier"},
		{"input.8.mcp_call.server_label", `"a b"`, "invalid_identifier"},
		{"input.8.mcp_call.tool_name", `"a/b"`, "invalid_identifier"},
		{"input.8.mcp_call.arguments", ``, "invalid_json"},
		{"input.8.mcp_call.arguments", `[]`, "invalid_json_object"},
		{"input.8.mcp_call.output", ``, ""},
		{"input.8.mcp_call.output.0.type", `"output_text"`, "invalid_tool_result"},
		{"input.8.mcp_call.error", ``, ""},
		{"input.8.mcp_call.error.code", `"a b"`, "invalid_identifier"},
		{"input.8.mcp_call.error.message", `""`, "required"},
		{"input.9.hosted_tool_call.call_id", `"a b"`, "invalid_identifier"},
		{"input.9.hosted_tool_call.tool_name", `"a/b"`, "invalid_identifier"},
		{"input.9.hosted_tool_call.arguments", ``, "invalid_json"},
		{"input.9.hosted_tool_call.arguments", `[]`, "invalid_json_object"},
		{"input.10.hosted_tool_result.call_id", `"a b"`, "invalid_identifier"},
		{"input.10.hosted_tool_result.content", `[]`, "required"},
		{"input.10.hosted_tool_result.content.0.type", `"output_text"`, "invalid_tool_result"},
		{"input.11.computer_action.call_id", `"a b"`, "invalid_identifier"},
		{"input.11.computer_action.action", ``, "invalid_json"},
		{"input.11.computer_action.action", `[]`, "invalid_json_object"},
		{"input.12.computer_result.call_id", `"a b"`, "invalid_identifier"},
		{"input.12.computer_result.content", `[]`, "required"},
		{"input.12.computer_result.content.0.type", `"output_text"`, "invalid_tool_result"},
		{"input.13.code_execution.call_id", `"a b"`, "invalid_identifier"},
		{"input.13.code_execution.language", `""`, "invalid_identifier"},
		{"input.13.code_execution.code", `""`, "required"},
		{"input.14.code_result.call_id", `"a b"`, "invalid_identifier"},
		{"input.14.code_result.assets.0.file_id", `""`, "invalid_identifier"},
		{"input.15.provider_extension.provider", `""`, "invalid_identifier"},
		{"input.15.provider_extension.kind", `""`, "invalid_identifier"},
		{"input.15.provider_extension.data", ``, "invalid_json"},
	}, []rule{
		{"input.1.message.content.1.citation.start_index", `6`, "input.1.message.content.1.citation invalid_range"},
		{"input.0.message.content.3.blob.media_type", `"text plain"`, "invalid_media_type"},
		{"input.0.message.content.2.blob.data", `"aGVsbG8"`, "invalid_base64"},
		{"input.0.message.content.2.blob.size_bytes", `6`, "size_mismatch"},
		{"input.0.message.content.2.blob.sha256", other, "digest_mismatch"},
		{"input.5.mcp_list_tools.tools", `[{"name": "a", "input_schema": {}}, {"name": "a", "input_schema": {}}]`, "input.5.mcp_list_tools.tools.1.name duplicate"},
		{"input.7.mcp_approval_response.reason", `" "`, "required"},
		{"input.8.mcp_call.error.message", `" "`, "required"},
		{"input.0.message.content.4.blob.provider_file_id", `" "`, "required"},
	})
}

// What a message may contain depends on who says it.
func TestContentRules(t *testing.T) {
	t.Parallel()

	const file, text = `"blob": {"source": "file", "file_id": "pl_file_1"}`, `"text": "x"`
	payloads := map[string]string{
		"input_text": text, "output_text": text, "refusal": text, "reasoning_summary": text,
		"input_image": file, "input_audio": file, "input_video": file, "input_file": file, "output_image": file, "output_audio": file, "output_video": file,
		"citation":           `"citation": {"file_id": "pl_file_1"}`,
		"annotation":         `"annotation": {"kind": "note", "data": 1}`,
		"safety_result":      `"safety_result": {"category": "violence", "action": "allow"}`,
		"provider_extension": `"provider_extension": {"provider": "openai", "kind": "note", "data": 1}`,
	}
	const user, instruction = "input_text input_image input_audio input_video input_file provider_extension", "input_text input_file provider_extension"
	const assistant = "output_text output_image output_audio output_video refusal reasoning_summary citation annotation safety_result provider_extension"
	var rules []rule
	for role, allowed := range map[string]string{"user": user, "system": instruction, "developer": instruction, "assistant": assistant} {
		for kind, payload := range payloads {
			change := rule{at: "message+", value: `{"role": "` + role + `", "content": [{"type": "` + kind + `", ` + payload + `}]}`}
			if !strings.Contains(" "+allowed+" ", " "+kind+" ") {
				change.problems = "message.content.0.type role_mismatch"
			}
			rules = append(rules, change)
		}
	}
	checkRules[Item](t, "item", "CanonicalItem",
		`{"id": "a", "type": "message", "message": {"role": "user", "content": [{"type": "input_text", "text": "x"}]}}`, rules, nil)
}
