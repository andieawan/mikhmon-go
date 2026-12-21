package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// ---------- pemantauan & notifikasi gangguan ----------

// observation: hasil satu kali pengecekan router.
type observation struct {
	Err        error
	Uptime     time.Duration
	CPU        int
	MemFreePct int
	PPP        map[string]bool // nama secret yang sedang aktif
	Ifaces     map[string]bool // nama interface -> running
	Watch      func(name string) bool
}

type pppTrack struct {
	DownAt       time.Time
	Alerted      bool // admin sudah dikabari putus
	CustNotified bool // pelanggan sudah dikabari gangguan massal
}

// monState: status per router di memori (diulang dari awal bila aplikasi restart).
type monState struct {
	started     bool
	downSince   time.Time
	downAlerted bool
	lastErr     string
	uptime      time.Duration
	ppp         map[string]*pppTrack // secret yang pernah terlihat aktif
	pppSeen     map[string]bool
	ifDown      map[string]int // berapa kali berturut-turut interface tidak running
	ifAlerted   map[string]bool
	cpuHigh     int
	cpuAlerted  bool
	memLow      int
	memAlerted  bool
}

type alertMsg struct {
	Kind     string // router_down, router_up, reboot, ppp_down, ppp_up, mass_down, iface_down, iface_up, cpu, mem
	Text     string
	Critical bool     // tetap dikirim di jam tenang
	CustDown []string // secret pelanggan yang perlu dikabari gangguan
	CustUp   []string // secret pelanggan yang perlu dikabari pulih
}

func durID(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Minute {
		return "kurang dari 1 menit"
	}
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h >= 24:
		return fmt.Sprintf("%d hari %d jam", h/24, h%24)
	case h > 0:
		return fmt.Sprintf("%d jam %d menit", h, m)
	default:
		return fmt.Sprintf("%d menit", m)
	}
}

func names(list []string) string {
	sort.Strings(list)
	if len(list) > 15 {
		return strings.Join(list[:15], ", ") + fmt.Sprintf(" dan %d lainnya", len(list)-15)
	}
	return strings.Join(list, ", ")
}

