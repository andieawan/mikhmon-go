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

	// OnMessage dipanggil untuk setiap pesan teks pribadi yang masuk (bukan grup, bukan dari diri sendiri).
	// from = nomor pengirim (62xxx); balasan non-kosong dikirim ke chat yang sama.
	OnMessage func(from, text string) string
	rate      map[string][]time.Time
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
	case *events.Message:
		go m.handleMessage(e)
	case *events.Disconnected:
		m.set(func(s *Status) {
			if s.State == "connected" {
				s.State = "connecting"
			}
		})
	}
}

// SetHandler memasang pengolah pesan masuk (bot perintah).
func (m *Manager) SetHandler(f func(from, text string) string) {
	m.mu.Lock()
	m.OnMessage = f
	m.mu.Unlock()
}

func msgText(e *events.Message) string {
	msg := e.Message
	if msg == nil {
		return ""
	}
	if t := msg.GetConversation(); t != "" {
		return t
	}
	return msg.GetExtendedTextMessage().GetText()
}

// senderPhone: nomor telepon pengirim; WhatsApp kini sering memakai alamat LID (bukan nomor).
func (m *Manager) senderPhone(e *events.Message) string {
	snd := e.Info.Sender
	if snd.Server == types.DefaultUserServer {
		return snd.User
	}
	if alt := e.Info.SenderAlt; !alt.IsEmpty() && alt.Server == types.DefaultUserServer {
		return alt.User
	}
	if snd.Server == types.HiddenUserServer {
		m.mu.Lock()
		cl := m.client
		m.mu.Unlock()
		if pn, err := cl.Store.LIDs.GetPNForLID(context.Background(), snd.ToNonAD()); err == nil && !pn.IsEmpty() {
			return pn.User
		}
	}
	if ch := e.Info.Chat; ch.Server == types.DefaultUserServer { // chat pribadi: JID chat = nomor pengirim
		return ch.User
	}
	return ""
}

// allow: maksimal 8 pesan per menit per pengirim (cegah banjir/loop dengan bot lain).
func (m *Manager) allow(from string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rate == nil {
		m.rate = map[string][]time.Time{}
	}
	var keep []time.Time
	for _, t := range m.rate[from] {
		if time.Since(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	if len(keep) >= 8 {
		m.rate[from] = keep
		return false
	}
	m.rate[from] = append(keep, time.Now())
	return true
}

func (m *Manager) handleMessage(e *events.Message) {
	m.mu.Lock()
	handler := m.OnMessage
	m.mu.Unlock()
	if handler == nil || e.Info.IsFromMe || e.Info.IsGroup || e.Info.Chat.Server == types.BroadcastServer ||
		time.Since(e.Info.Timestamp) > 3*time.Minute { // abaikan pesan lama yang tersinkron saat baru tersambung
		return
	}
	text := strings.TrimSpace(msgText(e))
	from := m.senderPhone(e)
	if from == "" { // nomor tersembunyi (LID) yang belum bisa dipetakan: tetap diteruskan supaya tercatat
		from = "lid:" + e.Info.Sender.User
	}
	if text == "" || !m.allow(from) {
		return
	}
	reply := handler(from, text)
	if reply == "" {
		return
	}
	m.mu.Lock()
	cl := m.client
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cl.MarkRead(ctx, []types.MessageID{e.Info.ID}, time.Now(), e.Info.Chat, e.Info.Sender)
	cl.SendChatPresence(ctx, e.Info.Chat, types.ChatPresenceComposing, types.ChatPresenceMediaText)
	time.Sleep(time.Duration(800+rand.IntN(1500)) * time.Millisecond) // terlihat seperti mengetik
	cl.SendChatPresence(ctx, e.Info.Chat, types.ChatPresencePaused, types.ChatPresenceMediaText)
	cl.SendMessage(ctx, e.Info.Chat, &waE2E.Message{Conversation: proto.String(reply)})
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
