package store

import (
	"encoding/json"
	"fmt"
)

// AlertConfig: notifikasi WhatsApp ke admin/teknisi saat ada gangguan pada satu router.
type AlertConfig struct {
	Enabled bool   `json:"enabled"`
	Phones  string `json:"phones"` // nomor admin/teknisi, pisahkan koma atau baris baru

	RouterDown bool `json:"router_down"` // router tidak bisa dihubungi
	DownAfter  int  `json:"down_after"`  // menit sebelum dianggap mati
	Reboot     bool `json:"reboot"`      // router baru restart

	PPPoE      bool `json:"pppoe"`       // pelanggan PPPoE putus / tersambung lagi
	PPPoEAfter int  `json:"pppoe_after"` // menit putus sebelum dilaporkan
	OnlyCust   bool `json:"only_cust"`   // hanya pelanggan yang terdaftar di Tagihan
	MassCount  int  `json:"mass_count"`  // >= sekian putus bersamaan = gangguan massal

	NotifyCust  bool   `json:"notify_cust"` // kabari pelanggan terdampak saat gangguan massal & pulih
	CustDownMsg string `json:"cust_down_msg"`
	CustUpMsg   string `json:"cust_up_msg"`

	Ifaces string `json:"ifaces"` // interface yang dipantau (mis. ether1), pisahkan koma

	Resource bool `json:"resource"` // CPU tinggi / RAM menipis
	CPUMax   int  `json:"cpu_max"`
	MemMin   int  `json:"mem_min"` // % RAM bebas minimum

	Daily     bool `json:"daily"` // ringkasan harian
	DailyHour int  `json:"daily_hour"`

	QuietFrom int `json:"quiet_from"` // jam tenang: hanya pesan penting (router mati/hidup, gangguan massal)
	QuietTo   int `json:"quiet_to"`
}

func (s *Store) AlertConfig(routerID int64) AlertConfig {
	c := AlertConfig{RouterDown: true, DownAfter: 3, Reboot: true, PPPoE: true, PPPoEAfter: 5, OnlyCust: true, MassCount: 3,
		CustDownMsg: "Yth. {nama}, saat ini sedang terjadi gangguan jaringan internet di area Anda. Teknisi kami sedang menanganinya. Mohon maaf atas ketidaknyamanannya.",
		CustUpMsg:   "Yth. {nama}, gangguan jaringan sudah teratasi dan internet Anda kembali normal. Terima kasih atas kesabarannya.",
		Resource:    true, CPUMax: 90, MemMin: 10, Daily: true, DailyHour: 7, QuietFrom: 22, QuietTo: 6}
	json.Unmarshal([]byte(s.Setting(fmt.Sprintf("alert:%d", routerID), "{}")), &c)
	return c
}

func (s *Store) SaveAlertConfig(routerID int64, c AlertConfig) error {
	b, _ := json.Marshal(c)
	return s.SetSetting(fmt.Sprintf("alert:%d", routerID), string(b))
}

// BotConfig: balasan otomatis WhatsApp (kirim perintah ke nomor WA aplikasi, router menjawab).
type BotConfig struct {
	Enabled   bool   `json:"enabled"`
	Admins    string `json:"admins"`    // nomor yang boleh memakai perintah admin
	Customers bool   `json:"customers"` // pelanggan (nomor di Tagihan) boleh cek tagihan/status sendiri
	Reboot    bool   `json:"reboot"`    // izinkan perintah reboot via WA
}

func (s *Store) BotConfig() BotConfig {
	c := BotConfig{Customers: true}
	json.Unmarshal([]byte(s.Setting("bot", "{}")), &c)
	return c
}

func (s *Store) SaveBotConfig(c BotConfig) error {
	b, _ := json.Marshal(c)
	return s.SetSetting("bot", string(b))
}
