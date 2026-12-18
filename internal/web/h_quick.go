package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

func (s *Server) quickPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	srv, _ := c.Print("/ip/hotspot", nil, "name")
	var edit store.QuickPrint
	if id, _ := strconv.ParseInt(r.URL.Query().Get("edit"), 10, 64); id > 0 {
		edit, _ = s.st.QuickPrintByID(rt.ID, id)
	}
	if edit.ID == 0 {
		edit = store.QuickPrint{Qty: 10, Mode: "vc", Length: 5, Charset: "lower1", Unit: "MB", Engine: "api"}
	}
	s.render(w, r, "quickprint", &Page{Title: "Quick Print", Router: rt, Active: "quick", Data: map[string]any{
		"List": s.st.QuickPrints(rt.ID), "Edit": edit, "Profiles": s.profileNames(c), "Servers": srv,
		"Templates": append(append([]string{}, builtinTpl...), s.st.TemplateNames()...),
	}})
}

func (s *Server) quickSave(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	q := store.QuickPrint{RouterID: rt.ID, Name: strings.TrimSpace(r.FormValue("name")), Server: r.FormValue("server"),
		Profile: r.FormValue("profile"), Mode: r.FormValue("mode"), Charset: r.FormValue("charset"),
		Prefix: r.FormValue("prefix"), TimeLim: r.FormValue("timelimit"), DataLim: r.FormValue("datalimit"),
		Unit: r.FormValue("unit"), Comment: r.FormValue("comment"), Engine: r.FormValue("engine"),
		Template: r.FormValue("tpl"), QR: r.FormValue("qr") == "on"}
	q.ID, _ = strconv.ParseInt(r.FormValue("id"), 10, 64)
	q.Qty, _ = strconv.Atoi(r.FormValue("qty"))
	q.Length, _ = strconv.Atoi(r.FormValue("length"))
	if _, _, err := genOptsFrom(quickValues(q)); err != nil || q.Name == "" {
		msg := "Nama preset wajib diisi."
		if err != nil {
			msg = err.Error()
		}
		s.flash(r, msg)
		redirect(w, r, rpath(rt, "/quickprint"))
		return
	}
	if err := s.st.SaveQuickPrint(&q); err != nil {
		s.flash(r, "Gagal menyimpan: "+err.Error())
	} else {
		s.flash(r, "Preset "+q.Name+" tersimpan.")
	}
	redirect(w, r, rpath(rt, "/quickprint"))
}

func (s *Server) quickDelete(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	s.st.DeleteQuickPrint(rt.ID, id)
	redirect(w, r, rpath(rt, "/quickprint"))
}

func quickValues(q store.QuickPrint) func(string) string {
	m := map[string]string{"qty": strconv.Itoa(q.Qty), "length": strconv.Itoa(q.Length), "charset": q.Charset,
		"mode": q.Mode, "server": q.Server, "profile": q.Profile, "prefix": q.Prefix, "timelimit": q.TimeLim,
		"datalimit": q.DataLim, "unit": q.Unit, "comment": q.Comment}
	return func(k string) string { return m[k] }
}

// quickRun: generate sesuai preset lalu langsung ke halaman cetak.
func (s *Server) quickRun(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	q, ok := s.st.QuickPrintByID(rt.ID, id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	opts, comment, err := genOptsFrom(quickValues(q))
	if err == nil {
		err = runGenerate(c, opts, q.Engine)
	}
	if err != nil {
		s.errorPage(w, r, rt, fmt.Errorf("quick print %s gagal: %w", q.Name, err))
		return
	}
	to := rpath(rt, "/hotspot/print?comment="+url.QueryEscape(comment))
	if q.Template != "" {
		to += "&tpl=" + url.QueryEscape(q.Template)
	}
	if q.QR {
		to += "&qr=yes"
	}
	redirect(w, r, to)
}
