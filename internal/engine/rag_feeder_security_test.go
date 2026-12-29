package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/config"
)

func TestRAGFeeder_UploadDocument_RejectsRedirectWithoutLeakingAPIKey(t *testing.T) {
	var targetHits int32
	var leakedKey atomic.Value
	leakedKey.Store("")

	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&targetHits, 1)
		leakedKey.Store(r.Header.Get("X-API-Key"))
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	var sourceHits int32
	sourceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&sourceHits, 1)
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer sourceSrv.Close()

	cfg := &config.Config{
		RAGFeedEnabled:    true,
		RAGPlatformURL:    sourceSrv.URL,
		RAGPlatformAPIKey: "rag-secret-api-key",
	}
	feeder := NewRAGFeeder(cfg, nil, nil, zerolog.Nop())

	err := feeder.uploadDocument(context.Background(), "disc-redirect-1", []byte("# test"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "307")
	assert.Equal(t, int32(1), atomic.LoadInt32(&sourceHits))
	assert.Equal(t, int32(0), atomic.LoadInt32(&targetHits), "redirect target must never be contacted")
	assert.Empty(t, leakedKey.Load().(string), "X-API-Key must never be leaked across redirect")
}
