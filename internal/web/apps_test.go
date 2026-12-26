package web

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"mikhmon-go/internal/store"
)

func TestAppStats(t *testing.T) {
	fake := newFake()
	fake.tables["/ip/firewall/mangle"] = []map[string]any{{".id": "*X", "comment": "milik user", "chain": "prerouting"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true})
	app, _ := New(st)
	rt, _ := st.Router(1)
	c, release, err := app.pool.acquire(rt)
	if err != nil {
		t.Fatal(err)
	}
	// pasang: aturan lama gr-app dibersihkan, aturan user tetap
	for _, rule := range appRules() {
		if _, err := c.Add("/ip/firewall/mangle", rule); err != nil {
			t.Fatal(err)
		}
	}
	release()
	n := 0
	for _, m := range fake.tables["/ip/firewall/mangle"] {
		if strings.HasPrefix(fmt.Sprint(m["comment"]), "gr-app") {
			n++
		}
	}
	if n != len(appRules()) || !strings.Contains(appScript(), `tls-host="*googlevideo.com"`) {
		t.Fatalf("aturan terpasang: %d", n)
	}
	setBytes := func(cat string, b int64) {
		fake.mu.Lock()
		for _, m := range fake.tables["/ip/firewall/mangle"] {
			if m["comment"] == "gr-app:"+cat {
				m["bytes"] = strconv.FormatInt(b, 10)
			}
		}
		fake.mu.Unlock()
	}
	setBytes("youtube", 1000)
	setBytes("lainnya", 500)
	app.sampleApps(rt) // patokan
	setBytes("youtube", 9000)
	setBytes("lainnya", 2500)
	app.sampleApps(rt)
	setBytes("youtube", 100) // reset penghitung
	app.sampleApps(rt)
	var yt, oth int64
	for _, h := range st.AppHours(1, "2026-12") {
		switch h.Cat {
		case "youtube":
			yt += h.Bytes
		case "lainnya":
			oth += h.Bytes
		}
	}
	if yt != 8100 || oth != 2000 {
		t.Fatalf("youtube=%d lainnya=%d", yt, oth)
	}
	// hapus: hanya aturan gr-app
	c, release, _ = app.pool.acquire(rt)
	app.removeAppRules(c)
	release()
	if len(fake.tables["/ip/firewall/mangle"]) != 1 {
		t.Fatalf("sisa mangle: %v", fake.tables["/ip/firewall/mangle"])
	}
}

func TestAppsPageEmpty(t *testing.T) {
	fake := newFake()
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true})
	app, _ := New(st)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, err := cl.Get(ts.URL + "/r/1/apps")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	// halaman harus lengkap walau belum ada data (dulu berhenti di kartu ringkasan)
	for _, want := range []string{"Pasang sekarang", "Belum ada data", "Rata-rata trafik per jam", "</html>"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("tidak ada %q", want)
		}
	}
}
