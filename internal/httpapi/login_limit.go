package httpapi

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Simple sliding-window failure throttle to slow credential stuffing.
// Keys are caller-chosen buckets: a client IP, "acct:<email-or-user-id>",
// "forgot:<email>", and so on. A zero window/max falls back to the login
// defaults so the zero value stays usable in tests.
type loginLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
	window   time.Duration
	max      int
}

var globalLoginLimiter = &loginLimiter{attempts: map[string][]time.Time{}}

// forgotPasswordLimiter caps reset-email requests per IP and per address so
// the endpoint cannot be used to bomb an inbox from many IPs.
var forgotPasswordLimiter = &loginLimiter{
	attempts: map[string][]time.Time{},
	window:   time.Hour,
	max:      5,
}

const (
	loginWindow      = 15 * time.Minute
	loginMaxFails    = 20
	loginAccountMax  = 30 // per-account cap across IPs; higher than per-IP to limit lockout abuse
	loginLimiterKeys = 10000
)

func (l *loginLimiter) windowOrDefault() time.Duration {
	if l.window > 0 {
		return l.window
	}
	return loginWindow
}

func (l *loginLimiter) maxOrDefault() int {
	if l.max > 0 {
		return l.max
	}
	return loginMaxFails
}

// allow reports whether key is below the default failure cap.
func (l *loginLimiter) allow(key string) bool {
	return l.allowLimit(key, l.maxOrDefault())
}

// allowLimit reports whether key has fewer than limit failures in the window.
func (l *loginLimiter) allowLimit(key string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cut := now.Add(-l.windowOrDefault())
	// Reclaim expired buckets even when this key is new: otherwise an
	// attacker rotating source IPs grows the map without bound, because
	// fail() adds a bucket per IP and nothing ever removes it.
	if len(l.attempts) > loginLimiterKeys {
		l.gcLocked(cut)
	}
	kept := l.attempts[key][:0]
	for _, t := range l.attempts[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, key)
		return true
	}
	l.attempts[key] = kept
	return len(kept) < limit
}

func (l *loginLimiter) gcLocked(cut time.Time) {
	for key, times := range l.attempts {
		alive := times[:0]
		for _, t := range times {
			if t.After(cut) {
				alive = append(alive, t)
			}
		}
		if len(alive) == 0 {
			delete(l.attempts, key)
		} else {
			l.attempts[key] = alive
		}
	}
}

// fail records one failure (or, for the forgot-password limiter, one
// request) against key. The slice is capped so a burst of concurrent
// attempts that all passed allow() cannot grow it without bound.
func (l *loginLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.attempts) > loginLimiterKeys {
		l.gcLocked(time.Now().Add(-l.windowOrDefault()))
	}
	cap := l.maxOrDefault()
	if l.window <= 0 && cap < loginAccountMax {
		cap = loginAccountMax // per-account buckets on the login limiter
	}
	if len(l.attempts[key]) >= cap {
		return
	}
	l.attempts[key] = append(l.attempts[key], time.Now())
}

// clear drops a bucket entirely. Only use it for a per-account bucket after
// that account authenticates; clearing a shared IP bucket on any success
// would let an attacker reset the throttle by interleaving logins to an
// account they control.
func (l *loginLimiter) clear(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}

// success is kept for callers that only know the client IP. It deliberately
// does not clear the IP bucket (see clear); failures expire with the window.
func (l *loginLimiter) success(string) {}

// accountLimitKey is the per-account bucket key for login throttling.
func accountLimitKey(email string) string {
	return "acct:" + strings.ToLower(strings.TrimSpace(email))
}

func loginClientIP(r *http.Request) string {
	return requestClientIP(r)
}

func (a *API) rateLimitIP(r *http.Request) string {
	if a != nil && a.Cfg != nil && a.Cfg.TrustProxy {
		// Only trusted when the operator asserts a proxy in front strips
		// or overwrites these headers; otherwise clients could spoof
		// them to bypass login throttling and API IP allowlists.
		for _, h := range []string{"CF-Connecting-IP", "True-Client-IP"} {
			raw := strings.TrimSpace(r.Header.Get(h))
			if ip := net.ParseIP(raw); ip != nil {
				return ip.String()
			}
		}
	}
	return loginClientIP(r)
}
