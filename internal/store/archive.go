package store

import (
	"encoding/json"
	"fmt"
)

// Arsip penjualan: catatan penjualan Mikhmon (/system script comment=mikhmon) yang dipindah dari router
// ke SQLite supaya router tidak menyimpan ribuan script. Isinya sama persis (nama script asli).

const archiveSchema = `
CREATE TABLE IF NOT EXISTS sales_archive (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  router_id INTEGER NOT NULL, name TEXT NOT NULL, owner TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT '',
  month TEXT NOT NULL, price REAL NOT NULL DEFAULT 0, archived_at TEXT NOT NULL DEFAULT (datetime('now','localtime')),
  UNIQUE(router_id, name)
);
CREATE INDEX IF NOT EXISTS sales_archive_month ON sales_archive(router_id, month);
`

type ArchivedSale struct {
	ID                         int64
	Name, Owner, Source, Month string
	Price                      float64
}

// ArchiveSales menyimpan catatan dalam satu transaksi (yang sudah ada diabaikan). Mengembalikan jumlah baris baru.
func (s *Store) ArchiveSales(routerID int64, list []ArchivedSale) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`INSERT OR IGNORE INTO sales_archive(router_id,name,owner,source,month,price) VALUES(?,?,?,?,?,?)`)
	if err != nil {
		return 0, err
	}
	defer st.Close()
	n := 0
	for _, a := range list {
		res, err := st.Exec(routerID, a.Name, a.Owner, a.Source, a.Month, a.Price)
		if err != nil {
			return 0, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, tx.Commit()
}

// ArchivedMonth: semua catatan arsip satu bulan (owner "dec2026").
func (s *Store) ArchivedMonth(routerID int64, month string) []ArchivedSale {
	rows, err := s.db.Query(`SELECT id,name,owner,source,month,price FROM sales_archive WHERE router_id=? AND month=?`, routerID, month)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []ArchivedSale
	for rows.Next() {
		var a ArchivedSale
		if rows.Scan(&a.ID, &a.Name, &a.Owner, &a.Source, &a.Month, &a.Price) == nil {
			out = append(out, a)
		}
	}
	return out
}

// ArchiveTotals: total & jumlah per bulan dari arsip.
func (s *Store) ArchiveTotals(routerID int64) (sum map[string]float64, count map[string]int) {
	sum, count = map[string]float64{}, map[string]int{}
	rows, err := s.db.Query(`SELECT month, SUM(price), COUNT(*) FROM sales_archive WHERE router_id=? GROUP BY month`, routerID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		var v float64
		var n int
		if rows.Scan(&m, &v, &n) == nil {
			sum[m], count[m] = v, n
		}
	}
	return
}

func (s *Store) DeleteArchived(routerID int64, ids []int64) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`DELETE FROM sales_archive WHERE router_id=? AND id=?`, routerID, id); err != nil {
			return err
		}
	}
	return nil
}

// ArchiveConfig: arsip otomatis harian.
type ArchiveConfig struct {
	Auto    bool   `json:"auto"`
	Months  int    `json:"months"` // simpan di router N bulan terakhir (bulan berjalan + N-1 sebelumnya)
	LastRun string `json:"last_run"`
	LastMsg string `json:"last_msg"`
}

func (s *Store) ArchiveConfig(routerID int64) ArchiveConfig {
	c := ArchiveConfig{Months: 3}
	json.Unmarshal([]byte(s.Setting(fmt.Sprintf("archive:%d", routerID), "{}")), &c)
	if c.Months < 1 {
		c.Months = 1
	}
	return c
}

func (s *Store) SaveArchiveConfig(routerID int64, c ArchiveConfig) error {
	b, _ := json.Marshal(c)
	return s.SetSetting(fmt.Sprintf("archive:%d", routerID), string(b))
}

// ArchivedNames: nama semua catatan arsip (untuk mencegah hitung dobel bila penghapusan di router gagal).
func (s *Store) ArchivedNames(routerID int64) map[string]bool {
	out := map[string]bool{}
	rows, err := s.db.Query(`SELECT name FROM sales_archive WHERE router_id=?`, routerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			out[n] = true
		}
	}
	return out
}
