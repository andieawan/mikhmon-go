package web

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

//go:embed hotspot/*
var hotspotFS embed.FS

var hotspotTpl = template.Must(template.ParseFS(hotspotFS, "hotspot/*.tmpl"))

// Pengaturan halaman login hotspot (disimpan di settings "loginpage:<router-id>").
type loginPageCfg struct {
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Color    string `json:"color"`
	WA       string `json:"wa"`
	Announce string `json:"announce"`
	Member   bool   `json:"member"`
	Prices   bool   `json:"prices"`
}

type priceRow struct{ Name, Validity, Price string }

var (
	reColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	reDigit = regexp.MustCompile(`\D`)
)

func (s *Server) loginCfg(rt *store.Router) loginPageCfg {
	cfg := loginPageCfg{Title: rt.HotspotName, Subtitle: "Internet cepat & murah", Color: "#2563eb", Prices: true}
	if cfg.Title == "" {
		cfg.Title = rt.Session
	}
	json.Unmarshal([]byte(s.st.Setting(fmt.Sprintf("loginpage:%d", rt.ID), "{}")), &cfg)
	return cfg
}

// renderHotspot menghasilkan file-file halaman hotspot (nama file -> isi).
func (s *Server) renderHotspot(rt *store.Router, c ros.Client) (map[string][]byte, error) {
	cfg := s.loginCfg(rt)
	if !reColor.MatchString(cfg.Color) {
		cfg.Color = "#2563eb"
	}
	data := map[string]any{
		"Title": html.EscapeString(cfg.Title), "Subtitle": html.EscapeString(cfg.Subtitle), "Color": cfg.Color,
		"WA": reDigit.ReplaceAllString(cfg.WA, ""), "Announce": html.EscapeString(cfg.Announce), "Member": cfg.Member,
	}
	if cfg.Prices {
		var rows []priceRow
		var nums []float64
		if ps, err := c.Print("/ip/hotspot/user/profile", nil, "name", "on-login"); err == nil {
			for _, p := range ps {
				m := ros.ParseOnLogin(p["on-login"])
				pr := m.SellPrice
				if pr == "" || pr == "0" {
					pr = m.Price
				}
				f, err := strconv.ParseFloat(pr, 64)
				if err != nil || f <= 0 {
					continue
				}
				rows = append(rows, priceRow{Name: html.EscapeString(p["name"]), Validity: html.EscapeString(m.Validity), Price: fmtMoney(rt.Currency, f)})
				nums = append(nums, f)
			}
		}
		idx := make([]int, len(rows))
		for i := range idx {
			idx[i] = i
		}
		sort.Slice(idx, func(a, b int) bool { return nums[idx[a]] < nums[idx[b]] })
		sorted := make([]priceRow, len(rows))
		for i, k := range idx {
			sorted[i] = rows[k]
		}
		data["Prices"] = sorted
	}
	out := map[string][]byte{}
	for _, f := range []string{"login.html", "status.html", "logout.html", "alogin.html"} {
		var buf bytes.Buffer
		if err := hotspotTpl.ExecuteTemplate(&buf, f+".tmpl", data); err != nil {
			return nil, err
		}
		out[f] = buf.Bytes()
	}
	md5js, _ := hotspotFS.ReadFile("hotspot/md5.js")
	out["md5.js"] = md5js
	return out, nil
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	s.render(w, r, "loginpage", &Page{Title: "Halaman Login Hotspot", Router: rt, Active: "loginpage", Data: s.loginCfg(rt)})
}

func (s *Server) loginPageSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	cfg := loginPageCfg{Title: strings.TrimSpace(r.FormValue("title")), Subtitle: strings.TrimSpace(r.FormValue("subtitle")),
		Color: r.FormValue("color"), WA: strings.TrimSpace(r.FormValue("wa")), Announce: strings.TrimSpace(r.FormValue("announce")),
		Member: r.FormValue("member") == "on", Prices: r.FormValue("prices") == "on"}
	if !reColor.MatchString(cfg.Color) {
		cfg.Color = "#2563eb"
	}
	b, _ := json.Marshal(cfg)
	s.st.SetSetting(fmt.Sprintf("loginpage:%d", rt.ID), string(b))
	s.flash(r, "Pengaturan halaman login tersimpan.")
	redirect(w, r, rpath(rt, "/loginpage"))
}

var (
	reIfErr  = regexp.MustCompile(`(?s)\$\(if error\).*?\$\(endif\)`)
	reIfMark = regexp.MustCompile(`\$\((if [^)]*|else|endif)\)`)
	reRosVar = regexp.MustCompile(`\$\(([a-z-]+)\)`)
)

// previewHotspot mengganti variabel RouterOS dengan contoh agar bisa dilihat di browser.
func previewHotspot(page []byte) []byte {
	sample := map[string]string{"username": "ab12c", "ip": "192.168.212.10", "mac": "AA:BB:CC:DD:EE:FF", "uptime": "1h20m",
		"session-time-left": "6h40m", "bytes-in-nice": "12.5 MiB", "bytes-out-nice": "310.2 MiB", "identity": "MikroTik",
		"remain-bytes-total-nice": "1.2 GiB", "link-login-only": "#", "link-login": "#", "link-logout": "#", "link-status": "#",
		"link-redirect": "#", "link-orig": "#"}
	p := reIfErr.ReplaceAll(page, nil)
	p = reIfMark.ReplaceAll(p, nil)
	return reRosVar.ReplaceAllFunc(p, func(m []byte) []byte { return []byte(sample[string(m[2:len(m)-1])]) })
}

func (s *Server) loginPagePreview(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	files, err := s.renderHotspot(rt, c)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	f := r.URL.Query().Get("file")
	page, ok := files[f]
	if !ok || !strings.HasSuffix(f, ".html") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(previewHotspot(page))
}

func (s *Server) loginPageZip(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	files, err := s.renderHotspot(rt, c)
	if err != nil {
		s.errorPage(w, r, rt, err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="hotspot-%s.zip"`, rt.Session))
	zw := zip.NewWriter(w)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		f, _ := zw.Create(n)
		f.Write(files[n])
	}
	zw.Close()
}
