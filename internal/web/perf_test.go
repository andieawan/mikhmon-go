package web

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"mikhmon-go/internal/store"
)

// slowFake: router tiruan dengan latensi per request (meniru jalur tunnel) + data besar.
type slowFake struct {
	*fakeRouter
	delay time.Duration
	calls atomic.Int64
}

func (s *slowFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.calls.Add(1)
	time.Sleep(s.delay)
	s.fakeRouter.ServeHTTP(w, r)
}

func bigFake() *fakeRouter {
	f := newFake()
	for i := 0; i < 884; i++ {
		f.tables["/ip/hotspot/user"] = append(f.tables["/ip/hotspot/user"], map[string]any{".id": fmt.Sprintf("*U%d", i), "name": fmt.Sprintf("u%04d", i),
			"password": "x", "profile": "Rp1000", "comment": fmt.Sprintf("vc-%d-12.06.24-x", i%40), "uptime": "1h", "bytes-in": "1000", "bytes-out": "2000"})
	}
	for i := 0; i < 1000; i++ {
		f.tables["/log"] = append(f.tables["/log"], map[string]any{".id": fmt.Sprintf("*L%d", i), "time": "10:00:00", "topics": "hotspot,info,debug", "message": "user login"})
	}
	for i := 0; i < 1500; i++ {
		f.tables["/system/script"] = append(f.tables["/system/script"], map[string]any{".id": fmt.Sprintf("*S%d", i), "comment": "mikhmon", "owner": "dec2026", "source": "dec/10/2026",
			"name": fmt.Sprintf("dec/10/2026-|-10:00:00-|-u%d-|-1000-|-1.1.1.1-|-AA-|-8h-|-Rp1000-|-vc-1-x-", i)})
	}
	return f
}

func TestPerf(t *testing.T) {
	if os.Getenv("PERF") == "" {
		t.Skip()
	}
	sf := &slowFake{fakeRouter: bigFake(), delay: 60 * time.Millisecond}
	rsrv := httptest.NewTLSServer(sf)
	defer rsrv.Close()
	ru, _ := url.Parse(rsrv.URL)
	st, _ := store.Open(t.TempDir())
	st.CreateAdmin("admin", "rahasia123")
	var port int
	fmt.Sscan(ru.Port(), &port)
	st.SaveRouter(&store.Router{Session: "x", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Iface: "1", Currency: "Rp"})
	app, _ := New(st)
	ts := httptest.NewServer(app.Handler())
	defer ts.Close()
	jar, _ := cookiejar.New(nil)
	cl := &http.Client{Jar: jar}
	cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	for _, p := range []string{"/r/1/", "/r/1/", "/r/1/api/stats", "/r/1/api/traffic", "/r/1/hotspot/users", "/r/1/report"} {
		sf.calls.Store(0)
		t0 := time.Now()
		resp, _ := cl.Get(ts.URL + p)
		b, _ := io.ReadAll(resp.Body)
		fmt.Printf("%-22s %4d ms  %3d panggilan router  %6d KB\n", p, time.Since(t0).Milliseconds(), sf.calls.Load(), len(b)/1024)
	}
}
