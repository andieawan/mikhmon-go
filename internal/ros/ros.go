// Package ros menyediakan klien RouterOS yang seragam untuk API (8728),
// API-SSL (8729) dan REST (HTTPS, khusus RouterOS v7).
package ros

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-routeros/routeros/v3"
)

type Item = map[string]string

// DeviceError: router menjawab dengan galat (perintah salah, item tidak ada, dll) — koneksi masih sehat.
type DeviceError struct{ Msg string }

func (e *DeviceError) Error() string { return e.Msg }

// IsConnErr: true jika galat berasal dari koneksi (putus/timeout), bukan jawaban router.
func IsConnErr(err error) bool {
	if err == nil {
		return false
	}
	var de *DeviceError
	var rde *routeros.DeviceError
	return !errors.As(err, &de) && !errors.As(err, &rde)
}

// Client: path memakai gaya API, mis. "/ip/hotspot/user".
type Client interface {
	// Print membaca daftar item. filter = kesamaan field (mis. {"profile":"1jam"}).
	Print(path string, filter map[string]string, props ...string) ([]Item, error)
	Add(path string, attrs map[string]string) (string, error)
	Set(path, id string, attrs map[string]string) error
	Remove(path string, ids ...string) error
	// Exec menjalankan perintah lain (mis. "/system/reboot", "/interface/monitor-traffic").
	Exec(path string, attrs map[string]string) ([]Item, error)
	Close() error
}

type Config struct {
	Host, Username, Password, Type string // type: api | api-ssl | rest
	Port                           int
	InsecureTLS                    bool
	Timeout                        time.Duration
	// DialContext opsional: jalur koneksi khusus (mis. lewat terowongan WireGuard userspace).
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

func Dial(c Config) (Client, error) {
	if c.Timeout == 0 {
		c.Timeout = 10 * time.Second
	}
	switch c.Type {
	case "rest":
		if c.Port == 0 {
			c.Port = 443
		}
		rc := &restClient{
			base: fmt.Sprintf("https://%s/rest", net.JoinHostPort(c.Host, strconv.Itoa(c.Port))),
			user: c.Username, pass: c.Password,
			hc: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: c.InsecureTLS}, // sertifikat self-signed umum di MikroTik
				DialContext:     c.DialContext,
			}},
		}
		if _, err := rc.Print("/system/identity", nil); err != nil {
			return nil, err
		}
		return rc, nil
	default:
		if c.Port == 0 {
			c.Port = 8728
			if c.Type == "api-ssl" {
				c.Port = 8729
			}
		}
		addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
		d := &net.Dialer{Timeout: c.Timeout, KeepAlive: 30 * time.Second}
		var conn net.Conn
		var err error
		dialCtx := d.DialContext
		if c.DialContext != nil {
			dialCtx = c.DialContext
		}
		ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
		conn, err = dialCtx(ctx, "tcp", addr)
		cancel()
		if err == nil && c.Type == "api-ssl" {
			tc := tls.Client(conn, &tls.Config{InsecureSkipVerify: c.InsecureTLS})
			tc.SetDeadline(time.Now().Add(c.Timeout))
			if err = tc.Handshake(); err != nil {
				conn.Close()
			} else {
				tc.SetDeadline(time.Time{})
				conn = tc
			}
		}
		if err != nil {
			return nil, err
		}
		dc := &deadlineConn{Conn: conn, d: 60 * time.Second}
		cl, err := routeros.NewClient(dc)
		if err != nil {
			conn.Close()
			return nil, err
		}
		if err := cl.Login(c.Username, c.Password); err != nil {
			cl.Close()
			return nil, err
		}
		return &apiClient{c: cl, dc: dc}, nil
	}
}

// deadlineConn memberi batas waktu tiap baca/tulis agar koneksi yang mati diam-diam
// (router reboot, NAT timeout) tidak membuat request menggantung selamanya.
type deadlineConn struct {
	net.Conn
	d time.Duration
}

func (c *deadlineConn) Read(b []byte) (int, error) {
	c.Conn.SetReadDeadline(time.Now().Add(c.d))
	return c.Conn.Read(b)
}

func (c *deadlineConn) Write(b []byte) (int, error) {
	c.Conn.SetWriteDeadline(time.Now().Add(c.d))
	return c.Conn.Write(b)
}

// ---------------- API ----------------

type apiClient struct {
	c  *routeros.Client
	dc *deadlineConn
}

// Timeouter: klien yang batas waktunya bisa diperpanjang sementara, untuk perintah yang memang
// lama di router (mis. memindai belasan ribu /system script). Mengembalikan nilai sebelumnya.
type Timeouter interface {
	SetTimeout(d time.Duration) time.Duration
}

