package web

import (
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// pool menyimpan beberapa koneksi RouterOS per router dan memakainya ulang.
// Satu koneksi API tidak boleh dipakai bersamaan, jadi tiap request meminjam satu koneksi;
// dengan beberapa koneksi, auto-refresh dashboard/traffic tidak menahan klik menu.
const maxConnsPerRouter = 3

var debugRos = os.Getenv("MG_DEBUG") != ""

type pool struct {
	mu      sync.Mutex
	routers map[int64]*routerPool
}

type routerPool struct {
	mu   sync.Mutex
	cond *sync.Cond
	rt   store.Router
	gen  int
	idle []*pconn
	open int
}

type pconn struct {
	c        ros.Client
	gen      int
	lastUsed time.Time // terakhir dipakai request sungguhan
	lastPing time.Time // terakhir dicek keepalive
}

// Koneksi lewat tunnel/NAT sering diputus diam-diam bila lama tidak ada trafik; request pertama
// setelahnya harus menunggu timeout + sambung ulang (bisa >10 detik). Keepalive ringan menjaga
// koneksi tetap hidup dan membuang yang mati sebelum dipakai user.
const (
	keepaliveEvery = 20 * time.Second
	pingTimeout    = 5 * time.Second
	idleClose      = 30 * time.Minute
)

func newPool() *pool {
	p := &pool{routers: map[int64]*routerPool{}}
	go func() {
		for range time.Tick(keepaliveEvery) {
			p.closeIdle(idleClose)
			p.keepalive()
		}
	}()
	return p
}

func sameConn(a, b *store.Router) bool {
	return a.Host == b.Host && a.Port == b.Port && a.Username == b.Username && a.Password == b.Password &&
		a.ConnType == b.ConnType && a.InsecureTLS == b.InsecureTLS && a.WGIP == b.WGIP
}

func (p *pool) get(rt *store.Router) *routerPool {
	p.mu.Lock()
	rp := p.routers[rt.ID]
	if rp == nil {
		rp = &routerPool{rt: *rt}
		rp.cond = sync.NewCond(&rp.mu)
		p.routers[rt.ID] = rp
	}
	p.mu.Unlock()
	rp.mu.Lock()
	if !sameConn(&rp.rt, rt) { // setting router berubah -> buang koneksi lama
		rp.dropIdleLocked()
		rp.gen++
	}
	rp.rt = *rt
	rp.mu.Unlock()
	return rp
}

func (rp *routerPool) dropIdleLocked() {
	for _, pc := range rp.idle {
		pc.c.Close()
	}
	rp.open -= len(rp.idle)
	rp.idle = nil
	rp.cond.Broadcast()
}

// acquire meminjam koneksi (menunggu jika semua sedang dipakai). Panggil release() setelah selesai.
func (p *pool) acquire(rt *store.Router) (ros.Client, func(), error) {
	return p.get(rt).borrow(true)
}

// tryAcquire meminjam koneksi tambahan hanya jika langsung tersedia (tanpa menunggu).
func (p *pool) tryAcquire(rt *store.Router) (ros.Client, func(), bool) {
	c, rel, err := p.get(rt).borrow(false)
	return c, rel, err == nil && c != nil
}

func (rp *routerPool) borrow(wait bool) (ros.Client, func(), error) {
	rp.mu.Lock()
	for len(rp.idle) == 0 && rp.open >= maxConnsPerRouter {
		if !wait {
			rp.mu.Unlock()
			return nil, nil, nil
		}
		rp.cond.Wait()
	}
	var pc *pconn
	if n := len(rp.idle); n > 0 {
		pc = rp.idle[n-1]
		rp.idle = rp.idle[:n-1]
		rp.mu.Unlock()
	} else {
		rp.open++
		rt, gen := rp.rt, rp.gen
		rp.mu.Unlock()
		t0 := time.Now()
		c, err := dial(&rt)
		if d := time.Since(t0); d > 2*time.Second || debugRos {
			log.Printf("[ros %s] dial %v err=%v", rt.Session, d.Round(time.Millisecond), err)
		}
		if err != nil {
			rp.mu.Lock()
			rp.open--
			rp.cond.Signal()
			rp.mu.Unlock()
			return nil, nil, err
		}
		pc = &pconn{c: c, gen: gen}
	}
	rc := &retryClient{rp: rp, pc: pc}
	released := false
	return rc, func() {
		rp.mu.Lock()
		defer rp.mu.Unlock()
		if released {
			return
		}
		released = true
		if pc.c == nil || pc.gen != rp.gen {
			if pc.c != nil {
				pc.c.Close()
			}
			rp.open--
		} else {
			pc.lastUsed = time.Now()
			rp.idle = append(rp.idle, pc)
		}
		rp.cond.Signal()
	}, nil
}

func (p *pool) invalidate(id int64) {
	p.mu.Lock()
	rp := p.routers[id]
	p.mu.Unlock()
	if rp != nil {
		rp.mu.Lock()
		rp.gen++
		rp.dropIdleLocked()
		rp.mu.Unlock()
	}
}

// list: salinan daftar pool per router (supaya kunci p.mu tidak ditahan lama).
func (p *pool) list() []*routerPool {
	p.mu.Lock()
	defer p.mu.Unlock()
	list := make([]*routerPool, 0, len(p.routers))
	for _, rp := range p.routers {
		list = append(list, rp)
	}
	return list
}

func (p *pool) closeIdle(idle time.Duration) {
	list := p.list()
	for _, rp := range list {
		rp.mu.Lock()
		keep := rp.idle[:0]
		for _, pc := range rp.idle {
			if time.Since(pc.lastUsed) > idle {
				pc.c.Close()
				rp.open--
			} else {
				keep = append(keep, pc)
			}
		}
		rp.idle = keep
		rp.mu.Unlock()
	}
}

// keepalive mengirim perintah ringan ke koneksi menganggur. Koneksi dikeluarkan dari daftar idle
// selama dicek; yang gagal/terlalu lama dibuang (request berikutnya akan dial baru).
func (p *pool) keepalive() {
	list := p.list()
	for _, rp := range list {
		rp.mu.Lock()
		var check []*pconn
		keep := rp.idle[:0]
		for _, pc := range rp.idle {
			last := pc.lastUsed
			if pc.lastPing.After(last) {
				last = pc.lastPing
			}
			if time.Since(last) >= keepaliveEvery-time.Second {
				check = append(check, pc)
			} else {
				keep = append(keep, pc)
			}
		}
		rp.idle = keep
		rp.mu.Unlock()
		for _, pc := range check {
			go rp.ping(pc)
		}
	}
}

func (rp *routerPool) ping(pc *pconn) {
	done := make(chan error, 1)
	go func() {
		_, err := pc.c.Print("/system/identity", nil, "name")
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-time.After(pingTimeout):
		err = fmt.Errorf("ping timeout")
		pc.c.Close() // membuka blokir Read
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if err != nil || pc.gen != rp.gen {
		if err == nil {
			pc.c.Close()
		} else if debugRos {
			log.Printf("[ros %s] keepalive: buang koneksi: %v", rp.rt.Session, err)
		}
		rp.open--
	} else {
		pc.lastPing = time.Now()
		rp.idle = append(rp.idle, pc)
	}
	rp.cond.Signal()
}

// retryClient: jika koneksi ternyata putus (router reboot, timeout), sambung ulang lalu ulangi
// perintah baca SEKALI. Perintah tulis tidak diulang otomatis.
type retryClient struct {
	rp      *routerPool
	pc      *pconn
	timeout time.Duration // >0: batas waktu khusus (juga dipasang ulang setelah sambung ulang)
}

func (r *retryClient) SetTimeout(d time.Duration) time.Duration {
	old := r.timeout
	r.timeout = d
	if t, ok := r.pc.c.(ros.Timeouter); ok && r.pc.c != nil {
		prev := t.SetTimeout(d)
		if old == 0 {
			old = prev
		}
	}
	return old
}

func (r *retryClient) reconnect() error {
	if r.pc.c != nil {
		r.pc.c.Close()
	}
	r.pc.c = nil
	r.rp.mu.Lock()
	rt := r.rp.rt
	r.rp.mu.Unlock()
	c, err := dial(&rt)
	if err != nil {
		return fmt.Errorf("sambung ulang gagal: %w", err)
	}
	r.pc.c = c
	if t, ok := c.(ros.Timeouter); ok && r.timeout > 0 {
		t.SetTimeout(r.timeout)
	}
	return nil
}

func (r *retryClient) do(name, path string, retry bool, f func(c ros.Client) error) error {
	t0 := time.Now()
	if r.pc.c == nil {
		if err := r.reconnect(); err != nil {
			return err
		}
	}
	err := f(r.pc.c)
	if err != nil && ros.IsConnErr(err) {
		if rerr := r.reconnect(); rerr != nil {
			return err
		}
		if retry {
			err = f(r.pc.c)
		}
	}
	if debugRos {
		log.Printf("[ros %s] %s %s %v err=%v", r.rp.rt.Session, name, path, time.Since(t0).Round(time.Millisecond), err)
	}
	return err
}

func (r *retryClient) Print(path string, filter map[string]string, props ...string) (out []ros.Item, err error) {
	err = r.do("print", path, true, func(c ros.Client) (e error) { out, e = c.Print(path, filter, props...); return })
	return
}

func (r *retryClient) Add(path string, a map[string]string) (id string, err error) {
	err = r.do("add", path, false, func(c ros.Client) (e error) { id, e = c.Add(path, a); return })
	return
}

func (r *retryClient) Set(path, id string, a map[string]string) error {
	return r.do("set", path, true, func(c ros.Client) error { return c.Set(path, id, a) }) // set idempoten
}

func (r *retryClient) Remove(path string, ids ...string) error {
	return r.do("remove", path, false, func(c ros.Client) error { return c.Remove(path, ids...) })
}

func (r *retryClient) Exec(path string, a map[string]string) (out []ros.Item, err error) {
	err = r.do("exec", path, false, func(c ros.Client) (e error) { out, e = c.Exec(path, a); return })
	return
}

func (r *retryClient) Close() error { return nil } // dimiliki pool
