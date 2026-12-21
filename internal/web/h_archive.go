package web

import (
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// ---------- arsip penjualan: pindahkan catatan lama dari router ke SQLite ----------

type archiveRun struct {
	Running bool
	Msg     string
	At      time.Time
}

type archiveMgr struct {
	mu     sync.Mutex
	runs   map[int64]*archiveRun
	totals map[int64]bool // sedang menghitung total bulanan di latar belakang
}

func (s *Server) archiveState(id int64) archiveRun {
	s.archive.mu.Lock()
	defer s.archive.mu.Unlock()
	if r := s.archive.runs[id]; r != nil {
		return *r
	}
	return archiveRun{}
}

func (s *Server) setArchive(id int64, f func(*archiveRun)) {
	s.archive.mu.Lock()
	defer s.archive.mu.Unlock()
	if s.archive.runs == nil {
		s.archive.runs = map[int64]*archiveRun{}
	}
	r := s.archive.runs[id]
	if r == nil {
		r = &archiveRun{}
		s.archive.runs[id] = r
	}
	f(r)
}

// slowOps memperpanjang batas waktu koneksi untuk perintah yang memang lama (memindai ribuan script).
// RouterOS menghitung ulang setiap script saat print, jadi 15 ribu catatan bisa butuh beberapa menit.
func slowOps(c ros.Client, d time.Duration) (restore func()) {
	t, ok := c.(ros.Timeouter)
	if !ok {
		return func() {}
	}
	old := t.SetTimeout(d)
	return func() { t.SetTimeout(old) }
}

// removeScripts menghapus script per 300. Koneksi API mengirim satu perintah per kelompok
// (=.id=*1,*2,…); REST menghapus satu per satu (lebih lambat, tetap aman).
func removeScripts(c ros.Client, ids []string) error {
	for len(ids) > 0 {
		n := min(300, len(ids))
		if err := c.Remove("/system/script", ids[:n]...); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return nil
}

// archiveCutoff: catatan sebelum awal bulan ini dikurangi (keep-1) bulan dipindahkan.
func archiveCutoff(now time.Time, keep int) time.Time {
	return time.Date(now.Year(), now.Month()-time.Month(max(keep, 1)-1), 1, 0, 0, 0, 0, now.Location())
}

// runArchive: satu kali proses arsip untuk satu router. Catatan baru dihapus dari router SETELAH
// tersimpan di SQLite (transaksi selesai), jadi tidak ada data yang hilang bila proses terputus.
func (s *Server) runArchive(rt *store.Router, keep int) (archived int, err error) {
	c, release, err := s.pool.acquire(rt)
	if err != nil {
		return 0, err
	}
	defer release()
	defer slowOps(c, 10*time.Minute)()
	s.setArchive(rt.ID, func(r *archiveRun) {
		r.Msg = "Mengambil daftar catatan penjualan dari router… (bisa beberapa menit bila catatannya belasan ribu)"
	})
	all, err := c.Print("/system/script", map[string]string{"comment": "mikhmon"}, ".id", "name", "owner", "source")
	if err != nil {
		return 0, err
	}
	cut := archiveCutoff(s.rnow(rt, c), keep)
	type rec struct {
		id string
		a  store.ArchivedSale
	}
	var old []rec
	for _, it := range all {
		sl, ok := ros.ParseSale("", it["name"])
		if !ok || sl.When.IsZero() || !sl.When.Before(cut) {
			continue
		}
		old = append(old, rec{it[".id"], store.ArchivedSale{Name: it["name"], Owner: it["owner"], Source: it["source"], Month: ros.MonthOwner(sl.When), Price: sl.Price}})
	}
	for i := 0; i < len(old); i += 500 {
		batch := old[i:min(i+500, len(old))]
		list := make([]store.ArchivedSale, len(batch))
		ids := make([]string, len(batch))
		for j, r := range batch {
			list[j], ids[j] = r.a, r.id
		}
		if _, err := s.st.ArchiveSales(rt.ID, list); err != nil {
			return archived, fmt.Errorf("simpan arsip: %w", err)
		}
		if err := removeScripts(c, ids); err != nil {
			return archived, fmt.Errorf("hapus dari router: %w", err)
		}
		archived += len(batch)
		done := archived
		s.setArchive(rt.ID, func(r *archiveRun) { r.Msg = fmt.Sprintf("Memindahkan… %d dari %d catatan", done, len(old)) })
	}
	return archived, nil
}

func (s *Server) startArchive(rt *store.Router, keep int, auto bool) bool {
	started := false
	s.setArchive(rt.ID, func(r *archiveRun) {
		if !r.Running {
			r.Running, r.Msg, r.At, started = true, "Memulai…", time.Now(), true
		}
	})
	if !started {
		return false
	}
	go func(rt store.Router) {
		n, err := s.runArchive(&rt, keep)
		msg := fmt.Sprintf("%d catatan penjualan lama dipindahkan ke arsip.", n)
		if n == 0 && err == nil {
			msg = "Tidak ada catatan yang perlu diarsipkan."
		}
		if err != nil {
			msg = fmt.Sprintf("Berhenti setelah %d catatan: %v (jalankan lagi untuk melanjutkan)", n, err)
			log.Printf("arsip %s: %v", rt.Session, err)
		}
		cfg := s.st.ArchiveConfig(rt.ID)
		cfg.LastRun, cfg.LastMsg = time.Now().Format("2006-01-02 15:04"), msg
		if auto {
			cfg.LastMsg = "Otomatis: " + msg
		}
		s.st.SaveArchiveConfig(rt.ID, cfg)
		s.setArchive(rt.ID, func(r *archiveRun) { r.Running, r.Msg = false, msg })
	}(*rt)
	return true
}

// archiveWorker: arsip otomatis sekali sehari (dini hari, saat sepi).
func (s *Server) archiveWorker() {
	for {
		time.Sleep(30 * time.Minute)
		if h := time.Now().Hour(); h < 1 || h > 5 {
			continue
		}
		rs, _ := s.st.Routers()
		for _, rt := range rs {
			cfg := s.st.ArchiveConfig(rt.ID)
			if cfg.Auto && !strings.HasPrefix(cfg.LastRun, time.Now().Format("2006-01-02")) {
				s.startArchive(rt, cfg.Months, true)
			}
		}
	}
}

type archiveView struct {
	Cfg         store.ArchiveConfig
	Run         archiveRun
	Count       int
	Total       float64
	First, Last string
	Cutoff      string
}

func (s *Server) archiveInfo(rt *store.Router) archiveView {
	v := archiveView{Cfg: s.st.ArchiveConfig(rt.ID), Run: s.archiveState(rt.ID)}
	sum, cnt := s.st.ArchiveTotals(rt.ID)
	var months []time.Time
	for m, n := range cnt {
		v.Count += n
		v.Total += sum[m]
		if t, ok := ros.ParseRosDate(m[:3] + "/01/" + m[3:]); ok {
			months = append(months, t)
		}
	}
	sort.Slice(months, func(i, j int) bool { return months[i].Before(months[j]) })
	if len(months) > 0 {
		v.First, v.Last = ros.MonthOwner(months[0]), ros.MonthOwner(months[len(months)-1])
	}
	v.Cutoff = archiveCutoff(time.Now(), v.Cfg.Months).Format("02/01/2006")
	return v
}

// withArchiveMonths: pilihan bulan di Laporan ditambah bulan-bulan yang hanya ada di arsip.
func (s *Server) withArchiveMonths(rt *store.Router, months []string) []string {
	have := map[string]bool{}
	for _, m := range months {
		have[m] = true
	}
	_, cnt := s.st.ArchiveTotals(rt.ID)
	var extra []time.Time
	for m := range cnt {
		if !have[m] && len(m) == 7 {
			if t, ok := ros.ParseRosDate(m[:3] + "/01/" + m[3:]); ok {
				extra = append(extra, t)
			}
		}
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i].After(extra[j]) })
	for _, t := range extra {
		months = append(months, ros.MonthOwner(t))
	}
	return months
}

func (s *Server) archivePost(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	cfg := s.st.ArchiveConfig(rt.ID)
	if n, err := fmt.Sscan(r.FormValue("months"), &cfg.Months); n == 0 || err != nil || cfg.Months < 1 || cfg.Months > 24 {
		cfg.Months = 3
	}
	cfg.Auto = r.FormValue("auto") == "on"
	s.st.SaveArchiveConfig(rt.ID, cfg)
	if r.FormValue("run") == "1" {
		if s.startArchive(rt, cfg.Months, false) {
			s.flash(r, "Arsip berjalan di latar belakang. Halaman ini boleh ditinggal; muat ulang untuk melihat kemajuan.")
		} else {
			s.flash(r, "Arsip sedang berjalan.")
		}
	} else {
		s.flash(r, "Pengaturan arsip tersimpan.")
	}
	redirect(w, r, rpath(rt, "/report#arsip"))
}
