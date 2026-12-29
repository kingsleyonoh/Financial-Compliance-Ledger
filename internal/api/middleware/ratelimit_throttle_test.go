package middleware

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestRateLimiter_ThrottlesCapSweepUnderFlood(t *testing.T) {
	rl := &rateLimiter{
		records:           make(map[string]*ipRecord),
		requestsPerMinute: 10,
		maxEntries:        16,
		lastSweep:         time.Now().Add(-rateLimitCapSweepCooldown - time.Second),
	}

	// Fill to capacity and flood 100 additional distinct IPs within cooldown.
	for i := 0; i < 116; i++ {
		ip := fmt.Sprintf("10.1.%d.%d", i/256, i%256)
		assert.True(t, rl.allow(ip))
	}

	assert.LessOrEqual(t, len(rl.records), rl.maxEntries, "map size must stay bounded at maxEntries")
	assert.Equal(t, 1, rl.sweepCount, "capacity-triggered sweep must be throttled by cooldown under flood")

	// After cooldown elapses, a subsequent request at capacity performs one more sweep.
	rl.mu.Lock()
	rl.lastSweep = time.Now().Add(-rateLimitCapSweepCooldown - time.Second)
	rl.mu.Unlock()

	assert.True(t, rl.allow("10.2.0.1"))
	assert.Equal(t, 2, rl.sweepCount)
}
