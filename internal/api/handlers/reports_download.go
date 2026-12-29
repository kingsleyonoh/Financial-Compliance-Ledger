package handlers

import (
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/ctxutil"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
)

// SetStoragePath sets the base storage path for report files.
// Used in tests to point at a temporary directory.
func (h *ReportsHandler) SetStoragePath(path string) {
	h.storagePath = path
}

// Download handles GET /api/reports/{id}/download. It validates the
// report exists, belongs to the requesting tenant, is completed, resides
// within the configured storage root, and serves the file safely.
func (h *ReportsHandler) Download(w http.ResponseWriter, r *http.Request) {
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

	idStr := chi.URLParam(r, "id")
	reportID, err := uuid.Parse(idStr)
	if err != nil {
		RespondError(w, http.StatusBadRequest,
			"INVALID_ID", "Invalid report ID format")
		return
	}

	rpt, err := h.reportStore.GetByID(r.Context(), tid, reportID)
	if err != nil {
		RespondError(w, http.StatusNotFound,
			"NOT_FOUND", "Report not found")
		return
	}

	if rpt.Status != domain.ReportStatusCompleted {
		RespondError(w, http.StatusBadRequest,
			"NOT_READY", "Report is not ready for download")
		return
	}

	filePath := ""
	if rpt.FilePath != nil {
		filePath = *rpt.FilePath
	}
	if filePath == "" {
		RespondError(w, http.StatusInternalServerError,
			"FILE_MISSING", "Report file path is not set")
		return
	}

	if h.storagePath != "" && !isContainedPath(h.storagePath, filePath) {
		RespondError(w, http.StatusForbidden,
			"INVALID_FILE_PATH", "Report file path is outside storage root")
		return
	}

	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		RespondError(w, http.StatusInternalServerError,
			"FILE_MISSING", "Report file missing")
		return
	}

	// Determine content type from file extension
	contentType := "application/octet-stream"
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".pdf":
		contentType = "application/pdf"
	case ".html", ".htm":
		contentType = "text/html"
	}

	filename := filepath.Base(filePath)
	disposition := mime.FormatMediaType("attachment", map[string]string{
		"filename": filename,
	})
	if disposition == "" {
		disposition = "attachment"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("X-Content-Type-Options", "nosniff")

	http.ServeFile(w, r, filePath)
}

// isContainedPath ensures targetPath resolves strictly within baseDir,
// blocking directory traversal and symlink escapes.
func isContainedPath(baseDir, targetPath string) bool {
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(targetPath)
	if err != nil {
		return false
	}
	if evalBase, err := filepath.EvalSymlinks(absBase); err == nil {
		absBase = evalBase
	}
	if evalTarget, err := filepath.EvalSymlinks(absTarget); err == nil {
		absTarget = evalTarget
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
