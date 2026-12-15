package server

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestResolveRole(t *testing.T) {
	identity := map[string]Role{
		"admin":    RoleAdmin,
		"operator": RoleOperator,
		"viewer":   RoleViewer,
	}
	tests := []struct {
		name    string
		claims  map[string]any
		path    string
		roleMap map[string]Role
		want    Role
		ok      bool
	}{
		{
			name: "realm access array",
			claims: map[string]any{
				"realm_access": map[string]any{"roles": []any{"roost-admin", "x"}},
			},
			path:    "realm_access.roles",
			roleMap: map[string]Role{"roost-admin": RoleAdmin},
			want:    RoleAdmin,
			ok:      true,
		},
		{
			name:    "groups string",
			claims:  map[string]any{"groups": "roost-viewers"},
			path:    "groups",
			roleMap: map[string]Role{"roost-viewers": RoleViewer},
			want:    RoleViewer,
			ok:      true,
		},
		{
			name: "dotted resource access",
			claims: map[string]any{
				"resource_access": map[string]any{
					"roost": map[string]any{"roles": []any{"roost-operator"}},
				},
			},
			path:    "resource_access.roost.roles",
			roleMap: map[string]Role{"roost-operator": RoleOperator},
			want:    RoleOperator,
			ok:      true,
		},
		{
			name:    "identity map",
			claims:  map[string]any{"roles": []any{"admin"}},
			path:    "roles",
			roleMap: identity,
			want:    RoleAdmin,
			ok:      true,
		},
		{
			name:    "custom map",
			claims:  map[string]any{"groups": []any{"staff"}},
			path:    "groups",
			roleMap: map[string]Role{"staff": RoleOperator},
			want:    RoleOperator,
			ok:      true,
		},
		{
			name: "multiple roles choose highest",
			claims: map[string]any{
				"realm_access": map[string]any{"roles": []any{"viewer", "admin", "operator"}},
			},
			path:    "realm_access.roles",
			roleMap: identity,
			want:    RoleAdmin,
			ok:      true,
		},
		{
			name:    "unknown role",
			claims:  map[string]any{"realm_access": map[string]any{"roles": []any{"other"}}},
			path:    "realm_access.roles",
			roleMap: identity,
			ok:      false,
		},
		{
			name:    "missing claim",
			claims:  map[string]any{"sub": "user"},
			path:    "realm_access.roles",
			roleMap: identity,
			ok:      false,
		},
		{
			name:    "invalid mapped role ignored",
			claims:  map[string]any{"groups": []any{"root"}},
			path:    "groups",
			roleMap: map[string]Role{"root": Role("superuser")},
			ok:      false,
		},
		{
			name:    "missing intermediate path",
			claims:  map[string]any{"resource_access": "not-a-map"},
			path:    "resource_access.roost.roles",
			roleMap: identity,
			ok:      false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := resolveRole(tc.claims, tc.path, tc.roleMap)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("resolveRole() = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestClaimValues(t *testing.T) {
	claims := map[string]any{
		"one":  "single",
		"list": []any{"a", "b", 7},
		"nested": map[string]any{
			"roles": []any{"admin"},
		},
	}
	if got := claimValues(claims, "one"); len(got) != 1 || got[0] != "single" {
		t.Fatalf("string claim = %v", got)
	}
	if got := claimValues(claims, "list"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("list claim = %v", got)
	}
	if got := claimValues(claims, "nested.roles"); len(got) != 1 || got[0] != "admin" {
		t.Fatalf("nested claim = %v", got)
	}
	if got := claimValues(claims, "missing.path"); len(got) != 0 {
		t.Fatalf("missing claim = %v", got)
	}
}

func TestOIDCConfigValidate(t *testing.T) {
	valid := OIDCConfig{
		Issuer:      "https://id.example.com",
		ClientID:    "roost",
		RedirectURL: "https://roost.example.com/auth/callback",
		RoleMap:     map[string]Role{"admin": RoleAdmin},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}

	tests := []struct {
		name string
		edit func(*OIDCConfig)
		ok   bool
	}{
		{"loopback http allowed", func(c *OIDCConfig) {
			c.Issuer = "http://127.0.0.1:8080"
			c.RedirectURL = "http://localhost:8080/auth/callback"
		}, true},
		{"default role map", func(c *OIDCConfig) {
			c.RoleMap = nil
		}, true},
		{"missing issuer", func(c *OIDCConfig) { c.Issuer = "" }, false},
		{"missing client id", func(c *OIDCConfig) { c.ClientID = "" }, false},
		{"missing redirect url", func(c *OIDCConfig) { c.RedirectURL = "" }, false},
		{"non https issuer", func(c *OIDCConfig) { c.Issuer = "http://id.example.com" }, false},
		{"non https redirect", func(c *OIDCConfig) { c.RedirectURL = "http://roost.example.com/auth/callback" }, false},
		{"invalid role value", func(c *OIDCConfig) {
			c.RoleMap = map[string]Role{"root": Role("superuser")}
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			if tc.edit != nil {
				tc.edit(&cfg)
			}
			err := cfg.Validate()
			if tc.ok && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("Validate() = nil, want error")
			}
		})
	}
}

type fakeOIDC struct {
	clientID string
	key      *rsa.PrivateKey
	kid      string
	jwks     []byte
	server   *httptest.Server

	mu        sync.Mutex
	issuer    string
	nonce     string
	mutate    func(map[string]any)
	tokenForm url.Values
}

func newFakeOIDC(t *testing.T, clientID string) *fakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	f := &fakeOIDC{clientID: clientID, key: key, kid: "test-key"}
	pub := key.PublicKey
	jwks, err := json.Marshal(map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"kid": f.kid,
			"use": "sig",
			"alg": "RS256",
			"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}},
	})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}
	f.jwks = jwks

	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		issuer := f.issuer
		f.mu.Unlock()
		writeTestJSON(w, http.StatusOK, map[string]any{
			"issuer":                                issuer,
			"authorization_endpoint":                issuer + "/authorize",
			"token_endpoint":                        issuer + "/token",
			"jwks_uri":                              issuer + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(f.jwks)
	})
	mux.HandleFunc("/token", f.handleToken)

	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	f.mu.Lock()
	f.issuer = f.server.URL
	f.mu.Unlock()
	return f
}

