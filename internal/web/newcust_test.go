package web

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"mikhmon-go/internal/store"
)

func TestNewCustomerBroadcastBackupPages(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/profile"] = []map[string]any{{".id": "*1", "name": "10M"}, {".id": "*2", "name": "isolir"}}
	fake.tables["/ppp/secret"] = []map[string]any{}
	st, app, _ := newRouterEnv(t, fake, func(r *store.Router) { r.HotspotName = "RZ.NET" })
	fw := &fakeWA{}
	app.SetMessenger(fw)
	w := newWebClient(t, st, app)
	page := w.get("/r/1/billing/new")
	if !strings.Contains(page, "<option >10M</option>") && !strings.Contains(page, "<option>10M</option>") {
		t.Fatalf("profile tidak tampil")
	}
	form := func() url.Values {
		return url.Values{"name": {"andi"}, "password": {"rahasia1"}, "profile": {"10M"}, "service": {"pppoe"},
			"note": {"Pak Andi"}, "phone": {"0812 3456 789"}, "fee": {"150000"}, "due_day": {"5"}, "start": {"2026-12"}, "paid": {"1"}, "sendwa": {"1"}}
	}
	w.post("/r/1/billing/new", form())
	if len(fake.tables["/ppp/secret"]) != 1 || fake.tables["/ppp/secret"][0]["profile"] != "10M" || fake.tables["/ppp/secret"][0]["comment"] != "Pak Andi" {
		t.Fatalf("secret: %+v", fake.tables["/ppp/secret"])
	}
	cu := st.Customers(1)["andi"]
	if cu == nil || cu.Fee != 150000 || cu.DueDay != 5 || cu.Kind != "ppp" {
		t.Fatalf("customer: %+v", cu)
	}
	if !st.PaidPeriods(1)["andi"]["2026-12"] {
		t.Fatal("pembayaran pertama tidak tercatat")
	}
	if !strings.Contains(w.post("/r/1/billing/new", form()), "sudah ada") {
		t.Fatal("duplikat harus ditolak")
	}
	// broadcast: cek penerima lalu kirim
	var pv struct {
		Count  int
		Sample string
	}
	json.Unmarshal([]byte(w.post("/r/1/billing/broadcast", url.Values{"target": {"all"}, "text": {"Halo {nama}, tagihan {tagihan}"}, "preview": {"1"}})), &pv)
	if pv.Count != 1 || !strings.Contains(pv.Sample, "Halo Pak Andi") {
		t.Fatalf("preview: %+v", pv)
	}
	w.post("/r/1/billing/broadcast", url.Values{"target": {"all"}, "text": {"Gangguan, {nama}"}})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if r := app.bcastGet(1); !r.Running && r.Sent == 1 {
			break
		}
	}
	fw.mu.Lock()
	all := strings.Join(fw.sent, "\n")
	fw.mu.Unlock()
	if !strings.Contains(all, "Gangguan, Pak Andi") || !strings.Contains(all, "rahasia1") {
		t.Fatalf("WA terkirim: %s", all)
	}
	// halaman lain tetap terbuka
	w.get("/r/1/usage")
	if !strings.Contains(w.get("/backup"), "Buat backup sekarang") {
		t.Fatal("halaman backup")
	}
	w.post("/backup/now", url.Values{})
	if len(st.Backups()) != 1 {
		t.Fatal("backup tidak dibuat")
	}
}
