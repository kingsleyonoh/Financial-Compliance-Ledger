package handlers

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/ctxutil"
)

// StatsHandler provides HTTP handlers for aggregate statistics.
type StatsHandler struct {
	pool *pgxpool.Pool
}

// NewStatsHandler creates a new StatsHandler.
func NewStatsHandler(pool *pgxpool.Pool) *StatsHandler {
	return &StatsHandler{pool: pool}
}

// statsResponse is the JSON response for aggregate stats.
type statsResponse struct {
	ByStatus   map[string]int `json:"by_status"`
	BySeverity map[string]int `json:"by_severity"`
	Total      int            `json:"total"`
}

// GetStats returns aggregate discrepancy counts grouped by status and severity
// using a single atomic GROUP BY query instead of two sequential round-trips.
func (h *StatsHandler) GetStats(w http.ResponseWriter, r *http.Request) {
	tenantID := ctxutil.GetTenantID(r.Context())
	if tenantID == "" {
		RespondError(w, http.StatusUnauthorized,
			"MISSING_TENANT", "Tenant ID not found in context")
		return
	}

	tid, err := uuid.Parse(tenantID)
	if err != nil {
		RespondError(w, http.StatusBadRequest,
			"INVALID_TENANT", "Invalid tenant ID format")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	resp, err := h.queryStats(ctx, tid)
	if err != nil {
		RespondError(w, http.StatusInternalServerError,
			"STATS_FAILED", "Failed to compute statistics")
		return
	}

	RespondJSON(w, http.StatusOK, resp)
}

// queryStats computes status, severity, and total counts in a single DB query.
func (h *StatsHandler) queryStats(
	ctx context.Context, tenantID uuid.UUID,
) (statsResponse, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT status, severity, COUNT(*)
		FROM discrepancies
		WHERE tenant_id = $1
		GROUP BY status, severity
	`, tenantID)
	if err != nil {
		return statsResponse{}, fmt.Errorf("stats.queryStats: %w", err)
	}
	defer rows.Close()

	resp := statsResponse{
		ByStatus:   make(map[string]int),
		BySeverity: make(map[string]int),
	}
	for rows.Next() {
		var status, severity string
		var count int
		if err := rows.Scan(&status, &severity, &count); err != nil {
			return statsResponse{}, fmt.Errorf("stats.queryStats: scan: %w", err)
		}
		resp.ByStatus[status] += count
		resp.BySeverity[severity] += count
		resp.Total += count
	}
	if err := rows.Err(); err != nil {
		return statsResponse{}, fmt.Errorf("stats.queryStats: rows: %w", err)
	}
	return resp, nil
}