func (f *fakeOIDC) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	form := make(url.Values, len(r.PostForm))
	for k, v := range r.PostForm {
		form[k] = append([]string(nil), v...)
	}
	f.mu.Lock()
	f.tokenForm = form
	issuer := f.issuer
	nonce := f.nonce
	mutate := f.mutate
	f.mu.Unlock()

	claims := map[string]any{
		"iss":                issuer,
		"sub":                "user-123",
		"aud":                f.clientID,
		"exp":                time.Now().Add(5 * time.Minute).Unix(),
		"iat":                time.Now().Add(-time.Minute).Unix(),
		"email":              "alice@example.com",
		"preferred_username": "alice",
		"name":               "Alice Example",
		"nonce":              nonce,
		"realm_access":       map[string]any{"roles": []any{"roost-admin"}},
	}
	if mutate != nil {
		mutate(claims)
	}
	writeTestJSON(w, http.StatusOK, map[string]any{
		"access_token": "fake-access-token",
		"token_type":   "Bearer",
		"expires_in":   300,
		"id_token":     f.signIDToken(claims),
	})
}

func (f *fakeOIDC) signIDToken(claims map[string]any) string {
	header, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": f.kid})
	if err != nil {
		panic(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		panic(err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		panic(err)
	}
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func (f *fakeOIDC) URL() string { return f.server.URL }

func (f *fakeOIDC) setNonce(n string) {
	f.mu.Lock()
	f.nonce = n
	f.mu.Unlock()
}

func (f *fakeOIDC) setMutate(fn func(map[string]any)) {
	f.mu.Lock()
	f.mutate = fn
	f.mu.Unlock()
}

func (f *fakeOIDC) lastTokenForm() url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	form := make(url.Values, len(f.tokenForm))
	for k, v := range f.tokenForm {
		form[k] = append([]string(nil), v...)
	}
	return form
}

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func setupOIDCAuth(t *testing.T) (*Auth, *fakeOIDC, OIDCConfig) {
	t.Helper()
	a := newAuth(t)
	fake := newFakeOIDC(t, "roost-client")
	cfg := OIDCConfig{
		Issuer:       fake.URL(),
		ClientID:     "roost-client",
		ClientSecret: "super-secret",
		RedirectURL:  "http://localhost/auth/callback",
		ProviderName: "Keycloak",
		RoleClaim:    "realm_access.roles",
		RoleMap: map[string]Role{
			"roost-admin":  RoleAdmin,
			"roost-viewer": RoleViewer,
		},
	}
	if err := a.EnableOIDC(context.Background(), cfg); err != nil {
		t.Fatalf("EnableOIDC: %v", err)
	}
	if a.Mode() != AuthModeOIDC {
		t.Fatalf("mode = %q", a.Mode())
	}
	return a, fake, cfg
}

type oidcLoginStart struct {
	authURL *url.URL
	cookies map[string]*http.Cookie
}

func beginOIDCLogin(t *testing.T, a *Auth) oidcLoginStart {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
	rec := httptest.NewRecorder()
	a.OIDCLogin(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	authURL, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse location: %v", err)
	}
	cookies := map[string]*http.Cookie{}
	for _, c := range rec.Result().Cookies() {
		cookies[c.Name] = c
	}
	return oidcLoginStart{authURL: authURL, cookies: cookies}
}

func pkceS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestOIDCLoginAndCallbackSuccess(t *testing.T) {
	a, fake, cfg := setupOIDCAuth(t)
	start := beginOIDCLogin(t, a)
	q := start.authURL.Query()

	stateCookie := start.cookies[oidcStateCookieName]
	nonceCookie := start.cookies[oidcNonceCookieName]
	verifierCookie := start.cookies[oidcVerifierCookieName]
	if stateCookie == nil || nonceCookie == nil || verifierCookie == nil {
		t.Fatalf("missing auth cookies: %v", start.cookies)
	}
	for name, c := range map[string]*http.Cookie{
		oidcStateCookieName:    stateCookie,
		oidcNonceCookieName:    nonceCookie,
		oidcVerifierCookieName: verifierCookie,
	} {
		if c.Path != "/auth" || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 600 {
			t.Fatalf("cookie %s flags = path=%q httpOnly=%v sameSite=%v maxAge=%d", name, c.Path, c.HttpOnly, c.SameSite, c.MaxAge)
		}
	}
	if q.Get("state") == "" || q.Get("state") != stateCookie.Value {
		t.Fatalf("state = %q cookie = %q", q.Get("state"), stateCookie.Value)
	}
	if q.Get("nonce") == "" || q.Get("nonce") != nonceCookie.Value {
		t.Fatalf("nonce = %q cookie = %q", q.Get("nonce"), nonceCookie.Value)
	}
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != pkceS256(verifierCookie.Value) {
		t.Fatalf("pkce challenge = %q method = %q", q.Get("code_challenge"), q.Get("code_challenge_method"))
	}
	if q.Get("redirect_uri") != cfg.RedirectURL || q.Get("client_id") != cfg.ClientID || q.Get("response_type") != "code" {
		t.Fatalf("auth url query = %v", q)
	}
	scope := q.Get("scope")
	for _, want := range []string{"openid", "profile", "email"} {
		if !strings.Contains(" "+scope+" ", " "+want+" ") {
			t.Fatalf("scope %q missing %q", scope, want)
		}
	}

	fake.setNonce(q.Get("nonce"))
	cbReq := httptest.NewRequest(http.MethodGet, "/auth/callback?code=abc&state="+url.QueryEscape(q.Get("state")), nil)
	for _, c := range start.cookies {
		cbReq.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	a.OIDCCallback(rec, cbReq)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
		t.Fatalf("callback status = %d location = %q body=%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	form := fake.lastTokenForm()
	if form.Get("code") != "abc" || form.Get("code_verifier") != verifierCookie.Value || form.Get("grant_type") != "authorization_code" {
		t.Fatalf("token form = %v", form)
	}

	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatalf("missing session cookie; cookies=%v", rec.Result().Cookies())
	}
	if !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode || sessionCookie.Path != "/" {
		t.Fatalf("session cookie flags = %+v", sessionCookie)
	}
	session, err := a.parse(sessionCookie.Value)
	if err != nil {
		t.Fatalf("parse session: %v", err)
	}
	if session.Username != "alice" || session.Name != "Alice Example" || session.Role != RoleAdmin || session.Mode != AuthModeOIDC {
		t.Fatalf("session = %+v", session)
	}

	meReq := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	meReq.AddCookie(sessionCookie)
	meRec := httptest.NewRecorder()
	a.Require(http.HandlerFunc(a.Me)).ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("me status = %d", meRec.Code)
	}
	var me map[string]any
	if err := json.NewDecoder(meRec.Body).Decode(&me); err != nil {
		t.Fatalf("decode me: %v", err)
	}
	if me["username"] != "alice" || me["role"] != "admin" || me["mode"] != AuthModeOIDC || me["name"] != "Alice Example" {
		t.Fatalf("me = %v", me)
	}
	if maintenance, ok := me["maintenance"].(bool); !ok || maintenance {
		t.Fatalf("me maintenance = %v, want false", me["maintenance"])
	}
	if strings.Contains(meRec.Body.String(), cfg.ClientSecret) {
		t.Fatal("me leaked client secret")
	}
}

func TestOIDCCallbackRejects(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(map[string]any)
		state      func(string) string
		wantStatus int
	}{
		{
			name:       "state mismatch",
			state:      func(string) string { return "wrong-state" },
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "nonce mismatch",
			mutate:     func(c map[string]any) { c["nonce"] = "wrong-nonce" },
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "wrong audience",
			mutate:     func(c map[string]any) { c["aud"] = "other-client" },
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "expired token",
			mutate:     func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() },
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "wrong issuer",
			mutate:     func(c map[string]any) { c["iss"] = "https://evil.example.com" },
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "unmapped role",
			mutate: func(c map[string]any) {
				c["realm_access"] = map[string]any{"roles": []any{"unmapped"}}
			},
			wantStatus: http.StatusForbidden,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, fake, _ := setupOIDCAuth(t)
			start := beginOIDCLogin(t, a)
			q := start.authURL.Query()
			fake.setNonce(q.Get("nonce"))
			fake.setMutate(tc.mutate)
			state := q.Get("state")
			if tc.state != nil {
				state = tc.state(state)
			}
			req := httptest.NewRequest(http.MethodGet, "/auth/callback?code=abc&state="+url.QueryEscape(state), nil)
			for _, c := range start.cookies {
				req.AddCookie(c)
			}
			rec := httptest.NewRecorder()
			a.OIDCCallback(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			for _, c := range rec.Result().Cookies() {
				if c.Name == cookieName && c.MaxAge >= 0 && c.Value != "" {
					t.Fatalf("rejected callback set session cookie: %+v", c)
				}
			}
		})
	}
}

