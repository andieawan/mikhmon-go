// Package wgs menjalankan server WireGuard userspace (tanpa modul kernel/root) di dalam aplikasi.
// Router MikroTik tersambung sebagai peer, lalu aplikasi membuka koneksi API ke router lewat
// terowongan itu (netstack). Cocok untuk router tanpa IP publik / di balik NAT.
package wgs

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

// Peer adalah satu router.
type Peer struct {
	PublicKey string // base64
	IP        netip.Addr
	Endpoint  string // ip:port terakhir yang diketahui (opsional) — agar server bisa memulai handshake setelah restart
}

// Config server.
type Config struct {
	PrivateKey string // base64
	ListenPort int
	Subnet     netip.Prefix
}

// ServerIP: alamat pertama di subnet (mis. 10.66.0.1).
func (c Config) ServerIP() netip.Addr { return c.Subnet.Masked().Addr().Next() }

type Manager struct {
	mu    sync.Mutex
	cfg   Config
	dev   *device.Device
	tnet  *netstack.Net
	err   error
	peers map[string]netip.Addr // public key hex -> IP yang sedang terpasang
}

func New() *Manager { return &Manager{} }

var ErrOff = errors.New("server WireGuard belum aktif (isi pengaturan di menu WireGuard)")

// Apply menyalakan server atau memperbarui daftar peer. Perubahan key/port/subnet membuat ulang device.
func (m *Manager) Apply(cfg Config, peers []Peer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dev != nil && (cfg != m.cfg) {
		m.dev.Close()
		m.dev, m.tnet, m.peers = nil, nil, nil
	}
	if m.dev == nil {
		tun, tnet, err := netstack.CreateNetTUN([]netip.Addr{cfg.ServerIP()}, nil, 1360) // aman untuk jalur L2TP/PPPoE (MTU luar ≥1420)
		if err != nil {
			m.err = err
			return err
		}
		dev := device.NewDevice(tun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, "wireguard: "))
		priv, err := keyHex(cfg.PrivateKey)
		if err != nil {
			dev.Close()
			m.err = err
			return err
		}
		if err := dev.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=%d\n", priv, cfg.ListenPort)); err != nil {
			dev.Close()
			m.err = fmt.Errorf("port UDP %d: %w", cfg.ListenPort, err)
			return m.err
		}
		if err := dev.Up(); err != nil {
			dev.Close()
			m.err = err
			return err
		}
		m.dev, m.tnet, m.cfg, m.peers = dev, tnet, cfg, map[string]netip.Addr{}
	}
	// Perbarui peer secara bertahap (bukan replace_peers): peer yang tidak berubah tetap
	// memegang sesi & endpoint-nya, jadi menyimpan pengaturan router tidak memutus terowongan.
	want := map[string]Peer{}
	for _, p := range peers {
		if pub, err := keyHex(p.PublicKey); err == nil {
			want[pub] = p
		}
	}
	var b strings.Builder
	for pub := range m.peers {
		if _, ok := want[pub]; !ok {
			fmt.Fprintf(&b, "public_key=%s\nremove=true\n", pub)
		}
	}
	for pub, p := range want {
		old, had := m.peers[pub]
		if had && old == p.IP {
			continue
		}
		fmt.Fprintf(&b, "public_key=%s\nreplace_allowed_ips=true\nallowed_ip=%s/32\npersistent_keepalive_interval=25\n", pub, p.IP)
		if !had && p.Endpoint != "" {
			if ap, err := netip.ParseAddrPort(p.Endpoint); err == nil {
				fmt.Fprintf(&b, "endpoint=%s\n", ap)
			}
		}
	}
	if b.Len() > 0 {
		if err := m.dev.IpcSet(b.String()); err != nil {
			m.err = err
			return err
		}
	}
	for pub := range m.peers {
		if _, ok := want[pub]; !ok {
			delete(m.peers, pub)
		}
	}
	for pub, p := range want {
		m.peers[pub] = p.IP
	}
	m.err = nil
	return nil
}

func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.dev != nil {
		m.dev.Close()
		m.dev, m.tnet, m.peers = nil, nil, nil
	}
}

// Running dan error terakhir (mis. port UDP sudah dipakai).
func (m *Manager) State() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dev != nil, m.err
}

// DialContext membuka koneksi TCP ke router lewat terowongan.
func (m *Manager) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	m.mu.Lock()
	tnet := m.tnet
	m.mu.Unlock()
	if tnet == nil {
		return nil, ErrOff
	}
	return tnet.DialContext(ctx, network, addr)
}

// PeerStat: status satu peer.
type PeerStat struct {
	Handshake time.Time
	Endpoint  string
	RX, TX    int64
}

// Stats per public key (base64).
func (m *Manager) Stats() map[string]PeerStat {
	m.mu.Lock()
	dev := m.dev
	m.mu.Unlock()
	out := map[string]PeerStat{}
	if dev == nil {
		return out
	}
	s, err := dev.IpcGet()
	if err != nil {
		return out
	}
	var cur string
	var st PeerStat
	flush := func() {
		if cur != "" {
			out[cur] = st
		}
	}
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "public_key":
			flush()
			raw, _ := hex.DecodeString(v)
			cur, st = base64.StdEncoding.EncodeToString(raw), PeerStat{}
		case "last_handshake_time_sec":
			if n, _ := strconv.ParseInt(v, 10, 64); n > 0 {
				st.Handshake = time.Unix(n, 0)
			}
		case "endpoint":
			st.Endpoint = v
		case "rx_bytes":
			st.RX, _ = strconv.ParseInt(v, 10, 64)
		case "tx_bytes":
			st.TX, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	flush()
	return out
}

// GenKey membuat pasangan key WireGuard (base64), sama seperti `wg genkey | wg pubkey`.
func GenKey() (priv, pub string, err error) {
	var k [32]byte
	if _, err = rand.Read(k[:]); err != nil {
		return
	}
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
	priv = base64.StdEncoding.EncodeToString(k[:])
	pub, err = PubKey(priv)
	return
}

// PubKey menghitung public key dari private key base64.
func PubKey(priv string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(priv)
	if err != nil || len(raw) != 32 {
		return "", errors.New("private key WireGuard tidak valid")
	}
	k, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func keyHex(b64 string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(raw) != 32 {
		return "", errors.New("key WireGuard tidak valid")
	}
	return hex.EncodeToString(raw), nil
}

// NextIP memilih alamat kosong berikutnya di subnet (mulai .2; .1 untuk server).
func NextIP(subnet netip.Prefix, used map[string]bool) (netip.Addr, error) {
	a := subnet.Masked().Addr().Next().Next()
	for ; subnet.Contains(a); a = a.Next() {
		if !used[a.String()] && subnet.Contains(a.Next()) { // hindari alamat broadcast
			return a, nil
		}
	}
	return netip.Addr{}, errors.New("subnet WireGuard penuh")
}
