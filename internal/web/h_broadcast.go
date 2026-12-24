package web

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Broadcast WA ke pelanggan (berjalan di latar belakang, jeda antar pesan diatur pengirim WA).

type bcastRun struct {
	Running             bool
	Total, Sent, Failed int
	Target, Started     string
	Done                string
	Errors              []string
}

var bcast = struct {
	sync.Mutex
	runs map[int64]*bcastRun
}{runs: map[int64]*bcastRun{}}

func bcastGet(id int64) bcastRun {
	bcast.Lock()
	defer bcast.Unlock()
	if r := bcast.runs[id]; r != nil {
		c := *r
		c.Errors = append([]string(nil), r.Errors...)
		return c
	}
	return bcastRun{}
}

var bcastTargets = []struct{ Key, Name string }{
	{"all", "Semua pelanggan aktif"},
	{"ppp", "Pelanggan PPPoE"},
	{"hotspot", "Akun voucher bulanan"},
	{"unpaid", "Belum lunas bulan ini (termasuk ditunda & tunggakan)"},
	{"isolir", "Sedang diisolir"},
	{"down", "PPPoE yang sedang putus (menurut pemantauan gangguan)"},
}

// bcastRecipients memilih pelanggan sesuai target; hanya yang aktif dan punya nomor WA.
func (s *Server) bcastRecipients(rt *store.Router, target string, now time.Time) []*store.Customer {
	cfg := s.st.BillingConfig(rt.ID)
	paid, def := s.st.PaidPeriods(rt.ID), s.st.Deferrals(rt.ID)
	_, down := s.monState(rt.ID).snapshot()
	var out []*store.Customer
	for _, cu := range s.st.Customers(rt.ID) {
		if !cu.Active || strings.TrimSpace(cu.Phone) == "" {
			continue
		}
		ok := false
		switch target {
		case "all":
			ok = true
		case "ppp":
			ok = !cu.IsHotspot()
		case "hotspot":
			ok = cu.IsHotspot()
		case "unpaid":
			st, _ := billStatus(cu, paid[cu.Secret], def[cu.Secret], now, cfg.Grace)
			am, _ := arrears(cu, paid[cu.Secret], def[cu.Secret], now)
			ok = st != "lunas" || len(am) > 0
		case "isolir":
			ok = cu.Isolated
		case "down":
			_, ok = down[cu.Secret]
		}
		if ok {
			out = append(out, cu)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Secret < out[j].Secret })
	return out
}

// bcastText mengisi {nama}, {user}, {tagihan}, {bulan}, {tempo}.
func (s *Server) bcastText(rt *store.Router, cu *store.Customer, tpl string, now time.Time) string {
	paid, def := s.st.PaidPeriods(rt.ID), s.st.Deferrals(rt.ID)
	np, amt, due := nextBill(cu, paid[cu.Secret], def[cu.Secret], now)
	name := cu.Note
	if name == "" {
		name = cu.Secret
	}
	return strings.NewReplacer("{nama}", name, "{user}", cu.Secret, "{tagihan}", fmtMoney(rt.Currency, amt),
		"{bulan}", periodName(np), "{tempo}", due.Format("02/01/2006")).Replace(tpl)
}

func (s *Server) broadcastStart(w http.ResponseWriter, r *http.Request, rt *store.Router, _ ros.Client) {
	back := rpath(rt, "/billing#bcast")
	text := strings.TrimSpace(r.FormValue("text"))
	target := r.FormValue("target")
	if text == "" && r.FormValue("preview") != "1" {
		s.flash(r, "Isi pesan broadcast masih kosong.")
		redirect(w, r, back)
		return
	}
	now := s.localNow(rt)
	list := s.bcastRecipients(rt, target, now)
	if r.FormValue("preview") == "1" {
		names := make([]string, 0, len(list))
		for _, cu := range list {
			names = append(names, cu.Secret)
		}
		sample := ""
		if len(list) > 0 {
			sample = s.bcastText(rt, list[0], text, now)
		}
		writeJSON(w, map[string]any{"count": len(list), "names": names, "sample": sample})
		return
	}
	if s.wa == nil || !s.wa.Connected() {
		s.flash(r, "WhatsApp belum terhubung (menu WhatsApp).")
		redirect(w, r, back)
		return
	}
	if len(list) == 0 {
		s.flash(r, "Tidak ada pelanggan (aktif & punya nomor WA) untuk target ini.")
		redirect(w, r, back)
		return
	}
	bcast.Lock()
	if cur := bcast.runs[rt.ID]; cur != nil && cur.Running {
		bcast.Unlock()
		s.flash(r, "Broadcast sebelumnya masih berjalan.")
		redirect(w, r, back)
		return
	}
	run := &bcastRun{Running: true, Total: len(list), Target: target, Started: time.Now().Format("15:04")}
	bcast.runs[rt.ID] = run
	bcast.Unlock()
	go func() {
		for _, cu := range list {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			err := s.sendBill(ctx, rt, cu, "broadcast", "", s.bcastText(rt, cu, text, now))
			cancel()
			bcast.Lock()
			if err != nil {
				run.Failed++
				if len(run.Errors) < 20 {
					run.Errors = append(run.Errors, cu.Secret+": "+err.Error())
				}
			} else {
				run.Sent++
			}
			bcast.Unlock()
		}
		bcast.Lock()
		run.Running, run.Done = false, time.Now().Format("15:04")
		bcast.Unlock()
		log.Printf("broadcast %s: %d terkirim, %d gagal", rt.Session, run.Sent, run.Failed)
	}()
	s.flash(r, fmt.Sprintf("Broadcast dimulai ke %d pelanggan. Pesan dikirim bergantian dengan jeda supaya nomor tidak diblokir.", len(list)))
	redirect(w, r, back)
}

func (s *Server) broadcastStatus(w http.ResponseWriter, r *http.Request, rt *store.Router, _ ros.Client) {
	writeJSON(w, bcastGet(rt.ID))
}
