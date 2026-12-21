package store

import (
	"encoding/json"
	"fmt"
	"time"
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
CREATE TABLE IF NOT EXISTS wa_log (
  id INTEGER PRIMARY KEY, router_id INTEGER NOT NULL DEFAULT 0, secret TEXT NOT NULL DEFAULT '', period TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL, phone TEXT NOT NULL, status TEXT NOT NULL, error TEXT NOT NULL DEFAULT '', day TEXT NOT NULL,
  at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
CREATE INDEX IF NOT EXISTS idx_walog ON wa_log(router_id, secret, period, kind, day);
`

// BillingConfig pengaturan tagihan per router.
type BillingConfig struct {
	AutoIsolate   bool   `json:"auto_isolate"`
	Grace         int    `json:"grace"`          // hari toleransi setelah jatuh tempo
	Mode          string `json:"mode"`           // profile | disable
	IsolirProfile string `json:"isolir_profile"` // nama PPP profile isolir
	WATemplate    string `json:"wa_template"`

	// pengingat otomatis lewat WhatsApp Web
	RemindAuto      bool   `json:"remind_auto"`
	RemindBefore    int    `json:"remind_before"` // H-n sebelum jatuh tempo (0 = tidak)
	RemindOnDue     bool   `json:"remind_on_due"` // tepat di hari jatuh tempo
	RemindEvery     int    `json:"remind_every"`  // setelah lewat: tiap n hari (0 = tidak)
	RemindMax       int    `json:"remind_max"`    // batas pengingat setelah lewat per bulan
	RemindFrom      int    `json:"remind_from"`   // jam mulai kirim
	RemindTo        int    `json:"remind_to"`     // jam selesai kirim
	ReceiptAuto     bool   `json:"receipt_auto"`  // kirim tanda terima saat pembayaran dicatat
	ReceiptTemplate string `json:"receipt_template"`

	// penundaan pembayaran
	MaxDefer     int  `json:"max_defer"`     // maksimal bulan ditunda berturut-turut (bawaan 2)
	DeferIsolate bool `json:"defer_isolate"` // isolir bila tunggakan sudah MaxDefer bulan dan bulan berikutnya lewat toleransi
}

func (s *Store) BillingConfig(routerID int64) BillingConfig {
	c := BillingConfig{Grace: 3, Mode: "profile", IsolirProfile: "isolir",
		WATemplate:   "Yth. {nama}, tagihan internet bulan {bulan} sebesar {tagihan} jatuh tempo tanggal {jatuh_tempo}. Terima kasih.",
		RemindBefore: 3, RemindOnDue: true, RemindEvery: 3, RemindMax: 3, RemindFrom: 8, RemindTo: 20,
		MaxDefer: 2, DeferIsolate: true,
		ReceiptTemplate: "Terima kasih {nama}, pembayaran internet bulan {bulan} sebesar {jumlah} sudah kami terima."}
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
	Kind        string // "ppp" (PPPoE secret) | "hotspot" (akun voucher bulanan)
	Start       string // bulan mulai ditagih "2026-09"; kosong = sejak catatan pertama
}

// IsHotspot: pelanggan berupa akun user hotspot (voucher bulanan), bukan PPPoE.
func (c *Customer) IsHotspot() bool { return c.Kind == "hotspot" }

func (s *Store) Customers(routerID int64) map[string]*Customer {
	out := map[string]*Customer{}
	rows, err := s.db.Query(`SELECT secret,fee,due_day,phone,note,active,orig_profile,isolated,kind,start FROM billing_customers WHERE router_id=?`, routerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		c := &Customer{RouterID: routerID}
		rows.Scan(&c.Secret, &c.Fee, &c.DueDay, &c.Phone, &c.Note, &c.Active, &c.OrigProfile, &c.Isolated, &c.Kind, &c.Start)
		if c.Kind == "" {
			c.Kind = "ppp"
		}
		out[c.Secret] = c
	}
	return out
}

func (s *Store) SaveCustomer(c *Customer) error {
	if c.Kind == "" {
		c.Kind = "ppp"
	}
	_, err := s.db.Exec(`INSERT INTO billing_customers(router_id,secret,fee,due_day,phone,note,active,orig_profile,isolated,kind,start) VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(router_id,secret) DO UPDATE SET fee=excluded.fee,due_day=excluded.due_day,phone=excluded.phone,note=excluded.note,
		active=excluded.active,orig_profile=excluded.orig_profile,isolated=excluded.isolated,kind=excluded.kind,start=excluded.start`,
		c.RouterID, c.Secret, c.Fee, c.DueDay, c.Phone, c.Note, c.Active, c.OrigProfile, c.Isolated, c.Kind, c.Start)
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

// AddPayment mencatat pembayaran. PaidAt kosong = sekarang; bila diisi (UTC "2006-01-02 15:04:05")
// dipakai untuk mencatat pembayaran lama dengan tanggal aslinya.
func (s *Store) AddPayment(routerID int64, p Payment) error {
	if p.PaidAt != "" {
		_, err := s.db.Exec(`INSERT INTO billing_payments(router_id,secret,period,amount,note,paid_at) VALUES(?,?,?,?,?,?)`,
			routerID, p.Secret, p.Period, p.Amount, p.Note, p.PaidAt)
		return err
	}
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

// LastPayments: pembayaran terakhir (menurut tanggal bayar) per pelanggan.
func (s *Store) LastPayments(routerID int64) map[string]Payment {
	out := map[string]Payment{}
	rows, err := s.db.Query(`SELECT id,secret,period,amount,paid_at,note FROM billing_payments
		WHERE router_id=? ORDER BY paid_at ASC, period ASC, id ASC`, routerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var p Payment
		if rows.Scan(&p.ID, &p.Secret, &p.Period, &p.Amount, &p.PaidAt, &p.Note) == nil {
			out[p.Secret] = p // baris terakhir = paling baru
		}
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

// ---------- log WhatsApp ----------

type WALog struct {
	ID                                             int64
	RouterID                                       int64
	Secret, Period, Kind, Phone, Status, Error, At string
}

func (s *Store) AddWALog(l WALog, day string) {
	s.db.Exec(`INSERT INTO wa_log(router_id,secret,period,kind,phone,status,error,day) VALUES(?,?,?,?,?,?,?,?)`,
		l.RouterID, l.Secret, l.Period, l.Kind, l.Phone, l.Status, l.Error, day)
}

// WASentCount: jumlah pesan terkirim (status ok) untuk secret+period+kind; day != "" membatasi ke hari itu.
func (s *Store) WASentCount(routerID int64, secret, period, kind, day string) int {
	q := `SELECT COUNT(*) FROM wa_log WHERE router_id=? AND secret=? AND period=? AND kind=? AND status='ok'`
	args := []any{routerID, secret, period, kind}
	if day != "" {
		q += ` AND day=?`
		args = append(args, day)
	}
	var n int
	s.db.QueryRow(q, args...).Scan(&n)
	return n
}

func (s *Store) WALogs(routerID int64, limit int) []WALog {
	q := `SELECT id,router_id,secret,period,kind,phone,status,error,at FROM wa_log`
	args := []any{}
	if routerID > 0 {
		q += ` WHERE router_id=?`
		args = append(args, routerID)
	}
	rows, err := s.db.Query(q+` ORDER BY id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []WALog
	for rows.Next() {
		var l WALog
		rows.Scan(&l.ID, &l.RouterID, &l.Secret, &l.Period, &l.Kind, &l.Phone, &l.Status, &l.Error, &l.At)
		out = append(out, l)
	}
	return out
}

// ---------- penundaan pembayaran ----------
// Pelanggan boleh menunda tagihan satu bulan (dibayar bersama bulan berikutnya). Bulan yang ditunda
// tidak dianggap telat (tidak diingatkan/diisolir), lalu nominalnya ditambahkan ke tagihan bulan berikutnya.

const deferSchema = `
CREATE TABLE IF NOT EXISTS billing_deferrals (
  router_id INTEGER NOT NULL, secret TEXT NOT NULL, period TEXT NOT NULL, note TEXT NOT NULL DEFAULT '',
  created TEXT NOT NULL DEFAULT (datetime('now','localtime')),
  PRIMARY KEY(router_id, secret, period)
);`

func (s *Store) AddDeferral(routerID int64, secret, period, note string) error {
	_, err := s.db.Exec(`INSERT OR REPLACE INTO billing_deferrals(router_id,secret,period,note) VALUES(?,?,?,?)`, routerID, secret, period, note)
	return err
}

func (s *Store) DeleteDeferral(routerID int64, secret, period string) error {
	_, err := s.db.Exec(`DELETE FROM billing_deferrals WHERE router_id=? AND secret=? AND period=?`, routerID, secret, period)
	return err
}

// Deferrals: secret -> periode yang ditunda.
func (s *Store) Deferrals(routerID int64) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	rows, err := s.db.Query(`SELECT secret, period FROM billing_deferrals WHERE router_id=?`, routerID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sc, p string
		if rows.Scan(&sc, &p) == nil {
			if out[sc] == nil {
				out[sc] = map[string]bool{}
			}
			out[sc][p] = true
		}
	}
	return out
}

