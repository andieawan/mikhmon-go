package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// ---------- logika tagihan ----------

func dueDate(now time.Time, day int) time.Time {
	last := time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, now.Location()).Day()
	if day < 1 {
		day = 1
	}
	if day > last {
		day = last
	}
	return time.Date(now.Year(), now.Month(), day, 0, 0, 0, 0, now.Location())
}

func mapNames(ps []string) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = periodName(p)
	}
	return out
}

// nextBill: tagihan berikutnya yang harus dibayar — bulan pertama mulai bulan ini yang belum lunas
// dan tidak ditunda; nominalnya ditambah tunggakan bulan-bulan yang ditunda sebelumnya.
func nextBill(c *store.Customer, paid, def map[string]bool, now time.Time) (period string, amount float64, due time.Time) {
	period = now.Format("2006-01")
	for i := 0; i < 36 && (paid[period] || def[period]); i++ {
		period = addMonths(period, 1)
	}
	pt, _ := time.ParseInLocation("2006-01", period, now.Location())
	b := billFor(c, paid, def, pt)
	return period, b.Fee, dueDate(pt, c.DueDay)
}

// arrears: tunggakan dari bulan-bulan yang ditunda dan belum dibayar (sebelum bulan `now`).
func arrears(c *store.Customer, paid, def map[string]bool, now time.Time) (months []string, amount float64) {
	cur := now.Format("2006-01")
	seen := map[string]bool{}
	add := func(p string) {
		if p < cur && !paid[p] && !seen[p] {
			seen[p] = true
			months = append(months, p)
			amount += c.Fee
		}
	}
	for p := range def {
		add(p)
	}
	// Tunggakan lama: bulan sejak "Mulai ditagih" yang belum dibayar ikut dihitung,
	// misalnya pelanggan yang sudah menunggak sebelum aplikasi dipakai.
	if c.Start != "" && c.Start < cur {
		for p, i := c.Start, 0; p < cur && i < 120; p, i = addMonths(p, 1), i+1 {
			add(p)
		}
	}
	sort.Strings(months)
	return
}

// billFor: salinan pelanggan dengan nominal tagihan bulan ini (biaya bulanan + tunggakan yang ditunda).
func billFor(c *store.Customer, paid, def map[string]bool, now time.Time) *store.Customer {
	_, extra := arrears(c, paid, def, now)
	cp := *c
	cp.Fee += extra
	return &cp
}

// billStatus: lunas | ditunda | isolir | lewat (harus diisolir) | telat | belum
// def = periode yang ditunda pelanggan (dibayar bersama bulan berikutnya).
func billStatus(c *store.Customer, paid, def map[string]bool, now time.Time, grace int) (string, time.Time) {
	due := dueDate(now, c.DueDay)
	switch {
	case paid[now.Format("2006-01")]:
		return "lunas", due
	case def[now.Format("2006-01")]:
		return "ditunda", due
	case c.Isolated:
		return "isolir", due
	case !now.Before(due.AddDate(0, 0, grace+1)):
		return "lewat", due
	case !now.Before(due.AddDate(0, 0, 1)):
		return "telat", due
	}
	return "belum", due
}

// custState: status tagihan lengkap seorang pelanggan untuk bulan berjalan — satu sumber untuk
// halaman Tagihan, bot WA, ringkasan harian, pengingat, dan broadcast.
type custState struct {
	Status     string    // lunas | kurang | tunggakan | ditunda | belum | telat | lewat | isolir | nonaktif
	Due        time.Time // jatuh tempo bulan ini
	Short      float64   // kekurangan bayar bulan ini (status kurang)
	Arrears    []string  // bulan tunggakan sebelum bulan ini
	ArrearsAmt float64
	Owed       float64 // total yang belum dibayar sampai saat ini
}

func custStatus(c *store.Customer, paid, def map[string]bool, paidAmt float64, now time.Time, grace int) custState {
	st, due := billStatus(c, paid, def, now, grace)
	am, extra := arrears(c, paid, def, now)
	cs := custState{Status: st, Due: due, Arrears: am, ArrearsAmt: extra}
	switch {
	case !c.Active:
		cs.Status = "nonaktif"
	case st == "lunas" && c.Fee > 0 && paidAmt < c.Fee:
		cs.Status, cs.Short = "kurang", c.Fee-paidAmt
		cs.Owed = cs.Short + extra
	case st == "lunas" && len(am) > 0:
		cs.Status, cs.Owed = "tunggakan", extra
	case st == "lunas":
	default:
		cs.Owed = c.Fee + extra
	}
	return cs
}

