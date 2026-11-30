package core

import (
	"math"
	"net"
	"strings"
	"sync"
	"time"
)

// Throttle is DRF's AnonRateThrottle at 60/hour: anonymous requests to AllowAny endpoints (register, login,
// Google sign-in, auth config), per client address. Same window logic as DRF's SimpleRateThrottle.
type Throttle struct {
	mu       sync.Mutex
	history  map[string][]time.Time
	Limit    int
	Duration time.Duration
	proxies  int
}

func NewThrottle(cfg Config) *Throttle {
	return &Throttle{history: map[string][]time.Time{}, Limit: 60, Duration: time.Hour, proxies: cfg.TrustedProxies}
}

// ident is DRF's get_ident: with NUM_PROXIES, the address that many hops from the end of X-Forwarded-For.
func (t *Throttle) ident(c *Ctx) string {
	xff, hasXFF := c.R.Header["X-Forwarded-For"]
	remote, _, err := net.SplitHostPort(c.R.RemoteAddr)
	if err != nil {
		remote = c.R.RemoteAddr
	}
	if t.proxies >= 0 {
		if t.proxies == 0 || !hasXFF {
			return remote
		}
		addrs := strings.Split(strings.Join(xff, ","), ",")
		n := t.proxies
		if n > len(addrs) {
			n = len(addrs)
		}
		return strings.TrimSpace(addrs[len(addrs)-n])
	}
	if hasXFF {
		return strings.Join(strings.Fields(strings.Join(xff, ",")), "")
	}
	return remote
}

func (t *Throttle) Check(c *Ctx) error {
	key := t.ident(c)
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.history[key]
	for len(h) > 0 && !h[len(h)-1].After(now.Add(-t.Duration)) {
		h = h[:len(h)-1]
	}
	if len(h) >= t.Limit {
		remaining := t.Duration - now.Sub(h[len(h)-1])
		available := t.Limit - len(h) + 1
		wait := 0.0
		if available > 0 {
			wait = remaining.Seconds() / float64(available)
		}
		secs := int(math.Ceil(wait))
		t.history[key] = h
		unit := "seconds"
		if secs == 1 {
			unit = "second"
		}
		err := Detail(429, "Request was throttled. Expected available in "+itoa(int64(secs))+" "+unit+".")
		err.Header = map[string][]string{"Retry-After": {itoa(int64(secs))}}
		return err
	}
	t.history[key] = append([]time.Time{now}, h...)
	if len(t.history) > 100000 { // forget idle clients now and then
		for k, v := range t.history {
			if len(v) == 0 || now.Sub(v[0]) > t.Duration {
				delete(t.history, k)
			}
		}
	}
	return nil
}
