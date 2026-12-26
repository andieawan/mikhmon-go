package web

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// ---------- PPP ----------

func (s *Server) pppSecrets(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	list, err := c.Print("/ppp/secret", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	profs, _ := c.Print("/ppp/profile", nil, "name")
	var edit ros.Item
	if n := r.URL.Query().Get("edit"); n != "" {
		for _, it := range list {
			if it["name"] == n {
				edit = it
			}
		}
	}
	s.render(w, r, "ppp_secrets", &Page{Title: "PPP Secrets", Router: rt, Active: "ppp-secrets",
		Data: map[string]any{"Rows": list, "Profiles": profs, "Edit": edit}})
}

func (s *Server) pppSecretSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	a := map[string]string{
		"name":    strings.TrimSpace(r.FormValue("name")),
		"service": r.FormValue("service"),
		"profile": r.FormValue("profile"),
		"comment": strings.TrimSpace(r.FormValue("comment")),
	}
	if p := r.FormValue("password"); p != "" || r.FormValue("id") == "" {
		a["password"] = p
	}
	for _, k := range []string{"local-address", "remote-address"} {
		if v := strings.TrimSpace(r.FormValue(k)); v != "" {
			a[k] = v
		}
	}
	if a["service"] == "" {
		a["service"] = "any"
	}
	var err error
	if id := r.FormValue("id"); id != "" {
		err = c.Set("/ppp/secret", id, a)
	} else {
		_, err = c.Add("/ppp/secret", a)
	}
	if err != nil {
		s.flash(r, "Gagal menyimpan secret: "+err.Error())
	} else {
		s.flash(r, "Secret "+a["name"]+" tersimpan.")
	}
	redirect(w, r, rpath(rt, "/ppp/secrets"))
}

func (s *Server) pppSecretAction(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	ids := r.Form["id"]
	var err error
	switch r.FormValue("act") {
	case "remove":
		err = c.Remove("/ppp/secret", ids...)
	case "enable", "disable":
		v := map[string]string{"enable": "no", "disable": "yes"}[r.FormValue("act")]
		for _, id := range ids {
			if err = c.Set("/ppp/secret", id, map[string]string{"disabled": v}); err != nil {
				break
			}
		}
	}
	if err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	redirect(w, r, rpath(rt, "/ppp/secrets"))
}

func (s *Server) pppProfiles(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	list, err := c.Print("/ppp/profile", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	s.render(w, r, "ppp_profiles", &Page{Title: "PPP Profiles", Router: rt, Active: "ppp-profiles", Data: list})
}

func (s *Server) pppProfileSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	a := map[string]string{"name": strings.TrimSpace(r.FormValue("name"))}
	for _, k := range []string{"local-address", "remote-address", "rate-limit", "only-one"} {
		if v := strings.TrimSpace(r.FormValue(k)); v != "" {
			a[k] = v
		}
	}
	var err error
	if id := r.FormValue("id"); id != "" {
		err = c.Set("/ppp/profile", id, a)
	} else {
		_, err = c.Add("/ppp/profile", a)
	}
	if err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	redirect(w, r, rpath(rt, "/ppp/profiles"))
}

func (s *Server) pppProfileRemove(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	if err := c.Remove("/ppp/profile", r.Form["id"]...); err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	redirect(w, r, rpath(rt, "/ppp/profiles"))
}

var pppActiveDef = tableDef{"PPP Active", "/ppp/active", []string{"name", "service", "caller-id", "address", "uptime", "encoding"},
	[]string{"Nama", "Service", "Caller ID", "Alamat", "Uptime", "Encoding"}, true, nil}

