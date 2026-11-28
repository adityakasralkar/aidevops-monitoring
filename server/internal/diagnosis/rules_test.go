package diagnosis

import (
	"strings"
	"testing"
	"time"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/api"
	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

// series builds a one-value-per-minute metric for tests.
func series(name, typ string, values ...float64) api.MetricSeriesView {
	start := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	m := api.MetricSeriesView{Name: name, Service: "checkout", Type: typ, StepSeconds: 60}
	for i, v := range values {
		p := api.ChartPoint{T: start.Add(time.Duration(i) * time.Minute)}
		if typ == model.MetricHistogram {
			p.P95 = &v
		} else {
			p.Value = &v
		}
		m.Points = append(m.Points, p)
	}
	return m
}

func TestDetectFourFaults(t *testing.T) {
	tests := []struct {
		name    string
		message string
		stack   string
		metrics []api.MetricSeriesView
		want    string
	}{
		{
			name:    "pool exhausted",
			message: "timed out acquiring connection from pool after 5000ms",
			metrics: []api.MetricSeriesView{series("db.pool.connections.in_use", model.MetricGauge, 4, 8, 10, 10)},
			want:    "connection_pool_exhaustion",
		},
		{
			name:    "pool exhausted, node-postgres wording",
			message: "timeout exceeded when trying to connect",
			metrics: []api.MetricSeriesView{series("db.client.connection.count", model.MetricSum, 2, 10, 10)},
			want:    "connection_pool_exhaustion",
		},
		{
			name:    "memory text",
			message: "FATAL ERROR: Reached heap limit Allocation failed - JavaScript heap out of memory",
			want:    "memory_leak",
		},
		{
			name:    "memory rising only",
			message: "worker crashed",
			metrics: []api.MetricSeriesView{series("process.memory.usage", model.MetricGauge, 100, 120, 140, 160, 190, 220)},
			want:    "memory_leak",
		},
		{
			name:    "nil in go",
			message: "runtime error: invalid memory address or nil pointer dereference",
			stack:   "goroutine 1 [running]:\nmain.handler()\n\t/app/main.go:42 +0x1d",
			want:    "nil_dereference",
		},
		{
			name:    "undefined in node",
			message: "TypeError: Cannot read properties of undefined (reading 'id')",
			stack:   "TypeError: ...\n    at getUser (/app/users.js:12:9)",
			want:    "nil_dereference",
		},
		{
			name:    "slow dependency",
			message: "payment-service did not respond within 3s",
			metrics: []api.MetricSeriesView{series("http.client.duration", model.MetricHistogram, 120, 400, 1800, 3000)},
			want:    "slow_dependency",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := model.LogRecord{Message: tt.message, StackTrace: tt.stack}
			f := Detect(e, api.ErrorContext{Metrics: tt.metrics})
			if f == nil {
				t.Fatalf("Detect = nil, want %s", tt.want)
			}
			if f.Rule != tt.want {
				t.Fatalf("Detect = %s, want %s", f.Rule, tt.want)
			}
			if len(f.Evidence) == 0 {
				t.Error("finding has no evidence")
			}
		})
	}
}

func TestDetectEvidenceDetails(t *testing.T) {
	e := model.LogRecord{Message: "payment-service did not respond"}
	ec := api.ErrorContext{Metrics: []api.MetricSeriesView{series("http.client.duration", model.MetricHistogram, 120, 3000, 900)}}
	f := Detect(e, ec)
	joined := strings.Join(f.Evidence, "\n")
	if !strings.Contains(joined, "from 120 to 900, highest 3000") {
		t.Errorf("evidence = %q, want first, last and highest value", joined)
	}

	e = model.LogRecord{Message: "TypeError: x is undefined", StackTrace: "Error\n    at load (/app/a.js:3:1)\n    at main (/app/b.js:9:2)"}
	e.Message = "Cannot read properties of undefined"
	f = Detect(e, api.ErrorContext{})
	if !strings.Contains(strings.Join(f.Evidence, "\n"), "at load (/app/a.js:3:1)") {
		t.Errorf("evidence = %q, want the first stack frame", f.Evidence)
	}
}

func TestDetectTextBeatsMemoryTrend(t *testing.T) {
	e := model.LogRecord{Message: "runtime error: nil pointer dereference"}
	ec := api.ErrorContext{Metrics: []api.MetricSeriesView{series("process.memory.usage", model.MetricGauge, 100, 130, 160, 200)}}
	if f := Detect(e, ec); f == nil || f.Rule != "nil_dereference" {
		t.Fatalf("Detect = %+v, want nil_dereference", f)
	}
}

func TestDetectNoMatch(t *testing.T) {
	e := model.LogRecord{Message: "order 42 rejected: card declined"}
	ec := api.ErrorContext{Metrics: []api.MetricSeriesView{
		series("process.memory.usage", model.MetricGauge, 100, 104, 98, 101, 103), // flat
	}}
	if f := Detect(e, ec); f != nil {
		t.Fatalf("Detect = %+v, want nil", f)
	}
}

func TestRisingMetricNeedsSteadyGrowth(t *testing.T) {
	saw := api.ErrorContext{Metrics: []api.MetricSeriesView{
		series("process.memory.usage", model.MetricGauge, 100, 200, 90, 210, 80, 220, 85, 230, 140),
	}}
	if risingMetric(saw, memMetric) {
		t.Error("a sawtooth (normal garbage collection) counted as a leak")
	}
}
