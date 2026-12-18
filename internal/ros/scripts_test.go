package ros

import (
	"strings"
	"testing"
	"time"
)

func TestOnLoginRoundTrip(t *testing.T) {
	for _, m := range []ProfileMeta{
		{ExpMode: "rem", Price: "1000", Validity: "8h", SellPrice: "1000", Lock: "Disable"},
		{ExpMode: "ntfc", Price: "5000", Validity: "1d", SellPrice: "6000", Lock: "Enable"},
		{ExpMode: "0", Price: "2000", Lock: "Disable"},
	} {
		s := OnLogin("1jam", m)
		got := ParseOnLogin(s)
		if got.ExpMode != m.ExpMode || got.Price != m.Price || got.Lock != m.Lock {
			t.Fatalf("roundtrip %+v -> %+v\n%s", m, got, s)
		}
		if strings.Count(s, "{") != strings.Count(s, "}") || strings.Count(s, "[") != strings.Count(s, "]") || strings.Count(s, "(") != strings.Count(s, ")") {
			t.Fatalf("kurung tidak seimbang: %s", s)
		}
	}
}

// Header on-login buatan Mikhmon v3 asli harus tetap terbaca.
func TestParseLegacyMikhmon(t *testing.T) {
	legacy := `:put (",remc,3000,1d,3500,,Enable,"); {:local comment [ /ip hotspot user get [/ip hotspot user find where name="$user"] comment];}`
	m := ParseOnLogin(legacy)
	if m.ExpMode != "remc" || m.Price != "3000" || m.Validity != "1d" || m.SellPrice != "3500" || m.Lock != "Enable" {
		t.Fatalf("%+v", m)
	}
	if n := ParseOnLogin(`:put (",,1000,,,noexp,Disable,")`); n.ExpMode != "0" || n.Price != "1000" {
		t.Fatalf("noexp %+v", n)
	}
}

func TestBalancedScripts(t *testing.T) {
	for _, s := range []string{ExpiryScheduler("p", "rem"), GenerateScript(GenOpts{Qty: 5, Profile: "p", Chars: "abc", Length: 5, Comment: "vc-1-12.18.26-"})} {
		for _, pair := range [][2]string{{"{", "}"}, {"[", "]"}, {"(", ")"}} {
			if strings.Count(s, pair[0]) != strings.Count(s, pair[1]) {
				t.Fatalf("kurung %s tidak seimbang: %s", pair[0], s)
			}
		}
		if strings.Count(s, `"`)%2 != 0 {
			t.Fatalf("kutip ganjil: %s", s)
		}
	}
}

func TestParseRosDate(t *testing.T) {
	want := time.Date(2026, 12, 19, 15, 20, 44, 0, time.Local)
	for _, s := range []string{"dec/19/2026 15:20:44", "2026-12-19 15:20:44"} {
		got, ok := ParseRosDate(s)
		if !ok || !got.Equal(want) {
			t.Fatalf("%s -> %v %v", s, got, ok)
		}
	}
	if ClassicDate(want) != "dec/19/2026" || MonthOwner(want) != "dec2026" {
		t.Fatal(ClassicDate(want), MonthOwner(want))
	}
}

func TestParseSale(t *testing.T) {
	s, ok := ParseSale("*1", "dec/18/2026-|-15:20:02-|-z2sg7k-|-1000-|-192.168.212.130-|-AA:BB-|-8h-|-Rp1000-|-vc-344-12.10.26-")
	if !ok || s.Price != 1000 || s.User != "z2sg7k" || s.Profile != "Rp1000" || s.When.Day() != 18 {
		t.Fatalf("%+v", s)
	}
}
