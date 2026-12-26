package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"mikhmon-go/internal/store"
	"mikhmon-go/internal/wgs"
)

// wgDialFn: jalur koneksi lewat server WireGuard bawaan (diisi saat Server dibuat).
var wgDialFn func(ctx context.Context, network, addr string) (net.Conn, error)

const wgIfName = "wg-mikhmon"

// wgSettings mengembalikan pengaturan server WG; private key dibuat otomatis saat pertama kali.
func (s *Server) wgSettings() store.WGSettings {
	w := s.st.WGSettings()
	if w.PrivateKey == "" {
		if priv, _, err := wgs.GenKey(); err == nil {
			w.PrivateKey = priv
			s.st.SaveWGSettings(w)
		}
	}
	if w.Port == 0 {
		w.Port = 51820
	}
	return w
}

func wgPrefix(w store.WGSettings) netip.Prefix {
	p, err := netip.ParsePrefix(w.Subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() > 29 {
		p = netip.MustParsePrefix("10.66.0.0/24")
	}
	return p.Masked()
}

// wgSync menyalakan/memperbarui server WireGuard sesuai router yang memakai jalur WG.
// Bila tidak ada router WG, server dimatikan (port UDP tidak dibuka).
func (s *Server) wgSync() error {
	routers, err := s.st.Routers()
	if err != nil {
		return err
	}
	var peers []wgs.Peer
	for _, rt := range routers {
		if !rt.ViaWG() || rt.WGKey == "" {
			continue
		}
		pub, err := wgs.PubKey(rt.WGKey)
		ip, err2 := netip.ParseAddr(rt.WGIP)
		if err != nil || err2 != nil {
			continue
		}
		peers = append(peers, wgs.Peer{PublicKey: pub, IP: ip, Endpoint: s.st.Setting("wg_ep:"+pub, "")})
	}
	if len(peers) == 0 {
		s.wg.Stop()
		return nil
	}
	w := s.wgSettings()
	err = s.wg.Apply(wgs.Config{PrivateKey: w.PrivateKey, ListenPort: w.Port, Subnet: wgPrefix(w)}, peers)
	if err != nil {
		log.Printf("wireguard: %v", err)
	}
	return err
}

// wgWatch menyimpan endpoint terakhir tiap router, supaya setelah Go-Router restart
// server bisa langsung memulai handshake tanpa menunggu router mencoba ulang (±2 menit).
func (s *Server) wgWatch() {
	last := map[string]string{}
	for range time.Tick(time.Minute) {
		for pub, st := range s.wg.Stats() {
			if st.Endpoint != "" && last[pub] != st.Endpoint {
				if s.st.SetSetting("wg_ep:"+pub, st.Endpoint) == nil {
					last[pub] = st.Endpoint
				}
			}
		}
	}
}

// wgAssign memberi router alamat & key terowongan (dipertahankan bila sudah punya).
func (s *Server) wgAssign(rt *store.Router) error {
	if rt.ID != 0 {
		if old, err := s.st.Router(rt.ID); err == nil && old.ViaWG() && old.WGKey != "" {
			rt.WGIP, rt.WGKey, rt.Host = old.WGIP, old.WGKey, old.WGIP
			return nil
		}
	}
	routers, _ := s.st.Routers()
	used := map[string]bool{}
	for _, o := range routers {
		if o.ViaWG() {
			used[o.WGIP] = true
		}
	}
	ip, err := wgs.NextIP(wgPrefix(s.wgSettings()), used)
	if err != nil {
		return err
	}
	priv, _, err := wgs.GenKey()
	if err != nil {
		return err
	}
	rt.WGIP, rt.WGKey, rt.Host = ip.String(), priv, ip.String()
	return nil
}

// wgEndpoint: alamat publik server untuk router (host, port). ok=false bila belum diisi.
func wgEndpoint(w store.WGSettings) (host string, port int, ok bool) {
	ep := strings.TrimSpace(w.Endpoint)
	if ep == "" {
		return "", 0, false
	}
	if h, p, err := net.SplitHostPort(ep); err == nil {
		n, _ := strconv.Atoi(p)
		return h, n, n > 0
	}
	return ep, w.Port, true
}

// wgScript: perintah RouterOS v7 untuk ditempel di Terminal router (bisa diulang tanpa dobel).
func (s *Server) wgScript(rt *store.Router) (string, error) {
	w := s.wgSettings()
	host, port, ok := wgEndpoint(w)
	if !ok {
		return "", fmt.Errorf("alamat publik server WireGuard belum diisi")
	}
	spub, err := wgs.PubKey(w.PrivateKey)
	if err != nil {
		return "", err
	}
	pfx := wgPrefix(w)
	server := pfx.Addr().Next()
	c := `"Go-Router"`
	var b strings.Builder
	fmt.Fprintf(&b, "# Go-Router: terowongan WireGuard untuk router %s (RouterOS v7)\n", rt.Session)
	fmt.Fprintf(&b, "/interface wireguard peers remove [find interface=%s]\n", wgIfName)
	fmt.Fprintf(&b, "/ip address remove [find interface=%s]\n", wgIfName)
	fmt.Fprintf(&b, "/ip firewall filter remove [find comment=%s or comment=\"Mikhmon-Go\"]\n", c)
	fmt.Fprintf(&b, "/interface wireguard remove [find name=%s]\n", wgIfName)
	fmt.Fprintf(&b, "/interface wireguard add name=%s mtu=1360 private-key=\"%s\" comment=%s\n", wgIfName, rt.WGKey, c)
	fmt.Fprintf(&b, "/interface wireguard peers add interface=%s public-key=\"%s\" endpoint-address=%s endpoint-port=%d allowed-address=%s/32 persistent-keepalive=25s comment=%s\n",
		wgIfName, spub, host, port, server, c)
	fmt.Fprintf(&b, "/ip address add address=%s/%d interface=%s comment=%s\n", rt.WGIP, pfx.Bits(), wgIfName, c)
	fmt.Fprintf(&b, ":if ([:len [/ip firewall filter find dynamic=no]] > 0) do={/ip firewall filter add chain=input in-interface=%s protocol=tcp dst-port=%d action=accept comment=%s place-before=[:pick [/ip firewall filter find dynamic=no] 0]} else={/ip firewall filter add chain=input in-interface=%s protocol=tcp dst-port=%d action=accept comment=%s}\n",
		wgIfName, rt.Port, c, wgIfName, rt.Port, c)
	return b.String(), nil
}

type wgPeerRow struct {
	R         *store.Router
	Pub       string
	Stat      wgs.PeerStat
	Connected bool
	Ago       string
}

func agoID(t time.Time) string {
	if t.IsZero() {
		return "belum pernah"
	}
	d := time.Since(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d detik lalu", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d menit lalu", int(d.Minutes()))
	default:
		return t.Format("02/01 15:04")
	}
}

