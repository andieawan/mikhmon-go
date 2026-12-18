# Mikhmon-Go

Panel web untuk mengelola **Hotspot & PPP MikroTik** — penulisan ulang [Mikhmon v3](https://github.com/laksa19/mikhmonv3) (Laksamadi Guko) dalam **Go**, dengan dukungan penuh **RouterOS v7**.

- Satu file binary, ringan (±20–40 MB RAM), tanpa PHP/web server terpisah.
- Konfigurasi aplikasi (admin, daftar router) di **SQLite** (`data/mikhmon.db`).
- **Data hotspot tetap di router dengan format Mikhmon** → voucher, profile, dan laporan penjualan dari Mikhmon lama langsung terbaca tanpa migrasi.

## Fitur

| Area | Fitur |
|---|---|
| Router | Multi-router, koneksi **API (8728) / API-SSL (8729) / REST HTTPS (ROS v7)**, tes koneksi, password router terenkripsi AES-GCM |
| Dashboard | Resource, jam router, hotspot/PPP aktif, pendapatan hari ini & bulan ini, log hotspot, grafik traffic, auto-reload |
| Hotspot | User list (filter profile/batch/cari), tambah, enable/disable, reset counter, hapus, hapus per batch, cetak voucher |
| Generate | Mode user=password / user & password, prefix, panjang, jenis karakter, time & data limit; mesin **API** atau **script di router** (cepat, ROS v7) |
| User Profile | Harga, harga jual, validity, mode expired (remove/notice ± record), lock MAC; script on-login & scheduler expired **kompatibel ROS v6 & v7**; tombol **perbarui script semua profile lama ke v7** |
| Template voucher | Tempel langsung **template Mikhmon (PHP)** — dikonversi otomatis; editor + preview, template default, upload logo (`$logo`), **QR code login** (`$qrcode`, `$qrimg`) |
| Lainnya | Hotspot active/hosts/IP binding/cookies, PPP secrets/profiles/active/inactive, laporan penjualan (+CSV), log, DHCP leases, traffic monitor, scheduler, reboot/shutdown |
| Keamanan | Setup admin pertama (tanpa password default), password PBKDF2, proteksi CSRF, batas percobaan login |

## Kenapa perlu untuk RouterOS v7?

Mulai RouterOS **7.10**, format tanggal berubah dari `dec/18/2026` menjadi `2026-12-18`. Script on-login Mikhmon v3 memotong tanggal dengan posisi tetap, sehingga **tanggal expired dan laporan penjualan rusak** di v7. Mikhmon-Go membuat script yang membaca kedua format, tetapi **tetap menulis data dengan format lama Mikhmon** (comment `dec/19/2026 15:20:44`, owner laporan `dec2026`) agar tetap kompatibel.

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
