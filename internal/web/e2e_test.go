package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"mikhmon-go/internal/store"
)

// fakeRouter: tiruan REST API RouterOS v7 sederhana (in-memory).
type fakeRouter struct {
	mu     sync.Mutex
	tables map[string][]map[string]any
	seq    int
}

func newFake() *fakeRouter {
	f := &fakeRouter{tables: map[string][]map[string]any{}}
	f.tables["/system/resource"] = []map[string]any{{"board-name": "hAP ax^2", "version": "7.25.2", "uptime": "1d", "cpu-load": "5", "free-memory": "600000000", "free-hdd-space": "70000000"}}
	f.tables["/system/clock"] = []map[string]any{{"date": "2026-12-18", "time": "15:20:00"}}
	f.tables["/system/identity"] = []map[string]any{{"name": "MikroTik"}}
	f.tables["/ip/hotspot/user/profile"] = []map[string]any{{".id": "*1", "name": "default", "shared-users": "1", "default": true}}
	f.tables["/ip/hotspot"] = []map[string]any{{".id": "*1", "name": "hotspot1"}}
	f.tables["/interface"] = []map[string]any{{".id": "*1", "name": "ether1"}}
	f.tables["/system/script"] = []map[string]any{
		{".id": "*A", "name": "dec/18/2026-|-10:00:00-|-abc12-|-1000-|-10.0.0.2-|-AA-|-8h-|-default-|-vc-344-12.18.26-", "owner": "dec2026", "source": "dec/18/2026", "comment": "mikhmon"},
	}
	return f
}

