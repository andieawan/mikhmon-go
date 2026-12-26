package web

import (
	"archive/zip"
	"bytes"
	"context"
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
	"time"

	"mikhmon-go/internal/store"
	"mikhmon-go/internal/wa"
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
		if strings.HasSuffix(path, "/print") {
			var m map[string]any
			json.NewDecoder(r.Body).Decode(&m)
			if _, ok := m["count-only"]; ok {
				fmt.Fprintf(w, `{"ret":"%d"}`, len(f.tables[strings.TrimSuffix(path, "/print")]))
				return
			}
		}
		if path == "/ping" {
			fmt.Fprint(w, `[{"seq":"0","sent":"1","received":"1","packet-loss":"0"},{"seq":"1","sent":"2","received":"1","packet-loss":"50","min-rtt":"2ms100us","avg-rtt":"3ms","max-rtt":"4ms"}]`)
			return
		}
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

// helper: app + fake router + login, kembalikan klien, base URL, csrf.
func setupApp(t *testing.T, fake *fakeRouter) (*http.Client, string, string, func()) {
	t.Helper()
	rsrv := httptest.NewTLSServer(fake)
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "x", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b",
		HotspotName: "HS", DNSName: "hs.net", Currency: "Rp", InsecureTLS: true, Iface: "ether1"})
	app, _ := New(st)
	ts := httptest.NewServer(app.Handler())
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, _ := cl.Get(ts.URL + "/account")
	b, _ := io.ReadAll(resp.Body)
	m := csrfRe.FindStringSubmatch(string(b))
	if m == nil {
		t.Fatal("login gagal")
	}
	return cl, ts.URL, m[1], func() { ts.Close(); rsrv.Close() }
}

func TestEditUserAndExpired(t *testing.T) {
	fake := newFake()
	fake.tables["/ip/hotspot/user"] = []map[string]any{
		{".id": "*1", "name": "lama", "password": "x", "profile": "default", "comment": "dec/17/2026 10:00:00"},   // expired (router: 2026-12-18 15:20)
		{".id": "*2", "name": "isoLama", "password": "x", "profile": "default", "comment": "2026-12-18 15:00:00"}, // expired
		{".id": "*3", "name": "aktif", "password": "x", "profile": "default", "comment": "dec/19/2026 01:31:29"},  // belum
		{".id": "*4", "name": "baru", "password": "x", "profile": "default", "comment": "vc-934-12.25.24-jk"},     // belum login
		{".id": "*5", "name": "lain", "password": "x", "profile": "Rp1000", "comment": "dec/01/2026 10:00:00"},    // expired, profile lain
	}
	cl, base, csrf, done := setupApp(t, fake)
	defer done()

	resp, _ := cl.Get(base + "/r/1/hotspot/users?expired=1")
	b, _ := io.ReadAll(resp.Body)
	h := string(b)
	if !strings.Contains(h, "lama") || strings.Contains(h, ">aktif<") || !strings.Contains(h, "17/12/2026 10:00") {
		t.Fatalf("filter expired salah:\n%s", h)
	}

	resp, _ = cl.Get(base + "/r/1/hotspot/users/edit?name=aktif")
	if resp.StatusCode != 200 {
		t.Fatal("halaman edit", resp.StatusCode)
	}
	cl.PostForm(base+"/r/1/hotspot/users/edit", url.Values{"csrf": {csrf}, "id": {"*3"}, "orig": {"aktif"}, "name": {"aktif2"},
		"password": {"baru"}, "profile": {"Rp1000"}, "datalimit": {"2"}, "unit": {"GB"}, "comment": {"dec/19/2026 01:31:29"}})
	u := fake.tables["/ip/hotspot/user"][2]
	if u["name"] != "aktif2" || u["password"] != "baru" || u["limit-bytes-total"] != "2147483648" || u["limit-uptime"] != "0s" {
		t.Fatalf("edit gagal: %v", u)
	}

	cl.PostForm(base+"/r/1/hotspot/users/action", url.Values{"csrf": {csrf}, "act": {"remove-expired"}, "profile": {"default"}})
	var left []string
	for _, u := range fake.tables["/ip/hotspot/user"] {
		left = append(left, fmt.Sprint(u["name"]))
	}
	if strings.Join(left, ",") != "aktif2,baru,lain" {
		t.Fatalf("hapus expired per profile salah: %v", left)
	}
}

