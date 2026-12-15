package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/guionardo/roost/internal/server"
)

var version = "dev"

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func parseRoleMap(raw string) (map[string]server.Role, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	roles := make(map[string]server.Role)
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, value, ok := strings.Cut(part, "=")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !ok || key == "" || value == "" {
			return nil, fmt.Errorf("invalid role map entry %q: want claimValue=role", part)
		}
		role := server.Role(value)
		if !role.Valid() {
			return nil, fmt.Errorf("invalid role %q in role map entry %q", value, part)
		}
		roles[key] = role
	}
	if len(roles) == 0 {
		return nil, nil
	}
	return roles, nil
}

func loadOIDCSecret(file, envValue string) (string, error) {
	if file = strings.TrimSpace(file); file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read oidc client secret file: %w", err)
		}
		secret := strings.TrimSpace(string(data))
		if secret == "" {
			return "", errors.New("oidc client secret file is empty")
		}
		return secret, nil
	}
	secret := strings.TrimSpace(envValue)
	if secret == "" {
		return "", errors.New("oidc client secret is required: set ROOST_OIDC_CLIENT_SECRET or -oidc-client-secret-file")
	}
	return secret, nil
}

func main() {
	addr := flag.String("addr", ":8080", "HTTP listen address")
	dataPath := flag.String("data", "data/control.json", "control store path")
	metricsAddr := flag.String("metrics-addr", "127.0.0.1:9091", "Prometheus metrics listen address (empty disables)")
	metricsToken := flag.String("metrics-token", os.Getenv("ROOST_METRICS_TOKEN"), "bearer token for /metrics (empty disables auth)")
	agentsDir := flag.String("agents-dir", "agents", "directory with agent binaries and installers")
	trustProxy := flag.Bool("trust-proxy", os.Getenv("ROOST_TRUST_PROXY") == "1", "trust X-Forwarded-* / CF-Connecting-IP from a reverse proxy")
	adminUser := flag.String("admin-user", "", "bootstrap admin username")
	adminPass := flag.String("admin-pass", "", "bootstrap admin password")
	authMode := flag.String("auth-mode", envOr("ROOST_AUTH_MODE", server.AuthModeLocal), "authentication mode: local or oidc")
	oidcIssuer := flag.String("oidc-issuer", os.Getenv("ROOST_OIDC_ISSUER"), "OIDC issuer URL")
	oidcClientID := flag.String("oidc-client-id", os.Getenv("ROOST_OIDC_CLIENT_ID"), "OIDC client id")
	oidcRedirectURL := flag.String("oidc-redirect-url", os.Getenv("ROOST_OIDC_REDIRECT_URL"), "OIDC callback URL")
	oidcRoleClaim := flag.String("oidc-role-claim", os.Getenv("ROOST_OIDC_ROLE_CLAIM"), "dot-separated claim path for roles")
	oidcRoleMap := flag.String("oidc-role-map", os.Getenv("ROOST_OIDC_ROLE_MAP"), "comma-separated claimValue=role map")
	oidcProviderName := flag.String("oidc-provider-name", os.Getenv("ROOST_OIDC_PROVIDER_NAME"), "login provider display name")
	oidcSecretFile := flag.String("oidc-client-secret-file", "", "path to file containing the OIDC client secret")
	flag.Parse()

	mode := strings.ToLower(strings.TrimSpace(*authMode))
	if mode != server.AuthModeLocal && mode != server.AuthModeOIDC {
		slog.Error("invalid auth mode", "auth_mode", mode, "allowed", "local, oidc")
		os.Exit(1)
	}
	var oidcCfg server.OIDCConfig
	if mode == server.AuthModeOIDC {
		roles, err := parseRoleMap(*oidcRoleMap)
		if err != nil {
			slog.Error("invalid oidc role map", "err", err)
			os.Exit(1)
		}
		secret, err := loadOIDCSecret(*oidcSecretFile, os.Getenv("ROOST_OIDC_CLIENT_SECRET"))
		if err != nil {
			slog.Error("invalid oidc client secret", "err", err)
			os.Exit(1)
		}
		oidcCfg = server.OIDCConfig{
			Issuer:       *oidcIssuer,
			ClientID:     *oidcClientID,
			ClientSecret: secret,
			RedirectURL:  *oidcRedirectURL,
			ProviderName: *oidcProviderName,
			RoleClaim:    *oidcRoleClaim,
			RoleMap:      roles,
		}
		if err := oidcCfg.Validate(); err != nil {
			slog.Error("invalid oidc config", "err", err)
			os.Exit(1)
		}
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(*oidcRedirectURL)), "http://") {
			slog.Warn("oidc redirect url is not https; use https outside local development")
		}
	}

	debug.SetGCPercent(50)
	debug.SetMemoryLimit(64 << 20)
	server.Version = version

	store, err := server.OpenStore(*dataPath)
	if err != nil {
		slog.Error("open control store", "err", err)
		os.Exit(1)
	}
	if mode == server.AuthModeLocal {
		if *adminUser != "" && *adminPass != "" {
			created, err := store.EnsureUser(*adminUser, *adminPass)
			if err != nil {
				slog.Error("bootstrap admin", "err", err)
				os.Exit(1)
			}
			if created {
				slog.Info("bootstrap admin created", "username", *adminUser)
			}
		}
		if !store.HasUsers() {
			slog.Warn("no dashboard users; pass -admin-user and -admin-pass to create one")
		}
	} else if *adminUser != "" || *adminPass != "" {
		slog.Warn("bootstrap admin flags ignored in oidc mode")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := server.New(store)
	srv.AgentsDir = *agentsDir
	srv.MetricsToken = *metricsToken
	srv.Auth.SetTrustProxy(*trustProxy)
	if mode == server.AuthModeOIDC {
		initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := srv.Auth.EnableOIDC(initCtx, oidcCfg)
		cancel()
		if err != nil {
			slog.Error("configure oidc", "err", err)
			os.Exit(1)
		}
	}
	if *metricsToken == "" {
		slog.Warn("metrics endpoint is unauthenticated; set -metrics-token or ROOST_METRICS_TOKEN")
	}
	go store.Run(ctx.Done(), 5*time.Minute)

	if *metricsAddr != "" {
		ms := &http.Server{
			Addr:              *metricsAddr,
			Handler:           srv.MetricsHandler(),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			if err := ms.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("metrics server", "err", err)
			}
		}()
		go func() {
			<-ctx.Done()
			_ = ms.Shutdown(context.Background())
		}()
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sh)
	}()

	slog.Info("roost listening", "addr", *addr, "metrics", *metricsAddr, "version", version, "auth_mode", mode)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("http server", "err", err)
		os.Exit(1)
	}
}
