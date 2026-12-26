package web

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"html/template"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
	"mikhmon-go/internal/vtpl"
)

func rpath(rt *store.Router, p string) string { return fmt.Sprintf("/r/%d%s", rt.ID, p) }

// routerNow membaca tanggal router (bukan tanggal server) agar laporan sesuai jam router.
func routerNow(c ros.Client) time.Time {
	if res, err := c.Print("/system/clock", nil); err == nil && len(res) > 0 {
		if t, ok := ros.ParseRosDate(res[0]["date"] + " " + res[0]["time"]); ok {
			return t
		}
		if t, ok := ros.ParseRosDate(res[0]["date"]); ok {
			return t
		}
	}
	return time.Now()
}

// ---------- dashboard ----------

type stats struct {
	Board, Model, Version, Uptime, CPU, FreeMem, FreeHDD, Date, Time string
	HSActive, HSUsers, PPPActive, PPPSecrets                         int
	IncomeToday, IncomeMonth                                         float64
	SoldToday, SoldMonth                                             int
	// tagihan yang diterima (menurut tanggal bayar): PPPoE & akun voucher bulanan
	PPPToday, PPPMonth, VMToday, VMMonth float64
	TotalToday, TotalMonth               float64
	Logs                                 []ros.Item
	Currency, Iface                      string
}

type salesSum struct {
	IncomeToday, IncomeMonth float64
	SoldToday, SoldMonth     int
}

// parallel menjalankan beberapa tugas baca; memakai koneksi tambahan dari pool bila langsung tersedia.
func (s *Server) parallel(rt *store.Router, c ros.Client, tasks ...func(ros.Client)) {
	conns := []ros.Client{c}
	for i := 0; i < len(tasks)-1 && i < maxConnsPerRouter-1; i++ {
		x, rel, ok := s.pool.tryAcquire(rt)
		if !ok {
			break
		}
		defer rel()
		conns = append(conns, x)
	}
	ch := make(chan func(ros.Client))
	var wg sync.WaitGroup
	for _, cc := range conns {
		wg.Add(1)
		go func(cc ros.Client) {
			defer wg.Done()
			for t := range ch {
				t(cc)
			}
		}(cc)
	}
	for _, t := range tasks {
		ch <- t
	}
	close(ch)
	wg.Wait()
}

func (s *Server) collectStats(rt *store.Router, c ros.Client) (*stats, error) {
	st := &stats{Currency: rt.Currency}
	res, err := c.Print("/system/resource", nil, "board-name", "version", "uptime", "cpu-load", "free-memory", "free-hdd-space")
	if err != nil {
		return nil, err
	}
	if len(res) > 0 {
		x := res[0]
		st.Board, st.Version, st.Uptime = x["board-name"], x["version"], x["uptime"]
		st.CPU, st.FreeMem, st.FreeHDD = x["cpu-load"], fmtBytes(x["free-memory"]), fmtBytes(x["free-hdd-space"])
	}
	var now time.Time
	tasks := []func(ros.Client){
		func(c ros.Client) {
			if ck, err := c.Print("/system/clock", nil, "date", "time"); err == nil && len(ck) > 0 {
				st.Date, st.Time = ck[0]["date"], ck[0]["time"]
				if t, ok := ros.ParseRosDate(st.Date + " " + st.Time); ok {
					s.cache.set(rkey(rt, "clockoff"), time.Until(t), 10*time.Minute)
				}
			}
		},
		func(c ros.Client) { st.HSActive = count(c, "/ip/hotspot/active") },
		func(c ros.Client) { st.HSUsers = count(c, "/ip/hotspot/user") },
		func(c ros.Client) { st.PPPActive = count(c, "/ppp/active") },
		func(c ros.Client) { st.PPPSecrets = count(c, "/ppp/secret") },
	}
	if v, ok := s.cache.get(rkey(rt, "model")); ok {
		st.Model = v.(string)
	} else {
		tasks = append(tasks, func(c ros.Client) {
			if rb, err := c.Print("/system/routerboard", nil, "model"); err == nil && len(rb) > 0 {
				st.Model = rb[0]["model"]
			}
			s.cache.set(rkey(rt, "model"), st.Model, time.Hour)
		})
	}
	if v, ok := s.cache.get(rkey(rt, "iface:"+rt.Iface)); ok {
		st.Iface = v.(string)
	} else {
		tasks = append(tasks, func(c ros.Client) { st.Iface = s.ifaceName(rt, c) })
	}
	// pendapatan & log: data besar, di-cache singkat
	if v, ok := s.cache.get(rkey(rt, "sales")); ok {
		ss := v.(salesSum)
		st.IncomeToday, st.IncomeMonth, st.SoldToday, st.SoldMonth = ss.IncomeToday, ss.IncomeMonth, ss.SoldToday, ss.SoldMonth
	} else {
		tasks = append(tasks, func(c ros.Client) {
			now = s.rnow(rt, c)
			var ss salesSum
			if sc, err := monthScripts(c, ros.MonthOwner(now)); err == nil {
				today := ros.ClassicDate(now)
				for _, it := range sc {
					if it["comment"] != "mikhmon" {
						continue
					}
					sale, ok := ros.ParseSale("", it["name"])
					if !ok {
						continue
					}
					ss.IncomeMonth += sale.Price
					ss.SoldMonth++
					if it["source"] == today || sale.When.Format("2006-01-02") == now.Format("2006-01-02") {
						ss.IncomeToday += sale.Price
						ss.SoldToday++
					}
				}
				s.cache.set(rkey(rt, "sales"), ss, time.Minute)
			}
			st.IncomeToday, st.IncomeMonth, st.SoldToday, st.SoldMonth = ss.IncomeToday, ss.IncomeMonth, ss.SoldToday, ss.SoldMonth
		})
	}
	if v, ok := s.cache.get(rkey(rt, "logs")); ok {
		st.Logs = v.([]ros.Item)
	} else {
		tasks = append(tasks, func(c ros.Client) {
			if lg, err := c.Print("/log", nil, "time", "topics", "message"); err == nil {
				for i := len(lg) - 1; i >= 0 && len(st.Logs) < 10; i-- {
					if strings.Contains(lg[i]["topics"], "hotspot") && !dupLog(lg[i]) {
						st.Logs = append(st.Logs, lg[i])
					}
				}
				s.cache.set(rkey(rt, "logs"), st.Logs, 30*time.Second)
			}
		})
	}
	s.parallel(rt, c, tasks...)
	st.PPPToday, st.PPPMonth, st.VMToday, st.VMMonth = s.billingIncome(rt, s.rnow(rt, c))
	st.TotalToday = st.IncomeToday + st.PPPToday + st.VMToday
	st.TotalMonth = st.IncomeMonth + st.PPPMonth + st.VMMonth
	return st, nil
}

