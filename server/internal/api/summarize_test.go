package api

import (
	"testing"
	"time"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

func TestSummarizeMetricsSplitsByState(t *testing.T) {
	start := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	point := func(min int, state string, v float64) model.MetricPoint {
		return model.MetricPoint{
			ServiceName: "api", MetricName: "db.client.connection.count", MetricType: model.MetricSum,
			Monotonic: new(bool), Value: &v, Timestamp: start.Add(time.Duration(min)*time.Minute + time.Second),
			Attributes: map[string]any{"db.client.connection.state": state, "db.client.connection.pool.name": "main"},
		}
	}
	points := []model.MetricPoint{
		point(0, "used", 1), point(0, "idle", 9),
		point(1, "used", 10), point(1, "idle", 0),
	}
	got := summarizeMetrics(points, start, start.Add(2*time.Minute), time.Minute)
	if len(got) != 2 {
		t.Fatalf("got %d series, want used and idle apart", len(got))
	}
	byName := map[string]metricSeriesOut{}
	for _, s := range got {
		byName[s.Name] = s
	}
	used, ok := byName["db.client.connection.count (used)"]
	if !ok {
		t.Fatalf("series = %v, want a (used) series", got)
	}
	if v := used.Points[1].Value; v == nil || *v != 10 {
		t.Errorf("used in minute 2 = %v, want 10 (not used + idle)", v)
	}
}
