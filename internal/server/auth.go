package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	cookieName    = "roost_session"
	AuthModeLocal = "local"
	AuthModeOIDC  = "oidc"
)

type Auth struct {
	store       *Store
	ttl         time.Duration
	trustProxy  bool
	mode        string
	mu          sync.Mutex
	attempts    map[string]*attempt
	maxFailures int
	window      time.Duration
	oidcMu      sync.RWMutex
	oidc        *oidcRuntime
}

type Session struct {
	Username  string
	Name      string
	Role      Role
	Mode      string
	ExpiresAt time.Time
}

type sessionClaims struct {
	jwt.RegisteredClaims
	Name string `json:"name"`
	Role Role   `json:"role"`
	Mode string `json:"auth_mode"`
}

type attempt struct {
	count int
	reset time.Time
}

func NewAuth(store *Store) *Auth {
	a := &Auth{
		store:       store,
		ttl:         12 * time.Hour,
		mode:        AuthModeLocal,
		attempts:    map[string]*attempt{},
		maxFailures: 5,
		window:      time.Minute,
	}
	for key, value := range store.LoginAttempts() {
		a.attempts[key] = &attempt{count: value.Count, reset: time.Unix(value.Reset, 0)}
	}
	return a
}

// SetTrustProxy enables X-Forwarded-* / CF-Connecting-IP handling. Keep it off
// unless every request comes through a trusted reverse proxy.
func (a *Auth) SetTrustProxy(trust bool) { a.trustProxy = trust }

func (a *Auth) SetMode(mode string) error {
	if mode != AuthModeLocal && mode != AuthModeOIDC {
		return errors.New("unknown auth mode")
	}
	a.mode = mode
	return nil
}

func (a *Auth) Mode() string { return a.mode }

func (a *Auth) issue(username, name string, role Role) (string, error) {
	now := time.Now()
	claims := sessionClaims{
		Subject:   username,
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(a.ttl)),
		Name:      name,
		Role:      role,
		Mode:      a.mode,
	}
	t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return t.SignedString(a.store.JWTSecret())
}

func (a *Auth) parse(token string) (Session, error) {
	var claims sessionClaims
	_, err := jwt.ParseWithClaims(token, &claims, func(t *jwt.Token) (any, error) {
		return a.store.JWTSecret(), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil {
		return Session{}, err
	}
	if claims.Subject == "" {
		return Session{}, errors.New("empty subject")
	}
	if !claims.Role.Valid() {
		return Session{}, errors.New("invalid role")
	}
	if claims.Mode != a.mode {
		return Session{}, errors.New("auth mode mismatch")
	}
	return Session{
		Username:  claims.Subject,
		Name:      claims.Name,
		Role:      claims.Role,
		Mode:      claims.Mode,
		ExpiresAt: claims.ExpiresAt.Time,
	}, nil
}

type ctxKey int

const userKey ctxKey = 0

func sessionFrom(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(userKey).(Session)
	return s, ok
}

func roleFrom(ctx context.Context) Role {
	s, _ := sessionFrom(ctx)
	return s.Role
}

func usernameFrom(ctx context.Context) string {
	s, _ := sessionFrom(ctx)
	return s.Username
}

func (a *Auth) Login(w http.ResponseWriter, r *http.Request) {
	if a.mode != AuthModeLocal {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "local authentication disabled"})
		return
	}
	key := a.clientIP(r)
	if !a.throttle(w, key) {
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if !a.store.CheckUser(req.Username, req.Password) {
		a.fail(key)
		slog.Warn("local login rejected", "username", req.Username, "ip", key)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	a.reset(key)

	token, err := a.issue(req.Username, req.Username, RoleAdmin)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "login failed"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.requestIsHTTPS(r),
		MaxAge:   int(a.ttl.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]string{"username": req.Username})
}

// throttle writes a 429 with Retry-After when key is over the attempt limit.
func (a *Auth) throttle(w http.ResponseWriter, key string) bool {
	allowed, retry := a.allow(key)
	if allowed {
		return true
	}
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(retry.Seconds()))))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts"})
	return false
}

