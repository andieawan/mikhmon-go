package store

// Riwayat gangguan internet: router tidak terjangkau, PPPoE putus, gangguan massal, interface down, restart.
// Waktu disimpan dalam jam lokal router ("2006-01-02 15:04:05").

const incidentSchema = `
CREATE TABLE IF NOT EXISTS incidents (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  router_id INTEGER NOT NULL, key TEXT NOT NULL, kind TEXT NOT NULL, target TEXT NOT NULL DEFAULT '',
  started TEXT NOT NULL, ended TEXT NOT NULL DEFAULT '', cause TEXT NOT NULL DEFAULT '', detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS incidents_rt ON incidents(router_id, started);
`

const TimeFmt = "2006-01-02 15:04:05"

type Incident struct {
	ID                                       int64
	RouterID                                 int64
	Key, Kind, Target, Started, Ended, Cause string
	Detail                                   string
}

// OpenIncident mencatat gangguan baru; bila key yang sama masih terbuka, tidak dibuat dobel.
func (s *Store) OpenIncident(in Incident) error {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM incidents WHERE router_id=? AND key=? AND ended=''`, in.RouterID, in.Key).Scan(&n)
	if n > 0 {
		return nil
	}
	_, err := s.db.Exec(`INSERT INTO incidents(router_id,key,kind,target,started,ended,cause,detail) VALUES(?,?,?,?,?,?,?,?)`,
		in.RouterID, in.Key, in.Kind, in.Target, in.Started, in.Ended, in.Cause, in.Detail)
	return err
}

// CloseIncident menutup gangguan yang masih terbuka dengan key tersebut.
func (s *Store) CloseIncident(routerID int64, key, ended string) error {
	_, err := s.db.Exec(`UPDATE incidents SET ended=? WHERE router_id=? AND key=? AND ended=''`, ended, routerID, key)
	return err
}

// CloseAllIncidents menutup semua gangguan terbuka (dipakai saat aplikasi baru mulai: status lama tidak diketahui).
func (s *Store) CloseAllIncidents(routerID int64, ended, note string) error {
	_, err := s.db.Exec(`UPDATE incidents SET ended=?, detail=CASE WHEN detail='' THEN ? ELSE detail||' · '||? END
		WHERE router_id=? AND ended=''`, ended, note, note, routerID)
	return err
}

// Incidents: gangguan yang dimulai dalam rentang [from, to) — string jam lokal — terbaru dulu,
// ditambah gangguan yang masih berlangsung.
func (s *Store) Incidents(routerID int64, from, to string) []Incident {
	rows, err := s.db.Query(`SELECT id,router_id,key,kind,target,started,ended,cause,detail FROM incidents
		WHERE router_id=? AND ((started>=? AND started<?) OR ended='') ORDER BY started DESC, id DESC LIMIT 2000`, routerID, from, to)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		var in Incident
		if rows.Scan(&in.ID, &in.RouterID, &in.Key, &in.Kind, &in.Target, &in.Started, &in.Ended, &in.Cause, &in.Detail) == nil {
			out = append(out, in)
		}
	}
	return out
}

// IncidentMonths: daftar bulan (YYYY-MM) yang punya catatan, terbaru dulu.
func (s *Store) IncidentMonths(routerID int64) []string {
	rows, err := s.db.Query(`SELECT DISTINCT substr(started,1,7) FROM incidents WHERE router_id=? ORDER BY 1 DESC`, routerID)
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

func (s *Store) DeleteIncidents(routerID int64, ids []int64) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`DELETE FROM incidents WHERE router_id=? AND id=?`, routerID, id); err != nil {
			return err
		}
	}
	return nil
}
