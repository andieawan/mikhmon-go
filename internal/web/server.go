// Package web berisi server HTTP, autentikasi, dan seluruh halaman.
package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"math"
	"mikhmon-go/internal/wgs"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

//go:embed templates/*.html
var tplFS embed.FS

//go:embed static
var staticFS embed.FS

const Version = "0.15.15"

type Server struct {
	// status kerja latar belakang
	bcastMu   sync.Mutex
	bcastRuns map[int64]*bcastRun
	usageMu   sync.Mutex
	usageLast map[int64]map[string]usageSample
	appLast   map[int64]map[string]int64
	appLastAt map[int64]time.Time
	backupMu  sync.Mutex
	restart   func()
	botInbox  []botIn
	st        *store.Store
	pages     map[string]*template.Template
	mu        sync.Mutex
	sessions  map[string]*session
	secret    []byte
	fails     map[string]*failInfo // pembatas percobaan login per IP
	pool      *pool
	cache     memCache
	wa        Messenger
	wg        *wgs.Manager
	proxies   []netip.Prefix
	setupAny  bool
	alerts    alertMgr
	bot       botState
	archive   archiveMgr
}

type session struct {
	AdminID  int64
	Active   time.Time // aktivitas terakhir pengguna (bukan auto-refresh)
	CSRF     string
	LastSeen time.Time
	Flash    string
	LastRtr  int64 // router terakhir dibuka (untuk menu samping di halaman umum)
}

type failInfo struct {
	n     int
	until time.Time
}

const sessionIdle = 60 * time.Minute

type idleKey struct{}

// noWorker dimatikan di tes.
var noWorker = false

func New(st *store.Store) (*Server, error) {
	s := &Server{st: st, sessions: map[string]*session{}, secret: st.SessionSecret(), fails: map[string]*failInfo{}, pool: newPool(), wg: wgs.New(),
		bot:       botState{router: map[string]int64{}, rebootAt: map[string]time.Time{}},
		bcastRuns: map[int64]*bcastRun{}, usageLast: map[int64]map[string]usageSample{}, appLast: map[int64]map[string]int64{}, appLastAt: map[int64]time.Time{}}
	if err := s.loadTemplates(); err != nil {
		return nil, err
	}
	wgDialFn = s.wg.DialContext
	s.setupAny = os.Getenv("MG_SETUP_ANY") == "1"
	s.wgSync() // galat (mis. port UDP terpakai) ditampilkan di halaman WireGuard
	go s.gc()
	if !noWorker {
		go s.billingWorker()
		go s.alertWorker()
		go s.archiveWorker()
		go s.backupWorker()
		go s.usageWorker()
		go s.vaultWorker()
		go s.wgWatch()
	}
	return s, nil
}

func (s *Server) gc() {
	for range time.Tick(5 * time.Minute) {
		s.mu.Lock()
		for k, v := range s.sessions {
			if time.Since(v.LastSeen) > sessionIdle {
				delete(s.sessions, k)
			}
		}
		for k, v := range s.fails {
			if time.Now().After(v.until) && v.n == 0 {
				delete(s.fails, k)
			}
		}
		s.mu.Unlock()
	}
}

var funcs = template.FuncMap{
	"bytes": func(v any) string { return fmtBytes(fmt.Sprint(v)) },
	"failedMsg": func(m string) bool {
		m = strings.ToLower(m)
		return strings.Contains(m, "failed") || strings.Contains(m, "error")
	},
	"money":       fmtMoney,
	"add":         func(a, b int) int { return a + b },
	"get":         func(m map[string]string, k string) string { return m[k] },
	"join":        strings.Join,
	"statusLabel": statusLabel,
	"json":        func(v any) string { b, _ := json.Marshal(v); return string(b) },
	"list":        func(v ...string) []string { return v },
	"dict": func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			k, _ := kv[i].(string)
			m[k] = kv[i+1]
		}
		return m
	},
	"seq": func(a, b int) []int {
		var out []int
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
		return out
	},
	"hasItem": func(list, item string) bool {
		for _, x := range splitList(list) {
			if x == item {
				return true
			}
		}
		return false
	},
	"alertKind": func(k string) string {
		m := map[string]string{"alert:router_down": "Router mati", "alert:router_up": "Router online", "alert:reboot": "Router restart",
			"alert:ppp_down": "PPPoE putus", "alert:ppp_up": "PPPoE tersambung", "alert:mass_down": "Gangguan massal",
			"alert:iface_down": "Interface down", "alert:iface_up": "Interface up", "alert:cpu": "CPU tinggi", "alert:mem": "RAM menipis",
			"alert:harian": "Ringkasan harian", "alert:uji": "Pesan uji", "gangguan": "Info gangguan ke pelanggan", "pulih": "Info pulih ke pelanggan"}
		if v := m[k]; v != "" {
			return v
		}
		return k
	},
	"lower":  strings.ToLower,
	"eq2":    func(a, b string) bool { return a == b },
	"ver":    func() string { return Version },
	"truthy": func(v string) bool { return v == "true" || v == "yes" },
	"icon": func(name string) template.HTML {
		return template.HTML(`<svg class="i" aria-hidden="true"><use href="#i-` + template.HTMLEscapeString(name) + `"/></svg>`)
	},
}

