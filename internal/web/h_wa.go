package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
	"mikhmon-go/internal/wa"
)

// Messenger: WhatsApp Web tertanam (lihat package wa). Antarmuka agar bisa diganti tiruan di tes.
type Messenger interface {
	Status() wa.Status
	Login() error
	PairCode(phone string) (string, error)
	Logout() error
	Connected() bool
	Send(ctx context.Context, phone, text string) error
}

// SetMessenger memasang WhatsApp (boleh nil bila gagal dibuka).
func (s *Server) SetMessenger(m Messenger) {
	s.wa = m
	if h, ok := m.(interface {
		SetHandler(func(from, text string) string)
	}); ok {
		h.SetHandler(s.handleBot)
	}
}

func (s *Server) waStatus() wa.Status {
	if s.wa == nil {
		return wa.Status{State: "off", Error: "Modul WhatsApp tidak aktif."}
	}
	return s.wa.Status()
}

// ---------- halaman WhatsApp ----------

func (s *Server) waPage(w http.ResponseWriter, r *http.Request) {
	routers, _ := s.st.Routers()
	names := map[int64]string{}
	for _, rt := range routers {
		names[rt.ID] = rt.Session
	}
	s.render(w, r, "wa", &Page{Title: "WhatsApp", Active: "wa", Data: map[string]any{
		"St": s.waStatus(), "Logs": s.st.WALogs(0, 100), "Names": names, "Code": r.URL.Query().Get("code"), "Bot": s.st.BotConfig(), "Inbox": s.botInboxList(),
	}})
}

func (s *Server) waStatusJSON(w http.ResponseWriter, r *http.Request) {
	st := s.waStatus()
	writeJSON(w, map[string]any{"state": st.State, "phone": st.Phone, "name": st.Name, "error": st.Error, "qr": st.QR != ""})
}

func (s *Server) waQR(w http.ResponseWriter, r *http.Request) {
	st := s.waStatus()
	if st.QR == "" {
		http.NotFound(w, r)
		return
	}
	png, err := qrcode.Encode(st.QR, qrcode.Medium, 320)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(png)
}

func (s *Server) waAction(w http.ResponseWriter, r *http.Request) {
	if s.wa == nil {
		s.flash(r, "Modul WhatsApp tidak aktif.")
		redirect(w, r, "/wa")
		return
	}
	to := "/wa"
	switch r.FormValue("act") {
	case "connect":
		if err := s.wa.Login(); err != nil {
			s.flash(r, "Gagal memulai: "+err.Error())
		}
	case "pair":
		code, err := s.wa.PairCode(r.FormValue("phone"))
		if err != nil {
			s.flash(r, "Gagal membuat kode: "+err.Error())
		} else {
			to = "/wa?code=" + code
		}
	case "logout":
		if err := s.wa.Logout(); err != nil {
			s.flash(r, "Sesi dihapus (logout di server WA gagal: "+err.Error()+")")
		} else {
			s.flash(r, "WhatsApp diputus. Hapus juga dari HP: Perangkat tertaut.")
		}
	case "test":
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		phone, text := r.FormValue("phone"), r.FormValue("text")
		err := s.wa.Send(ctx, phone, text)
		s.logWA(0, "", "", "tes", phone, err)
		if err != nil {
			s.flash(r, "Gagal kirim: "+err.Error())
		} else {
			s.flash(r, "Pesan tes terkirim ke "+wa.NormalizePhone(phone)+".")
		}
	}
	redirect(w, r, to)
}

func (s *Server) logWA(routerID int64, secret, period, kind, phone string, err error) {
	l := store.WALog{RouterID: routerID, Secret: secret, Period: period, Kind: kind, Phone: wa.NormalizePhone(phone), Status: "ok"}
	if err != nil {
		l.Status, l.Error = "gagal", err.Error()
	}
	// hari dicatat menurut jam router (sama dengan pengecekan "sudah dikirim hari ini")
	now := time.Now()
	if v, ok := s.cache.get(rkey(&store.Router{ID: routerID}, "clockoff")); ok {
		now = now.Add(v.(time.Duration))
	}
	s.st.AddWALog(l, now.Format("2006-01-02"))
}

// ---------- pesan tagihan ----------

func custName(cu *store.Customer) string {
	if strings.TrimSpace(cu.Note) != "" {
		return strings.TrimSpace(cu.Note)
	}
	return cu.Secret
}

func billMsg(tpl string, rt *store.Router, cu *store.Customer, period time.Time, due time.Time, amount float64) string {
	return strings.NewReplacer(
		"{nama}", custName(cu), "{user}", cu.Secret,
		"{bulan}", monthID[period.Month()-1]+" "+strconv.Itoa(period.Year()),
		"{tagihan}", fmtMoney(rt.Currency, cu.Fee), "{jumlah}", fmtMoney(rt.Currency, amount),
		"{jatuh_tempo}", due.Format("02/01/2006"),
	).Replace(tpl)
}

// sendBill mengirim satu pesan tagihan dan mencatatnya.
func (s *Server) sendBill(ctx context.Context, rt *store.Router, cu *store.Customer, kind, period, text string) error {
	if s.wa == nil || !s.wa.Connected() {
		return fmt.Errorf("WhatsApp belum terhubung (menu WhatsApp)")
	}
	if strings.TrimSpace(cu.Phone) == "" {
		return fmt.Errorf("%s belum punya nomor WA", cu.Secret)
	}
	err := s.wa.Send(ctx, cu.Phone, text)
	s.logWA(rt.ID, cu.Secret, period, kind, cu.Phone, err)
	return err
}

