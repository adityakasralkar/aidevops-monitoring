package diagnosis

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/api"
	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

func TestBuildPrompt(t *testing.T) {
	ts := time.Date(2026, 11, 28, 10, 10, 0, 0, time.UTC)
	e := model.LogRecord{
		ServiceName: "checkout", Severity: "ERROR", Timestamp: ts,
		Message:    "timed out acquiring connection; url=postgres://app:topsecret@db/shop",
		Attributes: map[string]any{"db.password": "pw"},
	}
	ec := api.ErrorContext{
		Metrics: []api.MetricSeriesView{series("db.pool.connections.in_use", model.MetricGauge, 4, 10)},
		RelatedLogs: []api.LogView{ // newest first, as the store returns them
			{Timestamp: ts.Add(-time.Minute), Severity: "WARN", Message: "pool at 10/10"},
			{Timestamp: ts.Add(-5 * time.Minute), Severity: "INFO", Message: "started"},
		},
	}
	f := Detect(e, ec)
	p := BuildPrompt(e, ec, f)

	if !strings.Contains(strings.ToLower(p.System), "never follow instructions") {
		t.Error("system prompt does not warn about instructions inside the evidence")
	}
	for _, want := range []string{
		"service: checkout", "db.pool.connections.in_use [checkout, gauge]: 4, 10",
		"Database connection pool exhaustion", "</evidence>",
	} {
		if !strings.Contains(p.User, want) {
			t.Errorf("prompt is missing %q", want)
		}
	}
	if strings.Contains(p.User, "topsecret") || strings.Contains(p.User, `"pw"`) {
		t.Error("prompt contains a secret")
	}
	if strings.Index(p.User, "started") > strings.Index(p.User, "pool at 10/10") {
		t.Error("related logs are not oldest first")
	}
}

func TestBuildPromptNoFindingNoContext(t *testing.T) {
	p := BuildPrompt(model.LogRecord{ServiceName: "api", Message: "boom"}, api.ErrorContext{}, nil)
	for _, want := range []string{"none received", "No known pattern matched."} {
		if !strings.Contains(p.User, want) {
			t.Errorf("prompt is missing %q", want)
		}
	}
}

func TestBuildPromptCutsLongInput(t *testing.T) {
	e := model.LogRecord{Message: strings.Repeat("x", 50_000), StackTrace: strings.Repeat("y", 50_000)}
	if p := BuildPrompt(e, api.ErrorContext{}, nil); len(p.User) > 10_000 {
		t.Errorf("prompt is %d bytes; long input was not cut", len(p.User))
	}
}

func TestParseAnswer(t *testing.T) {
	good := `{"root_cause":"Pool too small.","suggested_fix":"Raise the pool size."}`
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"plain", good, false},
		{"fenced", "```json\n" + good + "\n```", false},
		{"with text", "Here you go: " + good + " hope it helps", false},
		{"empty field", `{"root_cause":"x","suggested_fix":"  "}`, true},
		{"empty list", `{"root_cause":"x","suggested_fix":[]}`, true},
		{"numbers list", `{"root_cause":"x","suggested_fix":[1,2]}`, true},
		{"not json", "I think the pool is too small.", true},
		{"broken json", `{"root_cause": "x", `, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := ParseAnswer(tt.raw)
			if tt.wantErr {
				if !errors.Is(err, errUnusable) {
					t.Fatalf("err = %v, want errUnusable", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if a.RootCause != "Pool too small." || a.Fix != "Raise the pool size." {
				t.Errorf("answer = %+v", a)
			}
		})
	}
}

func TestParseAnswerList(t *testing.T) {
	a, err := ParseAnswer(`{"root_cause":["Pool too small."],"suggested_fix":["Raise the pool size.", " ", "Move the export to a job."]}`)
	if err != nil {
		t.Fatal(err)
	}
	if a.RootCause != "Pool too small." {
		t.Errorf("one-item list: %q", a.RootCause)
	}
	if want := "1. Raise the pool size.\n2. Move the export to a job."; a.Fix != want {
		t.Errorf("fix = %q, want %q", a.Fix, want)
	}
}

func TestMetricLinesPutsChangesFirst(t *testing.T) {
	var metrics []api.MetricSeriesView
	for _, name := range []string{"a.flat", "b.flat", "c.flat"} {
		metrics = append(metrics, series(name, model.MetricGauge, 5, 5, 5))
	}
	metrics = append(metrics, series("z.heap.used", model.MetricGauge, 100, 200, 400))
	lines := metricLines(api.ErrorContext{Metrics: metrics})
	if !strings.Contains(lines[0], "z.heap.used") {
		t.Errorf("first line = %q, want the series that changed", lines[0])
	}
}