func (s *Server) loadTemplates() error {
	s.pages = map[string]*template.Template{}
	files, err := fs.Glob(tplFS, "templates/*.html")
	if err != nil {
		return err
	}
	for _, f := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(f, "templates/"), ".html")
		if name == "layout" {
			continue
		}
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(tplFS, "templates/layout.html", f)
		if err != nil {
			return fmt.Errorf("template %s: %w", name, err)
		}
		s.pages[name] = t
	}
	return nil
}

// ---------- helpers ----------

func fmtBytes(v string) string {
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return v
	}
	if n == 0 {
		return "0 B"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	return fmt.Sprintf("%.2f %s", n, units[i])
}

func fmtMoney(cur string, v float64) string {
	neg := v < 0
	n := int64(math.Round(math.Abs(v)))
	s := strconv.FormatInt(n, 10)
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	out := b.String()
	if neg {
		out = "-" + out
	}
	if cur == "" {
		return out
	}
	return cur + " " + out
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) sign(tok string) string {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte(tok))
	return tok + "." + hex.EncodeToString(m.Sum(nil))[:32]
}

func (s *Server) unsign(v string) (string, bool) {
	i := strings.LastIndexByte(v, '.')
	if i < 0 {
		return "", false
	}
	tok := v[:i]
	return tok, hmac.Equal([]byte(s.sign(tok)), []byte(v))
}

