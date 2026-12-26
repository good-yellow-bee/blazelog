package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestGetClientIP(t *testing.T) {
	saved := realIPConfig
	t.Cleanup(func() { realIPConfig = saved })

	const proxy = "192.0.2.1"
	tests := []struct {
		name    string
		trusted []string
		xff     []string
		xri     string
		want    string
	}{
		{"untrusted sender", nil, []string{"198.51.100.1, 203.0.113.5"}, "", proxy},
		{"proxy appends", []string{proxy}, []string{"198.51.100.1, 203.0.113.5"}, "", "203.0.113.5"},
		{"proxy overwrites", []string{proxy}, []string{"203.0.113.5"}, "", "203.0.113.5"},
		{"two proxies", []string{proxy, "10.0.0.0/8"}, []string{"198.51.100.1, 203.0.113.5, 10.1.1.1"}, "", "203.0.113.5"},
		{"proxy adds its own header line", []string{proxy}, []string{"198.51.100.1", "203.0.113.5"}, "", "203.0.113.5"},
		{"only proxies listed", []string{proxy, "10.0.0.0/8"}, []string{"10.1.1.1"}, "198.51.100.1", proxy},
		{"last entry is no address", []string{proxy}, []string{"198.51.100.1, unknown"}, "", proxy},
		{"X-Real-IP alone", []string{proxy}, nil, "203.0.113.5", "203.0.113.5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			realIPConfig = &RealIPConfig{}
			if tt.trusted != nil {
				if err := SetTrustedProxies(tt.trusted); err != nil {
					t.Fatal(err)
				}
			}
			r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
			r.RemoteAddr = proxy + ":1234"
			for _, v := range tt.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if tt.xri != "" {
				r.Header.Set("X-Real-IP", tt.xri)
			}
			if got := getClientIP(r); got != tt.want {
				t.Errorf("getClientIP = %s, want %s", got, tt.want)
			}
		})
	}
}

// Meant for the race detector.
func TestRateLimiter_ConcurrentUseOfOneKey(t *testing.T) {
	rl := NewRateLimiter(100)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				rl.Allow("one")
				rl.cleanup()
			}
		})
	}
	wg.Wait()
}
