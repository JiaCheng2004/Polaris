package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/JiaCheng2004/Polaris/internal/reliability"
)

func TestCircuitsAreReadWithEveryScrape(t *testing.T) {
	recorder := NewRecorder()
	scrape := func() string {
		response := httptest.NewRecorder()
		recorder.Handler().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", response.Code, response.Body)
		}
		return response.Body.String()
	}
	if body := scrape(); strings.Contains(body, "polaris_breaker_state") {
		t.Fatalf("circuits without a source: %s", body)
	}

	views := []reliability.View{
		{Provider: "acme", Score: 1},
		{Provider: "acme", Model: "acme/large", Score: 0.25, Breaker: reliability.HalfOpen},
	}
	recorder.WatchCircuits(func() []reliability.View { return views })
	body := scrape()
	for _, want := range []string{
		`polaris_provider_health_score{model="",provider="acme"} 1`,
		`polaris_provider_health_score{model="acme/large",provider="acme"} 0.25`,
		`polaris_breaker_state{model="",provider="acme"} 0`,
		`polaris_breaker_state{model="acme/large",provider="acme"} 2`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("missing %s in:\n%s", want, body)
		}
	}
	views = nil
	if body := scrape(); strings.Contains(body, "polaris_breaker_state") {
		t.Errorf("an idle circuit is still exported:\n%s", body)
	}

	// Another engine may use the same recorder.
	recorder.WatchCircuits(func() []reliability.View { return []reliability.View{{Provider: "other"}} })
	if body := scrape(); !strings.Contains(body, `provider="other"`) {
		t.Errorf("the new source is not used:\n%s", body)
	}
	var none *Recorder
	none.WatchCircuits(nil)
}
