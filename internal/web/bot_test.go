package web

import (
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"mikhmon-go/internal/store"
)

func TestBotCommands(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}, {".id": "*2", "name": "siti", "profile": "10M"}}
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*a", "name": "budi", "uptime": "2h", "address": "10.0.0.2"}}
	fake.tables["/ip/hotspot/user/profile"] = []map[string]any{{".id": "*p", "name": "Rp1000", "on-login": `:put (",rem,1000,1d,1000,,Disable,")`}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp", DNSName: "rzk.biz.id"})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "budi", Fee: 150000, DueDay: 25, Phone: "0812-111", Note: "Pak Budi", Active: true})
	app, _ := New(st)
	app.SetMessenger(&fakeWA{})

	if got := app.handleBot("62899", "status"); got != "" {
		t.Fatalf("bot mati tetap membalas: %q", got)
	}
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899 000", Customers: true})
	admin := "62899000"
	check := func(from, msg, want string) {
		t.Helper()
		got := app.handleBot(from, msg)
		if !strings.Contains(got, want) {
			t.Fatalf("%q -> %q, mau berisi %q", msg, got, want)
		}
	}
	check(admin, "menu", "perintah admin")
	check(admin, "Status", "PPPoE online: 1 dari 2")
	check(admin, "ppp", "Tidak tersambung: siti")
	check(admin, "cek budi", "🟢 Online 2h")
	check(admin, "cek budi", "Tagihan Rp 150.000/bulan")
	check(admin, "tagihan", "budi")
	check(admin, "bayar budi", "✅ Pembayaran *budi*")
	check(admin, "bayar budi", "sudah tercatat lunas")
	check(admin, "voucher rp1000 3", "🎫 *3 voucher Rp1000* · Rp 1.000")
	check(admin, "voucher", "Profile: Rp1000")
	check(admin, "kick budi", "diputus")
	check(admin, "reboot", "dinonaktifkan")
	check(admin, "xyz", "tidak dikenal")
	// pelanggan
	check("62812111", "tagihan", "LUNAS")
	check("62812111", "menu", "Layanan otomatis")
	check("62812111", "status", "tidak tersambung") // sudah di-kick
	if got := app.handleBot("62812111", "ppp"); got != "" {
		t.Fatalf("pelanggan bisa perintah admin: %q", got)
	}
	if got := app.handleBot("6281999", "status"); got != "" {
		t.Fatalf("nomor asing dibalas: %q", got)
	}
	// reboot dengan konfirmasi
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000", Reboot: true})
	check(admin, "reboot", "Balas *reboot ya*")
	check(admin, "reboot ya", "Perintah reboot dikirim")
	check(admin, "reboot ya", "Balas *reboot ya*") // konfirmasi tidak bisa dipakai ulang
}

// Pelanggan membayar di muka beberapa bulan.
func TestPrepayment(t *testing.T) {
	fake := newFake() // jam router 2026-12-18
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}}
	cl, base, csrf, done := setupApp(t, fake)
	defer done()
	post := func(p string, v url.Values) string {
		v.Set("csrf", csrf)
		resp, _ := cl.PostForm(base+p, v)
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	post("/r/1/billing/customer", url.Values{"secret": {"budi"}, "fee": {"100000"}, "due_day": {"10"}, "active": {"on"}})
	page := post("/r/1/billing/pay", url.Values{"secret": {"budi"}, "period": {"2026-12"}, "months": {"4"}, "amount": {"100000"}})
	if !strings.Contains(page, "Desember 2026 – Maret 2027 (4 bulan) sebesar Rp 400.000") {
		t.Fatalf("bayar 4 bulan:\n%s", page)
	}
	resp0, _ := cl.Get(base + "/r/1/billing?semua=1")
	b0, _ := io.ReadAll(resp0.Body)
	if !strings.Contains(string(b0), "s/d Mar 2027") {
		t.Fatal("tanda lunas di muka tidak tampil")
	}
	// bulan yang sudah lunas dilewati
	page = post("/r/1/billing/pay", url.Values{"secret": {"budi"}, "period": {"2027-02"}, "months": {"3"}, "amount": {"100000"}})
	if !strings.Contains(page, "April 2027 (1 bulan)") || !strings.Contains(page, "Dilewati karena sudah lunas: 2027-02, 2027-03") {
		t.Fatalf("lewati bulan lunas:\n%s", page)
	}
	resp, _ := cl.Get(base + "/r/1/billing?pay=budi")
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), `name="period" value="2027-05"`) {
		t.Fatal("periode awal form bukan bulan pertama yang belum lunas")
	}
}

