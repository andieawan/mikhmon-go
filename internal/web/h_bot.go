package web

import (
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
	"mikhmon-go/internal/wa"
)

// ---------- bot WhatsApp: kirim perintah ke nomor WA aplikasi, router menjawab ----------

type botState struct {
	mu       sync.Mutex
	router   map[string]int64     // router pilihan tiap pengirim
	rebootAt map[string]time.Time // menunggu konfirmasi reboot
	pending  map[string]time.Time // perintah lain yang menunggu konfirmasi (mis. hapus secret)
}

const botAdminMenu = `🤖 *Go-Router — perintah admin*
• *status* — kondisi router
• *ppp* — PPPoE online & yang putus
• *cek <nama>* — detail user PPPoE/hotspot
• *aktif* — user hotspot yang sedang online
• *voucher <profile> [jumlah]* — buat voucher (maks 20)
• *penjualan* — pendapatan (voucher + tagihan)
• *tagihan* — pelanggan belum bayar
• *bayar <nama> [nominal] [4bln]* — catat pembayaran (bisa di muka)
• *tunda <nama>* — tunda tagihan bulan ini ke bulan depan
• *kick <nama>* — putuskan sesi hotspot/PPPoE
*PPPoE*
• *paket* — daftar paket · *paket <nama> <paket>* — ganti paket
• *tambah <user> <pass> <paket> [biaya] [no WA]* — secret baru
• *nonaktif <nama>* / *aktifkan <nama>*
• *password <nama> <baru>* — ganti password
• *isolir <nama>* / *buka <nama>* — isolir manual
• *tes <nama>* — cek koneksi (online, ping, trafik)
• *kuota [nama]* — pemakaian bulan ini
• *hapus <nama>* — hapus secret (perlu konfirmasi)
*Router*
• *reboot* — restart router (perlu konfirmasi)
• *router* / *pakai <nama router>* — pilih router`

const botCustMenu = `🤖 *Layanan otomatis*
• *tagihan* — cek tagihan internet Anda
• *status* — cek koneksi internet Anda`

func (s *Server) botRouterFor(from string, routers []*store.Router) *store.Router {
	s.bot.mu.Lock()
	id := s.bot.router[from]
	s.bot.mu.Unlock()
	for _, rt := range routers {
		if rt.ID == id {
			return rt
		}
	}
	if len(routers) > 0 {
		return routers[0]
	}
	return nil
}

func isAdmin(cfg store.BotConfig, from string) bool {
	for _, p := range splitList(cfg.Admins) {
		if wa.NormalizePhone(p) == from {
			return true
		}
	}
	return false
}

type custRef struct {
	rt *store.Router
	cu *store.Customer
}

// botCustomers: semua pelanggan Tagihan dengan nomor ini (satu nomor bisa punya beberapa sambungan).
func (s *Server) botCustomers(from string, routers []*store.Router) []custRef {
	var out []custRef
	for _, rt := range routers {
		for _, cu := range s.st.Customers(rt.ID) {
			if cu.Active && cu.Phone != "" && wa.NormalizePhone(cu.Phone) == from {
				out = append(out, custRef{rt, cu})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].cu.Secret < out[j].cu.Secret })
	return out
}

// handleBot: titik masuk dari wa.Manager. Pengirim tak dikenal tidak dibalas.
// botIn: pesan masuk terakhir ke bot beserta alasannya (untuk diagnosis di halaman WhatsApp).
type botIn struct{ At, From, Text, Result string }

func (s *Server) noteBot(from, text, result string) {
	if len(text) > 40 {
		text = text[:40] + "…"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.botInbox = append([]botIn{{time.Now().Format("02/01 15:04:05"), from, text, result}}, s.botInbox...)
	if len(s.botInbox) > 15 {
		s.botInbox = s.botInbox[:15]
	}
}

func (s *Server) botInboxList() []botIn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]botIn(nil), s.botInbox...)
}

