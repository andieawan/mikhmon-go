package web

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Perintah bot WA untuk mengelola PPPoE (khusus nomor admin).

// botConfirm: perintah berbahaya menunggu balasan "<perintah> <nama> ya" dalam 1 menit.
func (s *Server) botConfirm(from, key string, args []string) (confirmed bool) {
	s.bot.mu.Lock()
	defer s.bot.mu.Unlock()
	if s.bot.pending == nil {
		s.bot.pending = map[string]time.Time{}
	}
	k := from + "|" + key
	if len(args) > 1 && strings.EqualFold(args[len(args)-1], "ya") {
		if t, ok := s.bot.pending[k]; ok && time.Since(t) < time.Minute {
			delete(s.bot.pending, k)
			return true
		}
	}
	s.bot.pending[k] = time.Now()
	return false
}

func (s *Server) botPPPCmd(from string, rt *store.Router, c ros.Client, cmd string, args []string) (string, bool) {
	need := func(n int, ex string) (string, bool) {
		if len(args) < n {
			return "Contoh: *" + ex + "*", true
		}
		return "", false
	}
	secret := func(name string) (ros.Item, string) {
		sec, err := findSecret(c, name)
		if err != nil {
			return nil, "Secret PPPoE *" + name + "* tidak ditemukan."
		}
		return sec, ""
	}
	switch cmd {
	case "paket", "profile", "profil":
		if len(args) == 0 { // daftar paket + jumlah pelanggan
			profs, err := c.Print("/ppp/profile", nil, "name", "rate-limit")
			if err != nil {
				return "Gagal: " + err.Error(), true
			}
			secs, _ := c.Print("/ppp/secret", nil, "profile")
			n := map[string]int{}
			for _, x := range secs {
				n[x["profile"]]++
			}
			var b strings.Builder
			b.WriteString("📦 *Paket PPPoE*")
			for _, p := range profs {
				fmt.Fprintf(&b, "\n• %s", p["name"])
				if p["rate-limit"] != "" {
					fmt.Fprintf(&b, " — %s", p["rate-limit"])
				}
				fmt.Fprintf(&b, " (%d pelanggan)", n[p["name"]])
			}
			b.WriteString("\nGanti paket: *paket <nama> <paket>*")
			return b.String(), true
		}
		if m, ok := need(2, "paket budi 10M"); ok {
			return m, true
		}
		sec, e := secret(args[0])
		if e != "" {
			return e, true
		}
		if l, _ := c.Print("/ppp/profile", map[string]string{"name": args[1]}, "name"); len(l) == 0 {
			return "Paket *" + args[1] + "* tidak ada. Ketik *paket* untuk melihat daftar.", true
		}
		cfg := s.st.BillingConfig(rt.ID)
		if cu := s.st.Customers(rt.ID)[args[0]]; cu != nil && cu.Isolated && cfg.Mode != "disable" {
			cu.OrigProfile = args[1] // sedang diisolir: paket baru dipakai saat dibuka
			s.st.SaveCustomer(cu)
			return fmt.Sprintf("✅ Paket *%s* dicatat jadi *%s*. Pelanggan sedang diisolir — paket baru aktif saat isolir dibuka.", args[0], args[1]), true
		}
		if err := c.Set("/ppp/secret", sec[".id"], map[string]string{"profile": args[1]}); err != nil {
			return "Gagal: " + err.Error(), true
		}
		kickPPP(c, args[0])
		return fmt.Sprintf("✅ Paket *%s*: %s → *%s*. Sesi diputus supaya paket baru langsung berlaku.", args[0], sec["profile"], args[1]), true

	case "tambah", "add":
		if m, ok := need(3, "tambah budi rahasia123 10M [150000] [08123456789]"); ok {
			return m + "\n(username, password, paket, biaya/bulan opsional, nomor WA opsional)", true
		}
		name, pass, prof := args[0], args[1], args[2]
		if l, _ := c.Print("/ppp/secret", map[string]string{"name": name}, "name"); len(l) > 0 {
			return "Username *" + name + "* sudah ada.", true
		}
		if l, _ := c.Print("/ppp/profile", map[string]string{"name": prof}, "name"); len(l) == 0 {
			return "Paket *" + prof + "* tidak ada. Ketik *paket* untuk melihat daftar.", true
		}
		if _, err := c.Add("/ppp/secret", map[string]string{"name": name, "password": pass, "profile": prof, "service": "pppoe"}); err != nil {
			return "Router menolak: " + err.Error(), true
		}
		msg := fmt.Sprintf("✅ Secret PPPoE *%s* dibuat (paket %s).", name, prof)
		if len(args) > 3 {
			fee, err := strconv.ParseFloat(strings.NewReplacer(".", "", ",", "").Replace(args[3]), 64)
			if err == nil && fee >= 0 {
				now := s.rnow(rt, c)
				day := min(now.Day(), 28)
				cu := &store.Customer{RouterID: rt.ID, Secret: name, Fee: fee, DueDay: day, Active: true, Kind: "ppp", Start: now.Format("2006-01")}
				if len(args) > 4 {
					cu.Phone = args[4]
				}
				if s.st.SaveCustomer(cu) == nil {
					msg += fmt.Sprintf("\n🧾 Tagihan %s/bulan, jatuh tempo tiap tanggal %d.", fmtMoney(rt.Currency, fee), day)
				}
			}
		}
		return msg, true

	case "hapus", "delete":
		if m, ok := need(1, "hapus budi"); ok {
			return m, true
		}
		sec, e := secret(args[0])
		if e != "" {
			return e, true
		}
		if !s.botConfirm(from, "hapus "+args[0], args) {
			return fmt.Sprintf("⚠️ Yakin hapus secret PPPoE *%s*? Pelanggan tidak bisa tersambung lagi.\nBalas *hapus %s ya* dalam 1 menit.", args[0], args[0]), true
		}
		kickPPP(c, args[0])
		if err := c.Remove("/ppp/secret", sec[".id"]); err != nil {
			return "Gagal: " + err.Error(), true
		}
		msg := "🗑️ Secret *" + args[0] + "* dihapus."
		if cu := s.st.Customers(rt.ID)[args[0]]; cu != nil && cu.Active {
			cu.Active = false
			s.st.SaveCustomer(cu)
			msg += " Data tagihannya disimpan tapi dinonaktifkan (riwayat pembayaran tetap ada)."
		}
		return msg, true

	case "nonaktif", "disable", "aktifkan", "enable":
		if m, ok := need(1, cmd+" budi"); ok {
			return m, true
		}
		sec, e := secret(args[0])
		if e != "" {
			return e, true
		}
		off := cmd == "nonaktif" || cmd == "disable"
		v := map[bool]string{true: "yes", false: "no"}[off]
		if err := c.Set("/ppp/secret", sec[".id"], map[string]string{"disabled": v}); err != nil {
			return "Gagal: " + err.Error(), true
		}
		if off {
			kickPPP(c, args[0])
			return "⛔ Secret *" + args[0] + "* dinonaktifkan dan sesinya diputus.", true
		}
		return "✅ Secret *" + args[0] + "* diaktifkan.", true

	case "password", "pass", "sandi":
		if m, ok := need(2, "password budi sandiBaru123"); ok {
			return m, true
		}
		sec, e := secret(args[0])
		if e != "" {
			return e, true
		}
		if err := c.Set("/ppp/secret", sec[".id"], map[string]string{"password": args[1]}); err != nil {
			return "Gagal: " + err.Error(), true
		}
		kickPPP(c, args[0])
		return "🔑 Password *" + args[0] + "* diganti. Sesi diputus — perangkat pelanggan perlu password baru.", true

	case "isolir", "buka", "bukaisolir":
		if m, ok := need(1, cmd+" budi"); ok {
			return m, true
		}
		cu := s.st.Customers(rt.ID)[args[0]]
		if cu == nil {
			return "*" + args[0] + "* belum terdaftar di Tagihan. Pakai *nonaktif " + args[0] + "* untuk memutus aksesnya.", true
		}
		if cmd == "isolir" {
			if err := s.isolate(c, s.st.BillingConfig(rt.ID), cu); err != nil {
				return "Gagal mengisolir: " + err.Error(), true
			}
			return "🚫 *" + args[0] + "* diisolir.", true
		}
		if err := s.restore(c, cu); err != nil {
			return "Gagal membuka isolir: " + err.Error(), true
		}
		return "✅ Isolir *" + args[0] + "* dibuka.", true

	case "tes", "test", "ping", "speedtest":
		if m, ok := need(1, "tes budi"); ok {
			return m, true
		}
		return s.botPPPTest(rt, c, args[0]), true

	case "kuota", "pemakaian":
		now := s.rnow(rt, c)
		month := now.Format("2006-01")
		list := s.st.UsageMonth(rt.ID, month)
		if len(args) > 0 {
			for _, u := range list {
				if strings.EqualFold(u.Secret, args[0]) {
					return fmt.Sprintf("📊 Pemakaian *%s* bulan ini: %s (download %s, upload %s).", u.Secret,
						fmtBytes(strconv.FormatInt(u.Up+u.Down, 10)), fmtBytes(strconv.FormatInt(u.Down, 10)), fmtBytes(strconv.FormatInt(u.Up, 10))), true
				}
			}
			return "Belum ada data pemakaian *" + args[0] + "* bulan ini.", true
		}
		if len(list) == 0 {
			return "Belum ada data pemakaian bulan ini.", true
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Up+list[i].Down > list[j].Up+list[j].Down })
		var b strings.Builder
		b.WriteString("📊 *Pemakaian terbesar bulan ini*")
		for i, u := range list {
			if i == 10 {
				break
			}
			fmt.Fprintf(&b, "\n%d. %s — %s", i+1, u.Secret, fmtBytes(strconv.FormatInt(u.Up+u.Down, 10)))
		}
		return b.String(), true
	}
	return "", false
}
