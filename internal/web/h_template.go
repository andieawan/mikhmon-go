package web

import (
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"mikhmon-go/internal/vtpl"
)

var builtinTpl = []string{"default", "small"}

// sampleVouchers dipakai untuk preview template.
func sampleVouchers() []map[string]any {
	base := map[string]any{"hotspotname": "HOTSPOT", "dnsname": "hotspot.net", "profile": "Rp1000", "validity": "8h",
		"timelimit": "", "datalimit": "", "price": "Rp 1.000", "logo": "/logo", "qr": "no", "qrcode": template.HTML("")}
	vc, up := map[string]any{}, map[string]any{}
	for k, v := range base {
		vc[k], up[k] = v, v
	}
	vc["num"], vc["usermode"], vc["username"], vc["password"], vc["comment"] = 1, "vc", "ab12c", "ab12c", "vc-123-12.18.26-"
	up["num"], up["usermode"], up["username"], up["password"], up["comment"] = 2, "up", "user77", "pw77", "up-456-12.18.26-"
	up["datalimit"], up["price"] = "1.00 GiB", "Rp 5.000"
	for _, m := range []map[string]any{vc, up} {
		uri := loginURL("hotspot.net", m["username"].(string), m["password"].(string))
		img, _ := vtpl.QR(uri, 256)
		m["urilogin"], m["qr"], m["qrimg"] = uri, "yes", img
		m["qrcode"] = template.HTML(`<img class="qrcode" alt="QR" src="` + string(img) + `">`)
	}
	return []map[string]any{vc, up}
}

func (s *Server) templatesPage(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	src := ""
	if name != "" {
		src, _ = s.st.Template(name)
	}
	s.render(w, r, "templates", &Page{Title: "Template Voucher", Active: "templates", Data: map[string]any{
		"Names": s.st.TemplateNames(), "Name": name, "Source": src, "Vars": vtpl.Vars,
		"Default": s.st.Setting("voucher_tpl", "default"), "Builtin": builtinTpl,
	}})
}

func (s *Server) templateSave(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	src := r.FormValue("source")
	fail := func(msg string) {
		s.render(w, r, "templates", &Page{Title: "Template Voucher", Active: "templates", Flash: msg, Data: map[string]any{
			"Names": s.st.TemplateNames(), "Name": name, "Source": src, "Vars": vtpl.Vars,
			"Default": s.st.Setting("voucher_tpl", "default"), "Builtin": builtinTpl}})
	}
	if !reSession.MatchString(name) || name == "default" || name == "small" {
		fail("Nama template 1–40 karakter (huruf, angka, . _ -), selain default/small.")
		return
	}
	if _, err := vtpl.Compile(name, src); err != nil {
		fail("Template belum disimpan: " + err.Error())
		return
	}
	if err := s.st.SaveTemplate(name, src); err != nil {
		fail(err.Error())
		return
	}
	if r.FormValue("make_default") == "on" {
		s.st.SetSetting("voucher_tpl", name)
	}
	s.flash(r, "Template "+name+" tersimpan.")
	redirect(w, r, "/templates?name="+name)
}

func (s *Server) templateDelete(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	s.st.DeleteTemplate(name)
	if s.st.Setting("voucher_tpl", "") == name {
		s.st.SetSetting("voucher_tpl", "default")
	}
	s.flash(r, "Template "+name+" dihapus.")
	redirect(w, r, "/templates")
}

func (s *Server) templateDefault(w http.ResponseWriter, r *http.Request) {
	s.st.SetSetting("voucher_tpl", r.FormValue("name"))
	s.flash(r, "Template default: "+r.FormValue("name"))
	redirect(w, r, "/templates")
}

// templatePreview: POST dari editor (belum disimpan) atau GET ?name=.
func (s *Server) templatePreview(w http.ResponseWriter, r *http.Request) {
	src := r.FormValue("source")
	if r.Method == http.MethodGet {
		src, _ = s.st.Template(r.URL.Query().Get("name"))
	}
	t, err := vtpl.Compile("preview", src)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	html, err := vtpl.RenderAll(t, sampleVouchers())
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	s.render(w, r, "print_custom", &Page{Title: "Preview", Bare: true, Data: map[string]any{"HTML": html, "N": 2}})
}

func (s *Server) logoPath() string { return filepath.Join(s.st.DataDir(), "logo.png") }

// transparan 1x1 GIF jika belum ada logo.
var blankGIF = []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")

func (s *Server) logo(w http.ResponseWriter, r *http.Request) {
	b, err := os.ReadFile(s.logoPath())
	if err != nil {
		w.Header().Set("Content-Type", "image/gif")
		w.Write(blankGIF)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(b))
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(b)
}

func (s *Server) logoUpload(w http.ResponseWriter, r *http.Request) {
	f, _, err := r.FormFile("logo")
	if err != nil {
		s.flash(r, "Pilih file logo dulu.")
		redirect(w, r, "/templates")
		return
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 1<<20+1))
	ct := http.DetectContentType(b)
	if len(b) > 1<<20 || !(ct == "image/png" || ct == "image/jpeg" || ct == "image/gif" || ct == "image/webp") {
		s.flash(r, "Logo harus PNG/JPG/GIF/WebP maksimal 1 MB.")
		redirect(w, r, "/templates")
		return
	}
	if err := os.WriteFile(s.logoPath(), b, 0o600); err != nil {
		s.flash(r, "Gagal menyimpan logo: "+err.Error())
	} else {
		s.flash(r, "Logo tersimpan.")
	}
	redirect(w, r, "/templates")
}
