package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/store"
)

func TestDefaultPoolConfig_SetsBoundedLimits(t *testing.T) {
	cfg, err := store.DefaultPoolConfig("postgres://fcl:secret@localhost:5432/compliance_ledger")
	require.NoError(t, err)

	assert.Equal(t, int32(25), cfg.MaxConns)
	assert.Equal(t, int32(2), cfg.MinConns)
	assert.Equal(t, 30*time.Minute, cfg.MaxConnLifetime)
	assert.Equal(t, 5*time.Minute, cfg.MaxConnIdleTime)
	assert.Equal(t, 1*time.Minute, cfg.HealthCheckPeriod)
	assert.Equal(t, 10*time.Second, cfg.ConnConfig.ConnectTimeout)
}

func TestDefaultPoolConfig_RespectsURLOverrides(t *testing.T) {
	dsn := "postgres://fcl:secret@localhost:5432/compliance_ledger?pool_max_conns=12&pool_min_conns=1&pool_max_conn_lifetime=10m&pool_max_conn_idle_time=2m"
	cfg, err := store.DefaultPoolConfig(dsn)
	require.NoError(t, err)

	assert.Equal(t, int32(12), cfg.MaxConns)
	assert.Equal(t, int32(1), cfg.MinConns)
	assert.Equal(t, 10*time.Minute, cfg.MaxConnLifetime)
	assert.Equal(t, 2*time.Minute, cfg.MaxConnIdleTime)
}

func TestDefaultPoolConfig_SanitizesCredentialsOnError(t *testing.T) {
	_, err := store.DefaultPoolConfig("postgres://admin:top_secret_pw@bad host:notaport/db")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "top_secret_pw")

	_, errAt := store.DefaultPoolConfig("postgres://admin:p@ssword_secret@bad host:notaport/ledger")
	require.Error(t, errAt)
	assert.NotContains(t, errAt.Error(), "ssword_secret")
	assert.NotContains(t, errAt.Error(), "p@ssword_secret")

	// pgx accepts unescaped '@' in password; verify pool query params still parse cleanly
	cfgAt, errValidAt := store.DefaultPoolConfig("postgres://admin:p@ssword_secret@localhost:5432/ledger?pool_max_conns=14")
	require.NoError(t, errValidAt)
	assert.Equal(t, int32(14), cfgAt.MaxConns)

	// NewPostgresPool must pass the parsed DSN password into SanitizeError on connection failure
	_, errConn := store.NewPostgresPool("postgres://admin:p@ssword_secret@127.0.0.1:1/ledger?connect_timeout=1")
	require.Error(t, errConn)
	assert.NotContains(t, errConn.Error(), "ssword_secret")
	assert.NotContains(t, errConn.Error(), "p@ssword_secret")
}

func TestDefaultPoolConfig_IgnoresPoolParamNameInsidePassword(t *testing.T) {
	dsn := "postgres://fcl:pool_max_conns@localhost:5432/compliance_ledger"
	cfg, err := store.DefaultPoolConfig(dsn)
	require.NoError(t, err)
	assert.Equal(t, int32(25), cfg.MaxConns, "pool_max_conns inside password must not override default MaxConns")
}

func TestRunMigrations_SanitizesDSNPasswordOnError(t *testing.T) {
	err := store.RunMigrations("postgres://admin:mig_secret_pw_42@127.0.0.1:1/ledger?sslmode=disable", "file:///nonexistent/migrations")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "mig_secret_pw_42")
}

func TestEventStore_ListByDiscrepancies_BatchQuery(t *testing.T) {
	pool := newTestPool(t)
	es := store.NewEventStore(pool)

	tenantA := seedTenant(t, pool, "batch-events-a")
	tenantB := seedTenant(t, pool, "batch-events-b")
	t.Cleanup(func() { cleanupTenantData(t, pool, tenantA, tenantB) })

	ctx := context.Background()

	// Empty slice returns empty slice without querying DB
	emptyEvents, err := es.ListByDiscrepancies(ctx, tenantA, nil)
	require.NoError(t, err)
	assert.Empty(t, emptyEvents)

	d1 := seedDiscrepancy(t, pool, tenantA, "ext-b1", domain.SeverityHigh, domain.StatusOpen)
	d2 := seedDiscrepancy(t, pool, tenantA, "ext-b2", domain.SeverityLow, domain.StatusOpen)
	dOther := seedDiscrepancy(t, pool, tenantB, "ext-b3", domain.SeverityHigh, domain.StatusOpen)

	_, err = es.Append(ctx, tenantA, domain.NewLedgerEvent(tenantA.String(), d1.String(), domain.EventReceived, "sys", domain.ActorSystem, nil))
	require.NoError(t, err)
	_, err = es.Append(ctx, tenantA, domain.NewLedgerEvent(tenantA.String(), d2.String(), domain.EventReceived, "sys", domain.ActorSystem, nil))
	require.NoError(t, err)
	_, err = es.Append(ctx, tenantA, domain.NewLedgerEvent(tenantA.String(), d1.String(), domain.EventAcknowledged, "user", domain.ActorUser, nil))
	require.NoError(t, err)
	_, err = es.Append(ctx, tenantB, domain.NewLedgerEvent(tenantB.String(), dOther.String(), domain.EventReceived, "sys", domain.ActorSystem, nil))
	require.NoError(t, err)

	// Query tenantA with all 3 IDs — must only return tenantA's 3 events in chronological sequence order
	events, err := es.ListByDiscrepancies(ctx, tenantA, []uuid.UUID{d1, d2, dOther})
	require.NoError(t, err)
	require.Len(t, events, 3)
	assert.Less(t, events[0].SequenceNum, events[1].SequenceNum)
	assert.Less(t, events[1].SequenceNum, events[2].SequenceNum)
	for _, ev := range events {
		assert.Equal(t, tenantA.String(), ev.TenantID)
	}

	// Verify ExistingEventDiscrepancyIDs batch dedup
	existing, err := es.ExistingEventDiscrepancyIDs(ctx, tenantA, []uuid.UUID{d1, d2}, domain.EventAcknowledged)
	require.NoError(t, err)
	assert.Len(t, existing, 1)
	_, hasD1 := existing[d1]
	_, hasD2 := existing[d2]
	assert.True(t, hasD1)
	assert.False(t, hasD2)
}

func TestDiscrepancyStore_List_CursorTenantIsolation(t *testing.T) {
	pool := newTestPool(t)
	ds := store.NewDiscrepancyStore(pool)

	tenantA := seedTenant(t, pool, "cursor-iso-a")
	tenantB := seedTenant(t, pool, "cursor-iso-b")
	t.Cleanup(func() { cleanupTenantData(t, pool, tenantA, tenantB) })

	ctx := context.Background()
	seedDiscrepancy(t, pool, tenantA, "ext-ca-1", domain.SeverityHigh, domain.StatusOpen)
	bDisc := seedDiscrepancy(t, pool, tenantB, "ext-cb-1", domain.SeverityHigh, domain.StatusOpen)

	// Passing tenantB's discrepancy ID as cursor for tenantA must NOT return rows via cross-tenant subquery
	results, _, err := ds.List(ctx, tenantA, store.ListFilters{
		Cursor: bDisc.String(),
		Limit:  10,
	})
	require.NoError(t, err)
	assert.Empty(t, results, "cross-tenant cursor must not match rows from another tenant")
}
