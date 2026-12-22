package web

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Halaman "Gangguan Internet": riwayat router tidak terjangkau, PPPoE putus, gangguan massal,
// interface down, dan restart — dicatat oleh worker Notifikasi Gangguan. Tidak butuh koneksi router,
// jadi tetap bisa dibuka saat router sedang mati.

var incidentKinds = map[string]string{
	"router": "Router tidak terjangkau",
	"mass":   "Gangguan massal",
	"ppp":    "PPPoE putus",
	"iface":  "Interface down",
	"reboot": "Router restart",
}

var incidentOrder = []struct{ Key, Name string }{
	{"router", "Router tidak terjangkau"}, {"mass", "Gangguan massal"}, {"ppp", "PPPoE putus"},
	{"iface", "Interface down"}, {"reboot", "Router restart"},
}

type incidentRow struct {
	store.Incident
	KindName, StartStr, EndStr, Dur string
	Ongoing                         bool
	Secs                            float64
}

type incidentTop struct {
	Name  string
	Count int
	Dur   string
}

// localNow: jam lokal router tanpa koneksi (pakai selisih jam yang tersimpan bila ada).
func (s *Server) localNow(rt *store.Router) time.Time {
	if v, ok := s.cache.get(rkey(rt, "clockoff")); ok {
		return time.Now().Add(v.(time.Duration))
	}
	return time.Now()
}

func (s *Server) outagePage(w http.ResponseWriter, r *http.Request, rt *store.Router, _ ros.Client) {
	now := s.localNow(rt)
	month := r.URL.Query().Get("month")
	mt, err := time.ParseInLocation("2006-01", month, time.Local)
	if err != nil {
		mt = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
		month = mt.Format("2006-01")
	}
	kind := r.URL.Query().Get("kind")
	list := s.st.Incidents(rt.ID, mt.Format(store.TimeFmt), mt.AddDate(0, 1, 0).Format(store.TimeFmt))

	var rows, ongoing []incidentRow
	counts := map[string]int{}
	var routerDown time.Duration
	type agg struct {
		n int
		d time.Duration
	}
	pppAgg := map[string]*agg{}
	for _, in := range list {
		st, _ := time.ParseInLocation(store.TimeFmt, in.Started, time.Local)
		row := incidentRow{Incident: in, KindName: incidentKinds[in.Kind], StartStr: st.Format("02/01 15:04")}
		if row.KindName == "" {
			row.KindName = in.Kind
		}
		end := now
		if in.Ended == "" {
			row.Ongoing = true
			row.EndStr = "masih berlangsung"
		} else if et, err := time.ParseInLocation(store.TimeFmt, in.Ended, time.Local); err == nil {
			end = et
			row.EndStr = et.Format("15:04")
			if et.Format("2006-01-02") != st.Format("2006-01-02") {
				row.EndStr = et.Format("02/01 15:04")
			}
		}
		d := end.Sub(st)
		if d < 0 {
			d = 0
		}
		row.Secs = d.Seconds()
		if in.Kind == "reboot" {
			row.Dur, row.EndStr = "—", ""
		} else {
			row.Dur = durID(d)
		}
		inMonth := !st.Before(mt) && st.Before(mt.AddDate(0, 1, 0))
		if inMonth {
			counts[in.Kind]++
			counts["all"]++
			switch in.Kind {
			case "router":
				routerDown += d
			case "ppp":
				a := pppAgg[in.Target]
				if a == nil {
					a = &agg{}
					pppAgg[in.Target] = a
				}
				a.n++
				a.d += d
			}
		}
		if row.Ongoing {
			ongoing = append(ongoing, row)
		}
		if kind == "" || kind == in.Kind {
			rows = append(rows, row)
		}
	}
	var top []incidentTop
	for name, a := range pppAgg {
		top = append(top, incidentTop{name, a.n, durID(a.d)})
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].Count != top[j].Count {
			return top[i].Count > top[j].Count
		}
		return top[i].Name < top[j].Name
	})
	if len(top) > 8 {
		top = top[:8]
	}
	// persentase router terjangkau bulan ini (sampai sekarang)
	span := now.Sub(mt)
	if end := mt.AddDate(0, 1, 0); now.After(end) {
		span = end.Sub(mt)
	}
	uptimePct := 100.0
	if span > 0 {
		uptimePct = 100 * (1 - routerDown.Seconds()/span.Seconds())
		if uptimePct < 0 {
			uptimePct = 0
		}
	}
	months := s.st.IncidentMonths(rt.ID)
	if len(months) == 0 || months[0] != now.Format("2006-01") {
		months = append([]string{now.Format("2006-01")}, months...)
	}
	acfg := s.st.AlertConfig(rt.ID)
	s.render(w, r, "outages", &Page{Title: "Gangguan Internet", Router: rt, Active: "outages", Data: map[string]any{
		"Rows": rows, "Ongoing": ongoing, "Counts": counts, "Kind": kind, "Kinds": incidentOrder,
		"Month": month, "Months": months, "RouterDown": durID(routerDown), "Uptime": strconv.FormatFloat(uptimePct, 'f', 2, 64),
		"Top": top, "Enabled": acfg.Enabled, "PPPoE": acfg.PPPoE,
	}})
}

func (s *Server) outageDelete(w http.ResponseWriter, r *http.Request, rt *store.Router, _ ros.Client) {
	r.ParseForm()
	var ids []int64
	for _, v := range r.Form["id"] {
		if id, err := strconv.ParseInt(v, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	if err := s.st.DeleteIncidents(rt.ID, ids); err != nil {
		s.flash(r, "Gagal menghapus: "+err.Error())
	} else {
		s.flash(r, strconv.Itoa(len(ids))+" catatan gangguan dihapus.")
	}
	redirect(w, r, rpath(rt, "/outages?month="+r.FormValue("month")))
}
