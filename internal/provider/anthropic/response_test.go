package anthropic

import (
	"encoding/json"
	"testing"
)

func TestUsageCountsEveryTokenOnce(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		reported                            string
		prompt, cached, write5m, write1h, r int
	}{
		"no cache":            {`{"input_tokens":80,"output_tokens":12}`, 80, 0, 0, 0, 0},
		"large cache read":    {`{"input_tokens":200,"output_tokens":40,"cache_read_input_tokens":5000}`, 5200, 5000, 0, 0, 0},
		"write, no breakdown": {`{"input_tokens":1,"cache_creation_input_tokens":10}`, 11, 0, 10, 0, 0},
		"write for one hour":  {`{"input_tokens":1,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_1h_input_tokens":10}}`, 11, 0, 0, 10, 0},
		"both lifetimes":      {`{"input_tokens":1,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":4,"ephemeral_1h_input_tokens":6}}`, 11, 0, 4, 6, 0},
		"thinking":            {`{"input_tokens":1,"output_tokens":9,"output_tokens_details":{"thinking_tokens":7}}`, 1, 0, 0, 0, 7},
	} {
		var reported usage
		if err := json.Unmarshal([]byte(tc.reported), &reported); err != nil {
			t.Fatal(err)
		}
		got := reported.normalized()
		if got.PromptTokens != tc.prompt || got.CachedInputTokens != tc.cached || got.CacheWrite5mTokens != tc.write5m || got.CacheWrite1hTokens != tc.write1h || got.ReasoningTokens != tc.r {
			t.Errorf("%s: usage = %+v", name, got)
		}
		if got.TotalTokens != tc.prompt+reported.OutputTokens {
			t.Errorf("%s: total = %d", name, got.TotalTokens)
		}
		// What remains is billed at the full input rate, so it must be exactly the
		// uncached input that Anthropic reported.
		if fresh := got.PromptTokens - got.CachedInputTokens - got.CacheWrite5mTokens - got.CacheWrite1hTokens; fresh != reported.InputTokens {
			t.Errorf("%s: fresh input = %d, want %d", name, fresh, reported.InputTokens)
		}
	}
}

func TestParseCitations(t *testing.T) {
	t.Parallel()

	citations := parseCitations(json.RawMessage(`[
		{"type":"page_location","cited_text":"a","document_title":"Report","start_page_number":2,"end_page_number":3},
		{"type":"char_location","cited_text":"b","start_char_index":0,"end_char_index":4},
		{"type":"web_search_result_location","cited_text":"c","title":"News","url":"https://example.com"},
		"unexpected"
	]`))
	if len(citations) != 3 {
		t.Fatalf("citations = %+v", citations)
	}
	if page := citations[0]; page.Kind != "page" || page.Title != "Report" || page.Locator.PageStart != 2 || page.Locator.PageEnd != 3 {
		t.Errorf("page citation = %+v", page)
	}
	if char := citations[1]; char.Kind != "block" || char.Locator.EndChar != 4 {
		t.Errorf("character citation = %+v", char)
	}
	if web := citations[2]; web.Kind != "url" || web.URL != "https://example.com" || web.Title != "News" || web.Locator != nil {
		t.Errorf("web citation = %+v", web)
	}
	if string(citations[1].RawMeta) != `{"type":"char_location","cited_text":"b","start_char_index":0,"end_char_index":4}` {
		t.Errorf("raw citation = %s, want only its own source", citations[1].RawMeta)
	}
	if parseCitations(nil) != nil {
		t.Error("absent citations must stay absent")
	}
}
