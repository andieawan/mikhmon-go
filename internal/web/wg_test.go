package web

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"mikhmon-go/internal/store"
	"mikhmon-go/internal/wgs"
)

func b64hex(t *testing.T, s string) string {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

// Tambah router lewat WireGuard: simpan form → script → router tiruan tersambung → dashboard terbuka.
func TestRouterViaWireGuard(t *testing.T) {
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	port := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()

	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	app, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	defer app.wg.Stop()
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	resp, _ := cl.Get(ts.URL + "/account")
	b, _ := io.ReadAll(resp.Body)
	csrf := csrfRe.FindStringSubmatch(string(b))[1]

	cl.PostForm(ts.URL+"/wireguard", url.Values{"csrf": {csrf}, "endpoint": {fmt.Sprintf("127.0.0.1:%d", port)}, "port": {fmt.Sprint(port)}, "subnet": {"10.77.0.0/24"}})
	resp, _ = cl.PostForm(ts.URL+"/routers/save", url.Values{"csrf": {csrf}, "session": {"wgrt"}, "via": {"wg"}, "wgport": {"443"},
		"conn_type": {"rest"}, "username": {"a"}, "password": {"b"}, "insecure_tls": {"on"}, "currency": {"Rp"}, "iface": {"ether1"}})
	b, _ = io.ReadAll(resp.Body)
	page := string(b)
	if !strings.Contains(resp.Request.URL.Path, "/routers/1/wireguard") || !strings.Contains(page, "/interface wireguard add name=wg-mikhmon") ||
		!strings.Contains(page, fmt.Sprintf("endpoint-port=%d", port)) || !strings.Contains(page, "10.77.0.2/24") {
		t.Fatalf("halaman script salah (%s):\n%s", resp.Request.URL, page)
	}
	rt, _ := st.Router(1)
	if rt.WGIP != "10.77.0.2" || rt.WGKey == "" || rt.Port != 443 {
		t.Fatalf("router: %+v", rt)
	}
	if running, err := app.wg.State(); !running {
		t.Fatalf("server WG tidak jalan: %v", err)
	}

	// router tiruan di ujung terowongan
	spub, _ := wgs.PubKey(st.WGSettings().PrivateKey)
	tun, tnet, _ := netstack.CreateNetTUN([]netip.Addr{netip.MustParseAddr("10.77.0.2")}, nil, 1420)
	dev := device.NewDevice(tun, conn.NewDefaultBind(), device.NewLogger(device.LogLevelError, ""))
	defer dev.Close()
	if err := dev.IpcSet(fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=10.77.0.1/32\npersistent_keepalive_interval=1\n",
		b64hex(t, rt.WGKey), b64hex(t, spub), port)); err != nil {
		t.Fatal(err)
	}
	dev.Up()
	ln, err := tnet.ListenTCP(&net.TCPAddr{Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	rsrv := httptest.NewUnstartedServer(newFake())
	rsrv.Listener = ln
	rsrv.StartTLS()
	defer rsrv.Close()

	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, _ = cl.Get(ts.URL + "/r/1/")
		b, _ = io.ReadAll(resp.Body)
		if resp.StatusCode == 200 && strings.Contains(string(b), "Total user hotspot") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dashboard lewat WireGuard gagal (%d):\n%s", resp.StatusCode, b)
		}
		time.Sleep(500 * time.Millisecond)
	}
	resp, _ = cl.Get(ts.URL + "/wireguard/status")
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), `"connected":true`) {
		t.Fatalf("status: %s", b)
	}
	resp, _ = cl.PostForm(ts.URL+"/routers/test", url.Values{"csrf": {csrf}, "id": {"1"}, "via": {"wg"}, "wgport": {"443"}, "conn_type": {"rest"}, "username": {"a"}, "insecure_tls": {"on"}})
	b, _ = io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "Terhubung") {
		t.Fatalf("tes koneksi: %s", b)
	}
}
