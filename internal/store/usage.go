package store

// Pemakaian kuota PPPoE per pelanggan per bulan (dari penghitung byte interface pppoe-in di router).
// rx = dari sisi router: diterima dari pelanggan (upload pelanggan); tx = download pelanggan.

const usageSchema = `
CREATE TABLE IF NOT EXISTS ppp_usage (
  router_id INTEGER NOT NULL, secret TEXT NOT NULL, month TEXT NOT NULL,
  up INTEGER NOT NULL DEFAULT 0, down INTEGER NOT NULL DEFAULT 0, updated TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(router_id, secret, month)
);
`

type Usage struct {
	Secret   string
	Up, Down int64
	Updated  string
}

// AddUsage menambah pemakaian (byte) ke bulan tersebut.
func (s *Store) AddUsage(routerID int64, month string, at string, deltas map[string][2]int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for secret, d := range deltas {
		if d[0] == 0 && d[1] == 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO ppp_usage(router_id,secret,month,up,down,updated) VALUES(?,?,?,?,?,?)
			ON CONFLICT(router_id,secret,month) DO UPDATE SET up=up+excluded.up, down=down+excluded.down, updated=excluded.updated`,
			routerID, secret, month, d[0], d[1], at); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UsageMonth(routerID int64, month string) []Usage {
	rows, err := s.db.Query(`SELECT secret,up,down,updated FROM ppp_usage WHERE router_id=? AND month=? ORDER BY up+down DESC`, routerID, month)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		if rows.Scan(&u.Secret, &u.Up, &u.Down, &u.Updated) == nil {
			out = append(out, u)
		}
	}
	return out
}

func (s *Store) UsageMonths(routerID int64) []string {
	rows, err := s.db.Query(`SELECT DISTINCT month FROM ppp_usage WHERE router_id=? ORDER BY month DESC`, routerID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if rows.Scan(&m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// UsageHistory: pemakaian satu pelanggan per bulan (terbaru dulu, maks 12).
func (s *Store) UsageHistory(routerID int64, secret string) []Usage {
	rows, err := s.db.Query(`SELECT month,up,down,updated FROM ppp_usage WHERE router_id=? AND secret=? ORDER BY month DESC LIMIT 12`, routerID, secret)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		if rows.Scan(&u.Secret, &u.Up, &u.Down, &u.Updated) == nil {
			out = append(out, u)
		}
	}
	return out
}
