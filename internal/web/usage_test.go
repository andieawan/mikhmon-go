package web

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	"mikhmon-go/internal/store"
)

func TestUsageSampling(t *testing.T) {
	fake := newFake()
	rsrv := httptest.NewTLSServer(fake)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"})
	app, _ := New(st)
	rt, _ := st.Router(1)
	set := func(id string, rx, tx int64) {
		fake.mu.Lock()
		fake.tables["/ppp/active"] = []map[string]any{{".id": id, "name": "budi"}}
		fake.tables["/interface"] = []map[string]any{
			{".id": "*1", "name": "ether1", "type": "ether", "rx-byte": "999", "tx-byte": "999"},
			{".id": "*2", "name": "<pppoe-budi>", "type": "pppoe-in", "rx-byte": strconv.FormatInt(rx, 10), "tx-byte": strconv.FormatInt(tx, 10)},
		}
		fake.mu.Unlock()
	}
	set("*A", 100, 1000)
	app.sampleUsage(rt) // patokan
	set("*A", 150, 3000)
	app.sampleUsage(rt) // +50 up, +2000 down
	set("*B", 10, 400)
	app.sampleUsage(rt) // sesi baru: +10, +400
	u := st.UsageMonth(rt.ID, "2026-12")
	if len(u) != 1 || u[0].Up != 60 || u[0].Down != 2400 {
		t.Fatalf("pemakaian: %+v", u)
	}
}
