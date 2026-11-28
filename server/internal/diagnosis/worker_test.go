package diagnosis

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

var testNow = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// fakeStore is an in-memory queue of errors. Claiming adds one attempt,
// as the real store does.
type fakeStore struct {
	mu      sync.Mutex
	pending []model.LogRecord
	saved   map[bson.ObjectID]model.Diagnosis
	retries []retryCall
}

type retryCall struct {
	id    bson.ObjectID
	at    time.Time
	count bool
}

func newFakeStore(errs ...model.LogRecord) *fakeStore {
	return &fakeStore{pending: errs, saved: map[bson.ObjectID]model.Diagnosis{}}
}

func (s *fakeStore) ClaimPendingError(_ context.Context, _, settled time.Time, _ time.Duration) (model.LogRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 || s.pending[0].Timestamp.After(settled) {
		return model.LogRecord{}, model.ErrNotFound
	}
	e := s.pending[0]
	s.pending = s.pending[1:]
	e.DiagnosisAttempts++
	return e, nil
}

func (s *fakeStore) SaveDiagnosis(_ context.Context, id bson.ObjectID, d model.Diagnosis) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saved[id] = d
	return nil
}

func (s *fakeStore) RetryErrorAt(_ context.Context, id bson.ObjectID, at time.Time, count bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.retries = append(s.retries, retryCall{id, at, count})
	return nil
}

// The read methods used to build the context; this store has no telemetry.
func (s *fakeStore) Services(context.Context, bson.ObjectID, time.Time) ([]model.ServiceInfo, error) {
	return nil, nil
}
func (s *fakeStore) Logs(context.Context, model.LogQuery) ([]model.LogRecord, error) { return nil, nil }
func (s *fakeStore) ErrorByID(context.Context, bson.ObjectID, bson.ObjectID) (model.LogRecord, error) {
	return model.LogRecord{}, model.ErrNotFound
}
func (s *fakeStore) CountErrors(context.Context, bson.ObjectID, time.Time) (int64, int64, error) {
	return 0, 0, nil
}
func (s *fakeStore) MetricCatalog(context.Context, bson.ObjectID, time.Time) ([]model.MetricInfo, error) {
	return nil, nil
}
func (s *fakeStore) MetricPoints(context.Context, model.MetricQuery) ([]model.MetricPoint, bool, error) {
	return nil, false, nil
}
func (s *fakeStore) CILogs(context.Context, bson.ObjectID, time.Time) ([]model.LogRecord, error) {
	return nil, nil
}

// fakeModel returns a fixed reply and records the prompts it was sent.
type fakeModel struct {
	reply   string
	err     error
	mu      sync.Mutex
	prompts []Prompt
}

func (m *fakeModel) Name() string                { return "fake:1b" }
func (m *fakeModel) Check(context.Context) error { return nil }
func (m *fakeModel) Complete(_ context.Context, p Prompt) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompts = append(m.prompts, p)
	return m.reply, m.err
}

func pendingError(attemptsSoFar int) model.LogRecord {
	return model.LogRecord{
		ID: bson.NewObjectID(), ProjectID: bson.NewObjectID(), ServiceName: "checkout", Severity: "ERROR",
		Message: "timed out acquiring connection from pool", Timestamp: testNow.Add(-time.Minute),
		DiagnosisStatus: model.DiagnosisPending, DiagnosisAttempts: attemptsSoFar,
	}
}

