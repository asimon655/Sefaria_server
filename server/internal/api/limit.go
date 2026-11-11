package api

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"sefaria/internal/assert"
)

// limiter is a per-client token bucket (SERVER_SPEC §8): rate tokens a second,
// up to burst. See clientIP for who the client is behind a proxy.
type limiter struct {
	rate, burst float64
	mu          sync.Mutex
	buckets     map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(rate, burst float64) *limiter {
	return &limiter{rate: rate, burst: burst, buckets: map[string]*bucket{}}
}

func (l *limiter) allow(client string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) > 100_000 { // forget everyone rather than grow without bound
		clear(l.buckets)
	}
	b, ok := l.buckets[client]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[client] = b
	}
	b.tokens = min(l.burst, b.tokens+max(now.Sub(b.last).Seconds(), 0)*l.rate)
	b.last = now
	assert.That(b.tokens >= 0 && b.tokens <= l.burst, "bucket of %s holds %v tokens of %v", client, b.tokens, l.burst)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// clientIP is the address a request came from: the connection's, or, with
// proxies in front, the one the outermost of them saw. Each proxy appends the
// address it saw to X-Forwarded-For, so with n proxies it is the nth from the
// end; anything before that came from the client and proves nothing. The
// header counts only on a connection from this machine (the proxy).
func clientIP(r *http.Request, proxies int) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); proxies > 0 && ip != nil && ip.IsLoopback() {
		var seen []string
		for _, v := range r.Header.Values("X-Forwarded-For") {
			seen = append(seen, strings.Split(v, ",")...)
		}
		if i := len(seen) - proxies; i >= 0 {
			if a := net.ParseIP(strings.TrimSpace(seen[i])); a != nil {
				return limitKey(a)
			}
		}
	}
	if ip := net.ParseIP(host); ip != nil {
		return limitKey(ip)
	}
	return host
}

// limitKey is what the limit counts by: an IPv4 address, or an IPv6 /64 (one
// subscriber has all of it, and could take a new address for every request).
func limitKey(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// limited wraps h with the limiter; when only is set, just the requests it
// accepts count.
func (s *Server) limited(h http.HandlerFunc, only func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.lim != nil && (only == nil || only(r)) && !s.lim.allow(clientIP(r, s.proxies), time.Now()) {
			w.Header().Set("Retry-After", "1")
			s.fail(w, r, http.StatusTooManyRequests, "rate_limited", "too many requests")
			return
		}
		h(w, r)
	}
}
