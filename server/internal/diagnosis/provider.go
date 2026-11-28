package diagnosis

import (
	"context"
	"errors"
)

// Provider is a language model service. Only Ollama is built today; other
// hosted services can be added behind the same interface.
type Provider interface {
	// Name is the model, e.g. "gemma3:4b"; it is saved with every answer.
	Name() string
	// Check confirms the service is running and has the model.
	Check(ctx context.Context) error
	// Complete sends the prompt and returns the raw reply text.
	Complete(ctx context.Context, p Prompt) (string, error)
}

// ErrUnavailable means the model service could not be reached. The error
// being diagnosed is not at fault, so it is retried without counting a try.
var ErrUnavailable = errors.New("model service unavailable")
