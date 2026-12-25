package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blackdragoon26/Myprod/internal/pool"
)

func loginServer(t *testing.T) (*server, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	s := &server{
		store: pool.NewStore(t.TempDir()), password: "right", now: func() time.Time { return now },
		sessions: map[string]session{}, failures: map[string]loginFailures{},
	}
	return s, &now
}

func login(s *server, remote, password string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"password": {password}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	s.handleLogin(rec, req)
	return rec
}

func TestLoginBlocksClientAfterRepeatedFailures(t *testing.T) {
	s, now := loginServer(t)
	for i := range maxLoginFailures {
		if rec := login(s, "198.51.100.7:1000", "wrong"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "invalid password") {
			t.Fatalf("failure %d: status=%d", i+1, rec.Code)
		}
	}
	// Another port is the same client, and the right password must not get through.
	rec := login(s, "198.51.100.7:2000", "right")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "900" || len(s.sessions) != 0 {
		t.Fatalf("blocked login: status=%d Retry-After=%q sessions=%d", rec.Code, rec.Header().Get("Retry-After"), len(s.sessions))
	}
	if !strings.Contains(rec.Body.String(), "too many failed logins") {
		t.Fatal("blocked login should say why")
	}
	if rec := login(s, "198.51.100.8:1000", "right"); rec.Code != http.StatusSeeOther {
		t.Fatalf("another client must not be blocked: status=%d", rec.Code)
	}
	*now = now.Add(loginBlock)
	if rec := login(s, "198.51.100.7:1000", "right"); rec.Code != http.StatusSeeOther {
		t.Fatalf("block should end: status=%d", rec.Code)
	}
}

func TestSuccessfulLoginClearsFailures(t *testing.T) {
	s, _ := loginServer(t)
	for range 3 {
		for range maxLoginFailures - 1 {
			login(s, "198.51.100.7:1", "wrong")
		}
		if rec := login(s, "198.51.100.7:1", "right"); rec.Code != http.StatusSeeOther {
			t.Fatalf("status = %d", rec.Code)
		}
	}
}

func TestParallelGuessesAreAllCounted(t *testing.T) {
	s, _ := loginServer(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	checked := 0
	for range 200 {
		wg.Go(func() {
			if _, wait := s.checkPassword("client", "wrong"); wait == 0 {
				mu.Lock()
				checked++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if checked != maxLoginFailures {
		t.Fatalf("%d guesses were checked, want %d", checked, maxLoginFailures)
	}
}

func TestClientKey(t *testing.T) {
	for remote, want := range map[string]string{
		"198.51.100.7:1234":          "198.51.100.7",
		"[::ffff:198.51.100.7]:1234": "198.51.100.7",
		"[2001:db8:1:2:aaaa::1]:1":   "2001:db8:1:2::/64",
		"[2001:db8:1:2:bbbb::9]:2":   "2001:db8:1:2::/64",
		"[fe80::1%en0]:3":            "fe80::/64",
	} {
		if got := clientKey(remote); got != want {
			t.Errorf("clientKey(%q) = %q, want %q", remote, got, want)
		}
	}
}

func TestSessionExpiresOnServer(t *testing.T) {
	s, now := loginServer(t)
	cookie := login(s, "198.51.100.7:1", "right").Result().Cookies()[0]
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(cookie)
	*now = now.Add(sessionLifetime - time.Second)
	if ok, csrf := s.auth(req); !ok || csrf == "" {
		t.Fatal("session should still be valid")
	}
	*now = now.Add(time.Second)
	if ok, _ := s.auth(req); ok {
		t.Fatal("an old cookie must stop working on the server")
	}
	if len(s.sessions) != 0 {
		t.Fatal("expired session should be removed")
	}
}

func TestLoginDropsOtherExpiredSessions(t *testing.T) {
	s, now := loginServer(t)
	login(s, "198.51.100.7:1", "right")
	*now = now.Add(sessionLifetime)
	login(s, "198.51.100.7:1", "right")
	if len(s.sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(s.sessions))
	}
}