func (f *fakeRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/rest")
	w.Header().Set("Content-Type", "application/json")
	switch r.Method {
	case http.MethodGet:
		var out []map[string]any
		for _, it := range f.tables[path] {
			ok := true
			for k, v := range r.URL.Query() {
				if k != ".proplist" && fmt.Sprint(it[k]) != v[0] {
					ok = false
				}
			}
			if ok {
				out = append(out, it)
			}
		}
		if out == nil {
			out = []map[string]any{}
		}
		json.NewEncoder(w).Encode(out)
	case http.MethodPut:
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		for _, it := range f.tables[path] {
			if m["name"] != nil && it["name"] == m["name"] {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"message":"failure: already have such name"}`)
				return
			}
		}
		f.seq++
		m[".id"] = fmt.Sprintf("*%X", 100+f.seq)
		f.tables[path] = append(f.tables[path], m)
		json.NewEncoder(w).Encode(m)
	case http.MethodPatch, http.MethodDelete:
		i := strings.LastIndex(path, "/")
		base, id := path[:i], path[i+1:]
		for n, it := range f.tables[base] {
			if it[".id"] == id {
				if r.Method == http.MethodDelete {
					f.tables[base] = append(f.tables[base][:n], f.tables[base][n+1:]...)
				} else {
					var m map[string]any
					json.NewDecoder(r.Body).Decode(&m)
					for k, v := range m {
						it[k] = v
					}
				}
				fmt.Fprint(w, `{}`)
				return
			}
		}
		w.WriteHeader(404)
		fmt.Fprint(w, `{"message":"no such item"}`)
	case http.MethodPost:
		if path == "/interface/monitor-traffic" {
			fmt.Fprint(w, `[{"rx-bits-per-second":"1000","tx-bits-per-second":"2000"}]`)
			return
		}
		fmt.Fprint(w, `[]`)
	}
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([0-9a-f]+)"`)

func TestEndToEnd(t *testing.T) {
	fake := newFake()
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}

	get := func(p string) string {
		t.Helper()
		resp, err := cl.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s -> %d\n%s", p, resp.StatusCode, b)
		}
		return string(b)
	}
	csrf := ""
	post := func(p string, v url.Values) string {
		t.Helper()
		if csrf != "" {
			v.Set("csrf", csrf)
		}
		resp, err := cl.PostForm(ts.URL+p, v)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("POST %s -> %d\n%s", p, resp.StatusCode, b)
		}
		return string(b)
	}

	if !strings.Contains(get("/"), "Setup Awal") {
		t.Fatal("harus diarahkan ke setup")
	}
	post("/setup", url.Values{"username": {"admin"}, "password": {"rahasia123"}, "password2": {"rahasia123"}})
	page := get("/routers/new")
	csrf = csrfRe.FindStringSubmatch(page)[1]

	rv := url.Values{"session": {"rizky"}, "host": {ru.Hostname()}, "port": {ru.Port()}, "conn_type": {"rest"},
		"username": {"admin"}, "password": {"x"}, "insecure_tls": {"on"}, "currency": {"Rp"}, "iface": {"ether1"}}
	if out := post("/routers/test", rv); !strings.Contains(out, "✅") {
		t.Fatalf("tes koneksi: %s", out)
	}
	dash := post("/routers/save", rv)
	if !strings.Contains(dash, "hAP ax^2") || !strings.Contains(dash, "Rp 1.000") {
		t.Fatalf("dashboard tidak sesuai:\n%s", dash)
	}

	post("/r/1/hotspot/profiles/save", url.Values{"name": {"1jam"}, "expmode": {"remc"}, "validity": {"1h"}, "price": {"2000"}, "sprice": {"2500"}, "lock": {"Enable"}})
	if p := get("/r/1/hotspot/profiles"); !strings.Contains(p, "Remove & Record") {
		t.Fatalf("profile:\n%s", p)
	}
	if len(fake.tables["/system/scheduler"]) != 1 {
		t.Fatalf("scheduler expired harus dibuat: %v", fake.tables["/system/scheduler"])
	}

	post("/r/1/hotspot/generate", url.Values{"qty": {"7"}, "profile": {"1jam"}, "mode": {"vc"}, "length": {"5"}, "charset": {"lower1"}, "engine": {"api"}})
	n := 0
	var comment string
	for _, u := range fake.tables["/ip/hotspot/user"] {
		n++
		comment = fmt.Sprint(u["comment"])
		if u["name"] != u["password"] {
			t.Fatal("mode vc: user harus = password")
		}
	}
	if n != 7 || !strings.HasPrefix(comment, "vc-") {
		t.Fatalf("generate: %d user, comment %q", n, comment)
	}
	pr := get("/r/1/hotspot/print?comment=" + url.QueryEscape(comment))
	if strings.Count(pr, `class="voucher"`) != 7 || !strings.Contains(pr, "Rp 2.500") {
		t.Fatalf("print voucher salah:\n%s", pr)
	}

	for _, p := range []string{"/r/1/hotspot/users", "/r/1/hotspot/users/add", "/r/1/hotspot/generate", "/r/1/hotspot/profiles/form?name=1jam",
		"/r/1/hotspot/active", "/r/1/hotspot/hosts", "/r/1/hotspot/ipbinding", "/r/1/hotspot/cookies",
		"/r/1/ppp/secrets", "/r/1/ppp/profiles", "/r/1/ppp/active", "/r/1/ppp/inactive", "/r/1/report", "/r/1/log",
		"/r/1/dhcp-leases", "/r/1/traffic", "/r/1/system/scheduler", "/r/1/api/stats", "/r/1/api/traffic", "/account", "/"} {
		get(p)
	}
	if rp := get("/r/1/report?month=dec2026"); !strings.Contains(rp, "abc12") {
		t.Fatal("laporan lama format Mikhmon harus terbaca")
	}

	post("/r/1/hotspot/users/action", url.Values{"act": {"remove-comment"}, "comment": {comment}})
	if len(fake.tables["/ip/hotspot/user"]) != 0 {
		t.Fatal("hapus per batch gagal")
	}
	post("/r/1/ppp/secrets/save", url.Values{"name": {"pelanggan1"}, "password": {"p"}, "service": {"pppoe"}, "profile": {"default"}})
	if len(fake.tables["/ppp/secret"]) != 1 {
		t.Fatal("tambah secret gagal")
	}

	// CSRF wajib
	resp, _ := cl.PostForm(ts.URL+"/r/1/hotspot/users/action", url.Values{"act": {"remove"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST tanpa CSRF harus 403, dapat %d", resp.StatusCode)
	}
}

func TestUpgradeLegacyProfile(t *testing.T) {
	fake := newFake()
	fake.tables["/ip/hotspot/user/profile"] = append(fake.tables["/ip/hotspot/user/profile"], map[string]any{
		".id": "*9", "name": "lama", "on-login": `:put (",rem,3000,1d,3500,,Disable,"); {:local date [ /system clock get date ];:local year [ :pick $date 7 11 ];}`})
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "x", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true})
	app, _ := New(st)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, _ := cl.Get(ts.URL + "/r/1/hotspot/profiles")
	b, _ := io.ReadAll(resp.Body)
	csrf := csrfRe.FindStringSubmatch(string(b))[1]
	cl.PostForm(ts.URL+"/r/1/hotspot/profiles/upgrade", url.Values{"csrf": {csrf}})
	var ol string
	for _, p := range fake.tables["/ip/hotspot/user/profile"] {
		if p["name"] == "lama" {
			ol = fmt.Sprint(p["on-login"])
		}
	}
	if !strings.Contains(ol, `:put (",rem,3000,1d,3500,,Disable,")`) || !strings.Contains(ol, `[:pick $d 4 5] = "-"`) {
		t.Fatalf("upgrade gagal: %s", ol)
	}
	if len(fake.tables["/system/scheduler"]) != 1 {
		t.Fatal("scheduler expired harus dibuat")
	}
}