func TestQuickPrintAndCharts(t *testing.T) {
	fake := newFake()
	fake.tables["/system/script"] = append(fake.tables["/system/script"],
		map[string]any{".id": "*B", "name": "nov/03/2026-|-09:00:00-|-old1-|-5000-|-1.1.1.1-|-AA-|-1d-|-Rp5000-|-vc-1-11.03.26-", "owner": "nov2026", "source": "nov/03/2026", "comment": "mikhmon"},
		map[string]any{".id": "*C", "name": "dec/05/2026-|-09:00:00-|-old2-|-2000-|-1.1.1.1-|-AA-|-1d-|-Rp2000-|-vc-1-12.05.26-", "owner": "dec2026", "source": "dec/05/2026", "comment": "mikhmon"},
	)
	cl, base, csrf, done := setupApp(t, fake)
	defer done()
	cl.PostForm(base+"/r/1/quickprint/save", url.Values{"csrf": {csrf}, "name": {"10x1000"}, "qty": {"4"}, "profile": {"default"},
		"mode": {"vc"}, "length": {"5"}, "charset": {"num"}, "engine": {"api"}, "qr": {"on"}})
	resp, _ := cl.Get(base + "/r/1/quickprint")
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "10x1000") {
		t.Fatal("preset tidak muncul")
	}
	resp, err := cl.PostForm(base+"/r/1/quickprint/run", url.Values{"csrf": {csrf}, "id": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	h := string(b)
	if strings.Count(h, `class="voucher"`) != 4 || strings.Count(h, "data:image/png;base64,") != 4 || !strings.Contains(resp.Request.URL.RawQuery, "qr=yes") {
		t.Fatalf("quick print salah (%s):\n%.500s", resp.Request.URL, h)
	}
	resp, _ = cl.Get(base + "/r/1/report?month=dec2026")
	b, _ = io.ReadAll(resp.Body)
	h = string(b)
	if !strings.Contains(h, "data-charts=") || !strings.Contains(h, "nov2026") || !strings.Contains(h, "Rp 3.000") {
		t.Fatalf("laporan/grafik salah:\n%s", h)
	}
}

func TestLoginPage(t *testing.T) {
	fake := newFake()
	fake.tables["/ip/hotspot/user/profile"] = append(fake.tables["/ip/hotspot/user/profile"],
		map[string]any{".id": "*9", "name": "Rp1000", "on-login": `:put (",remc,1000,8h,1000,,Disable,");`},
		map[string]any{".id": "*8", "name": "Mingguan", "on-login": `:put (",rem,20000,7d,25000,,Disable,");`})
	cl, base, csrf, done := setupApp(t, fake)
	defer done()
	cl.PostForm(base+"/r/1/loginpage/save", url.Values{"csrf": {csrf}, "title": {"RIZKY <NET>"}, "color": {"#ff0000"},
		"wa": {"+62 812-3456"}, "prices": {"on"}, "member": {"on"}, "announce": {"Promo"}})
	resp, _ := cl.Get(base + "/r/1/loginpage/download")
	b, _ := io.ReadAll(resp.Body)
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		x, _ := io.ReadAll(rc)
		files[f.Name] = string(x)
	}
	login := files["login.html"]
	if len(files) != 5 || !strings.Contains(login, "$(chap-id)") || !strings.Contains(login, "RIZKY &lt;NET&gt;") ||
		!strings.Contains(login, "wa.me/628123456") || !strings.Contains(login, "Rp 1.000") || !strings.Contains(login, "Rp 25.000") ||
		strings.Index(login, "Rp 1.000") > strings.Index(login, "Rp 25.000") || !strings.Contains(files["md5.js"], "hexMD5") {
		t.Fatalf("zip salah: %v\n%s", len(files), login)
	}
	resp, _ = cl.Get(base + "/r/1/loginpage/preview?file=status.html")
	b, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || strings.Contains(string(b), "$(") || !strings.Contains(string(b), "ab12c") {
		t.Fatalf("preview salah: %s", b)
	}
}

func TestMain(m *testing.M) {
	noWorker = true
	os.Exit(m.Run())
}

