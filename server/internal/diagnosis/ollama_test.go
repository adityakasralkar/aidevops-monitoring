package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeOllama stands in for an Ollama server.
func fakeOllama(t *testing.T, chat http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tags", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"name":"gemma3:4b"},{"name":"qwen3:latest"}]}`))
	})
	if chat != nil {
		mux.HandleFunc("POST /api/chat", chat)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestOllamaCheck(t *testing.T) {
	srv := fakeOllama(t, nil)
	ctx := context.Background()

	if err := NewOllama(srv.URL, "gemma3:4b").Check(ctx); err != nil {
		t.Errorf("exact name: %v", err)
	}
	if err := NewOllama(srv.URL, "qwen3").Check(ctx); err != nil {
		t.Errorf("name without :latest: %v", err)
	}
	err := NewOllama(srv.URL, "llama3").Check(ctx)
	if err == nil || !strings.Contains(err.Error(), "ollama pull llama3") || !strings.Contains(err.Error(), "gemma3:4b") {
		t.Errorf("missing model: err = %v, want the pull command and the installed models", err)
	}
}

func TestOllamaCheckNotRunning(t *testing.T) {
	srv := fakeOllama(t, nil)
	srv.Close()
	if err := NewOllama(srv.URL, "gemma3:4b").Check(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

func TestOllamaComplete(t *testing.T) {
	var got ollamaRequest
	srv := fakeOllama(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write([]byte(`{"model":"gemma3:4b","message":{"role":"assistant","content":"{\"root_cause\":\"a\",\"suggested_fix\":\"b\"}"},"done":true}`))
	})

	raw, err := NewOllama(srv.URL+"/", "gemma3:4b").Complete(context.Background(), Prompt{System: "sys", User: "usr"})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := ParseAnswer(raw); err != nil || a.RootCause != "a" || a.Fix != "b" {
		t.Errorf("answer = %+v, %v", a, err)
	}
	if got.Model != "gemma3:4b" || got.Stream {
		t.Errorf("request model=%q stream=%v", got.Model, got.Stream)
	}
	if len(got.Messages) != 2 || got.Messages[0].Role != "system" || got.Messages[1].Content != "usr" {
		t.Errorf("messages = %+v", got.Messages)
	}
	if got.Options["temperature"] != float64(0) || got.Format == nil {
		t.Errorf("want temperature 0 and a JSON format, got options=%v format=%v", got.Options, got.Format)
	}
}

func TestOllamaCompleteErrors(t *testing.T) {
	t.Run("http error", func(t *testing.T) {
		srv := fakeOllama(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":"model 'x' not found"}`, http.StatusNotFound)
		})
		_, err := NewOllama(srv.URL, "x").Complete(context.Background(), Prompt{})
		if err == nil || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "404") {
			t.Errorf("err = %v, want a 404 error that is not ErrUnavailable", err)
		}
	})
	t.Run("not running", func(t *testing.T) {
		srv := fakeOllama(t, nil)
		srv.Close()
		_, err := NewOllama(srv.URL, "x").Complete(context.Background(), Prompt{})
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("err = %v, want ErrUnavailable", err)
		}
	})
	t.Run("too slow", func(t *testing.T) {
		release := make(chan struct{})
		srv := fakeOllama(t, func(http.ResponseWriter, *http.Request) {
			<-release // answers only after the client has given up
		})
		t.Cleanup(func() { close(release) }) // runs before the server closes
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := NewOllama(srv.URL, "x").Complete(ctx, Prompt{})
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnavailable) {
			t.Errorf("err = %v, want a deadline error that is not ErrUnavailable", err)
		}
	})
	t.Run("not chat json", func(t *testing.T) {
		srv := fakeOllama(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) })
		_, err := NewOllama(srv.URL, "x").Complete(context.Background(), Prompt{})
		if !errors.Is(err, errUnusable) {
			t.Errorf("err = %v, want errUnusable", err)
		}
	})
}