// step membandingkan pengamatan baru dengan status sebelumnya dan menghasilkan pesan.
// Fungsi murni (tanpa jaringan) supaya mudah diuji.
func (m *monState) step(now time.Time, session string, cfg store.AlertConfig, ob observation) []alertMsg {
	var out []alertMsg
	hhmm := func(t time.Time) string { return t.Format("15:04") }
	// --- router tidak terjangkau ---
	if ob.Err != nil {
		if m.downSince.IsZero() {
			m.downSince = now
		}
		m.lastErr = ob.Err.Error()
		if cfg.RouterDown && !m.downAlerted && now.Sub(m.downSince) >= time.Duration(max(cfg.DownAfter, 1))*time.Minute {
			m.downAlerted = true
			out = append(out, alertMsg{Kind: "router_down", Critical: true, Text: fmt.Sprintf(
				"🔴 *Router %s tidak bisa dihubungi*\nSejak %s (%s).\nKemungkinan: listrik padam, internet/uplink putus, atau router hang.\nGalat: %s",
				session, hhmm(m.downSince), durID(now.Sub(m.downSince)), m.lastErr)})
		}
		return out
	}
	if !m.downSince.IsZero() {
		if m.downAlerted {
			out = append(out, alertMsg{Kind: "router_up", Critical: true, Text: fmt.Sprintf(
				"🟢 *Router %s kembali online*\nTidak terjangkau %s (%s–%s).", session, durID(now.Sub(m.downSince)), hhmm(m.downSince), hhmm(now))})
		}
		m.downSince, m.downAlerted = time.Time{}, false
	}
	// --- restart ---
	if m.started && cfg.Reboot && ob.Uptime > 0 && ob.Uptime < m.uptime {
		out = append(out, alertMsg{Kind: "reboot", Critical: true, Text: fmt.Sprintf(
			"🔄 *Router %s baru saja restart*\nUptime sekarang %s. Jika bukan restart terjadwal, cek catu daya/listrik.", session, durID(ob.Uptime))})
	}
	m.uptime = ob.Uptime

	// --- PPPoE ---
	if m.ppp == nil {
		m.ppp, m.pppSeen = map[string]*pppTrack{}, map[string]bool{}
	}
	if cfg.PPPoE && ob.PPP != nil {
		watch := ob.Watch
		if watch == nil {
			watch = func(string) bool { return true }
		}
		var downNow, upNow, custUp []string
		for name := range ob.PPP { // tersambung
			if !watch(name) {
				continue
			}
			if tr := m.ppp[name]; tr != nil {
				if tr.Alerted {
					upNow = append(upNow, fmt.Sprintf("%s (putus %s)", name, durID(now.Sub(tr.DownAt))))
				}
				if tr.CustNotified {
					custUp = append(custUp, name)
				}
				delete(m.ppp, name)
			}
			m.pppSeen[name] = true
		}
		for name := range m.pppSeen { // pernah aktif, sekarang tidak
			if ob.PPP[name] || !watch(name) {
				continue
			}
			tr := m.ppp[name]
			if tr == nil {
				tr = &pppTrack{DownAt: now}
				m.ppp[name] = tr
			}
			if !tr.Alerted && now.Sub(tr.DownAt) >= time.Duration(max(cfg.PPPoEAfter, 1))*time.Minute {
				tr.Alerted = true
				downNow = append(downNow, name)
			}
		}
		if mc := max(cfg.MassCount, 2); len(downNow) >= mc {
			msg := alertMsg{Kind: "mass_down", Critical: true, Text: fmt.Sprintf(
				"🚨 *Gangguan massal di %s*\n%d pelanggan PPPoE terputus hampir bersamaan: %s.\nKemungkinan ODP/kabel distribusi, perangkat di jalur, atau listrik area.",
				session, len(downNow), names(downNow))}
			if cfg.NotifyCust {
				msg.CustDown = downNow
				for _, n := range downNow {
					m.ppp[n].CustNotified = true
				}
			}
			out = append(out, msg)
		} else if len(downNow) > 0 {
			var parts []string
			for _, n := range downNow {
				parts = append(parts, fmt.Sprintf("%s (sejak %s)", n, hhmm(m.ppp[n].DownAt)))
			}
			out = append(out, alertMsg{Kind: "ppp_down", Text: fmt.Sprintf("⚠️ *PPPoE terputus* di %s: %s.", session, names(parts))})
		}
		if len(upNow) > 0 || len(custUp) > 0 {
			msg := alertMsg{Kind: "ppp_up", CustUp: custUp}
			if len(upNow) > 0 {
				msg.Text = fmt.Sprintf("✅ *PPPoE tersambung lagi* di %s: %s.", session, names(upNow))
			}
			out = append(out, msg)
		}
	}

	// --- interface ---
	if m.ifDown == nil {
		m.ifDown, m.ifAlerted = map[string]int{}, map[string]bool{}
	}
	for name, running := range ob.Ifaces {
		if running {
			if m.ifAlerted[name] {
				out = append(out, alertMsg{Kind: "iface_up", Critical: true, Text: fmt.Sprintf("🔌 Interface *%s* di %s sudah *UP* kembali.", name, session)})
			}
			m.ifDown[name], m.ifAlerted[name] = 0, false
			continue
		}
		m.ifDown[name]++
		if m.ifDown[name] >= 2 && !m.ifAlerted[name] { // 2x berturut-turut supaya tidak salah alarm
			m.ifAlerted[name] = true
			out = append(out, alertMsg{Kind: "iface_down", Critical: true, Text: fmt.Sprintf(
				"🔌 Interface *%s* di %s *DOWN* (tidak running). Cek kabel/link ke perangkat di port itu.", name, session)})
		}
	}

	// --- sumber daya ---
	if cfg.Resource {
		if ob.CPU >= max(cfg.CPUMax, 50) {
			m.cpuHigh++
		} else if ob.CPU < max(cfg.CPUMax, 50)-10 {
			m.cpuHigh, m.cpuAlerted = 0, false
		}
		if m.cpuHigh >= 3 && !m.cpuAlerted {
			m.cpuAlerted = true
			out = append(out, alertMsg{Kind: "cpu", Text: fmt.Sprintf("🔥 CPU router %s tinggi: *%d%%* selama beberapa menit. Internet pelanggan bisa melambat.", session, ob.CPU)})
		}
		if ob.MemFreePct > 0 && ob.MemFreePct <= max(cfg.MemMin, 1) {
			m.memLow++
		} else {
			m.memLow, m.memAlerted = 0, false
		}
		if m.memLow >= 3 && !m.memAlerted {
			m.memAlerted = true
			out = append(out, alertMsg{Kind: "mem", Text: fmt.Sprintf("💾 RAM router %s menipis: tersisa *%d%%*. Pertimbangkan restart terjadwal.", session, ob.MemFreePct)})
		}
	}
	m.started = true
	return out
}

