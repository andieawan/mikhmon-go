package web

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/store"
)

var reSession = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)

// ---------- setup & login ----------

// setupAllowed: pembuatan admin pertama hanya dari jaringan lokal (LAN/VPN), kecuali MG_SETUP_ANY=1.
func (s *Server) setupAllowed(w http.ResponseWriter, r *http.Request) bool {
	ip := s.clientIP(r)
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	if s.setupAny || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || cgnat.Contains(ip) {
		return true
	}
	http.Error(w, "Setup awal hanya bisa dari jaringan lokal. Buka dari LAN, atau jalankan dengan MG_SETUP_ANY=1.", http.StatusForbidden)
	return false
}

func (s *Server) setupForm(w http.ResponseWriter, r *http.Request) {
	if s.st.HasAdmin() {
		redirect(w, r, "/login")
		return
	}
	if !s.setupAllowed(w, r) {
		return
	}
	s.render(w, r, "setup", &Page{Title: "Setup Awal"})
}

func (s *Server) setupSave(w http.ResponseWriter, r *http.Request) {
	if s.st.HasAdmin() {
		redirect(w, r, "/login")
		return
	}
	if !s.setupAllowed(w, r) {
		return
	}
	r.ParseForm()
	u, p, p2 := strings.TrimSpace(r.FormValue("username")), r.FormValue("password"), r.FormValue("password2")
	msg := ""
	switch {
	case !reSession.MatchString(u):
		msg = "Username 1–40 karakter (huruf, angka, . _ -)."
	case len(p) < 8:
		msg = "Password minimal 8 karakter."
	case p != p2:
		msg = "Konfirmasi password tidak sama."
	}
	if msg != "" {
		s.render(w, r, "setup", &Page{Title: "Setup Awal", Flash: msg})
		return
	}
	if err := s.st.CreateAdmin(u, p); err != nil {
		s.render(w, r, "setup", &Page{Title: "Setup Awal", Flash: err.Error()})
		return
	}
	id, _ := s.st.CheckAdmin(u, p)
	s.newSession(w, r, id)
	redirect(w, r, "/routers/new")
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	if !s.st.HasAdmin() {
		redirect(w, r, "/setup")
		return
	}
	p := &Page{Title: "Login"}
	if r.URL.Query().Get("idle") == "1" {
		p.Flash = "Sesi berakhir karena tidak ada aktivitas (idle timeout). Silakan masuk lagi."
	}
	s.render(w, r, "login", p)
}

func (s *Server) loginPost(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r).String()
	s.mu.Lock()
	f := s.fails[ip]
	if f != nil && time.Now().Before(f.until) {
		wait := time.Until(f.until).Round(time.Second)
		s.mu.Unlock()
		s.render(w, r, "login", &Page{Title: "Login", Flash: fmt.Sprintf("Terlalu banyak percobaan. Coba lagi dalam %s.", wait)})
		return
	}
	s.mu.Unlock()
	r.ParseForm()
	id, ok := s.st.CheckAdmin(strings.TrimSpace(r.FormValue("username")), r.FormValue("password"))
	if !ok {
		s.mu.Lock()
		if f == nil {
			f = &failInfo{}
			s.fails[ip] = f
		}
		f.n++
		if f.n >= 5 {
			f.until = time.Now().Add(5 * time.Minute)
			f.n = 0
		}
		s.mu.Unlock()
		s.render(w, r, "login", &Page{Title: "Login", Flash: "Username atau password salah."})
		return
	}
	s.mu.Lock()
	delete(s.fails, ip)
	s.mu.Unlock()
	s.newSession(w, r, id)
	redirect(w, r, "/")
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if tok, _ := s.getSession(r); tok != "" {
		s.mu.Lock()
		delete(s.sessions, tok)
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "mgsess", Value: "", Path: "/", MaxAge: -1})
	redirect(w, r, "/login")
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	rs, err := s.st.Routers()
	if err != nil {
		s.errorPage(w, r, nil, err)
		return
	}
	if len(rs) == 0 {
		redirect(w, r, "/routers/new")
		return
	}
	s.render(w, r, "routers", &Page{Title: "Daftar Router", Routers: rs, Active: "routers"})
}

func (s *Server) accountForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "account", &Page{Title: "Akun Admin", Active: "account"})
}