func (s *Server) handleBot(from, text string) string {
	cfg := s.st.BotConfig()
	if !cfg.Enabled {
		s.noteBot(from, text, "diabaikan: bot belum diaktifkan")
		return ""
	}
	if strings.HasPrefix(from, "lid:") {
		s.noteBot(from, text, "diabaikan: nomor pengirim tersembunyi (LID) dan belum bisa dikenali — kirim ulang setelah nomor ini pernah dichat dari WA bot, atau simpan kontaknya")
		return ""
	}
	routers, _ := s.st.Routers()
	f := strings.Fields(strings.TrimLeft(strings.TrimSpace(text), "/!#."))
	if len(f) == 0 {
		return ""
	}
	cmd, args := strings.ToLower(f[0]), f[1:]
	var reply string
	switch {
	case isAdmin(cfg, from):
		reply = s.botAdmin(cfg, from, cmd, args, routers)
	case cfg.Customers:
		var parts []string
		for _, x := range s.botCustomers(from, routers) {
			if r := s.botCust(x.rt, x.cu, cmd); r != "" && (len(parts) == 0 || r != botCustMenu) {
				parts = append(parts, r)
			}
		}
		reply = strings.Join(parts, "\n\n")
	}
	switch {
	case reply != "":
		s.logWA(0, "", "", "bot:"+cmd, from, nil)
		s.noteBot(from, text, "dibalas")
	case isAdmin(cfg, from):
		s.noteBot(from, text, "admin, tapi perintah tidak dikenali")
	case !cfg.Customers:
		s.noteBot(from, text, "diabaikan: bukan nomor admin")
	default:
		s.noteBot(from, text, "diabaikan: bukan nomor admin / pelanggan terdaftar")
	}
	return reply
}

func (s *Server) botCust(rt *store.Router, cu *store.Customer, cmd string) string {
	switch cmd {
	case "tagihan", "bayar", "cek":
		cfg := s.st.BillingConfig(rt.ID)
		now := time.Now()
		if c, rel, err := s.pool.acquire(rt); err == nil {
			now = s.rnow(rt, c)
			rel()
		}
		paid := s.st.PaidPeriods(rt.ID)[cu.Secret]
		def := s.st.Deferrals(rt.ID)[cu.Secret]
		cs := custStatus(cu, paid, def, s.st.PaidAmounts(rt.ID, now.Format("2006-01"))[cu.Secret], now, cfg.Grace)
		st, due := cs.Status, cs.Due
		bulan := monthID[now.Month()-1] + " " + strconv.Itoa(now.Year())
		switch st {
		case "kurang":
			return fmt.Sprintf("Halo %s, pembayaran bulan %s masih *kurang %s*%s. Total yang perlu dibayar: *%s*.", custName(cu), bulan,
				fmtMoney(rt.Currency, cs.Short), arrearsNote(cs), fmtMoney(rt.Currency, cs.Owed))
		case "tunggakan":
			return fmt.Sprintf("Halo %s, tagihan bulan %s sudah lunas, tapi masih ada tunggakan %s sebesar *%s*.", custName(cu), bulan,
				strings.Join(mapNames(cs.Arrears), ", "), fmtMoney(rt.Currency, cs.Owed))
		}
		if st == "lunas" {
			return fmt.Sprintf("Halo %s, tagihan internet bulan %s sudah *LUNAS*. Terima kasih 🙏", custName(cu), bulan)
		}
		if st == "ditunda" {
			nx := now.AddDate(0, 1, 0)
			return fmt.Sprintf("Halo %s, tagihan bulan %s *ditunda* sesuai permintaan dan akan ditagihkan bersama bulan %s sebesar *%s*.",
				custName(cu), bulan, monthID[nx.Month()-1]+" "+strconv.Itoa(nx.Year()), fmtMoney(rt.Currency, cu.Fee*2))
		}
		msg := fmt.Sprintf("Halo %s, tagihan internet bulan %s sebesar *%s*, jatuh tempo %s.", custName(cu), bulan, fmtMoney(rt.Currency, cs.Owed), due.Format("02/01/2006"))
		if len(cs.Arrears) > 0 {
			msg += " (sudah termasuk tunggakan " + strings.Join(mapNames(cs.Arrears), ", ") + ")"
		}
		if st == "lewat" {
			msg += " Tagihan sudah *lewat jatuh tempo*."
		}
		return msg
	case "status", "koneksi", "internet":
		c, rel, err := s.pool.acquire(rt)
		if err != nil {
			return "Maaf, sistem sedang tidak bisa memeriksa jaringan. Teknisi kami sudah dikabari otomatis jika ada gangguan."
		}
		defer rel()
		act, _ := c.Print("/ppp/active", map[string]string{"name": cu.Secret}, "uptime", "address")
		if cu.IsHotspot() {
			act, _ = c.Print("/ip/hotspot/active", map[string]string{"user": cu.Secret}, "uptime", "address")
		}
		if len(act) > 0 {
			return fmt.Sprintf("✅ Koneksi internet %s *tersambung* sejak %s yang lalu.", custName(cu), act[0]["uptime"])
		}
		return fmt.Sprintf("⚠️ Koneksi internet %s saat ini *tidak tersambung* ke server. Coba matikan-nyalakan modem/router di rumah 1 menit. Jika masih terputus, balas pesan ini.", custName(cu))
	case "menu", "help", "bantuan", "halo", "hai", "p":
		return botCustMenu
	}
	return ""
}