func oidcLoginKey(ip string) string    { return "oidc-login:" + ip }
func oidcCallbackKey(ip string) string { return "oidc-callback:" + ip }

func (a *Auth) allow(key string) (bool, time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	entry := a.attempts[key]
	if entry == nil || time.Now().After(entry.reset) {
		return true, 0
	}
	if entry.count >= a.maxFailures {
		return false, time.Until(entry.reset)
	}
	return true, 0
}

func (a *Auth) fail(key string) {
	a.mu.Lock()
	now := time.Now()
	entry := a.attempts[key]
	if entry == nil || now.After(entry.reset) {
		entry = &attempt{reset: now.Add(a.window)}
		a.attempts[key] = entry
	}
	entry.count++
	if len(a.attempts) > 1024 {
		for k, v := range a.attempts {
			if now.After(v.reset) {
				delete(a.attempts, k)
			}
		}
	}
	a.mu.Unlock()
	a.persist()
}

func (a *Auth) reset(key string) {
	a.mu.Lock()
	delete(a.attempts, key)
	a.mu.Unlock()
	a.persist()
}

// persist writes non-expired attempts so a restart keeps the rate limit.
func (a *Auth) persist() {
	now := time.Now()
	snapshot := map[string]LoginAttempt{}
	a.mu.Lock()
	for key, entry := range a.attempts {
		if now.After(entry.reset) {
			delete(a.attempts, key)
			continue
		}
		snapshot[key] = LoginAttempt{Count: entry.count, Reset: entry.reset.Unix()}
	}
	a.mu.Unlock()
	if err := a.store.SaveLoginAttempts(snapshot); err != nil {
		slog.Warn("save login attempts", "err", err)
	}
}

func (a *Auth) clientIP(r *http.Request) string {
	if a.trustProxy {
		if ip := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); ip != "" {
			return ip
		}
		if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
			return ip
		}
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			first, _, _ := strings.Cut(forwarded, ",")
			if ip := strings.TrimSpace(first); ip != "" {
				return ip
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func (a *Auth) ChangePassword(w http.ResponseWriter, r *http.Request) {
	if a.mode != AuthModeLocal {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "local authentication disabled"})
		return
	}
	var req struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if len(req.New) < 8 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "new password must be at least 8 characters"})
		return
	}
	changed, err := a.store.ChangePassword(usernameFrom(r.Context()), req.Current, req.New)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "password change failed"})
		return
	}
	if !changed {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "current password is incorrect"})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.requestIsHTTPS(r),
		MaxAge:   -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.requestIsHTTPS(r),
		MaxAge:   -1,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) Me(w http.ResponseWriter, r *http.Request) {
	s, _ := sessionFrom(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"username":    s.Username,
		"name":        s.Name,
		"role":        string(s.Role),
		"mode":        s.Mode,
		"maintenance": a.store.Maintenance(),
	})
}

func (a *Auth) sessionFromRequest(r *http.Request) (Session, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return Session{}, false
	}
	s, err := a.parse(c.Value)
	if err != nil {
		return Session{}, false
	}
	return s, true
}

// Require rejects requests without a valid session cookie.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := a.sessionFromRequest(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if a.store.Maintenance() && s.Role != RoleAdmin {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "maintenance mode"})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, s)))
	})
}

// RequireRole authenticates then enforces role membership.
func (a *Auth) RequireRole(roles ...Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s, ok := a.sessionFromRequest(r)
			if !ok {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			if !slices.Contains(roles, s.Role) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
				return
			}
			if a.store.Maintenance() && s.Role != RoleAdmin {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "maintenance mode"})
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, s)))
		})
	}
}

// requestIsHTTPS is true under direct TLS, or behind a trusted proxy.
func (a *Auth) requestIsHTTPS(r *http.Request) bool {
	return r.TLS != nil || (a.trustProxy && r.Header.Get("X-Forwarded-Proto") == "https")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