func (s *Server) accountSave(w http.ResponseWriter, r *http.Request) {
	tok, ss := s.getSession(r)
	name := s.st.AdminName(ss.AdminID)
	if _, ok := s.st.CheckAdmin(name, r.FormValue("old")); !ok {
		s.render(w, r, "account", &Page{Title: "Akun Admin", Flash: "Password lama salah."})
		return
	}
	p := r.FormValue("password")
	if len(p) < 8 || p != r.FormValue("password2") {
		s.render(w, r, "account", &Page{Title: "Akun Admin", Flash: "Password baru minimal 8 karakter dan konfirmasi harus sama."})
		return
	}
	if err := s.st.SetAdminPassword(ss.AdminID, p); err != nil {
		s.errorPage(w, r, nil, err)
		return
	}
	// keluarkan sesi lain milik admin ini (mis. perangkat lain yang mungkin bocor)
	s.mu.Lock()
	for k, v := range s.sessions {
		if k != tok && v.AdminID == ss.AdminID {
			delete(s.sessions, k)
		}
	}
	s.mu.Unlock()
	s.flash(r, "Password berhasil diganti. Sesi di perangkat lain sudah dikeluarkan.")
	redirect(w, r, "/")
}

// ---------- router (session) ----------

func (s *Server) routerForm(w http.ResponseWriter, r *http.Request) {
	rt := &store.Router{ConnType: "api", Port: 8728, Currency: "Rp", Reload: 10, Iface: "ether1", IdleTimeout: 10, InsecureTLS: true}
	if id := r.PathValue("id"); id != "" {
		n, _ := strconv.ParseInt(id, 10, 64)
		var err error
		if rt, err = s.st.Router(n); err != nil {
			http.NotFound(w, r)
			return
		}
		rt.Password = "" // tidak ditampilkan; kosong = tidak diubah
	}
	s.render(w, r, "router_form", &Page{Title: "Session Settings", Router: routerCtx(rt), Data: routerFormData(rt), Active: "routers"})
}

// routerCtx: tampilkan menu router di sidebar hanya untuk router yang sudah tersimpan.
func routerCtx(rt *store.Router) *store.Router {
	if rt.ID == 0 {
		return nil
	}
	return rt
}

var idleChoices = []int{0, 5, 10, 15, 20, 30, 60}

func routerFormData(rt *store.Router) map[string]any {
	hp := rt.Host
	if def := map[string]int{"api": 8728, "api-ssl": 8729, "rest": 443}[rt.ConnType]; rt.Port != 0 && rt.Port != def && hp != "" {
		hp = net.JoinHostPort(rt.Host, strconv.Itoa(rt.Port))
	}
	return map[string]any{"R": rt, "HostPort": hp, "Idles": idleChoices}
}

func routerFromForm(r *http.Request) *store.Router {
	atoi := func(k string, def int) int {
		if n, err := strconv.Atoi(strings.TrimSpace(r.FormValue(k))); err == nil {
			return n
		}
		return def
	}
	rt := &store.Router{
		Session:     strings.TrimSpace(r.FormValue("session")),
		Host:        strings.TrimSpace(r.FormValue("host")),
		ConnType:    r.FormValue("conn_type"),
		Username:    strings.TrimSpace(r.FormValue("username")),
		Password:    r.FormValue("password"),
		HotspotName: strings.TrimSpace(r.FormValue("hotspot_name")),
		DNSName:     strings.TrimSpace(r.FormValue("dns_name")),
		Currency:    strings.TrimSpace(r.FormValue("currency")),
		Reload:      atoi("reload", 10),
		Iface:       strings.TrimSpace(r.FormValue("iface")),
		IdleTimeout: atoi("idle_timeout", 0),
		LiveReport:  r.FormValue("live_report") == "on",
		InsecureTLS: r.FormValue("insecure_tls") == "on",
	}
	switch rt.ConnType {
	case "api-ssl", "rest":
	default:
		rt.ConnType = "api"
	}
	def := map[string]int{"api": 8728, "api-ssl": 8729, "rest": 443}[rt.ConnType]
	rt.Port = atoi("port", def)
	// format Mikhmon: "host:port" di kolom IP (mis. sg-07.tunnel.web.id:9950) -> pisahkan
	if h, p, err := net.SplitHostPort(rt.Host); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
			rt.Host, rt.Port = h, n
		}
	}
	if rt.Reload < 5 {
		rt.Reload = 5
	}
	rt.ID, _ = strconv.ParseInt(r.FormValue("id"), 10, 64)
	if r.FormValue("via") == "wg" {
		rt.WGIP = "auto" // diisi wgAssign
		rt.Host = ""
		rt.Port = atoi("wgport", def)
	}
	return rt
}