func (s *Server) botAdmin(cfg store.BotConfig, from, cmd string, args []string, routers []*store.Router) string {
	switch cmd {
	case "menu", "help", "bantuan", "?":
		return botAdminMenu
	case "router", "routers":
		cur := s.botRouterFor(from, routers)
		var b strings.Builder
		b.WriteString("📡 *Router terdaftar*\n")
		for _, rt := range routers {
			mark := "•"
			if cur != nil && rt.ID == cur.ID {
				mark = "▶"
			}
			fmt.Fprintf(&b, "%s %s\n", mark, rt.Session)
		}
		b.WriteString("Ganti dengan: *pakai <nama>*")
		return b.String()
	case "pakai", "use":
		if len(args) == 0 {
			return "Contoh: *pakai rizky*"
		}
		for _, rt := range routers {
			if strings.EqualFold(rt.Session, args[0]) {
				s.bot.mu.Lock()
				s.bot.router[from] = rt.ID
				s.bot.mu.Unlock()
				return "✅ Router aktif: *" + rt.Session + "*"
			}
		}
		return "Router tidak ditemukan. Ketik *router* untuk daftar."
	}
	rt := s.botRouterFor(from, routers)
	if rt == nil {
		return "Belum ada router terdaftar di Go-Router."
	}
	c, rel, err := s.pool.acquire(rt)
	if err != nil {
		return fmt.Sprintf("🔴 Router *%s* tidak bisa dihubungi: %v", rt.Session, err)
	}
	defer rel()
	head := ""
	if len(routers) > 1 {
		head = "[" + rt.Session + "] "
	}
	out := s.botAdminCmd(cfg, from, rt, c, cmd, args)
	if out == "" {
		return "Perintah tidak dikenal. Ketik *menu*."
	}
	return head + out
}

