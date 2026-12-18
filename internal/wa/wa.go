// Package wa: WhatsApp Web tertanam (multi-device, scan QR) memakai whatsmeow.
// Sesi tersimpan di data/wa.db sehingga cukup scan QR sekali.
//
// Catatan: ini klien WhatsApp Web tidak resmi. Gunakan nomor khusus usaha, kirim seperlunya;
// pengiriman diberi jeda acak agar tidak terdeteksi sebagai spam.
package wa

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

type Status struct {
	State string // off | qr | connecting | connected | error
	QR    string // isi QR terbaru (saat State = qr)
	Phone string // nomor yang tertaut
	Name  string
	Error string
}

type Manager struct {
	mu        sync.Mutex
	container *sqlstore.Container
	client    *whatsmeow.Client
	st        Status
	cancelQR  context.CancelFunc

	sendMu   sync.Mutex
	lastSent time.Time
	MinGap   time.Duration // jeda minimum antar pesan
	MaxGap   time.Duration
	onWA     map[string]bool
}

func init() {
	store.SetOSInfo("Mikhmon-Go", [3]uint32{1, 0, 0})
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
}

func Open(dataDir string) (*Manager, error) {
	ctx := context.Background()
	dsn := "file:" + filepath.Join(dataDir, "wa.db") + "?_foreign_keys=on&_busy_timeout=5000"
	c, err := sqlstore.New(ctx, "sqlite3", dsn, waLog.Noop)
	if err != nil {
		return nil, fmt.Errorf("buka sesi WA: %w", err)
	}
	m := &Manager{container: c, st: Status{State: "off"}, MinGap: 6 * time.Second, MaxGap: 15 * time.Second, onWA: map[string]bool{}}
	dev, err := c.GetFirstDevice(ctx)
	if err != nil {
		return nil, err
	}
	m.newClient(dev)
	if dev.ID != nil { // sudah pernah tertaut: sambung otomatis
		m.set(func(s *Status) { s.State = "connecting" })
		go func() {
			if err := m.client.Connect(); err != nil {
				m.set(func(s *Status) { s.State, s.Error = "error", err.Error() })
			}
		}()
	}
	return m, nil
}

func (m *Manager) newClient(dev *store.Device) {
	cl := whatsmeow.NewClient(dev, waLog.Noop)
	cl.EnableAutoReconnect = true
	cl.AddEventHandler(m.onEvent)
	m.mu.Lock()
	m.client = cl
	m.mu.Unlock()
}

func (m *Manager) set(f func(*Status)) {
	m.mu.Lock()
	f(&m.st)
	m.mu.Unlock()
}

func (m *Manager) onEvent(evt any) {
	switch e := evt.(type) {
	case *events.Connected:
		m.mu.Lock()
		m.st.State, m.st.QR, m.st.Error = "connected", "", ""
		if id := m.client.Store.ID; id != nil {
			m.st.Phone = id.User
		}
		m.st.Name = m.client.Store.PushName
		m.mu.Unlock()
	case *events.PairSuccess:
		m.set(func(s *Status) { s.State, s.QR, s.Phone = "connecting", "", e.ID.User })
	case *events.LoggedOut:
		m.reset("Ditautkan keluar dari HP (perangkat tertaut dihapus).")
	case *events.StreamReplaced:
		m.set(func(s *Status) { s.State, s.Error = "error", "Sesi dipakai di tempat lain." })
	case *events.TemporaryBan:
		m.set(func(s *Status) { s.State, s.Error = "error", "Nomor diblokir sementara oleh WhatsApp: "+e.String() })
	case *events.ConnectFailure:
		m.set(func(s *Status) { s.State, s.Error = "error", fmt.Sprintf("Gagal terhubung: %v", e.Reason) })
	case *events.Disconnected:
		m.set(func(s *Status) {
			if s.State == "connected" {
				s.State = "connecting"
			}
		})
	}
}

// reset menghapus sesi lokal lalu menyiapkan perangkat baru (perlu scan ulang).
func (m *Manager) reset(reason string) {
	m.mu.Lock()
	cl := m.client
	m.mu.Unlock()
	cl.Disconnect()
	if cl.Store.ID != nil {
		cl.Store.Delete(context.Background())
	}
	m.newClient(m.container.NewDevice())
	m.set(func(s *Status) { *s = Status{State: "off", Error: reason} })
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st
}

