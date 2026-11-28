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
	"slices"
	"strings"
	"sync/atomic"
)

// maxReplyBytes caps how much of a reply is read.
const maxReplyBytes = 1 << 20

// Ollama talks to a local Ollama server through its native chat API.
type Ollama struct {
	baseURL string
	model   string
	client  *http.Client

	// think is set by Check when the model can reason before answering.
	// It is slower but gave clearly better causes in our tests.
	think bool
	// noFormat is set once Ollama refuses a JSON schema for this model
	// (some engines, such as MLX on Apple chips, cannot enforce one).
	// The prompt still asks for JSON only, and ParseAnswer reads it.
	noFormat atomic.Bool
}

// NewOllama returns a provider for baseURL (e.g. http://localhost:11434)
// and model (e.g. "gemma4:e4b"). Each call is limited by its context.
func NewOllama(baseURL, model string) *Ollama {
	return &Ollama{baseURL: strings.TrimRight(baseURL, "/"), model: model, client: &http.Client{}}
}

func (o *Ollama) Name() string { return o.model }

// Thinking reports whether answers use the model's reasoning step.
func (o *Ollama) Thinking() bool { return o.think }

// Check confirms Ollama answers and the model is downloaded, so a typo in
// AI_MODEL is reported at start-up instead of on every error. It also
// reads what the model can do.
func (o *Ollama) Check(ctx context.Context) error {
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := o.call(ctx, http.MethodGet, "/api/tags", nil, &tags); err != nil {
		return err
	}
	var names []string
	found := false
	for _, m := range tags.Models {
		if m.Name == o.model || m.Name == o.model+":latest" {
			found = true
			break
		}
		names = append(names, m.Name)
	}
	if !found {
		return fmt.Errorf("model %q is not downloaded in Ollama (run: ollama pull %s); installed: %s",
			o.model, o.model, strings.Join(names, ", "))
	}

	var show struct {
		Capabilities []string `json:"capabilities"`
	}
	if err := o.call(ctx, http.MethodPost, "/api/show", map[string]string{"model": o.model}, &show); err != nil {
		return fmt.Errorf("read model details: %w", err)
	}
	o.think = slices.Contains(show.Capabilities, "thinking")
	return nil
}

// call sends a small JSON request and decodes the JSON reply into out.
func (o *Ollama) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, o.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := o.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v (is Ollama running at %s?)", ErrUnavailable, err, o.baseURL)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %s %s answered %d", ErrUnavailable, method, path, res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, maxReplyBytes)).Decode(out)
}

type ollamaRequest struct {
	Model     string          `json:"model"`
	Messages  []ollamaMessage `json:"messages"`
	Stream    bool            `json:"stream"`
	Format    any             `json:"format,omitempty"`
	Think     bool            `json:"think,omitempty"`
	Options   map[string]any  `json:"options"`
	KeepAlive string          `json:"keep_alive"`
}

type ollamaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// errNoFormat means Ollama cannot enforce a JSON schema for this model.
var errNoFormat = errors.New("structured output is unavailable")

// Complete asks for a JSON answer in the fixed shape. Temperature 0 and a
// fixed seed make the reply as repeatable as the model allows.
func (o *Ollama) Complete(ctx context.Context, p Prompt) (string, error) {
	req := ollamaRequest{
		Model: o.model,
		Messages: []ollamaMessage{
			{Role: "system", Content: p.System},
			{Role: "user", Content: p.User},
		},
		Think:     o.think,
		Options:   map[string]any{"temperature": 0, "seed": 42},
		KeepAlive: "30m", // keep the model in memory between errors
	}
	if !o.noFormat.Load() {
		req.Format = answerSchema
		out, err := o.chat(ctx, req)
		if !errors.Is(err, errNoFormat) {
			return out, err
		}
		o.noFormat.Store(true) // ask the same way from now on
		req.Format = nil
	}
	return o.chat(ctx, req)
}

func (o *Ollama) chat(ctx context.Context, r ollamaRequest) (string, error) {
	body, err := json.Marshal(r)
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
	if res.StatusCode == http.StatusNotImplemented && r.Format != nil && strings.Contains(string(raw), "structured output") {
		return "", errNoFormat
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