func newTestWorker(s Store, p Provider) *Worker {
	return NewWorker(s, p, Config{
		Timeout: time.Second, RetryDelay: 30 * time.Second, MaxAttempts: 3,
		Now: func() time.Time { return testNow },
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

const goodReply = `{"root_cause":"The pool has 10 connections and all were busy.","suggested_fix":"Raise the pool size."}`

func TestStepSavesAnswer(t *testing.T) {
	e := pendingError(0)
	store, ai := newFakeStore(e), &fakeModel{reply: goodReply}

	worked, pause := newTestWorker(store, ai).Step(context.Background())
	if !worked || pause != 0 {
		t.Fatalf("Step = %v, %v; want true, 0", worked, pause)
	}
	d, ok := store.saved[e.ID]
	if !ok {
		t.Fatal("nothing saved")
	}
	if d.Status != model.DiagnosisCompleted || d.RootCause == "" || d.Fix != "Raise the pool size." {
		t.Errorf("saved %+v", d)
	}
	if d.Model != "fake:1b" || d.Finding != "connection_pool_exhaustion" || !d.At.Equal(testNow) {
		t.Errorf("model=%q finding=%q at=%v", d.Model, d.Finding, d.At)
	}
	if !strings.Contains(ai.prompts[0].User, "Database connection pool exhaustion") {
		t.Error("the rule's clue was not sent to the model")
	}
}

func TestStepNothingWaiting(t *testing.T) {
	worked, _ := newTestWorker(newFakeStore(), &fakeModel{}).Step(context.Background())
	if worked {
		t.Error("Step worked with nothing pending")
	}
}

func TestStepRetriesUnusableAnswer(t *testing.T) {
	e := pendingError(0) // this is the first try
	store := newFakeStore(e)

	newTestWorker(store, &fakeModel{reply: "I am not sure."}).Step(context.Background())
	if len(store.saved) != 0 {
		t.Fatalf("saved %+v, want a retry", store.saved)
	}
	if len(store.retries) != 1 || !store.retries[0].count || !store.retries[0].at.Equal(testNow.Add(30*time.Second)) {
		t.Errorf("retries = %+v, want one counted retry in 30s", store.retries)
	}
}

func TestStepFailsAfterLastAttempt(t *testing.T) {
	tests := []struct {
		name       string
		model      *fakeModel
		wantReason string
	}{
		{"unusable", &fakeModel{reply: "{}"}, "No usable answer"},
		{"too slow", &fakeModel{err: fmt.Errorf("model call: %w", context.DeadlineExceeded)}, "did not answer within 1s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := pendingError(2) // the claim makes this the third try
			store := newFakeStore(e)
			newTestWorker(store, tt.model).Step(context.Background())
			d := store.saved[e.ID]
			if d.Status != model.DiagnosisFailed || !strings.Contains(d.Error, tt.wantReason) {
				t.Errorf("saved %+v, want FAILED with %q", d, tt.wantReason)
			}
			if len(store.retries) != 0 {
				t.Errorf("retries = %+v, want none", store.retries)
			}
		})
	}
}

func TestStepModelServiceDown(t *testing.T) {
	e := pendingError(2)
	store := newFakeStore(e)
	ai := &fakeModel{err: fmt.Errorf("%w: connection refused", ErrUnavailable)}

	_, pause := newTestWorker(store, ai).Step(context.Background())
	if pause != 30*time.Second {
		t.Errorf("pause = %v, want the retry delay", pause)
	}
	if len(store.saved) != 0 {
		t.Error("an error was marked done while the model service was down")
	}
	if len(store.retries) != 1 || store.retries[0].count {
		t.Errorf("retries = %+v, want one retry that does not count as a try", store.retries)
	}
}

func TestStepStopsCleanlyOnShutdown(t *testing.T) {
	e := pendingError(0)
	store := newFakeStore(e)
	ctx, cancel := context.WithCancel(context.Background())
	ai := &cancellingModel{cancel: cancel}

	newTestWorker(store, ai).Step(ctx)
	if len(store.saved) != 0 || len(store.retries) != 0 {
		t.Errorf("saved=%v retries=%v; on shutdown the lease should simply run out", store.saved, store.retries)
	}
}

// cancellingModel simulates Ctrl+C while the model is thinking.
type cancellingModel struct{ cancel context.CancelFunc }

func (m *cancellingModel) Name() string                { return "fake:1b" }
func (m *cancellingModel) Check(context.Context) error { return nil }
func (m *cancellingModel) Complete(ctx context.Context, _ Prompt) (string, error) {
	m.cancel()
	<-ctx.Done()
	return "", ctx.Err()
}

func TestRunDiagnosesAllThenStops(t *testing.T) {
	store := newFakeStore(pendingError(0), pendingError(0), pendingError(0))
	w := NewWorker(store, &fakeModel{reply: goodReply}, Config{Workers: 2, PollInterval: 10 * time.Millisecond},
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	deadline := time.After(2 * time.Second)
	for {
		store.mu.Lock()
		n := len(store.saved)
		store.mu.Unlock()
		if n == 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("diagnosed %d of 3", n)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after cancel")
	}
}

func TestStepWaitsForErrorToSettle(t *testing.T) {
	e := pendingError(0)
	e.Timestamp = testNow.Add(-5 * time.Second) // too new: its metrics may not be stored yet
	store := newFakeStore(e)
	if worked, _ := newTestWorker(store, &fakeModel{reply: goodReply}).Step(context.Background()); worked {
		t.Fatal("an error younger than the settle time was diagnosed")
	}
}
