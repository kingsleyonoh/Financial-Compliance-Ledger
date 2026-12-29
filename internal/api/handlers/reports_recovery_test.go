package handlers

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/store"
)

type panicGenerator struct {
	msg string
}

func (p panicGenerator) Generate(_ context.Context, _ uuid.UUID, _ *domain.Report) error {
	panic(p.msg)
}

type noopGenerator struct{}

func (noopGenerator) Generate(_ context.Context, _ uuid.UUID, _ *domain.Report) error {
	return nil
}

func TestReportsHandler_LaunchGeneration_LogsRecoveredPanic(t *testing.T) {
	var logBuf bytes.Buffer
	h := NewReportsHandler(nil, nil)
	h.SetLogger(zerolog.New(&logBuf))
	h.reportGenerator = panicGenerator{msg: "boom-report-panic"}

	tid := uuid.New()
	rpt := &domain.Report{
		ID:         uuid.New().String(),
		ReportType: domain.ReportTypeDailySummary,
		Status:     domain.ReportStatusPending,
	}

	h.launchGeneration(tid, rpt)
	h.Wait()

	logged := logBuf.String()
	assert.Contains(t, logged, "recovered panic during background report generation")
	assert.Contains(t, logged, "boom-report-panic")
	assert.Contains(t, logged, rpt.ID)
}

func TestReportsHandler_LaunchGeneration_MarksFailedOnPanicAndCancel(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set; skipping DB-backed panic/cancel test")
	}

	require.NoError(t, store.RunMigrations(dsn, "file://../../../migrations"))

	pool, err := store.NewPostgresPool(dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	rs := store.NewReportStore(pool)
	ctx := context.Background()

	// Seed isolated tenant
	tenantID := uuid.New()
	_, err = pool.Exec(ctx,
		`INSERT INTO tenants (id, name, api_key, is_active)
		 VALUES ($1, $2, $3, true)`,
		tenantID,
		"report-panic-cancel-"+tenantID.String()[:8],
		"test-api-key-"+tenantID.String()[:8],
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM reports WHERE tenant_id = $1`, tenantID)
		_, _ = pool.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, tenantID)
	})

	t.Run("panic marks report failed and logs", func(t *testing.T) {
		var logBuf bytes.Buffer
		h := NewReportsHandler(rs, nil)
		h.SetLogger(zerolog.New(&logBuf))
		h.reportGenerator = panicGenerator{msg: "db-backed-panic"}

		created, err := rs.Create(ctx, tenantID, &domain.Report{
			ReportType: domain.ReportTypeDailySummary,
			Title:      "Panic Report",
			Parameters: map[string]interface{}{"date_from": "2024-01-01", "date_to": "2024-01-31"},
			Status:     domain.ReportStatusPending,
		})
		require.NoError(t, err)

		h.launchGeneration(tenantID, created)
		h.Wait()

		reportID, err := uuid.Parse(created.ID)
		require.NoError(t, err)
		got, err := rs.GetByID(ctx, tenantID, reportID)
		require.NoError(t, err)
		assert.Equal(t, domain.ReportStatusFailed, got.Status)
		assert.Contains(t, logBuf.String(), "db-backed-panic")
	})

	t.Run("cancelled base context marks report failed", func(t *testing.T) {
		var logBuf bytes.Buffer
		h := NewReportsHandler(rs, nil)
		h.SetLogger(zerolog.New(&logBuf))
		h.reportGenerator = noopGenerator{}

		// Pre-fill semaphore so launchGeneration hits parentCtx.Done() deterministically
		for i := 0; i < cap(h.sem); i++ {
			h.sem <- struct{}{}
		}
		defer func() {
			for i := 0; i < cap(h.sem); i++ {
				<-h.sem
			}
		}()

		cancelledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		h.SetBaseContext(cancelledCtx)

		created, err := rs.Create(ctx, tenantID, &domain.Report{
			ReportType: domain.ReportTypeDailySummary,
			Title:      "Cancelled Report",
			Parameters: map[string]interface{}{"date_from": "2024-01-01", "date_to": "2024-01-31"},
			Status:     domain.ReportStatusPending,
		})
		require.NoError(t, err)

		h.launchGeneration(tenantID, created)
		h.Wait()

		reportID, err := uuid.Parse(created.ID)
		require.NoError(t, err)
		got, err := rs.GetByID(ctx, tenantID, reportID)
		require.NoError(t, err)
		assert.Equal(t, domain.ReportStatusFailed, got.Status)
		assert.Contains(t, logBuf.String(), "cancelled before start")
	})
}