func (s *Server) billingWA(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	cfg := s.st.BillingConfig(rt.ID)
	now := s.rnow(rt, c)
	if r.FormValue("all") == "1" {
		var list []*store.Customer
		paid := s.st.PaidPeriods(rt.ID)
		def := s.st.Deferrals(rt.ID)
		amts := s.st.PaidAmounts(rt.ID, now.Format("2006-01"))
		for _, cu := range s.st.Customers(rt.ID) {
			cs := custStatus(cu, paid[cu.Secret], def[cu.Secret], amts[cu.Secret], now, cfg.Grace)
			if cs.unpaid() && cs.Status != "ditunda" && cu.Phone != "" {
				cp := *cu
				cp.Fee = cs.Owed // nominal di pesan = sisa yang harus dibayar
				list = append(list, &cp)
			}
		}
		if s.wa == nil || !s.wa.Connected() {
			s.flash(r, "WhatsApp belum terhubung. Buka menu WhatsApp lalu scan QR.")
		} else {
			go func(rt store.Router) { // dikirim bertahap di latar belakang (ada jeda antar pesan)
				for _, cu := range list {
					due := dueDate(now, cu.DueDay)
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
					s.sendBill(ctx, &rt, cu, "manual", now.Format("2006-01"), billMsg(cfg.WATemplate, &rt, cu, now, due, cu.Fee))
					cancel()
				}
			}(*rt)
			s.flash(r, fmt.Sprintf("%d pengingat masuk antrean, dikirim bertahap (jeda ±10 detik). Lihat log di bawah.", len(list)))
		}
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	cu := s.st.Customers(rt.ID)[r.FormValue("secret")]
	if cu == nil {
		s.flash(r, "Pelanggan belum diatur.")
		redirect(w, r, rpath(rt, "/billing"))
		return
	}
	cu = billFor(cu, s.st.PaidPeriods(rt.ID)[cu.Secret], s.st.Deferrals(rt.ID)[cu.Secret], now)
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	err := s.sendBill(ctx, rt, cu, "manual", now.Format("2006-01"), billMsg(cfg.WATemplate, rt, cu, now, dueDate(now, cu.DueDay), cu.Fee))
	if err != nil {
		s.flash(r, "Gagal kirim WA: "+err.Error())
	} else {
		s.flash(r, "Pengingat terkirim ke "+cu.Secret+".")
	}
	redirect(w, r, rpath(rt, "/billing"))
}

// remindDue: apakah hari ini jadwal pengingat (H-n, hari H, atau tiap n hari setelah lewat).
func remindDue(cfg store.BillingConfig, daysToDue int, sentAfter int) (bool, string) {
	switch {
	case cfg.RemindBefore > 0 && daysToDue == cfg.RemindBefore:
		return true, "sebelum"
	case cfg.RemindOnDue && daysToDue == 0:
		return true, "hari-h"
	case daysToDue < 0 && cfg.RemindEvery > 0 && (-daysToDue)%cfg.RemindEvery == 0 && (cfg.RemindMax == 0 || sentAfter < cfg.RemindMax):
		return true, "lewat"
	}
	return false, ""
}

type reminderJob struct {
	cu         *store.Customer
	kind, text string
	period     string
}

// planReminders menyusun pengingat yang jatuh jadwal hari ini (butuh koneksi router hanya untuk jam).
func (s *Server) planReminders(rt *store.Router, c ros.Client) []reminderJob {
	cfg := s.st.BillingConfig(rt.ID)
	if !cfg.RemindAuto || s.wa == nil || !s.wa.Connected() {
		return nil
	}
	now := s.rnow(rt, c)
	if h := now.Hour(); h < cfg.RemindFrom || h >= cfg.RemindTo {
		return nil
	}
	period, day := now.Format("2006-01"), now.Format("2006-01-02")
	paid := s.st.PaidPeriods(rt.ID)
	def := s.st.Deferrals(rt.ID)
	amts := s.st.PaidAmounts(rt.ID, period)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var jobs []reminderJob
	for _, cu := range s.st.Customers(rt.ID) {
		cs := custStatus(cu, paid[cu.Secret], def[cu.Secret], amts[cu.Secret], now, cfg.Grace)
		if cu.Phone == "" || !cs.unpaid() || cs.Status == "ditunda" {
			continue // lunas, nonaktif, atau bulan ini ditunda atas permintaan pelanggan
		}
		bill := *cu
		bill.Fee = cs.Owed // termasuk kekurangan bayar & tunggakan
		due := cs.Due
		days := int(due.Sub(today).Hours() / 24)
		ok, kind := remindDue(cfg, days, s.st.WASentCount(rt.ID, cu.Secret, period, "lewat", ""))
		if !ok || s.st.WASentCount(rt.ID, cu.Secret, period, kind, day) > 0 {
			continue
		}
		jobs = append(jobs, reminderJob{cu: cu, kind: kind, period: period, text: billMsg(cfg.WATemplate, rt, &bill, now, due, bill.Fee)})
	}
	return jobs
}

// sendReminders mengirim pengingat; dipanggil SETELAH koneksi router dilepas (tiap pesan berjeda 6–15 detik).
func (s *Server) sendReminders(rt *store.Router, jobs []reminderJob) (sent int) {
	for _, j := range jobs {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		if err := s.sendBill(ctx, rt, j.cu, j.kind, j.period, j.text); err == nil {
			sent++
		} else {
			log.Printf("pengingat WA %s/%s: %v", rt.Session, j.cu.Secret, err)
		}
		cancel()
	}
	return sent
}

// runReminders: rencana + kirim (dipakai tes).
func (s *Server) runReminders(rt *store.Router, c ros.Client) int {
	return s.sendReminders(rt, s.planReminders(rt, c))
}