func TestBotPrepay(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "budi", Fee: 100000, DueDay: 10, Active: true})
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000"})
	app, _ := New(st)
	app.SetMessenger(&fakeWA{})
	steps := [][2]string{
		{"bayar budi", "Desember 2026 sebesar Rp 100.000"},
		{"bayar budi", "sudah tercatat lunas"},
		{"bayar budi 3bln", "Januari 2027 – Maret 2027 sebesar Rp 300.000"},
		{"bayar budi 2 bulan 90000", "April 2027 – Mei 2027 sebesar Rp 180.000"},
	}
	for _, s := range steps {
		if got := app.handleBot("62899000", s[0]); !strings.Contains(got, s[1]) {
			t.Fatalf("%q -> %q", s[0], got)
		}
	}
}

// Pelanggan menunda bulan ini, lalu bayar dobel bulan depan.
func TestDeferPayment(t *testing.T) {
	fake := newFake() // jam router 2026-12-18
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	cu := &store.Customer{RouterID: 1, Secret: "budi", Fee: 100000, DueDay: 10, Phone: "0812111", Active: true}
	st.SaveCustomer(cu)
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000", Customers: true})
	app, _ := New(st)
	app.SetMessenger(&fakeWA{})
	check := func(from, msg, want string) {
		t.Helper()
		if got := app.handleBot(from, msg); !strings.Contains(got, want) {
			t.Fatalf("%q -> %q, mau %q", msg, got, want)
		}
	}
	check("62899000", "tunda budi", "Januari 2027 ditagih Rp 200.000")
	check("62812111", "tagihan", "*ditunda*")
	check("62899000", "tagihan", "Ditunda ke bulan depan: budi")
	// bulan ini ditunda: tidak lewat/isolir, tidak diingatkan
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	paid, def := st.PaidPeriods(1)["budi"], st.Deferrals(1)["budi"]
	if s, _ := billStatus(cu, paid, def, now, 3); s != "ditunda" {
		t.Fatalf("status bulan ditunda: %s", s)
	}
	// bulan depan: tagihan dobel
	jan := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	if b := billFor(cu, paid, def, jan); b.Fee != 200000 {
		t.Fatalf("tagihan Januari: %v", b.Fee)
	}
	if s, _ := billStatus(cu, paid, def, jan.AddDate(0, 0, 10), 3); s != "lewat" {
		t.Fatalf("Januari belum bayar harus lewat: %s", s)
	}
	// bayar 2 bulan (Des + Jan) -> tunggakan hilang
	app.st.AddPayment(1, store.Payment{Secret: "budi", Period: "2026-12", Amount: 100000})
	app.st.AddPayment(1, store.Payment{Secret: "budi", Period: "2027-01", Amount: 100000})
	paid = st.PaidPeriods(1)["budi"]
	if b := billFor(cu, paid, def, jan); b.Fee != 100000 {
		t.Fatalf("tunggakan tidak hilang setelah dibayar: %v", b.Fee)
	}
	if s, _ := billStatus(cu, paid, def, jan, 3); s != "lunas" {
		t.Fatalf("status setelah bayar dobel: %s", s)
	}
}

func TestDeferWeb(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}}
	cl, base, csrf, done := setupApp(t, fake)
	defer done()
	post := func(p string, v url.Values) string {
		v.Set("csrf", csrf)
		resp, _ := cl.PostForm(base+p, v)
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	post("/r/1/billing/customer", url.Values{"secret": {"budi"}, "fee": {"100000"}, "due_day": {"10"}, "active": {"on"}})
	if p := post("/r/1/billing/defer", url.Values{"secret": {"budi"}}); !strings.Contains(p, "ditunda") {
		t.Fatalf("tunda: %s", p)
	}
	resp, _ := cl.Get(base + "/r/1/billing?semua=1")
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), ">Ditunda<") || !strings.Contains(string(b), "Batal tunda") {
		t.Fatal("status Ditunda tidak tampil")
	}
	post("/r/1/billing/defer", url.Values{"secret": {"budi"}, "undo": {"1"}})
	resp, _ = cl.Get(base + "/r/1/billing?semua=1")
	b, _ = io.ReadAll(resp.Body)
	if strings.Contains(string(b), ">Ditunda<") {
		t.Fatal("batal tunda tidak jalan")
	}
}

