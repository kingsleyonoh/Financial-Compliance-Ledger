// Package store provides database access for the Financial Compliance Ledger.
// It manages PostgreSQL connection pooling and schema migrations.
package store

import (
	"context"
	"fmt"
	"net/url"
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
	secrets := extractDSNSecrets(databaseURL, nil)
	poolCfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parsing postgres config: %s", config.SanitizeError(err, secrets...))
	}

	hasParam := dsnParamChecker(databaseURL)
	if !hasParam("pool_max_conns") {
		poolCfg.MaxConns = defaultPoolMaxConns
	}
	if !hasParam("pool_min_conns") {
		poolCfg.MinConns = defaultPoolMinConns
	}
	if !hasParam("pool_max_conn_lifetime") {
		poolCfg.MaxConnLifetime = defaultPoolMaxConnLifetime
	}
	if !hasParam("pool_max_conn_idle_time") {
		poolCfg.MaxConnIdleTime = defaultPoolMaxConnIdleTime
	}
	if !hasParam("pool_health_check_period") {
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

	secrets := extractDSNSecrets(databaseURL, poolCfg)

	ctx, cancel := context.WithTimeout(context.Background(), defaultPoolConnectTimeout)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("creating postgres pool: %s", config.SanitizeError(err, secrets...))
	}

	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging postgres: %s", config.SanitizeError(err, secrets...))
	}

	return pool, nil
}

// RunMigrations runs all pending up migrations against the database at
// the given URL. migrationsPath should be a file:// URI pointing to the
// migrations directory (e.g., "file://migrations" from the project root,
// or "file://../../migrations" from a sub-package). If the database is
// already up to date, it returns nil (no error).
func RunMigrations(databaseURL, migrationsPath string) error {
	secrets := extractDSNSecrets(databaseURL, nil)

	m, err := migrate.New(migrationsPath, databaseURL)
	if err != nil {
		return fmt.Errorf("creating migrate instance: %s", config.SanitizeError(err, secrets...))
	}
	defer func() {
		_, _ = m.Close()
	}()

	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("running migrations: %s", config.SanitizeError(err, secrets...))
	}

	return nil
}

// dsnParamChecker returns a predicate checking whether a given parameter name
// was explicitly supplied in databaseURL's parsed query parameters (or libpq
// keyword/value pairs for non-URI DSNs), avoiding raw substring matches against
// usernames, passwords, or hosts.
func dsnParamChecker(databaseURL string) func(string) bool {
	if u, err := url.Parse(databaseURL); err == nil && u.Scheme != "" {
		q := u.Query()
		return q.Has
	}
	// If databaseURL is URI-style (e.g. contains an unescaped '@' in password
	// accepted by pgxpool.ParseConfig), parse only the query string after '?'.
	if strings.Contains(databaseURL, "://") {
		if _, rawQuery, ok := strings.Cut(databaseURL, "?"); ok {
			if fragIdx := strings.IndexByte(rawQuery, '#'); fragIdx >= 0 {
				rawQuery = rawQuery[:fragIdx]
			}
			if q, err := url.ParseQuery(rawQuery); err == nil {
				return q.Has
			}
		}
		return func(string) bool { return false }
	}
	kv := parseKeywordDSN(databaseURL)
	return func(key string) bool {
		_, ok := kv[key]
		return ok
	}
}

// extractDSNSecrets extracts any password from the parsed pool config, URI
// userinfo/query parameters, raw authority fallback, or libpq keyword/value DSN
// so error sanitization never leaks credentials.
func extractDSNSecrets(databaseURL string, poolCfg *pgxpool.Config) []string {
	seen := make(map[string]struct{}, 3)
	var secrets []string
	add := func(s string) {
		if s == "" {
			return
		}
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			secrets = append(secrets, s)
		}
	}

	if poolCfg != nil && poolCfg.ConnConfig != nil {
		add(poolCfg.ConnConfig.Password)
	}

	if u, err := url.Parse(databaseURL); err == nil && u.Scheme != "" {
		if u.User != nil {
			if pw, ok := u.User.Password(); ok {
				add(pw)
			}
		}
		add(u.Query().Get("password"))
	} else {
		// Fallback for malformed URLs (e.g., unescaped '@' in password or invalid host)
		if idx := strings.Index(databaseURL, "://"); idx >= 0 {
			rest := databaseURL[idx+3:]
			if end := strings.IndexAny(rest, "/?#"); end >= 0 {
				rest = rest[:end]
			}
			if at := strings.LastIndex(rest, "@"); at > 0 {
				userinfo := rest[:at]
				if colon := strings.Index(userinfo, ":"); colon >= 0 {
					rawPW := userinfo[colon+1:]
					add(rawPW)
					if unescaped, uerr := url.QueryUnescape(rawPW); uerr == nil {
						add(unescaped)
					}
				}
			}
		}
		if kv := parseKeywordDSN(databaseURL); kv["password"] != "" {
			add(kv["password"])
		}
	}

	return secrets
}

// parseKeywordDSN extracts top-level key=value pairs from a libpq keyword DSN.
func parseKeywordDSN(dsn string) map[string]string {
	params := make(map[string]string)
	for _, field := range strings.Fields(dsn) {
		k, v, ok := strings.Cut(field, "=")
		if !ok || k == "" {
			continue
		}
		params[k] = strings.Trim(v, "'\"")
	}
	return params
}