func (s *Server) pppActive(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	rows, err := c.Print("/ppp/active", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	s.render(w, r, "table", &Page{Title: "PPP Aktif", Router: rt, Active: "ppp-active",
		Data: tableData{Def: pppActiveDef, Rows: rows, RemoveURL: rpath(rt, "/ppp/active/remove"), TestURL: rpath(rt, "/ppp/test")}})
}

func (s *Server) pppActiveRemove(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	if err := c.Remove("/ppp/active", r.Form["id"]...); err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	redirect(w, r, rpath(rt, "/ppp/active"))
}

func (s *Server) pppInactive(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	secrets, err := c.Print("/ppp/secret", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	active := map[string]bool{}
	if act, err := c.Print("/ppp/active", nil, "name"); err == nil {
		for _, a := range act {
			active[a["name"]] = true
		}
	}
	var rows []ros.Item
	for _, sct := range secrets {
		if !active[sct["name"]] {
			rows = append(rows, sct)
		}
	}
	def := tableDef{"PPP Tidak Aktif", "/ppp/secret", []string{"name", "service", "profile", "last-logged-out", "last-caller-id", "disabled", "comment"},
		[]string{"Nama", "Service", "Profile", "Terakhir Logout", "Caller ID Terakhir", "Nonaktif", "Comment"}, false, nil}
	s.render(w, r, "table", &Page{Title: "PPP Tidak Aktif", Router: rt, Active: "ppp-inactive", Data: tableData{Def: def, Rows: rows, TestURL: rpath(rt, "/ppp/test")}})
}

// ---------- laporan penjualan ----------

// monthScripts: catatan penjualan satu bulan.
// RouterOS v7 (dipastikan di 7.25) MENGABAIKAN owner="dec2026" saat script dibuat dari on-login hotspot,
// sehingga owner-nya menjadi "*sys". Catatan itu tetap valid (nama & source benar), jadi diambil juga
// lalu disaring berdasarkan tanggal di namanya.
func monthScripts(c ros.Client, month string) ([]ros.Item, error) {
	list, err := c.Print("/system/script", map[string]string{"owner": month}, ".id", "name", "comment", "source")
	if err != nil {
		return nil, err
	}
	sys, err := c.Print("/system/script", map[string]string{"owner": "*sys", "comment": "mikhmon"}, ".id", "name", "comment", "source")
	if err != nil {
		return list, nil // tetap tampilkan yang ada
	}
	for _, it := range sys {
		if sl, ok := ros.ParseSale("", it["name"]); ok && !sl.When.IsZero() && ros.MonthOwner(sl.When) == month {
			list = append(list, it)
		}
	}
	return list, nil
}

func (s *Server) sales(rt *store.Router, c ros.Client, month string, day string) ([]ros.Sale, error) {
	list, err := monthScripts(c, month)
	if err != nil {
		return nil, err
	}
	// catatan yang sudah diarsipkan dari router ikut ditampilkan (ID "arc:<n>")
	seen := map[string]bool{}
	for _, it := range list {
		seen[it["name"]] = true
	}
	for _, a := range s.st.ArchivedMonth(rt.ID, month) {
		if seen[a.Name] {
			continue // masih ada di router (penghapusan sempat gagal): jangan dobel
		}
		list = append(list, ros.Item{".id": "arc:" + strconv.FormatInt(a.ID, 10), "name": a.Name, "comment": "mikhmon", "source": a.Source})
	}
	var out []ros.Sale
	for _, it := range list {
		if it["comment"] != "mikhmon" {
			continue
		}
		sl, ok := ros.ParseSale(it[".id"], it["name"])
		if !ok {
			continue
		}
		if day != "" && it["source"] != day && sl.When.Format("2006-01-02") != day {
			continue
		}
		out = append(out, sl)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].When.After(out[j].When) })
	return out, nil
}

var reOwner = regexp.MustCompile(`^[a-z]{3}\d{4}$`)

// monthTotals: total penjualan per bulan untuk grafik 12 bulan.
// Setiap query filter ke /system/script membuat router memindai SEMUA script, jadi jumlah query dijaga
// seminimal mungkin: bulan lalu dihitung sekali (satu kali ambil semua catatan) lalu disimpan di SQLite;
// bulan berjalan diambil dengan satu query owner=<bulan ini> (atau memakai data tabel bila sama).
func (s *Server) monthTotals(rt *store.Router, c ros.Client, owners []string, current string, currentList []ros.Sale) (out map[string]float64, pending bool, err error) {
	out = map[string]float64{}
	key := func(o string) string { return fmt.Sprintf("salesum2:%d:%s", rt.ID, o) }
	for _, o := range owners {
		if o == current {
			continue
		}
		if v, err := strconv.ParseFloat(s.st.Setting(key(o), ""), 64); err == nil {
			out[o] = v
		} else {
			pending = true
		}
	}
	if pending {
		// memindai semua catatan bisa memakan beberapa menit: dikerjakan di latar belakang
		s.fillPastTotals(rt, owners, current)
	}
	if currentList == nil {
		l, err := s.sales(rt, c, current, "")
		if err != nil {
			return nil, pending, err
		}
		currentList = l
	}
	var sum float64
	for _, sl := range currentList {
		sum += sl.Price
	}
	out[current] = sum
	return out, pending, nil
}