// ---------- worker ----------

type alertMgr struct {
	mu    sync.Mutex
	state map[int64]*monState
}

func (s *Server) monState(id int64) *monState {
	s.alerts.mu.Lock()
	defer s.alerts.mu.Unlock()
	if s.alerts.state == nil {
		s.alerts.state = map[int64]*monState{}
	}
	m := s.alerts.state[id]
	if m == nil {
		m = &monState{}
		s.alerts.state[id] = m
	}
	return m
}

var reUptime = regexp.MustCompile(`(\d+)([wdhms])`)

// parseUptime: "1w2d03:04:05", "1d22h10m50s", atau "03:04:05".
func parseUptime(s string) time.Duration {
	var d time.Duration
	if i := strings.LastIndexByte(s, ':'); i > 0 {
		parts := strings.Split(s[strings.LastIndexAny(s[:i], "wd")+1:], ":")
		if len(parts) == 3 {
			h, _ := strconv.Atoi(parts[0])
			mi, _ := strconv.Atoi(parts[1])
			se, _ := strconv.Atoi(parts[2])
			d += time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute + time.Duration(se)*time.Second
		}
	}
	unit := map[string]time.Duration{"w": 7 * 24 * time.Hour, "d": 24 * time.Hour, "h": time.Hour, "m": time.Minute, "s": time.Second}
	for _, m := range reUptime.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.Atoi(m[1])
		d += time.Duration(n) * unit[m[2]]
	}
	return d
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' || r == ';' }) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func (s *Server) observe(rt *store.Router, cfg store.AlertConfig) (ob observation, c ros.Client, release func()) {
	c, release, err := s.pool.acquire(rt)
	if err != nil {
		return observation{Err: err}, nil, nil
	}
	res, err := c.Print("/system/resource", nil, "uptime", "cpu-load", "free-memory", "total-memory")
	if err != nil {
		release()
		return observation{Err: err}, nil, nil
	}
	if len(res) > 0 {
		ob.Uptime = parseUptime(res[0]["uptime"])
		ob.CPU, _ = strconv.Atoi(res[0]["cpu-load"])
		fm, _ := strconv.ParseFloat(res[0]["free-memory"], 64)
		tm, _ := strconv.ParseFloat(res[0]["total-memory"], 64)
		if tm > 0 {
			ob.MemFreePct = int(fm * 100 / tm)
		}
	}
	if cfg.PPPoE {
		if act, err := c.Print("/ppp/active", nil, "name"); err == nil {
			ob.PPP = map[string]bool{}
			for _, a := range act {
				ob.PPP[a["name"]] = true
			}
			if cfg.OnlyCust {
				cust := s.st.Customers(rt.ID)
				ob.Watch = func(n string) bool { cu := cust[n]; return cu != nil && cu.Active }
			}
		}
	}
	if want := splitList(cfg.Ifaces); len(want) > 0 {
		if ifs, err := c.Print("/interface", nil, "name", "running", "disabled"); err == nil {
			ob.Ifaces = map[string]bool{}
			for _, w := range want {
				for _, it := range ifs {
					if it["name"] == w && it["disabled"] != "true" {
						ob.Ifaces[w] = it["running"] == "true"
					}
				}
			}
		}
	}
	return ob, c, release
}

func inQuiet(h, from, to int) bool {
	if from == to {
		return false
	}
	if from < to {
		return h >= from && h < to
	}
	return h >= from || h < to
}

// sendAlert mengirim ke semua nomor admin dan mencatat di log WA.
func (s *Server) sendAlert(rt *store.Router, cfg store.AlertConfig, kind, text string) (sent int, lastErr error) {
	if s.wa == nil || !s.wa.Connected() {
		return 0, fmt.Errorf("WhatsApp belum terhubung")
	}
	for _, p := range splitList(cfg.Phones) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := s.wa.Send(ctx, p, text)
		cancel()
		s.logWA(rt.ID, "", "", "alert:"+kind, p, err)
		if err == nil {
			sent++
		} else {
			lastErr = err
		}
	}
	return
}

