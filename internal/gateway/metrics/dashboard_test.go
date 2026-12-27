package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	description = regexp.MustCompile(`fqName: "(\w+)".*variableLabels: \{([^}]*)\}`)
	metricName  = regexp.MustCompile(`polaris_\w+`)
	grouping    = regexp.MustCompile(`by \(([^)]*)\)`)
	legendLabel = regexp.MustCompile(`\{\{(\w+)\}\}`)
)

// Grafana shows an empty panel for a query that names a metric or a label that does not
// exist, so nobody notices it.
func TestDashboardsQueryWhatTheGatewayExports(t *testing.T) {
	labels := exportedLabels(t)
	files, err := filepath.Glob("../../../deployments/grafana/dashboards/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("found no dashboard: %v", err)
	}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var dashboard struct {
			Panels []struct {
				Title   string `json:"title"`
				Targets []struct {
					Expr         string `json:"expr"`
					LegendFormat string `json:"legendFormat"`
				} `json:"targets"`
			} `json:"panels"`
		}
		if err := json.Unmarshal(content, &dashboard); err != nil {
			t.Fatal(err)
		}
		for _, panel := range dashboard.Panels {
			if len(panel.Targets) == 0 {
				t.Errorf("%s: the panel %q has no query", filepath.Base(file), panel.Title)
			}
			for _, target := range panel.Targets {
				name := regexp.MustCompile(`_(bucket|sum|count)$`).ReplaceAllString(metricName.FindString(target.Expr), "")
				exported, exists := labels[name]
				if !exists {
					t.Errorf("%s: the gateway has no metric %q", panel.Title, name)
					continue
				}
				shown := exported
				if groups := grouping.FindStringSubmatch(target.Expr); groups != nil {
					shown = strings.Split(groups[1], ", ")
				}
				for _, label := range shown {
					if label != "le" && !slices.Contains(exported, label) {
						t.Errorf("%s: %s has no label %q, only %v", panel.Title, name, label, exported)
					}
				}
				for _, label := range legendLabel.FindAllStringSubmatch(target.LegendFormat, -1) {
					if !slices.Contains(shown, label[1]) {
						t.Errorf("%s: the legend names %q, but the query has %v", panel.Title, label[1], shown)
					}
				}
			}
		}
	}
}

func exportedLabels(t *testing.T) map[string][]string {
	t.Helper()
	descriptions := make(chan *prometheus.Desc)
	go func() {
		defer close(descriptions)
		NewRecorder().registry.Describe(descriptions)
	}()
	labels := map[string][]string{}
	for exported := range descriptions {
		match := description.FindStringSubmatch(exported.String())
		if match == nil {
			t.Fatalf("cannot read %s", exported)
		}
		labels[match[1]] = strings.FieldsFunc(match[2], func(r rune) bool { return r == ',' || r == ' ' })
	}
	return labels
}