func TestCustomTemplatePrint(t *testing.T) {
	fake := newFake()
	fake.tables["/ip/hotspot/user/profile"] = append(fake.tables["/ip/hotspot/user/profile"], map[string]any{
		".id": "*9", "name": "Rp1000", "on-login": `:put (",remc,1000,8h,1000,,Disable,");`})
	fake.tables["/ip/hotspot/user"] = []map[string]any{
		{".id": "*U1", "name": "ab12c", "password": "ab12c", "profile": "Rp1000", "comment": "vc-934-12.25.24-jk"},
		{".id": "*U2", "name": "user1", "password": "rahasia", "profile": "Rp1000", "comment": "vc-934-12.25.24-jk"},
	}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "x", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b",
		HotspotName: "RIZKY.NET", Currency: "Rp", InsecureTLS: true})
	src, _ := os.ReadFile("../../voucher-templates/mikhmon-kecil.html")
	app, _ := New(st)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, _ := cl.Get(ts.URL + "/templates")
	b, _ := io.ReadAll(resp.Body)
	csrf := csrfRe.FindStringSubmatch(string(b))[1]
	resp, _ = cl.PostForm(ts.URL+"/templates/save", url.Values{"csrf": {csrf}, "name": {"kecil"}, "source": {string(src)}, "make_default": {"on"}})
	resp.Body.Close()
	resp, _ = cl.Get(ts.URL + "/r/1/hotspot/print?comment=" + url.QueryEscape("vc-934-12.25.24-jk"))
	b, _ = io.ReadAll(resp.Body)
	h := string(b)
	if resp.StatusCode != 200 || strings.Count(h, `class="voucher"`) != 2 || !strings.Contains(h, "RIZKY.NET") ||
		!strings.Contains(h, " [2]") || !strings.Contains(h, "Rp 1.000") || !strings.Contains(h, "8h") || strings.Contains(h, "<?") {
		t.Fatalf("cetak template custom salah (%d):\n%s", resp.StatusCode, h)
	}
	resp, _ = cl.Get(ts.URL + "/r/1/hotspot/print?tpl=default&qr=yes&comment=" + url.QueryEscape("vc-934-12.25.24-jk"))
	b, _ = io.ReadAll(resp.Body)
	if strings.Count(string(b), "data:image/png;base64,") != 2 {
		t.Fatal("QR harus muncul di template default")
	}
	for _, p := range []string{"/templates", "/templates?name=kecil", "/templates/preview?name=kecil", "/logo"} {
		if r, _ := cl.Get(ts.URL + p); r.StatusCode != 200 {
			t.Fatalf("%s -> %d", p, r.StatusCode)
		}
	}
}
