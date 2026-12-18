package web

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"mikhmon-go/internal/ros"
)

func TestFmtBytesZero(t *testing.T) {
	if got := fmtBytes("0"); got != "0 B" {
		t.Fatalf("fmtBytes(0) = %q", got)
	}
	if got := fmtBytes("2048"); got != "2.00 KiB" {
		t.Fatalf("fmtBytes(2048) = %q", got)
	}
}

func TestDupLog(t *testing.T) {
	if !dupLog(ros.Item{"message": "->: nayra (1.2.3.4): logged in"}) || dupLog(ros.Item{"message": "nayra (1.2.3.4): logged in"}) {
		t.Fatal("dupLog salah")
	}
}

func TestNotFoundStyled(t *testing.T) {
	cl, base, _, done := setupApp(t, newFake())
	defer done()
	resp, err := cl.Get(base + "/r/1/quick")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(b), "tidak ditemukan") || !strings.Contains(string(b), "navbar") && !strings.Contains(string(b), "app.js") {
		t.Fatalf("404: %d %s", resp.StatusCode, b)
	}
}

func TestNavRouterOnGlobalPages(t *testing.T) {
	cl, base, _, done := setupApp(t, newFake())
	defer done()
	resp, _ := cl.Get(base + "/templates")
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), `href="/r/1/hotspot/users"`) {
		t.Fatal("menu router tidak tampil di halaman Template")
	}
}
