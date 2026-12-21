package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
	"mikhmon-go/internal/wa"
)

// monState dibaca halaman/bot bersamaan dengan worker (jalankan dengan -race).
func TestMonStateConcurrent(t *testing.T) {
	m := &monState{}
	cfg := store.AlertConfig{PPPoE: true, PPPoEAfter: 1, MassCount: 50}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		t0 := time.Now()
		for i := 0; i < 300; i++ {
			ppp := map[string]bool{"a": true}
			if i%2 == 0 {
				ppp["b"] = true
			}
			m.step(t0.Add(time.Duration(i)*time.Minute), "x", cfg, observation{Uptime: time.Hour, PPP: ppp}, false)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 300; i++ {
			m.snapshot()
		}
	}()
	wg.Wait()
}

// Jam tenang: putus PPPoE tidak hilang, dilaporkan setelah jam tenang selesai.
func TestQuietDefers(t *testing.T) {
	m := &monState{}
	cfg := store.AlertConfig{PPPoE: true, PPPoEAfter: 1, MassCount: 5, Resource: true, CPUMax: 90}
	t0 := time.Date(2026, 12, 21, 23, 0, 0, 0, time.UTC)
	m.step(t0, "x", cfg, observation{PPP: map[string]bool{"a": true}}, true)
	m.step(t0.Add(time.Minute), "x", cfg, observation{PPP: map[string]bool{}}, true)
	if got := m.step(t0.Add(5*time.Minute), "x", cfg, observation{PPP: map[string]bool{}}, true); len(got) != 0 {
		t.Fatalf("terkirim di jam tenang: %+v", got)
	}
	got := m.step(t0.Add(7*time.Hour), "x", cfg, observation{PPP: map[string]bool{}}, false)
	if len(got) != 1 || got[0].Kind != "ppp_down" {
		t.Fatalf("tidak dilaporkan setelah jam tenang: %+v", got)
	}
}

type flakyWA struct {
	fakeWA
	fail bool
}

func (f *flakyWA) Connected() bool { return !f.fail }
func (f *flakyWA) Send(ctx context.Context, p, t string) error {
	if f.fail {
		return errors.New("putus")
	}
	return f.fakeWA.Send(ctx, p, t)
}

// Notifikasi yang gagal (WA putus) dicoba lagi pada putaran berikutnya.
func TestAlertRetryWhenWAOffline(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	st.SaveRouter(&store.Router{Session: "mati", Host: "127.0.0.1", Port: 1, ConnType: "api", Username: "a"})
	st.SaveAlertConfig(1, store.AlertConfig{Enabled: true, Phones: "0811", RouterDown: true, DownAfter: 1})
	app, _ := New(st)
	fw := &flakyWA{fail: true}
	app.SetMessenger(fw)
	rt, _ := st.Router(1)
	now := time.Now()
	app.checkAlerts(rt, now)
	app.checkAlerts(rt, now.Add(2*time.Minute)) // router_down: WA putus -> tertunda
	if len(fw.sent) != 0 {
		t.Fatal("tidak mungkin terkirim")
	}
	fw.fail = false
	app.checkAlerts(rt, now.Add(3*time.Minute))
	if len(fw.sent) != 1 || !strings.Contains(fw.sent[0], "tidak bisa dihubungi") || !strings.Contains(fw.sent[0], "tertunda") {
		t.Fatalf("notifikasi tertunda tidak dikirim ulang: %v", fw.sent)
	}
	app.checkAlerts(rt, now.Add(4*time.Minute))
	if len(fw.sent) != 1 {
		t.Fatalf("terkirim dobel: %v", fw.sent)
	}
	_ = wa.Status{}
}

func TestClientIPTrustedProxy(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "192.168.10.5:4000"
	req.Header.Set("X-Forwarded-For", "203.0.113.9, 192.168.10.5")
	if got := s.clientIP(req).String(); got != "192.168.10.5" {
		t.Fatalf("tanpa proxy tepercaya header harus diabaikan: %s", got)
	}
	s.SetTrustedProxies("192.168.10.5")
	if got := s.clientIP(req).String(); got != "203.0.113.9" {
		t.Fatalf("XFF: %s", got)
	}
	req.Header.Set("X-Real-IP", "198.51.100.7")
	if got := s.clientIP(req).String(); got != "198.51.100.7" {
		t.Fatalf("X-Real-IP: %s", got)
	}
	req.RemoteAddr = "10.9.9.9:1"
	if got := s.clientIP(req).String(); got != "10.9.9.9" {
		t.Fatalf("pemalsuan header dari non-proxy: %s", got)
	}
	if err := s.SetTrustedProxies("bukan-ip"); err == nil {
		t.Fatal("input salah diterima")
	}
}