func (s *Server) botAdminCmd(cfg store.BotConfig, from string, rt *store.Router, c ros.Client, cmd string, args []string) string {
	arg := strings.Join(args, " ")
	switch cmd {
	case "status", "info":
		st, err := s.collectStats(rt, c)
		if err != nil {
			return "Gagal membaca status: " + err.Error()
		}
		return fmt.Sprintf("📡 *%s* (%s, RouterOS %s)\n• Uptime: %s\n• CPU: %s%% · RAM bebas: %s\n• Hotspot aktif: %d dari %d user\n• PPPoE online: %d dari %d\n• Voucher hari ini: %d (%s) · bulan ini: %s",
			rt.Session, st.Board, st.Version, st.Uptime, st.CPU, st.FreeMem, st.HSActive, st.HSUsers, st.PPPActive, st.PPPSecrets,
			st.SoldToday, fmtMoney(rt.Currency, st.IncomeToday), fmtMoney(rt.Currency, st.IncomeMonth))

	case "ppp", "pppoe":
		sec, err := c.Print("/ppp/secret", nil, "name", "disabled")
		if err != nil {
			return "Gagal: " + err.Error()
		}
		act, _ := c.Print("/ppp/active", nil, "name")
		on := map[string]bool{}
		for _, a := range act {
			on[a["name"]] = true
		}
		var off []string
		total := 0
		for _, x := range sec {
			if x["disabled"] == "true" {
				continue
			}
			total++
			if !on[x["name"]] {
				off = append(off, x["name"])
			}
		}
		msg := fmt.Sprintf("🌐 PPPoE online *%d* dari %d.", total-len(off), total)
		if len(off) > 0 {
			msg += "\nTidak tersambung: " + names(off)
		}
		if _, dm := s.monState(rt.ID).snapshot(); len(dm) > 0 {
			var dl []string
			for n, at := range dm {
				dl = append(dl, n+" "+durID(time.Since(at)))
			}
			msg += "\nPutus sejak dipantau: " + names(dl)
		}
		return msg

	case "cek":
		if arg == "" {
			return "Contoh: *cek budi*"
		}
		return s.botCheckUser(rt, c, args[0])

	case "aktif", "online":
		act, err := c.Print("/ip/hotspot/active", nil, "user", "address", "uptime")
		if err != nil {
			return "Gagal: " + err.Error()
		}
		if len(act) == 0 {
			return "Tidak ada user hotspot yang online."
		}
		var b strings.Builder
		fmt.Fprintf(&b, "📶 Hotspot online: *%d*\n", len(act))
		for i, a := range act {
			if i == 25 {
				fmt.Fprintf(&b, "… dan %d lainnya", len(act)-25)
				break
			}
			fmt.Fprintf(&b, "• %s — %s (%s)\n", a["user"], a["address"], a["uptime"])
		}
		return strings.TrimRight(b.String(), "\n")

	case "voucher", "vc":
		return s.botVoucher(rt, c, args)

	case "penjualan", "laporan", "jual":
		st, err := s.collectStats(rt, c)
		if err != nil {
			return "Gagal: " + err.Error()
		}
		cur := rt.Currency
		return fmt.Sprintf("💰 *Pendapatan %s*\n*Hari ini:* %s\n• Voucher: %d terjual, %s\n• Tagihan PPPoE: %s\n• Voucher bulanan: %s\n*Bulan ini:* %s\n• Voucher: %d terjual, %s\n• Tagihan PPPoE: %s\n• Voucher bulanan: %s",
			rt.Session, fmtMoney(cur, st.TotalToday), st.SoldToday, fmtMoney(cur, st.IncomeToday), fmtMoney(cur, st.PPPToday), fmtMoney(cur, st.VMToday),
			fmtMoney(cur, st.TotalMonth), st.SoldMonth, fmtMoney(cur, st.IncomeMonth), fmtMoney(cur, st.PPPMonth), fmtMoney(cur, st.VMMonth))

	case "tagihan":
		cust := s.st.Customers(rt.ID)
		if len(cust) == 0 {
			return "Belum ada pelanggan di menu Tagihan."
		}
		bc := s.st.BillingConfig(rt.ID)
		now := s.rnow(rt, c)
		paid := s.st.PaidPeriods(rt.ID)
		def := s.st.Deferrals(rt.ID)
		amts := s.st.PaidAmounts(rt.ID, now.Format("2006-01"))
		var late, unpaid, deferred, partial []string
		var sum float64
		for _, cu := range cust {
			cs := custStatus(cu, paid[cu.Secret], def[cu.Secret], amts[cu.Secret], now, bc.Grace)
			switch cs.Status {
			case "lunas", "nonaktif":
				continue
			case "ditunda":
				deferred = append(deferred, cu.Secret)
				continue
			case "lewat":
				late = append(late, cu.Secret)
			case "kurang", "tunggakan":
				partial = append(partial, cu.Secret)
			default:
				unpaid = append(unpaid, cu.Secret)
			}
			sum += cs.Owed
		}
		if len(late)+len(unpaid)+len(partial) == 0 {
			msg := "✅ Semua pelanggan sudah lunas bulan ini."
			if len(deferred) > 0 {
				msg += "\n• Ditunda ke bulan depan: " + names(deferred)
			}
			return msg
		}
		msg := fmt.Sprintf("🧾 *Belum bayar %s*: %d pelanggan, total %s", monthID[now.Month()-1], len(late)+len(unpaid)+len(partial), fmtMoney(rt.Currency, sum))
		if len(late) > 0 {
			msg += "\n• Lewat jatuh tempo: " + names(late)
		}
		if len(unpaid) > 0 {
			msg += "\n• Belum jatuh tempo: " + names(unpaid)
		}
		if len(partial) > 0 {
			msg += "\n• Kurang bayar / ada tunggakan: " + names(partial)
		}
		if len(deferred) > 0 {
			msg += "\n• Ditunda ke bulan depan: " + names(deferred)
		}
		return msg

	case "tunda":
		if len(args) == 0 {
			return "Contoh: *tunda budi* — tagihan bulan ini dibayar bersama bulan depan. Batalkan: *tunda budi batal*"
		}
		cu := s.st.Customers(rt.ID)[args[0]]
		if cu == nil {
			return "Pelanggan *" + args[0] + "* tidak ada di menu Tagihan."
		}
		now := s.rnow(rt, c)
		period := now.Format("2006-01")
		if len(args) > 1 && strings.EqualFold(args[1], "batal") {
			s.st.DeleteDeferral(rt.ID, cu.Secret, period)
			return "Penundaan *" + cu.Secret + "* bulan " + periodName(period) + " dibatalkan."
		}
		if s.st.PaidPeriods(rt.ID)[cu.Secret][period] {
			return cu.Secret + " sudah lunas bulan ini."
		}
		bc := s.st.BillingConfig(rt.ID)
		am, _ := arrears(cu, s.st.PaidPeriods(rt.ID)[cu.Secret], s.st.Deferrals(rt.ID)[cu.Secret], now)
		if len(am) >= bc.MaxDefer {
			return fmt.Sprintf("%s sudah menunda %d bulan (%s) — batas maksimal. Tagihan bulan ini %s harus dibayar.",
				cu.Secret, len(am), strings.Join(mapNames(am), ", "), fmtMoney(rt.Currency, cu.Fee*float64(len(am)+1)))
		}
		s.st.AddDeferral(rt.ID, cu.Secret, period, "via WhatsApp "+from)
		msg := fmt.Sprintf("⏸️ Tagihan *%s* bulan %s ditunda. Bulan %s ditagih %s.", cu.Secret, periodName(period),
			periodName(addMonths(period, 1)), fmtMoney(rt.Currency, cu.Fee*float64(len(am)+2)))
		if len(am)+1 >= bc.MaxDefer && bc.DeferIsolate {
			msg += fmt.Sprintf(" ⚠️ Ini penundaan ke-%d (batas). Jika bulan depan lewat toleransi, layanan diisolir otomatis.", len(am)+1)
		}
		return msg

	case "bayar", "lunas":
		if len(args) == 0 {
			return "Contoh: *bayar budi*, *bayar budi 150000*, atau bayar di muka *bayar budi 4bln*"
		}
		cu := s.st.Customers(rt.ID)[args[0]]
		if cu == nil {
			return "Pelanggan *" + args[0] + "* tidak ada di menu Tagihan."
		}
		amount, months, explicitMonths := cu.Fee, 1, false
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			t := strings.ToLower(rest[i])
			if m := reMonths.FindStringSubmatch(t); m != nil { // 4bln, 4x, 4bulan
				months, _ = strconv.Atoi(m[1])
				explicitMonths = true
				continue
			}
			if i+1 < len(rest) && (strings.HasPrefix(strings.ToLower(rest[i+1]), "bul") || strings.ToLower(rest[i+1]) == "bln") { // "4 bulan"
				months, _ = strconv.Atoi(t)
				explicitMonths = true
				i++
				continue
			}
			v, err := strconv.ParseFloat(reDigit.ReplaceAllString(t, ""), 64)
			if err != nil || v <= 0 {
				return "Format tidak dikenal. Contoh: *bayar budi 4bln* atau *bayar budi 150000*"
			}
			amount = v
		}
		if months < 1 || months > 24 {
			return "Jumlah bulan 1–24."
		}
		cur := s.rnow(rt, c).Format("2006-01")
		start := cur
		if am, _ := arrears(cu, s.st.PaidPeriods(rt.ID)[cu.Secret], s.st.Deferrals(rt.ID)[cu.Secret], s.rnow(rt, c)); len(am) > 0 {
			start = am[0] // ada tunggakan tunda: bayar yang paling lama dulu
		} else if explicitMonths {
			start = firstUnpaid(s.st.PaidPeriods(rt.ID)[cu.Secret], cur) // bayar di muka: lanjut dari bulan pertama yang belum lunas
		} else if s.st.PaidPeriods(rt.ID)[cu.Secret][cur] {
			return fmt.Sprintf("%s sudah tercatat lunas untuk periode ini. Untuk bayar di muka: *bayar %s 1bln*", cu.Secret, cu.Secret)
		}
		res, err := s.recordPayments(rt, c, cu, start, months, amount, "via WhatsApp "+from)
		if err != nil {
			return "Gagal mencatat: " + err.Error()
		}
		if len(res.Paid) == 0 {
			return fmt.Sprintf("%s sudah tercatat lunas untuk periode ini.", cu.Secret)
		}
		msg := fmt.Sprintf("✅ Pembayaran *%s* untuk %s sebesar %s tercatat.", cu.Secret, periodRange(res.Paid), fmtMoney(rt.Currency, res.Total))
		if res.AutoDeferred != "" {
			msg += fmt.Sprintf(" Sisa tunggakan: %s otomatis ditunda lagi, ditagih %s di %s.",
				periodName(res.AutoDeferred), fmtMoney(rt.Currency, res.NextBill), periodName(addMonths(res.AutoDeferred, 1)))
		}
		if bcfg := s.st.BillingConfig(rt.ID); bcfg.ReceiptAuto && cu.Phone != "" {
			msg += " Tanda terima dikirim ke pelanggan."
		}
		return msg

	case "kick", "putus":
		if len(args) == 0 {
			return "Contoh: *kick budi*"
		}
		n := 0
		for _, p := range []struct{ path, field string }{{"/ip/hotspot/active", "user"}, {"/ppp/active", "name"}} {
			if res, err := c.Print(p.path, map[string]string{p.field: args[0]}, ".id"); err == nil {
				for _, x := range res {
					if c.Remove(p.path, x[".id"]) == nil {
						n++
					}
				}
			}
		}
		if n == 0 {
			return "User *" + args[0] + "* tidak sedang online."
		}
		return fmt.Sprintf("✅ Sesi *%s* diputus (%d).", args[0], n)

	case "reboot", "restart":
		if !cfg.Reboot {
			return "Perintah reboot via WhatsApp dinonaktifkan (menu WhatsApp → Bot)."
		}
		s.bot.mu.Lock()
		t, pending := s.bot.rebootAt[from]
		confirm := len(args) > 0 && strings.EqualFold(args[0], "ya") && pending && time.Since(t) < time.Minute
		if confirm {
			delete(s.bot.rebootAt, from)
		} else {
			s.bot.rebootAt[from] = time.Now()
		}
		s.bot.mu.Unlock()
		if !confirm {
			return fmt.Sprintf("⚠️ Yakin restart router *%s*? Semua pelanggan akan terputus ±1 menit.\nBalas *reboot ya* dalam 1 menit.", rt.Session)
		}
		c.Exec("/system/reboot", nil)
		go func() { time.Sleep(2 * time.Second); s.pool.invalidate(rt.ID) }()
		return "🔄 Perintah reboot dikirim ke *" + rt.Session + "*."
	}
	if out, ok := s.botPPPCmd(from, rt, c, cmd, args); ok {
		return out
	}
	return ""
}

