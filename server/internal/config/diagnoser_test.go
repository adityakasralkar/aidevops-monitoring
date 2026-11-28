package config

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadDiagnoserDefaults(t *testing.T) {
	got, err := loadDiagnoser(env(map[string]string{"AI_MODEL": "gemma3:4b"}))
	if err != nil {
		t.Fatal(err)
	}
	want := Diagnoser{
		AppEnv: EnvDevelopment, LogLevel: slog.LevelInfo,
		MongoURI: "mongodb://localhost:27017", MongoDBName: "aidevops",
		Provider: ProviderOllama, BaseURL: "http://localhost:11434", Model: "gemma3:4b",
		Workers: 1, Timeout: 2 * time.Minute, PollInterval: 5 * time.Second,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestLoadDiagnoserNeedsNoAdminSecret(t *testing.T) {
	// The diagnoser never serves HTTP, so the server's secret is not asked for.
	if _, err := loadDiagnoser(env(map[string]string{"AI_MODEL": "m"})); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadDiagnoserTrimsBaseURL(t *testing.T) {
	got, err := loadDiagnoser(env(map[string]string{"AI_MODEL": "m", "AI_BASE_URL": "http://gpu-box:11434/"}))
	if err != nil {
		t.Fatal(err)
	}
	if got.BaseURL != "http://gpu-box:11434" {
		t.Errorf("BaseURL = %q", got.BaseURL)
	}
}

func TestLoadDiagnoserInvalid(t *testing.T) {
	_, err := loadDiagnoser(env(map[string]string{
		"AI_PROVIDER":      "groq",
		"AI_BASE_URL":      "localhost:11434",
		"AI_WORKERS":       "50",
		"AI_TIMEOUT":       "1s",
		"AI_POLL_INTERVAL": "soon",
	}))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, key := range []string{"AI_MODEL", "AI_PROVIDER", "AI_BASE_URL", "AI_WORKERS", "AI_TIMEOUT", "AI_POLL_INTERVAL"} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error does not mention %s:\n%v", key, err)
		}
	}
}

func TestDiagnoserLogHidesMongoPassword(t *testing.T) {
	cfg, err := loadDiagnoser(env(map[string]string{"AI_MODEL": "m", "MONGO_URI": "mongodb+srv://u:topsecret@c.example.net"}))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("start", "config", cfg)
	if strings.Contains(buf.String(), "topsecret") {
		t.Errorf("log shows the password: %s", buf.String())
	}
}
