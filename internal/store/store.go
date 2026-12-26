// Package store menyimpan konfigurasi aplikasi (admin, router, setting) di SQLite.
// Data hotspot/PPP/laporan TIDAK disimpan di sini — tetap di router (format Mikhmon).
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	_ "github.com/mattn/go-sqlite3"
)

type Store struct {
	dir string
	db  *sql.DB
	key []byte // kunci AES-256 untuk password router
}

type Router struct {
	ID          int64
	Session     string // nama session (seperti Mikhmon)
	Host        string
	Port        int
	ConnType    string // api | api-ssl | rest
	Username    string
	Password    string // plaintext di memori, terenkripsi di DB
	HotspotName string
	DNSName     string
	Currency    string
	Reload      int // detik
	Iface       string
	IdleTimeout int // menit, 0 = nonaktif
	LiveReport  bool
	InsecureTLS bool
	WGIP        string // alamat router di terowongan WireGuard Go-Router; kosong = koneksi langsung
	WGKey       string // private key WireGuard sisi router (plaintext di memori, terenkripsi di DB)
}

// ViaWG: router diakses lewat terowongan WireGuard bawaan aplikasi.
// HotspotNameOr: nama hotspot untuk pesan ke pelanggan, atau nama sesi bila kosong.
func (r *Router) HotspotNameOr() string {
	if r.HotspotName != "" {
		return r.HotspotName
	}
	return r.Session
}

func (r *Router) ViaWG() bool { return r.WGIP != "" }

const schema = `
CREATE TABLE IF NOT EXISTS admins (
  id INTEGER PRIMARY KEY, username TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS routers (
  id INTEGER PRIMARY KEY, session TEXT UNIQUE NOT NULL, host TEXT NOT NULL, port INTEGER NOT NULL,
  conn_type TEXT NOT NULL DEFAULT 'api', username TEXT NOT NULL, password_enc TEXT NOT NULL,
  hotspot_name TEXT NOT NULL DEFAULT '', dns_name TEXT NOT NULL DEFAULT '', currency TEXT NOT NULL DEFAULT 'Rp',
  reload INTEGER NOT NULL DEFAULT 10, iface TEXT NOT NULL DEFAULT 'ether1', idle_timeout INTEGER NOT NULL DEFAULT 10,
  live_report INTEGER NOT NULL DEFAULT 0, insecure_tls INTEGER NOT NULL DEFAULT 1);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS quickprints (id INTEGER PRIMARY KEY, router_id INTEGER NOT NULL, name TEXT NOT NULL, data TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS templates (name TEXT PRIMARY KEY, source TEXT NOT NULL, updated TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP);
`

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite3", filepath.Join(dataDir, "mikhmon.db")+"?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=on")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema + billingSchema + archiveSchema + deferSchema + incidentSchema + usageSchema + appSchema + vaultSchema); err != nil {
		return nil, fmt.Errorf("migrasi: %w", err)
	}
	for _, q := range []string{ // kolom tambahan versi baru (abaikan jika sudah ada)
		`ALTER TABLE routers ADD COLUMN wg_ip TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routers ADD COLUMN wg_key_enc TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE billing_customers ADD COLUMN kind TEXT NOT NULL DEFAULT 'ppp'`,
		`ALTER TABLE billing_customers ADD COLUMN start TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.Exec(q); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return nil, fmt.Errorf("migrasi: %w", err)
		}
	}
	key, err := loadKey(filepath.Join(dataDir, "secret.key"))
	if err != nil {
		return nil, err
	}
	return &Store{dir: dataDir, db: db, key: key}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func loadKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		k, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(k) != 32 {
			return nil, errors.New("secret.key rusak")
		}
		return k, nil
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	return k, os.WriteFile(path, []byte(hex.EncodeToString(k)), 0o600)
}

// SessionSecret dipakai untuk HMAC cookie; diturunkan dari secret.key.
func (s *Store) SessionSecret() []byte {
	h := sha256.Sum256(append([]byte("session:"), s.key...))
	return h[:]
}

func (s *Store) encrypt(plain string) (string, error) {
	blk, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (s *Store) decrypt(enc string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	blk, _ := aes.NewCipher(s.key)
	gcm, _ := cipher.NewGCM(blk)
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext pendek")
	}
	p, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	return string(p), err
}

// ---------- admin ----------

const pbkdfIter = 310000

func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	k, err := pbkdf2.Key(sha256.New, pw, salt, pbkdfIter, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdfIter, hex.EncodeToString(salt), hex.EncodeToString(k)), nil
}

func checkPassword(hash, pw string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 {
		return false
	}
	var iter int
	fmt.Sscan(parts[1], &iter)
	salt, err1 := hex.DecodeString(parts[2])
	want, err2 := hex.DecodeString(parts[3])
	if err1 != nil || err2 != nil || iter < 1 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

func (s *Store) HasAdmin() bool {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM admins`).Scan(&n)
	return n > 0
}

