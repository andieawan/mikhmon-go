#!/usr/bin/env bash
# Update Mikhmon-Go: git pull + build + backup database + restart.  Jalankan: ./update.sh
set -euo pipefail
APP_DIR="$(cd "$(dirname "$0")" && pwd)"
SVC=mikhmon-go
export PATH=/usr/local/go/bin:$PATH
[ "$(id -u)" -eq 0 ] || { echo "Jalankan sebagai root (sudo ./update.sh)"; exit 1; }
cd "$APP_DIR"

old=$(git rev-parse --short HEAD)
git checkout -- go.mod go.sum 2>/dev/null || true   # build -mod=mod bisa mengubah go.sum lokal
git pull --ff-only
new=$(git rev-parse --short HEAD)
if [ "$old" = "$new" ] && [ "${1:-}" != "--force" ]; then echo "Sudah versi terbaru ($new)."; exit 0; fi

echo "==> Build $old -> $new"
CGO_ENABLED=1 go build -mod=mod -trimpath -ldflags "-s -w" -o "$APP_DIR/$SVC.new" .

echo "==> Backup database"
systemctl stop $SVC
mkdir -p data/backup
[ -f data/mikhmon.db ] && cp -a data/mikhmon.db "data/backup/mikhmon-$(date +%Y%m%d-%H%M%S)-$old.db"
ls -1t data/backup/*.db 2>/dev/null | tail -n +11 | xargs -r rm -f   # simpan 10 backup terakhir
chown -R mikhmon:mikhmon data

mv -f "$APP_DIR/$SVC.new" "$APP_DIR/$SVC"
systemctl start $SVC
sleep 1
systemctl is-active --quiet $SVC && echo "✅ Update selesai ($new)." || { echo "❌ Service gagal jalan, cek: journalctl -u $SVC -n 50"; exit 1; }