// billingIncome: uang tagihan yang diterima hari ini & bulan ini (menurut tanggal bayar),
// dipisah PPPoE dan akun voucher bulanan.
func (s *Server) billingIncome(rt *store.Router, now time.Time) (pppToday, pppMonth, vmToday, vmMonth float64) {
	loc := now.Location()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, loc)
	hotspot := map[string]bool{}
	for _, cu := range s.st.Customers(rt.ID) {
		hotspot[cu.Secret] = cu.IsHotspot()
	}
	for _, p := range s.st.PaymentsReceived(rt.ID, month, month.AddDate(0, 1, 0)) {
		today := !paidLocal(p.PaidAt).In(loc).Before(day)
		if hotspot[p.Secret] {
			vmMonth += p.Amount
			if today {
				vmToday += p.Amount
			}
		} else {
			pppMonth += p.Amount
			if today {
				pppToday += p.Amount
			}
		}
	}
	return
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	st, err := s.collectStats(rt, c)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	s.render(w, r, "dashboard", &Page{Title: "Dashboard", Router: rt, Active: "dashboard", Data: st})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *Server) apiStats(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	st, err := s.collectStats(rt, c)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"stats": st,
		"income_today": fmtMoney(rt.Currency, st.IncomeToday), "income_month": fmtMoney(rt.Currency, st.IncomeMonth),
		"total_today": fmtMoney(rt.Currency, st.TotalToday), "total_month": fmtMoney(rt.Currency, st.TotalMonth)})
}

// resolveIface: Mikhmon menyimpan interface traffic sebagai NOMOR URUT (1 = interface pertama).
// Nama interface dipakai apa adanya.
func resolveIface(c ros.Client, iface string) string {
	n, err := strconv.Atoi(strings.TrimSpace(iface))
	if err != nil || n < 1 {
		return iface
	}
	if l, err := c.Print("/interface", nil, "name"); err == nil && n <= len(l) {
		return l[n-1]["name"]
	}
	return iface
}

func (s *Server) apiTraffic(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	iface := r.URL.Query().Get("iface")
	if iface == "" {
		iface = s.ifaceName(rt, c)
	}
	res, err := c.Exec("/interface/monitor-traffic", map[string]string{"interface": iface, "once": ""})
	if err != nil || len(res) == 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]string{"error": fmt.Sprint(err)})
		return
	}
	rx, _ := strconv.ParseFloat(res[0]["rx-bits-per-second"], 64)
	tx, _ := strconv.ParseFloat(res[0]["tx-bits-per-second"], 64)
	writeJSON(w, map[string]any{"rx": rx, "tx": tx, "t": time.Now().Unix()})
}

// ---------- hotspot users ----------

func (s *Server) profileNames(c ros.Client) []string {
	ps, _ := c.Print("/ip/hotspot/user/profile", nil, "name")
	out := []string{}
	for _, p := range ps {
		out = append(out, p["name"])
	}
	return out
}

// batchInfo: satu batch voucher (comment vc-/up-) beserta profile dan jumlah user-nya.
type batchInfo struct {
	Comment, Profile string
	Count            int
	when             time.Time
}

