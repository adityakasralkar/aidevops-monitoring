package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"
)

// ProviderOllama is the only AI_PROVIDER built so far.
const ProviderOllama = "ollama"

// Diagnoser holds the settings of the diagnoser program, which explains
// serious errors with a language model. It shares the database settings
// with the server but needs none of its HTTP or ingestion settings.
type Diagnoser struct {
	AppEnv       string
	LogLevel     slog.Level
	MongoURI     string
	MongoDBName  string
	Provider     string
	BaseURL      string
	Model        string
	Workers      int
	Timeout      time.Duration
	PollInterval time.Duration
}

// LoadDiagnoser reads the diagnoser settings from the environment.
func LoadDiagnoser() (Diagnoser, error) {
	return loadDiagnoser(os.LookupEnv)
}

func loadDiagnoser(lookup func(string) (string, bool)) (Diagnoser, error) {
	r := &reader{lookup: lookup}
	cfg := Diagnoser{
		AppEnv:       r.oneOf("APP_ENV", EnvDevelopment, EnvDevelopment, EnvProduction),
		LogLevel:     r.logLevel("LOG_LEVEL", slog.LevelInfo),
		MongoURI:     r.mongoURI("MONGO_URI", "mongodb://localhost:27017"),
		MongoDBName:  r.dbName("MONGO_DB_NAME", "aidevops"),
		Provider:     r.oneOf("AI_PROVIDER", ProviderOllama, ProviderOllama),
		BaseURL:      r.httpURL("AI_BASE_URL", "http://localhost:11434"),
		Model:        r.required("AI_MODEL"),
		Workers:      r.intInRange("AI_WORKERS", 1, 1, 16),
		Timeout:      r.durationInRange("AI_TIMEOUT", 2*time.Minute, 5*time.Second, 10*time.Minute),
		PollInterval: r.durationInRange("AI_POLL_INTERVAL", 5*time.Second, time.Second, 5*time.Minute),
	}
	if err := errors.Join(r.errs...); err != nil {
		return Diagnoser{}, fmt.Errorf("invalid configuration:\n%w", err)
	}
	return cfg, nil
}

// LogValue shows the settings in the log with the Mongo password masked.
func (c Diagnoser) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", c.AppEnv),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("mongo_uri", redactURI(c.MongoURI)),
		slog.String("mongo_db_name", c.MongoDBName),
		slog.String("ai_provider", c.Provider),
		slog.String("ai_base_url", redactURI(c.BaseURL)),
		slog.String("ai_model", c.Model),
		slog.Int("ai_workers", c.Workers),
		slog.Duration("ai_timeout", c.Timeout),
		slog.Duration("ai_poll_interval", c.PollInterval),
	)
}

// required returns the value of key, or records an error if it is not set.
func (r *reader) required(key string) string {
	v, ok := r.get(key)
	if !ok {
		r.fail(key, "is required")
	}
	return v
}

// httpURL returns key as an http(s) address with a host, without a
// trailing slash. If key is not set, it returns def.
func (r *reader) httpURL(key, def string) string {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		r.fail(key, "must be an http:// or https:// address, e.g. http://localhost:11434")
		return def
	}
	return strings.TrimRight(v, "/")
}
