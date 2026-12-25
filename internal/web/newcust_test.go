package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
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
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", HotspotName: "RZ.NET", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	app, _ := New(st)
	fw := &fakeWA{}
	app.SetMessenger(fw)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	get := func(p string) string {
		resp, err := cl.Get(ts.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, b)
		}
		return string(b)
	}
	page := get("/r/1/billing/new")
	if !strings.Contains(page, "<option >10M</option>") && !strings.Contains(page, "<option>10M</option>") {
		t.Fatalf("profile tidak tampil")
	}
	csrf := csrfRe.FindStringSubmatch(page)[1]
	form := url.Values{"csrf": {csrf}, "name": {"andi"}, "password": {"rahasia1"}, "profile": {"10M"}, "service": {"pppoe"},
		"note": {"Pak Andi"}, "phone": {"0812 3456 789"}, "fee": {"150000"}, "due_day": {"5"}, "start": {"2026-12"}, "paid": {"1"}, "sendwa": {"1"}}
	cl.PostForm(ts.URL+"/r/1/billing/new", form)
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
	// duplikat ditolak
	resp, _ := cl.PostForm(ts.URL+"/r/1/billing/new", form)
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "sudah ada") {
		t.Fatal("duplikat harus ditolak")
	}
	// broadcast: cek penerima lalu kirim
	resp, _ = cl.PostForm(ts.URL+"/r/1/billing/broadcast", url.Values{"csrf": {csrf}, "target": {"all"}, "text": {"Halo {nama}, tagihan {tagihan}"}, "preview": {"1"}})
	var pv struct {
		Count  int
		Sample string
	}
	json.NewDecoder(resp.Body).Decode(&pv)
	if pv.Count != 1 || !strings.Contains(pv.Sample, "Halo Pak Andi") {
		t.Fatalf("preview: %+v", pv)
	}
	cl.PostForm(ts.URL+"/r/1/billing/broadcast", url.Values{"csrf": {csrf}, "target": {"all"}, "text": {"Gangguan, {nama}"}})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r := app.bcastGet(1); !r.Running && r.Sent == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fw.mu.Lock()
	all := strings.Join(fw.sent, "\n")
	fw.mu.Unlock()
	if !strings.Contains(all, "Gangguan, Pak Andi") || !strings.Contains(all, "rahasia1") {
		t.Fatalf("WA terkirim: %s", all)
	}
	// halaman lain tetap terbuka
	get("/r/1/usage")
	if !strings.Contains(get("/backup"), "Buat backup sekarang") {
		t.Fatal("halaman backup")
	}
	cl.PostForm(ts.URL+"/backup/now", url.Values{"csrf": {csrf}})
	if len(st.Backups()) != 1 {
		t.Fatal("backup tidak dibuat")
	}
}
