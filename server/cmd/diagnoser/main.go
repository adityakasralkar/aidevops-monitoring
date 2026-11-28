// Command diagnoser explains serious errors with a language model.
//
// It runs next to the model (e.g. Ollama on the same machine), takes
// PENDING errors from MongoDB one by one and saves a likely root cause and
// a suggested fix. It only explains and suggests; it never changes code or
// restarts a service. It connects out to MongoDB and the model only, so it
// needs no open port.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/adityakasralkar/aidevops-monitoring/server/internal/config"
	"github.com/adityakasralkar/aidevops-monitoring/server/internal/diagnosis"
	"github.com/adityakasralkar/aidevops-monitoring/server/internal/store"
)

const (
	connectTimeout = 10 * time.Second
	schemaTimeout  = 30 * time.Second
	checkTimeout   = 10 * time.Second
	closeTimeout   = 10 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "diagnoser: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadDiagnoser()
	if err != nil {
		return err
	}
	logger := newLogger(cfg)
	slog.SetDefault(logger)
	logger.Info("starting diagnoser", "config", cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The model is checked first: a missing model is the most likely
	// mistake and the message says how to fix it.
	provider := diagnosis.NewOllama(cfg.BaseURL, cfg.Model)
	checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	err = provider.Check(checkCtx)
	cancel()
	if err != nil {
		return err
	}
	logger.Info("model ready", "provider", cfg.Provider, "model", provider.Name(), "thinking", provider.Thinking(), "url", cfg.BaseURL)

	db, err := connectDB(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = db.Close(closeCtx)
	}()
	logger.Info("connected to mongodb", "database", cfg.MongoDBName)

	worker := diagnosis.NewWorker(db, provider, diagnosis.Config{
		Workers:      cfg.Workers,
		Timeout:      cfg.Timeout,
		PollInterval: cfg.PollInterval,
	}, logger)
	logger.Info("waiting for errors to diagnose", "workers", cfg.Workers)
	worker.Run(ctx) // returns after Ctrl+C, once the current answers finish or time out
	logger.Info("diagnoser stopped")
	return nil
}

func connectDB(ctx context.Context, cfg config.Diagnoser) (*store.Store, error) {
	connectCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	db, err := store.Connect(connectCtx, cfg.MongoURI, cfg.MongoDBName)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	schemaCtx, cancel := context.WithTimeout(ctx, schemaTimeout)
	defer cancel()
	if err := db.EnsureSchema(schemaCtx); err != nil {
		_ = db.Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("ensure schema: %w", err)
	}
	return db, nil
}

func newLogger(cfg config.Diagnoser) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.AppEnv == config.EnvProduction {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
