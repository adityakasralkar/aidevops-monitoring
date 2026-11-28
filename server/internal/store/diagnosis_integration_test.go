//go:build integration

package store

import (
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

func TestDiagnosisQueue(t *testing.T) {
	s := newSchemaStore(t)
	ctx := testCtx(t)
	project := bson.NewObjectID()
	now := time.Now().UTC().Truncate(time.Millisecond)

	errs := testLogs(2, model.SeverityError, project)
	errs[0].Timestamp = now.Add(-2 * time.Minute) // older: taken first
	errs[1].Timestamp = now.Add(-time.Minute)
	for i := range errs {
		errs[i].DiagnosisStatus = model.DiagnosisPending
	}
	if err := s.InsertErrorLogs(ctx, errs); err != nil {
		t.Fatal(err)
	}

	read := func(id bson.ObjectID) model.LogRecord {
		var got model.LogRecord
		if err := s.Collection(CollErrorLogs).FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	first, err := s.ClaimPendingError(ctx, now, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != errs[0].ID || first.DiagnosisAttempts != 1 {
		t.Fatalf("claimed %s attempts=%d, want the oldest with 1 attempt", first.ID.Hex(), first.DiagnosisAttempts)
	}

	second, err := s.ClaimPendingError(ctx, now, now, time.Minute)
	if err != nil || second.ID != errs[1].ID {
		t.Fatalf("second claim = %s, %v; want the other error (the first is held)", second.ID.Hex(), err)
	}
	if _, err := s.ClaimPendingError(ctx, now, now, time.Minute); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("third claim err = %v, want ErrNotFound while both are held", err)
	}

	t.Run("an expired lease is taken again", func(t *testing.T) {
		again, err := s.ClaimPendingError(ctx, now.Add(2*time.Minute), now.Add(2*time.Minute), time.Minute)
		if err != nil || again.ID != errs[0].ID || again.DiagnosisAttempts != 2 {
			t.Fatalf("claim = %s attempts=%d err=%v", again.ID.Hex(), again.DiagnosisAttempts, err)
		}
	})

	t.Run("retry without counting undoes the attempt", func(t *testing.T) {
		at := now.Add(10 * time.Minute)
		if err := s.RetryErrorAt(ctx, errs[0].ID, at, false); err != nil {
			t.Fatal(err)
		}
		got := read(errs[0].ID)
		if got.DiagnosisAttempts != 1 || got.DiagnosisLeaseUntil == nil || !got.DiagnosisLeaseUntil.Equal(at) {
			t.Errorf("attempts=%d lease=%v", got.DiagnosisAttempts, got.DiagnosisLeaseUntil)
		}
		// errs[1]'s lease ended at now+1m, errs[0] waits until now+10m.
		next, err := s.ClaimPendingError(ctx, now.Add(5*time.Minute), now.Add(5*time.Minute), time.Minute)
		if err != nil || next.ID != errs[1].ID {
			t.Errorf("claim = %s, %v; want the error that is not waiting", next.ID.Hex(), err)
		}
	})

	t.Run("save completes and releases", func(t *testing.T) {
		d := model.Diagnosis{
			Status: model.DiagnosisCompleted, RootCause: "pool too small", Fix: "raise it",
			Model: "gemma3:4b", DurationMs: 8200, Finding: "connection_pool_exhaustion", At: now,
		}
		if err := s.SaveDiagnosis(ctx, errs[1].ID, d); err != nil {
			t.Fatal(err)
		}
		got := read(errs[1].ID)
		if got.DiagnosisStatus != model.DiagnosisCompleted || got.AIRootCause != "pool too small" ||
			got.AIModel != "gemma3:4b" || got.AIDurationMs != 8200 || got.DiagnosisLeaseUntil != nil {
			t.Errorf("saved = %+v", got)
		}
		if _, err := s.ClaimPendingError(ctx, now.Add(time.Hour), now.Add(time.Hour), time.Minute); err != nil {
			t.Fatalf("the other error should still be pending: %v", err)
		}
		if _, err := s.ClaimPendingError(ctx, now.Add(time.Hour), now.Add(time.Hour), time.Minute); !errors.Is(err, model.ErrNotFound) {
			t.Errorf("a COMPLETED error was claimed again: %v", err)
		}
	})

	t.Run("save of an unknown id", func(t *testing.T) {
		if err := s.SaveDiagnosis(ctx, bson.NewObjectID(), model.Diagnosis{Status: model.DiagnosisFailed}); !errors.Is(err, model.ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
	})
}

func TestClaimSkipsUnsettledErrors(t *testing.T) {
	s := newSchemaStore(t)
	ctx := testCtx(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	e := testLogs(1, model.SeverityError, bson.NewObjectID())
	e[0].Timestamp = now.Add(-5 * time.Second)
	e[0].DiagnosisStatus = model.DiagnosisPending
	if err := s.InsertErrorLogs(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimPendingError(ctx, now, now.Add(-20*time.Second), time.Minute); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound for a 5 s old error with a 20 s settle time", err)
	}
	if _, err := s.ClaimPendingError(ctx, now, now, time.Minute); err != nil {
		t.Fatalf("once settled it should be claimed: %v", err)
	}
}
