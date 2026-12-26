package web

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Cadangan user: user hotspot & PPP secret disalin ke database tiap 15 menit. User yang hilang
// dari router (terhapus sengaja atau tidak) bisa dikembalikan dari halaman Pemulihan User.

type vaultKind struct {
	Key, Name, Path string
	Fields          []string // properti yang disimpan & bisa ditulis ulang ke router
}

var vaultKinds = []vaultKind{
	{"hotspot", "User Hotspot", "/ip/hotspot/user", []string{"name", "password", "profile", "server", "comment", "limit-uptime",
		"limit-bytes-total", "limit-bytes-in", "limit-bytes-out", "mac-address", "address", "email", "routes", "disabled"}},
	{"ppp", "PPP Secret", "/ppp/secret", []string{"name", "password", "profile", "service", "remote-address", "local-address",
		"caller-id", "comment", "routes", "limit-bytes-in", "limit-bytes-out", "disabled"}},
}

func vaultKindOf(k string) vaultKind {
	for _, v := range vaultKinds {
		if v.Key == k {
			return v
		}
	}
	return vaultKinds[0]
}

const vaultEvery = 15 * time.Minute

// syncVault menyalin isi router ke cadangan. Mengembalikan ringkasan untuk ditampilkan.
func (s *Server) syncVault(rt *store.Router, c ros.Client) (string, error) {
	var parts []string
	for _, k := range vaultKinds {
		list, err := c.Print(k.Path, nil, k.Fields...)
		if err != nil {
			return "", fmt.Errorf("%s: %w", k.Name, err)
		}
		items := make([]map[string]string, 0, len(list))
		for _, it := range list {
			if it["name"] == "" || it["default"] == "true" {
				continue
			}
			m := map[string]string{}
			for _, f := range k.Fields {
				if v := it[f]; v != "" {
					m[f] = v
				}
			}
			items = append(items, m)
		}
		gone, err := s.st.SyncVault(rt.ID, k.Key, items)
		if err != nil {
			return "", err
		}
		p := fmt.Sprintf("%d %s", len(items), strings.ToLower(k.Name))
		if gone > 0 {
			p += fmt.Sprintf(" (%d baru terhapus)", gone)
		}
		if k.Key == "hotspot" { // sekalian bersihkan cookie login voucher yang sudah tidak ada
			exists := make(map[string]bool, len(list))
			for _, it := range list {
				exists[it["name"]] = true
			}
			if n := dropOrphanCookies(c, exists); n > 0 {
				p += fmt.Sprintf(", %d cookie usang dihapus", n)
			}
		}
		parts = append(parts, p)
	}
	msg := time.Now().Format("02/01 15:04") + " — " + strings.Join(parts, ", ")
	s.st.SetSetting(fmt.Sprintf("vault_last:%d", rt.ID), msg)
	return msg, nil
}

func (s *Server) vaultWorker() {
	time.Sleep(2 * time.Minute)
	for i := 0; ; i++ {
		rs, _ := s.st.Routers()
		for _, rt := range rs {
			c, release, err := s.pool.acquire(rt)
			if err != nil {
				continue
			}
			if _, err := s.syncVault(rt, c); err != nil {
				log.Printf("cadangan user %s: %v", rt.Session, err)
			}
			release()
		}
		if i%96 == 0 { // ±sehari sekali
			s.st.VaultPrune(90)
		}
		time.Sleep(vaultEvery)
	}
}

func (s *Server) vaultPage(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	k := vaultKindOf(r.URL.Query().Get("kind"))
	comment := r.URL.Query().Get("comment")
	var list []store.VaultItem
	for _, v := range s.st.VaultDeleted(rt.ID, k.Key) {
		if comment == "" || v.Comment == comment {
			list = append(list, v)
		}
	}
	stats := map[string]store.VaultStats{}
	for _, vk := range vaultKinds {
		stats[vk.Key] = s.st.VaultStats(rt.ID, vk.Key)
	}
	s.render(w, r, "vault", &Page{Title: "Pemulihan User", Router: rt, Active: "vault", Data: map[string]any{
		"Kind": k, "Kinds": vaultKinds, "Items": list, "Stats": stats, "Comment": comment,
		"Comments": s.st.VaultComments(rt.ID, k.Key), "Last": s.st.Setting(fmt.Sprintf("vault_last:%d", rt.ID), ""),
	}})
}

func (s *Server) vaultPost(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	k := vaultKindOf(r.FormValue("kind"))
	back := rpath(rt, "/vault?kind="+k.Key)
	names := r.Form["name"]
	switch r.FormValue("act") {
	case "sync":
		msg, err := s.syncVault(rt, c)
		if err != nil {
			s.flash(r, "Gagal menyalin: "+err.Error())
		} else {
			s.flash(r, "Cadangan diperbarui: "+msg)
		}
	case "forget":
		s.st.VaultForget(rt.ID, k.Key, names)
		s.flash(r, fmt.Sprintf("%d catatan dihapus dari cadangan.", len(names)))
	case "restore":
		ok, skip := 0, 0
		var errs []string
		for _, n := range names {
			data, found := s.st.VaultGet(rt.ID, k.Key, n)
			if !found {
				continue
			}
			if ex, _ := c.Print(k.Path, map[string]string{"name": n}, "name"); len(ex) > 0 {
				s.st.VaultRestored(rt.ID, k.Key, n) // sudah ada lagi di router
				skip++
				continue
			}
			attrs := map[string]string{}
			for _, f := range k.Fields {
				if v := data[f]; v != "" {
					attrs[f] = v
				}
			}
			if _, err := c.Add(k.Path, attrs); err != nil {
				if len(errs) < 5 {
					errs = append(errs, n+": "+err.Error())
				}
				continue
			}
			s.st.VaultRestored(rt.ID, k.Key, n)
			ok++
		}
		msg := fmt.Sprintf("%d %s dikembalikan ke router.", ok, strings.ToLower(k.Name))
		if skip > 0 {
			msg += fmt.Sprintf(" %d sudah ada di router.", skip)
		}
		if len(errs) > 0 {
			msg += " Gagal: " + strings.Join(errs, "; ")
		}
		s.flash(r, msg)
	}
	redirect(w, r, back)
}
