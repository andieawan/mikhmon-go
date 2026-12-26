package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"mikhmon-go/internal/store"
)

// MG_DEMO=1 go test ./internal/web -run TestDemo -timeout 0  → server demo di :8099 dengan router tiruan.
func TestDemo(t *testing.T) {
	if os.Getenv("MG_DEMO") == "" {
		t.Skip()
	}
	fake := newFake()
	for i := 0; i < 154; i++ { // contoh cetak massal (template kecil, 2 lembar F4)
		n := "k" + strconv.Itoa(23810+i*7)
		fake.tables["/ip/hotspot/user"] = append(fake.tables["/ip/hotspot/user"], map[string]any{".id": "*B" + strconv.Itoa(i), "name": n, "password": n, "profile": "Rp1000", "comment": "vc-777-12.23.26-"})
	}
	for i := 0; i < 12; i++ {
		fake.tables["/ip/hotspot/user"] = append(fake.tables["/ip/hotspot/user"], map[string]any{".id": "*U" + strconv.Itoa(i), "name": "ab" + strconv.Itoa(100+i), "password": "ab" + strconv.Itoa(100+i), "profile": "default", "comment": "vc-344-12.18.26-", "uptime": "1h2m", "bytes-in": "123456789", "bytes-out": "9876543"})
	}
	fake.tables["/ip/hotspot/user/profile"] = append(fake.tables["/ip/hotspot/user/profile"],
		map[string]any{".id": "*9", "name": "Rp1000", "on-login": `:put (",remc,1000,8h,1000,,Disable,");`},
		map[string]any{".id": "*8", "name": "Harian", "on-login": `:put (",remc,5000,1d,5000,,Disable,");`},
		map[string]any{".id": "*7", "name": "Mingguan", "on-login": `:put (",rem,20000,7d,25000,,Disable,");`})
	fake.tables["/ppp/profile"] = []map[string]any{{".id": "*P1", "name": "10M"}, {".id": "*P2", "name": "isolir"}}
	fake.tables["/ppp/secret"] = []map[string]any{
		{".id": "*S1", "name": "budi", "profile": "10M", "service": "pppoe", "disabled": "false", "comment": "Jl. Mawar 3"},
		{".id": "*S2", "name": "siti", "profile": "10M", "service": "pppoe", "disabled": "false"},
		{".id": "*S3", "name": "andi", "profile": "isolir", "service": "pppoe", "disabled": "false"},
		{".id": "*S4", "name": "warung-kopi", "profile": "10M", "service": "pppoe", "disabled": "false"}}
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*A1", "name": "budi"}, {".id": "*A2", "name": "siti"}}
	for d := 1; d <= 18; d++ {
		for k := 0; k < d%5+1; k++ {
			fake.tables["/system/script"] = append(fake.tables["/system/script"], map[string]any{".id": "*D" + strconv.Itoa(d*10+k),
				"name":  "dec/" + fmt.Sprintf("%02d", d) + "/2026-|-10:00:00-|-u" + strconv.Itoa(d*10+k) + "-|-" + []string{"1000", "5000", "25000"}[k%3] + "-|-1.1.1.1-|-AA-|-8h-|-" + []string{"Rp1000", "Harian", "Mingguan"}[k%3] + "-|-vc-1-x-",
				"owner": "dec2026", "source": "dec/" + fmt.Sprintf("%02d", d) + "/2026", "comment": "mikhmon"})
		}
	}
	for m, mon := range []string{"jul", "aug", "sep", "oct", "nov"} {
		for k := 0; k < 10+m*4; k++ {
			fake.tables["/system/script"] = append(fake.tables["/system/script"], map[string]any{".id": "*M" + mon + strconv.Itoa(k),
				"name": mon + "/05/2026-|-10:00:00-|-x-|-5000-|-1.1.1.1-|-AA-|-1d-|-Harian-|-vc-1-x-", "owner": mon + "2026", "source": mon + "/05/2026", "comment": "mikhmon"})
		}
	}
	rs := httptest.NewTLSServer(fake)
	ru, _ := url.Parse(rs.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	port, _ := strconv.Atoi(ru.Port())
	st.SaveRouter(&store.Router{Session: "rizky", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b",
		HotspotName: "RIZKY.NET", DNSName: "rizky.net", Currency: "Rp", Reload: 10, Iface: "ether1", InsecureTLS: true})
	src, _ := os.ReadFile("../../voucher-templates/mikhmon-kecil.html")
	st.SaveTemplate("mikhmon-kecil", string(src))
	st.SetSetting("voucher_tpl", "mikhmon-kecil")
	src2, _ := os.ReadFile("../../voucher-templates/mikhmon-kecil-qr.html")
	st.SaveTemplate("mikhmon-kecil-qr", string(src2))
	for _, n := range []string{"f4-kecil", "f4-kecil-qr"} {
		b, _ := os.ReadFile("../../voucher-templates/" + n + ".html")
		st.SaveTemplate(n, string(b))
	}
	st.SaveBillingConfig(1, store.BillingConfig{AutoIsolate: true, Grace: 3, Mode: "profile", IsolirProfile: "isolir", WATemplate: "Yth {nama}, tagihan {bulan} {tagihan}"})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "budi", Fee: 150000, DueDay: 10, Phone: "0812", Active: true})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "siti", Fee: 100000, DueDay: 20, Phone: "0813", Active: true})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "andi", Fee: 150000, DueDay: 5, Active: true, Isolated: true, OrigProfile: "10M"})
	st.AddPayment(1, store.Payment{Secret: "budi", Period: "2026-12", Amount: 150000})
	st.AddPayment(1, store.Payment{Secret: "budi", Period: "2026-11", Amount: 150000})
	for d := 1; d <= 20; d++ {
		for h := 0; h < 24; h++ {
			k := 1 + h%24
			if h >= 19 && h <= 22 {
				k *= 3
			}
			st.AddAppBytes(1, fmt.Sprintf("2026-12-%02d %02d", d, h), map[string]int64{"youtube": int64(k) * 900 << 20, "tiktok": int64(k) * 600 << 20, "meta": int64(k) * 250 << 20, "whatsapp": int64(k) * 60 << 20, "game": int64(k) * 120 << 20, "lainnya": int64(k) * 400 << 20})
		}
	}
	st.AddUsage(1, time.Now().Format("2006-01"), "", map[string][2]int64{"budi": {3 << 30, 48 << 30}, "siti": {1 << 30, 21 << 30}, "andi": {400 << 20, 9 << 30}})
	{
		d := time.Now().Format("2006-01-02")
		st.OpenIncident(store.Incident{RouterID: 1, Key: "router", Kind: "router", Target: "rizky", Started: d + " 02:26:00", Ended: d + " 02:30:00", Cause: classifyErr("connection refused"), Detail: "dial tcp 64.235.41.107:9950: connect: connection refused"})
		st.CloseIncident(1, "x", "")
		st.OpenIncident(store.Incident{RouterID: 1, Key: "mass:1", Kind: "mass", Target: "3 pelanggan: andi, budi, siti", Started: d + " 06:10:00", Ended: d + " 06:42:00", Cause: "Banyak pelanggan putus bersamaan — ODP/kabel distribusi, perangkat di jalur (switch/OLT), atau listrik area"})
		st.OpenIncident(store.Incident{RouterID: 1, Key: "ppp:siti", Kind: "ppp", Target: "siti", Started: d + " 08:01:00", Cause: "Pelanggan PPPoE terputus — perangkat pelanggan mati/listrik rumah, kabel/ODP, atau ONT bermasalah"})
	}
	st.AddPayment(1, store.Payment{Secret: "andi", Period: "2026-11", Amount: 150000})
	st.SaveQuickPrint(&store.QuickPrint{RouterID: 1, Name: "10 x Rp1000", Qty: 10, Profile: "Rp1000", Mode: "vc", Length: 5, Charset: "lower1", Engine: "api", QR: true})
	st.SaveQuickPrint(&store.QuickPrint{RouterID: 1, Name: "5 x Harian", Qty: 5, Profile: "Harian", Mode: "vc", Length: 6, Charset: "num", Engine: "api"})
	app, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := http.ListenAndServe("127.0.0.1:8099", app.Handler()); err != nil {
		t.Log(err)
	}
}
