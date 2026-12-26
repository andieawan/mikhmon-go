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
	Recorded     bool // sudah dicatat di riwayat gangguan
	Alerted      bool // admin sudah dikabari putus
	CustNotified bool // pelanggan sudah dikabari gangguan massal
}

// monState: status per router di memori (diulang dari awal bila aplikasi restart).
type monState struct {
	mu          sync.Mutex // diakses worker pemantau, halaman, dan bot sekaligus
	pending     []pendingMsg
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
	// riwayat gangguan
	incOps    []incOp // dikuras oleh checkAlerts lalu disimpan ke database
	oldClosed bool
	downRec   bool
	massKey   string
	massNames []string
}

// incOp: perubahan riwayat gangguan (buka/tutup) hasil satu putaran pemantauan.
type incOp struct {
	CloseAll      bool
	Close         string // key yang ditutup
	Key, Kind     string
	Target        string
	Start, End    time.Time
	Cause, Detail string
}

// classifyErr menerjemahkan galat koneksi menjadi kemungkinan penyebab yang mudah dipahami.
func classifyErr(e string) string {
	l := strings.ToLower(e)
	switch {
	case strings.Contains(l, "connection refused"):
		return "Jalur tunnel/port API tertutup — router kemungkinan masih hidup, tapi tunnel ke router putus atau layanan API mati"
	case strings.Contains(l, "no such host"):
		return "Nama host router/tunnel tidak ditemukan (DNS)"
	case strings.Contains(l, "network is unreachable") || strings.Contains(l, "no route to host"):
		return "Server Go-Router tidak punya jalur ke router (jaringan server bermasalah)"
	case strings.Contains(l, "cannot log in") || strings.Contains(l, "invalid user") || strings.Contains(l, "401") || strings.Contains(l, "unauthorized"):
		return "Router menolak login API (username/password berubah?)"
	case strings.Contains(l, "connection reset") || strings.Contains(l, "eof"):
		return "Koneksi diputus di tengah jalan — internet router tidak stabil atau tunnel sedang tersambung ulang"
	case strings.Contains(l, "timeout") || strings.Contains(l, "deadline") || strings.Contains(l, "handshake did not complete"):
		return "Router tidak menjawab — listrik padam, internet/uplink router putus, atau router hang"
	}
	return "Router tidak terjangkau — listrik padam, internet/uplink putus, atau router hang"
}