// Tunda maksimal 2 bulan; bulan ke-3 tidak bayar sampai lewat toleransi -> isolir; lunas semua -> dibuka.
func TestDeferLimitIsolate(t *testing.T) {
	fake := newFake() // jam router 2026-12-18
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "budi", Fee: 100000, DueDay: 10, Active: true})
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000"})
	st.AddDeferral(1, "budi", "2026-10", "")
	st.AddDeferral(1, "budi", "2026-11", "")
	app, _ := New(st)
	app.SetMessenger(&fakeWA{})
	if got := app.handleBot("62899000", "tunda budi"); !strings.Contains(got, "batas maksimal") || !strings.Contains(got, "Rp 300.000") {
		t.Fatalf("tunda ke-3 harus ditolak: %q", got)
	}
	rt, _ := st.Router(1)
	c, rel, err := app.pool.acquire(rt)
	if err != nil {
		t.Fatal(err)
	}
	iso, _, errs := app.checkBilling(rt, c) // 18 Des: jatuh tempo 10 + toleransi 3 lewat
	rel()
	if iso != 1 || len(errs) > 0 || fake.tables["/ppp/secret"][0]["profile"] != "isolir" {
		t.Fatalf("tidak diisolir: %d %v %v", iso, errs, fake.tables["/ppp/secret"][0])
	}
	cu := st.Customers(1)["budi"]
	c, rel, _ = app.pool.acquire(rt)
	res, _ := app.recordPayments(rt, c, cu, "2026-12", 1, 100000, "")
	if res.Restored {
		t.Fatal("dibuka padahal tunggakan Okt–Nov belum dibayar")
	}
	cu = st.Customers(1)["budi"]
	res, _ = app.recordPayments(rt, c, cu, "2026-10", 2, 100000, "")
	rel()
	if !res.Restored || fake.tables["/ppp/secret"][0]["profile"] != "10M" {
		t.Fatalf("isolir tidak dibuka setelah semua lunas: %+v %v", res, fake.tables["/ppp/secret"][0])
	}
}

// Tertunda lalu hanya bayar 1 bulan -> bulan berjalan otomatis tertunda lagi (selama dalam batas).
func TestPartialPayRollsOver(t *testing.T) {
	fake := newFake() // jam router 2026-12-18
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	cu := &store.Customer{RouterID: 1, Secret: "budi", Fee: 100000, DueDay: 10, Active: true}
	st.SaveCustomer(cu)
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000"})
	st.AddDeferral(1, "budi", "2026-11", "")
	app, _ := New(st)
	app.SetMessenger(&fakeWA{})
	got := app.handleBot("62899000", "bayar budi")
	if !strings.Contains(got, "November 2026 sebesar Rp 100.000") || !strings.Contains(got, "Desember 2026 otomatis ditunda lagi, ditagih Rp 200.000 di Januari 2027") {
		t.Fatalf("bayar sebagian: %q", got)
	}
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	if s, _ := billStatus(cu, st.PaidPeriods(1)["budi"], st.Deferrals(1)["budi"], now, 3); s != "ditunda" {
		t.Fatalf("Desember harus ditunda, dapat %s", s)
	}
	// di batas: Okt & Nov ditunda, bayar 1 -> Des masih boleh ditunda (tunggakan 2 = batas)
	st2, _ := store.Open(t.TempDir())
	st2.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	st2.SaveCustomer(&store.Customer{RouterID: 1, Secret: "budi", Fee: 100000, DueDay: 10, Active: true})
	st2.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000"})
	st2.AddDeferral(1, "budi", "2026-09", "")
	st2.AddDeferral(1, "budi", "2026-10", "")
	st2.AddDeferral(1, "budi", "2026-11", "")
	app2, _ := New(st2)
	app2.SetMessenger(&fakeWA{})
	got = app2.handleBot("62899000", "bayar budi") // bayar Sep; sisa Okt+Nov = 2 -> Des tidak boleh ditunda lagi
	if strings.Contains(got, "otomatis ditunda") {
		t.Fatalf("melewati batas tunda: %q", got)
	}
}

