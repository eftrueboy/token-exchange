package httpapi

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"token-exchange/gateway/internal/config"
	"token-exchange/gateway/internal/transport/httpjson"
)

const (
	adminSessionCookieName = "tx_admin_session"
	maxAdminLoginBodyBytes = 4096
)

// adminSessions stores short-lived, in-process admin session IDs keyed by
// expiry time. Access is serialized by mu and expired entries are cleaned up
// lazily on each operation.
type adminSessions struct {
	mu       sync.Mutex
	ttl      time.Duration
	sessions map[string]time.Time
}

func newAdminSessions(ttl time.Duration) *adminSessions {
	if ttl <= 0 {
		ttl = config.DefaultAdminSessionTTL
	}
	return &adminSessions{
		ttl:      ttl,
		sessions: make(map[string]time.Time),
	}
}

func (s *adminSessions) maxAge() int {
	seconds := int(s.ttl / time.Second)
	if seconds < 1 {
		return 1
	}
	return seconds
}

func (s *adminSessions) create() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(raw[:])

	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked(now)
	s.sessions[id] = now.Add(s.ttl)
	return id, nil
}

func (s *adminSessions) valid(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.cleanupLocked(now)
	expiry, ok := s.sessions[id]
	if !ok || !now.Before(expiry) {
		delete(s.sessions, id)
		return false
	}
	return true
}

func (s *adminSessions) delete(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, id)
	s.cleanupLocked(time.Now())
}

func (s *adminSessions) cleanupLocked(now time.Time) {
	for id, expiry := range s.sessions {
		if !now.Before(expiry) {
			delete(s.sessions, id)
		}
	}
}

func (s *adminSessions) setCookie(w http.ResponseWriter, id string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   s.maxAge(),
		Secure:   secure,
	})
}

func (s *adminSessions) clearCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     adminSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Secure:   secure,
	})
}

func writeAdminOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// adminOriginAllowed enforces the CSRF Origin check for admin state-changing
// POST requests when an Origin header is present.
func adminOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	return strings.EqualFold(parsed.Host, r.Host)
}

func adminLoginHandler(adminToken string, sessions *adminSessions, secureCookie bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !adminOriginAllowed(r) {
			httpjson.WriteError(w, http.StatusForbidden, "forbidden")
			return
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" {
			httpjson.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxAdminLoginBodyBytes+1))
		if err != nil || len(body) > maxAdminLoginBodyBytes {
			httpjson.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			httpjson.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if adminToken == "" || req.Token == "" ||
			subtle.ConstantTimeCompare([]byte(req.Token), []byte(adminToken)) != 1 {
			httpjson.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}

		id, err := sessions.create()
		if err != nil {
			httpjson.WriteError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		sessions.setCookie(w, id, secureCookie)
		writeAdminOK(w)
	})
}

func adminLogoutHandler(sessions *adminSessions, secureCookie bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !adminOriginAllowed(r) {
			httpjson.WriteError(w, http.StatusForbidden, "forbidden")
			return
		}
		if cookie, err := r.Cookie(adminSessionCookieName); err == nil {
			sessions.delete(cookie.Value)
		}
		sessions.clearCookie(w, secureCookie)
		writeAdminOK(w)
	})
}

func adminAuthMiddleware(sessions *adminSessions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(adminSessionCookieName)
		if err != nil || !sessions.valid(cookie.Value) {
			httpjson.WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func adminSessionStatusHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeAdminOK(w)
	})
}