// Login memulai proses tautan: QR diperbarui otomatis (lihat Status().QR) sampai dipindai atau habis waktu.
func (m *Manager) Login() error {
	m.mu.Lock()
	cl := m.client
	if m.st.State == "qr" || m.st.State == "connected" {
		m.mu.Unlock()
		return nil
	}
	if m.cancelQR != nil {
		m.cancelQR()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	m.cancelQR = cancel
	m.mu.Unlock()
	if cl.Store.ID != nil {
		if !cl.IsConnected() {
			return cl.Connect()
		}
		return nil
	}
	ch, err := cl.GetQRChannel(ctx)
	if err != nil {
		cancel()
		return err
	}
	if err := cl.Connect(); err != nil {
		cancel()
		return err
	}
	m.set(func(s *Status) { s.State, s.Error = "qr", "" })
	go func() {
		defer cancel()
		for item := range ch {
			switch item.Event {
			case "code":
				m.set(func(s *Status) { s.State, s.QR = "qr", item.Code })
			case "success":
				m.set(func(s *Status) { s.State, s.QR = "connecting", "" })
			case "timeout":
				cl.Disconnect()
				m.set(func(s *Status) { s.State, s.QR, s.Error = "off", "", "QR kedaluwarsa, klik Hubungkan lagi." })
			case "error":
				cl.Disconnect()
				m.set(func(s *Status) { s.State, s.QR, s.Error = "error", "", fmt.Sprint("Gagal menautkan: ", item.Error) })
			}
		}
	}()
	return nil
}

// PairCode: alternatif tanpa scan — masukkan kode 8 karakter di HP (Perangkat tertaut > Tautkan dengan nomor telepon).
func (m *Manager) PairCode(phone string) (string, error) {
	m.mu.Lock()
	cl := m.client
	m.mu.Unlock()
	if cl.Store.ID != nil {
		return "", errors.New("sudah tertaut")
	}
	if !cl.IsConnected() {
		if err := cl.Connect(); err != nil {
			return "", err
		}
	}
	code, err := cl.PairPhone(context.Background(), NormalizePhone(phone), true, whatsmeow.PairClientChrome, "Chrome (Linux)")
	if err == nil {
		m.set(func(s *Status) { s.State, s.Error = "qr", "" })
	}
	return code, err
}

func (m *Manager) Logout() error {
	m.mu.Lock()
	cl := m.client
	m.mu.Unlock()
	var err error
	if cl.Store.ID != nil && cl.IsConnected() {
		err = cl.Logout(context.Background())
	}
	m.reset("")
	return err
}

func (m *Manager) Connected() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st.State == "connected" && m.client.IsLoggedIn()
}

var reNonDigit = regexp.MustCompile(`\D`)

// NormalizePhone: "0812-345" / "+62 812" -> "62812345".
func NormalizePhone(p string) string {
	p = reNonDigit.ReplaceAllString(p, "")
	if strings.HasPrefix(p, "0") {
		p = "62" + p[1:]
	} else if strings.HasPrefix(p, "8") {
		p = "62" + p
	}
	return p
}

// Send mengirim pesan teks; antar pesan diberi jeda acak (MinGap–MaxGap) untuk mengurangi risiko diblokir.
func (m *Manager) Send(ctx context.Context, phone, text string) error {
	if !m.Connected() {
		return errors.New("WhatsApp belum terhubung")
	}
	num := NormalizePhone(phone)
	if len(num) < 9 {
		return fmt.Errorf("nomor %q tidak valid", phone)
	}
	m.sendMu.Lock()
	defer m.sendMu.Unlock()
	if gap := m.MinGap + time.Duration(rand.Int64N(int64(m.MaxGap-m.MinGap)+1)); !m.lastSent.IsZero() {
		if wait := time.Until(m.lastSent.Add(gap)); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	m.mu.Lock()
	cl := m.client
	known, checked := m.onWA[num]
	m.mu.Unlock()
	if !checked {
		res, err := cl.IsOnWhatsApp(ctx, []string{"+" + num})
		if err == nil && len(res) > 0 {
			known = res[0].IsIn
			m.mu.Lock()
			m.onWA[num] = known
			m.mu.Unlock()
		}
		if err == nil && !known {
			return fmt.Errorf("nomor %s tidak terdaftar di WhatsApp", num)
		}
	} else if !known {
		return fmt.Errorf("nomor %s tidak terdaftar di WhatsApp", num)
	}
	_, err := cl.SendMessage(ctx, types.NewJID(num, types.DefaultUserServer), &waE2E.Message{Conversation: proto.String(text)})
	m.lastSent = time.Now()
	return err
}
