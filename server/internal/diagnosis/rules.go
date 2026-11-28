package diagnosis

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/api"
	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

// Finding is what a rule recognised in the evidence. It is passed to the
// model as a clue; the model still explains the cause in its own words.
type Finding struct {
	Rule     string   // short id, e.g. "connection_pool_exhaustion"
	Title    string   // e.g. "Database connection pool exhaustion"
	Evidence []string // facts that made the rule match
}

// The four fault patterns of the evaluation. The error text is checked
// first, in this order; a steadily rising memory metric is only used when
// no text matched, so a clear message always wins over a metric trend.
var (
	poolText    = regexp.MustCompile(`(?i)(connection pool|pool (is )?exhausted|timed out acquiring|acquire.{0,20}connection|timeout exceeded when trying to connect|too many (connections|clients)|remaining connection slots)`)
	memoryText  = regexp.MustCompile(`(?i)(out of memory|heap (limit|out of memory)|javascript heap|allocation failed|\bOOM\b|MemoryError|OutOfMemoryError|cannot allocate memory)`)
	nilText     = regexp.MustCompile(`(?i)(nil pointer|null pointer|NullPointerException|cannot read propert(y|ies) of (undefined|null)|undefined is not (a function|an object)|'NoneType' object|NoneType.{0,30}attribute|is not defined\b)`)
	slowText    = regexp.MustCompile(`(?i)(did not respond|timed? ?out|deadline exceeded|ETIMEDOUT|ECONNRESET|ECONNREFUSED|504|gateway time-?out|read timeout|request timeout)`)
	poolMetric  = regexp.MustCompile(`(?i)(pool|connection|conn)`)
	memMetric   = regexp.MustCompile(`(?i)(memory|heap|rss)`)
	latencyName = regexp.MustCompile(`(?i)(duration|latency|response.?time)`)
)

// Detect checks the error and its context against the known fault patterns.
// It returns nil when none matches.
func Detect(e model.LogRecord, ec api.ErrorContext) *Finding {
	text := e.Message + "\n" + e.StackTrace

	switch {
	case poolText.MatchString(text):
		f := &Finding{Rule: "connection_pool_exhaustion", Title: "Database connection pool exhaustion"}
		f.Evidence = append(f.Evidence, quote("error text", poolText.FindString(text)))
		f.Evidence = append(f.Evidence, seriesFacts(ec, poolMetric, false)...)
		return f
	case memoryText.MatchString(text):
		f := &Finding{Rule: "memory_leak", Title: "Memory leak / out of memory"}
		f.Evidence = append(f.Evidence, quote("error text", memoryText.FindString(text)))
		f.Evidence = append(f.Evidence, seriesFacts(ec, memMetric, false)...)
		return f
	case nilText.MatchString(text):
		f := &Finding{Rule: "nil_dereference", Title: "Nil / undefined value used"}
		f.Evidence = append(f.Evidence, quote("error text", nilText.FindString(text)))
		if frame := firstFrame(e.StackTrace); frame != "" {
			f.Evidence = append(f.Evidence, "first stack frame: "+frame)
		}
		return f
	case slowText.MatchString(text):
		f := &Finding{Rule: "slow_dependency", Title: "Slow or unresponsive dependency"}
		f.Evidence = append(f.Evidence, quote("error text", slowText.FindString(text)))
		f.Evidence = append(f.Evidence, seriesFacts(ec, latencyName, true)...)
		return f
	case risingMetric(ec, memMetric):
		f := &Finding{Rule: "memory_leak", Title: "Memory leak / out of memory"}
		f.Evidence = append(f.Evidence, seriesFacts(ec, memMetric, false)...)
		return f
	}
	return nil
}

func quote(label, s string) string { return fmt.Sprintf("%s mentions %q", label, strings.TrimSpace(s)) }

// seriesValues returns the chart values of a series: p95 for histograms,
// the value otherwise; steps without data are skipped.
func seriesValues(m api.MetricSeriesView) []float64 {
	var out []float64
	for _, p := range m.Points {
		switch {
		case m.Type == model.MetricHistogram && p.P95 != nil:
			out = append(out, *p.P95)
		case m.Type != model.MetricHistogram && p.Value != nil:
			out = append(out, *p.Value)
		}
	}
	return out
}

// seriesFacts describes the matching series: first, highest and last value.
func seriesFacts(ec api.ErrorContext, name *regexp.Regexp, histogramsOnly bool) []string {
	var out []string
	for _, m := range ec.Metrics {
		if !name.MatchString(m.Name) || (histogramsOnly && m.Type != model.MetricHistogram) {
			continue
		}
		v := seriesValues(m)
		if len(v) == 0 {
			continue
		}
		hi := v[0]
		for _, x := range v {
			hi = max(hi, x)
		}
		label := m.Name
		if m.Type == model.MetricHistogram {
			label += " p95"
		}
		out = append(out, fmt.Sprintf("%s (%s) went from %s to %s, highest %s", label, m.Service, num(v[0]), num(v[len(v)-1]), num(hi)))
		if len(out) == 3 {
			break
		}
	}
	return out
}

// risingMetric reports whether a matching series grew by at least 30%
// from its first to its last value without falling much on the way.
func risingMetric(ec api.ErrorContext, name *regexp.Regexp) bool {
	for _, m := range ec.Metrics {
		if !name.MatchString(m.Name) {
			continue
		}
		v := seriesValues(m)
		if len(v) < 4 || v[0] <= 0 || v[len(v)-1] < v[0]*1.3 {
			continue
		}
		drops := 0
		for i := 1; i < len(v); i++ {
			if v[i] < v[i-1]*0.95 {
				drops++
			}
		}
		if drops <= len(v)/5 {
			return true
		}
	}
	return false
}

// firstFrame is the first "at …" or "File …" line of a stack trace.
func firstFrame(stack string) string {
	for _, line := range strings.Split(stack, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "at ") || strings.HasPrefix(t, "File ") || strings.Contains(t, ".go:") {
			return cut(t, 200)
		}
	}
	return ""
}

func num(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%.3g", v)
}