// pendingMsg: notifikasi admin yang gagal terkirim (WA putus), dicoba lagi tiap putaran.
type pendingMsg struct {
	At   time.Time
	Kind string
	Text string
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
//
// quiet = jam tenang: pesan ringan tidak dianggap terkirim, jadi tetap dilaporkan setelah jam tenang usai.
func (m *monState) step(now time.Time, session string, cfg store.AlertConfig, ob observation, quiet bool) []alertMsg {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []alertMsg
	hhmm := func(t time.Time) string { return t.Format("15:04") }
	if !m.oldClosed { // status sebelum aplikasi (re)start tidak diketahui: tutup catatan yang masih terbuka
		m.oldClosed = true
		m.incOps = append(m.incOps, incOp{CloseAll: true, End: now})
	}
	// --- router tidak terjangkau ---
	if ob.Err != nil {
		if m.downSince.IsZero() {
			m.downSince = now
		}
		m.lastErr = ob.Err.Error()
		if !m.downRec && now.Sub(m.downSince) >= time.Duration(max(cfg.DownAfter, 1))*time.Minute {
			m.downRec = true
			m.incOps = append(m.incOps, incOp{Key: "router", Kind: "router", Target: session, Start: m.downSince,
				Cause: classifyErr(m.lastErr), Detail: m.lastErr})
		}
		if cfg.RouterDown && !m.downAlerted && now.Sub(m.downSince) >= time.Duration(max(cfg.DownAfter, 1))*time.Minute {
			m.downAlerted = true
			out = append(out, alertMsg{Kind: "router_down", Critical: true, Text: fmt.Sprintf(
				"🔴 *Router %s tidak bisa dihubungi*\nSejak %s (%s).\nKemungkinan: %s.\nGalat: %s",
				session, hhmm(m.downSince), durID(now.Sub(m.downSince)), classifyErr(m.lastErr), m.lastErr)})
		}
		return out
	}
	if !m.downSince.IsZero() {
		if m.downAlerted {
			out = append(out, alertMsg{Kind: "router_up", Critical: true, Text: fmt.Sprintf(
				"🟢 *Router %s kembali online*\nTidak terjangkau %s (%s–%s).", session, durID(now.Sub(m.downSince)), hhmm(m.downSince), hhmm(now))})
		}
		if m.downRec {
			m.incOps = append(m.incOps, incOp{Close: "router", End: now})
		}
		m.downSince, m.downAlerted, m.downRec = time.Time{}, false, false
	}
	// --- restart ---
	if m.started && ob.Uptime > 0 && ob.Uptime < m.uptime {
		boot := now.Add(-ob.Uptime)
		m.incOps = append(m.incOps, incOp{Key: "reboot:" + boot.Format("20060102150405"), Kind: "reboot", Target: session,
			Start: boot, End: boot, Cause: "Router restart (listrik padam sesaat, restart manual, atau terjadwal)"})
	}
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
				if tr.Recorded {
					m.incOps = append(m.incOps, incOp{Close: "ppp:" + name, End: now})
				}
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
				downNow = append(downNow, name)
			}
			if !tr.Recorded && now.Sub(tr.DownAt) >= time.Duration(max(cfg.PPPoEAfter, 1))*time.Minute {
				tr.Recorded = true
				m.incOps = append(m.incOps, incOp{Key: "ppp:" + name, Kind: "ppp", Target: name, Start: tr.DownAt,
					Cause: "Pelanggan PPPoE terputus — perangkat pelanggan mati/listrik rumah, kabel/ODP, atau ONT bermasalah"})
			}
		}
		// gangguan massal selesai bila semua pelanggan yang terdampak sudah tersambung lagi
		if m.massKey != "" {
			still := false
			for _, n := range m.massNames {
				if m.ppp[n] != nil {
					still = true
					break
				}
			}
			if !still {
				m.incOps = append(m.incOps, incOp{Close: m.massKey, End: now})
				m.massKey, m.massNames = "", nil
			}
		}
		mass := len(downNow) >= max(cfg.MassCount, 2)
		if mass || !quiet {
			for _, n := range downNow {
				m.ppp[n].Alerted = true
			}
		}
		if mass && m.massKey == "" {
			start := now
			for _, n := range downNow {
				if t := m.ppp[n].DownAt; t.Before(start) {
					start = t
				}
			}
			m.massKey, m.massNames = "mass:"+start.Format("20060102150405"), append([]string(nil), downNow...)
			m.incOps = append(m.incOps, incOp{Key: m.massKey, Kind: "mass", Target: fmt.Sprintf("%d pelanggan: %s", len(downNow), names(downNow)),
				Start: start, Cause: "Banyak pelanggan putus bersamaan — ODP/kabel distribusi, perangkat di jalur (switch/OLT), atau listrik area"})
		}
		if mass {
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
		} else if len(downNow) > 0 && !quiet {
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
				m.incOps = append(m.incOps, incOp{Close: "if:" + name, End: now})
				out = append(out, alertMsg{Kind: "iface_up", Critical: true, Text: fmt.Sprintf("🔌 Interface *%s* di %s sudah *UP* kembali.", name, session)})
			}
			m.ifDown[name], m.ifAlerted[name] = 0, false
			continue
		}
		m.ifDown[name]++
		if m.ifDown[name] >= 2 && !m.ifAlerted[name] { // 2x berturut-turut supaya tidak salah alarm
			m.ifAlerted[name] = true
			m.incOps = append(m.incOps, incOp{Key: "if:" + name, Kind: "iface", Target: name, Start: now,
				Cause: "Interface tidak running — kabel/link ke perangkat di port itu putus atau perangkatnya mati"})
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
		if m.cpuHigh >= 3 && !m.cpuAlerted && !quiet {
			m.cpuAlerted = true
			out = append(out, alertMsg{Kind: "cpu", Text: fmt.Sprintf("🔥 CPU router %s tinggi: *%d%%* selama beberapa menit. Internet pelanggan bisa melambat.", session, ob.CPU)})
		}
		if ob.MemFreePct > 0 && ob.MemFreePct <= max(cfg.MemMin, 1) {
			m.memLow++
		} else {
			m.memLow, m.memAlerted = 0, false
		}
		if m.memLow >= 3 && !m.memAlerted && !quiet {
			m.memAlerted = true
			out = append(out, alertMsg{Kind: "mem", Text: fmt.Sprintf("💾 RAM router %s menipis: tersisa *%d%%*. Pertimbangkan restart terjadwal.", session, ob.MemFreePct)})
		}
	}
	m.started = true
	return out
}