// PaymentsReceived: pembayaran yang DITERIMA (tanggal bayar) dalam rentang waktu lokal [from, to).
func (s *Store) PaymentsReceived(routerID int64, from, to time.Time) []Payment {
	rows, err := s.db.Query(`SELECT id,secret,period,amount,paid_at,note FROM billing_payments
		WHERE router_id=? AND paid_at>=? AND paid_at<? ORDER BY paid_at DESC, id DESC`,
		routerID, from.UTC().Format("2006-01-02 15:04:05"), to.UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Payment
	for rows.Next() {
		var p Payment
		if rows.Scan(&p.ID, &p.Secret, &p.Period, &p.Amount, &p.PaidAt, &p.Note) == nil {
			out = append(out, p)
		}
	}
	return out
}

// RenameCustomer: ikut ganti nama pelanggan (mis. username voucher diubah) beserta riwayat bayar & tundanya.
func (s *Store) RenameCustomer(routerID int64, from, to string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`UPDATE billing_customers SET secret=? WHERE router_id=? AND secret=?`,
		`UPDATE billing_payments SET secret=? WHERE router_id=? AND secret=?`,
		`UPDATE billing_deferrals SET secret=? WHERE router_id=? AND secret=?`,
		`UPDATE wa_log SET secret=? WHERE router_id=? AND secret=?`,
	} {
		if _, err := tx.Exec(q, to, routerID, from); err != nil {
			return err
		}
	}
	return tx.Commit()
}
