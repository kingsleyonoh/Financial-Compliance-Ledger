package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/store"
)

// Acknowledge transitions a discrepancy from open to acknowledged.
func (h *DiscrepancyHandler) Acknowledge(
	w http.ResponseWriter, r *http.Request,
) {
	tid, discID, ok := parseTenantAndDiscrepancy(w, r)
	if !ok {
		return
	}
	req, ok := decodeWorkflowRequest(w, r)
	if !ok {
		return
	}
	if req.Actor == "" {
		RespondError(w, http.StatusBadRequest,
			"MISSING_ACTOR", "actor field is required")
		return
	}

	payload := map[string]interface{}{"previous_status": "open"}
	result, err := h.executeTransition(
		r.Context(), tid, discID,
		domain.StatusAcknowledged, nil,
		domain.EventAcknowledged, req.Actor, payload,
		req.ExpectedSequence,
	)
	if err != nil {
		respondTransitionError(w, err, "acknowledge")
		return
	}

	RespondJSON(w, http.StatusOK, map[string]interface{}{
		"discrepancy": result.disc,
		"event":       result.event,
	})
}

// Investigate transitions a discrepancy from acknowledged to investigating.
func (h *DiscrepancyHandler) Investigate(
	w http.ResponseWriter, r *http.Request,
) {
	tid, discID, ok := parseTenantAndDiscrepancy(w, r)
	if !ok {
		return
	}
	req, ok := decodeWorkflowRequest(w, r)
	if !ok {
		return
	}
	if req.Actor == "" {
		RespondError(w, http.StatusBadRequest,
			"MISSING_ACTOR", "actor field is required")
		return
	}

	payload := map[string]interface{}{
		"previous_status": domain.StatusAcknowledged,
	}
	if req.Notes != "" {
		payload["notes"] = req.Notes
	}

	result, err := h.executeTransition(
		r.Context(), tid, discID,
		domain.StatusInvestigating, nil,
		domain.EventInvestigationStarted, req.Actor, payload,
		req.ExpectedSequence,
	)
	if err != nil {
		respondTransitionError(w, err, "investigate")
		return
	}

	RespondJSON(w, http.StatusOK, map[string]interface{}{
		"discrepancy": result.disc,
		"event":       result.event,
	})
}

// Resolve transitions a discrepancy to resolved with a resolution type.
func (h *DiscrepancyHandler) Resolve(
	w http.ResponseWriter, r *http.Request,
) {
	tid, discID, ok := parseTenantAndDiscrepancy(w, r)
	if !ok {
		return
	}
	req, ok := decodeWorkflowRequest(w, r)
	if !ok {
		return
	}
	if req.Actor == "" {
		RespondError(w, http.StatusBadRequest,
			"MISSING_ACTOR", "actor field is required")
		return
	}
	if req.ResolutionType == "" {
		RespondError(w, http.StatusBadRequest,
			"MISSING_RESOLUTION_TYPE", "resolution_type field is required")
		return
	}
	if !domain.ValidResolutionType(req.ResolutionType) {
		RespondError(w, http.StatusBadRequest,
			"INVALID_RESOLUTION_TYPE",
			fmt.Sprintf("Invalid resolution_type: %s. Must be one of: "+
				"match_found, false_positive, manual_adjustment, write_off",
				req.ResolutionType))
		return
	}

	now := time.Now()
	payload := map[string]interface{}{
		"resolution_type": req.ResolutionType,
	}
	if req.Notes != "" {
		payload["notes"] = req.Notes
	}

	result, err := h.executeTransition(
		r.Context(), tid, discID,
		domain.StatusResolved, &now,
		domain.EventResolved, req.Actor, payload,
		req.ExpectedSequence,
	)
	if err != nil {
		respondTransitionError(w, err, "resolve")
		return
	}

	RespondJSON(w, http.StatusOK, map[string]interface{}{
		"discrepancy": result.disc,
		"event":       result.event,
	})
}

// AddNote appends a note event to a discrepancy without changing its status.
// Runs inside a transaction with row lock and optimistic sequence verification.
func (h *DiscrepancyHandler) AddNote(
	w http.ResponseWriter, r *http.Request,
) {
	tid, discID, ok := parseTenantAndDiscrepancy(w, r)
	if !ok {
		return
	}
	req, ok := decodeWorkflowRequest(w, r)
	if !ok {
		return
	}
	if req.Actor == "" {
		RespondError(w, http.StatusBadRequest,
			"MISSING_ACTOR", "actor field is required")
		return
	}
	if req.Content == "" {
		RespondError(w, http.StatusBadRequest,
			"MISSING_CONTENT", "content field is required")
		return
	}

	ctx := r.Context()
	tx, err := h.discrepancyStore.Pool().Begin(ctx)
	if err != nil {
		RespondError(w, http.StatusInternalServerError,
			"TX_FAILED", "Failed to start transaction")
		return
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := store.GetByIDForUpdateWith(ctx, tx, tid, discID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			RespondError(w, http.StatusNotFound,
				"NOT_FOUND", "Discrepancy not found")
			return
		}
		RespondError(w, http.StatusInternalServerError,
			"FETCH_FAILED", "Failed to load discrepancy")
		return
	}

	if err := verifySequenceInTx(ctx, tx, tid, discID, req.ExpectedSequence); err != nil {
		respondTransitionError(w, err, "add note")
		return
	}

	event := domain.NewLedgerEvent(
		tid.String(), discID.String(),
		domain.EventNoteAdded, req.Actor, domain.ActorUser,
		map[string]interface{}{"content": req.Content},
	)
	savedEvent, err := store.AppendWith(ctx, tx, tid, event)
	if err != nil {
		RespondError(w, http.StatusInternalServerError,
			"EVENT_FAILED", "Failed to append event")
		return
	}

	if err := tx.Commit(ctx); err != nil {
		RespondError(w, http.StatusInternalServerError,
			"COMMIT_FAILED", "Failed to commit note")
		return
	}

	RespondJSON(w, http.StatusCreated, map[string]interface{}{
		"event": savedEvent,
	})
}
