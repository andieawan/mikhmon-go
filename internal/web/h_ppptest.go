package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Tes koneksi pelanggan PPPoE dari router: status sesi, ping ke IP pelanggan, limit paket,
// dan trafik langsung (untuk dipantau saat pelanggan menjalankan speedtest).

type pppTest struct {
	Name, Profile, Limit, Comment         string
	Found, Online, Disabled, Isolated     bool
	Address, Uptime, CallerID, LastLogout string
	Sent, Received                        int
	Loss                                  int // persen
	Min, Avg, Max                         string
	AvgMs                                 float64
	RxBps, TxBps                          float64 // dari sisi router: rx = upload pelanggan, tx = download pelanggan
	Verdict, Level                        string  // Level: ok | warn | bad
	Hints                                 []string
	Iface                                 string
}

func rttMs(v string) float64 {
	if v == "" {
		return 0
	}
	if d, err := time.ParseDuration(v); err == nil {
		return float64(d) / float64(time.Millisecond)
	}
	return 0
}

func (s *Server) runPPPTest(rt *store.Router, c ros.Client, name string, pingCount int) pppTest {
	t := pppTest{Name: name, Iface: "<pppoe-" + name + ">"}
	sec, err := c.Print("/ppp/secret", map[string]string{"name": name}, "name", "profile", "disabled", "last-logged-out", "comment")
	if err != nil || len(sec) == 0 {
		t.Verdict, t.Level = "Secret PPPoE "+name+" tidak ditemukan.", "bad"
		return t
	}
	t.Found = true
	t.Profile, t.Comment, t.LastLogout = sec[0]["profile"], sec[0]["comment"], sec[0]["last-logged-out"]
	t.Disabled = sec[0]["disabled"] == "true"
	if cu := s.st.Customers(rt.ID)[name]; cu != nil {
		t.Isolated = cu.Isolated
	}
	if q, _ := c.Print("/queue/simple", map[string]string{"name": t.Iface}, "max-limit"); len(q) > 0 {
		t.Limit = q[0]["max-limit"]
	} else if p, _ := c.Print("/ppp/profile", map[string]string{"name": t.Profile}, "rate-limit"); len(p) > 0 {
		t.Limit = p[0]["rate-limit"]
	}
	act, _ := c.Print("/ppp/active", map[string]string{"name": name}, "address", "uptime", "caller-id")
	if len(act) == 0 {
		t.Verdict, t.Level = "Tidak tersambung", "bad"
		switch {
		case t.Disabled:
			t.Hints = append(t.Hints, "Secret dalam keadaan nonaktif (disabled) — aktifkan dulu.")
		case t.Isolated:
			t.Hints = append(t.Hints, "Pelanggan sedang diisolir.")
		}
		if t.LastLogout != "" {
			t.Hints = append(t.Hints, "Terakhir terputus: "+t.LastLogout+".")
		}
		t.Hints = append(t.Hints, "Kemungkinan: modem/router pelanggan mati atau listrik padam, kabel/ODP putus, atau username/password di modem salah.")
		return t
	}
	t.Online = true
	t.Address, t.Uptime, t.CallerID = act[0]["address"], act[0]["uptime"], act[0]["caller-id"]
	if pingCount > 0 && t.Address != "" {
		res, err := c.Exec("/ping", map[string]string{"address": t.Address, "count": strconv.Itoa(pingCount), "interval": "300ms"})
		if err == nil && len(res) > 0 {
			last := res[len(res)-1]
			t.Sent, _ = strconv.Atoi(last["sent"])
			t.Received, _ = strconv.Atoi(last["received"])
			t.Loss, _ = strconv.Atoi(strings.TrimSuffix(last["packet-loss"], "%"))
			t.Min, t.Avg, t.Max = last["min-rtt"], last["avg-rtt"], last["max-rtt"]
			t.AvgMs = rttMs(t.Avg)
		}
	}
	if m, err := c.Exec("/interface/monitor-traffic", map[string]string{"interface": t.Iface, "once": ""}); err == nil && len(m) > 0 {
		t.RxBps, _ = strconv.ParseFloat(m[0]["rx-bits-per-second"], 64)
		t.TxBps, _ = strconv.ParseFloat(m[0]["tx-bits-per-second"], 64)
	}
	switch {
	case t.Sent == 0:
		t.Verdict, t.Level = "Tersambung (ping tidak dijalankan)", "ok"
	case t.Received == 0:
		t.Verdict, t.Level = "Tersambung, tapi perangkat pelanggan tidak membalas ping", "warn"
		t.Hints = append(t.Hints, "Banyak modem/router (mis. TP-Link, ONT) memang memblokir ping dari arah internet — kalau pelanggan bisa browsing, ini normal. Pantau trafik di bawah untuk memastikan ada data mengalir.")
	case t.Loss >= 20:
		t.Verdict, t.Level = fmt.Sprintf("Tersambung, tapi tidak stabil (paket hilang %d%%)", t.Loss), "bad"
		t.Hints = append(t.Hints, "Periksa kabel/konektor, redaman fiber (ODP/ONT), atau sinyal wireless ke pelanggan.")
	case t.Loss > 0:
		t.Verdict, t.Level = fmt.Sprintf("Tersambung, ada paket hilang %d%%", t.Loss), "warn"
	case t.AvgMs > 100:
		t.Verdict, t.Level = "Tersambung, tapi respons lambat", "warn"
		t.Hints = append(t.Hints, "Latensi tinggi biasanya karena jaringan pelanggan sedang penuh (download besar) atau jalur ke pelanggan bermasalah.")
	default:
		t.Verdict, t.Level = "Tersambung dengan baik", "ok"
	}
	if t.Limit != "" && t.Online {
		t.Hints = append(t.Hints, "Untuk tes kecepatan: minta pelanggan membuka speedtest (mis. fast.com) sekarang, lalu lihat grafik trafik — angkanya akan mendekati limit paket "+t.Limit+" bila koneksi sehat.")
	}
	return t
}