func (s *Server) sendCust(rt *store.Router, tpl string, secrets []string, kind string) {
	cust := s.st.Customers(rt.ID)
	for _, n := range secrets {
		cu := cust[n]
		if cu == nil || cu.Phone == "" {
			continue
		}
		text := strings.NewReplacer("{nama}", custName(cu), "{user}", cu.Secret).Replace(tpl)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := s.wa.Send(ctx, cu.Phone, text)
		cancel()
		s.logWA(rt.ID, cu.Secret, "", kind, cu.Phone, err)
	}
}

// checkAlerts: satu putaran pemantauan untuk satu router.
func (s *Server) checkAlerts(rt *store.Router, now time.Time) {
	cfg := s.st.AlertConfig(rt.ID)
	if !cfg.Enabled {
		return
	}
	m := s.monState(rt.ID)
	ob, c, release := s.observe(rt, cfg)
	local := now
	if c != nil {
		local = now.Add(s.rnow(rt, c).Sub(time.Now()))
	} else if v, ok := s.cache.get(rkey(rt, "clockoff")); ok {
		local = now.Add(v.(time.Duration))
	}
	msgs := m.step(local, rt.Session, cfg, ob)
	quiet := inQuiet(local.Hour(), cfg.QuietFrom, cfg.QuietTo)
	for _, msg := range msgs {
		if msg.Text != "" && (msg.Critical || !quiet) {
			if _, err := s.sendAlert(rt, cfg, msg.Kind, msg.Text); err != nil {
				log.Printf("notifikasi %s: %v", rt.Session, err)
			}
		}
		if cfg.NotifyCust && s.wa != nil && s.wa.Connected() {
			if len(msg.CustDown) > 0 {
				go s.sendCust(rt, cfg.CustDownMsg, msg.CustDown, "gangguan")
			}
			if len(msg.CustUp) > 0 {
				go s.sendCust(rt, cfg.CustUpMsg, msg.CustUp, "pulih")
			}
		}
	}
	// ringkasan harian
	if c != nil && cfg.Daily && local.Hour() == cfg.DailyHour {
		key := fmt.Sprintf("alert_daily:%d", rt.ID)
		if day := local.Format("2006-01-02"); s.st.Setting(key, "") != day {
			if text, err := s.dailySummary(rt, c, local); err == nil {
				if n, _ := s.sendAlert(rt, cfg, "harian", text); n > 0 {
					s.st.SetSetting(key, day)
				}
			}
		}
	}
	if release != nil {
		release()
	}
}

func (s *Server) dailySummary(rt *store.Router, c ros.Client, now time.Time) (string, error) {
	st, err := s.collectStats(rt, c)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "📊 *Ringkasan %s — %s*\n", rt.Session, now.Format("02/01/2006"))
	fmt.Fprintf(&b, "• Router: uptime %s, CPU %s%%, RAM bebas %s\n", st.Uptime, st.CPU, st.FreeMem)
	fmt.Fprintf(&b, "• Hotspot aktif: %d dari %d user\n", st.HSActive, st.HSUsers)
	fmt.Fprintf(&b, "• PPPoE online: %d dari %d secret\n", st.PPPActive, st.PPPSecrets)
	fmt.Fprintf(&b, "• Voucher bulan ini: %d terjual, %s\n", st.SoldMonth, fmtMoney(rt.Currency, st.IncomeMonth))
	if cust := s.st.Customers(rt.ID); len(cust) > 0 {
		cfg := s.st.BillingConfig(rt.ID)
		paid := s.st.PaidPeriods(rt.ID)
		unpaid, late := 0, 0
		for _, cu := range cust {
			if !cu.Active {
				continue
			}
			switch stt, _ := billStatus(cu, paid[cu.Secret], now, cfg.Grace); stt {
			case "lewat":
				late++
				unpaid++
			case "lunas":
			default:
				unpaid++
			}
		}
		fmt.Fprintf(&b, "• Tagihan PPPoE: %d belum bayar, %d lewat jatuh tempo\n", unpaid, late)
	}
	if m := s.monState(rt.ID); len(m.ppp) > 0 {
		var down []string
		for n := range m.ppp {
			down = append(down, n)
		}
		fmt.Fprintf(&b, "• PPPoE masih putus: %s\n", names(down))
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func (s *Server) alertWorker() {
	time.Sleep(30 * time.Second)
	for {
		start := time.Now()
		rs, _ := s.st.Routers()
		var wg sync.WaitGroup
		for _, rt := range rs {
			wg.Add(1)
			go func(rt *store.Router) {
				defer wg.Done()
				s.checkAlerts(rt, time.Now())
			}(rt)
		}
		wg.Wait()
		if d := time.Minute - time.Since(start); d > 0 {
			time.Sleep(d)
		}
	}
}

// ---------- halaman ----------

func (s *Server) alertPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	cfg := s.st.AlertConfig(rt.ID)
	var logs []store.WALog
	for _, l := range s.st.WALogs(rt.ID, 300) {
		if strings.HasPrefix(l.Kind, "alert:") || l.Kind == "gangguan" || l.Kind == "pulih" {
			logs = append(logs, l)
			if len(logs) == 30 {
				break
			}
		}
	}
	var ifs []string
	if res, err := c.Print("/interface", nil, "name"); err == nil {
		for _, it := range res {
			ifs = append(ifs, it["name"])
		}
	}
	m := s.monState(rt.ID)
	var down []string
	for n, tr := range m.ppp {
		down = append(down, n+" ("+durID(time.Since(tr.DownAt))+")")
	}
	sort.Strings(down)
	s.render(w, r, "alerts", &Page{Title: "Notifikasi Gangguan", Router: rt, Active: "alerts", Data: map[string]any{
		"C": cfg, "Logs": logs, "Ifs": ifs, "WAOK": s.wa != nil && s.wa.Connected(), "Down": down, "Watching": m.started,
	}})
}