func TestBillingIsolir(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/profile"] = []map[string]any{{".id": "*P1", "name": "10M"}, {".id": "*P2", "name": "isolir"}}
	fake.tables["/ppp/secret"] = []map[string]any{
		{".id": "*S1", "name": "budi", "profile": "10M", "service": "pppoe", "disabled": "false"},
		{".id": "*S2", "name": "siti", "profile": "10M", "service": "pppoe", "disabled": "false"},
	}
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*A1", "name": "budi"}}
	cl, base, csrf, done := setupApp(t, fake)
	defer done()
	post := func(p string, v url.Values) string {
		v.Set("csrf", csrf)
		resp, err := cl.PostForm(base+p, v)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	post("/r/1/billing/config", url.Values{"auto": {"on"}, "grace": {"3"}, "mode": {"profile"}, "isolir_profile": {"isolir"}, "wa_template": {"Hai {nama} {tagihan}"}})
	post("/r/1/billing/customer", url.Values{"secret": {"budi"}, "fee": {"150000"}, "due_day": {"10"}, "phone": {"0812345"}, "active": {"on"}})
	post("/r/1/billing/customer", url.Values{"secret": {"siti"}, "fee": {"100000"}, "due_day": {"20"}, "active": {"on"}})

	page := post("/r/1/billing/action", url.Values{"act": {"check"}})
	if !strings.Contains(page, "1 diisolir") {
		t.Fatalf("budi harus diisolir:\n%s", page)
	}
	if fake.tables["/ppp/secret"][0]["profile"] != "isolir" || fake.tables["/ppp/secret"][1]["profile"] != "10M" || len(fake.tables["/ppp/active"]) != 0 {
		t.Fatalf("isolir salah: %v / active %v", fake.tables["/ppp/secret"], fake.tables["/ppp/active"])
	}
	resp, _ := cl.Get(base + "/r/1/billing?semua=1")
	b, _ := io.ReadAll(resp.Body)
	h := string(b)
	if !strings.Contains(h, "Diisolir") || !strings.Contains(h, "Belum bayar") || !strings.Contains(h, "wa.me/62812345") {
		t.Fatalf("halaman tagihan salah:\n%s", h)
	}
	page = post("/r/1/billing/pay", url.Values{"secret": {"budi"}, "period": {"2026-12"}, "amount": {"150000"}})
	if !strings.Contains(page, "Isolir dibuka") || fake.tables["/ppp/secret"][0]["profile"] != "10M" {
		t.Fatalf("buka isolir gagal: %v\n%s", fake.tables["/ppp/secret"][0], page)
	}
	resp, _ = cl.Get(base + "/r/1/billing?semua=1")
	b, _ = io.ReadAll(resp.Body)
	page = string(b)
	if !strings.Contains(page, "Rp 150.000") || !strings.Contains(page, "Lunas") {
		t.Fatal("ringkasan/status lunas salah")
	}
}

// Format kolom Mikhmon: "host:port" di IP dan nomor urut interface traffic.
func TestMikhmonStyleRouterFields(t *testing.T) {
	fake := newFake()
	fake.tables["/interface"] = []map[string]any{{".id": "*1", "name": "ether1-wan"}, {".id": "*2", "name": "bridge-hotspot"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	app, _ := New(st)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, _ := cl.Get(ts.URL + "/routers/new")
	b, _ := io.ReadAll(resp.Body)
	csrf := csrfRe.FindStringSubmatch(string(b))[1]
	resp, _ = cl.PostForm(ts.URL+"/routers/save", url.Values{"csrf": {csrf}, "session": {"rizky"}, "host": {ru.Host}, "port": {"443"},
		"conn_type": {"rest"}, "username": {"rzk"}, "password": {"x"}, "insecure_tls": {"on"}, "iface": {"2"}, "currency": {"Rp"}})
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "Traffic bridge-hotspot") {
		t.Fatalf("host:port / nomor interface tidak dikenali:\n%.2000s", b)
	}
	rt, _ := st.Router(1)
	if rt.Host != ru.Hostname() || fmt.Sprint(rt.Port) != ru.Port() {
		t.Fatalf("host/port tersimpan salah: %s %d", rt.Host, rt.Port)
	}
}

func TestIdleTimeout(t *testing.T) {
	fake := newFake()
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "x", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, IdleTimeout: 1})
	app, _ := New(st)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	if r, _ := cl.Get(ts.URL + "/r/1/"); r.Request.URL.Path != "/r/1/" {
		t.Fatal("harus bisa buka dashboard")
	}
	app.mu.Lock()
	for _, ss := range app.sessions {
		ss.Active = time.Now().Add(-2 * time.Minute)
	}
	app.mu.Unlock()
	r, _ := cl.Get(ts.URL + "/r/1/")
	b, _ := io.ReadAll(r.Body)
	if r.Request.URL.Path != "/login" || !strings.Contains(string(b), "idle timeout") {
		t.Fatalf("harus keluar karena idle, dapat %s", r.Request.URL)
	}
}

func TestBatchCounts(t *testing.T) {
	fake := newFake()
	for i := 0; i < 5; i++ {
		fake.tables["/ip/hotspot/user"] = append(fake.tables["/ip/hotspot/user"], map[string]any{".id": fmt.Sprintf("*A%d", i), "name": fmt.Sprintf("a%d", i), "profile": "Rp1000", "comment": "vc-174-12.06.24-123"})
	}
	for i := 0; i < 2; i++ {
		fake.tables["/ip/hotspot/user"] = append(fake.tables["/ip/hotspot/user"], map[string]any{".id": fmt.Sprintf("*B%d", i), "name": fmt.Sprintf("b%d", i), "profile": "Harian", "comment": "vc-828-01.29.25-hbdfgs"})
	}
	cl, base, _, done := setupApp(t, fake)
	defer done()
	resp, _ := cl.Get(base + "/r/1/hotspot/users?comment=vc-828-01.29.25-hbdfgs")
	b, _ := io.ReadAll(resp.Body)
	h := string(b)
	if !strings.Contains(h, "vc-174-12.06.24-123 Rp1000 [5]") || !strings.Contains(h, "vc-828-01.29.25-hbdfgs Harian [2]") ||
		strings.Index(h, "vc-828-01.29.25-hbdfgs Harian") > strings.Index(h, "vc-174-12.06.24-123 Rp1000") || !strings.Contains(h, ">2 user</b>") {
		t.Fatalf("daftar batch salah:\n%s", h)
	}
}