// fillPastTotals menghitung total bulan-bulan lalu sekali (satu kali ambil semua catatan) lalu menyimpannya.
func (s *Server) fillPastTotals(rt *store.Router, owners []string, current string) {
	s.archive.mu.Lock()
	if s.archive.totals == nil {
		s.archive.totals = map[int64]bool{}
	}
	if s.archive.totals[rt.ID] {
		s.archive.mu.Unlock()
		return
	}
	s.archive.totals[rt.ID] = true
	s.archive.mu.Unlock()
	go func(rt store.Router) {
		defer func() {
			s.archive.mu.Lock()
			delete(s.archive.totals, rt.ID)
			s.archive.mu.Unlock()
		}()
		c, release, err := s.pool.acquire(&rt)
		if err != nil {
			return
		}
		defer release()
		defer slowOps(c, 10*time.Minute)()
		all, err := c.Print("/system/script", map[string]string{"comment": "mikhmon"}, "name", "owner")
		if err != nil {
			log.Printf("laporan %s: hitung total bulanan: %v", rt.Session, err)
			return
		}
		sums, _ := s.st.ArchiveTotals(rt.ID) // catatan yang sudah dipindah dari router
		inArchive := s.st.ArchivedNames(rt.ID)
		for _, it := range all {
			if inArchive[it["name"]] {
				continue // sudah terhitung di arsip
			}
			if sl, ok := ros.ParseSale("", it["name"]); ok {
				o := it["owner"]
				if !reOwner.MatchString(o) && !sl.When.IsZero() {
					o = ros.MonthOwner(sl.When)
				}
				sums[o] += sl.Price
			}
		}
		for _, o := range owners {
			if o != current {
				s.st.SetSetting(fmt.Sprintf("salesum2:%d:%s", rt.ID, o), strconv.FormatFloat(sums[o], 'f', -1, 64))
			}
		}
	}(*rt)
}

func (s *Server) reportMonth(r *http.Request, rt *store.Router, c ros.Client) string {
	if m := strings.ToLower(r.URL.Query().Get("month")); reOwner.MatchString(m) {
		return m
	}
	return ros.MonthOwner(s.rnow(rt, c))
}

type chartData struct {
	Labels []string  `json:"labels"`
	Values []float64 `json:"values"`
}

