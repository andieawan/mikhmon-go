package web

import (
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPWA(t *testing.T) {
	st, app, _ := newRouterEnv(t, nil)
	_ = st
	h := app.Handler()
	get := func(p string) (int, string, string) {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", p, nil))
		b, _ := io.ReadAll(rr.Body)
		return rr.Code, rr.Header().Get("Content-Type"), string(b)
	}
	code, ct, body := get("/manifest.webmanifest")
	var m map[string]any
	if code != 200 || !strings.Contains(ct, "manifest") || json.Unmarshal([]byte(body), &m) != nil || m["display"] != "standalone" {
		t.Fatalf("manifest: %d %s %s", code, ct, body)
	}
	for _, ic := range m["icons"].([]any) {
		src := ic.(map[string]any)["src"].(string)
		if c, ct, _ := get(src); c != 200 || ct != "image/png" {
			t.Fatalf("icon %s: %d %s", src, c, ct)
		}
	}
	if c, _, b := get("/sw.js"); c != 200 || !strings.Contains(b, "gr-"+Version) {
		t.Fatalf("sw: %d", c)
	}
	if c, _, b := get("/offline"); c != 200 || !strings.Contains(b, "Coba lagi") {
		t.Fatalf("offline: %d", c)
	}
}