func (s *Store) CreateAdmin(user, pw string) error {
	h, err := hashPassword(pw)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO admins(username,password_hash) VALUES(?,?)`, user, h)
	return err
}

func (s *Store) SetAdminPassword(id int64, pw string) error {
	h, err := hashPassword(pw)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE admins SET password_hash=? WHERE id=?`, h, id)
	return err
}

func (s *Store) CheckAdmin(user, pw string) (int64, bool) {
	var id int64
	var h string
	if err := s.db.QueryRow(`SELECT id,password_hash FROM admins WHERE username=?`, user).Scan(&id, &h); err != nil {
		checkPassword("pbkdf2-sha256$1$00$00", pw) // samakan waktu respons
		return 0, false
	}
	return id, checkPassword(h, pw)
}

func (s *Store) AdminName(id int64) string {
	var n string
	s.db.QueryRow(`SELECT username FROM admins WHERE id=?`, id).Scan(&n)
	return n
}

// ---------- router ----------

const routerCols = `id,session,host,port,conn_type,username,password_enc,hotspot_name,dns_name,currency,reload,iface,idle_timeout,live_report,insecure_tls,wg_ip,wg_key_enc`

func (s *Store) scanRouter(sc interface{ Scan(...any) error }) (*Router, error) {
	r := &Router{}
	var enc, wgEnc string
	if err := sc.Scan(&r.ID, &r.Session, &r.Host, &r.Port, &r.ConnType, &r.Username, &enc, &r.HotspotName,
		&r.DNSName, &r.Currency, &r.Reload, &r.Iface, &r.IdleTimeout, &r.LiveReport, &r.InsecureTLS, &r.WGIP, &wgEnc); err != nil {
		return nil, err
	}
	if wgEnc != "" {
		k, err := s.decrypt(wgEnc)
		if err != nil {
			return nil, fmt.Errorf("dekripsi key WireGuard router %s: %w", r.Session, err)
		}
		r.WGKey = k
	}
	pw, err := s.decrypt(enc)
	if err != nil {
		return nil, fmt.Errorf("dekripsi password router %s: %w", r.Session, err)
	}
	r.Password = pw
	return r, nil
}

func (s *Store) Routers() ([]*Router, error) {
	rows, err := s.db.Query(`SELECT ` + routerCols + ` FROM routers ORDER BY session`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Router
	for rows.Next() {
		r, err := s.scanRouter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) Router(id int64) (*Router, error) {
	return s.scanRouter(s.db.QueryRow(`SELECT `+routerCols+` FROM routers WHERE id=?`, id))
}

func (s *Store) SaveRouter(r *Router) error {
	enc, err := s.encrypt(r.Password)
	if err != nil {
		return err
	}
	wgEnc := ""
	if r.WGKey != "" {
		if wgEnc, err = s.encrypt(r.WGKey); err != nil {
			return err
		}
	}
	args := []any{r.Session, r.Host, r.Port, r.ConnType, r.Username, enc, r.HotspotName, r.DNSName, r.Currency,
		r.Reload, r.Iface, r.IdleTimeout, r.LiveReport, r.InsecureTLS, r.WGIP, wgEnc}
	if r.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO routers(session,host,port,conn_type,username,password_enc,hotspot_name,dns_name,currency,reload,iface,idle_timeout,live_report,insecure_tls,wg_ip,wg_key_enc)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, args...)
		if err != nil {
			return err
		}
		r.ID, _ = res.LastInsertId()
		return nil
	}
	_, err = s.db.Exec(`UPDATE routers SET session=?,host=?,port=?,conn_type=?,username=?,password_enc=?,hotspot_name=?,dns_name=?,currency=?,reload=?,iface=?,idle_timeout=?,live_report=?,insecure_tls=?,wg_ip=?,wg_key_enc=? WHERE id=?`,
		append(args, r.ID)...)
	return err
}

