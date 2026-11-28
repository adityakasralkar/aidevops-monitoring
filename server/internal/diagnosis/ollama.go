package diagnosis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// maxReplyBytes caps how much of a reply is read.
const maxReplyBytes = 1 << 20

// Ollama talks to a local Ollama server through its native chat API.
type Ollama struct {
	baseURL string
	model   string
	client  *http.Client
}

// NewOllama returns a provider for baseURL (e.g. http://localhost:11434)
// and model (e.g. "gemma3:4b"). Each call is limited by its context.
func NewOllama(baseURL, model string) *Ollama {
	return &Ollama{baseURL: strings.TrimRight(baseURL, "/"), model: model, client: &http.Client{}}
}

func (o *Ollama) Name() string { return o.model }

// Check confirms Ollama answers and the model is downloaded, so a typo in
// AI_MODEL is reported at start-up instead of on every error.
func (o *Ollama) Check(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, o.baseURL+"/api/tags", nil)
	if err != nil {
		return err
	}
	res, err := o.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v (is Ollama running at %s?)", ErrUnavailable, err, o.baseURL)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: GET /api/tags answered %d", ErrUnavailable, res.StatusCode)
	}
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxReplyBytes)).Decode(&tags); err != nil {
		return fmt.Errorf("read model list: %w", err)
	}
	var names []string
	for _, m := range tags.Models {
		if m.Name == o.model || m.Name == o.model+":latest" {
			return nil
		}
		names = append(names, m.Name)
	}
	return fmt.Errorf("model %q is not downloaded in Ollama (run: ollama pull %s); installed: %s",
		o.model, o.model, strings.Join(names, ", "))
}

type ollamaRequest struct {
	Model     string          `json:"model"`
	Messages  []ollamaMessage `json:"messages"`
	Stream    bool            `json:"stream"`
	Format    any             `json:"format"`
	Options   map[string]any  `json:"options"`
	KeepAlive string          `json:"keep_alive"`
}

type ollamaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Complete asks for a JSON answer in the fixed shape. Temperature 0 and a
// fixed seed make the reply as repeatable as the model allows.
func (o *Ollama) Complete(ctx context.Context, p Prompt) (string, error) {
	body, err := json.Marshal(ollamaRequest{
		Model: o.model,
		Messages: []ollamaMessage{
			{Role: "system", Content: p.System},
			{Role: "user", Content: p.User},
		},
		Stream:    false,
		Format:    answerSchema,
		Options:   map[string]any{"temperature": 0, "seed": 42},
		KeepAlive: "30m", // keep the model in memory between errors
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.baseURL+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := o.client.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) && !urlErr.Timeout() && ctx.Err() == nil {
			return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		return "", fmt.Errorf("model call: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxReplyBytes))
	if err != nil {
		return "", fmt.Errorf("read model reply: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("model answered %d: %s", res.StatusCode, cut(string(raw), 300))
	}
	var out struct {
		Message ollamaMessage `json:"message"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%w: reply is not chat JSON: %v", errUnusable, err)
	}
	return out.Message.Content, nil
}