func (s *Server) report(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	month := s.reportMonth(r, rt, c)
	day := r.URL.Query().Get("day")
	// hanya bulan terpilih yang diambil penuh (filter owner di router, bukan seluruh riwayat)
	list, err := s.sales(rt, c, month, day)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	var total float64
	byProfile := map[string]float64{}
	profCount := map[string]int{}
	now := s.rnow(rt, c)
	// grafik harian bulan terpilih
	mt, ok := ros.ParseRosDate(month[:3] + "/01/" + month[3:])
	if !ok {
		mt = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	}
	days := time.Date(mt.Year(), mt.Month()+1, 0, 0, 0, 0, 0, time.Local).Day()
	daily := chartData{Values: make([]float64, days)}
	for i := 1; i <= days; i++ {
		daily.Labels = append(daily.Labels, strconv.Itoa(i))
	}
	for _, sl := range list {
		total += sl.Price
		byProfile[sl.Profile] += sl.Price
		profCount[sl.Profile]++
		if !sl.When.IsZero() && sl.When.Day() <= days {
			daily.Values[sl.When.Day()-1] += sl.Price
		}
	}
	// tagihan (PPPoE & voucher bulanan) yang diterima pada bulan/hari terpilih, menurut tanggal bayar
	loc := now.Location()
	from := time.Date(mt.Year(), mt.Month(), 1, 0, 0, 0, 0, loc)
	to := from.AddDate(0, 1, 0)
	if d, err := time.ParseInLocation("2006-01-02", day, loc); err == nil {
		from, to = d, d.AddDate(0, 0, 1)
	}
	hotspot := map[string]bool{}
	for _, cu := range s.st.Customers(rt.ID) {
		hotspot[cu.Secret] = cu.IsHotspot()
	}
	var billPPP, billVM float64
	var billPPPn, billVMn int
	for _, p := range s.st.PaymentsReceived(rt.ID, from, to) {
		if hotspot[p.Secret] {
			billVM += p.Amount
			billVMn++
		} else {
			billPPP += p.Amount
			billPPPn++
		}
		if t := paidLocal(p.PaidAt).In(loc); !t.IsZero() && t.Day() <= days {
			daily.Values[t.Day()-1] += p.Amount
		}
	}
	var months, owners []string
	for i := 11; i >= 0; i-- {
		owners = append(owners, ros.MonthOwner(time.Date(now.Year(), now.Month()-time.Month(i), 1, 0, 0, 0, 0, time.Local)))
	}
	cur := ros.MonthOwner(now)
	var curList []ros.Sale
	if month == cur && day == "" {
		curList = list // data tabel sudah bulan berjalan: tidak perlu query lagi
	}
	totals, pending, err := s.monthTotals(rt, c, owners, cur, curList)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	monthly := chartData{}
	for _, m := range owners {
		months = append([]string{m}, months...)
		monthly.Labels = append(monthly.Labels, m[:3]+m[5:])
		v := totals[m]
		if mtm, ok := ros.ParseRosDate(m[:3] + "/01/" + m[3:]); ok {
			f := time.Date(mtm.Year(), mtm.Month(), 1, 0, 0, 0, 0, loc)
			for _, p := range s.st.PaymentsReceived(rt.ID, f, f.AddDate(0, 1, 0)) {
				v += p.Amount
			}
		}
		monthly.Values = append(monthly.Values, v)
	}
	prof := chartData{}
	keys := make([]string, 0, len(byProfile))
	for k := range byProfile {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return byProfile[keys[i]] > byProfile[keys[j]] })
	type profRow struct {
		Name   string
		Count  int
		Amount float64
	}
	var profRows []profRow
	for _, k := range keys {
		prof.Labels = append(prof.Labels, k)
		prof.Values = append(prof.Values, byProfile[k])
		profRows = append(profRows, profRow{k, profCount[k], byProfile[k]})
	}
	charts, _ := json.Marshal(map[string]any{"daily": daily, "monthly": monthly, "profile": prof, "currency": rt.Currency})
	s.render(w, r, "report", &Page{Title: "Laporan Penjualan", Router: rt, Active: "report", Data: map[string]any{
		"Sales": list, "Total": total, "Month": month, "Months": s.withArchiveMonths(rt, months), "Day": day, "ByProfile": byProfile, "ProfRows": profRows,
		"BillPPP": billPPP, "BillVM": billVM, "BillPPPn": billPPPn, "BillVMn": billVMn, "Grand": total + billPPP + billVM,
		"Archive": s.archiveInfo(rt), "Pending": pending,
		"Charts": string(charts),
	}})
}

