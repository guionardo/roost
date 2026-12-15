package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	oidcStateCookieName    = "roost_oidc_state"
	oidcNonceCookieName    = "roost_oidc_nonce"
	oidcVerifierCookieName = "roost_oidc_verifier"
	oidcAuthCookiePath     = "/auth"
	oidcAuthCookieMaxAge   = 600
)

type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	ProviderName string
	RoleClaim    string
	RoleMap      map[string]Role
}

type oidcRuntime struct {
	cfg      OIDCConfig
	oauth    *oauth2.Config
	verifier *oidc.IDTokenVerifier
}

func defaultOIDCRoleMap() map[string]Role {
	return map[string]Role{
		"admin":    RoleAdmin,
		"operator": RoleOperator,
		"viewer":   RoleViewer,
	}
}

func (c OIDCConfig) withDefaults() OIDCConfig {
	c.Issuer = strings.TrimSpace(c.Issuer)
	c.ClientID = strings.TrimSpace(c.ClientID)
	c.RedirectURL = strings.TrimSpace(c.RedirectURL)
	c.ProviderName = strings.TrimSpace(c.ProviderName)
	c.RoleClaim = strings.TrimSpace(c.RoleClaim)
	if c.ProviderName == "" {
		c.ProviderName = "SSO"
	}
	if c.RoleClaim == "" {
		c.RoleClaim = "realm_access.roles"
	}
	if len(c.RoleMap) == 0 {
		c.RoleMap = defaultOIDCRoleMap()
	} else {
		roles := make(map[string]Role, len(c.RoleMap))
		maps.Copy(roles, c.RoleMap)
		c.RoleMap = roles
	}
	return c
}

func (c OIDCConfig) Validate() error {
	c = c.withDefaults()
	if c.Issuer == "" {
		return errors.New("oidc issuer is required")
	}
	if err := validateOIDCEndpoint("issuer", c.Issuer); err != nil {
		return err
	}
	if c.ClientID == "" {
		return errors.New("oidc client id is required")
	}
	if c.RedirectURL == "" {
		return errors.New("oidc redirect url is required")
	}
	if err := validateOIDCEndpoint("redirect url", c.RedirectURL); err != nil {
		return err
	}
	for value, role := range c.RoleMap {
		if strings.TrimSpace(value) == "" {
			return errors.New("oidc role map key is required")
		}
		if !role.Valid() {
			return fmt.Errorf("oidc role map value %q is not a valid role", role)
		}
	}
	return nil
}

func validateOIDCEndpoint(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid oidc %s: %w", name, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("oidc %s must be an absolute URL", name)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		host := u.Hostname()
		if strings.EqualFold(host, "localhost") {
			return nil
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("oidc %s must use https except for loopback", name)
}

func (a *Auth) EnableOIDC(ctx context.Context, cfg OIDCConfig) error {
	cfg = cfg.withDefaults()
	if err := cfg.Validate(); err != nil {
		return err
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return fmt.Errorf("oidc discovery: %w", err)
	}
	rt := &oidcRuntime{
		cfg: cfg,
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     provider.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
	}
	a.oidcMu.Lock()
	a.oidc = rt
	a.oidcMu.Unlock()
	return a.SetMode(AuthModeOIDC)
}

func (a *Auth) oidcRuntime() *oidcRuntime {
	a.oidcMu.RLock()
	defer a.oidcMu.RUnlock()
	return a.oidc
}

func (a *Auth) AuthConfig(w http.ResponseWriter, r *http.Request) {
	if a.Mode() == AuthModeOIDC {
		provider := "SSO"
		if rt := a.oidcRuntime(); rt != nil {
			provider = rt.cfg.ProviderName
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":        AuthModeOIDC,
			"provider":    provider,
			"maintenance": a.store.Maintenance(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":        AuthModeLocal,
		"maintenance": a.store.Maintenance(),
	})
}

func randomOIDCToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (a *Auth) setOIDCAuthCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     oidcAuthCookiePath,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.requestIsHTTPS(r),
		MaxAge:   maxAge,
	})
}

func (a *Auth) clearOIDCAuthCookies(w http.ResponseWriter, r *http.Request) {
	for _, name := range []string{oidcStateCookieName, oidcNonceCookieName, oidcVerifierCookieName} {
		a.setOIDCAuthCookie(w, r, name, "", -1)
	}
}

