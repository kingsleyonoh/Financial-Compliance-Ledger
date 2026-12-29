package config_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/config"
)

func TestRedactURL_StripsCredentialsAndSensitiveQuery(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		absent   []string
		contains []string
	}{
		{
			name:     "postgres dsn with user and password",
			input:    "postgres://fcl:supersecretpass@db.internal:5432/ledger?sslmode=require",
			absent:   []string{"supersecretpass", "fcl:supersecretpass"},
			contains: []string{"postgres://REDACTED@db.internal:5432/ledger"},
		},
		{
			name:     "nats url with token",
			input:    "nats://tok_secret_123@nats.internal:4222",
			absent:   []string{"tok_secret_123"},
			contains: []string{"nats://REDACTED@nats.internal:4222"},
		},
		{
			name:     "url with sensitive query param",
			input:    "https://api.example.com/events?api_key=sk_live_999&mode=fast",
			absent:   []string{"sk_live_999"},
			contains: []string{"api_key=REDACTED", "mode=fast"},
		},
		{
			name:     "empty url",
			input:    "",
			absent:   []string{"REDACTED"},
			contains: []string{""},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := config.RedactURL(tc.input)
			for _, bad := range tc.absent {
				assert.NotContains(t, got, bad)
			}
			for _, want := range tc.contains {
				assert.Contains(t, got, want)
			}
		})
	}
}

func TestSanitizeError_RedactsSecretsAndURLCreds(t *testing.T) {
	rawErr := errors.New("dial postgres://admin:p4ssw0rd@10.0.0.5:5432/db failed with key=fcl_live_abc123")
	sanitized := config.SanitizeError(rawErr, "fcl_live_abc123")

	assert.NotContains(t, sanitized, "p4ssw0rd")
	assert.NotContains(t, sanitized, "fcl_live_abc123")
	assert.Contains(t, sanitized, "[REDACTED]")
	assert.Equal(t, "", config.SanitizeError(nil))
}

func TestSanitizeString_AtSignInPasswordAndJSONAndQuery(t *testing.T) {
	t.Run("at-sign in password redacts up to last at-sign in authority", func(t *testing.T) {
		in := "dial postgres://user:p@ssword@db.internal:5432/ledger failed"
		got := config.SanitizeString(in)
		assert.Equal(t, "dial postgres://[REDACTED]@db.internal:5432/ledger failed", got)
		assert.NotContains(t, got, "ssword")
		assert.NotContains(t, got, "p@ssword")

		multiAt := "postgres://u:a@b@c@db.internal:5432/ledger?sslmode=require"
		gotMulti := config.SanitizeString(multiAt)
		assert.Equal(t, "postgres://[REDACTED]@db.internal:5432/ledger?sslmode=require", gotMulti)

		redacted := config.RedactURL("postgres://user:p@ssword@db.internal:5432/ledger?api_key=sk_999&sslmode=require")
		assert.NotContains(t, redacted, "ssword")
		assert.NotContains(t, redacted, "sk_999")
		assert.Contains(t, redacted, "db.internal:5432/ledger")
		assert.Contains(t, redacted, "sslmode=require")
	})

	t.Run("does not corrupt email in path or query", func(t *testing.T) {
		in := "request https://api.example.com/users/alice@example.com?mode=fast failed"
		got := config.SanitizeString(in)
		assert.Equal(t, in, got)
	})

	t.Run("redacts JSON-quoted secrets", func(t *testing.T) {
		in := `upstream error: {"api_key":"sk_live_999","password":"pw","status":"ok"}`
		got := config.SanitizeString(in)
		assert.NotContains(t, got, "sk_live_999")
		assert.NotContains(t, got, `"pw"`)
		assert.Contains(t, got, `"api_key":"[REDACTED]"`)
		assert.Contains(t, got, `"password":"[REDACTED]"`)
		assert.Contains(t, got, `"status":"ok"`)
	})

	t.Run("redacts query-param secrets while preserving non-secret params", func(t *testing.T) {
		in := `GET https://api.example.com/events?api_key=sk_live_999&foo=bar`
		got := config.SanitizeString(in)
		assert.Equal(t, `GET https://api.example.com/events?api_key=[REDACTED]&foo=bar`, got)

		inMulti := `?foo=bar&access_token=tok_abc&password=pw123&mode=strict`
		gotMulti := config.SanitizeString(inMulti)
		assert.Equal(t, `?foo=bar&access_token=[REDACTED]&password=[REDACTED]&mode=strict`, gotMulti)
	})
}

func TestConfig_String_RedactsAllSecrets(t *testing.T) {
	cfg := config.Config{
		Port:                  "8080",
		LogLevel:              "info",
		DatabaseURL:           "postgres://user:db_secret_99@localhost:5432/db",
		NATSURL:               "nats://nats_user:nats_pass@localhost:4222",
		NATSToken:             "nats_tok_secret",
		NotificationHubURL:    "https://notify.example.com",
		NotificationHubAPIKey: "hub_api_secret",
		RAGPlatformURL:        "https://rag.example.com",
		RAGPlatformAPIKey:     "rag_api_secret",
	}

	s := cfg.String()
	assert.NotContains(t, s, "db_secret_99")
	assert.NotContains(t, s, "nats_pass")
	assert.NotContains(t, s, "nats_tok_secret")
	assert.NotContains(t, s, "hub_api_secret")
	assert.NotContains(t, s, "rag_api_secret")
	assert.Contains(t, s, "[REDACTED]")
}

func TestLoad_NonPositiveIntsFallbackToDefault(t *testing.T) {
	clearConfigEnvVars(t)
	t.Setenv("ESCALATION_INTERVAL_MINUTES", "0")
	t.Setenv("MAX_NOTIFICATION_RETRIES", "-5")
	t.Setenv("REPORT_MAX_EVENTS", "0")

	cfg := config.Load()

	assert.Equal(t, 15, cfg.EscalationIntervalMinutes)
	assert.Equal(t, 3, cfg.MaxNotificationRetries)
	assert.Equal(t, 10000, cfg.ReportMaxEvents)
}

func BenchmarkSanitizeString(b *testing.B) {
	sample := "failed connecting to postgres://fcl:super_secret_pw@10.0.1.4:5432/compliance_ledger using token_xyz"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = config.SanitizeString(sample, "token_xyz")
	}
}
