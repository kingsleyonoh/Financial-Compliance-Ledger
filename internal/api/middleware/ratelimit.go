package middleware

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/api/handlers"
)

const (
	defaultMaxTrackedIPs      = 10000
	rateLimitSweepPeriod      = time.Minute
	rateLimitCapSweepCooldown = 5 * time.Second
)

// ipRecord tracks request count and window start for a single IP.
type ipRecord struct {
	count     int
	windowEnd time.Time
}

// rateLimiter stores per-IP request counts with a sliding window and
// bounded map cardinality to prevent memory exhaustion under IP churn.
type rateLimiter struct {
	mu                sync.Mutex
	records           map[string]*ipRecord
	requestsPerMinute int
	maxEntries        int
	lastSweep         time.Time
	sweepCount        int
}

// NewRateLimiter returns middleware that limits requests per IP address.
// requestsPerMinute specifies the maximum allowed requests within a
// rolling 60-second window per IP.
func NewRateLimiter(requestsPerMinute int) func(next http.Handler) http.Handler {
	return NewRateLimiterWithCap(requestsPerMinute, defaultMaxTrackedIPs)
}

// NewRateLimiterWithCap returns rate-limiting middleware with an explicit
// cap on tracked IP entries to bound memory usage.
func NewRateLimiterWithCap(
	requestsPerMinute, maxEntries int,
) func(next http.Handler) http.Handler {
	if maxEntries <= 0 {
		maxEntries = defaultMaxTrackedIPs
	}
	rl := &rateLimiter{
		records:           make(map[string]*ipRecord),
		requestsPerMinute: requestsPerMinute,
		maxEntries:        maxEntries,
		lastSweep:         time.Now(),
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := rl.extractIP(r)
			if !rl.allow(ip) {
				w.Header().Set("Retry-After", "60")
				handlers.RespondError(w, http.StatusTooManyRequests,
					"RATE_LIMIT_EXCEEDED", "Too many requests")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// allow checks whether the given IP is within its rate limit and
// increments the counter. Returns true if the request is allowed.
func (rl *rateLimiter) allow(ip string) bool {
	if rl.requestsPerMinute <= 0 {
		return false
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	if now.Sub(rl.lastSweep) >= rateLimitSweepPeriod ||
		(len(rl.records) >= rl.maxEntries && now.Sub(rl.lastSweep) >= rateLimitCapSweepCooldown) {
		rl.sweepExpiredLocked(now)
	}

	rec, exists := rl.records[ip]
	if !exists || now.After(rec.windowEnd) {
		if !exists && len(rl.records) >= rl.maxEntries {
			rl.evictOldestLocked()
		}
		rl.records[ip] = &ipRecord{
			count:     1,
			windowEnd: now.Add(time.Minute),
		}
		return true
	}

	if rec.count >= rl.requestsPerMinute {
		return false
	}

	rec.count++
	return true
}

// sweepExpiredLocked removes all expired IP windows. Caller must hold rl.mu.
func (rl *rateLimiter) sweepExpiredLocked(now time.Time) {
	for k, rec := range rl.records {
		if now.After(rec.windowEnd) {
			delete(rl.records, k)
		}
	}
	rl.lastSweep = now
	rl.sweepCount++
}

// evictOldestLocked deletes the entry with the earliest windowEnd to keep
// map size strictly bounded. Caller must hold rl.mu.
func (rl *rateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldestTime time.Time
	first := true
	for k, rec := range rl.records {
		if first || rec.windowEnd.Before(oldestTime) {
			oldestKey = k
			oldestTime = rec.windowEnd
			first = false
		}
	}
	if !first {
		delete(rl.records, oldestKey)
	}
}

// extractIP returns the client IP from X-Forwarded-For or RemoteAddr.
func (rl *rateLimiter) extractIP(r *http.Request) string {
	// Check X-Forwarded-For first (proxy/load balancer)
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.SplitN(xff, ",", 2)
		ip := strings.TrimSpace(parts[0])
		if ip != "" {
			return ip
		}
	}

	// Fall back to RemoteAddr
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
