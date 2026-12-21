package web

import (
	"io"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestArchiveSales(t *testing.T) {
	fake := newFake() // jam router 2026-12-18
	fake.tables["/system/script"] = []map[string]any{
		{".id": "*1", "name": "oct/05/2026-|-10:00:00-|-u1-|-1000-|-1.1.1.1-|-AA-|-8h-|-Rp1000-|-vc", "owner": "oct2026", "comment": "mikhmon", "source": "oct/05/2026"},
		{".id": "*2", "name": "nov/18/2026-|-10:00:00-|-u2-|-2000-|-1.1.1.1-|-AA-|-8h-|-Jual-|-vc", "owner": "*sys", "comment": "mikhmon", "source": "nov/18/2026"},
		{".id": "*3", "name": "dec/02/2026-|-09:00:00-|-u3-|-3000-|-1.1.1.1-|-AA-|-8h-|-Jual-|-vc", "owner": "dec2026", "comment": "mikhmon", "source": "dec/02/2026"},
		{".id": "*9", "name": "bukan-penjualan", "owner": "admin", "comment": "lain"},
	}
	cl, base, csrf, done := setupApp(t, fake)
	defer done()
	get := func(p string) string {
		resp, _ := cl.Get(base + p)
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	cl.PostForm(base+"/r/1/report/archive", url.Values{"csrf": {csrf}, "months": {"1"}, "run": {"1"}})
	for i := 0; i < 50 && !strings.Contains(get("/r/1/report"), "dipindahkan ke arsip"); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	fake.mu.Lock()
	var left []string
	for _, x := range fake.tables["/system/script"] {
		left = append(left, x[".id"].(string))
	}
	fake.mu.Unlock()
	if strings.Join(left, ",") != "*3,*9" {
		t.Fatalf("sisa di router: %v", left)
	}
	if p := get("/r/1/report?month=nov2026"); !strings.Contains(p, "u2") || !strings.Contains(p, "arc:") {
		t.Fatal("arsip November tidak tampil di laporan")
	}
	if p := get("/r/1/report"); !strings.Contains(p, "2 catatan") || !strings.Contains(p, "oct2026") {
		t.Fatalf("info arsip / pilihan bulan:\n%s", p)
	}
	if p := get("/r/1/report/csv?month=oct2026"); !strings.Contains(p, "u1") {
		t.Fatal("CSV arsip")
	}
	// hapus catatan arsip lewat laporan
	p := get("/r/1/report?month=oct2026")
	i := strings.Index(p, `value="arc:`)
	id := p[i+7 : i+7+strings.Index(p[i+7:], `"`)]
	cl.PostForm(base+"/r/1/report/remove", url.Values{"csrf": {csrf}, "id": {id}, "month": {"oct2026"}})
	if strings.Contains(get("/r/1/report?month=oct2026"), "u1") {
		t.Fatal("catatan arsip tidak terhapus")
	}
}