func (s *Server) alertSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	cfg := s.st.AlertConfig(rt.ID)
	on := func(k string) bool { return r.FormValue(k) == "on" }
	num := func(k string, def, lo, hi int) int {
		n, err := strconv.Atoi(strings.TrimSpace(r.FormValue(k)))
		if err != nil || n < lo || n > hi {
			return def
		}
		return n
	}
	if r.FormValue("test") == "1" {
		cfg.Phones = r.FormValue("phones")
		n, err := s.sendAlert(rt, cfg, "uji", fmt.Sprintf("✅ Uji notifikasi Mikhmon-Go untuk router %s. Jika pesan ini sampai, notifikasi gangguan siap dipakai.", rt.Session))
		switch {
		case len(splitList(cfg.Phones)) == 0:
			s.flash(r, "Isi dulu nomor WhatsApp penerima.")
		case n == 0:
			s.flash(r, fmt.Sprintf("Pesan uji gagal: %v", err))
		default:
			s.flash(r, fmt.Sprintf("Pesan uji terkirim ke %d nomor.", n))
		}
		redirect(w, r, fmt.Sprintf("/r/%d/alerts", rt.ID))
		return
	}
	cfg.Enabled, cfg.Phones = on("enabled"), strings.TrimSpace(r.FormValue("phones"))
	cfg.RouterDown, cfg.DownAfter, cfg.Reboot = on("router_down"), num("down_after", 3, 1, 120), on("reboot")
	cfg.PPPoE, cfg.PPPoEAfter, cfg.OnlyCust, cfg.MassCount = on("pppoe"), num("pppoe_after", 5, 1, 720), on("only_cust"), num("mass_count", 3, 2, 1000)
	cfg.NotifyCust = on("notify_cust")
	if v := strings.TrimSpace(r.FormValue("cust_down_msg")); v != "" {
		cfg.CustDownMsg = v
	}
	if v := strings.TrimSpace(r.FormValue("cust_up_msg")); v != "" {
		cfg.CustUpMsg = v
	}
	cfg.Ifaces = strings.Join(r.Form["ifaces"], ",")
	cfg.Resource, cfg.CPUMax, cfg.MemMin = on("resource"), num("cpu_max", 90, 50, 100), num("mem_min", 10, 1, 50)
	cfg.Daily, cfg.DailyHour = on("daily"), num("daily_hour", 7, 0, 23)
	cfg.QuietFrom, cfg.QuietTo = num("quiet_from", 22, 0, 23), num("quiet_to", 6, 0, 23)
	if cfg.Enabled && len(splitList(cfg.Phones)) == 0 {
		s.flash(r, "Isi minimal satu nomor WhatsApp penerima.")
		redirect(w, r, fmt.Sprintf("/r/%d/alerts", rt.ID))
		return
	}
	s.st.SaveAlertConfig(rt.ID, cfg)
	msg := "Pengaturan notifikasi tersimpan."
	if cfg.Enabled && (s.wa == nil || !s.wa.Connected()) {
		msg += " WhatsApp belum terhubung — buka menu WhatsApp lalu scan QR."
	}
	s.flash(r, msg)
	redirect(w, r, fmt.Sprintf("/r/%d/alerts", rt.ID))
}
