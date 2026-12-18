package web

import (
	"fmt"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// pool menyimpan satu koneksi RouterOS per router dan memakainya ulang antar-request.
// Klien API RouterOS tidak aman dipakai bersamaan, jadi tiap router dikunci (mutex)
// selama satu request; request ke router berbeda tetap berjalan paralel.
type pool struct {
	mu    sync.Mutex
	conns map[int64]*pooledConn
}

type pooledConn struct {
	mu       sync.Mutex
	rt       store.Router
	c        ros.Client
	lastUsed time.Time
}

func newPool() *pool {
	p := &pool{conns: map[int64]*pooledConn{}}
	go func() {
		for range time.Tick(time.Minute) {
			p.closeIdle(5 * time.Minute)
		}
	}()
	return p
}

func (p *pool) entry(rt *store.Router) *pooledConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	pc := p.conns[rt.ID]
	if pc == nil {
		pc = &pooledConn{}
		p.conns[rt.ID] = pc
	}
	return pc
}

// acquire mengunci koneksi router; panggil release() setelah selesai.
func (p *pool) acquire(rt *store.Router) (ros.Client, func(), error) {
	pc := p.entry(rt)
	pc.mu.Lock()
	// setting router berubah -> koneksi lama dibuang
	if pc.c != nil && (pc.rt.Host != rt.Host || pc.rt.Port != rt.Port || pc.rt.Username != rt.Username ||
		pc.rt.Password != rt.Password || pc.rt.ConnType != rt.ConnType || pc.rt.InsecureTLS != rt.InsecureTLS) {
		pc.c.Close()
		pc.c = nil
	}
	pc.rt = *rt
	if pc.c == nil {
		c, err := dial(rt)
		if err != nil {
			pc.mu.Unlock()
			return nil, nil, err
		}
		pc.c = c
	}
	pc.lastUsed = time.Now()
	return &retryClient{pc: pc}, func() { pc.lastUsed = time.Now(); pc.mu.Unlock() }, nil
}

func (p *pool) invalidate(id int64) {
	p.mu.Lock()
	pc := p.conns[id]
	delete(p.conns, id)
	p.mu.Unlock()
	if pc != nil {
		pc.mu.Lock()
		if pc.c != nil {
			pc.c.Close()
			pc.c = nil
		}
		pc.mu.Unlock()
	}
}

func (p *pool) closeIdle(idle time.Duration) {
	p.mu.Lock()
	list := make([]*pooledConn, 0, len(p.conns))
	for _, pc := range p.conns {
		list = append(list, pc)
	}
	p.mu.Unlock()
	for _, pc := range list {
		if pc.mu.TryLock() {
			if pc.c != nil && time.Since(pc.lastUsed) > idle {
				pc.c.Close()
				pc.c = nil
			}
			pc.mu.Unlock()
		}
	}
}

// retryClient: jika koneksi ternyata putus (router reboot, timeout), sambung ulang lalu ulangi SEKALI.
// Hanya perintah baca diulang otomatis; perintah tulis diulang hanya jika galat terjadi saat
// koneksi belum terpakai (aman, karena perintah belum terkirim) — lihat do().
type retryClient struct{ pc *pooledConn }

func (r *retryClient) reconnect() error {
	if r.pc.c != nil {
		r.pc.c.Close()
	}
	r.pc.c = nil
	c, err := dial(&r.pc.rt)
	if err != nil {
		return fmt.Errorf("sambung ulang gagal: %w", err)
	}
	r.pc.c = c
	return nil
}

func (r *retryClient) do(retry bool, f func(c ros.Client) error) error {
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
	return err
}

func (r *retryClient) Print(path string, filter map[string]string, props ...string) (out []ros.Item, err error) {
	err = r.do(true, func(c ros.Client) (e error) { out, e = c.Print(path, filter, props...); return })
	return
}

func (r *retryClient) Add(path string, a map[string]string) (id string, err error) {
	err = r.do(false, func(c ros.Client) (e error) { id, e = c.Add(path, a); return })
	return
}

func (r *retryClient) Set(path, id string, a map[string]string) error {
	return r.do(true, func(c ros.Client) error { return c.Set(path, id, a) }) // set idempoten
}

func (r *retryClient) Remove(path string, ids ...string) error {
	return r.do(false, func(c ros.Client) error { return c.Remove(path, ids...) })
}

func (r *retryClient) Exec(path string, a map[string]string) (out []ros.Item, err error) {
	err = r.do(false, func(c ros.Client) (e error) { out, e = c.Exec(path, a); return })
	return
}

func (r *retryClient) Close() error { return nil } // dimiliki pool
