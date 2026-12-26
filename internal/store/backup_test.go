package store

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupRestoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.SetSetting("penanda", "lama")
	name, err := st.CreateBackup("test", false)
	if err != nil {
		t.Fatal(err)
	}
	st.SetSetting("penanda", "baru")
	if _, err := st.BackupPath("../x.zip"); err == nil {
		t.Fatal("path traversal harus ditolak")
	}
	p, err := st.BackupPath(name)
	if err != nil {
		t.Fatal(err)
	}
	files, err := StageRestore(dir, p)
	if err != nil || len(files) != 2 {
		t.Fatalf("stage: %v %v", files, err)
	}
	st.Close()
	if ok, err := ApplyPendingRestore(dir); !ok || err != nil {
		t.Fatalf("apply: %v %v", ok, err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if v := st2.Setting("penanda", ""); v != "lama" {
		t.Fatalf("setelah restore: %q", v)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "pre-restore-*", "mikhmon.db")); len(m) != 1 {
		t.Fatal("data lama tidak disimpan")
	}
	// file bukan backup ditolak
	bad := filepath.Join(dir, "bad.zip")
	os.WriteFile(bad, []byte("bukan zip"), 0o600)
	if _, err := StageRestore(dir, bad); err == nil {
		t.Fatal("file rusak harus ditolak")
	}
}

func TestSeedTemplateUpgrade(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.SaveTemplate("a", "v1") // dipasang versi lama tanpa catatan hash
	h := sha256.Sum256([]byte("v1"))
	st.SeedTemplate("a", "v2", hex.EncodeToString(h[:]))
	if s, _ := st.Template("a"); s != "v2" {
		t.Fatalf("tidak diperbarui: %q", s)
	}
	st.SeedTemplate("a", "v3")
	if s, _ := st.Template("a"); s != "v3" {
		t.Fatalf("versi tercatat tidak diperbarui: %q", s)
	}
	st.SaveTemplate("a", "edit pengguna")
	st.SeedTemplate("a", "v4")
	if s, _ := st.Template("a"); s != "edit pengguna" {
		t.Fatalf("edit pengguna tertimpa: %q", s)
	}
	st.SeedTemplate("b", "x")
	if s, _ := st.Template("b"); s != "x" {
		t.Fatal("template baru tidak ditambah")
	}
}