func (s *Server) reportCSV(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	month := s.reportMonth(r, rt, c)
	list, err := s.sales(rt, c, month, r.URL.Query().Get("day"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="report-%s-%s.csv"`, rt.Session, month))
	cw := csv.NewWriter(w)
	cw.Write([]string{"Tanggal", "Jam", "Username", "Harga", "IP", "MAC", "Validity", "Profile", "Comment"})
	for _, sl := range list {
		cw.Write([]string{csvSafe(sl.Date), csvSafe(sl.Time), csvSafe(sl.User), fmt.Sprintf("%.0f", sl.Price), csvSafe(sl.IP),
			csvSafe(sl.MAC), csvSafe(sl.Validity), csvSafe(sl.Profile), csvSafe(sl.Comment)})
	}
	cw.Flush()
}

func (s *Server) reportRemove(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	s.st.DeleteSettingsPrefix(fmt.Sprintf("salesum2:%d:", rt.ID)) // total bulanan dihitung ulang
	var onRouter []string
	var archived []int64
	for _, id := range r.Form["id"] {
		if n, ok := strings.CutPrefix(id, "arc:"); ok {
			if v, err := strconv.ParseInt(n, 10, 64); err == nil {
				archived = append(archived, v)
			}
		} else {
			onRouter = append(onRouter, id)
		}
	}
	if err := s.st.DeleteArchived(rt.ID, archived); err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	if err := removeScripts(c, onRouter); err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	redirect(w, r, rpath(rt, "/report?month="+r.FormValue("month")))
}

// ---------- log, DHCP, traffic, scheduler, power ----------

func (s *Server) logPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	all, err := c.Print("/log", nil, "time", "topics", "message")
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	topic := r.URL.Query().Get("topic")
	if topic == "" {
		topic = "hotspot"
	}
	var rows []ros.Item
	for i := len(all) - 1; i >= 0; i-- {
		if dupLog(all[i]) {
			continue
		}
		if topic == "all" || strings.Contains(all[i]["topics"], topic) {
			rows = append(rows, all[i])
		}
	}
	def := tableDef{"Log " + topic, "/log", []string{"time", "topics", "message"}, []string{"Waktu", "Topik", "Pesan"}, false, nil}
	s.render(w, r, "table", &Page{Title: "Log", Router: rt, Active: "log", Data: tableData{Def: def, Rows: rows}})
}

func (s *Server) dhcpLeases(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	rows, err := c.Print("/ip/dhcp-server/lease", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	def := tableDef{"DHCP Leases", "/ip/dhcp-server/lease", []string{"address", "mac-address", "host-name", "server", "status", "expires-after", "comment"},
		[]string{"Alamat", "MAC", "Host Name", "Server", "Status", "Expires", "Comment"}, false, nil}
	s.render(w, r, "table", &Page{Title: "DHCP Leases", Router: rt, Active: "dhcp", Data: tableData{Def: def, Rows: rows}})
}

func (s *Server) traffic(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	ifs, err := c.Print("/interface", nil, "name")
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	s.render(w, r, "traffic", &Page{Title: "Traffic", Router: rt, Active: "traffic",
		Data: map[string]any{"Ifs": ifs, "Cur": s.ifaceName(rt, c)}})
}

func (s *Server) scheduler(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	rows, err := c.Print("/system/scheduler", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	s.render(w, r, "scheduler", &Page{Title: "Scheduler", Router: rt, Active: "scheduler", Data: rows})
}

func (s *Server) schedulerAction(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	ids := r.Form["id"]
	var err error
	switch r.FormValue("act") {
	case "remove":
		err = c.Remove("/system/scheduler", ids...)
	case "enable", "disable":
		v := map[string]string{"enable": "no", "disable": "yes"}[r.FormValue("act")]
		for _, id := range ids {
			if err = c.Set("/system/scheduler", id, map[string]string{"disabled": v}); err != nil {
				break
			}
		}
	}
	if err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	redirect(w, r, rpath(rt, "/system/scheduler"))
}

func (s *Server) systemPower(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	op := r.PathValue("op")
	if op != "reboot" && op != "shutdown" {
		http.NotFound(w, r)
		return
	}
	if r.FormValue("confirm") != rt.Session {
		s.flash(r, "Konfirmasi salah: ketik nama session router untuk "+op+".")
		redirect(w, r, rpath(rt, "/"))
		return
	}
	// koneksi bisa langsung putus saat router reboot — abaikan galat, buang koneksi dari pool.
	c.Exec("/system/"+op, nil)
	go func() { time.Sleep(2 * time.Second); s.pool.invalidate(rt.ID) }()
	s.flash(r, "Perintah "+op+" dikirim ke "+rt.Session+".")
	redirect(w, r, "/")
}

// dupLog: RouterOS v7 dengan topic debug mencatat setiap event hotspot dua kali — sekali dengan
// awalan "->: ". Baris berawalan itu disembunyikan agar log tidak dobel.
func dupLog(it ros.Item) bool {
	return strings.HasPrefix(it["message"], "->: ")
}

// csvSafe mencegah "formula injection" saat CSV dibuka di Excel/Sheets.
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}
