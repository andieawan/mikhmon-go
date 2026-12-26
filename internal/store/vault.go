package store

import (
	"encoding/json"
	"sort"
	"time"
)

// Cadangan user hotspot & PPP secret: salinan isi router disimpan (terenkripsi, karena memuat
// password pelanggan) supaya user yang terhapus bisa dikembalikan dari Go-Router.

const vaultSchema = `
CREATE TABLE IF NOT EXISTS router_objects (
  router_id INTEGER NOT NULL, kind TEXT NOT NULL, name TEXT NOT NULL,
  data_enc TEXT NOT NULL, profile TEXT NOT NULL DEFAULT '', comment TEXT NOT NULL DEFAULT '',
  first_seen TEXT NOT NULL, last_seen TEXT NOT NULL, deleted_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(router_id, kind, name)
);
CREATE INDEX IF NOT EXISTS router_objects_del ON router_objects(router_id, kind, deleted_at);
`

type VaultItem struct {
	Kind, Name, Profile, Comment string
	FirstSeen, LastSeen, Deleted string
	Data                         map[string]string `json:"-"`
}

type VaultStats struct {
	Kept, Deleted int
}

// SyncVault mencocokkan isi router sekarang dengan cadangan: yang ada disimpan/diperbarui,
// yang tidak ada lagi ditandai terhapus. Mengembalikan jumlah yang baru terdeteksi terhapus.
func (s *Store) SyncVault(routerID int64, kind string, items []map[string]string) (deleted int, err error) {
	now := time.Now().Format(TimeFmt)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	present := map[string]bool{}
	for _, it := range items {
		name := it["name"]
		if name == "" {
			continue
		}
		present[name] = true
		b, _ := json.Marshal(it)
		enc, err := s.encrypt(string(b))
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO router_objects(router_id,kind,name,data_enc,profile,comment,first_seen,last_seen,deleted_at)
			VALUES(?,?,?,?,?,?,?,?, '')
			ON CONFLICT(router_id,kind,name) DO UPDATE SET data_enc=excluded.data_enc, profile=excluded.profile,
			comment=excluded.comment, last_seen=excluded.last_seen, deleted_at=''`,
			routerID, kind, name, enc, it["profile"], it["comment"], now, now); err != nil {
			return 0, err
		}
	}
	rows, err := tx.Query(`SELECT name FROM router_objects WHERE router_id=? AND kind=? AND deleted_at=''`, routerID, kind)
	if err != nil {
		return 0, err
	}
	var gone []string
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil && !present[n] {
			gone = append(gone, n)
		}
	}
	rows.Close()
	for _, n := range gone {
		if _, err := tx.Exec(`UPDATE router_objects SET deleted_at=? WHERE router_id=? AND kind=? AND name=?`, now, routerID, kind, n); err != nil {
			return 0, err
		}
	}
	return len(gone), tx.Commit()
}

func (s *Store) VaultStats(routerID int64, kind string) VaultStats {
	var st VaultStats
	s.db.QueryRow(`SELECT COUNT(*) FROM router_objects WHERE router_id=? AND kind=? AND deleted_at=''`, routerID, kind).Scan(&st.Kept)
	s.db.QueryRow(`SELECT COUNT(*) FROM router_objects WHERE router_id=? AND kind=? AND deleted_at<>''`, routerID, kind).Scan(&st.Deleted)
	return st
}

// VaultDeleted: user yang sudah tidak ada di router, terbaru terhapus dulu (maks 2000).
func (s *Store) VaultDeleted(routerID int64, kind string) []VaultItem {
	rows, err := s.db.Query(`SELECT kind,name,profile,comment,first_seen,last_seen,deleted_at FROM router_objects
		WHERE router_id=? AND kind=? AND deleted_at<>'' ORDER BY deleted_at DESC, name LIMIT 2000`, routerID, kind)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []VaultItem
	for rows.Next() {
		var v VaultItem
		if rows.Scan(&v.Kind, &v.Name, &v.Profile, &v.Comment, &v.FirstSeen, &v.LastSeen, &v.Deleted) == nil {
			out = append(out, v)
		}
	}
	return out
}

// VaultGet: data lengkap satu user (didekripsi).
func (s *Store) VaultGet(routerID int64, kind, name string) (map[string]string, bool) {
	var enc string
	if s.db.QueryRow(`SELECT data_enc FROM router_objects WHERE router_id=? AND kind=? AND name=?`, routerID, kind, name).Scan(&enc) != nil {
		return nil, false
	}
	plain, err := s.decrypt(enc)
	if err != nil {
		return nil, false
	}
	var m map[string]string
	if json.Unmarshal([]byte(plain), &m) != nil {
		return nil, false
	}
	return m, true
}

// VaultRestored menandai user sudah ada lagi di router.
func (s *Store) VaultRestored(routerID int64, kind, name string) {
	s.db.Exec(`UPDATE router_objects SET deleted_at='', last_seen=? WHERE router_id=? AND kind=? AND name=?`, time.Now().Format(TimeFmt), routerID, kind, name)
}

func (s *Store) VaultForget(routerID int64, kind string, names []string) {
	for _, n := range names {
		s.db.Exec(`DELETE FROM router_objects WHERE router_id=? AND kind=? AND name=? AND deleted_at<>''`, routerID, kind, n)
	}
}

// VaultPrune menghapus catatan user terhapus yang lebih tua dari days hari.
func (s *Store) VaultPrune(days int) {
	s.db.Exec(`DELETE FROM router_objects WHERE deleted_at<>'' AND deleted_at<?`, time.Now().AddDate(0, 0, -days).Format(TimeFmt))
}

// VaultComments: daftar comment (batch voucher) di antara user terhapus, untuk filter.
func (s *Store) VaultComments(routerID int64, kind string) []string {
	list := s.strList(`SELECT DISTINCT comment FROM router_objects WHERE router_id=? AND kind=? AND deleted_at<>'' AND comment<>''`, routerID, kind)
	sort.Strings(list)
	return list
}
