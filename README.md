# Go-Router

> Sebelumnya bernama **Mikhmon-Go**. Nama repo, binary (`mikhmon-go`), service systemd (`mikhmon-go`) dan image (`ghcr.io/andieawan/mikhmon-go`) sengaja tidak diubah supaya instalasi lama tetap bisa `./update.sh`.

Panel web untuk mengelola **Hotspot & PPP MikroTik** — penulisan ulang [Mikhmon v3](https://github.com/laksa19/mikhmonv3) (Laksamadi Guko) dalam **Go**, dengan dukungan penuh **RouterOS v7**.

- Satu file binary, ringan (±20–40 MB RAM), tanpa PHP/web server terpisah.
- Konfigurasi aplikasi (admin, daftar router) di **SQLite** (`data/mikhmon.db`).
- **Data hotspot tetap di router dengan format Mikhmon** → voucher, profile, dan laporan penjualan dari Mikhmon lama langsung terbaca tanpa migrasi.

## Fitur

| Area | Fitur |
|---|---|
| Router | Multi-router, koneksi **API (8728) / API-SSL (8729) / REST HTTPS (ROS v7)**, tes koneksi, password router terenkripsi AES-GCM |
| Dashboard | Resource, jam router, hotspot/PPP aktif, pendapatan hari ini & bulan ini, log hotspot, grafik traffic, auto-reload |
| Hotspot | User list (filter profile/batch/cari/expired), tambah, **edit**, enable/disable, reset counter, hapus, hapus per batch, **hapus semua user expired**, kolom tanggal expired, cetak voucher |
| Quick Print | Preset generate (jumlah, profile, karakter, template, QR) — **sekali klik langsung generate & cetak** |
| Halaman login hotspot | Generator `login.html`, `status.html`, `logout.html`, `alogin.html`, `md5.js` (CHAP, tab voucher/member, daftar harga dari profile, tombol WA, login otomatis dari QR) — preview & unduh ZIP |
| WhatsApp | **WhatsApp Web tertanam**: scan QR sekali dari menu WhatsApp (atau kode tautan), pengingat tagihan otomatis (H-n, hari H, setelah lewat), tanda terima pembayaran, kirim manual/massal, log pesan |
| Tagihan PPPoE | Biaya & jatuh tempo per pelanggan, catat pembayaran, status lunas/telat, pengingat & tanda terima via WhatsApp, **isolir otomatis opsional** (ganti profile isolir / nonaktifkan) dan buka otomatis saat lunas, grafik pemasukan |
| Generate | Mode user=password / user & password, prefix, panjang, jenis karakter, time & data limit; mesin **API** atau **script di router** (cepat, ROS v7) |
| User Profile | Harga, harga jual, validity, mode expired (remove/notice ± record), lock MAC; script on-login & scheduler expired **kompatibel ROS v6 & v7**; tombol **perbarui script semua profile lama ke v7** |
| Template voucher | Tempel langsung **template Mikhmon (PHP)** — dikonversi otomatis; editor + preview, template default, upload logo (`$logo`), **QR code login** (`$qrcode`, `$qrimg`) |
| Lainnya | Hotspot active/hosts/IP binding/cookies, PPP secrets/profiles/active/inactive, laporan penjualan (+CSV, **grafik harian, 12 bulan, per profile**), log, DHCP leases, traffic monitor, scheduler, reboot/shutdown |
| Performa | Koneksi API/REST ke router **dipakai ulang** (pool per router, sambung ulang otomatis saat putus, batas waktu baca/tulis) |
| Keamanan | Setup admin pertama (tanpa password default), password PBKDF2, proteksi CSRF, batas percobaan login |

## Kenapa perlu untuk RouterOS v7?

Mulai RouterOS **7.10**, format tanggal berubah dari `dec/18/2026` menjadi `2026-12-18`. Script on-login Mikhmon v3 memotong tanggal dengan posisi tetap, sehingga **tanggal expired dan laporan penjualan rusak** di v7. Go-Router membuat script yang membaca kedua format, tetapi **tetap menulis data dengan format lama Mikhmon** (comment `dec/19/2026 15:20:44`, owner laporan `dec2026`) agar tetap kompatibel.

## Instalasi (Ubuntu/Debian — LXC Proxmox, VM, atau server)

Spesifikasi minimal: 1 core, RAM 1 GB, disk 4 GB. CT harus bisa menjangkau IP router.

```bash
apt update && apt install -y git
git clone https://github.com/andieawan/mikhmon-go.git /opt/mikhmon-go
cd /opt/mikhmon-go
./install.sh
```

Buka `http://IP-SERVER:8080`, buat admin, lalu tambahkan router.

Port dan zona waktu diatur di `/etc/default/mikhmon-go`, lalu `systemctl restart mikhmon-go`.

## Instalasi sebagai image OCI (Proxmox VE 9.1+)

Image multi-arsitektur (amd64 & arm64) dibangun otomatis oleh GitHub Actions: **`ghcr.io/andieawan/mikhmon-go`**.

1. **Ambil image:** di node Proxmox → storage `local` → **CT Templates** → **Pull from OCI Registry** → isi `ghcr.io/andieawan/mikhmon-go`, tag `latest` → **Pull**.
   (Alternatif tanpa internet: unduh `mikhmon-go-vX.Y.Z-amd64.tar` dari halaman Releases lalu **Upload** ke CT Templates.)
2. **Buat CT** dari image itu: unprivileged, 1 core, RAM 256–512 MB, disk 1 GB, network IP statis di jaringan yang bisa menjangkau router.
3. **Sebelum CT dinyalakan**, tambahkan volume data: CT → **Resources → Add → Mount Point**, path **`/data`**, ukuran 1 GB.
   Tanpa mount point ini, data (admin, router, template) hilang saat CT dibuat ulang.
4. (Opsional) CT → **Options → Environment**: `MG_ADDR` (default `:8080`), `TZ` (default `Asia/Jakarta`).
5. Start CT, buka `http://IP-CT:8080`.

**Update versi OCI:** pull ulang tag `latest`, buat CT baru dari image terbaru, lalu pindahkan volume `/data` dari CT lama
(CT lama dimatikan → Resources → pilih Mount Point → **Volume Action → Reassign Owner** ke CT baru, path `/data`), lalu start CT baru.

**Reset password di CT OCI:** `pct exec <ID-CT> -- mikhmon-go -data /data -reset-password admin:PasswordBaru123`
(lalu restart CT).

> Dukungan OCI di Proxmox masih berstatus *technology preview*. Kalau ada kendala, gunakan cara LXC Ubuntu + `install.sh` di atas.

## Update

```bash
cd /opt/mikhmon-go && ./update.sh
```

`update.sh` melakukan `git pull`, build, backup database ke `data/backup/` (10 terakhir), lalu restart. Folder `data/` tidak pernah disentuh Git.

## Persiapan di MikroTik

Buat user khusus untuk aplikasi (batasi ke IP server):

```
/user group add name=mikhmon policy=read,write,api,rest-api,policy,test,reboot,sensitive
/user add name=mikhmon group=mikhmon password=PASSWORD_KUAT address=IP_SERVER/32
```

- `api` untuk koneksi API/API-SSL, `rest-api` + layanan `www-ssl` aktif untuk REST.
- `sensitive` agar password user hotspot bisa dibaca (untuk cetak voucher).
- `policy` dibutuhkan untuk membuat script on-login, scheduler, dan script laporan.

## Router tanpa IP publik (WireGuard bawaan)

Go-Router bisa menjadi server WireGuard sendiri (userspace, tanpa root/modul kernel), jadi router di balik NAT tidak perlu layanan tunnel pihak ketiga.

1. Menu **WireGuard**: isi *Alamat publik* (IP publik/DDNS yang menuju server ini), lalu teruskan **port UDP 51820** (bisa diubah) di router/modem depan ke server Go-Router.
2. **Tambah router** → *Jalur koneksi* = **WireGuard Go-Router**, isi port API, username, password → Save.
3. Salin script yang muncul ke **Terminal** MikroTik (RouterOS v7). Router membuat interface `wg-mikhmon`, menghubungi server, dan status berubah menjadi *terhubung*.

Script aman dijalankan ulang. Jika `/ip service` api memakai *Available From*, tambahkan subnet terowongan (default `10.66.0.0/24`).
Untuk Docker jalankan dengan `-p 51820:51820/udp`.

## Diagnosis lambat

Request yang lebih dari 1,5 detik otomatis tercatat di log. Untuk melihat waktu setiap perintah ke router,
nyalakan mode debug: tambahkan `MG_DEBUG=1` di `/etc/default/mikhmon-go` (atau Environment CT OCI), restart, lalu:

```bash
journalctl -u mikhmon-go -f      # contoh: [ros rizky] print /ip/hotspot/user 820ms
```

Waktu besar di semua perintah = jalur ke router yang lambat (mis. tunnel); gunakan IP lokal router bila memungkinkan.

## Keamanan (disarankan)

- **Pakai HTTPS.** Akses panel lewat reverse proxy (mis. NPMplus/Nginx) dengan sertifikat, jangan HTTP biasa dari luar LAN.
  Agar hanya bisa diakses lewat proxy, jalankan dengan `MG_ADDR=127.0.0.1:8080` (proxy di mesin yang sama) atau batasi port 8080 di firewall.
- **Beri tahu alamat proxy** supaya batas percobaan login memakai IP pengguna asli, bukan IP proxy:
  `MG_TRUSTED_PROXY=192.168.10.5` (bisa beberapa, pisahkan koma, boleh CIDR). Tanpa ini, 5 kali salah password lewat proxy mengunci login semua orang selama 5 menit.
- **Setup awal** (membuat admin pertama) hanya bisa dari jaringan lokal/VPN. Untuk server publik tanpa LAN, sementara set `MG_SETUP_ANY=1`.
- Ganti password admin otomatis mengeluarkan sesi di perangkat lain.

Untuk instalasi `install.sh`, tambahkan variabel di `/etc/default/mikhmon-go`, mis. `MG_TRUSTED_PROXY=192.168.10.5`, lalu `systemctl restart mikhmon-go`.

## Lupa password admin

```bash
cd /opt/mikhmon-go && sudo -u mikhmon ./mikhmon-go -data ./data -reset-password admin:PasswordBaru123
```

## Pengembangan

```bash
go test ./...                                         # unit + end-to-end dengan router REST tiruan
MG_DEMO=1 go test ./internal/web -run TestDemo -timeout 0   # demo di http://127.0.0.1:8099 (admin / rahasia123)
```

## Lisensi

GPL-2.0-or-later, mengikuti Mikhmon v3. Format data & logika script RouterOS berasal dari Mikhmon v3 © 2018 Laksamadi Guko.

## Backup & Restore

Menu **Aplikasi → Backup & Restore**. Backup berisi `mikhmon.db` dan `secret.key` (kunci password router), opsional `wa.db` (sesi WhatsApp).
Backup otomatis harian disimpan di `<data>/backups` (default 7 terakhir) — unduh berkala ke komputer/NAS.
Restore: unggah `.zip` atau pilih backup tersimpan, ketik `PULIHKAN`. Kondisi sebelum restore otomatis dibackup dan disimpan di `<data>/pre-restore-*`, lalu aplikasi memulai ulang sendiri.