func TestNextBill(t *testing.T) {
	cu := &store.Customer{Secret: "x", Fee: 50000, DueDay: 10}
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local)
	p, a, d := nextBill(cu, map[string]bool{"2026-12": true}, nil, now) // lunas -> Januari
	if p != "2027-01" || a != 50000 || d.Format("02/01") != "10/01" {
		t.Fatalf("lunas: %s %v %v", p, a, d)
	}
	p, a, _ = nextBill(cu, nil, map[string]bool{"2026-12": true}, now) // ditunda -> Januari dobel
	if p != "2027-01" || a != 100000 {
		t.Fatalf("ditunda: %s %v", p, a)
	}
	p, a, _ = nextBill(cu, nil, nil, now) // belum bayar -> bulan ini
	if p != "2026-12" || a != 50000 {
		t.Fatalf("belum: %s %v", p, a)
	}
	p, _, _ = nextBill(cu, map[string]bool{"2026-12": true, "2027-01": true, "2027-02": true}, nil, now) // bayar di muka
	if p != "2027-03" {
		t.Fatalf("di muka: %s", p)
	}
}

func TestArrearsFromStart(t *testing.T) {
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local)
	cu := &store.Customer{Secret: "x", Fee: 50000, DueDay: 10, Start: "2026-10"}
	m, a := arrears(cu, nil, nil, now)
	if len(m) != 2 || a != 100000 {
		t.Fatalf("tunggakan lama: %v %v", m, a)
	}
	p, amt, _ := nextBill(cu, nil, nil, now)
	if p != "2026-12" || amt != 150000 {
		t.Fatalf("tagihan: %s %v", p, amt)
	}
	m, _ = arrears(cu, map[string]bool{"2026-10": true}, map[string]bool{"2026-11": true}, now)
	if len(m) != 1 || m[0] != "2026-11" {
		t.Fatalf("campur tunda: %v", m)
	}
	if m, _ := arrears(&store.Customer{Fee: 1}, nil, nil, now); len(m) != 0 {
		t.Fatal("tanpa Start tidak boleh ada tunggakan lama")
	}
}

func TestBotInboxReasons(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	app, _ := New(st)
	app.handleBot("628111", "menu")
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0812-222"})
	app.handleBot("lid:999", "menu")
	app.handleBot("628111", "menu")
	if r := app.handleBot("62812222", "menu"); r == "" {
		t.Fatal("admin harus dibalas")
	}
	in := app.botInboxList()
	want := []string{"dibalas", "diabaikan: bukan nomor admin", "diabaikan: nomor pengirim tersembunyi", "diabaikan: bot belum diaktifkan"}
	for i, w := range want {
		if !strings.HasPrefix(in[i].Result, w) {
			t.Fatalf("%d: %q", i, in[i].Result)
		}
	}
}

func TestCustStatusSingleSource(t *testing.T) {
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.Local)
	cu := &store.Customer{Secret: "x", Fee: 50000, DueDay: 25, Active: true, Start: "2026-11"}
	paidDec := map[string]bool{"2026-11": true, "2026-12": true}
	if cs := custStatus(cu, paidDec, nil, 30000, now, 3); cs.Status != "kurang" || cs.Short != 20000 || cs.Owed != 20000 {
		t.Fatalf("kurang: %+v", cs)
	}
	if cs := custStatus(cu, map[string]bool{"2026-12": true}, nil, 50000, now, 3); cs.Status != "tunggakan" || cs.Owed != 50000 {
		t.Fatalf("tunggakan: %+v", cs)
	}
	if cs := custStatus(cu, paidDec, nil, 50000, now, 3); cs.Status != "lunas" || cs.Owed != 0 || cs.unpaid() {
		t.Fatalf("lunas: %+v", cs)
	}
	if cs := custStatus(cu, map[string]bool{"2026-11": true}, nil, 0, now, 3); cs.Status != "belum" || cs.Owed != 50000 {
		t.Fatalf("belum: %+v", cs)
	}
	off := *cu
	off.Active = false
	if cs := custStatus(&off, nil, nil, 0, now, 3); cs.Status != "nonaktif" || cs.unpaid() {
		t.Fatalf("nonaktif: %+v", cs)
	}
	if statusLabel("kurang") != "Kurang bayar" || statusLabel("zzz") != "zzz" {
		t.Fatal("label")
	}
}

