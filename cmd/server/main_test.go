package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/guionardo/roost/internal/server"
)

func TestParseRoleMap(t *testing.T) {
	t.Run("empty returns nil for default identity map", func(t *testing.T) {
		got, err := parseRoleMap("  ")
		if err != nil || got != nil {
			t.Fatalf("parseRoleMap(empty) = %v, %v; want nil, nil", got, err)
		}
	})
	t.Run("valid pairs trimmed", func(t *testing.T) {
		got, err := parseRoleMap(" roost-admin = admin, staff=operator ,roost-viewer=viewer")
		if err != nil {
			t.Fatalf("parseRoleMap: %v", err)
		}
		want := map[string]server.Role{
			"roost-admin":  server.RoleAdmin,
			"staff":        server.RoleOperator,
			"roost-viewer": server.RoleViewer,
		}
		if len(got) != len(want) {
			t.Fatalf("role map = %v, want %v", got, want)
		}
		for key, role := range want {
			if got[key] != role {
				t.Fatalf("role map[%q] = %q, want %q", key, got[key], role)
			}
		}
	})
	for _, raw := range []string{"admin", "=admin", "admin=", "admin=superuser", "admin=admin,bad"} {
		if _, err := parseRoleMap(raw); err == nil {
			t.Fatalf("parseRoleMap(%q) should fail", raw)
		}
	}
}

func TestLoadOIDCSecret(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte("  file-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyFile := filepath.Join(dir, "empty")
	if err := os.WriteFile(emptyFile, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := loadOIDCSecret(secretFile, "env-secret")
	if err != nil || got != "file-secret" {
		t.Fatalf("file secret = %q, %v; want file-secret", got, err)
	}
	got, err = loadOIDCSecret("", " env-secret ")
	if err != nil || got != "env-secret" {
		t.Fatalf("env secret = %q, %v; want env-secret", got, err)
	}
	if _, err := loadOIDCSecret("", " "); err == nil {
		t.Fatal("missing secret should fail")
	}
	if _, err := loadOIDCSecret(emptyFile, "env-secret"); err == nil {
		t.Fatal("empty secret file should fail")
	}
	if _, err := loadOIDCSecret(filepath.Join(dir, "missing"), "env-secret"); err == nil {
		t.Fatal("unreadable secret file should fail")
	}
}
