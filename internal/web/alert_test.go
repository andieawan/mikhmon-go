package web

import (
	"errors"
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

func TestParseUptime(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"1d22h10m50s":  46*time.Hour + 10*time.Minute + 50*time.Second,
		"2w1d03:04:05": 15*24*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second,
		"00:05:00":     5 * time.Minute,
		"45s":          45 * time.Second,
	} {
		if got := parseUptime(in); got != want {
			t.Errorf("%s = %v, mau %v", in, got, want)
		}
	}
}

func TestMonitorStep(t *testing.T) {
	cfg := store.AlertConfig{RouterDown: true, DownAfter: 3, Reboot: true, PPPoE: true, PPPoEAfter: 5, MassCount: 3, NotifyCust: true, Resource: true, CPUMax: 90, MemMin: 10}
	m := &monState{}
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	ppp := func(n ...string) map[string]bool {
		out := map[string]bool{}
		for _, x := range n {
			out[x] = true
		}
		return out
	}
	kinds := func(ms []alertMsg) string {
		var k []string
		for _, x := range ms {
			k = append(k, x.Kind)
		}
		return strings.Join(k, ",")
	}
	ob := observation{Uptime: time.Hour, CPU: 5, MemFreePct: 50, PPP: ppp("a", "b", "c", "d"), Ifaces: map[string]bool{"ether1": true}}
	if got := m.step(t0, "rz", cfg, ob, false); len(got) != 0 {
		t.Fatalf("awal: %v", kinds(got))
	}
	// a putus 4 menit: belum dilaporkan; 5 menit: dilaporkan
	ob.PPP = ppp("b", "c", "d")
	m.step(t0.Add(time.Minute), "rz", cfg, ob, false)
	if got := m.step(t0.Add(5*time.Minute), "rz", cfg, ob, false); len(got) != 0 {
		t.Fatalf("terlalu cepat: %v", kinds(got))
	}
	got := m.step(t0.Add(6*time.Minute), "rz", cfg, ob, false)
	if kinds(got) != "ppp_down" || !strings.Contains(got[0].Text, "a (sejak 10:01)") {
		t.Fatalf("ppp_down: %+v", got)
	}
	// b,c,d putus bersamaan -> gangguan massal + kabari pelanggan
	ob.PPP = ppp("a")
	m.step(t0.Add(7*time.Minute), "rz", cfg, ob, false)
	got = m.step(t0.Add(12*time.Minute), "rz", cfg, ob, false)
	if kinds(got) != "mass_down" {
		t.Fatalf("massal: %v", kinds(got))
	}
	for _, x := range got {
		if x.Kind == "mass_down" && (len(x.CustDown) != 3 || !strings.Contains(x.Text, "3 pelanggan")) {
			t.Fatalf("massal: %+v", x)
		}
	}
	// pulih -> pesan admin + pelanggan
	ob.PPP = ppp("a", "b", "c", "d")
	got = m.step(t0.Add(20*time.Minute), "rz", cfg, ob, false)
	if kinds(got) != "ppp_up" || len(got[0].CustUp) != 3 || !strings.Contains(got[0].Text, "putus 13 menit") {
		t.Fatalf("pulih: %+v", got)
	}
	// router tidak terjangkau 3 menit -> laporan sekali, lalu online
	bad := observation{Err: errors.New("i/o timeout")}
	m.step(t0.Add(21*time.Minute), "rz", cfg, bad, false)
	if got := m.step(t0.Add(23*time.Minute), "rz", cfg, bad, false); len(got) != 0 {
		t.Fatalf("down terlalu cepat")
	}
	if got := m.step(t0.Add(24*time.Minute), "rz", cfg, bad, false); kinds(got) != "router_down" || !got[0].Critical {
		t.Fatalf("down: %+v", got)
	}
	if got := m.step(t0.Add(25*time.Minute), "rz", cfg, bad, false); len(got) != 0 {
		t.Fatal("down dobel")
	}
	ob.Uptime = 2 * time.Minute // sekalian restart
	got = m.step(t0.Add(30*time.Minute), "rz", cfg, ob, false)
	if kinds(got) != "router_up,reboot" || !strings.Contains(got[0].Text, "9 menit") {
		t.Fatalf("up: %+v", got)
	}
	// interface down 2x berturut-turut, CPU tinggi 3x
	ob.Ifaces, ob.CPU = map[string]bool{"ether1": false}, 97
	ob.Uptime = 3 * time.Minute
	m.step(t0.Add(31*time.Minute), "rz", cfg, ob, false)
	ob.Uptime = 4 * time.Minute
	got = m.step(t0.Add(32*time.Minute), "rz", cfg, ob, false)
	ob.Uptime = 5 * time.Minute
	got = append(got, m.step(t0.Add(33*time.Minute), "rz", cfg, ob, false)...)
	if kinds(got) != "iface_down,cpu" {
		t.Fatalf("iface/cpu: %v", kinds(got))
	}
	ob.Ifaces = map[string]bool{"ether1": true}
	ob.Uptime = 6 * time.Minute
	if got := m.step(t0.Add(34*time.Minute), "rz", cfg, ob, false); kinds(got) != "iface_up" {
		t.Fatalf("iface_up: %v", kinds(got))
	}
}

func TestInQuiet(t *testing.T) {
	if !inQuiet(23, 22, 6) || !inQuiet(3, 22, 6) || inQuiet(12, 22, 6) || inQuiet(5, 0, 0) || !inQuiet(13, 12, 14) {
		t.Fatal("jam tenang salah")
	}
}

