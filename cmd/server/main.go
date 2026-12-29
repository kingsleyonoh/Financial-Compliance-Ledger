// Package main is the entry point for the Financial Compliance Ledger server.
// It wires all dependencies and starts the HTTP server with graceful shutdown.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/api"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/api/handlers"
	mw "github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/api/middleware"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/config"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/engine"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/notify"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/report"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/store"
)

func main() {
	cfg := config.Load()
	logger := newLogger(cfg.LogLevel)

	logger.Info().Msg("starting Financial Compliance Ledger server")

	pool, err := initDatabase(cfg, logger)
	if err != nil {
		logger.Fatal().Err(err).Msg("failed to initialize database")
	}
	defer pool.Close()

	// Shared lifecycle context for all background workers
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	healthHandler := handlers.NewHealthHandler(pool, cfg.NATSURL)
	tenantHandler := handlers.NewTenantHandler(pool, &cfg)

	ds := store.NewDiscrepancyStore(pool)
	es := store.NewEventStore(pool)
	rs := store.NewRuleStore(pool)
	rptStore := store.NewReportStore(pool)
	discrepancyHandler := handlers.NewDiscrepancyHandler(ds, es)
	rulesHandler := handlers.NewRulesHandler(rs)
	statsHandler := handlers.NewStatsHandler(pool)

	if err := os.MkdirAll(cfg.ReportStoragePath, 0o755); err != nil {
		logger.Warn().Err(err).Msg("failed to create report storage directory")
	}

	reportGen := report.NewReportGenerator(
		ds, es, rptStore, cfg.ReportStoragePath, cfg.ReportMaxEvents, logger)
	reportsHandler := handlers.NewReportsHandler(rptStore, reportGen)
	reportsHandler.SetStoragePath(cfg.ReportStoragePath)
	reportsHandler.SetBaseContext(ctx)
	reportsHandler.SetLogger(logger)

	metricsHandler := handlers.NewMetricsHandler()

	router := api.NewRouter(api.RouterDeps{
		Pool:               pool,
		Logger:             logger,
		Config:             &cfg,
		HealthHandler:      healthHandler,
		TenantHandler:      tenantHandler,
		DiscrepancyHandler: discrepancyHandler,
		RulesHandler:       rulesHandler,
		StatsHandler:       statsHandler,
		ReportsHandler:     reportsHandler,
		MetricsHandler:     metricsHandler,
	})

	// Start NATS JetStream ingestion consumer only when explicitly configured
	var ingestion *engine.Ingestion
	if strings.TrimSpace(cfg.NATSURL) != "" {
		ing, ingErr := engine.NewIngestion(&cfg, ds, es, pool, logger)
		if ingErr != nil {
			logger.Warn().Err(ingErr).Msg("failed to create NATS ingestion consumer — running without event ingestion")
		} else if startErr := ing.Start(ctx); startErr != nil {
			logger.Warn().Err(startErr).Msg("failed to start NATS ingestion consumer")
		} else {
			ingestion = ing
		}
	} else {
		logger.Info().Msg("NATS_URL not set — running without NATS event ingestion (standalone mode)")
	}

	hubClient := notify.NewHubClient(&cfg, logger)
	ns := store.NewNotificationStore(pool)

	var wg sync.WaitGroup
	escalationInterval := time.Duration(cfg.EscalationIntervalMinutes) * time.Minute
	escEngine := engine.NewEscalationEngine(rs, ds, es, pool, logger, escalationInterval)
	escEngine.WithNotifications(ns, hubClient)
	startWorker(&wg, func() { escEngine.Start(ctx) })

	retrier := engine.NewNotificationRetrier(ns, hubClient, cfg.MaxNotificationRetries, logger)
	startWorker(&wg, func() { retrier.Start(ctx) })

	ragFeeder := engine.NewRAGFeeder(&cfg, ds, es, logger)
	ragSyncer := engine.NewRAGSyncer(ragFeeder, ds, logger)
	startWorker(&wg, func() { ragSyncer.StartSync(ctx) })

	metricsCollector := engine.NewMetricsCollector(pool, logger)
	startWorker(&wg, func() { metricsCollector.Start(ctx) })

	reportCleaner := engine.NewReportCleaner(rptStore, cfg.ReportStoragePath, logger)
	startWorker(&wg, func() { reportCleaner.Start(ctx) })

	srv := newHTTPServer(cfg.Port, router)
	serverErrCh := make(chan error, 1)
	go startServer(srv, logger, serverErrCh)

	waitForShutdown(srv, logger, serverErrCh, cancel, ingestion, reportsHandler, &wg)
}

// newHTTPServer builds the HTTP server with hardened timeouts and header bounds.
func newHTTPServer(port string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              fmt.Sprintf(":%s", port),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

// startWorker runs a background worker tracked by the shared WaitGroup.
func startWorker(wg *sync.WaitGroup, fn func()) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		fn()
	}()
}

// newLogger creates a zerolog.Logger based on the configured log level.
func newLogger(level string) zerolog.Logger {
	return mw.NewLogger(level)
}

// initDatabase creates the PostgreSQL pool and runs migrations.
func initDatabase(
	cfg config.Config, logger zerolog.Logger,
) (*pgxpool.Pool, error) {
	if cfg.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL is required")
	}

	logger.Info().Msg("connecting to PostgreSQL")
	pool, err := store.NewPostgresPool(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("creating pool: %w", err)
	}

	logger.Info().Msg("running database migrations")
	if err := store.RunMigrations(cfg.DatabaseURL, "file://migrations"); err != nil {
		pool.Close()
		return nil, fmt.Errorf("running migrations: %w", err)
	}

	logger.Info().Msg("database ready")
	return pool, nil
}

// startServer starts the HTTP server and reports unexpected listen errors.
func startServer(srv *http.Server, logger zerolog.Logger, errCh chan<- error) {
	logger.Info().
		Str("addr", srv.Addr).
		Msg("HTTP server listening")

	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		errCh <- err
	}
}

// waitForShutdown coordinates graceful shutdown of the HTTP server,
// NATS consumer, background report jobs, and periodic workers before pool.Close().
func waitForShutdown(
	srv *http.Server,
	logger zerolog.Logger,
	serverErrCh <-chan error,
	cancel context.CancelFunc,
	ingestion *engine.Ingestion,
	reportsHandler *handlers.ReportsHandler,
	wg *sync.WaitGroup,
) {
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	select {
	case sig := <-quit:
		logger.Info().Str("signal", sig.String()).Msg("shutting down server")
	case err := <-serverErrCh:
		logger.Error().Err(err).Msg("HTTP server exited unexpectedly; shutting down")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error().Err(err).Msg("server forced to shutdown")
	}

	cancel()
	if ingestion != nil {
		if err := ingestion.Stop(); err != nil {
			logger.Warn().Err(err).Msg("failed to stop NATS ingestion cleanly")
		}
	}

	waitDone := make(chan struct{})
	go func() {
		if reportsHandler != nil {
			reportsHandler.Wait()
		}
		wg.Wait()
		close(waitDone)
	}()

	select {
	case <-waitDone:
		logger.Info().Msg("server and background workers stopped gracefully")
	case <-time.After(15 * time.Second):
		logger.Warn().Msg("timed out waiting for background workers to exit")
	}
}