// unpaid: status yang berarti masih ada yang harus dibayar.
func (cs custState) unpaid() bool { return cs.Status != "lunas" && cs.Status != "nonaktif" }

var statusLabels = map[string]string{
	"lunas": "Lunas", "kurang": "Kurang bayar", "tunggakan": "Ada tunggakan", "ditunda": "Ditunda", "belum": "Belum bayar",
	"telat": "Telat", "lewat": "Lewat toleransi", "isolir": "Diisolir", "nonaktif": "Nonaktif",
}

func statusLabel(st string) string {
	if l, ok := statusLabels[st]; ok {
		return l
	}
	return st
}

func findSecret(c ros.Client, name string) (ros.Item, error) {
	l, err := c.Print("/ppp/secret", map[string]string{"name": name})
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, fmt.Errorf("secret %s tidak ada di router", name)
	}
	return l[0], nil
}

func kickPPP(c ros.Client, name string) {
	if a, err := c.Print("/ppp/active", map[string]string{"name": name}, ".id"); err == nil {
		for _, x := range a {
			c.Remove("/ppp/active", x[".id"])
		}
	}
}

// hotspotUser mencari akun voucher bulanan di /ip/hotspot/user.
func hotspotUser(c ros.Client, name string) (ros.Item, error) {
	l, err := c.Print("/ip/hotspot/user", map[string]string{"name": name}, ".id", "name", "profile", "disabled", "comment")
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, fmt.Errorf("user hotspot %s tidak ada di router", name)
	}
	return l[0], nil
}

// setHotspotUser: aktif/nonaktifkan akun voucher bulanan (isolir) dan putuskan sesinya.
func setHotspotUser(c ros.Client, name string, disabled bool) error {
	u, err := hotspotUser(c, name)
	if err != nil {
		return err
	}
	v := "no"
	if disabled {
		v = "yes"
	}
	if err := c.Set("/ip/hotspot/user", u[".id"], map[string]string{"disabled": v}); err != nil {
		return err
	}
	if disabled {
		if a, err := c.Print("/ip/hotspot/active", map[string]string{"user": name}, ".id"); err == nil {
			for _, x := range a {
				c.Remove("/ip/hotspot/active", x[".id"])
			}
		}
	}
	return nil
}

func (s *Server) isolate(c ros.Client, cfg store.BillingConfig, cu *store.Customer) error {
	if cu.IsHotspot() { // akun voucher: dinonaktifkan
		if err := setHotspotUser(c, cu.Secret, true); err != nil {
			return err
		}
		cu.Isolated = true
		return s.st.SaveCustomer(cu)
	}
	sec, err := findSecret(c, cu.Secret)
	if err != nil {
		return err
	}
	if cfg.Mode == "disable" {
		err = c.Set("/ppp/secret", sec[".id"], map[string]string{"disabled": "yes"})
	} else {
		if sec["profile"] != cfg.IsolirProfile {
			cu.OrigProfile = sec["profile"]
		}
		err = c.Set("/ppp/secret", sec[".id"], map[string]string{"profile": cfg.IsolirProfile})
	}
	if err != nil {
		return err
	}
	kickPPP(c, cu.Secret)
	cu.Isolated = true
	return s.st.SaveCustomer(cu)
}

func (s *Server) restore(c ros.Client, cu *store.Customer) error {
	if cu.IsHotspot() {
		if err := setHotspotUser(c, cu.Secret, false); err != nil {
			return err
		}
		cu.Isolated = false
		return s.st.SaveCustomer(cu)
	}
	sec, err := findSecret(c, cu.Secret)
	if err != nil {
		return err
	}
	a := map[string]string{"disabled": "no"}
	if cu.OrigProfile != "" {
		a["profile"] = cu.OrigProfile
	}
	if err := c.Set("/ppp/secret", sec[".id"], a); err != nil {
		return err
	}
	kickPPP(c, cu.Secret)
	cu.Isolated = false
	return s.st.SaveCustomer(cu)
}