// fakeWA: WhatsApp tiruan untuk tes.
type fakeWA struct {
	mu   sync.Mutex
	sent []string
}

func (f *fakeWA) Status() wa.Status               { return wa.Status{State: "connected", Phone: "6281111"} }
func (f *fakeWA) Login() error                    { return nil }
func (f *fakeWA) PairCode(string) (string, error) { return "ABCD-EFGH", nil }
func (f *fakeWA) Logout() error                   { return nil }
func (f *fakeWA) Connected() bool                 { return true }
func (f *fakeWA) Send(_ context.Context, phone, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, wa.NormalizePhone(phone)+": "+text)
	return nil
}

func TestBillingWhatsApp(t *testing.T) {
	fake := newFake() // jam router: 2026-12-18 15:20
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*S1", "name": "budi", "profile": "10M"}, {".id": "*S2", "name": "siti", "profile": "10M"}, {".id": "*S3", "name": "andi", "profile": "10M"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "x", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	cfg := st.BillingConfig(1)
	cfg.RemindAuto, cfg.ReceiptAuto, cfg.RemindFrom, cfg.RemindTo = true, true, 0, 24
	st.SaveBillingConfig(1, cfg)
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "budi", Fee: 150000, DueDay: 21, Phone: "0812-111", Note: "Pak Budi", Active: true}) // H-3
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "siti", Fee: 100000, DueDay: 25, Phone: "0813222", Active: true})                    // H-7: tidak
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "andi", Fee: 100000, DueDay: 15, Phone: "0814333", Active: true})                    // lewat 3 hari
	app, _ := New(st)
	fw := &fakeWA{}
	app.SetMessenger(fw)
	rt, _ := st.Router(1)
	c, rel, err := app.pool.acquire(rt)
	if err != nil {
		t.Fatal(err)
	}
	n := app.runReminders(rt, c)
	n2 := app.runReminders(rt, c) // hari yang sama: tidak dobel
	rel()
	if n != 2 || n2 != 0 || len(fw.sent) != 2 || !strings.Contains(strings.Join(fw.sent, "|"), "62812111: Yth. Pak Budi, tagihan internet bulan Desember 2026 sebesar Rp 150.000 jatuh tempo tanggal 21/12/2026") {
		t.Fatalf("pengingat salah (%d,%d): %v", n, n2, fw.sent)
	}
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, _ := cl.Get(ts.URL + "/r/1/billing?semua=1")
	b, _ := io.ReadAll(resp.Body)
	csrf := csrfRe.FindStringSubmatch(string(b))[1]
	if !strings.Contains(string(b), "WhatsApp terhubung") || !strings.Contains(string(b), "Kirim WA") || strings.Contains(string(b), ">Isolir<") {
		t.Fatalf("halaman tagihan WA salah")
	}
	cl.PostForm(ts.URL+"/r/1/billing/pay", url.Values{"csrf": {csrf}, "secret": {"siti"}, "period": {"2026-12"}, "amount": {"100000"}})
	time.Sleep(200 * time.Millisecond)
	fw.mu.Lock()
	last := fw.sent[len(fw.sent)-1]
	fw.mu.Unlock()
	if !strings.Contains(last, "62813222: Terima kasih siti, pembayaran internet bulan Desember 2026 sebesar Rp 100.000") {
		t.Fatalf("tanda terima salah: %s", last)
	}
	if logs := st.WALogs(1, 10); len(logs) != 3 {
		t.Fatalf("log WA harus 3, dapat %d", len(logs))
	}
}

func TestBillingOnlineOnly(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "on1", "profile": "3M"}, {".id": "*2", "name": "off1", "profile": "3M"}}
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*a", "name": "on1"}}
	cl, base, _, done := setupApp(t, fake)
	defer done()
	resp, _ := cl.Get(base + "/r/1/billing")
	b, _ := io.ReadAll(resp.Body)
	h := string(b)
	if !strings.Contains(h, "<b>on1</b>") || strings.Contains(h, "<b>off1</b>") || !strings.Contains(h, "Tampilkan offline (1)") {
		t.Fatalf("filter online salah:\n%s", h)
	}
	resp, _ = cl.Get(base + "/r/1/billing?semua=1")
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "<b>off1</b>") {
		t.Fatal("semua=1 tidak menampilkan offline")
	}
}
