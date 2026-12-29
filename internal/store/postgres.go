// Package store provides database access for the Financial Compliance Ledger.
// It manages PostgreSQL connection pooling and schema migrations.
package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/config"
)

const (
	defaultPoolMaxConns          int32 = 25
	defaultPoolMinConns          int32 = 2
	defaultPoolMaxConnLifetime         = 30 * time.Minute
	defaultPoolMaxConnIdleTime         = 5 * time.Minute
	defaultPoolHealthCheckPeriod       = 1 * time.Minute
	defaultPoolConnectTimeout          = 10 * time.Second
)

// DefaultPoolConfig parses databaseURL and applies bounded connection pool
// defaults unless explicitly overridden in the connection string.
func DefaultPoolConfig(databaseURL string) (*pgxpool.Config, error) {
	poolCfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parsing postgres config: %s", config.SanitizeError(err))
	}

	if !strings.Contains(databaseURL, "pool_max_conns") {
		poolCfg.MaxConns = defaultPoolMaxConns
	}
	if !strings.Contains(databaseURL, "pool_min_conns") {
		poolCfg.MinConns = defaultPoolMinConns
	}
	if !strings.Contains(databaseURL, "pool_max_conn_lifetime") {
		poolCfg.MaxConnLifetime = defaultPoolMaxConnLifetime
	}
	if !strings.Contains(databaseURL, "pool_max_conn_idle_time") {
		poolCfg.MaxConnIdleTime = defaultPoolMaxConnIdleTime
	}
	if !strings.Contains(databaseURL, "pool_health_check_period") {
		poolCfg.HealthCheckPeriod = defaultPoolHealthCheckPeriod
	}
	if poolCfg.ConnConfig.ConnectTimeout == 0 {
		poolCfg.ConnConfig.ConnectTimeout = defaultPoolConnectTimeout
	}

	return poolCfg, nil
}

// NewPostgresPool creates a pgxpool connection pool from the given
// database URL with bounded pool limits. It pings the database to verify
// connectivity before returning.
func NewPostgresPool(databaseURL string) (*pgxpool.Pool, error) {
	poolCfg, err := DefaultPoolConfig(databaseURL)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultPoolConnectTimeout)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("creating postgres pool: %s", config.SanitizeError(err))
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging postgres: %s", config.SanitizeError(err))
	}

	return pool, nil
}

// RunMigrations runs all pending up migrations against the database at
// the given URL. migrationsPath should be a file:// URI pointing to the
// migrations directory (e.g., "file://migrations" from the project root,
// or "file://../../migrations" from a sub-package). If the database is
// already up to date, it returns nil (no error).
func RunMigrations(databaseURL, migrationsPath string) error {
	m, err := migrate.New(migrationsPath, databaseURL)
	if err != nil {
		return fmt.Errorf("creating migrate instance: %s", config.SanitizeError(err))
	}
	defer func() {
		_, _ = m.Close()
	}()

	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("running migrations: %s", config.SanitizeError(err))
	}

	return nil
}