func TestSetupOnlyFromLAN(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	app, _ := New(st)
	h := app.Handler()
	req := httptest.NewRequest("GET", "/setup", nil)
	req.RemoteAddr = "203.0.113.9:5555"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("setup dari internet: %d", rec.Code)
	}
	req.RemoteAddr = "192.168.1.20:5555"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("setup dari LAN: %d", rec.Code)
	}
}

func TestCSVSafeAndOnLoginWhitelist(t *testing.T) {
	if csvSafe("=HYPERLINK(1)") != "'=HYPERLINK(1)" || csvSafe("vc-123") != "vc-123" || csvSafe("") != "" {
		t.Fatal("csvSafe")
	}
	out := ros.OnLogin("p", ros.ProfileMeta{ExpMode: `rem"); /system reset-configuration; :put ("`, Price: "1000"})
	if strings.Contains(out, "reset-configuration") {
		t.Fatalf("ExpMode tidak difilter: %s", out)
	}
}

func TestMonthSumCache(t *testing.T) {
	fake := newFake() // jam router: des 2026
	fake.tables["/system/script"] = []map[string]any{
		{".id": "*1", "name": "nov/10/2026-|-10:00:00-|-u1-|-5000-|-1.1.1.1-|-AA-|-1d-|-P-|-vc", "owner": "nov2026", "comment": "mikhmon", "source": "nov/10/2026"},
		{".id": "*2", "name": "dec/10/2026-|-10:00:00-|-u2-|-3000-|-1.1.1.1-|-AA-|-1d-|-P-|-vc", "owner": "dec2026", "comment": "mikhmon", "source": "dec/10/2026"},
	}
	cl, base, _, done := setupApp(t, fake)
	defer done()
	get := func() string {
		resp, _ := cl.Get(base + "/r/1/report")
		b := new(strings.Builder)
		buf := make([]byte, 1<<16)
		for {
			n, err := resp.Body.Read(buf)
			b.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return b.String()
	}
	p := get()
	for i := 0; i < 50 && !strings.Contains(p, "5000"); i++ { // total bulan lalu dihitung di latar belakang
		time.Sleep(50 * time.Millisecond)
		p = get()
	}
	if !strings.Contains(p, "5000") || !strings.Contains(p, "u2") {
		t.Fatalf("laporan: %s", p)
	}
	fake.mu.Lock()
	fake.tables["/system/script"] = fake.tables["/system/script"][1:] // data November hilang dari router
	fake.mu.Unlock()
	if p := get(); !strings.Contains(p, "5000") {
		t.Fatal("total bulan lalu tidak diambil dari cache")
	}
}

// RouterOS 7.25 menyimpan catatan on-login dengan owner "*sys" (owner=dec2026 diabaikan).
func TestSalesOwnerSys(t *testing.T) {
	fake := newFake() // jam router 2026-12-18
	fake.tables["/system/script"] = []map[string]any{
		{".id": "*1", "name": "dec/18/2026-|-10:12:43-|-a8yzv3-|-1000-|-1.1.1.1-|-AA-|-8h-|-Rp1000-|-vc-344", "owner": "*sys", "comment": "mikhmon", "source": "dec/18/2026"},
		{".id": "*2", "name": "nov/18/2026-|-10:12:43-|-lama-|-5000-|-1.1.1.1-|-AA-|-8h-|-Rp1000-|-vc", "owner": "*sys", "comment": "mikhmon", "source": "nov/18/2026"},
		{".id": "*3", "name": "dec/02/2026-|-09:00:00-|-u2-|-2000-|-1.1.1.1-|-AA-|-8h-|-Jual-|-vc", "owner": "dec2026", "comment": "mikhmon", "source": "dec/02/2026"},
	}
	cl, base, _, done := setupApp(t, fake)
	defer done()
	resp, _ := cl.Get(base + "/r/1/api/stats")
	b := new(strings.Builder)
	io.Copy(b, resp.Body)
	if !strings.Contains(b.String(), `"IncomeToday":1000`) || !strings.Contains(b.String(), `"IncomeMonth":3000`) {
		t.Fatalf("pendapatan: %s", b)
	}
	resp, _ = cl.Get(base + "/r/1/report")
	b.Reset()
	io.Copy(b, resp.Body)
	if !strings.Contains(b.String(), "a8yzv3") || strings.Contains(b.String(), ">lama<") {
		t.Fatalf("laporan tidak memuat catatan *sys")
	}
}
