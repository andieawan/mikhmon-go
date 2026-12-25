package store

// Statistik aplikasi/situs GABUNGAN seluruh jaringan (bukan per pelanggan): byte per kategori per jam.

const appSchema = `
CREATE TABLE IF NOT EXISTS app_usage (
  router_id INTEGER NOT NULL, hour TEXT NOT NULL, cat TEXT NOT NULL, bytes INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(router_id, hour, cat)
);
`

// AddAppBytes menambah byte per kategori pada jam tertentu ("2006-01-02 15").
func (s *Store) AddAppBytes(routerID int64, hour string, deltas map[string]int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for cat, b := range deltas {
		if b <= 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO app_usage(router_id,hour,cat,bytes) VALUES(?,?,?,?)
			ON CONFLICT(router_id,hour,cat) DO UPDATE SET bytes=bytes+excluded.bytes`, routerID, hour, cat, b); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

type AppHour struct {
	Hour, Cat string
	Bytes     int64
}

// AppHours: semua baris pada bulan "2006-01".
func (s *Store) AppHours(routerID int64, month string) []AppHour {
	rows, err := s.db.Query(`SELECT hour,cat,bytes FROM app_usage WHERE router_id=? AND substr(hour,1,7)=? ORDER BY hour`, routerID, month)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []AppHour
	for rows.Next() {
		var a AppHour
		if rows.Scan(&a.Hour, &a.Cat, &a.Bytes) == nil {
			out = append(out, a)
		}
	}
	return out
}

func (s *Store) AppMonths(routerID int64) []string {
	return s.strList(`SELECT DISTINCT substr(hour,1,7) FROM app_usage WHERE router_id=? ORDER BY 1 DESC`, routerID)
}
