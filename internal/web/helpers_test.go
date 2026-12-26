package web

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"testing"

	"mikhmon-go/internal/store"
)

// newRouterEnv: router palsu (REST) + database + Server, router id 1 sudah terdaftar.
func newRouterEnv(t *testing.T, fake *fakeRouter, mod ...func(*store.Router)) (*store.Store, *Server, *store.Router) {
	t.Helper()
	rsrv := httptest.NewTLSServer(fake)
	t.Cleanup(rsrv.Close)
	ru, _ := url.Parse(rsrv.URL)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var port int
	fmt.Sscan(ru.Port(), &port)
	r := &store.Router{Session: "rz", Host: ru.Hostname(), Port: port, ConnType: "rest", Username: "a", Password: "b", InsecureTLS: true, Currency: "Rp"}
	for _, f := range mod {
		f(r)
	}
	st.SaveRouter(r)
	app, err := New(st)
	if err != nil {
		t.Fatal(err)
	}
	rt, _ := st.Router(1)
	return st, app, rt
}

// webClient: login sebagai admin; get mengembalikan isi halaman, csrf token diambil dari halaman pertama.
type webClient struct {
	t    *testing.T
	base string
	cl   *http.Client
	csrf string
}

func newWebClient(t *testing.T, st *store.Store, app *Server) *webClient {
	t.Helper()
	st.CreateAdmin("admin", "rahasia123")
	ts := httptest.NewServer(app.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	w := &webClient{t: t, base: ts.URL, cl: &http.Client{Jar: jar}}
	w.cl.PostForm(ts.URL+"/login", url.Values{"username": {"admin"}, "password": {"rahasia123"}})
	return w
}

func (w *webClient) get(path string) string {
	w.t.Helper()
	resp, err := w.cl.Get(w.base + path)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if m := csrfRe.FindStringSubmatch(string(b)); m != nil {
		w.csrf = m[1]
	}
	return string(b)
}

func (w *webClient) post(path string, v url.Values) string {
	w.t.Helper()
	if w.csrf == "" {
		w.get("/")
	}
	v.Set("csrf", w.csrf)
	resp, err := w.cl.PostForm(w.base+path, v)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}
