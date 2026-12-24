package web

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/store"
)

// Backup & restore data aplikasi (database, kunci enkripsi, opsional sesi WhatsApp).

var backupMu sync.Mutex

// SetRestart dipasang oleh main: memulai ulang proses (dipakai setelah restore).
func (s *Server) SetRestart(f func()) { s.restart = f }

func (s *Server) runBackup(auto bool) (string, error) {
	backupMu.Lock()
	defer backupMu.Unlock()
	cfg := s.st.BackupConfig()
	name, err := s.st.CreateBackup(Version, cfg.WithWA)
	cfg.LastRun = time.Now().Format("2006-01-02 15:04")
	if err != nil {
		cfg.LastMsg = "gagal: " + err.Error()
	} else {
		s.st.PruneBackups(cfg.Keep)
		cfg.LastMsg = "berhasil: " + name
		if auto {
			cfg.LastMsg += " (otomatis)"
		}
	}
	s.st.SaveBackupConfig(cfg)
	if err != nil {
		log.Printf("backup: %v", err)
	}
	return name, err
}

func (s *Server) backupWorker() {
	for {
		time.Sleep(10 * time.Minute)
		cfg := s.st.BackupConfig()
		now := time.Now()
		if cfg.Auto && now.Hour() == cfg.Hour && !strings.HasPrefix(cfg.LastRun, now.Format("2006-01-02")) {
			s.runBackup(true)
		}
	}
}

func (s *Server) backupPage(w http.ResponseWriter, r *http.Request) {
	var size int64
	if fi, err := os.Stat(filepath.Join(s.st.DataDir(), "mikhmon.db")); err == nil {
		size = fi.Size()
	}
	s.render(w, r, "backup", &Page{Title: "Backup & Restore", Active: "backup", Data: map[string]any{
		"Cfg": s.st.BackupConfig(), "Files": s.st.Backups(), "DBSize": size, "Dir": s.st.BackupDir(),
	}})
}

func (s *Server) backupSave(w http.ResponseWriter, r *http.Request) {
	cfg := s.st.BackupConfig()
	cfg.Auto = r.FormValue("auto") == "1"
	cfg.WithWA = r.FormValue("with_wa") == "1"
	if h, err := strconv.Atoi(r.FormValue("hour")); err == nil && h >= 0 && h <= 23 {
		cfg.Hour = h
	}
	if k, err := strconv.Atoi(r.FormValue("keep")); err == nil && k >= 1 && k <= 90 {
		cfg.Keep = k
	}
	s.st.SaveBackupConfig(cfg)
	s.flash(r, "Pengaturan backup disimpan.")
	redirect(w, r, "/backup")
}

func (s *Server) backupNow(w http.ResponseWriter, r *http.Request) {
	name, err := s.runBackup(false)
	if err != nil {
		s.flash(r, "Backup gagal: "+err.Error())
	} else {
		s.flash(r, "Backup dibuat: "+name)
	}
	redirect(w, r, "/backup")
}

func (s *Server) backupDownload(w http.ResponseWriter, r *http.Request) {
	p, err := s.st.BackupPath(r.URL.Query().Get("f"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filepath.Base(p)+`"`)
	http.ServeFile(w, r, p)
}

func (s *Server) backupDelete(w http.ResponseWriter, r *http.Request) {
	if p, err := s.st.BackupPath(r.FormValue("f")); err == nil {
		os.Remove(p)
		s.flash(r, "Backup dihapus.")
	}
	redirect(w, r, "/backup")
}

// backupRestore: dari file yang diunggah atau dari backup tersimpan, lalu aplikasi dimulai ulang.
func (s *Server) backupRestore(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("confirm") != "PULIHKAN" {
		s.flash(r, "Ketik PULIHKAN untuk mengonfirmasi restore.")
		redirect(w, r, "/backup")
		return
	}
	var src string
	if f, _, err := r.FormFile("file"); err == nil {
		defer f.Close()
		tmp, err := os.CreateTemp(s.st.DataDir(), ".upload-*.zip")
		if err != nil {
			s.flash(r, "Gagal menyimpan unggahan: "+err.Error())
			redirect(w, r, "/backup")
			return
		}
		defer os.Remove(tmp.Name())
		_, err = io.Copy(tmp, io.LimitReader(f, 1<<30))
		tmp.Close()
		if err != nil {
			s.flash(r, "Gagal menyimpan unggahan: "+err.Error())
			redirect(w, r, "/backup")
			return
		}
		src = tmp.Name()
	} else if p, err := s.st.BackupPath(r.FormValue("f")); err == nil {
		src = p
	} else {
		s.flash(r, "Pilih file backup yang akan dipulihkan.")
		redirect(w, r, "/backup")
		return
	}
	// cadangkan kondisi sekarang dulu, untuk jaga-jaga
	if _, err := s.runBackup(false); err != nil {
		s.flash(r, "Restore dibatalkan: gagal membuat backup kondisi sekarang ("+err.Error()+").")
		redirect(w, r, "/backup")
		return
	}
	files, err := store.StageRestore(s.st.DataDir(), src)
	if err != nil {
		s.flash(r, "Restore gagal: "+err.Error())
		redirect(w, r, "/backup")
		return
	}
	if s.restart == nil {
		s.flash(r, fmt.Sprintf("Backup siap dipulihkan (%s). Mulai ulang aplikasi untuk memasangnya.", strings.Join(files, ", ")))
		redirect(w, r, "/backup")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Memulihkan…</title><body style="font-family:system-ui;padding:40px;text-align:center;background:#0f1320;color:#e8ecf5">
<h2>Memulihkan backup…</h2><p>File: %s</p><p>Aplikasi sedang dimulai ulang. Halaman login akan terbuka otomatis.<br>
Data sebelum restore disimpan di folder <code>pre-restore-*</code>.</p>
<script>setTimeout(function t(){fetch('/login',{cache:'no-store'}).then(function(r){if(r.ok)location='/login';else setTimeout(t,1500)}).catch(function(){setTimeout(t,1500)})},2500)</script>`,
		strings.Join(files, ", "))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(time.Second)
		s.restart()
	}()
}
