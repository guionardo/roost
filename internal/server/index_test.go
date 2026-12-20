package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestIndexAssetsVersioned(t *testing.T) {
	old := Version
	Version = "v9-test"
	t.Cleanup(func() { Version = old })
	store, err := OpenStore(filepath.Join(t.TempDir(), "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`href="/styles.css?v=v9-test"`,
		`href="/vendor/xterm.css?v=v9-test"`,
		`src="/vendor/xterm.js?v=v9-test"`,
		`src="/vendor/addon-fit.js?v=v9-test"`,
		`src="/app.js?v=v9-test"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("index missing %q:\n%s", want, body)
		}
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("index Cache-Control = %q, want no-cache", got)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js?v=v9-test", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Change server") {
		t.Fatalf("versioned app.js = %d len=%d", rec.Code, rec.Body.Len())
	}
}