// Halaman, simpan, pesan uji, dan satu putaran pemantauan dengan router tiruan.
func TestAlertsPageAndCheck(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*a", "name": "budi"}}
	fake.tables["/interface"] = []map[string]any{{".id": "*1", "name": "ether1", "running": "true"}}
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	st.SaveCustomer(&store.Customer{RouterID: 1, Secret: "budi", Fee: 1, DueDay: 1, Phone: "0812111", Active: true})
	app, _ := New(st)
	fw := &fakeWA{}
	app.SetMessenger(fw)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, _ := cl.Get(ts.URL + "/r/1/alerts")
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), "Notifikasi Gangguan") || !strings.Contains(string(b), `value="ether1"`) {
		t.Fatalf("halaman: %d\n%s", resp.StatusCode, b)
	}
	csrf := csrfRe.FindStringSubmatch(string(b))[1]
	cl.PostForm(ts.URL+"/r/1/alerts", url.Values{"csrf": {csrf}, "test": {"1"}, "phones": {"0899 1234"}})
	if len(fw.sent) != 1 || !strings.HasPrefix(fw.sent[0], "628991234: ✅ Uji notifikasi") {
		t.Fatalf("uji: %v", fw.sent)
	}
	cl.PostForm(ts.URL+"/r/1/alerts", url.Values{"csrf": {csrf}, "enabled": {"on"}, "phones": {"0899 1234"}, "pppoe": {"on"}, "pppoe_after": {"1"},
		"only_cust": {"on"}, "mass_count": {"3"}, "ifaces": {"ether1"}, "quiet_from": {"0"}, "quiet_to": {"0"}})
	cfg := st.AlertConfig(1)
	if !cfg.Enabled || cfg.Ifaces != "ether1" || cfg.PPPoEAfter != 1 || cfg.RouterDown {
		t.Fatalf("config: %+v", cfg)
	}
	rt, _ := st.Router(1)
	now := time.Now()
	app.checkAlerts(rt, now)
	fake.mu.Lock()
	fake.tables["/ppp/active"] = nil
	fake.mu.Unlock()
	app.checkAlerts(rt, now.Add(time.Minute))
	app.checkAlerts(rt, now.Add(2*time.Minute))
	all := strings.Join(fw.sent, "|")
	if !strings.Contains(all, "PPPoE terputus* di rz: budi") {
		t.Fatalf("notifikasi PPPoE tidak terkirim: %v", fw.sent)
	}
	resp, _ = cl.Get(ts.URL + "/r/1/alerts")
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "PPPoE putus") {
		t.Fatal("riwayat tidak tampil")
	}
}

func TestIncidentsRecorded(t *testing.T) {
	st, _ := store.Open(t.TempDir())
	app, _ := New(st)
	rt := &store.Router{ID: 1, Session: "rz"}
	m := &monState{}
	cfg := store.AlertConfig{Enabled: true, DownAfter: 2, PPPoE: true, PPPoEAfter: 1, MassCount: 2}
	t0 := time.Date(2026, 12, 22, 2, 20, 0, 0, time.Local)
	up := observation{Uptime: time.Hour, PPP: map[string]bool{"a": true, "b": true, "c": true}}
	m.step(t0, "rz", cfg, up, false)
	app.saveIncidents(rt, m)
	down := observation{Err: errors.New("dial tcp 1.2.3.4:9950: connect: connection refused")}
	for i := 1; i <= 4; i++ {
		m.step(t0.Add(time.Duration(i)*time.Minute), "rz", cfg, down, false)
		app.saveIncidents(rt, m)
	}
	m.step(t0.Add(6*time.Minute), "rz", cfg, observation{Uptime: time.Hour + 6*time.Minute, PPP: map[string]bool{"a": true}}, false)
	app.saveIncidents(rt, m)
	m.step(t0.Add(8*time.Minute), "rz", cfg, observation{Uptime: time.Hour + 8*time.Minute, PPP: map[string]bool{"a": true}}, false)
	app.saveIncidents(rt, m)
	m.step(t0.Add(10*time.Minute), "rz", cfg, observation{Uptime: time.Minute, PPP: map[string]bool{"a": true, "b": true, "c": true}}, false)
	app.saveIncidents(rt, m)
	got := map[string]store.Incident{}
	for _, in := range st.Incidents(1, "2026-12-01 00:00:00", "2027-01-01 00:00:00") {
		got[in.Kind+":"+in.Target] = in
	}
	r := got["router:rz"]
	if r.Started != "2026-12-22 02:21:00" || r.Ended != "2026-12-22 02:26:00" || !strings.Contains(r.Cause, "tunnel") {
		t.Fatalf("router: %+v", r)
	}
	if b := got["ppp:b"]; b.Ended != "2026-12-22 02:30:00" {
		t.Fatalf("ppp b: %+v (%v)", b, got)
	}
	var mass store.Incident
	for k, v := range got {
		if strings.HasPrefix(k, "mass:") {
			mass = v
		}
	}
	if mass.Ended != "2026-12-22 02:30:00" {
		t.Fatalf("mass: %+v", mass)
	}
	var reboot bool
	for k := range got {
		reboot = reboot || strings.HasPrefix(k, "reboot:")
	}
	if !reboot {
		t.Fatalf("restart tidak tercatat: %v", got)
	}
}
