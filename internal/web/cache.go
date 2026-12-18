package web

import (
	"strconv"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// cache sederhana di memori untuk data router yang jarang berubah.
type memCache struct {
	mu sync.Mutex
	m  map[string]cacheEntry
}

type cacheEntry struct {
	v   any
	exp time.Time
}

func (mc *memCache) get(k string) (any, bool) {
	mc.mu.Lock()
	defer mc.mu.Unlock()
	e, ok := mc.m[k]
	if !ok || time.Now().After(e.exp) {
		return nil, false
	}
	return e.v, true
}

func (mc *memCache) set(k string, v any, ttl time.Duration) {
	mc.mu.Lock()
	if mc.m == nil {
		mc.m = map[string]cacheEntry{}
	}
	mc.m[k] = cacheEntry{v, time.Now().Add(ttl)}
	mc.mu.Unlock()
}

func (mc *memCache) dropPrefix(p string) {
	mc.mu.Lock()
	for k := range mc.m {
		if len(k) >= len(p) && k[:len(p)] == p {
			delete(mc.m, k)
		}
	}
	mc.mu.Unlock()
}

func rkey(rt *store.Router, k string) string { return strconv.FormatInt(rt.ID, 10) + ":" + k }

// rnow: jam router, dihitung dari selisih jam yang di-cache 10 menit (hemat satu permintaan per halaman).
func (s *Server) rnow(rt *store.Router, c ros.Client) time.Time {
	if v, ok := s.cache.get(rkey(rt, "clockoff")); ok {
		return time.Now().Add(v.(time.Duration))
	}
	t := routerNow(c)
	s.cache.set(rkey(rt, "clockoff"), time.Until(t), 10*time.Minute)
	return t
}

// ifaceName: nama interface traffic (Mikhmon menyimpan nomor urut), di-cache 10 menit.
func (s *Server) ifaceName(rt *store.Router, c ros.Client) string {
	k := rkey(rt, "iface:"+rt.Iface)
	if v, ok := s.cache.get(k); ok {
		return v.(string)
	}
	n := resolveIface(c, rt.Iface)
	s.cache.set(k, n, 10*time.Minute)
	return n
}

// count menghitung item tanpa mengunduh isinya (count-only); fallback ke daftar .id.
func count(c ros.Client, path string) int {
	if res, err := c.Exec(path+"/print", map[string]string{"count-only": ""}); err == nil && len(res) > 0 {
		if n, err := strconv.Atoi(res[0]["ret"]); err == nil {
			return n
		}
	}
	l, err := c.Print(path, nil, ".id")
	if err != nil {
		return 0
	}
	return len(l)
}
