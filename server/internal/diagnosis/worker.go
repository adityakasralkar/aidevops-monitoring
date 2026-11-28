package diagnosis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/api"
	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

// Store is what the worker needs from the database.
type Store interface {
	api.TelemetryReader
	ClaimPendingError(ctx context.Context, now, settled time.Time, lease time.Duration) (model.LogRecord, error)
	SaveDiagnosis(ctx context.Context, id bson.ObjectID, d model.Diagnosis) error
	RetryErrorAt(ctx context.Context, id bson.ObjectID, at time.Time, countAttempt bool) error
}

// Config controls the worker.
type Config struct {
	Workers      int           // errors diagnosed at the same time
	Timeout      time.Duration // longest wait for one model answer
	PollInterval time.Duration // pause when nothing is waiting
	MaxAttempts  int           // tries before an error is marked FAILED
	RetryDelay   time.Duration // wait before trying an error again
	// Settle is how old an error must be before it is diagnosed, so the
	// metrics apps send just after it (every 15 s or so) are stored too.
	Settle time.Duration
	Now    func() time.Time
}

func (c *Config) defaults() {
	if c.Workers <= 0 {
		c.Workers = 1
	}
	if c.Timeout <= 0 {
		c.Timeout = 2 * time.Minute
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 5 * time.Second
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 3
	}
	if c.RetryDelay <= 0 {
		c.RetryDelay = 30 * time.Second
	}
	if c.Settle <= 0 {
		c.Settle = 20 * time.Second
	}
	if c.Now == nil {
		c.Now = func() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }
	}
}

// Worker diagnoses PENDING errors in the background.
type Worker struct {
	store    Store
	provider Provider
	cfg      Config
	logger   *slog.Logger
}

// NewWorker returns a worker; call Run to start it.
func NewWorker(store Store, provider Provider, cfg Config, logger *slog.Logger) *Worker {
	cfg.defaults()
	return &Worker{store: store, provider: provider, cfg: cfg, logger: logger}
}

// Run diagnoses errors until ctx is cancelled. Each of cfg.Workers loops
// takes one error at a time. An error interrupted by shutdown is released
// when its lease ends and is diagnosed again later.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := range w.cfg.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.loop(ctx, i+1)
		}()
	}
	wg.Wait()
}

func (w *Worker) loop(ctx context.Context, id int) {
	for ctx.Err() == nil {
		worked, pause := w.Step(ctx)
		if worked && pause == 0 {
			continue // there may be more waiting
		}
		if pause == 0 {
			pause = w.cfg.PollInterval
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
	w.logger.Debug("diagnosis worker stopped", "worker", id)
}

// lease is how long a claimed error stays reserved: the model time limit
// plus room to read the context and save the answer.
func (w *Worker) lease() time.Duration { return w.cfg.Timeout + time.Minute }

// Step diagnoses at most one waiting error. It reports whether it found
// one and how long the loop should pause before the next step (0 = none).
func (w *Worker) Step(ctx context.Context) (worked bool, pause time.Duration) {
	now := w.cfg.Now()
	e, err := w.store.ClaimPendingError(ctx, now, now.Add(-w.cfg.Settle), w.lease())
	if errors.Is(err, model.ErrNotFound) {
		return false, 0
	}
	if err != nil {
		w.logger.Error("diagnosis: claim error", "error", err)
		return false, w.cfg.PollInterval
	}
	log := w.logger.With("error_id", e.ID.Hex(), "project_id", e.ProjectID.Hex(), "attempt", e.DiagnosisAttempts)

	ec, err := api.BuildErrorContext(ctx, w.store, e)
	if err != nil {
		log.Error("diagnosis: read context", "error", err)
		w.retryLater(ctx, log, e, true)
		return true, 0
	}
	finding := Detect(e, ec)
	prompt := BuildPrompt(e, ec, finding)

	start := time.Now()
	callCtx, cancel := context.WithTimeout(ctx, w.cfg.Timeout)
	raw, err := w.provider.Complete(callCtx, prompt)
	cancel()
	took := time.Since(start)

	if ctx.Err() != nil {
		return true, 0 // shutting down: the lease runs out and the error is taken again
	}
	if errors.Is(err, ErrUnavailable) {
		log.Warn("diagnosis: model service unavailable, will retry", "error", err)
		w.retryLater(ctx, log, e, false)
		return true, w.cfg.RetryDelay // pause this loop too: the next error would fail the same way
	}
	var answer Answer
	if err == nil {
		answer, err = ParseAnswer(raw)
	}
	if err != nil {
		if e.DiagnosisAttempts < w.cfg.MaxAttempts {
			log.Warn("diagnosis: no usable answer, will retry", "error", err, "took", took)
			w.retryLater(ctx, log, e, true)
			return true, 0
		}
		reason := "No usable answer from the model."
		if errors.Is(err, context.DeadlineExceeded) {
			reason = fmt.Sprintf("The model did not answer within %s.", w.cfg.Timeout)
		}
		w.save(ctx, log, e, model.Diagnosis{
			Status: model.DiagnosisFailed, Model: w.provider.Name(), Finding: ruleOf(finding),
			Error: reason, DurationMs: took.Milliseconds(), At: w.cfg.Now(),
		})
		log.Warn("diagnosis failed", "reason", err, "attempts", e.DiagnosisAttempts)
		return true, 0
	}

	w.save(ctx, log, e, model.Diagnosis{
		Status: model.DiagnosisCompleted, RootCause: answer.RootCause, Fix: answer.Fix,
		Model: w.provider.Name(), Finding: ruleOf(finding), DurationMs: took.Milliseconds(), At: w.cfg.Now(),
	})
	log.Info("error diagnosed", "model", w.provider.Name(), "rule", ruleOf(finding), "took", took.Round(time.Millisecond))
	return true, 0
}

func ruleOf(f *Finding) string {
	if f == nil {
		return ""
	}
	return f.Rule
}

func (w *Worker) save(ctx context.Context, log *slog.Logger, e model.LogRecord, d model.Diagnosis) {
	if err := w.store.SaveDiagnosis(context.WithoutCancel(ctx), e.ID, d); err != nil {
		log.Error("diagnosis: save", "error", err) // the lease ends and the error is tried again
	}
}

func (w *Worker) retryLater(ctx context.Context, log *slog.Logger, e model.LogRecord, count bool) {
	at := w.cfg.Now().Add(w.cfg.RetryDelay)
	if err := w.store.RetryErrorAt(context.WithoutCancel(ctx), e.ID, at, count); err != nil {
		log.Error("diagnosis: schedule retry", "error", err)
	}
}