func (s *Server) getSession(r *http.Request) (string, *session) {
	c, err := r.Cookie("mgsess")
	if err != nil {
		return "", nil
	}
	tok, ok := s.unsign(c.Value)
	if !ok {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.sessions[tok]
	if ss == nil || time.Since(ss.LastSeen) > sessionIdle {
		delete(s.sessions, tok)
		return "", nil
	}
	ss.LastSeen = time.Now()
	return tok, ss
}

func (s *Server) newSession(w http.ResponseWriter, r *http.Request, adminID int64) {
	tok := randHex(24)
	s.mu.Lock()
	s.sessions[tok] = &session{AdminID: adminID, CSRF: randHex(16), LastSeen: time.Now(), Active: time.Now()}
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "mgsess", Value: s.sign(tok), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
}

func (s *Server) flash(r *http.Request, msg string) {
	if _, ss := s.getSession(r); ss != nil {
		s.mu.Lock()
		ss.Flash = msg
		s.mu.Unlock()
	}
}

// SetTrustedProxies: daftar IP/CIDR reverse proxy (mis. NPMplus). Hanya dari alamat ini header
// X-Real-IP / X-Forwarded-For dipercaya; selain itu IP koneksi langsung yang dipakai.
func (s *Server) SetTrustedProxies(list string) error {
	s.proxies = nil
	for _, f := range splitList(list) {
		if !strings.Contains(f, "/") {
			a, err := netip.ParseAddr(f)
			if err != nil {
				return err
			}
			s.proxies = append(s.proxies, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(f)
		if err != nil {
			return err
		}
		s.proxies = append(s.proxies, p.Masked())
	}
	return nil
}

func remoteAddr(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		a, _ := netip.ParseAddr(r.RemoteAddr)
		return a.Unmap()
	}
	return ap.Addr().Unmap()
}

// clientIP: IP pengguna sebenarnya (memperhitungkan reverse proxy tepercaya).
func (s *Server) clientIP(r *http.Request) netip.Addr {
	ip := remoteAddr(r)
	trusted := func(a netip.Addr) bool {
		for _, p := range s.proxies {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	if !trusted(ip) {
		return ip
	}
	if a, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
		return a.Unmap()
	}
	// X-Forwarded-For: ambil alamat paling kanan yang bukan proxy tepercaya
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			break
		}
		if a = a.Unmap(); !trusted(a) {
			return a
		}
	}
	return ip
}

// Page adalah data umum untuk semua template.
type Page struct {
	Title   string
	Admin   string
	CSRF    string
	Flash   string
	Router  *store.Router
	Routers []*store.Router
	Active  string // menu aktif
	Bare    bool   // tanpa sidebar (halaman cetak)
	Data    any
	Nav     *store.Router // router untuk menu samping bila halaman tidak terkait router
}

// NavRouter: router yang menu-nya ditampilkan di sidebar/topbar.
func (p *Page) NavRouter() *store.Router {
	if p.Router != nil {
		return p.Router
	}
	return p.Nav
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, p *Page) {
	t := s.pages[name]
	if t == nil {
		http.Error(w, "template tidak ditemukan: "+name, 500)
		return
	}
	if _, ss := s.getSession(r); ss != nil {
		s.mu.Lock()
		p.CSRF = ss.CSRF
		if p.Flash == "" {
			p.Flash = ss.Flash
		}
		ss.Flash = ""
		last := ss.LastRtr
		if p.Router != nil {
			ss.LastRtr = p.Router.ID
		}
		s.mu.Unlock()
		p.Admin = s.st.AdminName(ss.AdminID)
		if p.Routers == nil {
			p.Routers, _ = s.st.Routers()
		}
		if p.Router == nil && !p.Bare {
			for _, rt := range p.Routers {
				if rt.ID == last || (last == 0 && len(p.Routers) == 1) {
					p.Nav = rt
				}
			}
		}
	}
	// dirender ke buffer dulu: galat template tidak lagi menghasilkan halaman terpotong tanpa keterangan
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout.html", p); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "Halaman gagal ditampilkan: "+err.Error()+"\nLaporkan pesan ini ke pengembang.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	buf.WriteTo(w)
}

func (s *Server) errorPage(w http.ResponseWriter, r *http.Request, rt *store.Router, err error) {
	// 503, bukan 502: Cloudflare mengganti halaman 502/504 dari server dengan halaman
	// "Bad gateway" miliknya sendiri, sehingga pesan penyebabnya tidak terlihat.
	w.Header().Set("Retry-After", "30")
	w.WriteHeader(http.StatusServiceUnavailable)
	msg := err.Error()
	timeout := strings.Contains(msg, "i/o timeout") || strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "connection refused")
	if strings.Contains(msg, "invalid user name or password") {
		msg += "\n\nTerowongan & koneksi ke router sudah tembus, tetapi username/password API ditolak router. Buka Setting Router lalu isi ulang username dan password user MikroTik (user di System → Users yang punya hak api)."
	} else if rt != nil && rt.ViaWG() && timeout {
		msg += "\n\nRouter ini memakai jalur WireGuard. Cek menu WireGuard: bila statusnya \"menunggu\", router belum tersambung — pastikan script sudah ditempel di router, port UDP diteruskan ke server Go-Router, dan alamat publik memakai DNS only (bukan awan oranye Cloudflare)."
	} else if timeout {
		msg += "\n\nRouter terlalu lama menjawab. Biasanya karena router sedang sibuk (mis. memproses belasan ribu catatan penjualan, atau arsip sedang berjalan) atau koneksi/tunnel lambat. Coba lagi sebentar lagi."
	}
	s.render(w, r, "error", &Page{Title: "Galat", Router: rt, Data: msg})
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	s.render(w, r, "error", &Page{Title: "Tidak ditemukan", Data: "Halaman " + r.URL.Path + " tidak ditemukan (404)."})
}

func redirect(w http.ResponseWriter, r *http.Request, to string) {
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// ---------- middleware ----------

func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// auth: wajib login; POST wajib token CSRF.
func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.st.HasAdmin() {
			redirect(w, r, "/setup")
			return
		}
		_, ss := s.getSession(r)
		if ss == nil {
			redirect(w, r, "/login")
			return
		}
		// catat lama tidak aktif (untuk Idle Timeout per router); permintaan auto-refresh /api/ tidak dihitung aktivitas
		s.mu.Lock()
		idle := time.Since(ss.Active)
		if !strings.Contains(r.URL.Path, "/api/") {
			ss.Active = time.Now()
		}
		s.mu.Unlock()
		r = r.WithContext(context.WithValue(r.Context(), idleKey{}, idle))
		if r.Method == http.MethodPost {
			r.ParseMultipartForm(8 << 20)
			if !hmac.Equal([]byte(r.FormValue("csrf")), []byte(ss.CSRF)) {
				http.Error(w, "Token CSRF tidak valid, muat ulang halaman.", http.StatusForbidden)
				return
			}
		}
		h(w, r)
	}
}

// withRouter memuat router dari {rid} lalu membuka koneksi RouterOS.
func (s *Server) withRouter(h func(http.ResponseWriter, *http.Request, *store.Router, ros.Client)) http.HandlerFunc {
	return s.withRouterOpt(h, true)
}

