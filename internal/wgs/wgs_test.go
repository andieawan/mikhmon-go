package wgs

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

func freeUDP(t *testing.T) int {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func hx(t *testing.T, b64 string) string {
	h, err := keyHex(b64)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Router tiruan (peer) yang menghubungi server lalu aplikasi membuka TCP ke router lewat terowongan.
func TestTunnelEndToEnd(t *testing.T) {
	spriv, spub, _ := GenKey()
	rpriv, rpub, _ := GenKey()
	port := freeUDP(t)
	m := New()
	defer m.Stop()
	cfg := Config{PrivateKey: spriv, ListenPort: port, Subnet: netip.MustParsePrefix("10.66.0.0/24")}
	rip := netip.MustParseAddr("10.66.0.2")
	if err := m.Apply(cfg, []Peer{{PublicKey: rpub, IP: rip}}); err != nil {
		t.Fatal(err)
	}

	tun, tnet, err := netstack.CreateNetTUN([]netip.Addr{rip}, nil, 1420)
	if err != nil {
		t.Fatal(err)
	}
	dev := device.NewDevice(tun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, ""))
	defer dev.Close()
	if err := dev.IpcSet(fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=10.66.0.1/32\npersistent_keepalive_interval=1\n",
		hx(t, rpriv), hx(t, spub), port)); err != nil {
		t.Fatal(err)
	}
	dev.Up()
	ln, err := tnet.ListenTCP(&net.TCPAddr{Port: 8728})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		l, _ := bufio.NewReader(c).ReadString('\n')
		c.Write([]byte("echo:" + l))
		c.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := m.DialContext(ctx, "tcp", "10.66.0.2:8728")
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("halo\n"))
	got, _ := bufio.NewReader(c).ReadString('\n')
	if got != "echo:halo\n" {
		t.Fatalf("balasan %q", got)
	}
	st := m.Stats()[rpub]
	if st.Handshake.IsZero() || st.RX == 0 {
		t.Fatalf("statistik peer kosong: %+v", st)
	}
	// menambah router lain tidak boleh memutus sesi router yang sudah tersambung
	_, opub, _ := GenKey()
	if err := m.Apply(cfg, []Peer{{PublicKey: rpub, IP: rip}, {PublicKey: opub, IP: netip.MustParseAddr("10.66.0.3"), Endpoint: "127.0.0.1:9"}}); err != nil {
		t.Fatal(err)
	}
	after := m.Stats()
	if a := after[rpub]; a.Endpoint == "" || !a.Handshake.Equal(st.Handshake) {
		t.Fatalf("sesi peer lama hilang setelah Apply: %+v (sebelum %+v)", a, st)
	}
	if after[opub].Endpoint != "127.0.0.1:9" {
		t.Fatalf("endpoint tersimpan tidak dipasang: %+v", after[opub])
	}
	if err := m.Apply(cfg, []Peer{{PublicKey: opub, IP: netip.MustParseAddr("10.66.0.3")}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Stats()[rpub]; ok {
		t.Fatal("peer yang dihapus masih ada")
	}
}

func TestKeys(t *testing.T) {
	priv, pub, err := GenKey()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := base64.StdEncoding.DecodeString(pub); len(b) != 32 {
		t.Fatal("pubkey")
	}
	if p2, _ := PubKey(priv); p2 != pub {
		t.Fatal("pubkey tidak konsisten")
	}
	used := map[string]bool{"10.66.0.2": true}
	a, _ := NextIP(netip.MustParsePrefix("10.66.0.0/24"), used)
	if a.String() != "10.66.0.3" {
		t.Fatal(a)
	}
}
