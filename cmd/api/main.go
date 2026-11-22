package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/wiredmartian/secure-statement-delivery/internal/config"
	"github.com/wiredmartian/secure-statement-delivery/internal/database"
	"github.com/wiredmartian/secure-statement-delivery/internal/server"
	"github.com/wiredmartian/secure-statement-delivery/internal/statement"
	"github.com/wiredmartian/secure-statement-delivery/internal/storage"
	"github.com/wiredmartian/secure-statement-delivery/internal/worker"
)

const maxGenerationAttempts = 3

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	if os.Getenv(gin.EnvGinMode) == "" {
		gin.SetMode(gin.ReleaseMode)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	// ECS sends SIGTERM before stopping a task.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	// Apply pending migrations before serving. Safe with several tasks
	// starting at once: they take turns on an advisory lock.
	if err := database.Migrate(ctx, pool); err != nil {
		return err
	}

	store, err := storage.New(ctx, storage.Options{Bucket: cfg.S3Bucket, Region: cfg.AWSRegion})
	if err != nil {
		return err
	}

	// Statement generation runs in-process: a goroutine pool fed by the API,
	// with a sweeper that recovers anything the in-memory queue lost.
	generator := statement.NewGenerator(pool, store, statement.GeneratorConfig{
		BankName:    cfg.BankName,
		Retention:   cfg.StatementRetention,
		MaxAttempts: maxGenerationAttempts,
	}, log)
	workers := worker.New(cfg.WorkerConcurrency, 256, generator.Generate, log)
	workers.Start()

	sweepCtx, stopSweeper := context.WithCancel(context.Background())
	defer stopSweeper()
	go statement.NewSweeper(pool, store, workers, maxGenerationAttempts, log).Run(sweepCtx, 15*time.Second)

	engine, err := server.New(server.Deps{Config: cfg, Logger: log, DB: pool, Store: store, Queue: workers})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           engine,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err = <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	case <-ctx.Done():
		log.Info("shutting down")
	}

	// Stop accepting requests, then let in-flight statements finish. ECS gives
	// 30s by default between SIGTERM and SIGKILL.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if serr := srv.Shutdown(shutdownCtx); serr != nil && err == nil {
		err = serr
	}
	stopSweeper()
	if werr := workers.Shutdown(shutdownCtx); werr != nil {
		log.Warn("workers did not finish before shutdown deadline; unfinished statements will be retried", "error", werr)
	}
	return err
}
