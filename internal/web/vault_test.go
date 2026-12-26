package web

import (
	"net/url"
	"strings"
	"testing"
)

func TestVaultRestore(t *testing.T) {
	fake := newFake()
	fake.tables["/ip/hotspot/user"] = []map[string]any{
		{".id": "*0", "name": "default-trial", "default": "true"},
		{".id": "*1", "name": "vc1", "password": "111", "profile": "1jam", "comment": "vc-123-12.26.26-", "uptime": "5m", "bytes-in": "99"},
		{".id": "*2", "name": "vc2", "password": "222", "profile": "1jam", "comment": "vc-123-12.26.26-"},
	}
	fake.tables["/ppp/secret"] = []map[string]any{{".id": "*s", "name": "budi", "password": "Rahasia", "profile": "10M", "service": "pppoe", "remote-address": "10.0.0.9"}}
	st, app, rt := newRouterEnv(t, fake)
	c, release, _ := app.pool.acquire(rt)
	if _, err := app.syncVault(rt, c); err != nil {
		t.Fatal(err)
	}
	release()
	if s := st.VaultStats(rt.ID, "hotspot"); s.Kept != 2 {
		t.Fatalf("hotspot tersimpan: %+v (user default tidak ikut)", s)
	}
	// user terhapus dari router
	fake.mu.Lock()
	fake.tables["/ip/hotspot/user"] = fake.tables["/ip/hotspot/user"][:2]
	fake.tables["/ppp/secret"] = nil
	fake.mu.Unlock()
	w := newWebClient(t, st, app)
	w.get("/r/1/vault")
	w.post("/r/1/vault", url.Values{"act": {"sync"}, "kind": {"hotspot"}})
	if s := st.VaultStats(rt.ID, "hotspot"); s.Deleted != 1 {
		t.Fatalf("terhapus: %+v", s)
	}
	page := w.get("/r/1/vault?kind=ppp")
	if !strings.Contains(page, "budi") {
		t.Fatal("secret terhapus tidak tampil")
	}
	w.post("/r/1/vault", url.Values{"act": {"restore"}, "kind": {"ppp"}, "name": {"budi"}})
	w.post("/r/1/vault", url.Values{"act": {"restore"}, "kind": {"hotspot"}, "name": {"vc2"}})
	fake.mu.Lock()
	defer fake.mu.Unlock()
	var budi, vc2 map[string]any
	for _, x := range fake.tables["/ppp/secret"] {
		if x["name"] == "budi" {
			budi = x
		}
	}
	for _, x := range fake.tables["/ip/hotspot/user"] {
		if x["name"] == "vc2" {
			vc2 = x
		}
	}
	if budi == nil || budi["password"] != "Rahasia" || budi["remote-address"] != "10.0.0.9" || budi["profile"] != "10M" {
		t.Fatalf("budi: %v", budi)
	}
	if vc2 == nil || vc2["password"] != "222" || vc2["comment"] != "vc-123-12.26.26-" || vc2["bytes-in"] != nil {
		t.Fatalf("vc2: %v", vc2)
	}
	if s := st.VaultStats(rt.ID, "ppp"); s.Deleted != 0 || s.Kept != 1 {
		t.Fatalf("setelah dikembalikan: %+v", s)
	}
}
