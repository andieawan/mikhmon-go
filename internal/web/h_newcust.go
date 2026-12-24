package web

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Tambah pelanggan PPPoE dalam satu form: PPP secret di router + data tagihan (+ bayar pertama, + WA sambutan).

type newCustForm struct {
	Name, Password, Profile, Service, Remote, Local string
	Note, Phone, Start                              string
	Fee                                             string
	DueDay                                          int
	PaidNow, SendWA                                 bool
	Err                                             string
}

func (s *Server) newCustPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	now := s.rnow(rt, c)
	f := newCustForm{Service: "pppoe", DueDay: now.Day(), Start: now.Format("2006-01"), Password: randStr("abcdefghjkmnpqrstuvwxyz23456789", 8), SendWA: true}
	if f.DueDay > 28 {
		f.DueDay = 28
	}
	s.renderNewCust(w, r, rt, c, f)
}

func (s *Server) renderNewCust(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client, f newCustForm) {
	profs, _ := c.Print("/ppp/profile", nil, "name")
	// biaya yang paling sering dipakai per profile, untuk isian otomatis
	secs, _ := c.Print("/ppp/secret", nil, "name", "profile")
	custs := s.st.Customers(rt.ID)
	count := map[string]map[float64]int{}
	for _, sc := range secs {
		if cu := custs[sc["name"]]; cu != nil && cu.Fee > 0 && !cu.IsHotspot() {
			if count[sc["profile"]] == nil {
				count[sc["profile"]] = map[float64]int{}
			}
			count[sc["profile"]][cu.Fee]++
		}
	}
	fees := map[string]float64{}
	for p, m := range count {
		best, n := 0.0, 0
		for fee, k := range m {
			if k > n || (k == n && fee > best) {
				best, n = fee, k
			}
		}
		fees[p] = best
	}
	var names []string
	for _, p := range profs {
		names = append(names, p["name"])
	}
	sort.Strings(names)
	waOK := s.wa != nil && s.wa.Connected()
	s.render(w, r, "billing_new", &Page{Title: "Pelanggan PPPoE Baru", Router: rt, Active: "billing", Data: map[string]any{
		"F": f, "Profiles": names, "Fees": fees, "WAOK": waOK, "Isolir": s.st.BillingConfig(rt.ID).IsolirProfile,
	}})
}

func (s *Server) newCustSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	f := newCustForm{
		Name: strings.TrimSpace(r.FormValue("name")), Password: r.FormValue("password"), Profile: r.FormValue("profile"),
		Service: r.FormValue("service"), Remote: strings.TrimSpace(r.FormValue("remote")), Local: strings.TrimSpace(r.FormValue("local")),
		Note: strings.TrimSpace(r.FormValue("note")), Phone: strings.TrimSpace(r.FormValue("phone")), Start: r.FormValue("start"),
		Fee: r.FormValue("fee"), PaidNow: r.FormValue("paid") == "1", SendWA: r.FormValue("sendwa") == "1",
	}
	f.DueDay, _ = strconv.Atoi(r.FormValue("due_day"))
	fee, ferr := strconv.ParseFloat(f.Fee, 64)
	switch {
	case f.Name == "" || strings.ContainsAny(f.Name, " \t"):
		f.Err = "Username wajib diisi dan tanpa spasi."
	case f.Password == "":
		f.Err = "Password wajib diisi."
	case f.Profile == "":
		f.Err = "Pilih profile."
	case ferr != nil || fee < 0:
		f.Err = "Biaya per bulan tidak valid."
	case f.DueDay < 1 || f.DueDay > 31:
		f.Err = "Tanggal jatuh tempo harus 1–31."
	}
	if _, err := time.Parse("2006-01", f.Start); f.Err == "" && err != nil {
		f.Err = "Bulan mulai ditagih tidak valid."
	}
	if f.Err == "" {
		if l, _ := c.Print("/ppp/secret", map[string]string{"name": f.Name}, "name"); len(l) > 0 {
			f.Err = "Username " + f.Name + " sudah ada di PPP Secrets."
		} else if cu := s.st.Customers(rt.ID)[f.Name]; cu != nil {
			f.Err = "Nama " + f.Name + " sudah terdaftar di Tagihan."
		}
	}
	if f.Err != "" {
		s.renderNewCust(w, r, rt, c, f)
		return
	}
	if f.Service == "" {
		f.Service = "pppoe"
	}
	a := map[string]string{"name": f.Name, "password": f.Password, "profile": f.Profile, "service": f.Service}
	if f.Note != "" {
		a["comment"] = f.Note
	}
	if f.Remote != "" {
		a["remote-address"] = f.Remote
	}
	if f.Local != "" {
		a["local-address"] = f.Local
	}
	if _, err := c.Add("/ppp/secret", a); err != nil {
		f.Err = "Router menolak membuat secret: " + err.Error()
		s.renderNewCust(w, r, rt, c, f)
		return
	}
	cu := &store.Customer{RouterID: rt.ID, Secret: f.Name, Fee: fee, DueDay: f.DueDay, Phone: f.Phone, Note: f.Note, Active: true, Kind: "ppp", Start: f.Start}
	if err := s.st.SaveCustomer(cu); err != nil {
		s.flash(r, "Secret dibuat, tapi data tagihan gagal disimpan: "+err.Error()+". Atur lewat tombol Atur tagihan.")
		redirect(w, r, rpath(rt, "/billing?semua=1"))
		return
	}
	msg := "Pelanggan " + f.Name + " ditambahkan (secret PPPoE + tagihan)."
	if f.PaidNow && fee > 0 {
		now := s.rnow(rt, c)
		if _, err := s.recordPayments(rt, c, cu, now.Format("2006-01"), 1, fee, "pembayaran pertama", now); err != nil {
			msg += " Pembayaran pertama gagal dicatat: " + err.Error()
		} else {
			msg += " Pembayaran bulan ini dicatat."
		}
	}
	if f.SendWA && f.Phone != "" && s.wa != nil && s.wa.Connected() {
		text := fmt.Sprintf("Selamat datang di *%s*%s 🙏\n\nAkun internet Anda:\n• Username: *%s*\n• Password: *%s*\n• Paket: %s\n• Biaya: %s/bulan, jatuh tempo tiap tanggal %d\n\nSimpan pesan ini. Hubungi kami di nomor ini bila ada kendala.",
			rt.HotspotNameOr(), noteName(f.Note), f.Name, f.Password, f.Profile, fmtMoney(rt.Currency, fee), f.DueDay)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			s.sendBill(ctx, rt, cu, "sambutan", "", text)
		}()
		msg += " Info akun dikirim ke WA " + f.Phone + "."
	}
	s.flash(r, msg)
	redirect(w, r, rpath(rt, "/billing?semua=1"))
}

func noteName(n string) string {
	if n == "" {
		return ""
	}
	return ", " + n
}
