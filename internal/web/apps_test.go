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
	if n != len(appRules()) || !strings.Contains(appScript(), `tls-host="*googlevideo.com"`) || !strings.Contains(appScript(), "add place-before=0 chain=forward action=passthrough comment=gr-app:total") {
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
	setBytes("total", 2000)
	setBytes("youtube:up", 100)
	setBytes("youtube:dn", 900)
	app.sampleApps(rt)           // patokan
	setBytes("total", 12000)     // +10000
	setBytes("youtube:up", 600)  // +500
	setBytes("youtube:dn", 7900) // +7000 → lainnya = 10000 - 7500 = 2500
	app.sampleApps(rt)
	app2, _ := New(st) // aplikasi dimulai ulang: penghitung terakhir diambil dari database
	setBytes("total", 12100)
	setBytes("youtube:dn", 7950)
	app2.sampleApps(rt) // +100 total, +50 youtube → lainnya +50
	var yt, oth int64
	for _, h := range st.AppHours(1, "2026-12") {
		switch h.Cat {
		case "youtube":
			yt += h.Bytes
		case "lainnya":
			oth += h.Bytes
		}
	}
	if yt != 7550 || oth != 2550 {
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

func TestQuicToggle(t *testing.T) {
	fake := newFake()
	fake.tables["/ip/firewall/filter"] = []map[string]any{{".id": "*F1", "chain": "forward", "action": "accept", "comment": "milik user"}}
	fake.tables["/ip/firewall/mangle"] = []map[string]any{}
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
	resp, _ := cl.Get(ts.URL + "/r/1/apps")
	b, _ := io.ReadAll(resp.Body)
	csrf := csrfRe.FindStringSubmatch(string(b))[1]
	cl.PostForm(ts.URL+"/r/1/apps", url.Values{"csrf": {csrf}}) // pasang
	cl.PostForm(ts.URL+"/r/1/apps", url.Values{"csrf": {csrf}, "act": {"quic-on"}})
	cl.PostForm(ts.URL+"/r/1/apps", url.Values{"csrf": {csrf}, "act": {"quic-on"}}) // tidak dobel
	n := 0
	for _, f := range fake.tables["/ip/firewall/filter"] {
		if f["comment"] == quicComment && f["dst-port"] == "443" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("aturan QUIC: %d", n)
	}
	resp, _ = cl.Get(ts.URL + "/r/1/apps")
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "Izinkan lagi") {
		t.Fatal("status QUIC tidak tampil")
	}
	cl.PostForm(ts.URL+"/r/1/apps", url.Values{"csrf": {csrf}, "act": {"quic-off"}})
	if len(fake.tables["/ip/firewall/filter"]) != 1 {
		t.Fatalf("filter tersisa: %v", fake.tables["/ip/firewall/filter"])
	}
}
