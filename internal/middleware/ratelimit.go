package middleware

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"

	"github.com/wiredmartian/secure-statement-delivery/internal/httpx"
)

// PerIP limits each client IP to bursts of `burst` requests, refilling one
// request every `every`. Each call creates an independent limiter, so apply a
// separate one per route.
//
// Counters are in memory, so each API task enforces its own limit. With
// several Fargate tasks, move this to a shared store (e.g. ElastiCache).
func PerIP(every time.Duration, burst int) gin.HandlerFunc {
	rl := &ipLimiter{
		clients: make(map[string]*ipClient),
		limit:   rate.Every(every),
		burst:   burst,
		// Once idle this long a client's bucket is full again, so dropping it loses nothing.
		idleTTL: every*time.Duration(burst) + time.Minute,
	}
	retryAfter := strconv.Itoa(int(math.Ceil(every.Seconds())))

	return func(c *gin.Context) {
		if !rl.allow(c.ClientIP(), time.Now()) {
			c.Header("Retry-After", retryAfter)
			httpx.Error(c, http.StatusTooManyRequests, httpx.CodeRateLimited, "too many requests, try again later")
			return
		}
		c.Next()
	}
}

type ipLimiter struct {
	mu        sync.Mutex
	clients   map[string]*ipClient
	limit     rate.Limit
	burst     int
	idleTTL   time.Duration
	lastSweep time.Time
}

type ipClient struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

func (l *ipLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastSweep) > time.Minute {
		for k, cl := range l.clients {
			if now.Sub(cl.lastSeen) > l.idleTTL {
				delete(l.clients, k)
			}
		}
		l.lastSweep = now
	}

	cl, ok := l.clients[ip]
	if !ok {
		cl = &ipClient{limiter: rate.NewLimiter(l.limit, l.burst)}
		l.clients[ip] = cl
	}
	cl.lastSeen = now
	return cl.limiter.AllowN(now, 1)
}
