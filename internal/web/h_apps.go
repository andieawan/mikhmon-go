package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Statistik aplikasi: berapa besar trafik SELURUH jaringan untuk YouTube, TikTok, dsb., untuk
// menentukan alokasi bandwidth. Tidak mencatat siapa membuka apa — hanya total per kategori per jam.
//
// Cara kerja di router (mangle, chain forward):
//  1. paket TLS pertama ke domain kategori → IP tujuan dimasukkan ke address-list gr-app-<kat> (1 hari),
//  2. koneksi ke IP di list itu (termasuk QUIC/UDP) diberi connection-mark gr-<kat>,
//  3. aturan penghitung "gr-app:<kat>" menjumlahkan byte koneksi bertanda itu; "gr-app:lainnya" sisanya.

type appCat struct {
	Key, Name string
	Domains   []string
}

var appCats = []appCat{
	{"youtube", "YouTube", []string{"youtube.com", "googlevideo.com", "ytimg.com", "youtu.be", "youtubei.googleapis.com"}},
	{"tiktok", "TikTok", []string{"tiktok.com", "tiktokcdn.com", "tiktokv.com", "tiktokcdn-us.com", "ibyteimg.com", "byteoversea.com", "muscdn.com", "ttwstatic.com"}},
	{"meta", "Facebook & Instagram", []string{"facebook.com", "fbcdn.net", "instagram.com", "cdninstagram.com", "fbsbx.com", "threads.net"}},
	{"whatsapp", "WhatsApp", []string{"whatsapp.net", "whatsapp.com", "wa.me"}},
	{"game", "Game online", []string{"mobilelegends.com", "moonton.com", "freefiremobile.com", "garena.com", "pubgmobile.com", "igamecj.com", "roblox.com", "rbxcdn.com", "hoyoverse.com", "mihoyo.com", "supercell.com"}},
	{"streaming", "Film & streaming", []string{"netflix.com", "nflxvideo.net", "vidio.com", "viu.com", "wetv.vip", "iq.com", "primevideo.com", "disneyplus.com", "spotify.com", "scdn.co"}},
	{"update", "Unduhan & update", []string{"play.googleapis.com", "gvt1.com", "dl.google.com", "windowsupdate.com", "delivery.mp.microsoft.com", "steamcontent.com", "apple.com", "icloud.com"}},
}

const appOther = "lainnya"

func appCatName(k string) string {
	for _, c := range appCats {
		if c.Key == k {
			return c.Name
		}
	}
	if k == appOther {
		return "Lainnya"
	}
	return k
}

// appRules: aturan mangle yang dipasang (urutan penting).
func appRules() []map[string]string {
	var out []map[string]string
	for _, c := range appCats {
		for _, d := range c.Domains {
			out = append(out, map[string]string{"chain": "forward", "protocol": "tcp", "connection-mark": "no-mark", "tls-host": "*" + d,
				"action": "add-dst-to-address-list", "address-list": "gr-app-" + c.Key, "address-list-timeout": "1d", "comment": "gr-app learn " + c.Key})
		}
	}
	for _, c := range appCats {
		out = append(out, map[string]string{"chain": "forward", "connection-mark": "no-mark", "dst-address-list": "gr-app-" + c.Key,
			"action": "mark-connection", "new-connection-mark": "gr-" + c.Key, "passthrough": "yes", "comment": "gr-app mark " + c.Key})
	}
	for _, c := range appCats {
		out = append(out, map[string]string{"chain": "forward", "connection-mark": "gr-" + c.Key, "action": "passthrough", "comment": "gr-app:" + c.Key})
	}
	out = append(out, map[string]string{"chain": "forward", "connection-mark": "no-mark", "action": "passthrough", "comment": "gr-app:" + appOther})
	return out
}