// checkBilling: isolir pelanggan yang lewat toleransi, buka yang sudah lunas. Mengembalikan ringkasan.
func (s *Server) checkBilling(rt *store.Router, c ros.Client) (isolated, restored int, errs []string) {
	cfg := s.st.BillingConfig(rt.ID)
	now := s.rnow(rt, c)
	paid := s.st.PaidPeriods(rt.ID)
	def := s.st.Deferrals(rt.ID)
	for _, cu := range s.st.Customers(rt.ID) {
		if !cu.Active {
			continue
		}
		st, _ := billStatus(cu, paid[cu.Secret], def[cu.Secret], now, cfg.Grace)
		am, _ := arrears(cu, paid[cu.Secret], def[cu.Secret], now)
		overDefer := cfg.DeferIsolate && len(am) >= max(cfg.MaxDefer, 1) // mis. 2 bulan ditunda + bulan ini lewat = 3 bulan
		switch {
		case st == "lewat" && (cfg.AutoIsolate || overDefer):
			if err := s.isolate(c, cfg, cu); err != nil {
				errs = append(errs, cu.Secret+": "+err.Error())
			} else {
				isolated++
			}
		case cu.Isolated && paid[cu.Secret][now.Format("2006-01")] && len(am) == 0:
			if err := s.restore(c, cu); err != nil {
				errs = append(errs, cu.Secret+": "+err.Error())
			} else {
				restored++
			}
		}
	}
	return
}

// billingWorker menjalankan pemeriksaan otomatis tiap 10 menit untuk router yang mengaktifkan isolir otomatis.
func (s *Server) billingWorker() {
	time.Sleep(time.Minute)
	for {
		rs, _ := s.st.Routers()
		for _, rt := range rs {
			cfg := s.st.BillingConfig(rt.ID)
			if (!cfg.AutoIsolate && !cfg.RemindAuto && !cfg.DeferIsolate) || len(s.st.Customers(rt.ID)) == 0 {
				continue
			}
			c, release, err := s.pool.acquire(rt)
			if err != nil {
				log.Printf("tagihan %s: %v", rt.Session, err)
				continue
			}
			iso, res, errs := s.checkBilling(rt, c)
			jobs := s.planReminders(rt, c)
			release() // jangan tahan koneksi router selama jeda kirim WA
			sent := s.sendReminders(rt, jobs)
			if iso+res+sent > 0 || len(errs) > 0 {
				log.Printf("tagihan %s: %d diisolir, %d dibuka, %d pengingat WA, galat: %v", rt.Session, iso, res, sent, errs)
			}
		}
		time.Sleep(10 * time.Minute)
	}
}

// ---------- halaman ----------

type billRow struct {
	Name, Profile, Service, Comment string
	Online, Disabled                bool
	Cust                            *store.Customer
	Status                          string
	Due                             string
	LastPaid                        string
	PaidUntil                       string
	Bill                            float64 // tagihan bulan ini (biaya + tunggakan yang ditunda)
	Arrears                         string  // bulan yang ditunda & belum dibayar, mis. "November 2026"
	Deferred                        bool    // bulan ini ditunda
	ArrearsN                        int     // jumlah bulan tunggakan tunda
	NextName, NextDue               string  // tagihan berikutnya: bulan & jatuh tempo
	NextAmount                      float64 // termasuk tunggakan yang ditunda
	NextArrears                     string  // bulan tunggakan yang ikut ditagih
	Short                           float64 // kekurangan bayar bulan ini
	LastPaidAt, LastPaidFor         string  // tanggal bayar terakhir & untuk bulan apa
	WA                              string
}

var monthID = []string{"Januari", "Februari", "Maret", "April", "Mei", "Juni", "Juli", "Agustus", "September", "Oktober", "November", "Desember"}

func waLink(phone, tpl, name, month, fee, due string) string {
	p := reDigit.ReplaceAllString(phone, "")
	if strings.HasPrefix(p, "0") {
		p = "62" + p[1:]
	}
	if p == "" {
		return ""
	}
	msg := strings.NewReplacer("{nama}", name, "{bulan}", month, "{tagihan}", fee, "{jatuh_tempo}", due).Replace(tpl)
	return "https://wa.me/" + p + "?text=" + url.QueryEscape(msg)
}

