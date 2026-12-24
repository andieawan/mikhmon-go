package web

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// Pemakaian kuota per pelanggan PPPoE: setiap 5 menit penghitung byte interface <pppoe-NAMA> dibaca,
// selisihnya dijumlahkan per bulan. Sesi baru (sambung ulang) terdeteksi dari .id sesi PPP active.

type usageSample struct {
	session  string
	rx, tx   int64
	observed bool
}

var usageState = struct {
	sync.Mutex
	last map[int64]map[string]usageSample
}{last: map[int64]map[string]usageSample{}}

const usageEvery = 5 * time.Minute

func (s *Server) usageWorker() {
	time.Sleep(45 * time.Second)
	for {
		rs, _ := s.st.Routers()
		for _, rt := range rs {
			s.sampleUsage(rt)
		}
		time.Sleep(usageEvery)
	}
}

func (s *Server) sampleUsage(rt *store.Router) {
	c, release, err := s.pool.acquire(rt)
	if err != nil {
		return
	}
	act, err1 := c.Print("/ppp/active", nil, ".id", "name")
	ifs, err2 := c.Print("/interface", map[string]string{"type": "pppoe-in"}, "name", "rx-byte", "tx-byte")
	now := s.rnow(rt, c)
	release()
	if err1 != nil || err2 != nil {
		return
	}
	sess := map[string]string{}
	for _, a := range act {
		sess[a["name"]] = a[".id"]
	}
	cur := map[string]usageSample{}
	for _, it := range ifs {
		name := strings.TrimSuffix(strings.TrimPrefix(it["name"], "<pppoe-"), ">")
		if name == it["name"] || sess[name] == "" {
			continue // interface statis / bukan sesi aktif
		}
		rx, _ := strconv.ParseInt(it["rx-byte"], 10, 64)
		tx, _ := strconv.ParseInt(it["tx-byte"], 10, 64)
		cur[name] = usageSample{session: sess[name], rx: rx, tx: tx, observed: true}
	}
	usageState.Lock()
	prev := usageState.last[rt.ID]
	usageState.last[rt.ID] = cur
	usageState.Unlock()
	if prev == nil {
		return // sampel pertama sejak aplikasi jalan: jadi patokan saja
	}
	deltas := map[string][2]int64{}
	for name, c := range cur {
		p, ok := prev[name]
		var up, down int64
		if ok && p.session == c.session && c.rx >= p.rx && c.tx >= p.tx {
			up, down = c.rx-p.rx, c.tx-p.tx
		} else {
			up, down = c.rx, c.tx // sesi baru sejak sampel sebelumnya
		}
		deltas[name] = [2]int64{up, down}
	}
	s.st.AddUsage(rt.ID, now.Format("2006-01"), now.Format(store.TimeFmt), deltas)
}

type usageRow struct {
	store.Usage
	Total int64
	Pct   float64
	Fee   float64
	Note  string
}

func (s *Server) usagePage(w http.ResponseWriter, r *http.Request, rt *store.Router, _ ros.Client) {
	now := s.localNow(rt)
	month := r.URL.Query().Get("month")
	if _, err := time.Parse("2006-01", month); err != nil {
		month = now.Format("2006-01")
	}
	list := s.st.UsageMonth(rt.ID, month)
	custs := s.st.Customers(rt.ID)
	var rows []usageRow
	var sumUp, sumDown, max int64
	for _, u := range list {
		row := usageRow{Usage: u, Total: u.Up + u.Down}
		if cu := custs[u.Secret]; cu != nil {
			row.Fee, row.Note = cu.Fee, cu.Note
		}
		sumUp += u.Up
		sumDown += u.Down
		if row.Total > max {
			max = row.Total
		}
		rows = append(rows, row)
	}
	for i := range rows {
		if max > 0 {
			rows[i].Pct = 100 * float64(rows[i].Total) / float64(max)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Total > rows[j].Total })
	avg := int64(0)
	if len(rows) > 0 {
		avg = (sumUp + sumDown) / int64(len(rows))
	}
	months := s.st.UsageMonths(rt.ID)
	if len(months) == 0 || months[0] != now.Format("2006-01") {
		months = append([]string{now.Format("2006-01")}, months...)
	}
	s.render(w, r, "usage", &Page{Title: "Pemakaian Kuota PPPoE", Router: rt, Active: "usage", Data: map[string]any{
		"Rows": rows, "Month": month, "Months": months, "Up": sumUp, "Down": sumDown, "Total": sumUp + sumDown, "Avg": avg,
		"N": len(rows), "Every": int(usageEvery / time.Minute),
	}})
}