// appScript: versi teks untuk ditempel manual di terminal router.
func appScript() string {
	var b strings.Builder
	b.WriteString("# Go-Router: statistik aplikasi (gabungan, tanpa data per pelanggan)\n/ip firewall mangle remove [find comment~\"^gr-app\"]\n/ip firewall mangle\n")
	keys := []string{"chain", "connection-mark", "protocol", "tls-host", "dst-address-list", "action", "address-list", "address-list-timeout", "new-connection-mark", "passthrough", "comment"}
	for _, r := range appRules() {
		b.WriteString("add")
		for _, k := range keys {
			if v, ok := r[k]; ok {
				if strings.ContainsAny(v, " *") {
					v = strconv.Quote(v)
				}
				fmt.Fprintf(&b, " %s=%s", k, v)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (s *Server) removeAppRules(c ros.Client) error {
	list, err := c.Print("/ip/firewall/mangle", nil, ".id", "comment")
	if err != nil {
		return err
	}
	var ids []string
	for _, r := range list {
		if strings.HasPrefix(r["comment"], "gr-app") {
			ids = append(ids, r[".id"])
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return c.Remove("/ip/firewall/mangle", ids...)
}

func (s *Server) appsInstall(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	back := rpath(rt, "/apps")
	if err := s.removeAppRules(c); err != nil {
		s.flash(r, "Gagal membersihkan aturan lama: "+err.Error())
		redirect(w, r, back)
		return
	}
	if r.FormValue("act") == "remove" {
		s.flash(r, "Aturan statistik aplikasi dihapus dari router.")
		redirect(w, r, back)
		return
	}
	for i, rule := range appRules() {
		if _, err := c.Add("/ip/firewall/mangle", rule); err != nil {
			s.removeAppRules(c)
			s.flash(r, fmt.Sprintf("Gagal memasang aturan ke-%d (%s): %v. Semua aturan dibatalkan.", i+1, rule["comment"], err))
			redirect(w, r, back)
			return
		}
	}
	s.usageMu.Lock()
	delete(s.appLast, rt.ID) // mulai hitung dari nol
	s.usageMu.Unlock()
	s.flash(r, "Statistik aplikasi dipasang. Data mulai terkumpul dalam 5–10 menit.")
	redirect(w, r, back)
}

// sampleApps membaca penghitung byte aturan gr-app:* dan menambah selisihnya ke jam berjalan.
func (s *Server) sampleApps(rt *store.Router) {
	c, release, err := s.pool.acquire(rt)
	if err != nil {
		return
	}
	list, err := c.Print("/ip/firewall/mangle", nil, "comment", "bytes", "disabled")
	now := s.rnow(rt, c)
	release()
	if err != nil {
		return
	}
	cur := map[string]int64{}
	for _, r := range list {
		if cat, ok := strings.CutPrefix(r["comment"], "gr-app:"); ok && r["disabled"] != "true" {
			cur[cat], _ = strconv.ParseInt(r["bytes"], 10, 64)
		}
	}
	if len(cur) == 0 {
		return
	}
	s.usageMu.Lock()
	prev := s.appLast[rt.ID]
	s.appLast[rt.ID] = cur
	s.appLastAt[rt.ID] = time.Now()
	s.usageMu.Unlock()
	if prev == nil {
		return // sampel pertama: patokan
	}
	deltas := map[string]int64{}
	for cat, v := range cur {
		if p, ok := prev[cat]; ok && v >= p {
			deltas[cat] = v - p
		} else {
			deltas[cat] = v // penghitung direset (router restart / aturan dipasang ulang)
		}
	}
	s.st.AddAppBytes(rt.ID, now.Format("2006-01-02 15"), deltas)
}

type appRow struct {
	Key, Name string
	Bytes     int64
	Pct       float64
	PeakMbps  float64 // rata-rata Mbps pada jam tersibuk
}

func jsonString(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func mbps(bytes int64, secs float64) float64 { return float64(bytes) * 8 / secs / 1e6 }

func (s *Server) appsPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	now := s.rnow(rt, c)
	_, month := pickMonth(r, "month", now)
	rows := s.st.AppHours(rt.ID, month)
	byCat := map[string]int64{}
	hourTotal := map[string]int64{}      // "2006-01-02 15" -> byte
	byHod := map[int]int64{}             // jam dalam hari -> byte
	daysHod := map[int]map[string]bool{} // jam -> set tanggal
	catHod := map[string]map[int]int64{} // kategori -> jam -> byte
	var total int64
	for _, h := range rows {
		byCat[h.Cat] += h.Bytes
		hourTotal[h.Hour] += h.Bytes
		total += h.Bytes
		hod, _ := strconv.Atoi(h.Hour[11:13])
		byHod[hod] += h.Bytes
		if daysHod[hod] == nil {
			daysHod[hod] = map[string]bool{}
		}
		daysHod[hod][h.Hour[:10]] = true
		if catHod[h.Cat] == nil {
			catHod[h.Cat] = map[int]int64{}
		}
		catHod[h.Cat][hod] += h.Bytes
	}
	// profil rata-rata per jam (Mbps), jam tersibuk
	var labels []string
	var vals []float64
	busy, busyV := -1, 0.0
	for hod := 0; hod < 24; hod++ {
		v := 0.0
		if n := len(daysHod[hod]); n > 0 {
			v = mbps(byHod[hod]/int64(n), 3600)
		}
		labels = append(labels, fmt.Sprintf("%02d", hod))
		vals = append(vals, v)
		if v > busyV {
			busy, busyV = hod, v
		}
	}
	var list []appRow
	for cat, b := range byCat {
		row := appRow{Key: cat, Name: appCatName(cat), Bytes: b}
		if total > 0 {
			row.Pct = 100 * float64(b) / float64(total)
		}
		if busy >= 0 && len(daysHod[busy]) > 0 {
			row.PeakMbps = mbps(catHod[cat][busy]/int64(len(daysHod[busy])), 3600)
		}
		list = append(list, row)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Bytes > list[j].Bytes })
	var peakHour string
	var peakB int64
	for h, b := range hourTotal {
		if b > peakB || (b == peakB && h < peakHour) {
			peakHour, peakB = h, b
		}
	}
	active := 0
	for _, cu := range s.st.Customers(rt.ID) {
		if cu.Active {
			active++
		}
	}
	// status pemasangan di router
	installed, fasttrack := false, false
	type counter struct {
		Name  string
		Bytes int64
	}
	var counters []counter
	learned := 0
	if l, err := c.Print("/ip/firewall/mangle", nil, "comment", "bytes", "disabled"); err == nil {
		for _, m := range l {
			if cat, ok := strings.CutPrefix(m["comment"], "gr-app:"); ok {
				installed = true
				b, _ := strconv.ParseInt(m["bytes"], 10, 64)
				name := appCatName(cat)
				if m["disabled"] == "true" {
					name += " (nonaktif)"
				}
				counters = append(counters, counter{name, b})
			}
		}
	}
	if l, err := c.Print("/ip/firewall/address-list", nil, "list"); err == nil {
		for _, a := range l {
			if strings.HasPrefix(a["list"], "gr-app-") {
				learned++
			}
		}
	}
	s.usageMu.Lock()
	lastAt := s.appLastAt[rt.ID]
	s.usageMu.Unlock()
	lastSample := "belum ada sejak aplikasi dijalankan"
	if !lastAt.IsZero() {
		lastSample = durID(time.Since(lastAt)) + " lalu"
	}
	if l, err := c.Print("/ip/firewall/filter", map[string]string{"action": "fasttrack-connection"}, "disabled"); err == nil {
		for _, f := range l {
			fasttrack = fasttrack || f["disabled"] != "true"
		}
	}
	charts, _ := jsonString(map[string]any{"currency": "", "hourly": chartData{Labels: labels, Values: vals}})
	perCust := 0.0
	if active > 0 {
		perCust = busyV / float64(active)
	}
	peakStr := ""
	if peakHour != "" {
		if t, err := time.ParseInLocation("2006-01-02 15", peakHour, time.Local); err == nil {
			peakStr = fmt.Sprintf("%s pukul %s.00 (%.1f Mbps rata-rata)", t.Format("02/01"), t.Format("15"), mbps(peakB, 3600))
		}
	}
	s.render(w, r, "apps", &Page{Title: "Statistik Aplikasi", Router: rt, Active: "apps", Data: map[string]any{
		"Rows": list, "Total": total, "Month": month, "Months": withMonth(s.st.AppMonths(rt.ID), now),
		"Busy": busy, "BusyMbps": busyV, "PerCust": perCust, "Active": active, "Peak": peakStr,
		"Installed": installed, "Fasttrack": fasttrack, "Counters": counters, "Learned": learned, "LastSample": lastSample, "Charts": charts, "Script": appScript(), "Cats": appCats,
	}})
}
