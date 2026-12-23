#!/bin/sh
# Membaca pengaturan BIOS yang penting untuk server. Hanya membaca, tidak mengubah.
#   cek-bios                  tampilkan laporan (exit 1 kalau tidak cocok untuk instalasi)
#   cek-bios simpan "STATUS"  simpan laporan ke partisi LAPORAN di USB installer
MIN_GB=@MIN_GB@   # total partisi di autoinstall.yaml, dalam GiB

laporan() {
  gagal=0
  echo "== Laporan BIOS $(date '+%F %T %Z') =="
  echo "Mesin        : $(cat /sys/class/dmi/id/product_name 2>/dev/null), BIOS $(cat /sys/class/dmi/id/bios_version 2>/dev/null)"

  if [ -d /sys/firmware/efi ]; then
    echo "[OK]    Mode boot  : UEFI"
  else
    echo "[GAGAL] Mode boot  : Legacy. Ubah Boot List Option ke UEFI."; gagal=1
  fi
  sb=$(od -An -tu1 -j4 -N1 /sys/firmware/efi/efivars/SecureBoot-* 2>/dev/null | tr -d ' ')
  case $sb in 1) sb=aktif;; 0) sb=nonaktif;; *) sb="tidak terbaca";; esac
  echo "[INFO]  Secure Boot: $sb"

  ahci=0; raid=0
  for d in /sys/bus/pci/devices/*; do
    case $(cat "$d/class") in 0x0106*) ahci=1;; 0x0104*) raid=1;; esac
  done
  if [ $raid = 1 ]; then echo "[CEK]   Mode SATA  : RAID On. Ubah SATA Operation ke AHCI."
  elif [ $ahci = 1 ]; then echo "[OK]    Mode SATA  : AHCI"
  else echo "[INFO]  Mode SATA  : pengontrol SATA tidak terlihat"; fi

  cocok=0
  for b in /sys/block/sd* /sys/block/nvme*n*; do
    [ -e "$b/size" ] || continue
    case $(readlink -f "$b") in */usb*) continue;; esac
    gb=$(( $(cat "$b/size") / 2097152 ))
    jenis=HDD; [ "$(cat "$b/queue/rotational")" = 0 ] && jenis=SSD
    echo "[INFO]  Disk       : ${b##*/} $jenis $gb GiB $(cat "$b/device/model" 2>/dev/null)"
    [ $jenis = SSD ] && [ $gb -ge $MIN_GB ] && cocok=1
  done
  if [ $cocok = 1 ]; then echo "[OK]    SSD target : ditemukan"
  else echo "[GAGAL] SSD target : tidak ada SSD internal minimal $MIN_GB GiB. Periksa mode AHCI dan pemasangan SSD."; gagal=1; fi

  modprobe dell-wmi-sysman 2>/dev/null
  A=/sys/class/firmware-attributes/dell-wmi-sysman/attributes
  echo "-- Pengaturan BIOS Dell --"
  if [ -d $A ] && [ "$(id -u)" != 0 ]; then
    echo "butuh root, jalankan dengan sudo"
  elif [ -d $A ]; then
    for a in $A/*; do
      n=${a##*/}
      case $n in *[Pp]assword*|*Pwd*) continue;; esac
      case $n in *Sata*|*Raid*|*Boot*|Fastboot|*Legacy*|AcPwr*|UsbEmu|WarningsAndErr|*Nvme*|*NVMe*)
        v=$(cat "$a/current_value" 2>/dev/null) && echo "$n = $v";; esac
    done
  else
    echo "tidak tersedia (bukan Dell, atau BIOS/kernel tidak mendukung)"
  fi
  return $gagal
}

if [ "$1" = simpan ]; then
  m=$(mktemp -d)
  mount LABEL=LAPORAN "$m" || exit 2
  { echo "STATUS: $2"; laporan; } | sed 's/$/\r/' > "$m/laporan-bios.txt"
  umount "$m"
else
  laporan
fi