func (s *Server) billing(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	secrets, err := c.Print("/ppp/secret", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	online := map[string]bool{}
	if act, err := c.Print("/ppp/active", nil, "name"); err == nil {
		for _, a := range act {
			online[a["name"]] = true
		}
	}
	cfg := s.st.BillingConfig(rt.ID)
	custs := s.st.Customers(rt.ID)
	// akun voucher bulanan (user hotspot) ikut ditampilkan sebagai pelanggan
	var hsNames []string
	for n, cu := range custs {
		if cu.IsHotspot() {
			hsNames = append(hsNames, n)
		}
	}
	if len(hsNames) > 0 {
		sort.Strings(hsNames)
		hsOnline := map[string]bool{}
		if act, err := c.Print("/ip/hotspot/active", nil, "user"); err == nil {
			for _, a := range act {
				hsOnline[a["user"]] = true
			}
		}
		for _, n := range hsNames {
			it := ros.Item{"name": n, "service": "voucher", "profile": "?", "comment": "user hotspot tidak ditemukan di router"}
			if u, err := hotspotUser(c, n); err == nil {
				it = ros.Item{"name": n, "service": "voucher", "profile": u["profile"], "comment": u["comment"], "disabled": u["disabled"]}
			}
			secrets = append(secrets, it)
			online[n] = hsOnline[n]
		}
	}
	paid := s.st.PaidPeriods(rt.ID)
	def := s.st.Deferrals(rt.ID)
	now := s.rnow(rt, c)
	period := now.Format("2006-01")
	monthName := monthID[now.Month()-1] + " " + strconv.Itoa(now.Year())
	var rows []billRow
	var expect, got, owed float64
	lastPay := s.st.LastPayments(rt.ID)
	paidNow := s.st.PaidAmounts(rt.ID, period) // jumlah dibayar per pelanggan untuk periode ini
	for _, v := range paidNow {
		got += v
	}
	counts := map[string]int{}
	for _, sc := range secrets {
		row := billRow{Name: sc["name"], Profile: sc["profile"], Service: sc["service"], Comment: sc["comment"],
			Online: online[sc["name"]], Disabled: sc["disabled"] == "true" || sc["disabled"] == "yes"}
		if cu := custs[sc["name"]]; cu != nil {
			row.Cust = cu
			cs := custStatus(cu, paid[cu.Secret], def[cu.Secret], paidNow[cu.Secret], now, cfg.Grace)
			st := cs.Status
			row.Due, row.Status, row.Short = cs.Due.Format("02/01"), st, cs.Short
			var periods []string
			for p := range paid[cu.Secret] {
				periods = append(periods, p)
			}
			sort.Strings(periods)
			if len(periods) > 0 {
				row.LastPaid = periods[len(periods)-1]
			}
			if lp, ok := lastPay[cu.Secret]; ok {
				if t := paidLocal(lp.PaidAt); !t.IsZero() {
					row.LastPaidAt = t.In(now.Location()).Format("02/01/2006")
				}
				row.LastPaidFor = periodShort(lp.Period)
			}
			if until := firstUnpaid(paid[cu.Secret], period); until > addMonths(period, 1) {
				row.PaidUntil = periodShort(addMonths(until, -1)) // dibayar di muka sampai bulan ini
			}
			np, na, nd := nextBill(cu, paid[cu.Secret], def[cu.Secret], now)
			row.NextName, row.NextAmount, row.NextDue = periodShort(np), na, nd.Format("02/01")
			if npt, err := time.ParseInLocation("2006-01", np, now.Location()); err == nil {
				if nam, _ := arrears(cu, paid[cu.Secret], def[cu.Secret], npt); len(nam) > 0 {
					short := make([]string, len(nam))
					for i, m := range nam {
						short[i] = periodShort(m)
					}
					row.NextArrears = strings.Join(short, ", ")
				}
			}
			am, extra := cs.Arrears, cs.ArrearsAmt
			counts[st]++
			row.Bill, row.Arrears, row.Deferred, row.ArrearsN = cu.Fee+extra, periodRange(am), st == "ditunda", len(am)
			if len(am) > 1 {
				row.Arrears = strings.Join(mapNames(am), ", ")
			}
			if cu.Active && st != "ditunda" {
				expect += row.Bill
			}
			owed += cs.Owed
			if cs.unpaid() && st != "ditunda" {
				row.WA = waLink(cu.Phone, cfg.WATemplate, sc["name"], monthName, fmtMoney(rt.Currency, cs.Owed), cs.Due.Format("02/01/2006"))
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return (rows[i].Cust != nil) && (rows[j].Cust == nil) // pelanggan terdaftar di atas
	})
	// grafik 12 bulan
	inc := s.st.MonthlyBillingIncome(rt.ID)
	chart := chartData{}
	for i := 11; i >= 0; i-- {
		m := time.Date(now.Year(), now.Month()-time.Month(i), 1, 0, 0, 0, 0, time.Local)
		chart.Labels = append(chart.Labels, m.Format("Jan06"))
		chart.Values = append(chart.Values, inc[m.Format("2006-01")])
	}
	charts, _ := json.Marshal(map[string]any{"billing": chart, "currency": rt.Currency})
	q := r.URL.Query()
	// default hanya pelanggan yang sedang online; ?semua=1 menampilkan semuanya
	showAll := q.Get("semua") == "1"
	offline := 0
	if !showAll {
		vis := rows[:0]
		for _, row := range rows {
			if row.Online || row.Service == "voucher" { // akun voucher bulanan selalu tampil
				vis = append(vis, row)
			} else {
				offline++
			}
		}
		rows = vis
	}
	data := map[string]any{"Bcast": s.bcastGet(rt.ID), "BcastTargets": bcastTargets, "Rows": rows, "ShowAll": showAll, "Offline": offline, "Cfg": cfg, "Period": period, "Month": monthName, "Expect": expect, "Got": got, "Owed": owed,
		"Counts": counts, "Charts": string(charts), "Profiles": nil}
	if n := q.Get("edit"); n != "" {
		cu := custs[n]
		if cu == nil {
			cu = &store.Customer{Secret: n, DueDay: 10, Active: true}
		}
		data["Edit"] = cu
		data["EditExists"] = custs[n] != nil
	}
	if n := q.Get("pay"); n != "" && custs[n] != nil {
		data["Pay"] = custs[n]
		data["PayFrom"] = firstUnpaid(paid[n], period)
		// default jumlah bulan: tunggakan yang ditunda + bulan ini (mis. bayar dobel setelah menunda)
		pm := 1
		if cu := custs[n]; cu != nil {
			am, _ := arrears(cu, paid[n], def[n], now)
			pm = len(am)
			if !paid[n][period] {
				pm++
			}
		}
		data["PayMonths"] = max(pm, 1)
		data["Today"] = time.Now().Format("2006-01-02")
	}
	if n := q.Get("history"); n != "" {
		data["HistName"] = n
		data["History"] = s.st.Payments(rt.ID, n, "")
		if cu := custs[n]; cu != nil {
			data["Ledger"] = s.customerLedger(cu, paid[n], def[n], now, cfg.Grace)
		}
	}
	profs, _ := c.Print("/ppp/profile", nil, "name")
	data["Profiles"] = profs
	data["WA"] = s.waStatus()
	data["WALogs"] = s.st.WALogs(rt.ID, 30)
	s.render(w, r, "billing", &Page{Title: "Tagihan Pelanggan", Router: rt, Active: "billing", Data: data})
}

func (s *Server) billingConfigSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	g, _ := strconv.Atoi(r.FormValue("grace"))
	if g < 0 {
		g = 0
	}
	num := func(k string, def, lo, hi int) int {
		n, err := strconv.Atoi(r.FormValue(k))
		if err != nil || n < lo || n > hi {
			return def
		}
		return n
	}
	cfg := s.st.BillingConfig(rt.ID)
	cfg.AutoIsolate, cfg.Grace, cfg.Mode = r.FormValue("auto") == "on", g, r.FormValue("mode")
	cfg.IsolirProfile, cfg.WATemplate = strings.TrimSpace(r.FormValue("isolir_profile")), strings.TrimSpace(r.FormValue("wa_template"))
	cfg.RemindAuto, cfg.RemindOnDue, cfg.ReceiptAuto = r.FormValue("remind_auto") == "on", r.FormValue("remind_on_due") == "on", r.FormValue("receipt_auto") == "on"
	cfg.RemindBefore, cfg.RemindEvery, cfg.RemindMax = num("remind_before", 0, 0, 28), num("remind_every", 0, 0, 28), num("remind_max", 3, 0, 31)
	cfg.RemindFrom, cfg.RemindTo = num("remind_from", 8, 0, 23), num("remind_to", 20, 1, 24)
	cfg.MaxDefer, cfg.DeferIsolate = num("max_defer", 2, 0, 12), r.FormValue("defer_isolate") == "on"
	if t := strings.TrimSpace(r.FormValue("receipt_template")); t != "" {
		cfg.ReceiptTemplate = t
	}
	if cfg.Mode != "disable" {
		cfg.Mode = "profile"
	}
	if (cfg.AutoIsolate || cfg.DeferIsolate) && cfg.Mode == "profile" && cfg.IsolirProfile == "" {
		s.flash(r, "Nama profile isolir wajib diisi untuk mode ganti profile.")
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	if (cfg.AutoIsolate || cfg.DeferIsolate) && cfg.Mode == "profile" {
		if l, err := c.Print("/ppp/profile", map[string]string{"name": cfg.IsolirProfile}, ".id"); err == nil && len(l) == 0 {
			s.flash(r, "⚠️ Profile PPP '"+cfg.IsolirProfile+"' belum ada di router. Buat dulu (lihat petunjuk), pengaturan tetap disimpan.")
		}
	}
	s.st.SaveBillingConfig(rt.ID, cfg)
	redirect(w, r, rpath(rt, "/billing"))
}

func (s *Server) billingCustomerSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := r.FormValue("secret")
	cu := s.st.Customers(rt.ID)[name]
	if cu == nil {
		cu = &store.Customer{RouterID: rt.ID, Secret: name}
	}
	if k := r.FormValue("kind"); k == "hotspot" || k == "ppp" {
		cu.Kind = k
	}
	if cu.IsHotspot() {
		if _, err := hotspotUser(c, name); err != nil {
			s.flash(r, "Gagal: "+err.Error()+". Tulis username voucher persis seperti di menu User Hotspot.")
			redirect(w, r, rpath(rt, "/billing"))
			return
		}
	}
	if st := strings.TrimSpace(r.FormValue("start")); st == "" {
		cu.Start = ""
	} else if _, err := time.Parse("2006-01", st); err == nil {
		cu.Start = st
	}
	cu.Fee, _ = strconv.ParseFloat(r.FormValue("fee"), 64)
	cu.DueDay, _ = strconv.Atoi(r.FormValue("due_day"))
	if cu.DueDay < 1 || cu.DueDay > 31 {
		cu.DueDay = 10
	}
	cu.Phone = strings.TrimSpace(r.FormValue("phone"))
	cu.Note = strings.TrimSpace(r.FormValue("note"))
	cu.Active = r.FormValue("active") == "on"
	if err := s.st.SaveCustomer(cu); err != nil {
		s.flash(r, "Gagal: "+err.Error())
	} else {
		s.flash(r, "Data tagihan "+name+" tersimpan.")
	}
	redirect(w, r, rpath(rt, "/billing"))
}

func (s *Server) billingCustomerDelete(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := r.FormValue("secret")
	if cu := s.st.Customers(rt.ID)[name]; cu != nil && cu.Isolated {
		s.restore(c, cu)
	}
	s.st.DeleteCustomer(rt.ID, name)
	s.flash(r, name+" dihapus dari daftar tagihan (riwayat pembayaran tetap disimpan).")
	redirect(w, r, rpath(rt, "/billing"))
}

// payResult: hasil mencatat pembayaran satu atau beberapa bulan.
type payResult struct {
	Paid, Skipped []string // periode "2026-12"
	Total         float64
	Restored      bool   // isolir dibuka
	RestoreErr    error  // gagal membuka isolir
	AutoDeferred  string // bulan berjalan otomatis ditunda karena hanya membayar sebagian tunggakan
	NextBill      float64
}

func addMonths(period string, n int) string {
	t, err := time.Parse("2006-01", period)
	if err != nil {
		return period
	}
	return t.AddDate(0, n, 0).Format("2006-01")
}

func periodName(p string) string {
	t, err := time.Parse("2006-01", p)
	if err != nil {
		return p
	}
	return monthID[t.Month()-1] + " " + strconv.Itoa(t.Year())
}

// periodShort: "Jan 2027" — untuk kolom tabel yang sempit.
func periodShort(p string) string {
	t, err := time.Parse("2006-01", p)
	if err != nil {
		return p
	}
	return monthID[t.Month()-1][:3] + " " + strconv.Itoa(t.Year())
}

// periodRange: "Januari 2027" atau "Januari 2027 – April 2027".
func periodRange(list []string) string {
	if len(list) == 0 {
		return ""
	}
	if len(list) == 1 {
		return periodName(list[0])
	}
	return periodName(list[0]) + " – " + periodName(list[len(list)-1])
}

// firstUnpaid: periode pertama mulai bulan ini yang belum dibayar (untuk bayar di muka).
func firstUnpaid(paid map[string]bool, from string) string {
	p := from
	for i := 0; i < 36 && paid[p]; i++ {
		p = addMonths(p, 1)
	}
	return p
}

// recordPayments mencatat pembayaran untuk n bulan berturut-turut mulai `from` (bulan yang sudah lunas dilewati),
// lalu mengirim SATU tanda terima dan membuka isolir bila bulan ini ikut terbayar.
func (s *Server) recordPayments(rt *store.Router, c ros.Client, cu *store.Customer, from string, months int, perMonth float64, note string, paidAt ...time.Time) (payResult, error) {
	at := ""
	if len(paidAt) > 0 && !paidAt[0].IsZero() {
		at = paidAt[0].UTC().Format("2006-01-02 15:04:05")
	}
	var res payResult
	paid := s.st.PaidPeriods(rt.ID)[cu.Secret]
	now := time.Now()
	if c != nil {
		now = s.rnow(rt, c)
	}
	before, _ := arrears(cu, paid, s.st.Deferrals(rt.ID)[cu.Secret], now)
	if months > 1 && len(before) == 0 {
		note = strings.TrimSpace(note + fmt.Sprintf(" (bayar di muka %d bulan)", months))
	}
	for i := 0; i < months; i++ {
		p := addMonths(from, i)
		if paid[p] {
			res.Skipped = append(res.Skipped, p)
			continue
		}
		if err := s.st.AddPayment(rt.ID, store.Payment{Secret: cu.Secret, Period: p, Amount: perMonth, Note: note, PaidAt: at}); err != nil {
			return res, err
		}
		res.Paid = append(res.Paid, p)
		res.Total += perMonth
	}
	if len(res.Paid) == 0 {
		return res, nil
	}
	// Pelanggan yang punya tunggakan tunda tapi hanya membayar sebagian (mis. 1 dari 2 bulan):
	// bulan berjalan otomatis ditunda lagi, selama total tunggakan masih dalam batas tunda.
	// Hanya untuk tunggakan hasil "Tunda" — tunggakan lama (sebelum aplikasi dipakai) tidak memicu tunda otomatis.
	if cur := now.Format("2006-01"); len(before) > 0 {
		allPaid, def := s.st.PaidPeriods(rt.ID)[cu.Secret], s.st.Deferrals(rt.ID)[cu.Secret]
		hadDefer := false
		for _, p := range before {
			hadDefer = hadDefer || def[p]
		}
		if hadDefer && !allPaid[cur] && !def[cur] {
			after, _ := arrears(cu, allPaid, def, now)
			if len(after)+1 <= s.st.BillingConfig(rt.ID).MaxDefer {
				if s.st.AddDeferral(rt.ID, cu.Secret, cur, "otomatis: bayar sebagian tunggakan") == nil {
					res.AutoDeferred = cur
					res.NextBill = cu.Fee * float64(len(after)+2)
				}
			}
		}
	}
	if cfg := s.st.BillingConfig(rt.ID); cfg.ReceiptAuto && cu.Phone != "" && s.wa != nil && s.wa.Connected() {
		pt, _ := time.Parse("2006-01", res.Paid[0])
		text := billMsg(cfg.ReceiptTemplate, rt, cu, pt, dueDate(pt, cu.DueDay), res.Total)
		if len(res.Paid) > 1 {
			text = strings.ReplaceAll(text, periodName(res.Paid[0]), periodRange(res.Paid))
		}
		go func(rt store.Router, cu store.Customer, period string) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			s.sendBill(ctx, &rt, &cu, "terima", period, text)
		}(*rt, *cu, res.Paid[0])
	}
	if cu.Isolated && c != nil {
		now := s.rnow(rt, c)
		allPaid := s.st.PaidPeriods(rt.ID)[cu.Secret]
		if am, _ := arrears(cu, allPaid, s.st.Deferrals(rt.ID)[cu.Secret], now); allPaid[now.Format("2006-01")] && len(am) == 0 {
			if err := s.restore(c, cu); err != nil {
				res.RestoreErr = err
			} else {
				res.Restored = true
			}
		}
	}
	return res, nil
}

