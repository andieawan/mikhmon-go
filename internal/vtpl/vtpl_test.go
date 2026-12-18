package vtpl

import (
	"os"
	"strings"
	"testing"
)

func TestUserTemplate(t *testing.T) {
	src, err := os.ReadFile("../../voucher-templates/mikhmon-kecil.html")
	if err != nil {
		t.Fatal(err)
	}
	tp, err := Compile("x", string(src))
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderAll(tp, []map[string]any{
		{"hotspotname": "RIZKY.NET", "num": 1, "usermode": "vc", "username": "ab12c", "password": "ab12c", "validity": "8h", "price": "Rp 1.000"},
		{"hotspotname": "RIZKY.NET", "num": 2, "usermode": "up", "username": "user1", "password": "p<w>d", "price": "Rp 5.000"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := string(out)
	for _, want := range []string{"RIZKY.NET", " [1]", " [2]", "Kode Voucher", "ab12c", "8h", "Rp 1.000", "Username", "Password", "user1", "p&lt;w&gt;d"} {
		if !strings.Contains(h, want) {
			t.Errorf("hasil tidak memuat %q", want)
		}
	}
	if strings.Count(h, "Kode Voucher") != 1 {
		t.Error("blok vc harus muncul sekali")
	}
	if strings.Contains(h, "<?") {
		t.Error("masih ada PHP")
	}
}

func TestUnsupported(t *testing.T) {
	if _, err := Convert(`<?php echo date("Y"); ?>`); err == nil {
		t.Fatal("harus error")
	}
}

func TestQRVars(t *testing.T) {
	tp, err := Compile("q", `<?php if ($qr == "yes") { ?><td><?= $qrcode ?></td><img src="<?= $qrimg; ?>"><?php } ?>`)
	if err != nil {
		t.Fatal(err)
	}
	img, err := QR("http://hotspot.net/login?username=a&password=a", 256)
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderAll(tp, []map[string]any{{"qr": "yes", "qrimg": img, "qrcode": QRTag("x")}})
	if err != nil {
		t.Fatal(err)
	}
	h := string(out)
	if strings.Count(h, "data:image/png;base64,") != 2 || strings.Contains(h, "ZgotmplZ") || !strings.Contains(h, `class="qrcode"`) {
		t.Fatalf("QR salah: %.300s", h)
	}
}
