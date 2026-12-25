package web

import (
	"crypto/subtle"
	"maps"
	"net"
	"net/netip"
	"time"
)

const (
	sessionLifetime  = 12 * time.Hour
	maxLoginFailures = 5
	loginBlock       = 15 * time.Minute
)

type loginFailures struct {
	count int
	until time.Time
}

// checkPassword counts wrong passwords per client. While a client is blocked
// even the right password is refused, otherwise guessing could simply go on.
// The check and the count share one lock so parallel guesses cannot slip by.
func (s *server) checkPassword(client, password string) (ok bool, wait time.Duration) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.failures, func(_ string, f loginFailures) bool { return !now.Before(f.until) })
	f := s.failures[client]
	if f.count >= maxLoginFailures {
		return false, f.until.Sub(now)
	}
	if subtle.ConstantTimeCompare([]byte(password), []byte(s.password)) == 1 {
		delete(s.failures, client)
		return true, 0
	}
	s.failures[client] = loginFailures{count: f.count + 1, until: now.Add(loginBlock)}
	return false, 0
}

// clientKey groups IPv6 clients by /64, the smallest block one host usually gets.
func clientKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		if prefix, err := ip.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return ip.String()
}
