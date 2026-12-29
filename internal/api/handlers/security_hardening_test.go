package handlers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/api/handlers"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/ctxutil"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/report"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/store"
)

func TestRespondJSON_MarshalErrorReturns500JSON(t *testing.T) {
	w := httptest.NewRecorder()
	// Channels cannot be JSON-marshaled
	handlers.RespondJSON(w, http.StatusOK, map[string]interface{}{"bad": make(chan int)})

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	var resp handlers.ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "ENCODE_ERROR", resp.Error.Code)
}

func TestHealthHandler_RespectsCancelledContext(t *testing.T) {
	// RFC 5737 TEST-NET-1 blackhole address; with cancelled ctx it must return immediately
	h := handlers.NewHealthHandler(nil, "nats://192.0.2.1:4222")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	start := time.Now()
	req := httptest.NewRequest(http.MethodGet, "/health", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.Handle(rec, req)
	elapsed := time.Since(start)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Less(t, elapsed, 500*time.Millisecond, "cancelled context should abort NATS dial immediately")
}

func TestReportsHandler_Download_RejectsPathTraversal(t *testing.T) {
	pool := newTestPool(t)
	rs := store.NewReportStore(pool)

	storageDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	require.NoError(t, os.WriteFile(outsideFile, []byte("top secret"), 0o644))

	h := handlers.NewReportsHandler(rs, nil)
	h.SetStoragePath(storageDir)

	tenantID := seedHandlerTenant(t, pool, "report-dl-traversal")
	t.Cleanup(func() { cleanupHandlerTenantData(t, pool, tenantID) })

	rpt := &domain.Report{
		ReportType: domain.ReportTypeDailySummary,
		Title:      "Traversal Probe",
		Parameters: map[string]interface{}{"date_from": "2024-01-01", "date_to": "2024-01-31"},
		Status:     domain.ReportStatusPending,
	}
	created, err := rs.Create(context.Background(), tenantID, rpt)
	require.NoError(t, err)

	reportID, _ := uuid.Parse(created.ID)
	sz := int64(len("top secret"))
	require.NoError(t, rs.UpdateStatus(context.Background(), tenantID, reportID,
		domain.ReportStatusCompleted, &outsideFile, &sz))

	reqCtx := ctxutil.SetTenantID(context.Background(), tenantID.String())
	req := httptest.NewRequest(http.MethodGet, "/api/reports/"+created.ID+"/download", nil).WithContext(reqCtx)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", created.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	h.Download(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_FILE_PATH")
	assert.NotContains(t, rec.Body.String(), "top secret")
}

func TestReportsHandler_Download_RejectsIntermediateSymlinkDirEscape(t *testing.T) {
	pool := newTestPool(t)
	rs := store.NewReportStore(pool)

	storageDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.pdf")
	require.NoError(t, os.WriteFile(outsideFile, []byte("top secret via symlink dir"), 0o644))

	linkDir := filepath.Join(storageDir, "escaped-link")
	if err := os.Symlink(outsideDir, linkDir); err != nil {
		t.Skipf("symlinks unavailable in this environment: %v", err)
	}
	escapedPath := filepath.Join(linkDir, "secret.pdf")

	h := handlers.NewReportsHandler(rs, nil)
	h.SetStoragePath(storageDir)

	tenantID := seedHandlerTenant(t, pool, "report-dl-symlink-dir")
	t.Cleanup(func() { cleanupHandlerTenantData(t, pool, tenantID) })

	rpt := &domain.Report{
		ReportType: domain.ReportTypeDailySummary,
		Title:      "Symlink Dir Probe",
		Parameters: map[string]interface{}{"date_from": "2024-01-01", "date_to": "2024-01-31"},
		Status:     domain.ReportStatusPending,
	}
	created, err := rs.Create(context.Background(), tenantID, rpt)
	require.NoError(t, err)

	reportID, _ := uuid.Parse(created.ID)
	sz := int64(len("top secret via symlink dir"))
	require.NoError(t, rs.UpdateStatus(context.Background(), tenantID, reportID,
		domain.ReportStatusCompleted, &escapedPath, &sz))

	reqCtx := ctxutil.SetTenantID(context.Background(), tenantID.String())
	req := httptest.NewRequest(http.MethodGet, "/api/reports/"+created.ID+"/download", nil).WithContext(reqCtx)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", created.ID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	rec := httptest.NewRecorder()
	h.Download(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, rec.Body.String(), "INVALID_FILE_PATH")
	assert.NotContains(t, rec.Body.String(), "top secret via symlink dir")
}

func TestReportsHandler_BoundedBackgroundGenerationAndGracefulWait(t *testing.T) {
	pool := newTestPool(t)
	ds := store.NewDiscrepancyStore(pool)
	es := store.NewEventStore(pool)
	rs := store.NewReportStore(pool)

	tmpDir := t.TempDir()
	gen := report.NewReportGenerator(ds, es, rs, tmpDir, 1000, zerolog.Nop())
	h := handlers.NewReportsHandler(rs, gen)
	h.SetStoragePath(tmpDir)

	baseCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.SetBaseContext(baseCtx)

	tenantID := seedHandlerTenant(t, pool, "report-bounded-race")
	t.Cleanup(func() {
		h.Wait()
		cleanupHandlerTenantData(t, pool, tenantID)
	})

	// Seed 2 discrepancies with events to exercise batch ListByDiscrepancies path
	d1 := seedHandlerDiscrepancy(t, pool, tenantID, "ext-rb-1", domain.SeverityHigh, domain.StatusOpen)
	d2 := seedHandlerDiscrepancy(t, pool, tenantID, "ext-rb-2", domain.SeverityLow, domain.StatusOpen)
	seedHandlerEvent(t, pool, tenantID, d1, domain.EventReceived)
	seedHandlerEvent(t, pool, tenantID, d2, domain.EventReceived)

	const concurrent = 6
	var wg sync.WaitGroup
	wg.Add(concurrent)
	today := time.Now().UTC().Format("2006-01-02")

	for i := 0; i < concurrent; i++ {
		go func() {
			defer wg.Done()
			payload, _ := json.Marshal(map[string]interface{}{
				"report_type": domain.ReportTypeDailySummary,
				"date_from":   today,
				"date_to":     today,
			})
			reqCtx := ctxutil.SetTenantID(context.Background(), tenantID.String())
			req := httptest.NewRequest(http.MethodPost, "/api/reports", bytes.NewReader(payload)).WithContext(reqCtx)
			rec := httptest.NewRecorder()
			h.Create(rec, req)
			assert.Equal(t, http.StatusAccepted, rec.Code)
		}()
	}
	wg.Wait()
	h.Wait()

	reports, err := rs.List(context.Background(), tenantID)
	require.NoError(t, err)
	assert.Len(t, reports, concurrent)
	for _, rpt := range reports {
		assert.Equal(t, domain.ReportStatusCompleted, rpt.Status)
	}
}