func (a *Auth) OIDCLogin(w http.ResponseWriter, r *http.Request) {
	rt := a.oidcRuntime()
	if a.Mode() != AuthModeOIDC || rt == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "oidc authentication disabled"})
		return
	}
	key := oidcLoginKey(a.clientIP(r))
	if !a.throttle(w, key) {
		return
	}
	a.fail(key)
	state, err := randomOIDCToken()
	if err != nil {
		slog.Warn("oidc login failed", "reason", "state token")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "login failed"})
		return
	}
	nonce, err := randomOIDCToken()
	if err != nil {
		slog.Warn("oidc login failed", "reason", "nonce token")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "login failed"})
		return
	}
	verifier := oauth2.GenerateVerifier()

	a.setOIDCAuthCookie(w, r, oidcStateCookieName, state, oidcAuthCookieMaxAge)
	a.setOIDCAuthCookie(w, r, oidcNonceCookieName, nonce, oidcAuthCookieMaxAge)
	a.setOIDCAuthCookie(w, r, oidcVerifierCookieName, verifier, oidcAuthCookieMaxAge)

	authURL := rt.oauth.AuthCodeURL(state,
		oauth2.SetAuthURLParam("nonce", nonce),
		oauth2.S256ChallengeOption(verifier),
	)
	http.Redirect(w, r, authURL, http.StatusFound)
}

func (a *Auth) OIDCCallback(w http.ResponseWriter, r *http.Request) {
	rt := a.oidcRuntime()
	if a.Mode() != AuthModeOIDC || rt == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "oidc authentication disabled"})
		return
	}
	ip := a.clientIP(r)
	key := oidcCallbackKey(ip)
	if !a.throttle(w, key) {
		return
	}
	reject := func(msg string) {
		a.fail(key)
		slog.Warn("oidc callback rejected", "reason", msg)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
	}
	a.clearOIDCAuthCookies(w, r)

	query := r.URL.Query()
	state := query.Get("state")
	stateCookie := cookieValue(r, oidcStateCookieName)
	if state == "" || stateCookie == "" || subtle.ConstantTimeCompare([]byte(state), []byte(stateCookie)) != 1 {
		reject("invalid state")
		return
	}
	nonce := cookieValue(r, oidcNonceCookieName)
	verifier := cookieValue(r, oidcVerifierCookieName)
	code := query.Get("code")
	if nonce == "" || verifier == "" || code == "" {
		reject("invalid request")
		return
	}

	token, err := rt.oauth.Exchange(r.Context(), code, oauth2.VerifierOption(verifier))
	if err != nil {
		reject("token exchange failed")
		return
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		reject("missing id token")
		return
	}
	idToken, err := rt.verifier.Verify(r.Context(), rawIDToken)
	if err != nil {
		reject("invalid id token")
		return
	}
	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		reject("invalid id token claims")
		return
	}
	tokenNonce, _ := claims["nonce"].(string)
	if tokenNonce == "" || subtle.ConstantTimeCompare([]byte(tokenNonce), []byte(nonce)) != 1 {
		reject("invalid nonce")
		return
	}

	role, ok := resolveRole(claims, rt.cfg.RoleClaim, rt.cfg.RoleMap)
	if !ok {
		a.fail(key)
		slog.Warn("oidc callback rejected", "reason", "no mapped role")
		writeOIDCAccessDenied(w)
		return
	}
	if a.store.Maintenance() && role != RoleAdmin {
		slog.Warn("oidc callback rejected", "reason", "maintenance mode")
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "maintenance mode"})
		return
	}
	username := firstOIDCClaim(claims, "preferred_username", "email", "sub")
	if username == "" {
		reject("missing user identity")
		return
	}
	name := firstOIDCClaim(claims, "name")
	if name == "" {
		name = username
	}
	sessionToken, err := a.issue(username, name, role)
	if err != nil {
		slog.Warn("oidc callback rejected", "reason", "session issue failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "login failed"})
		return
	}
	a.reset(oidcLoginKey(ip))
	a.reset(key)
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    sessionToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.requestIsHTTPS(r),
		MaxAge:   int(a.ttl.Seconds()),
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

func writeOIDCAccessDenied(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = fmt.Fprint(w, `<!doctype html><html><head><meta charset="utf-8"><title>Access denied</title></head><body><h1>Access denied</h1><p>Your account has no Roost role assigned. Contact an administrator.</p></body></html>`)
}

func cookieValue(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

func firstOIDCClaim(claims map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := claims[key].(string); ok {
			if trimmed := strings.TrimSpace(value); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func claimValues(claims map[string]any, dotPath string) []string {
	path := strings.TrimSpace(dotPath)
	if path == "" || claims == nil {
		return nil
	}
	var current any = claims
	for part := range strings.SplitSeq(path, ".") {
		if part == "" {
			return nil
		}
		m, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current, ok = m[part]
		if !ok {
			return nil
		}
	}
	switch v := current.(type) {
	case string:
		return []string{v}
	case []any:
		values := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				values = append(values, s)
			}
		}
		return values
	case []string:
		return append([]string(nil), v...)
	default:
		return nil
	}
}

func roleRank(role Role) int {
	switch role {
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	default:
		return 0
	}
}

func resolveRole(claims map[string]any, claimPath string, roleMap map[string]Role) (Role, bool) {
	var best Role
	found := false
	for _, value := range claimValues(claims, claimPath) {
		role, ok := roleMap[value]
		if !ok || !role.Valid() {
			continue
		}
		if !found || roleRank(role) > roleRank(best) {
			best = role
			found = true
		}
	}
	return best, found
}
