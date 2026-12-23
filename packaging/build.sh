#!/bin/sh
# Membangun UI dan helper ke build/bin. Jalankan sebagai user biasa.
#   packaging/build.sh
set -eu

die() { echo "GAGAL: $*" >&2; exit 1; }

[ "$(id -u)" != 0 ] || die "jalankan sebagai user biasa, bukan root"
command -v go >/dev/null || die "go tidak ada di PATH"
command -v wails >/dev/null || die "wails tidak ada di PATH (go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.4)"

cd "$(dirname "$0")/.."
wails build -tags webkit2_41
# Statis: helper berjalan sebagai root dan tidak perlu pustaka apa pun.
CGO_ENABLED=0 go build -trimpath -o build/bin/usb-writer ./cmd/usb-writer
echo "Selesai. Pasang dengan: sudo packaging/install.sh"