func (s *Server) wgRows() []wgPeerRow {
	routers, _ := s.st.Routers()
	stats := s.wg.Stats()
	var rows []wgPeerRow
	for _, rt := range routers {
		if !rt.ViaWG() {
			continue
		}
		pub, _ := wgs.PubKey(rt.WGKey)
		st := stats[pub]
		rows = append(rows, wgPeerRow{R: rt, Pub: pub, Stat: st, Ago: agoID(st.Handshake),
			Connected: !st.Handshake.IsZero() && time.Since(st.Handshake) < 3*time.Minute})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].R.Session < rows[j].R.Session })
	return rows
}

// ---------- halaman ----------

func (s *Server) wgPage(w http.ResponseWriter, r *http.Request) {
	ws := s.wgSettings()
	running, err := s.wg.State()
	pub, _ := wgs.PubKey(ws.PrivateKey)
	errStr := ""
	if err != nil {
		errStr = err.Error()
	}
	routers, _ := s.st.Routers()
	s.render(w, r, "wireguard", &Page{Title: "WireGuard", Active: "wireguard", Data: map[string]any{
		"Routers": routers, "S": ws, "Pub": pub, "Running": running, "Err": errStr, "Rows": s.wgRows(), "Server": wgPrefix(ws).Addr().Next().String(),
	}})
}

func (s *Server) wgSave(w http.ResponseWriter, r *http.Request) {
	ws := s.wgSettings()
	port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	if err != nil || port < 1 || port > 65535 {
		s.flash(r, "Port UDP tidak valid.")
		redirect(w, r, "/wireguard")
		return
	}
	subnet := strings.TrimSpace(r.FormValue("subnet"))
	p, err := netip.ParsePrefix(subnet)
	if err != nil || !p.Addr().Is4() || p.Bits() < 16 || p.Bits() > 29 {
		s.flash(r, "Subnet harus IPv4 /16–/29, mis. 10.66.0.0/24.")
		redirect(w, r, "/wireguard")
		return
	}
	if p.Masked().String() != wgPrefix(ws).String() && len(s.wgRows()) > 0 {
		s.flash(r, "Subnet tidak bisa diubah selama masih ada router yang memakai WireGuard.")
		redirect(w, r, "/wireguard")
		return
	}
	ws.Port, ws.Subnet = port, p.Masked().String()
	ws.Endpoint = strings.TrimSpace(r.FormValue("endpoint"))
	if r.FormValue("regen") == "on" {
		priv, _, _ := wgs.GenKey()
		ws.PrivateKey = priv
	}
	if err := s.st.SaveWGSettings(ws); err != nil {
		s.flash(r, "Gagal menyimpan: "+err.Error())
	} else if err := s.wgSync(); err != nil {
		s.flash(r, "Tersimpan, tetapi server WireGuard gagal jalan: "+err.Error())
	} else {
		msg := "Pengaturan WireGuard tersimpan."
		if len(s.wgRows()) == 0 {
			msg += " Server baru menyala setelah ada router yang memakai jalur WireGuard: buka Setting Router → Jalur koneksi → WireGuard Go-Router."
		}
		if r.FormValue("regen") == "on" {
			msg += " Key server baru — tempel ulang script di semua router WireGuard."
		}
		s.flash(r, msg)
	}
	redirect(w, r, "/wireguard")
}

// wgRouterPage: script & status untuk satu router.
func (s *Server) wgRouterPage(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	rt, err := s.st.Router(id)
	if err != nil || !rt.ViaWG() {
		http.NotFound(w, r)
		return
	}
	script, serr := s.wgScript(rt)
	errStr := ""
	if serr != nil {
		errStr = serr.Error()
	}
	var row wgPeerRow
	for _, x := range s.wgRows() {
		if x.R.ID == id {
			row = x
		}
	}
	running, _ := s.wg.State()
	s.render(w, r, "wg_router", &Page{Title: "WireGuard · " + rt.Session, Router: rt, Active: "routers", Data: map[string]any{
		"R": rt, "Script": script, "Err": errStr, "Row": row, "Running": running,
	}})
}

// wgStatusJSON: dipakai halaman untuk memantau handshake tanpa reload.
func (s *Server) wgStatusJSON(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{}
	for _, x := range s.wgRows() {
		out[strconv.FormatInt(x.R.ID, 10)] = map[string]any{"connected": x.Connected, "ago": x.Ago, "endpoint": x.Stat.Endpoint,
			"rx": fmtBytes(strconv.FormatInt(x.Stat.RX, 10)), "tx": fmtBytes(strconv.FormatInt(x.Stat.TX, 10))}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
