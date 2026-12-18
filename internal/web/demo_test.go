package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"testing"

	"mikhmon-go/internal/store"
)

// MG_DEMO=1 go test ./internal/web -run TestDemo -timeout 0  → server demo di :8099 dengan router tiruan.
func TestDemo(t *testing.T) {
	if os.Getenv("MG_DEMO") == "" {
		t.Skip()
	}
	fake := newFake()
	for i := 0; i < 12; i++ {
		fake.tables["/ip/hotspot/user"] = append(fake.tables["/ip/hotspot/user"], map[string]any{".id": "*U" + strconv.Itoa(i), "name": "ab" + strconv.Itoa(100+i), "password": "ab" + strconv.Itoa(100+i), "profile": "default", "comment": "vc-344-12.18.26-", "uptime": "1h2m", "bytes-in": "123456789", "bytes-out": "9876543"})
	}
	rs := httptest.NewTLSServer(fake)
	ru, _ := url.Parse(rs.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	port, _ := strconv.Atoi(ru.Port())
	st.SaveRouter(&store.Router{Session: "rizky", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b",
		HotspotName: "RIZKY.NET", DNSName: "rizky.net", Currency: "Rp", Reload: 10, Iface: "ether1", InsecureTLS: true})
	src, _ := os.ReadFile("../../voucher-templates/mikhmon-kecil.html")
	st.SaveTemplate("mikhmon-kecil", string(src))
	st.SetSetting("voucher_tpl", "mikhmon-kecil")
	src2, _ := os.ReadFile("../../voucher-templates/mikhmon-kecil-qr.html")
	st.SaveTemplate("mikhmon-kecil-qr", string(src2))
	app, _ := New(st)
	http.ListenAndServe("127.0.0.1:8099", app.Handler())
}
