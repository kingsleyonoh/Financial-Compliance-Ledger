package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/config"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/engine"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/store"
)

func TestNewIngestion_EmptyNATSURL_FailsClosed(t *testing.T) {
	cfg := &config.Config{NATSURL: ""}
	ing, err := engine.NewIngestion(cfg, nil, nil, nil, zerolog.Nop())

	require.Error(t, err)
	assert.Nil(t, ing)
	assert.Contains(t, err.Error(), "not configured")
}

func TestRAGFeeder_FailClosedWhenMissingURLOrAPIKey(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
	}{
		{
			name: "missing URL",
			cfg:  config.Config{RAGFeedEnabled: true, RAGPlatformAPIKey: "rag-key"},
		},
		{
			name: "missing API key",
			cfg:  config.Config{RAGFeedEnabled: true, RAGPlatformURL: "http://127.0.0.1:1"},
		},
		{
			name: "explicitly disabled",
			cfg:  config.Config{RAGFeedEnabled: false, RAGPlatformURL: "http://127.0.0.1:1", RAGPlatformAPIKey: "rag-key"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feeder := engine.NewRAGFeeder(&tc.cfg, nil, nil, zerolog.Nop())
			assert.False(t, feeder.Enabled())

			// Calling FeedResolved with nil stores must safely no-op without panicking
			err := feeder.FeedResolved(context.Background(), uuid.New(), &domain.Discrepancy{ID: uuid.New().String()})
			assert.NoError(t, err)
		})
	}
}

func TestEscalationEngine_NonPositiveIntervalDoesNotPanic(t *testing.T) {
	eng := engine.NewEscalationEngine(nil, nil, nil, nil, zerolog.Nop(), 0)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		eng.Start(ctx)
		close(done)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("escalation engine did not stop on context cancel")
	}
}

func TestReportCleaner_RejectsPathTraversal(t *testing.T) {
	pool := newTestPool(t)
	rs := store.NewReportStore(pool)
	tenantID := seedTenant(t, pool, "cleanup-traversal")
	t.Cleanup(func() { cleanupTenantData(t, pool, tenantID) })

	ctx := context.Background()
	storageDir := t.TempDir()
	outsideDir := t.TempDir()

	outsideFile := filepath.Join(outsideDir, "important.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("do not delete"), 0o644))

	rpt := &domain.Report{
		ReportType: domain.ReportTypeDailySummary,
		Title:      "Traversal Test",
		Parameters: map[string]interface{}{},
		Status:     domain.ReportStatusPending,
	}
	created, err := rs.Create(ctx, tenantID, rpt)
	require.NoError(t, err)

	reportID, err := uuid.Parse(created.ID)
	require.NoError(t, err)
	sz := int64(len("do not delete"))
	require.NoError(t, rs.UpdateStatus(ctx, tenantID, reportID, domain.ReportStatusCompleted, &outsideFile, &sz))

	_, err = pool.Exec(ctx, `UPDATE reports SET created_at = $1 WHERE id = $2`,
		time.Now().UTC().Add(-400*24*time.Hour), reportID)
	require.NoError(t, err)

	cleaner := engine.NewReportCleaner(rs, storageDir, zerolog.Nop())
	require.NoError(t, cleaner.Cleanup(ctx))

	// File outside storageDir MUST still exist
	_, statErr := os.Stat(outsideFile)
	assert.NoError(t, statErr, "cleaner must never delete files outside storagePath")
}

func TestReportCleaner_RejectsIntermediateSymlinkDirEscape(t *testing.T) {
	pool := newTestPool(t)
	rs := store.NewReportStore(pool)
	tenantID := seedTenant(t, pool, "cleanup-symlink-dir")
	t.Cleanup(func() { cleanupTenantData(t, pool, tenantID) })

	ctx := context.Background()
	storageDir := t.TempDir()
	outsideDir := t.TempDir()

	outsideFile := filepath.Join(outsideDir, "protected.pdf")
	require.NoError(t, os.WriteFile(outsideFile, []byte("do not delete via symlink dir"), 0o644))

	linkDir := filepath.Join(storageDir, "tenant-link")
	if err := os.Symlink(outsideDir, linkDir); err != nil {
		t.Skipf("symlinks unavailable in this environment: %v", err)
	}
	escapedPath := filepath.Join(linkDir, "protected.pdf")

	rpt := &domain.Report{
		ReportType: domain.ReportTypeDailySummary,
		Title:      "Symlink Dir Escape Test",
		Parameters: map[string]interface{}{},
		Status:     domain.ReportStatusPending,
	}
	created, err := rs.Create(ctx, tenantID, rpt)
	require.NoError(t, err)

	reportID, err := uuid.Parse(created.ID)
	require.NoError(t, err)
	sz := int64(len("do not delete via symlink dir"))
	require.NoError(t, rs.UpdateStatus(ctx, tenantID, reportID, domain.ReportStatusCompleted, &escapedPath, &sz))

	_, err = pool.Exec(ctx, `UPDATE reports SET created_at = $1 WHERE id = $2`,
		time.Now().UTC().Add(-400*24*time.Hour), reportID)
	require.NoError(t, err)

	cleaner := engine.NewReportCleaner(rs, storageDir, zerolog.Nop())
	require.NoError(t, cleaner.Cleanup(ctx))

	// File outside storageDir referenced through an intermediate symlinked dir MUST still exist
	_, statErr := os.Stat(outsideFile)
	assert.NoError(t, statErr, "cleaner must never delete files reached via an intermediate symlinked dir")

	// Report must not be marked cleaned because deletion was refused
	updated, err := rs.GetByID(ctx, tenantID, reportID)
	require.NoError(t, err)
	assert.Equal(t, domain.ReportStatusCompleted, updated.Status)
}
