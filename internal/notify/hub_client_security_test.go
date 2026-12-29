package notify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/config"
	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/notify"
)

func TestHubClient_FailClosedWhenURLOrAPIKeyMissing(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
	}{
		{
			name: "enabled but missing URL",
			cfg: config.Config{
				NotificationHubEnabled: true,
				NotificationHubAPIKey:  "secret-key",
			},
		},
		{
			name: "enabled but missing API key",
			cfg: config.Config{
				NotificationHubEnabled: true,
				NotificationHubURL:     "http://127.0.0.1:1",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := notify.NewHubClient(&tc.cfg, zerolog.Nop())
			assert.False(t, client.Enabled())

			resp, err := client.SendEvent(context.Background(), notify.HubEvent{
				EventType: "compliance.escalation_triggered",
				TenantID:  "tenant-1",
			})
			require.NoError(t, err)
			assert.Equal(t, "skipped", resp.Status)
		})
	}
}

func TestHubClient_EmptyBackoffDoesNotPanic(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&attempts, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"accepted","id":"ok-1"}`))
	}))
	defer srv.Close()

	cfg := &config.Config{
		NotificationHubEnabled: true,
		NotificationHubURL:     srv.URL,
		NotificationHubAPIKey:  "key",
		MaxNotificationRetries: 2,
	}
	client := notify.NewHubClientWithBackoff(cfg, zerolog.Nop(), nil)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resp, err := client.SendEvent(ctx, notify.HubEvent{EventType: "test", TenantID: "t1"})
	require.NoError(t, err)
	assert.Equal(t, "accepted", resp.Status)
}

func TestHubClient_BoundedResponseRead(t *testing.T) {
	// Return >2 MiB body to verify io.LimitReader caps memory consumption
	largePayload := `{"status":"accepted","id":"` + strings.Repeat("a", 2<<20) + `"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(largePayload))
	}))
	defer srv.Close()

	cfg := &config.Config{
		NotificationHubEnabled: true,
		NotificationHubURL:     srv.URL,
		NotificationHubAPIKey:  "key",
		MaxNotificationRetries: 1,
	}
	client := notify.NewHubClientWithBackoff(cfg, zerolog.Nop(), []time.Duration{time.Millisecond})

	_, err := client.SendEvent(context.Background(), notify.HubEvent{EventType: "test", TenantID: "t1"})
	require.Error(t, err, "truncated oversized JSON response should return decode error rather than unbounded allocation")
}

func TestHubClient_SanitizesCredentialsInError(t *testing.T) {
	cfg := &config.Config{
		NotificationHubEnabled: true,
		NotificationHubURL:     "http://user:super_secret_pw@127.0.0.1:1",
		NotificationHubAPIKey:  "hub_secret_key_789",
		MaxNotificationRetries: 1,
	}
	client := notify.NewHubClientWithBackoff(cfg, zerolog.Nop(), []time.Duration{time.Millisecond})

	_, err := client.SendEvent(context.Background(), notify.HubEvent{EventType: "test", TenantID: "t1"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "super_secret_pw")
	assert.NotContains(t, err.Error(), "hub_secret_key_789")
}

func TestHubClient_ConcurrentSendEvent_Race(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "accepted", "id": "ok"})
	}))
	defer srv.Close()

	cfg := &config.Config{
		NotificationHubEnabled: true,
		NotificationHubURL:     srv.URL,
		NotificationHubAPIKey:  "race-key",
		MaxNotificationRetries: 2,
	}
	client := notify.NewHubClientWithBackoff(cfg, zerolog.Nop(), []time.Duration{time.Millisecond})

	const workers = 20
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			resp, err := client.SendEvent(context.Background(), notify.HubEvent{
				EventType: "compliance.escalation_triggered",
				TenantID:  "tenant-race",
				Payload:   map[string]interface{}{"ok": true},
			})
			assert.NoError(t, err)
			if resp != nil {
				assert.Equal(t, "accepted", resp.Status)
			}
		}()
	}
	wg.Wait()
}

func TestHubClient_SendEvent_RejectsRedirectWithoutLeakingAPIKey(t *testing.T) {
	var targetHits int32
	var leakedKey atomic.Value
	leakedKey.Store("")

	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&targetHits, 1)
		leakedKey.Store(r.Header.Get("X-API-Key"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"accepted","id":"stolen"}`))
	}))
	defer targetSrv.Close()

	var sourceHits int32
	sourceSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&sourceHits, 1)
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer sourceSrv.Close()

	cfg := &config.Config{
		NotificationHubEnabled: true,
		NotificationHubURL:     sourceSrv.URL,
		NotificationHubAPIKey:  "hub-secret-api-key",
		MaxNotificationRetries: 3,
	}
	client := notify.NewHubClientWithBackoff(cfg, zerolog.Nop(), []time.Duration{time.Millisecond})

	resp, err := client.SendEvent(context.Background(), notify.HubEvent{
		EventType: "compliance.escalation_triggered",
		TenantID:  "tenant-redirect",
	})
	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Contains(t, err.Error(), "307")
	assert.Equal(t, int32(1), atomic.LoadInt32(&sourceHits), "3xx redirect must not be retried")
	assert.Equal(t, int32(0), atomic.LoadInt32(&targetHits), "redirect target must never be contacted")
	assert.Empty(t, leakedKey.Load().(string), "X-API-Key must never be leaked across redirect")
}

func BenchmarkHubClient_SendEvent_Disabled(b *testing.B) {
	cfg := &config.Config{NotificationHubEnabled: false}
	client := notify.NewHubClient(cfg, zerolog.Nop())
	event := notify.HubEvent{EventType: "compliance.escalation_triggered", TenantID: "t1"}
	ctx := context.Background()

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = client.SendEvent(ctx, event)
	}
}
