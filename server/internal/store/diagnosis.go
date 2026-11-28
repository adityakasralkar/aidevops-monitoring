package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/model"
)

// ClaimPendingError takes the oldest PENDING error that happened before
// `settled` and that no diagnoser holds, marks it as held until now+lease
// and counts the attempt. The update is a single atomic operation, so two
// diagnosers can never take the same error.
// If a diagnoser dies, the lease runs out and the error is taken again.
// It returns model.ErrNotFound when nothing is waiting.
func (s *Store) ClaimPendingError(ctx context.Context, now, settled time.Time, lease time.Duration) (model.LogRecord, error) {
	filter := bson.D{
		{Key: "diagnosis_status", Value: model.DiagnosisPending},
		{Key: "timestamp", Value: bson.D{{Key: "$lte", Value: settled}}},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "diagnosis_lease_until", Value: bson.D{{Key: "$exists", Value: false}}}},
			bson.D{{Key: "diagnosis_lease_until", Value: bson.D{{Key: "$lte", Value: now}}}},
		}},
	}
	update := bson.D{
		{Key: "$set", Value: bson.D{{Key: "diagnosis_lease_until", Value: now.Add(lease)}}},
		{Key: "$inc", Value: bson.D{{Key: "diagnosis_attempts", Value: 1}}},
	}
	opts := options.FindOneAndUpdate().
		SetSort(bson.D{{Key: "timestamp", Value: 1}}).
		SetReturnDocument(options.After)

	var e model.LogRecord
	err := s.Collection(CollErrorLogs).FindOneAndUpdate(ctx, filter, update, opts).Decode(&e)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return model.LogRecord{}, model.ErrNotFound
	}
	if err != nil {
		return model.LogRecord{}, fmt.Errorf("claim pending error: %w", err)
	}
	return e, nil
}

// SaveDiagnosis stores the result on the error and releases it.
func (s *Store) SaveDiagnosis(ctx context.Context, id bson.ObjectID, d model.Diagnosis) error {
	set := bson.D{
		{Key: "diagnosis_status", Value: d.Status},
		{Key: "ai_root_cause", Value: d.RootCause},
		{Key: "ai_suggested_fix", Value: d.Fix},
		{Key: "ai_model", Value: d.Model},
		{Key: "ai_duration_ms", Value: d.DurationMs},
		{Key: "ai_finding", Value: d.Finding},
		{Key: "diagnosis_error", Value: d.Error},
		{Key: "diagnosed_at", Value: d.At},
	}
	update := bson.D{
		{Key: "$set", Value: set},
		{Key: "$unset", Value: bson.D{{Key: "diagnosis_lease_until", Value: ""}}},
	}
	res, err := s.Collection(CollErrorLogs).UpdateOne(ctx, bson.D{{Key: "_id", Value: id}}, update)
	if err != nil {
		return fmt.Errorf("save diagnosis: %w", err)
	}
	if res.MatchedCount == 0 {
		return model.ErrNotFound
	}
	return nil
}

// RetryErrorAt keeps the error PENDING but lets no diagnoser take it before
// `at`. Used when the model was unreachable or gave an unusable answer.
// countAttempt=false undoes the attempt counted by the claim (the model was
// simply not running, which is not the error's fault).
func (s *Store) RetryErrorAt(ctx context.Context, id bson.ObjectID, at time.Time, countAttempt bool) error {
	update := bson.D{{Key: "$set", Value: bson.D{{Key: "diagnosis_lease_until", Value: at}}}}
	if !countAttempt {
		update = append(update, bson.E{Key: "$inc", Value: bson.D{{Key: "diagnosis_attempts", Value: -1}}})
	}
	_, err := s.Collection(CollErrorLogs).UpdateOne(ctx, bson.D{{Key: "_id", Value: id}}, update)
	if err != nil {
		return fmt.Errorf("retry error later: %w", err)
	}
	return nil
}
