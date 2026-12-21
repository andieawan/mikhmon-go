#!/bin/sh
# Jalankan Mikhmon-Go sebagai user non-root. Volume /data dari versi lama (milik root) diambil alih sekali.
set -e
DATA="${MG_DATA:-/data}"
if [ "$(id -u)" = "0" ]; then
	mkdir -p "$DATA"
	chown -R mikhmon:mikhmon "$DATA"
	exec su-exec mikhmon:mikhmon /usr/local/bin/mikhmon-go "$@"
fi
exec /usr/local/bin/mikhmon-go "$@"