// withRouterOpt: needConn=false untuk halaman yang hanya membaca database (tetap bisa dibuka saat router mati).
func (s *Server) withRouterOpt(h func(http.ResponseWriter, *http.Request, *store.Router, ros.Client), needConn bool) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("rid"), 10, 64)
		rt, err := s.st.Router(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if idle, _ := r.Context().Value(idleKey{}).(time.Duration); rt.IdleTimeout > 0 && idle > time.Duration(rt.IdleTimeout)*time.Minute {
			if tok, _ := s.getSession(r); tok != "" {
				s.mu.Lock()
				delete(s.sessions, tok)
				s.mu.Unlock()
			}
			if strings.Contains(r.URL.Path, "/api/") {
				http.Error(w, "idle timeout", http.StatusUnauthorized)
				return
			}
			redirect(w, r, "/login?idle=1")
			return
		}
		if !needConn {
			h(w, r, rt, nil)
			return
		}
		c, release, err := s.pool.acquire(rt)
		if err != nil {
			s.errorPage(w, r, rt, fmt.Errorf("gagal terhubung ke router %s (%s): %w", rt.Session, rt.Host, err))
			return
		}
		defer release()
		h(w, r, rt, c)
	})
}

func dial(rt *store.Router) (ros.Client, error) {
	cfg := ros.Config{Host: rt.Host, Port: rt.Port, Username: rt.Username, Password: rt.Password,
		Type: rt.ConnType, InsecureTLS: rt.InsecureTLS}
	if rt.ViaWG() {
		if wgDialFn == nil {
			return nil, wgs.ErrOff
		}
		cfg.Host, cfg.DialContext = rt.WGIP, wgDialFn
	}
	return ros.Dial(cfg)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	staticSub, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticSub)))
	s.pwaRoutes(mux)

	mux.HandleFunc("GET /setup", s.setupForm)
	mux.HandleFunc("POST /setup", s.setupSave)
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.loginPost)
	mux.HandleFunc("POST /logout", s.auth(s.logout))
	mux.HandleFunc("GET /{$}", s.auth(s.home))
	mux.HandleFunc("/", s.auth(s.notFound))
	mux.HandleFunc("GET /account", s.auth(s.accountForm))
	mux.HandleFunc("POST /account", s.auth(s.accountSave))

	mux.HandleFunc("GET /templates", s.auth(s.templatesPage))
	mux.HandleFunc("POST /templates/save", s.auth(s.templateSave))
	mux.HandleFunc("POST /templates/delete", s.auth(s.templateDelete))
	mux.HandleFunc("POST /templates/default", s.auth(s.templateDefault))
	mux.HandleFunc("GET /templates/preview", s.auth(s.templatePreview))
	mux.HandleFunc("POST /templates/preview", s.auth(s.templatePreview))
	mux.HandleFunc("POST /templates/logo", s.auth(s.logoUpload))
	mux.HandleFunc("GET /logo", s.auth(s.logo))

	mux.HandleFunc("GET /wa", s.auth(s.waPage))
	mux.HandleFunc("POST /wa/bot", s.auth(s.botSave))
	mux.HandleFunc("GET /backup", s.auth(s.backupPage))
	mux.HandleFunc("POST /backup", s.auth(s.backupSave))
	mux.HandleFunc("POST /backup/now", s.auth(s.backupNow))
	mux.HandleFunc("GET /backup/download", s.auth(s.backupDownload))
	mux.HandleFunc("POST /backup/delete", s.auth(s.backupDelete))
	mux.HandleFunc("POST /backup/restore", s.auth(s.backupRestore))
	mux.HandleFunc("GET /wireguard", s.auth(s.wgPage))
	mux.HandleFunc("POST /wireguard", s.auth(s.wgSave))
	mux.HandleFunc("GET /wireguard/status", s.auth(s.wgStatusJSON))
	mux.HandleFunc("GET /routers/{id}/wireguard", s.auth(s.wgRouterPage))
	mux.HandleFunc("GET /wa/status", s.auth(s.waStatusJSON))
	mux.HandleFunc("GET /wa/qr.png", s.auth(s.waQR))
	mux.HandleFunc("POST /wa/action", s.auth(s.waAction))

	mux.HandleFunc("GET /routers/new", s.auth(s.routerForm))
	mux.HandleFunc("GET /routers/{id}/edit", s.auth(s.routerForm))
	mux.HandleFunc("POST /routers/save", s.auth(s.routerSave))
	mux.HandleFunc("POST /routers/test", s.auth(s.routerTest))
	mux.HandleFunc("POST /routers/ping", s.auth(s.routerPing))
	mux.HandleFunc("POST /routers/{id}/delete", s.auth(s.routerDelete))

	r := func(pattern string, h func(http.ResponseWriter, *http.Request, *store.Router, ros.Client)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" /r/{rid}"+path, s.withRouter(h))
	}
	r("GET /{$}", s.dashboard)
	r("GET /api/stats", s.apiStats)
	r("GET /api/traffic", s.apiTraffic)

	r("GET /hotspot/users", s.users)
	r("GET /hotspot/users/add", s.userForm)
	r("POST /hotspot/users/add", s.userAdd)
	r("POST /hotspot/users/action", s.userAction)
	r("GET /hotspot/users/edit", s.userEdit)
	r("POST /hotspot/users/edit", s.userUpdate)
	r("GET /hotspot/generate", s.generateForm)
	r("POST /hotspot/generate", s.generatePost)
	r("GET /hotspot/print", s.printVouchers)
	r("GET /loginpage", s.loginPage)
	r("POST /loginpage/save", s.loginPageSave)
	r("GET /loginpage/preview", s.loginPagePreview)
	r("GET /loginpage/download", s.loginPageZip)
	r("GET /quickprint", s.quickPage)
	r("POST /quickprint/save", s.quickSave)
	r("POST /quickprint/delete", s.quickDelete)
	r("POST /quickprint/run", s.quickRun)
	r("GET /hotspot/profiles", s.profiles)
	r("GET /hotspot/profiles/form", s.profileForm)
	r("POST /hotspot/profiles/save", s.profileSave)
	r("POST /hotspot/profiles/remove", s.profileRemove)
	r("POST /hotspot/profiles/upgrade", s.profileUpgrade)
	r("GET /hotspot/{kind}", s.hotspotTable)
	r("POST /hotspot/{kind}/remove", s.hotspotRemove)

	r("GET /ppp/secrets", s.pppSecrets)
	r("POST /ppp/secrets/save", s.pppSecretSave)
	r("POST /ppp/secrets/action", s.pppSecretAction)
	r("GET /ppp/profiles", s.pppProfiles)
	r("POST /ppp/profiles/save", s.pppProfileSave)
	r("POST /ppp/profiles/remove", s.pppProfileRemove)
	r("GET /ppp/test", s.pppTestPage)
	r("GET /ppp/active", s.pppActive)
	r("POST /ppp/active/remove", s.pppActiveRemove)
	r("GET /ppp/inactive", s.pppInactive)

	r("GET /vault", s.vaultPage)
	r("POST /vault", s.vaultPost)
	r("GET /apps", s.appsPage)
	r("POST /apps", s.appsInstall)
	mux.HandleFunc("GET /r/{rid}/usage", s.withRouterOpt(s.usagePage, false))
	mux.HandleFunc("GET /r/{rid}/outages", s.withRouterOpt(s.outagePage, false))
	mux.HandleFunc("POST /r/{rid}/outages/delete", s.withRouterOpt(s.outageDelete, false))
	r("GET /alerts", s.alertPage)
	r("POST /alerts", s.alertSave)
	r("GET /billing", s.billing)
	r("POST /billing/config", s.billingConfigSave)
	r("GET /billing/new", s.newCustPage)
	r("POST /billing/new", s.newCustSave)
	mux.HandleFunc("POST /r/{rid}/billing/broadcast", s.withRouterOpt(s.broadcastStart, false))
	mux.HandleFunc("GET /r/{rid}/billing/broadcast", s.withRouterOpt(s.broadcastStatus, false))
	r("POST /billing/customer", s.billingCustomerSave)
	r("POST /billing/customer/delete", s.billingCustomerDelete)
	r("POST /billing/pay", s.billingPay)
	r("POST /billing/defer", s.billingDefer)
	r("GET /billing/ledger", s.billingLedger)
	r("POST /billing/payment/delete", s.billingPaymentDelete)
	r("POST /billing/action", s.billingAction)
	r("POST /billing/wa", s.billingWA)
	r("GET /report", s.report)
	r("GET /report/csv", s.reportCSV)
	r("POST /report/archive", s.archivePost)
	r("POST /report/remove", s.reportRemove)
	r("GET /log", s.logPage)
	r("GET /dhcp-leases", s.dhcpLeases)
	r("GET /traffic", s.traffic)
	r("GET /system/scheduler", s.scheduler)
	r("POST /system/scheduler/action", s.schedulerAction)
	r("POST /system/{op}", s.systemPower)

	return logSlow(compress(s.secure(mux)))
}
