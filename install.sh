#!/usr/bin/env bash
# Pasang Go-Router di Ubuntu/Debian (LXC/VM). Jalankan sebagai root dari folder repo:  ./install.sh
set -euo pipefail
APP_DIR="$(cd "$(dirname "$0")" && pwd)"
SVC=mikhmon-go
GO_MIN="1.26"

[ "$(id -u)" -eq 0 ] || { echo "Jalankan sebagai root (sudo ./install.sh)"; exit 1; }

echo "==> Paket dasar (git, gcc untuk SQLite)"
apt-get update -qq
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq git curl ca-certificates build-essential tzdata >/dev/null

need_go=1
if command -v go >/dev/null 2>&1; then
  cur=$(go env GOVERSION | sed 's/^go//')
  if [ "$(printf '%s\n%s\n' "$GO_MIN" "$cur" | sort -V | head -1)" = "$GO_MIN" ]; then need_go=0; fi
fi
if [ $need_go -eq 1 ]; then
  echo "==> Memasang Go terbaru dari go.dev"
  arch=$(dpkg --print-architecture); case "$arch" in amd64|arm64) ;; armhf) arch=armv6l;; *) echo "Arsitektur $arch tidak didukung"; exit 1;; esac
  ver=$(curl -fsSL "https://go.dev/VERSION?m=text" | head -1)
  curl -fsSL "https://go.dev/dl/${ver}.linux-${arch}.tar.gz" -o /tmp/go.tgz
  rm -rf /usr/local/go && tar -C /usr/local -xzf /tmp/go.tgz && rm /tmp/go.tgz
  ln -sf /usr/local/go/bin/go /usr/local/bin/go
fi
export PATH=/usr/local/go/bin:$PATH

echo "==> Build aplikasi"
cd "$APP_DIR"
CGO_ENABLED=1 go build -mod=mod -trimpath -ldflags "-s -w" -o "$APP_DIR/$SVC" .

echo "==> User & folder data"
id -u mikhmon >/dev/null 2>&1 || useradd --system --home-dir "$APP_DIR/data" --shell /usr/sbin/nologin mikhmon
mkdir -p "$APP_DIR/data" && chown -R mikhmon:mikhmon "$APP_DIR/data" && chmod 700 "$APP_DIR/data"

[ -f /etc/default/$SVC ] || cat > /etc/default/$SVC <<CONF
# Konfigurasi Go-Router (ubah lalu: systemctl restart $SVC)
MG_ADDR=:8080
MG_DATA=$APP_DIR/data
TZ=Asia/Jakarta
# IP reverse proxy (NPMplus/Nginx) agar batas login memakai IP pengguna asli:
#MG_TRUSTED_PROXY=192.168.10.5
CONF

cat > /etc/systemd/system/$SVC.service <<UNIT
[Unit]
Description=Go-Router (panel Hotspot & PPPoE MikroTik)
After=network-online.target
Wants=network-online.target

[Service]
User=mikhmon
Group=mikhmon
EnvironmentFile=/etc/default/$SVC
WorkingDirectory=$APP_DIR
ExecStart=$APP_DIR/$SVC
Restart=on-failure
RestartSec=3
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable --now $SVC
sleep 1
systemctl --no-pager --lines=3 status $SVC || true
ip=$(hostname -I | awk '{print $1}')
port=$(grep -oP '^MG_ADDR=.*:\K[0-9]+' /etc/default/$SVC || echo 8080)
echo
echo "✅ Selesai. Buka http://$ip:$port untuk setup admin pertama."
