#!/bin/sh
# Memasang hasil packaging/build.sh. Tidak mengunduh atau membangun apa pun.
#   sudo packaging/install.sh              pasang
#   sudo packaging/install.sh --uninstall  hapus file yang dipasang skrip ini
# DESTDIR=/folder memasang ke bawah folder itu (untuk pengujian, tanpa root).
set -eu
PATH=/usr/sbin:/usr/bin:/sbin:/bin
export PATH
umask 022

die() { echo "GAGAL: $*" >&2; exit 1; }

DESTDIR=${DESTDIR:-}
SRC=$(cd "$(dirname "$0")/.." && pwd)
UI=/usr/local/bin/usb-server-installer
HELPER=/usr/local/libexec/usb-writer
DESKTOP=/usr/local/share/applications/usb-server-installer.desktop

uninstall=
case $# in
  0) ;;
  1) [ "$1" = --uninstall ] || die "argumen tidak dikenal: $1"; uninstall=1 ;;
  *) die "terlalu banyak argumen" ;;
esac
case $DESTDIR in
  '') [ "$(id -u)" = 0 ] || die "butuh root: sudo $0" ;;
  /*) ;;
  *) die "DESTDIR harus path absolut" ;;
esac

if [ -n "$uninstall" ]; then
  rm -f -- "$DESTDIR$UI" "$DESTDIR$HELPER" "$DESTDIR$DESKTOP"
  echo "Dihapus: $UI, $HELPER, $DESKTOP"
  exit 0
fi

# Semua sumber diperiksa dulu supaya tidak ada pemasangan setengah jalan.
for f in "$SRC/build/bin/usb-server-installer" "$SRC/build/bin/usb-writer" "$SRC/packaging/usb-server-installer.desktop"; do
  [ -f "$f" ] && [ ! -L "$f" ] || die "$f tidak ada. Jalankan packaging/build.sh sebagai user biasa dulu."
done

# Folder induk helper tidak boleh bisa diubah selain root; aplikasi juga
# memeriksanya sebelum menjalankan helper.
safe_parents() {
  d=$1
  while :; do
    if [ -e "$d" ]; then
      set -- $(stat -Lc '%u %g %a' -- "$d")
      [ "$1" = 0 ] || die "$d bukan milik root"
      [ $((0$3 & 002)) = 0 ] || die "$d bisa ditulis semua orang"
      [ $((0$3 & 020)) = 0 ] || [ "$2" = 0 ] || die "$d bisa ditulis grup selain root (chmod g-w $d)"
    fi
    [ "$d" != / ] || return 0
    d=$(dirname "$d")
  done
}

# put menyalin lewat file sementara di folder tujuan lalu rename, jadi tujuan
# tidak pernah setengah jadi.
put() {
  mode=$1 from=$2 to=$DESTDIR$3
  dir=$(dirname "$to")
  mkdir -p -- "$dir"
  tmp=$(mktemp "$dir/.usb-pasang.XXXXXX")
  cp -- "$from" "$tmp" && chmod "$mode" "$tmp" &&
    { [ "$(id -u)" != 0 ] || chown root:root "$tmp"; } &&
    mv -fT -- "$tmp" "$to" || { rm -f -- "$tmp"; die "gagal memasang $3"; }
}

if [ -z "$DESTDIR" ]; then
  for t in "$UI" "$HELPER" "$DESKTOP"; do safe_parents "$(dirname "$t")"; done
fi
put 0755 "$SRC/build/bin/usb-writer" "$HELPER"
put 0755 "$SRC/build/bin/usb-server-installer" "$UI"
put 0644 "$SRC/packaging/usb-server-installer.desktop" "$DESKTOP"
echo "Terpasang: $UI, $HELPER, $DESKTOP"

# Hanya peringatan: skrip ini tidak memasang paket apa pun.
for t in xorriso openssl mkfs.vfat udisksctl pkexec lsblk; do
  command -v "$t" >/dev/null || echo "PERINGATAN: $t belum terpasang" >&2
done