func (s *Server) routerSave(w http.ResponseWriter, r *http.Request) {
	rt := routerFromForm(r)
	fail := func(msg string) {
		rt.Password = ""
		s.render(w, r, "router_form", &Page{Title: "Session Settings", Router: routerCtx(rt), Data: routerFormData(rt), Flash: msg, Active: "routers"})
	}
	if !reSession.MatchString(rt.Session) {
		fail("Nama session 1–40 karakter (huruf, angka, . _ -).")
		return
	}
	if (rt.Host == "" && !rt.ViaWG()) || rt.Username == "" {
		fail("IP/host dan username router wajib diisi.")
		return
	}
	newWG := false
	if rt.ViaWG() {
		old, _ := s.st.Router(rt.ID)
		newWG = old == nil || !old.ViaWG()
		if err := s.wgAssign(rt); err != nil {
			fail("WireGuard: " + err.Error())
			return
		}
	}
	if rt.ID != 0 && rt.Password == "" {
		old, err := s.st.Router(rt.ID)
		if err != nil {
			fail("Router tidak ditemukan.")
			return
		}
		rt.Password = old.Password
	}
	if err := s.st.SaveRouter(rt); err != nil {
		fail("Gagal menyimpan: " + err.Error())
		return
	}
	s.pool.invalidate(rt.ID)
	s.cache.dropPrefix(strconv.FormatInt(rt.ID, 10) + ":")
	if err := s.wgSync(); err != nil && rt.ViaWG() {
		s.flash(r, "Router tersimpan, tetapi server WireGuard gagal jalan: "+err.Error())
		redirect(w, r, fmt.Sprintf("/routers/%d/wireguard", rt.ID))
		return
	}
	s.flash(r, "Router "+rt.Session+" tersimpan.")
	if newWG {
		redirect(w, r, fmt.Sprintf("/routers/%d/wireguard", rt.ID))
		return
	}
	redirect(w, r, fmt.Sprintf("/r/%d/", rt.ID))
}

// routerTest: dipanggil via fetch dari form, membalas teks singkat.
func (s *Server) routerTest(w http.ResponseWriter, r *http.Request) {
	rt := routerFromForm(r)
	if rt.ID != 0 && rt.Password == "" {
		if old, err := s.st.Router(rt.ID); err == nil {
			rt.Password = old.Password
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if rt.ViaWG() {
		old, err := s.st.Router(rt.ID)
		if err != nil || !old.ViaWG() {
			fmt.Fprint(w, "ℹ️ Simpan dulu, lalu tempel script WireGuard di router. Setelah itu tombol Connect bisa dipakai.")
			return
		}
		rt.WGIP, rt.WGKey = old.WGIP, old.WGKey
	}
	c, err := dial(rt)
	if err != nil {
		fmt.Fprintf(w, "❌ Gagal: %v", err)
		return
	}
	defer c.Close()
	res, err := c.Print("/system/resource", nil, "board-name", "version")
	if err != nil || len(res) == 0 {
		fmt.Fprintf(w, "⚠️ Terhubung, tapi gagal membaca resource: %v", err)
		return
	}
	fmt.Fprintf(w, "✅ Terhubung: %s — RouterOS %s", res[0]["board-name"], res[0]["version"])
}

// routerPing: cek apakah host:port router terjangkau (TCP) dan berapa lama.
func (s *Server) routerPing(w http.ResponseWriter, r *http.Request) {
	rt := routerFromForm(r)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	dialFn := (&net.Dialer{}).DialContext
	if rt.ViaWG() {
		old, err := s.st.Router(rt.ID)
		if err != nil || !old.ViaWG() || wgDialFn == nil {
			fmt.Fprint(w, "ℹ️ Simpan dulu, lalu tempel script WireGuard di router.")
			return
		}
		rt.Host, dialFn = old.WGIP, wgDialFn
	}
	addr := net.JoinHostPort(rt.Host, strconv.Itoa(rt.Port))
	var total time.Duration
	ok := 0
	for i := 0; i < 3; i++ {
		t0 := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		c, err := dialFn(ctx, "tcp", addr)
		cancel()
		if err != nil {
			fmt.Fprintf(w, "❌ %s tidak terjangkau: %v", addr, err)
			return
		}
		c.Close()
		total += time.Since(t0)
		ok++
	}
	fmt.Fprintf(w, "✅ %s terjangkau — rata-rata %d ms (3x)", addr, (total / time.Duration(ok)).Milliseconds())
}

func (s *Server) routerDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s.st.DeleteRouter(id)
	s.pool.invalidate(id)
	s.wgSync()
	s.flash(r, "Router dihapus dari aplikasi (data di router tidak diubah).")
	redirect(w, r, "/")
}
