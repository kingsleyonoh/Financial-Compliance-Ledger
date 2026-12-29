package middleware_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/api/middleware"
)

func TestRateLimiter_BoundedCardinality(t *testing.T) {
	limiter := middleware.NewRateLimiterWithCap(2, 16)
	handler := limiter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Hit with 100 distinct IPs — must stay bounded without error
	for i := 0; i < 100; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
		req.RemoteAddr = fmt.Sprintf("10.0.%d.%d:1234", i/256, i%256)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusOK, rec.Code)
	}
}

func TestRateLimiter_NonPositiveLimitFailsClosed(t *testing.T) {
	limiter := middleware.NewRateLimiter(0)
	handler := limiter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
}

func TestRateLimiter_ConcurrentAccess_Race(t *testing.T) {
	limiter := middleware.NewRateLimiterWithCap(50, 32)
	handler := limiter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	const goroutines = 32
	const reqsPerGoroutine = 20
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for g := 0; g < goroutines; g++ {
		go func(id int) {
			defer wg.Done()
			for i := 0; i < reqsPerGoroutine; i++ {
				req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
				req.RemoteAddr = fmt.Sprintf("192.168.%d.%d:8080", id, i%4)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				assert.Contains(t, []int{http.StatusOK, http.StatusTooManyRequests}, rec.Code)
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkRateLimiter_Allow(b *testing.B) {
	limiter := middleware.NewRateLimiter(1_000_000)
	handler := limiter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	req.RemoteAddr = "10.1.1.1:44321"

	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
		}
	})
}
