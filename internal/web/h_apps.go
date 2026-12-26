package web

import (
	"encoding/json"
	"fmt"
	"log"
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
// Cara kerja di router (mangle, chain forward, dipasang PALING ATAS supaya tidak terhalang aturan
// mark-packet passthrough=no milik user, dan tanpa connection-mark supaya tidak bentrok dengan mark user):
//  1. paket TLS pertama ke domain kategori → IP tujuan dimasukkan ke address-list gr-app-<kat> (1 hari),
//  2. "gr-app:<kat>:up" menghitung paket ke IP di list (upload), "gr-app:<kat>:dn" dari IP di list
//     (download) — termasuk QUIC/UDP,
//  3. "gr-app:total" menghitung semua paket forward; Lainnya = total − semua kategori.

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

// appRules: aturan mangle yang dipasang (semua passthrough, tidak mengubah trafik).
func appRules() []map[string]string {
	out := []map[string]string{{"chain": "forward", "action": "passthrough", "comment": "gr-app:total"}}
	for _, c := range appCats {
		for _, d := range c.Domains {
			out = append(out, map[string]string{"chain": "forward", "protocol": "tcp", "tls-host": "*" + d,
				"action": "add-dst-to-address-list", "address-list": "gr-app-" + c.Key, "address-list-timeout": "1d", "comment": "gr-app learn " + c.Key})
		}
	}
	for _, c := range appCats {
		out = append(out,
			map[string]string{"chain": "forward", "dst-address-list": "gr-app-" + c.Key, "action": "passthrough", "comment": "gr-app:" + c.Key + ":up"},
			map[string]string{"chain": "forward", "src-address-list": "gr-app-" + c.Key, "action": "passthrough", "comment": "gr-app:" + c.Key + ":dn"})
	}
	return out
}

// appScript: versi teks untuk ditempel manual di terminal router.
func appScript() string {
	var b strings.Builder
	b.WriteString("# Go-Router: statistik aplikasi (gabungan, tanpa data per pelanggan)\n/ip firewall mangle remove [find comment~\"^gr-app\"]\n/ip firewall mangle\n")
	keys := []string{"chain", "protocol", "tls-host", "dst-address-list", "src-address-list", "action", "address-list", "address-list-timeout", "comment"}
	rules := appRules()
	for i := len(rules) - 1; i >= 0; i-- { // place-before=0 menaruh di paling atas: dibalik supaya urutan akhirnya sama
		r := rules[i]
		b.WriteString("add place-before=0")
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

// QUIC (UDP 443) menyembunyikan nama situs, jadi YouTube/Instagram di HP tidak bisa dikenali.
// Opsi ini menolak QUIC di chain forward supaya aplikasi otomatis memakai HTTPS biasa (TCP).
const quicComment = "gr-app quic"

func quicRules(c ros.Client) []string {
	var ids []string
	if l, err := c.Print("/ip/firewall/filter", nil, ".id", "comment"); err == nil {
		for _, f := range l {
			if f["comment"] == quicComment {
				ids = append(ids, f[".id"])
			}
		}
	}
	return ids
}

func (s *Server) appsInstall(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	back := rpath(rt, "/apps")
	switch r.FormValue("act") {
	case "quic-on":
		if len(quicRules(c)) == 0 {
			a := map[string]string{"chain": "forward", "protocol": "udp", "dst-port": "443", "action": "reject", "reject-with": "icmp-port-unreachable", "comment": quicComment}
			if l, err := c.Print("/ip/firewall/filter", nil, ".id"); err == nil && len(l) > 0 {
				a["place-before"] = l[0][".id"]
			}
			if _, err := c.Add("/ip/firewall/filter", a); err != nil {
				s.flash(r, "Gagal memasang aturan QUIC: "+err.Error())
				redirect(w, r, back)
				return
			}
		}
		s.flash(r, "QUIC ditolak: YouTube/Instagram/TikTok akan memakai HTTPS biasa sehingga bisa dihitung. Tunggu 10–30 menit.")
		redirect(w, r, back)
		return
	case "sample":
		s.sampleAppsWith(rt, c)
		s.flash(r, "Penghitung dibaca sekarang. Bila ini pembacaan pertama, ulangi lagi sebentar lagi supaya selisihnya tercatat.")
		redirect(w, r, back)
		return
	case "quic-off":
		if ids := quicRules(c); len(ids) > 0 {
			c.Remove("/ip/firewall/filter", ids...)
		}
		s.flash(r, "Aturan penolak QUIC dihapus.")
		redirect(w, r, back)
		return
	}
	if err := s.removeAppRules(c); err != nil {
		s.flash(r, "Gagal membersihkan aturan lama: "+err.Error())
		redirect(w, r, back)
		return
	}
	if r.FormValue("act") == "remove" {
		if ids := quicRules(c); len(ids) > 0 {
			c.Remove("/ip/firewall/filter", ids...)
		}
		s.flash(r, "Aturan statistik aplikasi dihapus dari router.")
		redirect(w, r, back)
		return
	}
	first := ""
	if l, err := c.Print("/ip/firewall/mangle", nil, ".id"); err == nil && len(l) > 0 {
		first = l[0][".id"] // aturan kita ditaruh di atas aturan user
	}
	for i, rule := range appRules() {
		if first != "" {
			rule["place-before"] = first
		}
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
	s.st.SetSetting(appCtrKey(rt), "")
	s.sampleAppsWith(rt, c) // langsung jadikan patokan, data pertama muncul pada pembacaan berikutnya
	s.flash(r, "Statistik aplikasi dipasang. Data mulai terkumpul dalam ±5 menit.")
	redirect(w, r, back)
}

func appCtrKey(rt *store.Router) string { return "appctr:" + strconv.FormatInt(rt.ID, 10) }

// sampleApps membaca penghitung byte aturan gr-app:* dan menambah selisihnya ke jam berjalan.
// Penghitung terakhir disimpan di database, jadi update/restart aplikasi tidak menghilangkan data.
func (s *Server) sampleApps(rt *store.Router) {
	c, release, err := s.pool.acquire(rt)
	if err != nil {
		return
	}
	defer release()
	s.sampleAppsWith(rt, c)
}

func (s *Server) sampleAppsWith(rt *store.Router, c ros.Client) {
	list, err := c.Print("/ip/firewall/mangle", nil, "comment", "bytes", "disabled")
	now := s.rnow(rt, c)
	if err != nil {
		return
	}
	cur := map[string]int64{}
	for _, r := range list {
		if key, ok := strings.CutPrefix(r["comment"], "gr-app:"); ok && r["disabled"] != "true" {
			cur[key], _ = strconv.ParseInt(r["bytes"], 10, 64)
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
	if prev == nil { // sejak aplikasi mulai: pakai penghitung terakhir yang tersimpan
		json.Unmarshal([]byte(s.st.Setting(appCtrKey(rt), "")), &prev)
	}
	if b, err := json.Marshal(cur); err == nil {
		s.st.SetSetting(appCtrKey(rt), string(b))
	}
	if prev == nil {
		return // benar-benar sampel pertama: patokan
	}
	delta := func(k string) int64 {
		v := cur[k]
		if p, ok := prev[k]; ok && v >= p {
			return v - p
		}
		return v // penghitung direset (router restart / aturan dipasang ulang)
	}
	deltas := map[string]int64{}
	var sum int64
	for _, cat := range appCats {
		d := delta(cat.Key+":up") + delta(cat.Key+":dn")
		deltas[cat.Key] = d
		sum += d
	}
	if _, ok := cur["total"]; ok {
		if other := delta("total") - sum; other > 0 {
			deltas[appOther] = other
		}
	} else if _, old := cur[appOther]; old { // aturan versi lama (connection-mark)
		for _, cat := range appCats {
			deltas[cat.Key] += delta(cat.Key)
		}
		deltas[appOther] = delta(appOther)
	}
	if err := s.st.AddAppBytes(rt.ID, now.Format("2006-01-02 15"), deltas); err != nil {
		log.Printf("statistik aplikasi %s: %v", rt.Session, err)
	}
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
	learned, outdated := 0, false
	if l, err := c.Print("/ip/firewall/mangle", nil, "comment", "bytes", "disabled"); err == nil {
		for _, m := range l {
			outdated = outdated || strings.HasPrefix(m["comment"], "gr-app mark ")
			if key, ok := strings.CutPrefix(m["comment"], "gr-app:"); ok {
				installed = true
				b, _ := strconv.ParseInt(m["bytes"], 10, 64)
				cat, dir, _ := strings.Cut(key, ":")
				name := appCatName(cat)
				switch {
				case cat == "total":
					name = "Semua trafik (total)"
				case dir == "up":
					name += " ↑ upload"
				case dir == "dn":
					name += " ↓ download"
				}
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
	quic := len(quicRules(c)) > 0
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
		"Installed": installed && !outdated, "Outdated": outdated, "Quic": quic, "Fasttrack": fasttrack, "Counters": counters, "Learned": learned, "LastSample": lastSample, "Charts": charts, "Script": appScript(), "Cats": appCats,
	}})
}
