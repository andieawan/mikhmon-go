package store

import (
	"encoding/json"
	"fmt"
)

const billingSchema = `
CREATE TABLE IF NOT EXISTS billing_customers (
  router_id INTEGER NOT NULL, secret TEXT NOT NULL, fee REAL NOT NULL DEFAULT 0, due_day INTEGER NOT NULL DEFAULT 10,
  phone TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '', active INTEGER NOT NULL DEFAULT 1,
  orig_profile TEXT NOT NULL DEFAULT '', isolated INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (router_id, secret));
CREATE TABLE IF NOT EXISTS billing_payments (
  id INTEGER PRIMARY KEY, router_id INTEGER NOT NULL, secret TEXT NOT NULL, period TEXT NOT NULL,
  amount REAL NOT NULL, paid_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, note TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS idx_pay ON billing_payments(router_id, period);
`

// BillingConfig pengaturan tagihan per router.
type BillingConfig struct {
	AutoIsolate   bool   `json:"auto_isolate"`
	Grace         int    `json:"grace"`          // hari toleransi setelah jatuh tempo
	Mode          string `json:"mode"`           // profile | disable
	IsolirProfile string `json:"isolir_profile"` // nama PPP profile isolir
	WATemplate    string `json:"wa_template"`
}

func (s *Store) BillingConfig(routerID int64) BillingConfig {
	c := BillingConfig{Grace: 3, Mode: "profile", IsolirProfile: "isolir",
		WATemplate: "Yth. {nama}, tagihan internet bulan {bulan} sebesar {tagihan} jatuh tempo tanggal {jatuh_tempo}. Terima kasih."}
	json.Unmarshal([]byte(s.Setting(fmt.Sprintf("billing:%d", routerID), "{}")), &c)
	return c
}

func (s *Store) SaveBillingConfig(routerID int64, c BillingConfig) error {
	b, _ := json.Marshal(c)
	return s.SetSetting(fmt.Sprintf("billing:%d", routerID), string(b))
}

type Customer struct {
	RouterID    int64
	Secret      string
	Fee         float64
	DueDay      int
	Phone, Note string
	Active      bool
	OrigProfile string
	Isolated    bool
}

func (s *Store) Customers(routerID int64) map[string]*Customer {
	out := map[string]*Customer{}
	rows, err := s.db.Query(`SELECT secret,fee,due_day,phone,note,active,orig_profile,isolated FROM billing_customers WHERE router_id=?`, routerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		c := &Customer{RouterID: routerID}
		rows.Scan(&c.Secret, &c.Fee, &c.DueDay, &c.Phone, &c.Note, &c.Active, &c.OrigProfile, &c.Isolated)
		out[c.Secret] = c
	}
	return out
}

func (s *Store) SaveCustomer(c *Customer) error {
	_, err := s.db.Exec(`INSERT INTO billing_customers(router_id,secret,fee,due_day,phone,note,active,orig_profile,isolated) VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(router_id,secret) DO UPDATE SET fee=excluded.fee,due_day=excluded.due_day,phone=excluded.phone,note=excluded.note,
		active=excluded.active,orig_profile=excluded.orig_profile,isolated=excluded.isolated`,
		c.RouterID, c.Secret, c.Fee, c.DueDay, c.Phone, c.Note, c.Active, c.OrigProfile, c.Isolated)
	return err
}

func (s *Store) DeleteCustomer(routerID int64, secret string) error {
	_, err := s.db.Exec(`DELETE FROM billing_customers WHERE router_id=? AND secret=?`, routerID, secret)
	return err
}

type Payment struct {
	ID             int64
	Secret, Period string
	Amount         float64
	PaidAt, Note   string
}

func (s *Store) AddPayment(routerID int64, p Payment) error {
	_, err := s.db.Exec(`INSERT INTO billing_payments(router_id,secret,period,amount,note) VALUES(?,?,?,?,?)`,
		routerID, p.Secret, p.Period, p.Amount, p.Note)
	return err
}

func (s *Store) DeletePayment(routerID, id int64) error {
	_, err := s.db.Exec(`DELETE FROM billing_payments WHERE router_id=? AND id=?`, routerID, id)
	return err
}

// Payments: filter opsional secret dan/atau period ("" = semua). Terbaru dulu.
func (s *Store) Payments(routerID int64, secret, period string) []Payment {
	q := `SELECT id,secret,period,amount,paid_at,note FROM billing_payments WHERE router_id=?`
	args := []any{routerID}
	if secret != "" {
		q += ` AND secret=?`
		args = append(args, secret)
	}
	if period != "" {
		q += ` AND period=?`
		args = append(args, period)
	}
	rows, err := s.db.Query(q+` ORDER BY paid_at DESC, id DESC LIMIT 1000`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Payment
	for rows.Next() {
		var p Payment
		rows.Scan(&p.ID, &p.Secret, &p.Period, &p.Amount, &p.PaidAt, &p.Note)
		out = append(out, p)
	}
	return out
}

// PaidPeriods: secret -> set period yang sudah dibayar.
func (s *Store) PaidPeriods(routerID int64) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	rows, err := s.db.Query(`SELECT DISTINCT secret,period FROM billing_payments WHERE router_id=?`, routerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sec, per string
		rows.Scan(&sec, &per)
		if out[sec] == nil {
			out[sec] = map[string]bool{}
		}
		out[sec][per] = true
	}
	return out
}

// MonthlyBillingIncome: period -> total pembayaran.
func (s *Store) MonthlyBillingIncome(routerID int64) map[string]float64 {
	out := map[string]float64{}
	rows, err := s.db.Query(`SELECT period,SUM(amount) FROM billing_payments WHERE router_id=? GROUP BY period`, routerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		var v float64
		rows.Scan(&p, &v)
		out[p] = v
	}
	return out
}