func (s *Store) DeleteRouter(id int64) error {
	_, err := s.db.Exec(`DELETE FROM routers WHERE id=?`, id)
	s.db.Exec(`DELETE FROM quickprints WHERE router_id=?`, id)
	s.db.Exec(`DELETE FROM billing_customers WHERE router_id=?`, id)
	return err
}

// ---------- WireGuard server ----------

// WGSettings: konfigurasi server WireGuard bawaan Go-Router.
type WGSettings struct {
	PrivateKey string // base64; dibuat otomatis
	Port       int    // port UDP yang didengarkan aplikasi
	Subnet     string // mis. 10.66.0.0/24; alamat pertama = server
	Endpoint   string // alamat publik/DDNS yang dipakai router untuk menghubungi aplikasi
}

func (s *Store) WGSettings() WGSettings {
	w := WGSettings{Subnet: s.Setting("wg_subnet", "10.66.0.0/24"), Endpoint: s.Setting("wg_endpoint", "")}
	w.Port, _ = strconv.Atoi(s.Setting("wg_port", "51820"))
	if enc := s.Setting("wg_private_enc", ""); enc != "" {
		w.PrivateKey, _ = s.decrypt(enc)
	}
	return w
}

func (s *Store) SaveWGSettings(w WGSettings) error {
	enc, err := s.encrypt(w.PrivateKey)
	if err != nil {
		return err
	}
	for k, v := range map[string]string{"wg_private_enc": enc, "wg_port": strconv.Itoa(w.Port), "wg_subnet": w.Subnet, "wg_endpoint": w.Endpoint} {
		if err := s.SetSetting(k, v); err != nil {
			return err
		}
	}
	return nil
}

// ---------- settings ----------

func (s *Store) Setting(key, def string) string {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return def
	}
	return v
}

// DeleteSettingsPrefix menghapus semua pengaturan yang kuncinya diawali prefix.
func (s *Store) DeleteSettingsPrefix(prefix string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE substr(key,1,?)=?`, len(prefix), prefix)
	return err
}

func (s *Store) SetSetting(key, val string) error {
	_, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, val)
	return err
}

// ResetPassword "user:pass" — untuk lupa password (dijalankan dari terminal server).
// Jika user belum ada, akan dibuat.
func (s *Store) ResetPassword(spec string) error {
	user, pw, ok := strings.Cut(spec, ":")
	if !ok || user == "" || len(pw) < 8 {
		return errors.New("format: username:password (password min. 8 karakter)")
	}
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM admins WHERE username=?`, user).Scan(&id); err != nil {
		return s.CreateAdmin(user, pw)
	}
	return s.SetAdminPassword(id, pw)
}

// DataDir folder data (untuk file logo dsb).
func (s *Store) DataDir() string { return s.dir }

// ---------- template voucher ----------

func (s *Store) TemplateNames() []string {
	return s.strList(`SELECT name FROM templates ORDER BY name`)
}

func (s *Store) Template(name string) (string, bool) {
	var src string
	if err := s.db.QueryRow(`SELECT source FROM templates WHERE name=?`, name).Scan(&src); err != nil {
		return "", false
	}
	return src, true
}

func (s *Store) SaveTemplate(name, src string) error {
	_, err := s.db.Exec(`INSERT INTO templates(name,source,updated) VALUES(?,?,CURRENT_TIMESTAMP)
		ON CONFLICT(name) DO UPDATE SET source=excluded.source, updated=CURRENT_TIMESTAMP`, name, src)
	return err
}