func TestAuthConfig(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	srv := New(store)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("local config status = %d", rec.Code)
	}
	var local map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&local); err != nil {
		t.Fatal(err)
	}
	if len(local) != 2 || local["mode"] != AuthModeLocal {
		t.Fatalf("local config = %v", local)
	}
	if maintenance, ok := local["maintenance"].(bool); !ok || maintenance {
		t.Fatalf("local config maintenance = %v, want false", local["maintenance"])
	}

	fake := newFakeOIDC(t, "roost-client")
	cfg := OIDCConfig{
		Issuer:       fake.URL(),
		ClientID:     "roost-client",
		ClientSecret: "super-secret",
		RedirectURL:  "http://localhost/auth/callback",
		ProviderName: "Keycloak",
		RoleMap:      map[string]Role{"roost-admin": RoleAdmin},
	}
	if err := srv.Auth.EnableOIDC(context.Background(), cfg); err != nil {
		t.Fatalf("EnableOIDC: %v", err)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("oidc config status = %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, cfg.ClientSecret) {
		t.Fatal("auth config leaked client secret")
	}
	var oidc map[string]any
	if err := json.Unmarshal([]byte(body), &oidc); err != nil {
		t.Fatalf("decode oidc config: %v body=%s", err, body)
	}
	if len(oidc) != 3 || oidc["mode"] != AuthModeOIDC || oidc["provider"] != "Keycloak" {
		t.Fatalf("oidc config = %v", oidc)
	}
	if maintenance, ok := oidc["maintenance"].(bool); !ok || maintenance {
		t.Fatalf("oidc config maintenance = %v, want false", oidc["maintenance"])
	}

	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	if loginRec.Code != http.StatusFound {
		t.Fatalf("GET /auth/login status = %d", loginRec.Code)
	}
	cbRec := httptest.NewRecorder()
	srv.ServeHTTP(cbRec, httptest.NewRequest(http.MethodGet, "/auth/callback", nil))
	if cbRec.Code != http.StatusBadRequest {
		t.Fatalf("GET /auth/callback status = %d", cbRec.Code)
	}
	localLogin := httptest.NewRecorder()
	srv.ServeHTTP(localLogin, httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"username":"u","password":"p"}`)))
	if localLogin.Code != http.StatusNotFound {
		t.Fatalf("local login in oidc mode status = %d", localLogin.Code)
	}
}
