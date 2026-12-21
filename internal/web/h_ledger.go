package web

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"mikhmon-go/internal/ros"
	"mikhmon-go/internal/store"
)

// ---------- pembukuan tagihan ----------

// paidLocal: waktu bayar tersimpan UTC (CURRENT_TIMESTAMP) -> waktu lokal.
func paidLocal(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC)
	if err != nil {
		if t, err = time.Parse(time.RFC3339, s); err != nil {
			return time.Time{}
		}
	}
	return t.Local()
}

type ledgerPay struct {
	ID     int64
	At     string
	Amount float64
	Note   string
	Late   int // hari terlambat dari jatuh tempo
}

type ledgerRow struct {
	Period, Name string
	Fee          float64
	Paid         float64
	Pays         []ledgerPay
	Status       string // lunas | lunas-telat | ditunda | belum | berjalan | di-muka
	Due          string
}

type ledger struct {
	Cust                    *store.Customer
	Rows                    []ledgerRow
	TotalPaid, TotalArrears float64
	ArrearsMonths           []string
	LateCount               int
	From                    string
}

// customerLedger: buku per pelanggan, bulan demi bulan sejak mulai ditagih sampai bulan terakhir yang dibayar.
func (s *Server) customerLedger(cu *store.Customer, paid, def map[string]bool, now time.Time, grace int) ledger {
	pays := s.st.Payments(cu.RouterID, cu.Secret, "")
	byPeriod := map[string][]store.Payment{}
	first, last := now.Format("2006-01"), now.Format("2006-01")
	for _, p := range pays {
		byPeriod[p.Period] = append(byPeriod[p.Period], p)
		if p.Period < first {
			first = p.Period
		}
		if p.Period > last {
			last = p.Period
		}
	}
	for p := range def {
		if p < first {
			first = p
		}
	}
	if cu.Start != "" {
		first = cu.Start
	}
	if min := addMonths(now.Format("2006-01"), -36); first < min {
		first = min
	}
	cur := now.Format("2006-01")
	L := ledger{Cust: cu, From: first}
	for p := last; p >= first; p = addMonths(p, -1) {
		pt, _ := time.ParseInLocation("2006-01", p, now.Location())
		due := dueDate(pt, cu.DueDay)
		row := ledgerRow{Period: p, Name: periodName(p), Fee: cu.Fee, Due: due.Format("02/01/2006")}
		for _, x := range byPeriod[p] {
			at := paidLocal(x.PaidAt)
			lp := ledgerPay{ID: x.ID, Amount: x.Amount, Note: x.Note, At: at.Format("02/01/2006 15:04")}
			if !at.IsZero() {
				if d := int(at.Sub(due.AddDate(0, 0, 1)).Hours()/24) + 1; at.After(due.AddDate(0, 0, 1)) && d > 0 {
					lp.Late = d
				}
			}
			row.Pays = append(row.Pays, lp)
			row.Paid += x.Amount
		}
		switch {
		case paid[p] && p > cur:
			row.Status = "di-muka"
		case paid[p] && len(row.Pays) > 0 && row.Pays[len(row.Pays)-1].Late > grace:
			row.Status = "lunas-telat"
			L.LateCount++
		case paid[p]:
			row.Status = "lunas"
		case p == cur && def[p]:
			row.Status = "ditunda"
		case p == cur:
			row.Status = "berjalan"
		case def[p]:
			row.Status = "ditunda"
			L.TotalArrears += cu.Fee
			L.ArrearsMonths = append(L.ArrearsMonths, p)
		default:
			row.Status = "belum"
			L.TotalArrears += cu.Fee
			L.ArrearsMonths = append(L.ArrearsMonths, p)
		}
		L.TotalPaid += row.Paid
		L.Rows = append(L.Rows, row)
	}
	sort.Strings(L.ArrearsMonths)
	return L
}

type debtRow struct {
	Name   string
	Months []string
	Amount float64
	Hot    bool
}

// billingLedger: pembukuan semua pelanggan — uang masuk per bulan (menurut tanggal bayar) dan daftar tunggakan.
func (s *Server) billingLedger(w http.ResponseWriter, r *http.Request, rt *store.Router, c ros.Client) {
	now := s.rnow(rt, c)
	month := r.URL.Query().Get("m")
	mt, err := time.ParseInLocation("2006-01", month, time.Local)
	if err != nil {
		mt = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
		month = mt.Format("2006-01")
	}
	pays := s.st.PaymentsReceived(rt.ID, mt, mt.AddDate(0, 1, 0))
	type payView struct {
		store.Payment
		At, PeriodName string
	}
	var list []payView
	var total float64
	bySecret := map[string]float64{}
	for _, p := range pays {
		list = append(list, payView{Payment: p, At: paidLocal(p.PaidAt).Format("02/01 15:04"), PeriodName: periodName(p.Period)})
		total += p.Amount
		bySecret[p.Secret] += p.Amount
	}
	cfg := s.st.BillingConfig(rt.ID)
	paid, def := s.st.PaidPeriods(rt.ID), s.st.Deferrals(rt.ID)
	var debts []debtRow
	var debtTotal float64
	for _, cu := range s.st.Customers(rt.ID) {
		if !cu.Active {
			continue
		}
		L := s.customerLedger(cu, paid[cu.Secret], def[cu.Secret], now, cfg.Grace)
		if len(L.ArrearsMonths) == 0 {
			continue
		}
		debts = append(debts, debtRow{Name: cu.Secret, Months: mapNames(L.ArrearsMonths), Amount: L.TotalArrears, Hot: cu.IsHotspot()})
		debtTotal += L.TotalArrears
	}
	sort.Slice(debts, func(i, j int) bool { return debts[i].Amount > debts[j].Amount })
	var months []string
	for i := 0; i < 12; i++ {
		months = append(months, now.AddDate(0, -i, 0).Format("2006-01"))
	}
	if r.URL.Query().Get("csv") == "1" {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="pembukuan-%s-%s.csv"`, rt.Session, month))
		var b strings.Builder
		b.WriteString("Tanggal bayar,Pelanggan,Periode,Jumlah,Catatan\n")
		for _, p := range list {
			fmt.Fprintf(&b, "%s,%s,%s,%.0f,%s\n", csvSafe(paidLocal(p.PaidAt).Format("2006-01-02 15:04")), csvSafe(p.Secret), p.Period, p.Amount, csvSafe(strings.ReplaceAll(p.Note, ",", " ")))
		}
		w.Write([]byte(b.String()))
		return
	}
	s.render(w, r, "ledger", &Page{Title: "Pembukuan Tagihan", Router: rt, Active: "ledger", Data: map[string]any{
		"Month": month, "MonthName": periodName(month), "Months": months, "Pays": list, "Total": total, "Count": len(bySecret),
		"Debts": debts, "DebtTotal": debtTotal,
	}})
}
