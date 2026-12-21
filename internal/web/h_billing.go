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

// billStatus: lunas | isolir | lewat (harus diisolir) | telat | belum
func billStatus(c *store.Customer, paid map[string]bool, now time.Time, grace int) (string, time.Time) {
	due := dueDate(now, c.DueDay)
	switch {
	case paid[now.Format("2006-01")]:
		return "lunas", due
	case c.Isolated:
		return "isolir", due
	case !now.Before(due.AddDate(0, 0, grace+1)):
		return "lewat", due
	case !now.Before(due.AddDate(0, 0, 1)):
		return "telat", due
	}
	return "belum", due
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

func (s *Server) isolate(c ros.Client, cfg store.BillingConfig, cu *store.Customer) error {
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
	for _, cu := range s.st.Customers(rt.ID) {
		if !cu.Active {
			continue
		}
		st, _ := billStatus(cu, paid[cu.Secret], now, cfg.Grace)
		switch {
		case st == "lewat" && cfg.AutoIsolate:
			if err := s.isolate(c, cfg, cu); err != nil {
				errs = append(errs, cu.Secret+": "+err.Error())
			} else {
				isolated++
			}
		case cu.Isolated && paid[cu.Secret][now.Format("2006-01")]:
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
			if (!cfg.AutoIsolate && !cfg.RemindAuto) || len(s.st.Customers(rt.ID)) == 0 {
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
	paid := s.st.PaidPeriods(rt.ID)
	now := s.rnow(rt, c)
	period := now.Format("2006-01")
	monthName := monthID[now.Month()-1] + " " + strconv.Itoa(now.Year())
	var rows []billRow
	var expect, got float64
	counts := map[string]int{}
	for _, sc := range secrets {
		row := billRow{Name: sc["name"], Profile: sc["profile"], Service: sc["service"], Comment: sc["comment"],
			Online: online[sc["name"]], Disabled: sc["disabled"] == "true" || sc["disabled"] == "yes"}
		if cu := custs[sc["name"]]; cu != nil {
			row.Cust = cu
			st, due := billStatus(cu, paid[cu.Secret], now, cfg.Grace)
			row.Due = due.Format("02/01")
			if !cu.Active {
				st = "nonaktif"
			}
			row.Status = st
			counts[st]++
			var periods []string
			for p := range paid[cu.Secret] {
				periods = append(periods, p)
			}
			sort.Strings(periods)
			if len(periods) > 0 {
				row.LastPaid = periods[len(periods)-1]
			}
			if cu.Active {
				expect += cu.Fee
			}
			if st != "lunas" && st != "nonaktif" {
				row.WA = waLink(cu.Phone, cfg.WATemplate, sc["name"], monthName, fmtMoney(rt.Currency, cu.Fee), due.Format("02/01/2006"))
			}
		}
		rows = append(rows, row)
	}
	for _, p := range s.st.Payments(rt.ID, "", period) {
		got += p.Amount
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
			if row.Online {
				vis = append(vis, row)
			} else {
				offline++
			}
		}
		rows = vis
	}
	data := map[string]any{"Rows": rows, "ShowAll": showAll, "Offline": offline, "Cfg": cfg, "Period": period, "Month": monthName, "Expect": expect, "Got": got,
		"Counts": counts, "Charts": string(charts), "Profiles": nil}
	if n := q.Get("edit"); n != "" {
		cu := custs[n]
		if cu == nil {
			cu = &store.Customer{Secret: n, DueDay: 10, Active: true}
		}
		data["Edit"] = cu
	}
	if n := q.Get("pay"); n != "" && custs[n] != nil {
		data["Pay"] = custs[n]
	}
	if n := q.Get("history"); n != "" {
		data["HistName"] = n
		data["History"] = s.st.Payments(rt.ID, n, "")
	}
	profs, _ := c.Print("/ppp/profile", nil, "name")
	data["Profiles"] = profs
	data["WA"] = s.waStatus()
	data["WALogs"] = s.st.WALogs(rt.ID, 30)
	s.render(w, r, "billing", &Page{Title: "Tagihan PPPoE", Router: rt, Active: "billing", Data: data})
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
	if t := strings.TrimSpace(r.FormValue("receipt_template")); t != "" {
		cfg.ReceiptTemplate = t
	}
	if cfg.Mode != "disable" {
		cfg.Mode = "profile"
	}
	if cfg.AutoIsolate && cfg.Mode == "profile" && cfg.IsolirProfile == "" {
		s.flash(r, "Nama profile isolir wajib diisi untuk mode ganti profile.")
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	if cfg.AutoIsolate && cfg.Mode == "profile" {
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

func (s *Server) billingPay(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := r.FormValue("secret")
	cu := s.st.Customers(rt.ID)[name]
	period := r.FormValue("period")
	amount, err := strconv.ParseFloat(r.FormValue("amount"), 64)
	if cu == nil || len(period) != 7 || err != nil || amount < 0 {
		s.flash(r, "Data pembayaran tidak valid.")
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	if err := s.st.AddPayment(rt.ID, store.Payment{Secret: name, Period: period, Amount: amount, Note: strings.TrimSpace(r.FormValue("note"))}); err != nil {
		s.flash(r, "Gagal: "+err.Error())
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	msg := fmt.Sprintf("Pembayaran %s periode %s sebesar %s tercatat.", name, period, fmtMoney(rt.Currency, amount))
	if cfg := s.st.BillingConfig(rt.ID); cfg.ReceiptAuto && cu.Phone != "" && s.wa != nil && s.wa.Connected() {
		pt, _ := time.Parse("2006-01", period)
		text := billMsg(cfg.ReceiptTemplate, rt, cu, pt, dueDate(pt, cu.DueDay), amount)
		go func(rt store.Router, cu store.Customer) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			s.sendBill(ctx, &rt, &cu, "terima", period, text)
		}(*rt, *cu)
		msg += " Tanda terima dikirim via WhatsApp."
	}
	if cu.Isolated && period == s.rnow(rt, c).Format("2006-01") {
		if err := s.restore(c, cu); err != nil {
			msg += " Gagal membuka isolir: " + err.Error()
		} else {
			msg += " Isolir dibuka."
		}
	}
	s.flash(r, msg)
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
