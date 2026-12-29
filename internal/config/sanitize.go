package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	redactedMask    = "[REDACTED]"
	urlRedactedMask = "REDACTED"
)

// urlCredsPattern matches credentials embedded in common URL schemes up to the
// last '@' in the authority so passwords containing '@' are redacted completely
// (e.g., postgres://user:p@ssword@db.internal:5432/ledger).
var urlCredsPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/?#"']+)@`)

// jsonSecretPattern redacts non-empty JSON string values whose key indicates a
// secret (e.g., {"api_key":"sk_live_999","password":"pw"}).
var jsonSecretPattern = regexp.MustCompile(`(?i)("(?:[^"\\]*(?:pass(?:word|wd)?|secret|token|key|auth(?:orization)?|credential)[^"\\]*)"\s*:\s*)"((?:\\.|[^"\\])+)"`)

// querySecretPattern redacts sensitive URL query parameter values while
// preserving surrounding parameters (e.g., ?api_key=sk_live_999&foo=bar).
var querySecretPattern = regexp.MustCompile(`(?i)([?&][^=&\s"'#]*(?:pass|secret|token|key)[^=&\s"'#]*=)([^&\s"'#]+)`)

// RedactURL strips userinfo (username/password/token) and sensitive query
// parameters from a URL string so it is safe to include in logs or errors.
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		out := urlCredsPattern.ReplaceAllString(raw, "${1}"+redactedMask+"@")
		return querySecretPattern.ReplaceAllString(out, "${1}"+redactedMask)
	}
	if u.User != nil {
		u.User = url.User(urlRedactedMask)
	}
	if q := u.Query(); len(q) > 0 {
		changed := false
		for k := range q {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "pass") ||
				strings.Contains(lk, "secret") ||
				strings.Contains(lk, "token") ||
				strings.Contains(lk, "key") {
				q.Set(k, urlRedactedMask)
				changed = true
			}
		}
		if changed {
			u.RawQuery = q.Encode()
		}
	}
	return u.String()
}

// SanitizeString redacts embedded URL credentials, sensitive JSON fields,
// sensitive query parameters, and any explicitly provided secret values from s.
func SanitizeString(s string, secrets ...string) string {
	out := urlCredsPattern.ReplaceAllString(s, "${1}"+redactedMask+"@")
	out = jsonSecretPattern.ReplaceAllString(out, `${1}"`+redactedMask+`"`)
	out = querySecretPattern.ReplaceAllString(out, "${1}"+redactedMask)
	for _, secret := range secrets {
		if secret != "" {
			out = strings.ReplaceAll(out, secret, redactedMask)
		}
	}
	return out
}

// SanitizeError returns a sanitized error string with embedded URL credentials
// and any explicitly provided secrets redacted.
func SanitizeError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	return SanitizeString(err.Error(), secrets...)
}

// maskSecret returns "[REDACTED]" for non-empty secrets and "" for empty ones.
func maskSecret(v string) string {
	if v == "" {
		return ""
	}
	return redactedMask
}

// String returns a safe, redacted representation of Config suitable for
// logging or debugging without exposing credentials or API keys.
func (c Config) String() string {
	return fmt.Sprintf(
		"Config{Port:%s LogLevel:%s DatabaseURL:%s NATSURL:%s NATSToken:%s "+
			"NotificationHubEnabled:%t NotificationHubURL:%s NotificationHubAPIKey:%s "+
			"RAGFeedEnabled:%t RAGPlatformURL:%s RAGPlatformAPIKey:%s "+
			"EscalationIntervalMinutes:%d MaxNotificationRetries:%d "+
			"SelfRegistrationEnabled:%t ReportStoragePath:%s ReportMaxEvents:%d}",
		c.Port, c.LogLevel, RedactURL(c.DatabaseURL),
		RedactURL(c.NATSURL), maskSecret(c.NATSToken),
		c.NotificationHubEnabled, RedactURL(c.NotificationHubURL), maskSecret(c.NotificationHubAPIKey),
		c.RAGFeedEnabled, RedactURL(c.RAGPlatformURL), maskSecret(c.RAGPlatformAPIKey),
		c.EscalationIntervalMinutes, c.MaxNotificationRetries,
		c.SelfRegistrationEnabled, c.ReportStoragePath, c.ReportMaxEvents,
	)
}
