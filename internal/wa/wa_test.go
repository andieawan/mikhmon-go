package wa

import (
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestOpenAndPhone(t *testing.T) {
	m, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.State != "off" || m.Connected() {
		t.Fatalf("status awal salah: %+v", st)
	}
	for in, want := range map[string]string{"0812-3456-789": "628123456789", "+62 812 345": "62812345", "8123": "628123"} {
		if got := NormalizePhone(in); got != want {
			t.Errorf("%s -> %s, mau %s", in, got, want)
		}
	}
}
