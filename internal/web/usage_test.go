package web

import (
	"strconv"
	"testing"
	"time"

	"mikhmon-go/internal/store"
)

func TestUsageSampling(t *testing.T) {
	fake := newFake()
	st, app, rt := newRouterEnv(t, fake)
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
	app2, _ := New(st)  // aplikasi diupdate/restart: penghitung terakhir diambil dari database
	set("*B", 30, 500)
	app2.sampleUsage(rt) // +20, +100
	u := st.UsageMonth(rt.ID, "2026-12")
	if len(u) != 1 || u[0].Up != 80 || u[0].Down != 2500 {
		t.Fatalf("pemakaian: %+v", u)
	}
}

func TestIncidentsWithoutNotifications(t *testing.T) {
	fake := newFake()
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*1", "name": "budi"}}
	fake.tables["/ppp/active"] = []map[string]any{{".id": "*a", "name": "budi"}}
	st, app, rt := newRouterEnv(t, fake)
	st.SaveCustomer(&store.Customer{RouterID: rt.ID, Secret: "budi", Fee: 1, Active: true})
	t0 := time.Now()
	app.checkAlerts(rt, t0) // notifikasi belum diaktifkan
	fake.mu.Lock()
	fake.tables["/ppp/active"] = nil
	fake.mu.Unlock()
	for i := 1; i <= 6; i++ {
		app.checkAlerts(rt, t0.Add(time.Duration(i)*time.Minute))
	}
	found := false
	for _, in := range st.Incidents(rt.ID, "2000-01-01 00:00:00", "2100-01-01 00:00:00") {
		found = found || (in.Kind == "ppp" && in.Target == "budi")
	}
	if !found {
		t.Fatal("PPPoE putus harus tercatat walau notifikasi WA mati")
	}
}