func TestBotPPPCommands(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/profile"] = []map[string]any{{".id": "*p1", "name": "10M", "rate-limit": "10M/10M"}, {".id": "*p2", "name": "20M"}, {".id": "*p3", "name": "isolir"}}
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M", "password": "lama"}}
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*a", "name": "budi"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000"})
	app, _ := New(st)
	app.SetMessenger(&fakeWA{})
	admin := "62899000"
	check := func(msg, want string) {
		t.Helper()
		if got := app.handleBot(admin, msg); !strings.Contains(got, want) {
			t.Fatalf("%q -> %q, mau berisi %q", msg, got, want)
		}
	}
	sec := func(name string) map[string]any {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for _, x := range fake.tables["/ppp/secret"] {
			if x["name"] == name {
				return x
			}
		}
		return nil
	}
	check("menu", "*tambah <user>")
	check("paket", "10M — 10M/10M (1 pelanggan)")
	check("tambah andi Rahasia1 20M 150.000 08123", "Secret PPPoE *andi* dibuat")
	if s := sec("andi"); s == nil || s["password"] != "Rahasia1" || s["profile"] != "20M" {
		t.Fatalf("secret andi: %v", s)
	}
	if cu := st.Customers(1)["andi"]; cu == nil || cu.Fee != 150000 || cu.Phone != "08123" {
		t.Fatalf("tagihan andi: %+v", cu)
	}
	check("tambah andi x 20M", "sudah ada")
	check("paket budi 99M", "tidak ada")
	check("paket budi 20M", "10M → *20M*")
	if sec("budi")["profile"] != "20M" {
		t.Fatal("paket tidak berubah")
	}
	check("password budi BaruSekali", "diganti")
	if sec("budi")["password"] != "BaruSekali" {
		t.Fatal("password tidak berubah (huruf besar harus dipertahankan)")
	}
	check("nonaktif budi", "dinonaktifkan")
	if sec("budi")["disabled"] != "yes" && sec("budi")["disabled"] != "true" {
		t.Fatalf("disabled: %v", sec("budi"))
	}
	check("aktifkan budi", "diaktifkan")
	check("isolir budi", "belum terdaftar di Tagihan")
	check("isolir andi", "diisolir")
	check("paket andi 10M", "aktif saat isolir dibuka")
	check("buka andi", "dibuka")
	if sec("andi")["profile"] != "10M" {
		t.Fatalf("setelah buka isolir paket harus 10M: %v", sec("andi"))
	}
	check("hapus andi", "Balas *hapus andi ya*")
	if sec("andi") == nil {
		t.Fatal("terhapus tanpa konfirmasi")
	}
	check("hapus andi ya", "dihapus")
	if sec("andi") != nil || st.Customers(1)["andi"].Active {
		t.Fatal("hapus gagal / tagihan masih aktif")
	}
	check("hapus budi ya", "Balas *hapus budi ya*") // konfirmasi tanpa permintaan sebelumnya tidak berlaku
	check("kuota", "Belum ada data")
}

func TestPPPTest(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi", "profile": "10M"}, {".id": "*2", "name": "siti", "profile": "10M", "disabled": "true", "last-logged-out": "dec/25/2026 21:00:00"}}
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*a", "name": "budi", "address": "10.0.0.2", "uptime": "1h", "caller-id": "AA:BB"}}
	fake.tables["/queue/simple"] = []map[string]any{{".id": "*q", "name": "<pppoe-budi>", "max-limit": "5M/10M"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true})
	st.SaveBotConfig(store.BotConfig{Enabled: true, Admins: "0899000"})
	app, _ := New(st)
	app.SetMessenger(&fakeWA{})
	rt, _ := st.Router(1)
	c, release, _ := app.pool.acquire(rt)
	r := app.runPPPTest(rt, c, "budi", 2)
	off := app.runPPPTest(rt, c, "siti", 2)
	none := app.runPPPTest(rt, c, "zz", 2)
	release()
	if !r.Online || r.Loss != 50 || r.Level != "bad" || r.Limit != "5M/10M" || r.AvgMs != 3 || r.TxBps != 2000 {
		t.Fatalf("budi: %+v", r)
	}
	if off.Online || off.Level != "bad" || !strings.Contains(strings.Join(off.Hints, " "), "nonaktif") {
		t.Fatalf("siti: %+v", off)
	}
	if none.Found {
		t.Fatal("zz harus tidak ditemukan")
	}
	if got := app.handleBot("62899000", "tes budi"); !strings.Contains(got, "hilang 50%") || !strings.Contains(got, "↓ 2 Kbps") {
		t.Fatalf("bot: %q", got)
	}
}