func (s *Server) pppTestPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	var secrets []string
	if l, err := c.Print("/ppp/secret", nil, "name"); err == nil {
		for _, x := range l {
			secrets = append(secrets, x["name"])
		}
	}
	var res *pppTest
	if name != "" {
		t := s.runPPPTest(rt, c, name, 10)
		res = &t
	}
	s.render(w, r, "ppp_test", &Page{Title: "Tes Koneksi PPPoE", Router: rt, Active: "ppp-test", Data: map[string]any{
		"Name": name, "T": res, "Secrets": secrets,
	}})
}

// botPPPTest: ringkasan teks untuk perintah bot "tes <nama>".
func (s *Server) botPPPTest(rt *store.Router, c ros.Client, name string) string {
	t := s.runPPPTest(rt, c, name, 5)
	if !t.Found {
		return t.Verdict
	}
	icon := map[string]string{"ok": "🟢", "warn": "🟡", "bad": "🔴"}[t.Level]
	var b strings.Builder
	fmt.Fprintf(&b, "%s *Tes %s*: %s", icon, name, t.Verdict)
	if t.Online {
		fmt.Fprintf(&b, "\n• IP %s · tersambung %s · paket %s", t.Address, t.Uptime, t.Profile)
		if t.Limit != "" {
			fmt.Fprintf(&b, " (%s)", t.Limit)
		}
		if t.Sent > 0 {
			fmt.Fprintf(&b, "\n• Ping %d/%d balas, hilang %d%%", t.Received, t.Sent, t.Loss)
			if t.Avg != "" {
				fmt.Fprintf(&b, ", rata-rata %.0f ms", t.AvgMs)
			}
		}
		fmt.Fprintf(&b, "\n• Trafik sekarang: ↓ %s · ↑ %s", fmtRate(t.TxBps), fmtRate(t.RxBps))
	}
	for _, h := range t.Hints {
		if !strings.HasPrefix(h, "Untuk tes kecepatan") {
			b.WriteString("\n• " + h)
		}
	}
	return b.String()
}

func fmtRate(bps float64) string {
	switch {
	case bps >= 1e6:
		return fmt.Sprintf("%.1f Mbps", bps/1e6)
	case bps >= 1e3:
		return fmt.Sprintf("%.0f Kbps", bps/1e3)
	}
	return fmt.Sprintf("%.0f bps", bps)
}
