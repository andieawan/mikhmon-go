// Go-Router — panel manajemen Hotspot & PPP MikroTik (RouterOS v6/v7).
// Penulisan ulang Mikhmon v3 (Laksamadi Guko) dalam Go. Lisensi GPL-2.0-or-later.
package main

import (
	"context"
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"

	"mikhmon-go/internal/store"
	"mikhmon-go/internal/wa"
	"mikhmon-go/internal/web"
)

//go:embed voucher-templates/*.html
var seedTemplates embed.FS

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	addr := flag.String("addr", env("MG_ADDR", ":8080"), "alamat listen")
	data := flag.String("data", env("MG_DATA", "./data"), "folder data (SQLite & kunci)")
	reset := flag.String("reset-password", "", "reset password admin: -reset-password username:passwordbaru")
	proxies := flag.String("trusted-proxy", env("MG_TRUSTED_PROXY", ""), "IP/CIDR reverse proxy tepercaya (mis. NPMplus), pisahkan koma; header X-Forwarded-For/X-Real-IP darinya dipakai sebagai IP klien")
	flag.Parse()

	if ok, err := store.ApplyPendingRestore(*data); err != nil {
		log.Fatalf("pulihkan backup: %v", err)
	} else if ok {
		log.Println("backup berhasil dipulihkan (data lama disimpan di folder pre-restore-*)")
	}
	st, err := store.Open(*data)
	if err != nil {
		log.Fatalf("buka data: %v", err)
	}
	defer st.Close()

	if *reset != "" {
		if err := st.ResetPassword(*reset); err != nil {
			log.Fatal(err)
		}
		log.Println("password admin berhasil direset")
		return
	}

	files, _ := fs.Glob(seedTemplates, "voucher-templates/*.html")
	// hash versi bawaan lama (sebelum pencatatan hash) supaya ikut diperbarui otomatis
	oldSeed := map[string][]string{
		"f4-kecil":    {"516eb06dd2fa2639f80697011202adfa50fa2c8eb1a28b9eebda4c9f8d1435ac"},
		"f4-kecil-qr": {"c09216c861e475dfd36d14caa707de840eac05e6866007a11dc2affaca743188"},
	}
	for _, f := range files {
		b, _ := seedTemplates.ReadFile(f)
		name := strings.TrimSuffix(path.Base(f), ".html")
		st.SeedTemplate(name, string(b), oldSeed[name]...)
	}

	srv, err := web.New(st)
	if err != nil {
		log.Fatal(err)
	}
	if err := srv.SetTrustedProxies(*proxies); err != nil {
		log.Fatalf("-trusted-proxy: %v", err)
	}
	if m, err := wa.Open(st.DataDir()); err != nil {
		log.Printf("WhatsApp tidak aktif: %v", err)
	} else {
		srv.SetMessenger(m)
	}
	hs := &http.Server{Addr: *addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second, WriteTimeout: 5 * time.Minute}
	// mulai ulang di proses yang sama (dipakai setelah restore): jalan di systemd maupun Docker/LXC
	srv.SetRestart(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		hs.Shutdown(ctx)
		cancel()
		st.Close()
		exe, err := os.Executable()
		if err != nil {
			log.Fatalf("mulai ulang: %v", err)
		}
		log.Println("memulai ulang aplikasi…")
		if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
			log.Fatalf("mulai ulang: %v", err)
		}
	})
	go func() {
		log.Printf("Go-Router v%s berjalan di %s (data: %s)", web.Version, *addr, *data)
		if err := hs.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hs.Shutdown(ctx)
}