func (s *Server) botCheckUser(rt *store.Router, c ros.Client, name string) string {
	var b strings.Builder
	if sec, err := c.Print("/ppp/secret", map[string]string{"name": name}, "name", "profile", "disabled", "last-logged-out", "comment"); err == nil && len(sec) > 0 {
		x := sec[0]
		fmt.Fprintf(&b, "👤 *PPPoE %s* — profile %s", name, x["profile"])
		if x["disabled"] == "true" {
			b.WriteString(" (DISABLED)")
		}
		if act, _ := c.Print("/ppp/active", map[string]string{"name": name}, "address", "uptime", "caller-id"); len(act) > 0 {
			fmt.Fprintf(&b, "\n🟢 Online %s · IP %s · %s", act[0]["uptime"], act[0]["address"], act[0]["caller-id"])
		} else {
			fmt.Fprintf(&b, "\n🔴 Offline · terakhir keluar %s", x["last-logged-out"])
		}
		if cu := s.st.Customers(rt.ID)[name]; cu != nil {
			bc := s.st.BillingConfig(rt.ID)
			now := s.rnow(rt, c)
			cs := custStatus(cu, s.st.PaidPeriods(rt.ID)[name], s.st.Deferrals(rt.ID)[name], s.st.PaidAmounts(rt.ID, now.Format("2006-01"))[name], now, bc.Grace)
			fmt.Fprintf(&b, "\n🧾 Tagihan %s/bulan · status: %s", fmtMoney(rt.Currency, cu.Fee), statusLabel(cs.Status))
			if cs.Owed > 0 {
				fmt.Fprintf(&b, " · sisa %s", fmtMoney(rt.Currency, cs.Owed))
			}
			if cu.Phone != "" {
				fmt.Fprintf(&b, " · WA %s", cu.Phone)
			}
		}
		return b.String()
	}
	if u, err := c.Print("/ip/hotspot/user", map[string]string{"name": name}, "name", "profile", "uptime", "limit-uptime", "bytes-in", "bytes-out", "comment", "disabled"); err == nil && len(u) > 0 {
		x := u[0]
		fmt.Fprintf(&b, "🎫 *Hotspot %s* — profile %s\n• Pemakaian: %s, %s\n• Comment: %s", name, x["profile"], x["uptime"],
			fmtBytes(strconv.FormatInt(atoi64(x["bytes-in"])+atoi64(x["bytes-out"]), 10)), x["comment"])
		if x["limit-uptime"] != "" {
			fmt.Fprintf(&b, "\n• Batas waktu: %s", x["limit-uptime"])
		}
		if act, _ := c.Print("/ip/hotspot/active", map[string]string{"user": name}, "address", "uptime"); len(act) > 0 {
			fmt.Fprintf(&b, "\n🟢 Online %s · IP %s", act[0]["uptime"], act[0]["address"])
		} else {
			b.WriteString("\n⚪ Tidak sedang online")
		}
		return b.String()
	}
	return "User *" + name + "* tidak ditemukan (PPPoE maupun hotspot)."
}

