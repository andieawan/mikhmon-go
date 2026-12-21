package web

import (
	"fmt"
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