func (s *Server) billingPay(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := r.FormValue("secret")
	cu := s.st.Customers(rt.ID)[name]
	period := r.FormValue("period")
	amount, err := strconv.ParseFloat(r.FormValue("amount"), 64)
	months, _ := strconv.Atoi(r.FormValue("months"))
	if months < 1 {
		months = 1
	}
	if _, perr := time.Parse("2006-01", period); cu == nil || perr != nil || err != nil || amount < 0 || months > 24 {
		s.flash(r, "Data pembayaran tidak valid.")
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	var paidAt time.Time
	if d := r.FormValue("paid_on"); d != "" {
		if t, err := time.ParseInLocation("2006-01-02", d, time.Local); err == nil && t.Format("2006-01-02") != time.Now().Format("2006-01-02") {
			paidAt = t.Add(12 * time.Hour) // pembayaran lama: tanggal asli (jam 12.00)
		}
	}
	res, err := s.recordPayments(rt, c, cu, period, months, amount, r.FormValue("note"), paidAt)
	if err != nil {
		s.flash(r, "Gagal: "+err.Error())
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	var msg string
	switch {
	case len(res.Paid) == 0:
		msg = fmt.Sprintf("%s: semua periode yang dipilih sudah lunas, tidak ada yang dicatat.", name)
	default:
		msg = fmt.Sprintf("Pembayaran %s untuk %s (%d bulan) sebesar %s tercatat.", name, periodRange(res.Paid), len(res.Paid), fmtMoney(rt.Currency, res.Total))
	}
	if len(res.Skipped) > 0 {
		msg += fmt.Sprintf(" Dilewati karena sudah lunas: %s.", strings.Join(res.Skipped, ", "))
	}
	if res.AutoDeferred != "" {
		msg += fmt.Sprintf(" Masih ada sisa tunggakan, jadi %s otomatis ditunda lagi (ditagih %s di %s).",
			periodName(res.AutoDeferred), fmtMoney(rt.Currency, res.NextBill), periodName(addMonths(res.AutoDeferred, 1)))
	}
	if res.Restored {
		msg += " Isolir dibuka."
	} else if res.RestoreErr != nil {
		msg += " Gagal membuka isolir: " + res.RestoreErr.Error()
	}
	if cfg := s.st.BillingConfig(rt.ID); len(res.Paid) > 0 && cfg.ReceiptAuto && cu.Phone != "" && s.wa != nil && s.wa.Connected() {
		msg += " Tanda terima dikirim via WhatsApp."
	}
	s.flash(r, msg)
	redirect(w, r, rpath(rt, "/billing"))
}

// billingDefer: pelanggan minta menunda pembayaran bulan ini (dibayar bersama bulan depan).
func (s *Server) billingDefer(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := r.FormValue("secret")
	cu := s.st.Customers(rt.ID)[name]
	period := s.rnow(rt, c).Format("2006-01")
	if cu == nil {
		s.flash(r, "Pelanggan belum diatur.")
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	if r.FormValue("undo") == "1" {
		s.st.DeleteDeferral(rt.ID, name, period)
		s.flash(r, "Penundaan "+name+" untuk "+periodName(period)+" dibatalkan.")
	} else if s.st.PaidPeriods(rt.ID)[name][period] {
		s.flash(r, name+" sudah lunas bulan ini, tidak perlu ditunda.")
	} else if am, _ := arrears(cu, s.st.PaidPeriods(rt.ID)[name], s.st.Deferrals(rt.ID)[name], s.rnow(rt, c)); len(am) >= s.st.BillingConfig(rt.ID).MaxDefer {
		s.flash(r, fmt.Sprintf("%s sudah menunda %d bulan (%s) — batas maksimal. Tagihan bulan ini %s harus dibayar.",
			name, len(am), strings.Join(mapNames(am), ", "), fmtMoney(rt.Currency, cu.Fee*float64(len(am)+1))))
	} else {
		s.st.AddDeferral(rt.ID, name, period, strings.TrimSpace(r.FormValue("note")))
		am, _ := arrears(cu, s.st.PaidPeriods(rt.ID)[name], s.st.Deferrals(rt.ID)[name], s.rnow(rt, c))
		s.flash(r, fmt.Sprintf("Tagihan %s bulan %s ditunda: tidak diingatkan/diisolir, dan ditagihkan bersama bulan %s (%s).",
			name, periodName(period), periodName(addMonths(period, 1)), fmtMoney(rt.Currency, cu.Fee*float64(len(am)+2))))
	}
	redirect(w, r, rpath(rt, "/billing"))
}

func (s *Server) billingPaymentDelete(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	s.st.DeletePayment(rt.ID, id)
	redirect(w, r, rpath(rt, "/billing?history="+url.QueryEscape(r.FormValue("secret"))))
}

func (s *Server) billingAction(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	cfg := s.st.BillingConfig(rt.ID)
	var err error
	msg := ""
	switch r.FormValue("act") {
	case "isolate", "restore":
		cu := s.st.Customers(rt.ID)[r.FormValue("secret")]
		if cu == nil {
			err = fmt.Errorf("pelanggan belum diatur")
		} else if r.FormValue("act") == "isolate" {
			if cfg.Mode == "profile" && cfg.IsolirProfile == "" {
				err = fmt.Errorf("profile isolir belum diatur")
			} else if err = s.isolate(c, cfg, cu); err == nil {
				msg = cu.Secret + " diisolir."
			}
		} else if err = s.restore(c, cu); err == nil {
			msg = "Isolir " + cu.Secret + " dibuka."
		}
	case "check":
		iso, res, errs := s.checkBilling(rt, c)
		msg = fmt.Sprintf("Pemeriksaan selesai: %d diisolir, %d dibuka.", iso, res)
		if !cfg.AutoIsolate {
			msg += " (Isolir otomatis nonaktif — hanya membuka yang sudah lunas.)"
		}
		if len(errs) > 0 {
			msg += " Galat: " + strings.Join(errs, "; ")
		}
	}
	if err != nil {
		msg = "Gagal: " + err.Error()
	}
	s.flash(r, msg)
	redirect(w, r, rpath(rt, "/billing"))
}