// batchDate membaca tanggal mm.dd.yy dari comment "vc-174-12.06.24-ket".
func batchDate(cm string) time.Time {
	p := strings.SplitN(cm, "-", 4)
	if len(p) >= 3 {
		if t, err := time.Parse("01.02.06", p[2]); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (s *Server) users(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	q := r.URL.Query()
	filter := map[string]string{}
	if p := q.Get("profile"); p != "" && p != "all" {
		filter["profile"] = p
	}
	// semua user (per profile) diambil sekali: dipakai untuk daftar batch + jumlahnya, lalu difilter
	list, err := c.Print("/ip/hotspot/user", filter, ".id", "server", "name", "password", "profile", "mac-address",
		"uptime", "bytes-in", "bytes-out", "limit-uptime", "limit-bytes-total", "comment", "disabled")
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	now := s.rnow(rt, c)
	comment := q.Get("comment")
	expiredOnly := q.Get("expired") == "1"
	search := strings.ToLower(q.Get("q"))
	batchMap := map[string]*batchInfo{}
	out := list[:0]
	for _, u := range list {
		if u["name"] == "default-trial" {
			continue
		}
		if cm := u["comment"]; strings.HasPrefix(cm, "vc-") || strings.HasPrefix(cm, "up-") {
			b := batchMap[cm]
			if b == nil {
				b = &batchInfo{Comment: cm, Profile: u["profile"], when: batchDate(cm)}
				batchMap[cm] = b
			}
			b.Count++
		}
		if comment != "" && u["comment"] != comment {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(u["name"]+" "+u["comment"]+" "+u["mac-address"]), search) {
			continue
		}
		if exp, ok := commentExpiry(u["comment"]); ok {
			u["_exp"] = exp.Format("02/01/2006 15:04")
			if exp.Before(now) {
				u["_expired"] = "1"
			}
		}
		if expiredOnly && u["_expired"] == "" {
			continue
		}
		out = append(out, u)
	}
	batches := make([]*batchInfo, 0, len(batchMap))
	for _, b := range batchMap {
		batches = append(batches, b)
	}
	// batch terbaru di atas
	sort.Slice(batches, func(i, j int) bool {
		if !batches[i].when.Equal(batches[j].when) {
			return batches[i].when.After(batches[j].when)
		}
		return batches[i].Comment > batches[j].Comment
	})
	// halaman: tampilkan sebagian saja agar halaman ringan (Mikhmon: 50 per halaman)
	per, _ := strconv.Atoi(q.Get("per"))
	if per != 100 && per != 200 && per != 500 && q.Get("per") != "0" {
		per = 50
	}
	total := len(out)
	pages, page := 1, 1
	if per > 0 {
		pages = (total + per - 1) / per
		if pages < 1 {
			pages = 1
		}
		page, _ = strconv.Atoi(q.Get("page"))
		if page < 1 {
			page = 1
		}
		if page > pages {
			page = pages
		}
		lo := (page - 1) * per
		hi := lo + per
		if hi > total {
			hi = total
		}
		out = out[lo:hi]
	}
	base := url.Values{}
	for _, k := range []string{"profile", "comment", "q", "expired", "per"} {
		if v := q.Get(k); v != "" {
			base.Set(k, v)
		}
	}
	s.render(w, r, "users", &Page{Title: "User Hotspot", Router: rt, Active: "users", Data: map[string]any{
		"Total": total, "Page": page, "Pages": pages, "Per": per, "PageBase": base.Encode(),
		"Users": out, "Profiles": s.profileNames(c), "Profile": q.Get("profile"), "Q": q.Get("q"),
		"Comment": comment, "Batches": batches, "Expired": expiredOnly,
		"Templates": append(append([]string{}, builtinTpl...), s.st.TemplateNames()...), "DefTpl": s.st.Setting("voucher_tpl", "default"),
	}})
}

func (s *Server) userForm(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	srv, _ := c.Print("/ip/hotspot", nil, "name")
	s.render(w, r, "user_form", &Page{Title: "Tambah User", Router: rt, Active: "users",
		Data: map[string]any{"Profiles": s.profileNames(c), "Servers": srv}})
}

func limitBytes(v, unit string) string {
	n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || n <= 0 {
		return ""
	}
	mul := 1048576.0
	if unit == "GB" {
		mul = 1073741824
	}
	return strconv.FormatInt(int64(n*mul), 10)
}

func (s *Server) userAdd(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	a := map[string]string{
		"server":   r.FormValue("server"),
		"name":     strings.TrimSpace(r.FormValue("name")),
		"password": r.FormValue("password"),
		"profile":  r.FormValue("profile"),
		"comment":  strings.TrimSpace(r.FormValue("comment")),
	}
	if a["server"] == "" {
		a["server"] = "all"
	}
	if v := strings.TrimSpace(r.FormValue("timelimit")); v != "" {
		a["limit-uptime"] = v
	}
	if v := limitBytes(r.FormValue("datalimit"), r.FormValue("unit")); v != "" {
		a["limit-bytes-total"] = v
	}
	if mac := strings.TrimSpace(r.FormValue("mac")); mac != "" {
		a["mac-address"] = mac
	}
	if a["comment"] == "" {
		a["comment"] = "up-" + randDigits() + "-" + time.Now().Format("01.02.06") + "-"
	}
	if a["name"] == "" {
		s.flash(r, "Username wajib diisi.")
		redirect(w, r, rpath(rt, "/hotspot/users/add"))
		return
	}
	if _, err := c.Add("/ip/hotspot/user", a); err != nil {
		s.flash(r, "Gagal menambah user: "+err.Error())
		redirect(w, r, rpath(rt, "/hotspot/users/add"))
		return
	}
	s.flash(r, "User "+a["name"]+" ditambahkan.")
	redirect(w, r, rpath(rt, "/hotspot/users?q="+url.QueryEscape(a["name"])))
}

func (s *Server) userAction(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	ids := r.Form["id"]
	act := r.FormValue("act")
	back := r.FormValue("back")
	if !strings.HasPrefix(back, "/r/") {
		back = rpath(rt, "/hotspot/users")
	}
	if act == "remove-comment" {
		cm := r.FormValue("comment")
		list, err := c.Print("/ip/hotspot/user", map[string]string{"comment": cm}, ".id")
		if err == nil && cm != "" {
			for _, u := range list {
				ids = append(ids, u[".id"])
			}
			act = "remove"
		}
	}
	if act == "remove-expired" {
		n, err := removeExpired(c, r.FormValue("profile"))
		if err != nil {
			s.flash(r, "Gagal: "+err.Error())
		} else {
			s.flash(r, fmt.Sprintf("%d user expired dihapus.", n))
		}
		redirect(w, r, back)
		return
	}
	if len(ids) == 0 {
		s.flash(r, "Tidak ada user yang dipilih.")
		redirect(w, r, back)
		return
	}
	var err error
	switch act {
	case "remove":
		names := map[string]bool{}
		if list, e := c.Print("/ip/hotspot/user", nil, ".id", "name"); e == nil {
			sel := map[string]bool{}
			for _, id := range ids {
				sel[id] = true
			}
			for _, u := range list {
				if sel[u[".id"]] {
					names[u["name"]] = true
				}
			}
		}
		if err = c.Remove("/ip/hotspot/user", ids...); err == nil {
			dropSessions(c, names)
		}
	case "enable", "disable":
		for _, id := range ids {
			if err = c.Set("/ip/hotspot/user", id, map[string]string{"disabled": map[string]string{"enable": "no", "disable": "yes"}[act]}); err != nil {
				break
			}
		}
	case "reset":
		for _, id := range ids {
			if _, err = c.Exec("/ip/hotspot/user/reset-counters", map[string]string{".id": id}); err != nil {
				break
			}
		}
	default:
		err = fmt.Errorf("aksi tidak dikenal")
	}
	if err != nil {
		s.flash(r, "Gagal: "+err.Error())
	} else {
		s.flash(r, fmt.Sprintf("%d user diproses (%s).", len(ids), act))
	}
	redirect(w, r, back)
}

// commentExpiry membaca tanggal expired dari comment user (format Mikhmon klasik atau ISO).
func commentExpiry(cm string) (time.Time, bool) {
	cm = strings.TrimSpace(cm)
	if len(cm) >= 20 && cm[3] == '/' && cm[6] == '/' {
		return ros.ParseRosDate(cm[:20])
	}
	if len(cm) >= 19 && cm[4] == '-' && cm[7] == '-' {
		return ros.ParseRosDate(cm[:19])
	}
	return time.Time{}, false
}

// removeExpired menghapus user yang tanggal expired-nya sudah lewat (opsional per profile)
// beserta sesi aktifnya.
func removeExpired(c ros.Client, profile string) (int, error) {
	filter := map[string]string{}
	if profile != "" && profile != "all" {
		filter["profile"] = profile
	}
	list, err := c.Print("/ip/hotspot/user", filter, ".id", "name", "comment")
	if err != nil {
		return 0, err
	}
	now := routerNow(c)
	var ids []string
	names := map[string]bool{}
	for _, u := range list {
		if exp, ok := commentExpiry(u["comment"]); ok && exp.Before(now) {
			ids = append(ids, u[".id"])
			names[u["name"]] = true
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	dropSessions(c, names)
	for i := 0; i < len(ids); i += 100 { // per 100 agar perintah tidak terlalu panjang
		j := i + 100
		if j > len(ids) {
			j = len(ids)
		}
		if err := c.Remove("/ip/hotspot/user", ids[i:j]...); err != nil {
			return i, err
		}
	}
	return len(ids), nil
}

// dropSessions memutus sesi aktif dan menghapus cookie login milik user-user ini,
// supaya HP tidak terus mencoba masuk otomatis dengan voucher yang sudah dihapus.
func dropSessions(c ros.Client, names map[string]bool) {
	if len(names) == 0 {
		return
	}
	for _, path := range []string{"/ip/hotspot/active", "/ip/hotspot/cookie"} {
		list, err := c.Print(path, nil, ".id", "user")
		if err != nil {
			continue
		}
		var ids []string
		for _, a := range list {
			if names[a["user"]] {
				ids = append(ids, a[".id"])
			}
		}
		if len(ids) > 0 {
			_ = c.Remove(path, ids...)
		}
	}
}

// dropOrphanCookies menghapus cookie yang user-nya sudah tidak ada di router
// (misalnya voucher dihapus scheduler lama atau lewat Winbox).
func dropOrphanCookies(c ros.Client, exists map[string]bool) int {
	list, err := c.Print("/ip/hotspot/cookie", nil, ".id", "user")
	if err != nil {
		return 0
	}
	var ids []string
	for _, k := range list {
		u := k["user"]
		if u == "" || exists[u] || strings.HasPrefix(u, "T-") { // T-xx = user trial
			continue
		}
		ids = append(ids, k[".id"])
	}
	if len(ids) > 0 && c.Remove("/ip/hotspot/cookie", ids...) == nil {
		return len(ids)
	}
	return 0
}

// ---------- edit user ----------

func (s *Server) userEdit(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := r.URL.Query().Get("name")
	list, err := c.Print("/ip/hotspot/user", map[string]string{"name": name})
	if err != nil || len(list) == 0 {
		s.errorPage(w, r, rt, fmt.Errorf("user %q tidak ditemukan", name))
		return
	}
	u := list[0]
	if exp, ok := commentExpiry(u["comment"]); ok {
		u["_exp"] = exp.Format("02/01/2006 15:04")
	}
	// data limit ditampilkan dalam MB/GB
	dl, unit := "", "MB"
	if b, err := strconv.ParseFloat(u["limit-bytes-total"], 64); err == nil && b > 0 {
		if b >= 1073741824 && int64(b)%1073741824 == 0 {
			dl, unit = strconv.FormatFloat(b/1073741824, 'f', -1, 64), "GB"
		} else {
			dl = strconv.FormatFloat(b/1048576, 'f', -1, 64)
		}
	}
	srv, _ := c.Print("/ip/hotspot", nil, "name")
	s.render(w, r, "user_edit", &Page{Title: "Edit User " + name, Router: rt, Active: "users", Data: map[string]any{
		"U": u, "Profiles": s.profileNames(c), "Servers": srv, "DL": dl, "Unit": unit,
		"Back": r.URL.Query().Get("back"),
	}})
}

func (s *Server) userUpdate(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	id := r.FormValue("id")
	name := strings.TrimSpace(r.FormValue("name"))
	a := map[string]string{
		"server":   r.FormValue("server"),
		"name":     name,
		"password": r.FormValue("password"),
		"profile":  r.FormValue("profile"),
		"comment":  strings.TrimSpace(r.FormValue("comment")),
		"disabled": map[bool]string{true: "yes", false: "no"}[r.FormValue("disabled") == "on"],
	}
	if a["server"] == "" {
		a["server"] = "all"
	}
	a["limit-uptime"] = strings.TrimSpace(r.FormValue("timelimit"))
	if a["limit-uptime"] == "" {
		a["limit-uptime"] = "0s"
	}
	a["limit-bytes-total"] = limitBytes(r.FormValue("datalimit"), r.FormValue("unit"))
	if a["limit-bytes-total"] == "" {
		a["limit-bytes-total"] = "0"
	}
	a["mac-address"] = strings.TrimSpace(r.FormValue("mac"))
	if a["mac-address"] == "" {
		a["mac-address"] = "00:00:00:00:00:00"
	}
	back := r.FormValue("back")
	if !strings.HasPrefix(back, "/r/") {
		back = rpath(rt, "/hotspot/users?q="+url.QueryEscape(name))
	}
	if name == "" || id == "" {
		s.flash(r, "Username wajib diisi.")
		redirect(w, r, back)
		return
	}
	if err := c.Set("/ip/hotspot/user", id, a); err != nil {
		s.flash(r, "Gagal menyimpan: "+err.Error())
		redirect(w, r, rpath(rt, "/hotspot/users/edit?name="+url.QueryEscape(r.FormValue("orig"))))
		return
	}
	// akun voucher bulanan yang diganti namanya: data tagihannya ikut dipindah
	if orig := r.FormValue("orig"); orig != "" && orig != name {
		if cu := s.st.Customers(rt.ID)[orig]; cu != nil && cu.IsHotspot() {
			s.st.RenameCustomer(rt.ID, orig, name)
		}
	}
	s.flash(r, "User "+name+" tersimpan.")
	redirect(w, r, back)
}

// ---------- generate ----------

var charsets = map[string]string{
	"lower":   "abcdefghijkmnpqrstuvwxyz",
	"upper":   "ABCDEFGHJKLMNPQRSTUVWXYZ",
	"upplow":  "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ",
	"lower1":  "abcdefghijkmnpqrstuvwxyz23456789",
	"upper1":  "ABCDEFGHJKLMNPQRSTUVWXYZ23456789",
	"upplow1": "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789",
	"num":     "0123456789",
}

// Pola kode: himpunan karakter per posisi. Huruf/angka yang mirip (l, o, 0, 1) tidak dipakai.
const (
	csLow   = "abcdefghijkmnpqrstuvwxyz"
	csUp    = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	csDig   = "23456789"
	csCons  = "bcdfghjkmnprstwyz"
	csVowel = "aeiu"
)

var patterns = map[string]func(n int) []string{
	"lownum": func(n int) []string { return split(n, csLow, csDig) },                                        // abc123
	"upnum":  func(n int) []string { return split(n, csUp, csDig) },                                         // ABC123
	"numlow": func(n int) []string { return split(n, csDig, csLow) },                                        // 123abc
	"alt":    func(n int) []string { return alternate(n, csLow, csDig) },                                    // a1b2c3
	"altup":  func(n int) []string { return alternate(n, csUp, csDig) },                                     // A1B2C3
	"syl":    func(n int) []string { return alternate(n, csCons, csVowel) },                                 // kamuri
	"sylnum": func(n int) []string { return append(alternate(max(n-2, 2), csCons, csVowel), csDig, csDig) }, // kamu27
}

func repeat(n int, cs string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = cs
	}
	return out
}

// split: bagian depan dari a, sisanya (n/2) dari b.
func split(n int, a, b string) []string { return append(repeat(n-n/2, a), repeat(n/2, b)...) }

func alternate(n int, a, b string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = a
		if i%2 == 1 {
			out[i] = b
		}
	}
	return out
}

func randPattern(slots []string) string {
	b := make([]byte, len(slots))
	for i, cs := range slots {
		k, _ := rand.Int(rand.Reader, big.NewInt(int64(len(cs))))
		b[i] = cs[k.Int64()]
	}
	return string(b)
}

func randStr(chars string, n int) string {
	b := make([]byte, n)
	for i := range b {
		k, _ := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		b[i] = chars[k.Int64()]
	}
	return string(b)
}

func randDigits() string {
	k, _ := rand.Int(rand.Reader, big.NewInt(900))
	return strconv.FormatInt(k.Int64()+100, 10)
}

func (s *Server) generateForm(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	srv, _ := c.Print("/ip/hotspot", nil, "name")
	s.render(w, r, "generate", &Page{Title: "Generate User", Router: rt, Active: "generate",
		Data: map[string]any{"Profiles": s.profileNames(c), "Servers": srv}})
}

// genOptsFrom membangun opsi generate dari nilai form/preset. Mengembalikan comment batch.
func genOptsFrom(v func(string) string) (ros.GenOpts, string, error) {
	qty, _ := strconv.Atoi(v("qty"))
	length, _ := strconv.Atoi(v("length"))
	if qty < 1 || qty > 2000 {
		return ros.GenOpts{}, "", fmt.Errorf("jumlah harus 1–2000")
	}
	if length < 3 || length > 12 {
		length = 5
	}
	var pattern []string
	if p := patterns[v("charset")]; p != nil {
		pattern = p(length)
	}
	chars := charsets[v("charset")]
	if chars == "" {
		chars = charsets["lower1"]
	}
	eq := v("mode") != "up"
	code := "up"
	if eq {
		code = "vc"
	}
	comment := fmt.Sprintf("%s-%s-%s-%s", code, randDigits(), time.Now().Format("01.02.06"), rosClean(v("comment")))
	return ros.GenOpts{Qty: qty, Server: v("server"), Profile: v("profile"),
		Prefix: rosClean(v("prefix")), Chars: chars, Length: length, Pattern: pattern, UserEqPass: eq,
		TimeLimit: strings.TrimSpace(v("timelimit")), DataLimit: limitBytes(v("datalimit"), v("unit")),
		Comment: comment}, comment, nil
}

func runGenerate(c ros.Client, o ros.GenOpts, engine string) error {
	if engine == "script" {
		return generateViaScript(c, o)
	}
	return generateViaAPI(c, o)
}

func (s *Server) generatePost(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	opts, comment, err := genOptsFrom(r.FormValue)
	if err == nil {
		err = runGenerate(c, opts, r.FormValue("engine"))
	}
	if err != nil {
		s.flash(r, "Generate gagal: "+err.Error())
		redirect(w, r, rpath(rt, "/hotspot/generate"))
		return
	}
	s.flash(r, fmt.Sprintf("Generate selesai: %s", comment))
	redirect(w, r, rpath(rt, "/hotspot/users?comment="+url.QueryEscape(comment)))
}

func rosClean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r == '$' || r == ';' || r == '{' || r == '}' || r == '[' || r == ']' || r < 32 {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func generateViaAPI(c ros.Client, o ros.GenOpts) error {
	srv := o.Server
	if srv == "" {
		srv = "all"
	}
	made, tries := 0, 0
	for made < o.Qty && tries < o.Qty*3 {
		tries++
		u := o.Prefix + randPattern(o.Slots())
		p := u
		if !o.UserEqPass {
			p = randPattern(o.Slots())
		}
		a := map[string]string{"server": srv, "name": u, "password": p, "profile": o.Profile, "comment": o.Comment}
		if o.TimeLimit != "" {
			a["limit-uptime"] = o.TimeLimit
		}
		if o.DataLimit != "" {
			a["limit-bytes-total"] = o.DataLimit
		}
		if _, err := c.Add("/ip/hotspot/user", a); err != nil {
			if strings.Contains(err.Error(), "already") {
				continue
			}
			return fmt.Errorf("setelah %d user: %w", made, err)
		}
		made++
	}
	return nil
}

func generateViaScript(c ros.Client, o ros.GenOpts) error {
	name := "mg-gen-" + randHex(4)
	id, err := c.Add("/system/script", map[string]string{"name": name, "source": ros.GenerateScript(o),
		"policy": "read,write,test", "comment": "mikhmon-go generate"})
	if err != nil {
		return err
	}
	if id == "" {
		if l, e := c.Print("/system/script", map[string]string{"name": name}, ".id"); e == nil && len(l) > 0 {
			id = l[0][".id"]
		}
	}
	_, runErr := c.Exec("/system/script/run", map[string]string{".id": id})
	c.Remove("/system/script", id)
	return runErr
}

// ---------- print voucher ----------

type voucher struct {
	User, Pass, Profile, Validity, Price, TimeLimit, DataLimit, Comment string
	UserEqPass                                                          bool
	QR                                                                  template.URL
}

// loginURL: isi QR. Tanpa DNS name, QR hanya berisi kode/username.
func loginURL(dns, user, pass string) string {
	if dns == "" {
		return user
	}
	return "http://" + dns + "/login?username=" + url.QueryEscape(user) + "&password=" + url.QueryEscape(pass)
}

func (s *Server) printVouchers(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	q := r.URL.Query()
	filter := map[string]string{}
	if cm := q.Get("comment"); cm != "" {
		filter["comment"] = cm
	} else if u := q.Get("user"); u != "" {
		filter["name"] = u
	} else {
		http.Error(w, "parameter comment atau user wajib", 400)
		return
	}
	users, err := c.Print("/ip/hotspot/user", filter)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	metas := map[string]ros.ProfileMeta{}
	if ps, err := c.Print("/ip/hotspot/user/profile", nil, "name", "on-login"); err == nil {
		for _, p := range ps {
			metas[p["name"]] = ros.ParseOnLogin(p["on-login"])
		}
	}
	var vs []voucher
	var data []map[string]any
	withQR := q.Get("qr") == "yes"
	for i, u := range users {
		m := metas[u["profile"]]
		price := ""
		if pr := m.SellPrice; pr != "" && pr != "0" {
			price = pr
		} else {
			price = m.Price
		}
		if f, err := strconv.ParseFloat(price, 64); err == nil && f > 0 {
			price = fmtMoney(rt.Currency, f)
		} else {
			price = ""
		}
		dl := ""
		if u["limit-bytes-total"] != "" && u["limit-bytes-total"] != "0" {
			dl = fmtBytes(u["limit-bytes-total"])
		}
		mode := "up"
		if strings.HasPrefix(u["comment"], "vc-") || (u["name"] == u["password"] && !strings.HasPrefix(u["comment"], "up-")) {
			mode = "vc"
		}
		uri := loginURL(rt.DNSName, u["name"], u["password"])
		v := voucher{User: u["name"], Pass: u["password"], Profile: u["profile"], Validity: m.Validity,
			Price: price, TimeLimit: u["limit-uptime"], DataLimit: dl, Comment: u["comment"], UserEqPass: mode == "vc"}
		d := map[string]any{"hotspotname": rt.HotspotName, "num": i + 1, "usermode": mode,
			"username": u["name"], "password": u["password"], "validity": m.Validity, "timelimit": u["limit-uptime"],
			"datalimit": dl, "price": price, "profile": u["profile"], "comment": u["comment"], "dnsname": rt.DNSName,
			"urilogin": uri, "logo": "/logo", "qr": "no", "qrcode": template.HTML(""), "qrimg": template.URL("")}
		if withQR {
			if img, err := vtpl.QR(uri, 256); err == nil {
				v.QR = img
				d["qr"], d["qrimg"] = "yes", img
				d["qrcode"] = template.HTML(`<img class="qrcode" alt="QR" src="` + string(img) + `">`)
			}
		}
		vs = append(vs, v)
		data = append(data, d)
	}
	tpl := q.Get("tpl")
	if tpl == "" {
		tpl = s.st.Setting("voucher_tpl", "default")
	}
	if tpl != "default" && tpl != "small" {
		src, ok := s.st.Template(tpl)
		if !ok {
			http.Error(w, "template tidak ditemukan: "+tpl, 404)
			return
		}
		t, err := vtpl.Compile(tpl, src)
		if err == nil {
			var items []template.HTML
			if items, err = vtpl.RenderEach(t, data); err == nil {
				s.render(w, r, "print_custom", &Page{Title: "Cetak Voucher", Router: rt, Bare: true, Data: map[string]any{"Items": items, "N": len(data)}})
				return
			}
		}
		s.errorPage(w, r, rt, fmt.Errorf("template %s: %w", tpl, err))
		return
	}
	// template kecil: 77 voucher per lembar F4 (7 kolom × 11 baris) → 154 voucher = 2 lembar
	const perPage = 77
	var pages [][]voucher
	for i := 0; i < len(vs); i += perPage {
		pages = append(pages, vs[i:min(i+perPage, len(vs))])
	}
	s.render(w, r, "print", &Page{Title: "Cetak Voucher", Router: rt, Bare: true, Data: map[string]any{"V": vs, "Pages": pages, "PerPage": perPage, "Small": tpl == "small", "QR": withQR}})
}

// ---------- user profile ----------

type profileRow struct {
	ros.Item
	Meta ros.ProfileMeta
}

func (s *Server) profiles(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	ps, err := c.Print("/ip/hotspot/user/profile", nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	var rows []profileRow
	for _, p := range ps {
		rows = append(rows, profileRow{Item: p, Meta: ros.ParseOnLogin(p["on-login"])})
	}
	s.render(w, r, "profiles", &Page{Title: "User Profile", Router: rt, Active: "profiles", Data: rows})
}

func (s *Server) profileForm(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	data := map[string]any{"Item": ros.Item{"shared-users": "1", "idle-timeout": "none", "keepalive-timeout": "2m",
		"status-autorefresh": "1m", "add-mac-cookie": "yes", "mac-cookie-timeout": "3d"}, "Meta": ros.ProfileMeta{ExpMode: "rem", Lock: "Disable"}}
	if name := r.URL.Query().Get("name"); name != "" {
		ps, err := c.Print("/ip/hotspot/user/profile", map[string]string{"name": name})
		if err != nil || len(ps) == 0 {
			http.NotFound(w, r)
			return
		}
		data["Item"] = ps[0]
		data["Meta"] = ros.ParseOnLogin(ps[0]["on-login"])
		data["Edit"] = true
	}
	pools, _ := c.Print("/ip/pool", nil, "name")
	queues, _ := c.Print("/queue/simple", nil, "name")
	data["Pools"], data["Queues"] = pools, queues
	s.render(w, r, "profile_form", &Page{Title: "User Profile", Router: rt, Active: "profiles", Data: data})
}

func (s *Server) profileSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := rosClean(r.FormValue("name"))
	if name == "" {
		s.flash(r, "Nama profile wajib diisi.")
		redirect(w, r, rpath(rt, "/hotspot/profiles/form"))
		return
	}
	m := ros.ProfileMeta{ExpMode: r.FormValue("expmode"), Price: strings.TrimSpace(r.FormValue("price")),
		Validity: strings.TrimSpace(r.FormValue("validity")), SellPrice: strings.TrimSpace(r.FormValue("sprice")),
		Lock: r.FormValue("lock")}
	switch m.ExpMode {
	case "rem", "ntf", "remc", "ntfc", "0":
	default:
		m.ExpMode = "0"
	}
	if m.Lock != "Enable" {
		m.Lock = "Disable"
	}
	a := map[string]string{
		"name":         name,
		"shared-users": strings.TrimSpace(r.FormValue("shared")),
		"rate-limit":   strings.TrimSpace(r.FormValue("ratelimit")),
		"address-pool": r.FormValue("pool"),
		"parent-queue": r.FormValue("parent"),
		"on-login":     ros.OnLogin(name, m),
	}
	for _, k := range []string{"idle-timeout", "keepalive-timeout", "status-autorefresh", "mac-cookie-timeout"} {
		if v := strings.TrimSpace(r.FormValue(k)); v != "" {
			a[k] = v
		}
	}
	if v := r.FormValue("add-mac-cookie"); v == "yes" || v == "no" {
		a["add-mac-cookie"] = v
	}
	if a["shared-users"] == "" {
		a["shared-users"] = "1"
	}
	if a["address-pool"] == "" {
		a["address-pool"] = "none"
	}
	if a["parent-queue"] == "" {
		a["parent-queue"] = "none"
	}
	orig := r.FormValue("orig")
	var err error
	if orig != "" {
		ps, e := c.Print("/ip/hotspot/user/profile", map[string]string{"name": orig}, ".id")
		if e != nil || len(ps) == 0 {
			err = fmt.Errorf("profile %s tidak ditemukan", orig)
		} else {
			err = c.Set("/ip/hotspot/user/profile", ps[0][".id"], a)
		}
	} else {
		_, err = c.Add("/ip/hotspot/user/profile", a)
	}
	if err == nil {
		err = syncExpiryScheduler(c, orig, name, m.ExpMode)
	}
	if err != nil {
		s.flash(r, "Gagal menyimpan profile: "+err.Error())
	} else {
		s.flash(r, "Profile "+name+" tersimpan (script on-login kompatibel RouterOS v7).")
	}
	redirect(w, r, rpath(rt, "/hotspot/profiles"))
}

// syncExpiryScheduler menjaga scheduler pemeriksa kedaluwarsa bernama sama dengan profile.
func syncExpiryScheduler(c ros.Client, orig, name, mode string) error {
	for _, n := range []string{orig, name} {
		if n == "" {
			continue
		}
		if l, err := c.Print("/system/scheduler", map[string]string{"name": n}, ".id"); err == nil {
			for _, it := range l {
				c.Remove("/system/scheduler", it[".id"])
			}
		}
	}
	if mode == "0" || mode == "" {
		return nil
	}
	k, _ := rand.Int(rand.Reader, big.NewInt(50))
	_, err := c.Add("/system/scheduler", map[string]string{
		"name": name, "start-time": fmt.Sprintf("00:%02d:%02d", k.Int64()%10, k.Int64()+5), "interval": "00:02:00",
		"on-event": ros.ExpiryScheduler(name, mode), "policy": "read,write,test", "comment": "Monitor Profile " + name,
		"disabled": "no",
	})
	return err
}

// profileUpgrade menulis ulang script on-login & scheduler expired semua profile
// (yang dibuat Mikhmon lama) ke versi kompatibel RouterOS v7. Metadata tetap sama.
func (s *Server) profileUpgrade(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	ps, err := c.Print("/ip/hotspot/user/profile", nil, ".id", "name", "on-login")
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	done, skip := 0, 0
	var errs []string
	for _, p := range ps {
		m := ros.ParseOnLogin(p["on-login"])
		if m.ExpMode == "" && m.Price == "" {
			skip++ // bukan profile Mikhmon / format tidak dikenal: jangan disentuh
			continue
		}
		if m.ExpMode == "" {
			m.ExpMode = "0"
		}
		if m.Lock != "Enable" {
			m.Lock = "Disable"
		}
		if err := c.Set("/ip/hotspot/user/profile", p[".id"], map[string]string{"on-login": ros.OnLogin(p["name"], m)}); err != nil {
			errs = append(errs, p["name"]+": "+err.Error())
			continue
		}
		if err := syncExpiryScheduler(c, p["name"], p["name"], m.ExpMode); err != nil {
			errs = append(errs, p["name"]+" (scheduler): "+err.Error())
			continue
		}
		done++
	}
	msg := fmt.Sprintf("%d profile diperbarui ke script v7, %d dilewati (bukan format Mikhmon).", done, skip)
	if len(errs) > 0 {
		msg += " Gagal: " + strings.Join(errs, "; ")
	}
	s.flash(r, msg)
	redirect(w, r, rpath(rt, "/hotspot/profiles"))
}

func (s *Server) profileRemove(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	name := r.FormValue("name")
	ps, err := c.Print("/ip/hotspot/user/profile", map[string]string{"name": name}, ".id")
	if err == nil && len(ps) > 0 {
		err = c.Remove("/ip/hotspot/user/profile", ps[0][".id"])
		syncExpiryScheduler(c, name, "", "0")
	}
	if err != nil {
		s.flash(r, "Gagal menghapus: "+err.Error())
	} else {
		s.flash(r, "Profile "+name+" dihapus.")
	}
	redirect(w, r, rpath(rt, "/hotspot/profiles"))
}

// ---------- tabel generik hotspot ----------

type tableDef struct {
	Title, Path string
	Cols        []string
	Heads       []string
	Removable   bool
	Bytes       map[string]bool
}

var hotspotKinds = map[string]tableDef{
	"active":    {"User Sedang Aktif", "/ip/hotspot/active", []string{"server", "user", "address", "mac-address", "uptime", "session-time-left", "bytes-in", "bytes-out", "login-by"}, []string{"Server", "User", "Alamat", "MAC", "Uptime", "Sisa Waktu", "Bytes In", "Bytes Out", "Login By"}, true, map[string]bool{"bytes-in": true, "bytes-out": true}},
	"hosts":     {"Hosts", "/ip/hotspot/host", []string{"mac-address", "address", "to-address", "server", "comment"}, []string{"MAC", "Alamat", "To Address", "Server", "Comment"}, true, nil},
	"ipbinding": {"IP Bindings", "/ip/hotspot/ip-binding", []string{"mac-address", "address", "to-address", "server", "type", "comment"}, []string{"MAC", "Alamat", "To Address", "Server", "Type", "Comment"}, true, nil},
	"cookies":   {"Cookies", "/ip/hotspot/cookie", []string{"user", "mac-address", "expires-in", "domain"}, []string{"User", "MAC", "Expires In", "Domain"}, true, nil},
}

type tableData struct {
	Def       tableDef
	Rows      []ros.Item
	RemoveURL string
	TestURL   string // bila diisi: tombol "Tes" per baris (…?name=<kolom name>)
}

func (s *Server) hotspotTable(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	def, ok := hotspotKinds[r.PathValue("kind")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	rows, err := c.Print(def.Path, nil)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	s.render(w, r, "table", &Page{Title: def.Title, Router: rt, Active: r.PathValue("kind"),
		Data: tableData{Def: def, Rows: rows, RemoveURL: rpath(rt, "/hotspot/"+r.PathValue("kind")+"/remove")}})
}

func (s *Server) hotspotRemove(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	def, ok := hotspotKinds[r.PathValue("kind")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err := c.Remove(def.Path, r.Form["id"]...); err != nil {
		s.flash(r, "Gagal: "+err.Error())
	}
	redirect(w, r, rpath(rt, "/hotspot/"+r.PathValue("kind")))
}
