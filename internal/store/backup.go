package store

import (
	"archive/zip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Backup & restore: arsip .zip berisi snapshot mikhmon.db (VACUUM INTO), secret.key (kunci enkripsi
// password router — tanpa ini password tersimpan tidak bisa dibuka) dan opsional wa.db (sesi WhatsApp).

type BackupConfig struct {
	Auto    bool   `json:"auto"`
	Hour    int    `json:"hour"` // jam backup otomatis (default 2)
	Keep    int    `json:"keep"` // simpan N backup terakhir (default 7)
	WithWA  bool   `json:"with_wa"`
	LastRun string `json:"last_run"`
	LastMsg string `json:"last_msg"`
}

func (s *Store) BackupConfig() BackupConfig {
	c := BackupConfig{Auto: true, Hour: 2, Keep: 7}
	json.Unmarshal([]byte(s.Setting("backup", "{}")), &c)
	if c.Keep < 1 {
		c.Keep = 1
	}
	if c.Hour < 0 || c.Hour > 23 {
		c.Hour = 2
	}
	return c
}

func (s *Store) SaveBackupConfig(c BackupConfig) error {
	b, _ := json.Marshal(c)
	return s.SetSetting("backup", string(b))
}

func (s *Store) BackupDir() string { return filepath.Join(s.dir, "backups") }

type BackupFile struct {
	Name string
	Size int64
	Time time.Time
}

func (s *Store) Backups() []BackupFile {
	ents, _ := os.ReadDir(s.BackupDir())
	var out []BackupFile
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".zip") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			out = append(out, BackupFile{e.Name(), fi.Size(), fi.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out
}

// snapshot menyalin database SQLite secara konsisten (aman walau sedang dipakai).
func snapshot(db *sql.DB, dst string) error {
	os.Remove(dst)
	_, err := db.Exec(`VACUUM INTO ?`, dst)
	return err
}

// CreateBackup membuat file backup baru di folder backups dan mengembalikan namanya.
func (s *Store) CreateBackup(version string, withWA bool) (string, error) {
	dir := s.BackupDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(s.dir, ".bk-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	files := map[string]string{"secret.key": filepath.Join(s.dir, "secret.key")}
	dbSnap := filepath.Join(tmp, "mikhmon.db")
	if err := snapshot(s.db, dbSnap); err != nil {
		return "", fmt.Errorf("snapshot database: %w", err)
	}
	files["mikhmon.db"] = dbSnap
	if waPath := filepath.Join(s.dir, "wa.db"); withWA {
		if _, err := os.Stat(waPath); err == nil {
			wdb, err := sql.Open("sqlite3", waPath+"?_busy_timeout=5000")
			if err == nil {
				snap := filepath.Join(tmp, "wa.db")
				if snapshot(wdb, snap) == nil {
					files["wa.db"] = snap
				}
				wdb.Close()
			}
		}
	}
	name := "mikhmon-go-" + time.Now().Format("20060102-150405") + ".zip"
	part := filepath.Join(dir, name+".part")
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	zw := zip.NewWriter(f)
	meta, _ := json.Marshal(map[string]string{"app": "mikhmon-go", "version": version, "created": time.Now().Format(time.RFC3339)})
	w, _ := zw.Create("meta.json")
	w.Write(meta)
	for _, n := range []string{"mikhmon.db", "secret.key", "wa.db"} {
		src, ok := files[n]
		if !ok {
			continue
		}
		if err := addFile(zw, n, src); err != nil {
			zw.Close()
			f.Close()
			os.Remove(part)
			return "", err
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		os.Remove(part)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(part)
		return "", err
	}
	return name, os.Rename(part, filepath.Join(dir, name))
}

func addFile(zw *zip.Writer, name, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
	if err != nil {
		return err
	}
	_, err = io.Copy(w, in)
	return err
}

// PruneBackups menyisakan keep file backup terbaru.
func (s *Store) PruneBackups(keep int) {
	for i, b := range s.Backups() {
		if i >= keep {
			os.Remove(filepath.Join(s.BackupDir(), b.Name))
		}
	}
}

// BackupPath memvalidasi nama file (tanpa path) dan mengembalikan lokasinya.
func (s *Store) BackupPath(name string) (string, error) {
	if name == "" || name != filepath.Base(name) || !strings.HasSuffix(name, ".zip") || strings.HasPrefix(name, ".") {
		return "", errors.New("nama file backup tidak valid")
	}
	p := filepath.Join(s.BackupDir(), name)
	if _, err := os.Stat(p); err != nil {
		return "", errors.New("file backup tidak ditemukan")
	}
	return p, nil
}

const restoreDir = "restore-pending"

// StageRestore memeriksa arsip backup lalu menyiapkannya untuk dipasang saat aplikasi mulai ulang.
// Mengembalikan daftar file yang akan dipulihkan.
func StageRestore(dataDir, zipPath string) ([]string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, errors.New("bukan file backup Mikhmon-Go (.zip) yang valid")
	}
	defer zr.Close()
	stage := filepath.Join(dataDir, restoreDir)
	os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return nil, err
	}
	var got []string
	allowed := map[string]bool{"mikhmon.db": true, "secret.key": true, "wa.db": true}
	for _, f := range zr.File {
		if !allowed[f.Name] {
			continue
		}
		if f.UncompressedSize64 > 2<<30 {
			os.RemoveAll(stage)
			return nil, errors.New("isi backup terlalu besar")
		}
		rc, err := f.Open()
		if err != nil {
			os.RemoveAll(stage)
			return nil, err
		}
		out, err := os.OpenFile(filepath.Join(stage, f.Name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err == nil {
			_, err = io.Copy(out, io.LimitReader(rc, 2<<30))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
		}
		rc.Close()
		if err != nil {
			os.RemoveAll(stage)
			return nil, err
		}
		got = append(got, f.Name)
	}
	has := map[string]bool{}
	for _, n := range got {
		has[n] = true
	}
	if !has["mikhmon.db"] || !has["secret.key"] {
		os.RemoveAll(stage)
		return nil, errors.New("backup tidak lengkap (mikhmon.db dan secret.key wajib ada)")
	}
	if err := validateDB(filepath.Join(stage, "mikhmon.db")); err != nil {
		os.RemoveAll(stage)
		return nil, err
	}
	if fi, _ := os.Stat(filepath.Join(stage, "secret.key")); fi == nil || fi.Size() == 0 {
		os.RemoveAll(stage)
		return nil, errors.New("secret.key di backup kosong")
	}
	sort.Strings(got)
	return got, nil
}

func validateDB(path string) error {
	db, err := sql.Open("sqlite3", path+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var ok string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ok); err != nil || ok != "ok" {
		return errors.New("database di backup rusak")
	}
	for _, t := range []string{"routers", "admins", "settings"} {
		var n int
		if db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, t).Scan(&n); n == 0 {
			return fmt.Errorf("database di backup bukan milik Mikhmon-Go (tabel %s tidak ada)", t)
		}
	}
	return nil
}

// ApplyPendingRestore dipanggil sebelum Open: bila ada backup yang disiapkan, data lama dipindah
// ke folder pre-restore-<waktu> lalu file backup dipasang.
func ApplyPendingRestore(dataDir string) (bool, error) {
	stage := filepath.Join(dataDir, restoreDir)
	ents, err := os.ReadDir(stage)
	if err != nil || len(ents) == 0 {
		return false, nil
	}
	old := filepath.Join(dataDir, "pre-restore-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(old, 0o700); err != nil {
		return false, err
	}
	for _, e := range ents {
		n := e.Name()
		for _, suf := range []string{"", "-wal", "-shm"} {
			if _, err := os.Stat(filepath.Join(dataDir, n+suf)); err == nil {
				if err := os.Rename(filepath.Join(dataDir, n+suf), filepath.Join(old, n+suf)); err != nil {
					return false, err
				}
			}
		}
		if err := os.Rename(filepath.Join(stage, n), filepath.Join(dataDir, n)); err != nil {
			return false, err
		}
	}
	return true, os.RemoveAll(stage)
}