var reMonths = regexp.MustCompile(`^(\d+)(x|bln|bulan)$`)

func atoi64(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }

func (s *Server) botVoucher(rt *store.Router, c ros.Client, args []string) string {
	profs, err := c.Print("/ip/hotspot/user/profile", nil, "name", "on-login")
	if err != nil {
		return "Gagal membaca profile: " + err.Error()
	}
	var list []string
	var prof, price string
	for _, p := range profs {
		list = append(list, p["name"])
		if len(args) > 0 && strings.EqualFold(p["name"], args[0]) {
			prof, price = p["name"], ros.ParseOnLogin(p["on-login"]).Price
		}
	}
	if prof == "" {
		sort.Strings(list)
		return "Contoh: *voucher " + firstOr(list, "Rp1000") + " 5*\nProfile: " + strings.Join(list, ", ")
	}
	qty := 1
	if len(args) > 1 {
		qty, _ = strconv.Atoi(args[1])
	}
	if qty < 1 || qty > 20 {
		return "Jumlah voucher 1–20 per perintah."
	}
	opts, comment, err := genOptsFrom(func(k string) string {
		return map[string]string{"qty": strconv.Itoa(qty), "length": "5", "charset": "lower1", "mode": "vc", "profile": prof, "comment": "wa"}[k]
	})
	if err == nil {
		err = runGenerate(c, opts, "api")
	}
	if err != nil {
		return "Gagal membuat voucher: " + err.Error()
	}
	users, _ := c.Print("/ip/hotspot/user", map[string]string{"comment": comment}, "name")
	var b strings.Builder
	fmt.Fprintf(&b, "🎫 *%d voucher %s*", len(users), prof)
	if v, _ := strconv.ParseFloat(price, 64); v > 0 {
		fmt.Fprintf(&b, " · %s", fmtMoney(rt.Currency, v))
	}
	b.WriteString("\n")
	for _, u := range users {
		fmt.Fprintf(&b, "• `%s`\n", u["name"])
	}
	if rt.DNSName != "" {
		fmt.Fprintf(&b, "Login: http://%s", rt.DNSName)
	}
	return strings.TrimRight(b.String(), "\n")
}

func firstOr(l []string, def string) string {
	if len(l) > 0 {
		return l[0]
	}
	return def
}

// ---------- pengaturan (di halaman WhatsApp) ----------

func (s *Server) botSave(w http.ResponseWriter, r *http.Request) {
	cfg := store.BotConfig{Enabled: r.FormValue("enabled") == "on", Admins: strings.TrimSpace(r.FormValue("admins")),
		Customers: r.FormValue("customers") == "on", Reboot: r.FormValue("reboot") == "on"}
	if cfg.Enabled && len(splitList(cfg.Admins)) == 0 && !cfg.Customers {
		s.flash(r, "Isi minimal satu nomor admin bot.")
		redirect(w, r, "/wa")
		return
	}
	s.st.SaveBotConfig(cfg)
	s.flash(r, "Pengaturan bot WhatsApp tersimpan.")
	redirect(w, r, "/wa")
}

func arrearsNote(cs custState) string {
	if len(cs.Arrears) == 0 {
		return ""
	}
	return ", ditambah tunggakan " + strings.Join(mapNames(cs.Arrears), ", ")
}