func (s *Store) DeleteTemplate(name string) error {
	_, err := s.db.Exec(`DELETE FROM templates WHERE name=?`, name)
	return err
}

// SeedTemplate menambah template bawaan bila belum ada, dan memperbaruinya ke versi baru
// selama isinya masih sama persis dengan versi bawaan sebelumnya (hasil edit pengguna tidak ditimpa).
// oldHashes: sha256 versi bawaan lama yang dipasang sebelum pencatatan hash ada.
func (s *Store) SeedTemplate(name, src string, oldHashes ...string) {
	sum := func(x string) string { h := sha256.Sum256([]byte(x)); return hex.EncodeToString(h[:]) }
	cur, ok := s.Template(name)
	switch {
	case !ok:
	case cur == src:
		s.SetSetting("tplseed:"+name, sum(src))
		return
	case s.Setting("tplseed:"+name, "") == sum(cur) || slices.Contains(oldHashes, sum(cur)):
	default:
		return // sudah diedit pengguna
	}
	if s.SaveTemplate(name, src) == nil {
		s.SetSetting("tplseed:"+name, sum(src))
	}
}

// ---------- quick print ----------

type QuickPrint struct {
	ID       int64  `json:"-"`
	RouterID int64  `json:"-"`
	Name     string `json:"-"`
	Qty      int    `json:"qty"`
	Server   string `json:"server"`
	Profile  string `json:"profile"`
	Mode     string `json:"mode"` // vc | up
	Length   int    `json:"length"`
	Charset  string `json:"charset"`
	Prefix   string `json:"prefix"`
	TimeLim  string `json:"timelimit"`
	DataLim  string `json:"datalimit"`
	Unit     string `json:"unit"`
	Comment  string `json:"comment"`
	Engine   string `json:"engine"`
	Template string `json:"tpl"`
	QR       bool   `json:"qr"`
}

func (s *Store) QuickPrints(routerID int64) []QuickPrint {
	rows, err := s.db.Query(`SELECT id,name,data FROM quickprints WHERE router_id=? ORDER BY name`, routerID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []QuickPrint
	for rows.Next() {
		var q QuickPrint
		var data string
		rows.Scan(&q.ID, &q.Name, &data)
		json.Unmarshal([]byte(data), &q)
		q.RouterID = routerID
		out = append(out, q)
	}
	return out
}

func (s *Store) QuickPrintByID(routerID, id int64) (QuickPrint, bool) {
	for _, q := range s.QuickPrints(routerID) {
		if q.ID == id {
			return q, true
		}
	}
	return QuickPrint{}, false
}

func (s *Store) SaveQuickPrint(q *QuickPrint) error {
	b, _ := json.Marshal(q)
	if q.ID == 0 {
		res, err := s.db.Exec(`INSERT INTO quickprints(router_id,name,data) VALUES(?,?,?)`, q.RouterID, q.Name, string(b))
		if err == nil {
			q.ID, _ = res.LastInsertId()
		}
		return err
	}
	_, err := s.db.Exec(`UPDATE quickprints SET name=?,data=? WHERE id=? AND router_id=?`, q.Name, string(b), q.ID, q.RouterID)
	return err
}

func (s *Store) DeleteQuickPrint(routerID, id int64) error {
	_, err := s.db.Exec(`DELETE FROM quickprints WHERE id=? AND router_id=?`, id, routerID)
	return err
}

// strList menjalankan query satu kolom teks dan mengembalikan hasilnya (nil bila gagal).
func (s *Store) strList(q string, args ...any) []string {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if rows.Scan(&v) == nil {
			out = append(out, v)
		}
	}
	return out
}

// sumBy menjalankan query dua kolom (kunci teks, angka) menjadi map.
func (s *Store) sumBy(q string, args ...any) map[string]float64 {
	out := map[string]float64{}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var v float64
		if rows.Scan(&k, &v) == nil {
			out[k] = v
		}
	}
	return out
}