func (a *apiClient) SetTimeout(d time.Duration) time.Duration {
	if a.dc == nil {
		return 0
	}
	old := a.dc.d
	a.dc.d = d
	return old
}

func (r *restClient) SetTimeout(d time.Duration) time.Duration {
	old := r.hc.Timeout
	r.hc.Timeout = d
	return old
}

func (a *apiClient) Close() error { return a.c.Close() }

func words(attrs map[string]string, prefix string) []string {
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, prefix+k+"="+attrs[k])
	}
	return out
}

func (a *apiClient) run(sentence []string) ([]Item, error) {
	r, err := a.c.RunArgs(sentence)
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(r.Re))
	for _, s := range r.Re {
		out = append(out, s.Map)
	}
	if r.Done != nil && len(out) == 0 && r.Done.Map["ret"] != "" {
		out = append(out, Item{"ret": r.Done.Map["ret"]})
	}
	return out, nil
}

func (a *apiClient) Print(path string, filter map[string]string, props ...string) ([]Item, error) {
	s := []string{path + "/print"}
	if len(props) > 0 {
		s = append(s, "=.proplist="+strings.Join(props, ","))
	}
	s = append(s, words(filter, "?")...)
	return a.run(s)
}

func (a *apiClient) Add(path string, attrs map[string]string) (string, error) {
	r, err := a.run(append([]string{path + "/add"}, words(attrs, "=")...))
	if err != nil {
		return "", err
	}
	if len(r) > 0 {
		return r[0]["ret"], nil
	}
	return "", nil
}

func (a *apiClient) Set(path, id string, attrs map[string]string) error {
	_, err := a.run(append([]string{path + "/set", "=.id=" + id}, words(attrs, "=")...))
	return err
}

func (a *apiClient) Remove(path string, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := a.run([]string{path + "/remove", "=.id=" + strings.Join(ids, ",")})
	return err
}

func (a *apiClient) Exec(path string, attrs map[string]string) ([]Item, error) {
	return a.run(append([]string{path}, words(attrs, "=")...))
}

// ---------------- REST ----------------

type restClient struct {
	base, user, pass string
	hc               *http.Client
}

func (r *restClient) Close() error { r.hc.CloseIdleConnections(); return nil }

func (r *restClient) do(method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(r.user, r.pass)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Message, Detail string }
		json.Unmarshal(data, &e)
		msg := strings.TrimSpace(e.Message + " " + e.Detail)
		if msg == "" {
			msg = resp.Status
		}
		return nil, &DeviceError{Msg: fmt.Sprintf("REST %s %s: %s", method, path, msg)}
	}
	return data, nil
}

// decodeItems mengubah JSON REST (bisa objek/array, nilai bool/angka) menjadi []Item string.
func decodeItems(data []byte) ([]Item, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, nil
	}
	var raw []map[string]any
	if data[0] == '{' {
		var one map[string]any
		if err := json.Unmarshal(data, &one); err != nil {
			return nil, err
		}
		raw = []map[string]any{one}
	} else if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw))
	for _, m := range raw {
		it := Item{}
		for k, v := range m {
			it[k] = fmt.Sprint(v)
		}
		out = append(out, it)
	}
	return out, nil
}

func (r *restClient) Print(path string, filter map[string]string, props ...string) ([]Item, error) {
	q := url.Values{}
	for k, v := range filter {
		q.Set(k, v)
	}
	if len(props) > 0 {
		q.Set(".proplist", strings.Join(props, ","))
	}
	p := path
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	data, err := r.do(http.MethodGet, p, nil)
	if err != nil {
		return nil, err
	}
	return decodeItems(data)
}

func (r *restClient) Add(path string, attrs map[string]string) (string, error) {
	data, err := r.do(http.MethodPut, path, attrs)
	if err != nil {
		return "", err
	}
	items, _ := decodeItems(data)
	if len(items) > 0 {
		return items[0][".id"], nil
	}
	return "", nil
}

func (r *restClient) Set(path, id string, attrs map[string]string) error {
	_, err := r.do(http.MethodPatch, path+"/"+url.PathEscape(id), attrs)
	return err
}

func (r *restClient) Remove(path string, ids ...string) error {
	for _, id := range ids {
		if _, err := r.do(http.MethodDelete, path+"/"+url.PathEscape(id), nil); err != nil {
			return err
		}
	}
	return nil
}

func (r *restClient) Exec(path string, attrs map[string]string) ([]Item, error) {
	if attrs == nil {
		attrs = map[string]string{}
	}
	data, err := r.do(http.MethodPost, path, attrs)
	if err != nil {
		return nil, err
	}
	return decodeItems(data)
}