// snapshot: salinan status untuk ditampilkan (aman dipanggil bersamaan dengan worker).
func (m *monState) snapshot() (started bool, down map[string]time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	down = make(map[string]time.Time, len(m.ppp))
	for n, tr := range m.ppp {
		down[n] = tr.DownAt
	}
	return m.started, down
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
// Koneksi router dilepas sebelum mengirim WA (pengiriman diberi jeda 6–15 detik per pesan).
func (s *Server) checkAlerts(rt *store.Router, now time.Time) {
	cfg := s.st.AlertConfig(rt.ID)
	notify := cfg.Enabled
	if !notify {
		// notifikasi WA dimatikan: pemantauan tetap jalan supaya riwayat Gangguan Internet terisi
		cfg.PPPoE, cfg.Daily = true, false
	}
	m := s.monState(rt.ID)
	ob, c, release := s.observe(rt, cfg)
	local := now
	if c != nil {
		s.rnow(rt, c) // memastikan selisih jam router ter-cache
	}
	if v, ok := s.cache.get(rkey(rt, "clockoff")); ok {
		local = now.Add(v.(time.Duration)) // selisih tetap, jadi durasi antar putaran akurat
	}
	quiet := inQuiet(local.Hour(), cfg.QuietFrom, cfg.QuietTo)
	msgs := m.step(local, rt.Session, cfg, ob, quiet)
	s.saveIncidents(rt, m)
	if !notify {
		if release != nil {
			release()
		}
		return
	}
	// ringkasan harian disusun selagi koneksi masih dipegang
	dailyKey, daily := fmt.Sprintf("alert_daily:%d", rt.ID), ""
	if c != nil && cfg.Daily && local.Hour() == cfg.DailyHour && s.st.Setting(dailyKey, "") != local.Format("2006-01-02") {
		daily, _ = s.dailySummary(rt, c, local)
	}
	if release != nil {
		release()
	}

	// coba lagi notifikasi yang tertunda (maks 1 jam)
	m.mu.Lock()
	pend := m.pending
	m.pending = nil
	m.mu.Unlock()
	var failed []pendingMsg
	for _, p := range pend {
		if now.Sub(p.At) > time.Hour {
			continue
		}
		if n, _ := s.sendAlert(rt, cfg, p.Kind, p.Text); n == 0 {
			failed = append(failed, p)
		}
	}
	for _, msg := range msgs {
		if msg.Text != "" {
			text := msg.Text
			if n, err := s.sendAlert(rt, cfg, msg.Kind, text); n == 0 {
				log.Printf("notifikasi %s: %v (dicoba lagi)", rt.Session, err)
				failed = append(failed, pendingMsg{At: now, Kind: msg.Kind,
					Text: text + "\n_(tertunda, kejadian pukul " + local.Format("15:04") + ")_"})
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
	if len(failed) > 0 {
		m.mu.Lock()
		m.pending = append(failed, m.pending...)
		m.mu.Unlock()
	}
	if daily != "" {
		if n, _ := s.sendAlert(rt, cfg, "harian", daily); n > 0 {
			s.st.SetSetting(dailyKey, local.Format("2006-01-02"))
		}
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
	if st.PPPMonth+st.VMMonth > 0 {
		fmt.Fprintf(&b, "• Tagihan diterima bulan ini: PPPoE %s, voucher bulanan %s\n", fmtMoney(rt.Currency, st.PPPMonth), fmtMoney(rt.Currency, st.VMMonth))
		fmt.Fprintf(&b, "• Total pendapatan bulan ini: %s\n", fmtMoney(rt.Currency, st.TotalMonth))
	}
	if cust := s.st.Customers(rt.ID); len(cust) > 0 {
		cfg := s.st.BillingConfig(rt.ID)
		paid := s.st.PaidPeriods(rt.ID)
		def := s.st.Deferrals(rt.ID)
		amts := s.st.PaidAmounts(rt.ID, now.Format("2006-01"))
		unpaid, late, deferred := 0, 0, 0
		var owed float64
		for _, cu := range cust {
			cs := custStatus(cu, paid[cu.Secret], def[cu.Secret], amts[cu.Secret], now, cfg.Grace)
			switch cs.Status {
			case "lunas", "nonaktif":
				continue
			case "ditunda":
				deferred++
			case "lewat":
				late++
				unpaid++
			default:
				unpaid++
			}
			owed += cs.Owed
		}
		fmt.Fprintf(&b, "• Tagihan: %d belum lunas, %d lewat jatuh tempo, %d ditunda — sisa %s\n", unpaid, late, deferred, fmtMoney(rt.Currency, owed))
	}
	if _, dm := s.monState(rt.ID).snapshot(); len(dm) > 0 {
		var down []string
		for n := range dm {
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
	started, dm := s.monState(rt.ID).snapshot()
	var down []string
	for n, at := range dm {
		down = append(down, n+" ("+durID(time.Since(at))+")")
	}
	sort.Strings(down)
	s.render(w, r, "alerts", &Page{Title: "Notifikasi Gangguan", Router: rt, Active: "alerts", Data: map[string]any{
		"C": cfg, "Logs": logs, "Ifs": ifs, "WAOK": s.wa != nil && s.wa.Connected(), "Down": down, "Watching": started,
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
		n, err := s.sendAlert(rt, cfg, "uji", fmt.Sprintf("✅ Uji notifikasi Go-Router untuk router %s. Jika pesan ini sampai, notifikasi gangguan siap dipakai.", rt.Session))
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

// saveIncidents menyimpan perubahan riwayat gangguan hasil putaran terakhir.
func (s *Server) saveIncidents(rt *store.Router, m *monState) {
	m.mu.Lock()
	ops := m.incOps
	m.incOps = nil
	m.mu.Unlock()
	f := func(t time.Time) string { return t.Format(store.TimeFmt) }
	for _, op := range ops {
		switch {
		case op.CloseAll:
			s.st.CloseAllIncidents(rt.ID, f(op.End), "waktu selesai perkiraan (aplikasi dimulai ulang)")
		case op.Close != "":
			s.st.CloseIncident(rt.ID, op.Close, f(op.End))
		default:
			in := store.Incident{RouterID: rt.ID, Key: op.Key, Kind: op.Kind, Target: op.Target, Started: f(op.Start), Cause: op.Cause, Detail: op.Detail}
			if !op.End.IsZero() {
				in.Ended = f(op.End)
			}
			s.st.OpenIncident(in)
		}
	}
}
