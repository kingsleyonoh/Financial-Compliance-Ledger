package report

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
)

func TestRenderTemplate_ConcurrentCachedRender_Race(t *testing.T) {
	data := &ReportData{
		TenantName:         "Concurrent Corp",
		ReportTitle:        "Daily Summary",
		DateFrom:           "2026-01-01",
		DateTo:             "2026-01-02",
		GeneratedAt:        time.Now().Format(time.RFC3339),
		TotalDiscrepancies: 2,
		ByStatus:           map[string]int{"open": 1, "resolved": 1},
		BySeverity:         map[string]int{"high": 2},
		ByEventType:        map[string]int{"discrepancy.received": 2},
		Discrepancies:      []*domain.Discrepancy{},
		Events:             []*domain.LedgerEvent{},
		TotalEvents:        2,
	}

	types := []string{
		domain.ReportTypeDailySummary,
		domain.ReportTypeMonthlyAudit,
		domain.ReportTypeDiscrepancyDetail,
		domain.ReportTypeCustom,
	}

	const workers = 20
	var wg sync.WaitGroup
	wg.Add(workers)

	for i := 0; i < workers; i++ {
		rt := types[i%len(types)]
		go func(reportType string) {
			defer wg.Done()
			var buf bytes.Buffer
			err := renderTemplate(&buf, reportType, data)
			assert.NoError(t, err)
			assert.Contains(t, buf.String(), "Financial Compliance Ledger")
		}(rt)
	}
	wg.Wait()
}

func TestConvertHTMLToPDF_CancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := convertHTMLToPDF(ctx, "nonexistent.html", "nonexistent.pdf")
	require.Error(t, err)
}

func BenchmarkRenderTemplate_DailySummary(b *testing.B) {
	data := &ReportData{
		TenantName:         "Bench Corp",
		ReportTitle:        "Daily Summary",
		DateFrom:           "2026-01-01",
		DateTo:             "2026-01-02",
		GeneratedAt:        "2026-01-02T00:00:00Z",
		TotalDiscrepancies: 5,
		ByStatus:           map[string]int{"open": 3, "resolved": 2},
		BySeverity:         map[string]int{"high": 2, "low": 3},
		ByEventType:        map[string]int{"discrepancy.received": 5},
		Discrepancies:      []*domain.Discrepancy{},
		Events:             []*domain.LedgerEvent{},
		TotalEvents:        5,
	}

	var buf bytes.Buffer
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		if err := renderTemplate(&buf, domain.ReportTypeDailySummary, data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAggregateReportData(b *testing.B) {
	now := time.Now()
	resolved := now.Add(-1 * time.Hour)
	discs := make([]*domain.Discrepancy, 100)
	for i := range discs {
		discs[i] = &domain.Discrepancy{
			ID:        "disc",
			Status:    domain.StatusResolved,
			Severity:  domain.SeverityHigh,
			CreatedAt: now.Add(-4 * time.Hour),
			ResolvedAt: &resolved,
		}
	}
	events := make([]*domain.LedgerEvent, 500)
	for i := range events {
		events[i] = &domain.LedgerEvent{
			ID:        "evt",
			EventType: domain.EventReceived,
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = aggregateReportData(discs, events, 10000)
	}
}
