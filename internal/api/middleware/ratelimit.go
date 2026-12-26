package middleware

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

// RealIPConfig configures how to extract the real client IP.
type RealIPConfig struct {
	// TrustedProxies is a list of trusted proxy IP addresses or CIDR ranges.
	// X-Forwarded-For and X-Real-IP headers are only trusted from these IPs.
	// If empty, proxy headers are ignored for security.
	TrustedProxies []string
	// parsedNets is the parsed CIDR networks for efficient lookup
	parsedNets []*net.IPNet
}

// realIPConfig is the global configuration for real IP extraction.
var realIPConfig = &RealIPConfig{}

// SetTrustedProxies configures the trusted proxy list.
// Should be called during server initialization.
func SetTrustedProxies(proxies []string) error {
	config := &RealIPConfig{TrustedProxies: proxies}
	for _, p := range proxies {
		// Try parsing as CIDR
		_, network, err := net.ParseCIDR(p)
		if err == nil {
			config.parsedNets = append(config.parsedNets, network)
			continue
		}
		// Try parsing as single IP
		ip := net.ParseIP(p)
		if ip != nil {
			// Convert to /32 or /128 CIDR
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			config.parsedNets = append(config.parsedNets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		return &net.ParseError{Type: "IP address or CIDR", Text: p}
	}
	realIPConfig = config
	return nil
}

// isTrustedProxy checks if an IP is in the trusted proxy list.
func isTrustedProxy(ipStr string) bool {
	if len(realIPConfig.parsedNets) == 0 {
		return false
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return false
	}
	for _, network := range realIPConfig.parsedNets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// RateLimiter implements a token bucket rate limiter using sync.Map.
// O(1) per request instead of O(n) sliding window.
type RateLimiter struct {
	limiters sync.Map      // key -> *rateLimiterEntry
	limit    rate.Limit    // requests per second
	burst    int           // max burst size
	window   time.Duration // for cleanup (entries unused for this long are removed)
}

// rateLimiterEntry wraps a limiter with last access time for cleanup.
type rateLimiterEntry struct {
	limiter    *rate.Limiter
	lastAccess atomic.Int64 // unix nano, updated on each access
}

// NewRateLimiter creates a new rate limiter with a 1 minute window.
func NewRateLimiter(limit int) *RateLimiter {
	return NewRateLimiterWithWindow(limit, time.Minute)
}

// NewRateLimiterWithWindow creates a new rate limiter.
// limit is requests per window.
func NewRateLimiterWithWindow(limit int, window time.Duration) *RateLimiter {
	rl := &RateLimiter{
		limit:  rate.Limit(float64(limit) / window.Seconds()),
		burst:  limit,
		window: window,
	}

	// Start cleanup goroutine
	go rl.cleanupLoop()

	return rl
}

// Allow checks if a request is allowed for the given key.
// O(1) operation using token bucket algorithm.
func (rl *RateLimiter) Allow(key string) bool {
	now := time.Now().UnixNano()

	// Load or create limiter for this key
	entry, loaded := rl.limiters.Load(key)
	if !loaded {
		newEntry := &rateLimiterEntry{limiter: rate.NewLimiter(rl.limit, rl.burst)}
		newEntry.lastAccess.Store(now)
		entry, _ = rl.limiters.LoadOrStore(key, newEntry)
	}

	e := entry.(*rateLimiterEntry)
	e.lastAccess.Store(now)

	return e.limiter.Allow()
}

// cleanupLoop periodically removes stale entries.
func (rl *RateLimiter) cleanupLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		rl.cleanup()
	}
}

// cleanup removes entries not accessed within the window.
func (rl *RateLimiter) cleanup() {
	cutoff := time.Now().Add(-rl.window).UnixNano()

	rl.limiters.Range(func(key, value any) bool {
		entry := value.(*rateLimiterEntry)
		if entry.lastAccess.Load() < cutoff {
			rl.limiters.Delete(key)
		}
		return true
	})
}

// jsonRateLimited writes a rate limited error response.
func jsonRateLimited(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    "RATE_LIMITED",
			"message": "too many requests",
		},
	}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

// RateLimitByIP returns middleware that rate limits by client IP.
func RateLimitByIP(limiter *RateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := getClientIP(r)

			if !limiter.Allow(ip) {
				jsonRateLimited(w)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// RateLimitByUser returns middleware that rate limits by authenticated user.
func RateLimitByUser(limiter *RateLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID := GetUserID(r.Context())
			if userID == "" {
				// Fall back to IP if no user
				userID = getClientIP(r)
			}

			if !limiter.Allow(userID) {
				jsonRateLimited(w)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// getClientIP extracts the client IP from the request.
// Only trusts proxy headers (X-Forwarded-For, X-Real-IP) when the request
// comes from a configured trusted proxy.
func getClientIP(r *http.Request) string {
	// Get the direct connection IP
	directIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		directIP = r.RemoteAddr
	}

	// Only trust proxy headers if request comes from a trusted proxy
	if isTrustedProxy(directIP) {
		// X-Forwarded-For is "client, proxy1, proxy2": each proxy appends the address
		// it saw, so the rightmost untrusted address is the client; what is left of it can be forged.
		if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				ip := strings.TrimSpace(parts[i])
				if net.ParseIP(ip) == nil {
					break
				}
				if !isTrustedProxy(ip) {
					return ip
				}
			}
			return directIP
		}

		// Check X-Real-IP header
		if xri := r.Header.Get("X-Real-IP"); xri != "" {
			xri = strings.TrimSpace(xri)
			if net.ParseIP(xri) != nil {
				return xri
			}
		}
	}

	// Fall back to direct connection IP
	return directIP
}

// IsRequestSecure returns true if the request arrived over HTTPS.
// For proxied requests, it only trusts X-Forwarded-Proto from trusted proxies.
func IsRequestSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}

	directIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		directIP = r.RemoteAddr
	}
	if !isTrustedProxy(directIP) {
		return false
	}

	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
