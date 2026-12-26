package ros

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Script RouterOS di file ini menjaga FORMAT DATA Mikhmon v3 (comment user,
// header on-login, nama script laporan) tetapi aman untuk RouterOS v7.10+
// yang memakai format tanggal "2026-12-18" (v6/v7 awal: "dec/18/2026").
//
// Konvensi data yang dipertahankan:
//   - header on-login : :put (",<mode>,<harga>,<validity>,<harga jual>,,<lock>,")
//   - comment user    : "vc-123-12.18.26-ket" (belum login) -> "dec/19/2026 15:20:44" (expired)
//   - laporan         : /system script name="<tgl>-|-<jam>-|-<user>-|-<harga>-|-<ip>-|-<mac>-|-<validity>-|-<profile>-|-<comment>"
//                       owner="dec2026" source="<tgl>" comment="mikhmon"

// ProfileMeta = metadata Mikhmon yang tersimpan di header on-login profile.
type ProfileMeta struct {
	ExpMode   string // "", rem, ntf, remc, ntfc, 0(noexp)
	Price     string
	Validity  string
	SellPrice string
	Lock      string // Enable | Disable
}

func ParseOnLogin(s string) ProfileMeta {
	i := strings.Index(s, `:put (",`)
	if i < 0 {
		return ProfileMeta{}
	}
	rest := s[i+len(`:put ("`):]
	if j := strings.Index(rest, `")`); j >= 0 {
		rest = rest[:j]
	}
	p := strings.Split(rest, ",")
	get := func(n int) string {
		if n < len(p) {
			return strings.TrimSpace(p[n])
		}
		return ""
	}
	m := ProfileMeta{ExpMode: get(1), Price: get(2), Validity: get(3), SellPrice: get(4), Lock: get(6)}
	if get(5) == "noexp" {
		m.ExpMode = "0"
	}
	return m
}

// rosSafe membuang karakter yang bisa merusak string script RouterOS.
func rosSafe(s string) string {
	r := strings.NewReplacer(`"`, "", `\`, "", `$`, "", ";", "", "{", "", "}", "", "[", "", "]", "", "\n", " ", "\r", "")
	return strings.TrimSpace(r.Replace(s))
}

// fragmen: ubah tanggal ISO (v7.10+) ke format klasik "mmm/dd/yyyy". Variabel input/output: $d
const isoToClassic = `:local mons ("jan","feb","mar","apr","may","jun","jul","aug","sep","oct","nov","dec"); ` +
	`:if ([:pick $d 4 5] = "-") do={ :local mm [:pick $d 5 7]; :if ([:pick $mm 0 1] = "0") do={ :set mm [:pick $mm 1 2] }; ` +
	`:set d ([:pick $mons ([:tonum $mm] - 1)] . "/" . [:pick $d 8 10] . "/" . [:pick $d 0 4]) }; `

// OnLogin membuat script on-login profile yang kompatibel Mikhmon & ROS v6/v7.
func OnLogin(profile string, m ProfileMeta) string {
	price, sprice, validity := rosSafe(m.Price), rosSafe(m.SellPrice), rosSafe(m.Validity)
	switch m.ExpMode { // nilai bisa berasal dari script lama di router: hanya mode yang dikenal
	case "rem", "ntf", "remc", "ntfc", "0", "":
	default:
		m.ExpMode = "0"
	}
	lockFlag := "Disable"
	lock := ""
	if m.Lock == "Enable" {
		lockFlag = "Enable"
		lock = `; [:local mac $"mac-address"; /ip hotspot user set mac-address=$mac [find where name=$user]]`
	}
	if m.ExpMode == "0" || m.ExpMode == "" {
		if price == "" && lock == "" {
			return ""
		}
		return fmt.Sprintf(`:put (",,%s,,,noexp,%s,")%s`, price, lockFlag, lock)
	}
	if validity == "" {
		validity = "1d"
	}
	record := ""
	if m.ExpMode == "remc" || m.ExpMode == "ntfc" {
		record = fmt.Sprintf(`; :local mac $"mac-address"; :local t [/system clock get time]; `+
			`/system script add name="$d-|-$t-|-$user-|-%s-|-$address-|-$mac-|-%s-|-%s-|-$comment" owner=([:pick $d 0 3] . [:pick $d 7 11]) source=$d comment="mikhmon"`,
			price, validity, rosSafe(profile))
	}
	return fmt.Sprintf(`:put (",%s,%s,%s,%s,,%s,"); {:local comment [/ip hotspot user get [/ip hotspot user find where name="$user"] comment]; `+
		`:local ucode [:pick $comment 0 2]; :if ($ucode = "vc" or $ucode = "up" or $comment = "") do={ `+
		`:local d [/system clock get date]; :local sd $d; `+isoToClassic+
		`/system scheduler add name="$user" disabled=no start-date=$sd start-time=[/system clock get time] interval="%s"; :delay 2s; `+
		`:local exp [:tostr [/system scheduler get [/system scheduler find where name="$user"] next-run]]; :local n [:len $exp]; :local out ""; `+
		`:if ([:pick $exp 4 5] = "-") do={ :local mm [:pick $exp 5 7]; :if ([:pick $mm 0 1] = "0") do={ :set mm [:pick $mm 1 2] }; `+
		`:set out ([:pick $mons ([:tonum $mm] - 1)] . "/" . [:pick $exp 8 10] . "/" . [:pick $exp 0 4] . " " . [:pick $exp 11 19]) }; `+
		`:if ($out = "" and $n = 14 and [:pick $exp 2 3] = "-") do={ :local mm [:pick $exp 0 2]; :if ([:pick $mm 0 1] = "0") do={ :set mm [:pick $mm 1 2] }; `+
		`:set out ([:pick $mons ([:tonum $mm] - 1)] . "/" . [:pick $exp 3 5] . "/" . [:pick $d 7 11] . " " . [:pick $exp 6 14]) }; `+
		`:if ($out = "" and $n = 8) do={ :set out ("$d $exp") }; `+
		`:if ($out = "" and $n = 15) do={ :set out ([:pick $exp 0 6] . "/" . [:pick $d 7 11] . " " . [:pick $exp 7 15]) }; `+
		`:if ($out = "" and $n >= 20) do={ :set out [:pick $exp 0 20] }; `+
		`:if ($out != "") do={ /ip hotspot user set comment=$out [find where name="$user"] }; `+
		`/system scheduler remove [find where name="$user"]%s%s}}`,
		m.ExpMode, price, validity, sprice, lockFlag, validity, record, lock)
}

// ExpiryScheduler: on-event scheduler per profile (nama = nama profile, seperti Mikhmon)
// untuk menghapus / menonaktifkan user yang sudah kedaluwarsa.
func ExpiryScheduler(profile, mode string) string {
	action := "remove"
	if mode == "ntf" || mode == "ntfc" {
		action = "set limit-uptime=1s"
	}
	return `:local toc do={ ` + isoToClassic + `:return $d }; ` +
		`:local dint do={ :local ma ("jan","feb","mar","apr","may","jun","jul","aug","sep","oct","nov","dec"); ` +
		`:local m ([:find $ma [:pick $d 0 3]] + 1); :local mm [:tostr $m]; :if ($m < 10) do={ :set mm ("0" . $m) }; ` +
		`:return [:tonum ([:pick $d 7 11] . $mm . [:pick $d 4 6])] }; ` +
		`:local tint do={ :local h [:pick $t 0 2]; :if ([:pick $h 0 1] = "0") do={ :set h [:pick $h 1 2] }; ` +
		`:local mi [:pick $t 3 5]; :if ([:pick $mi 0 1] = "0") do={ :set mi [:pick $mi 1 2] }; :return ([:tonum $h] * 60 + [:tonum $mi]) }; ` +
		`:local today [$dint d=[$toc d=[/system clock get date]]]; :local now [$tint t=[:tostr [/system clock get time]]]; ` +
		`:foreach i in=[/ip hotspot user find where profile="` + rosSafe(profile) + `"] do={ ` +
		`:local c [/ip hotspot user get $i comment]; :local name [/ip hotspot user get $i name]; :local ed ""; :local et ""; ` +
		`:if ([:pick $c 3 4] = "/" and [:pick $c 6 7] = "/") do={ :set ed [:pick $c 0 11]; :set et [:pick $c 12 20] }; ` +
		`:if ([:pick $c 4 5] = "-" and [:pick $c 7 8] = "-") do={ :set ed [$toc d=[:pick $c 0 10]]; :set et [:pick $c 11 19] }; ` +
		`:if ($ed != "") do={ :local xd [$dint d=$ed]; :local xt [$tint t=$et]; ` +
		`:if ($xd < $today or ($xd = $today and $xt < $now)) do={ /ip hotspot user ` + action + ` $i; /ip hotspot active remove [find where user=$name]; /ip hotspot cookie remove [find where user=$name] } } }`
}

// GenerateScript: membuat user langsung di router (mode "Generate [new]", butuh ROS v7 untuk :rndstr).
type GenOpts struct {
	Qty                  int
	Server, Profile      string
	Prefix, Chars        string
	Length               int
	Pattern              []string // opsional: himpunan karakter per posisi (mis. huruf lalu angka); menggantikan Chars×Length
	UserEqPass           bool
	TimeLimit, DataLimit string
	Comment              string // comment lengkap, mis. "vc-344-12.18.26-ket"
}

// Slots: himpunan karakter untuk tiap posisi kode.
func (o GenOpts) Slots() []string {
	if len(o.Pattern) > 0 {
		return o.Pattern
	}
	out := make([]string, o.Length)
	for i := range out {
		out[i] = o.Chars
	}
	return out
}

// rndExpr: ekspresi RouterOS pembentuk kode acak sesuai pola (posisi berurutan dengan himpunan sama digabung).
func rndExpr(slots []string) string {
	var parts []string
	for i := 0; i < len(slots); {
		j := i
		for j < len(slots) && slots[j] == slots[i] {
			j++
		}
		parts = append(parts, `[:rndstr from="`+rosSafe(slots[i])+`" length=`+strconv.Itoa(j-i)+`]`)
		i = j
	}
	return strings.Join(parts, " . ")
}

func GenerateScript(o GenOpts) string {
	expr := rndExpr(o.Slots())
	pw := `:local p (` + expr + `); `
	if o.UserEqPass {
		pw = `:local p $u; `
	}
	extra := ""
	if o.TimeLimit != "" {
		extra += ` limit-uptime="` + rosSafe(o.TimeLimit) + `"`
	}
	if o.DataLimit != "" {
		extra += ` limit-bytes-total="` + rosSafe(o.DataLimit) + `"`
	}
	srv := rosSafe(o.Server)
	if srv == "" {
		srv = "all"
	}
	return fmt.Sprintf(`:local made 0; :local try 0; :while ($made < %d and $try < %d) do={ :set try ($try + 1); `+
		`:local u ("%s" . %s); %s`+
		`:if ([:len [/ip hotspot user find where name=$u]] = 0) do={ :do { /ip hotspot user add server="%s" name=$u password=$p profile="%s"%s comment="%s"; :set made ($made + 1) } on-error={} } }`,
		o.Qty, o.Qty*3, rosSafe(o.Prefix), expr, pw, srv, rosSafe(o.Profile), extra, rosSafe(o.Comment))
}

// ---------- parsing tanggal & laporan ----------

var monNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

// ParseRosDate menerima "dec/18/2026", "2026-12-18", opsional diikuti " hh:mm:ss".
func ParseRosDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	if len(s) >= 11 && s[3] == '/' && s[6] == '/' {
		mi := -1
		for i, m := range monNames {
			if strings.EqualFold(s[:3], m) {
				mi = i
			}
		}
		if mi < 0 {
			return time.Time{}, false
		}
		norm := fmt.Sprintf("%s-%02d-%s", s[7:11], mi+1, s[4:6])
		if len(s) >= 20 {
			norm += " " + s[12:20]
			t, err := time.ParseInLocation("2006-01-02 15:04:05", norm, time.Local)
			return t, err == nil
		}
		t, err := time.ParseInLocation("2006-01-02", norm, time.Local)
		return t, err == nil
	}
	return time.Time{}, false
}

// MonthOwner -> "dec2026" (format owner script laporan Mikhmon).
func MonthOwner(t time.Time) string {
	return monNames[t.Month()-1] + strconv.Itoa(t.Year())
}

// ClassicDate -> "dec/18/2026" (format source script laporan Mikhmon).
func ClassicDate(t time.Time) string {
	return fmt.Sprintf("%s/%02d/%d", monNames[t.Month()-1], t.Day(), t.Year())
}

type Sale struct {
	ID, Date, Time, User, IP, MAC, Validity, Profile, Comment string
	Price                                                     float64
	When                                                      time.Time
}

func ParseSale(id, name string) (Sale, bool) {
	p := strings.Split(name, "-|-")
	if len(p) < 8 {
		return Sale{}, false
	}
	for len(p) < 9 {
		p = append(p, "")
	}
	s := Sale{ID: id, Date: p[0], Time: p[1], User: p[2], IP: p[4], MAC: p[5], Validity: p[6], Profile: p[7], Comment: p[8]}
	s.Price, _ = strconv.ParseFloat(strings.TrimSpace(p[3]), 64)
	if t, ok := ParseRosDate(p[0] + " " + p[1]); ok {
		s.When = t
	} else if t, ok := ParseRosDate(p[0]); ok {
		s.When = t
	}
	return s, true
}
