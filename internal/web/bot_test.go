package web

import (
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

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
	if !strings.Contains(string(b0), "lunas s/d Maret 2027") {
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
