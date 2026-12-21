package web

import (
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"mikhmon-go/internal/store"
)

func TestVoucherMonthlyAndLedger(t *testing.T) {
	fake := newFake() // jam router 2026-12-18
	fake.tables["/ip/hotspot/user"] = []map[string]any{
		{".id": "*U1", "name": "nayra", "profile": "tiga-hp", "comment": "up-"},
		{".id": "*U2", "name": "iqbal", "profile": "dua-hp", "comment": "vc-"},
	}
	fake.tables["/ip/hotspot/active"] = []map[string]any{{".id": "*A1", "user": "nayra", "address": "10.5.0.2", "uptime": "1h"}}
	cl, base, csrf, done := setupApp(t, fake)
	defer done()
	post := func(p string, v url.Values) string {
		v.Set("csrf", csrf)
		resp, _ := cl.PostForm(base+p, v)
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	get := func(p string) string {
		resp, _ := cl.Get(base + p)
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	// user yang tidak ada ditolak
	if p := post("/r/1/billing/customer", url.Values{"kind": {"hotspot"}, "secret": {"salah"}, "fee": {"50000"}, "active": {"on"}}); !strings.Contains(p, "tidak ada di router") {
		t.Fatal("user hotspot fiktif diterima")
	}
	post("/r/1/billing/customer", url.Values{"kind": {"hotspot"}, "secret": {"nayra"}, "fee": {"75000"}, "due_day": {"5"}, "active": {"on"}, "start": {"2026-10"}})
	post("/r/1/billing/customer", url.Values{"kind": {"hotspot"}, "secret": {"iqbal"}, "fee": {"50000"}, "due_day": {"5"}, "active": {"on"}, "start": {"2026-11"}})
	p := get("/r/1/billing?semua=1")
	if !strings.Contains(p, "<b>nayra</b>") || !strings.Contains(p, "tiga-hp") || !strings.Contains(p, ">voucher<") || !strings.Contains(p, "<b>iqbal</b>") {
		t.Fatalf("akun voucher tidak tampil di tagihan:\n%s", p)
	}
	post("/r/1/billing/pay", url.Values{"secret": {"nayra"}, "period": {"2026-10"}, "months": {"1"}, "amount": {"75000"}, "note": {"tunai"}})
	// buku nayra: Okt lunas, Nov belum (tunggakan), Des berjalan
	p = get("/r/1/billing?history=nayra")
	for _, want := range []string{"Buku tagihan: nayra", "Oktober 2026", "November 2026", "Belum bayar", "Bulan berjalan", "Tunggakan <b", "Rp 75.000"} {
		if !strings.Contains(p, want) {
			t.Fatalf("buku: tidak ada %q\n%s", want, p)
		}
	}
	// pembukuan: uang masuk & tunggakan
	p = get("/r/1/billing/ledger")
	if !strings.Contains(p, "nayra") || !strings.Contains(p, "November 2026") || !strings.Contains(p, "iqbal") {
		t.Fatalf("pembukuan:\n%s", p)
	}
	if csv := get("/r/1/billing/ledger?csv=1"); !strings.Contains(csv, "nayra,2026-10,75000,tunai") {
		t.Fatalf("csv: %s", csv)
	}
	// pembayaran lama dicatat dengan tanggal aslinya -> tidak dianggap telat
	post("/r/1/billing/pay", url.Values{"secret": {"iqbal"}, "period": {"2026-11"}, "months": {"1"}, "amount": {"50000"}, "paid_on": {"2026-11-03"}})
	if p := get("/r/1/billing?history=iqbal"); !strings.Contains(p, "03/11/2026 12:00") || strings.Contains(p, "Lunas (terlambat)") {
		t.Fatalf("tanggal bayar lama:\n%s", p)
	}
	// akun voucher offline tetap tampil di tampilan bawaan (hanya online)
	if p := get("/r/1/billing"); !strings.Contains(p, "<b>iqbal</b>") || !strings.Contains(p, "hotspot/users/edit?name=iqbal") {
		t.Fatal("akun voucher offline tidak tampil / tombol User tidak ada")
	}
	if p := get("/r/1/billing?edit=iqbal"); !strings.Contains(p, "Hapus dari tagihan") || !strings.Contains(p, "Edit user hotspot") {
		t.Fatal("menu edit akun voucher tidak lengkap")
	}
	// ganti username voucher -> data tagihan ikut pindah
	post("/r/1/hotspot/users/edit", url.Values{"orig": {"iqbal"}, "id": {"*U2"}, "name": {"iqbal2"}, "password": {"x"}, "profile": {"dua-hp"}})
	if p := get("/r/1/billing?history=iqbal2"); !strings.Contains(p, "03/11/2026 12:00") {
		t.Fatalf("riwayat tidak ikut pindah saat user diganti nama:\n%s", p)
	}
	// isolir akun voucher = disable + putus sesi
	post("/r/1/billing/action", url.Values{"secret": {"nayra"}, "act": {"isolate"}})
	fake.mu.Lock()
	dis, act := fake.tables["/ip/hotspot/user"][0]["disabled"], len(fake.tables["/ip/hotspot/active"])
	fake.mu.Unlock()
	if dis != "yes" || act != 0 {
		t.Fatalf("isolir voucher: disabled=%v active=%d", dis, act)
	}
	post("/r/1/billing/action", url.Values{"secret": {"nayra"}, "act": {"restore"}})
	if fake.tables["/ip/hotspot/user"][0]["disabled"] != "no" {
		t.Fatal("buka isolir voucher gagal")
	}
}

func TestBillingIncomeSplit(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	srv := &Server{st: st}
	rt := &store.Router{ID: 1}
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "pp", Fee: 100000, Active: true})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "vv", Kind: "hotspot", Fee: 50000, Active: true})
	now := time.Now()
	st.AddPayment(1, store.Payment{Secret: "pp", Period: now.Format("2006-01"), Amount: 100000})
	st.AddPayment(1, store.Payment{Secret: "vv", Period: now.Format("2006-01"), Amount: 50000})
	old := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local).AddDate(0, 0, -1)
	st.AddPayment(1, store.Payment{Secret: "pp", Period: "2000-01", Amount: 999, PaidAt: old.UTC().Format("2006-01-02 15:04:05")})
	pt, pm, vt, vm := srv.billingIncome(rt, now)
	if pt != 100000 || pm != 100000 || vt != 50000 || vm != 50000 {
		t.Fatalf("pendapatan tagihan: %v %v %v %v", pt, pm, vt, vm)
	}
}
