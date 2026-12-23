#!/usr/bin/env bash
# Uji menyeluruh di QEMU/OVMF dalam container. Tidak butuh root di host dan tidak
# menyentuh perangkat host selain /dev/kvm.
#
#   test/vm.sh <ubuntu-26.04-live-server-amd64.iso> [tahap...]
#
# Tahap (bawaan semua, berurutan): siapkan pasang periksa ulang tolak helper boot laporan
# VM_DIR  folder kerja (bawaan ~/.cache/usb-vm-test), butuh sekitar 30 GB
# KEEP=1  jangan hapus container dan file VM sesudah selesai
set -euo pipefail

[[ $# -ge 1 && -f $1 ]] || { sed -n '2,10p' "$0"; exit 2; }
SRC_ISO=$(realpath "$1"); shift
STAGES=("$@")
[[ ${#STAGES[@]} -gt 0 ]] || STAGES=(siapkan pasang periksa ulang tolak helper boot laporan)

REPO=$(cd "$(dirname "$0")/.." && pwd)
W=${VM_DIR:-$HOME/.cache/usb-vm-test}
C=usb-vm-test
IMAGE=debian:stable-slim
PORT=${VM_PORT:-2299}
export VM_PASSWORD='a'\''b"c:$d e'
SSD_SIZE=420G
mkdir -p "$W/out"
RESULTS=$W/out/hasil.txt
FAILED=0

log() { echo "[$(date +%H:%M:%S)] $*" | tee -a "$W/out/jalan.log"; }
result() { # LOLOS|GAGAL nama bukti
  printf '%s\t%s\t%s\n' "$1" "$2" "$3" | tee -a "$RESULTS"
  [[ $1 == LOLOS ]] || FAILED=1
}
# check nama pola perintah...: lolos kalau perintah sukses dan keluarannya cocok.
check() {
  local name=$1 pattern=$2 out rc=0
  shift 2
  out=$("$@" 2>&1) || rc=$?
  { echo "--- $name (rc=$rc)"; echo "$out"; } >> "$W/out/rinci.log"
  local proof
  proof=$(grep -aE -m1 -- "$pattern" <<<"$out" || true)
  if [[ $rc == 0 && -n $proof ]]; then result LOLOS "$name" "${proof:0:150}"
  else result GAGAL "$name" "rc=$rc $(tail -n2 <<<"$out" | tr '\n' ' ' | cut -c1-200)"; fi
}

in_c() { docker exec "$C" sh -c "$1"; }

start_container() {
  [[ $(docker inspect -f '{{.State.Running}}' "$C" 2>/dev/null) == true ]] && return
  log "menyiapkan container"
  docker run -d --init --name "$C" --network host --device /dev/kvm -v "$W:/work" "$IMAGE" sleep infinity >/dev/null
  in_c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends qemu-system-x86 qemu-utils ovmf socat mtools fdisk >/dev/null'
}

# vm_start nama ram uefi|bios ssd.qcow2 usb.qcow2|- [port]
vm_start() {
  local name=$1 ram=$2 fw=$3 ssd=$4 usb=$5 port=${6:-}
  local args="-name $name -machine q35,accel=kvm -cpu host -smp 4 -m $ram -display none -vga std
    -drive file=/work/$ssd,if=none,id=ssd,discard=unmap -device ide-hd,drive=ssd,bus=ide.0,rotation_rate=1
    -device qemu-xhci,id=xhci
    -monitor unix:/work/$name.mon,server,nowait -serial file:/work/out/$name.serial -pidfile /work/$name.pid -daemonize"
  if [[ $fw == uefi ]]; then
    in_c "[ -f /work/$name.vars ] || cp /usr/share/OVMF/OVMF_VARS_4M.fd /work/$name.vars"
    args+=" -drive if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd -drive if=pflash,format=raw,file=/work/$name.vars"
  fi
  [[ $usb == - ]] || args+=" -drive file=/work/$usb,if=none,id=usb -device usb-storage,bus=xhci.0,drive=usb,bootindex=0,removable=on"
  if [[ -n $port ]]; then args+=" -netdev user,id=net,hostfwd=tcp:127.0.0.1:$port-:22"
  else args+=" -netdev user,id=net"; fi
  args+=" -device virtio-net-pci,netdev=net"
  in_c "qemu-system-x86_64 $(tr '\n' ' ' <<<"$args")"
}
vm_alive() { in_c "[ -f /work/$1.pid ] && kill -0 \$(cat /work/$1.pid) 2>/dev/null"; }
monitor() { in_c "echo '$2' | socat - UNIX-CONNECT:/work/$1.mon" >/dev/null; }
shot() {
  monitor "$1" "screendump /work/out/$2.ppm" || return 0
  sleep 1
  in_c "chmod 644 /work/out/$2.ppm" || return 0
  python3 -I -c 'import sys; from PIL import Image; Image.open(sys.argv[1]).save(sys.argv[2])' \
    "$W/out/$2.ppm" "$W/out/$2.png" 2>/dev/null && in_c "rm -f /work/out/$2.ppm" || true
}
# vm_wait nama detik: menunggu VM mati sendiri, menyimpan layar berkala.
vm_wait() {
  local name=$1 limit=$2 start=$SECONDS next=30
  while vm_alive "$name"; do
    if (( SECONDS - start > limit )); then
      shot "$name" "$name-timeout"; monitor "$name" quit; return 1
    fi
    if (( SECONDS - start >= next )); then shot "$name" "$name-$next"; next=$((next < 240 ? next * 2 : next + 240)); fi
    sleep 5
  done
  echo "mati sendiri sesudah $((SECONDS - start)) detik"
}
vm_stop() { # matikan dengan rapi lewat ACPI
  vm_alive "$1" || return 0
  monitor "$1" system_powerdown
  vm_wait "$1" 120 >/dev/null || true
}

SSH_OPTS=(-F /dev/null -i "$W/id_uji" -o IdentitiesOnly=yes -o IdentityAgent=none
  -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5)
guest() { ssh "${SSH_OPTS[@]}" -p "$PORT" kematjaya@127.0.0.1 "$@"; }
# root_guest perintah: password lewat stdin, perintah dibungkus sh -c di guest.
root_guest() { printf '%s\n' "$VM_PASSWORD" | guest "sudo -k -S -p '' sh -c $(printf '%q' "$1")"; }
copy_to() { scp -q -r "${SSH_OPTS[@]}" -P "$PORT" "$1" "kematjaya@127.0.0.1:$2"; }
wait_ssh() {
  local i
  for i in $(seq 90); do guest true 2>/dev/null && return 0; sleep 2; done
  return 1
}
boot_installed() { vm_start server 4096 uefi ssd.qcow2 - "$PORT"; wait_ssh; }

new_usb() { in_c "rm -f /work/$1 && qemu-img create -q -f qcow2 -b /work/auto.iso -F raw /work/$1"; }
new_ssd() { in_c "rm -f /work/$1 && qemu-img create -q -f qcow2 /work/$1 $2"; }
# read_report usb.qcow2: isi laporan-bios.txt di partisi ketiga.
read_report() {
  in_c "set -e; qemu-img convert -O raw /work/$1 /work/tmp.raw
    start=\$(sfdisk -d /work/tmp.raw | sed -n 's/^\/work\/tmp.raw3 : start= *\([0-9]*\).*/\1/p')
    mtype -i /work/tmp.raw@@\$((start * 512)) ::laporan-bios.txt | tr -d '\r'
    rm -f /work/tmp.raw"
}
ssd_untouched() {
  in_c "qemu-img create -q -f qcow2 /work/kosong.qcow2 $2 && qemu-img compare /work/$1 /work/kosong.qcow2; rm -f /work/kosong.qcow2"
}

stage_siapkan() {
  [[ -f $W/id_uji ]] || ssh-keygen -q -t ed25519 -N '' -C uji -f "$W/id_uji"
  start_container
  if [[ ! -f $W/auto.iso ]]; then
    log "membuat ISO lewat kode aplikasi"
    (cd "$REPO" && VM_ISO_SRC=$SRC_ISO VM_ISO_OUT=$W/auto.iso VM_SSH_KEY=$W/id_uji.pub \
      go test -count=1 -tags webkit2_41,vmiso -run '^TestVMISO$' -timeout 20m . >"$W/out/mkiso.log" 2>&1) ||
      { cat "$W/out/mkiso.log"; return 1; }
  fi
  check "ISO dibuat aplikasi (mode 0600)" '^600 ' stat -c '%a %s byte' "$W/auto.iso"
}

stage_pasang() {
  log "instalasi penuh"
  new_ssd ssd.qcow2 $SSD_SIZE
  new_usb usb.qcow2
  in_c 'rm -f /work/server.vars'
  vm_start server 4096 uefi ssd.qcow2 usb.qcow2
  check "instalasi penuh mati sendiri" 'mati sendiri' vm_wait server 2700
  check "laporan instalasi BERHASIL" '^STATUS: BERHASIL' read_report usb.qcow2
}

stage_periksa() {
  log "memeriksa server terpasang"
  boot_installed
  root_guest 'systemctl is-system-running --wait' >/dev/null 2>&1 || true
  check "login SSH dengan kunci" '^kematjaya@uji-server$' guest 'echo "$(whoami)@$(hostname)"'
  check "login SSH dengan password ditolak" 'Permission denied \(publickey\)\.' sh -c \
    "ssh ${SSH_OPTS[*]} -p $PORT -o PubkeyAuthentication=no -o PreferredAuthentications=password,keyboard-interactive -o BatchMode=yes kematjaya@127.0.0.1 true 2>&1; test \$? = 255"
  check "sudo dengan password a'b\"c:\$d e" '^uid=0' root_guest id
  check "sudo menolak password salah" '^ditolak$' sh -c \
    "echo salah | ssh ${SSH_OPTS[*]} -p $PORT kematjaya@127.0.0.1 \"sudo -k -S -p '' true\" >/dev/null 2>&1 || echo ditolak"
  check "partisi: EFI 1G, boot 2G, root 50G, var 350G" '^ok$' guest '
    lsblk -rno NAME,SIZE,TYPE,MOUNTPOINT /dev/sda
    got=$(lsblk -rno SIZE,MOUNTPOINT /dev/sda | awk "NF==2" | sort -k2 | tr "\n" ";")
    [ "$got" = "50G /;2G /boot;1G /boot/efi;350G /var;" ] && echo ok'
  check "tidak ada swap" '^ok$' guest '[ -z "$(swapon --noheadings)" ] && ! grep -qw swap /etc/fstab && echo ok'
  check "timezone Asia/Jakarta" '^Asia/Jakarta$' guest 'timedatectl show -p Timezone --value'
  check "Docker menjalankan container" 'Hello from Docker' root_guest 'docker run --rm hello-world'
  check "Tailscale terpasang, belum login" 'Logged out' guest 'tailscale version; tailscale status 2>&1; true'
  check "htop terpasang" '^htop ' guest 'htop --version'
  check "motd hanya menyebut paket-tidak-ada" '^Paket paket-tidak-ada gagal dipasang' guest '
    [ "$(grep -c "gagal dipasang" /etc/motd)" = 1 ] && grep "gagal dipasang" /etc/motd'
  check "tidak ada unit gagal" '^0 unit gagal$' guest '
    n=$(systemctl --failed --no-legend | tee /dev/stderr | wc -l); echo "$n unit gagal"'
  check "VG bertanda selesai" 'selesai' root_guest 'vgs --noheadings -o vg_name,vg_tags'
  root_guest 'echo data-uji-penting > /var/data-uji' >/dev/null
  vm_stop server
}

stage_ulang() {
  log "boot ulang dari USB pada server yang sudah jadi"
  # OVMF membuang entri boot yang tidak punya bootindex; PC fisik tidak, jadi
  # NVRAM dipulihkan sesudahnya.
  in_c 'cp /work/server.vars /work/server.vars.simpan'
  vm_start server 4096 uefi ssd.qcow2 usb.qcow2
  check "boot ulang dari USB mati sendiri" 'mati sendiri' vm_wait server 600
  in_c 'mv /work/server.vars.simpan /work/server.vars'
  check "laporan SUDAH TERPASANG" '^STATUS: SUDAH TERPASANG' read_report usb.qcow2
  boot_installed
  check "data uji tetap ada sesudah boot ulang" '^data-uji-penting$' guest 'cat /var/data-uji'
  vm_stop server
}

reject() { # nama ssd_size firmware pola_gagal
  local name=$1
  new_ssd "$name.qcow2" "$2"
  new_usb "$name-usb.qcow2"
  vm_start "$name" 3072 "$3" "$name.qcow2" "$name-usb.qcow2"
  check "$name: mati sendiri" 'mati sendiri' vm_wait "$name" 600
  check "$name: laporan DIBATALKAN" '^STATUS: DIBATALKAN' read_report "$name-usb.qcow2"
  check "$name: alasan di laporan" "$4" read_report "$name-usb.qcow2"
  check "$name: SSD tetap kosong" 'identical' ssd_untouched "$name.qcow2" "$2"
}
stage_tolak() {
  log "mode Legacy dan SSD kecil"
  reject legacy $SSD_SIZE bios '^\[GAGAL\] Mode boot'
  reject ssdkecil 100G uefi '^\[GAGAL\] SSD target'
}

# Perangkat USB tambahan di server VM.
usb_add() { # id serial [opsi_drive]
  [[ -f $W/$1.img ]] || in_c "truncate -s 4G /work/$1.img"
  monitor server "drive_add 0 if=none,id=d$1,format=raw,file=/work/$1.img${3:+,$3}"
  monitor server "device_add usb-storage,id=$1,drive=d$1,bus=xhci.0,serial=$2,removable=on"
  local i
  for i in $(seq 30); do [[ -n $(dev_of "$2") ]] && return 0; sleep 1; done
  return 1
}
usb_del() { monitor server "device_del $1"; sleep 3; }
dev_of() { guest "lsblk -dnpo NAME,SERIAL | awk -v s=$1 '\$2==s{print \$1}'"; }
disk_sha() { root_guest "sync; echo 3 > /proc/sys/vm/drop_caches; sha256sum $1 | cut -c1-64"; }
# writer_run argumen-writertest... (password polkit dijawab ssh-pty.py)
# Agen teks bawaan pkexec gagal di sesi SSH ("No session for cookie"), jadi
# pkttyagent didaftarkan untuk proses yang lalu menjadi writertest.
writer_run() {
  python3 -I "$REPO/test/ssh-pty.py" "${PTY_ARGS[@]}" -- ssh "${SSH_OPTS[@]}" -tt -p "$PORT" kematjaya@127.0.0.1 \
    "pkttyagent --process \$\$ & sleep 1; exec ./writertest $*" |
    sed -u 's/\x1b\[[0-9;]*m//g; s/^.*\(RESULT \)/\1/'
}
PTY_ARGS=()
req() { # serial [device] [size]
  local dev=${2:-$(dev_of "$1")}
  echo "-device $dev -serial $1 -size ${3:-4294967296} -iso /home/kematjaya/auto.iso -sha $SHA"
}
unchanged() { # nama device pola perintah...
  local name=$1 dev=$2 pattern=$3 before after
  shift 3
  before=$(disk_sha "$dev")
  check "$name: ditolak" "$pattern" "$@"
  after=$(disk_sha "$dev")
  check "$name: isi tidak berubah" '^sama$' sh -c "[ '$before' = '$after' ] && [ ${#before} = 64 ] && echo sama"
}

prepare_server() {
  (cd "$REPO" && packaging/build.sh >"$W/out/build.log" 2>&1 && CGO_ENABLED=0 go build -o "$W/writertest" ./test/writertest)
  boot_installed
  guest 'mkdir -p sumber/build/bin'
  copy_to "$REPO/packaging" sumber/
  copy_to "$REPO/build/bin/usb-server-installer" sumber/build/bin/
  copy_to "$REPO/build/bin/usb-writer" sumber/build/bin/
  copy_to "$W/writertest" .
  guest '[ -f auto.iso ]' || copy_to "$W/auto.iso" .
  # Ubuntu Server tidak membawa pkexec; desktop pembuat USB membawanya.
  root_guest 'command -v pkexec || { apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get install -yq pkexec; }' >/dev/null
}

stage_helper() {
  log "helper sungguhan di server VM"
  rm -f "$W"/u[1-5].img
  prepare_server
  SHA=$(sha256sum "$W/auto.iso" | cut -c1-64)
  local size dev out
  size=$(stat -c %s "$W/auto.iso")

  check "install.sh tanpa root ditolak" 'butuh root' guest 'sumber/packaging/install.sh 2>&1; test $? = 1'
  check "install.sh memasang (root:root 0755)" '^ok$' root_guest '
    cd /home/kematjaya && sumber/packaging/install.sh &&
    [ "$(stat -c %U:%G:%a /usr/local/bin/usb-server-installer /usr/local/libexec/usb-writer | sort -u)" = root:root:755 ] &&
    stat -c "%U:%G %a %n" /usr/local/libexec /usr/local/libexec/usb-writer && echo ok'
  check "install.sh --uninstall lalu pasang lagi" '^ok$' root_guest '
    cd /home/kematjaya && sumber/packaging/install.sh --uninstall && [ ! -e /usr/local/libexec/usb-writer ] &&
    [ ! -e /usr/local/bin/usb-server-installer ] && sumber/packaging/install.sh && echo ok'

  usb_add u1 UJITULIS1
  dev=$(dev_of UJITULIS1)
  PTY_ARGS=()
  check "tulis + verifikasi lewat pkexec (autentikasi password)" '^RESULT ok' writer_run "$(req UJITULIS1)"
  check "isi USB sama dengan ISO" '^sama$' root_guest "echo 3 > /proc/sys/vm/drop_caches; cmp -n $size $dev /home/kematjaya/auto.iso && echo sama"
  usb_del u1

  usb_add u2 UJIMOUNT2
  dev=$(dev_of UJIMOUNT2)
  root_guest "echo 'start=2048' | sfdisk -q $dev && udevadm settle && mkfs.ext4 -qF ${dev}1 && mkdir -p /media/uji2 && mount ${dev}1 /media/uji2"
  check "USB ter-mount di /media sebelum tulis" '/media/uji2' guest 'findmnt -n /media/uji2'
  check "USB ter-mount: dilepas lalu ditulis" '^RESULT ok' writer_run "$(req UJIMOUNT2)"
  check "USB ter-mount: sudah lepas, isi = ISO" '^ok$' root_guest "! findmnt -n /media/uji2 && echo 3 > /proc/sys/vm/drop_caches && cmp -n $size $dev /home/kematjaya/auto.iso && echo ok"
  usb_del u2

  usb_add u3 UJISIBUK3
  dev=$(dev_of UJISIBUK3)
  root_guest "mkfs.ext4 -qF $dev && mkdir -p /media/uji3 && mount $dev /media/uji3 && echo penting > /media/uji3/berkas && sync && mount -o remount,ro /media/uji3"
  root_guest 'cd /media/uji3 && nohup sleep 900 >/dev/null 2>&1 &'
  unchanged "mount sibuk" "$dev" '^RESULT lain .*USB sedang dipakai' writer_run "$(req UJISIBUK3)"
  check "mount sibuk: masih ter-mount, file utuh" '^penting$' guest 'findmnt -n /media/uji3 >/dev/null && cat /media/uji3/berkas'
  root_guest 'pkill -x sleep; sleep 1; umount /media/uji3'
  unchanged "serial salah" "$dev" '^RESULT ErrTargetChanged' writer_run "$(req SERIALLAIN "$dev")"
  unchanged "ukuran salah" "$dev" '^RESULT ErrTargetChanged' writer_run "$(req UJISIBUK3 "$dev" 4294966784)"
  root_guest 'cp /home/kematjaya/auto.iso /var/tmp/milik-root.iso && chmod 644 /var/tmp/milik-root.iso'
  unchanged "ISO milik root" "$dev" '^RESULT lain .*harus milik pengguna' writer_run \
    "-device $dev -serial UJISIBUK3 -size 4294967296 -iso /var/tmp/milik-root.iso -sha $SHA"
  root_guest 'rm /var/tmp/milik-root.iso'
  local sys_serial sys_size
  sys_serial=$(guest 'lsblk -dnbo SERIAL /dev/sda') sys_size=$(guest 'lsblk -dnbo SIZE /dev/sda')
  check "disk sistem VM ditolak" '^RESULT ErrTargetChanged' writer_run "$(req "$sys_serial" /dev/sda "$sys_size")"
  check "disk sistem VM masih utuh" '^data-uji-penting$' guest 'cat /var/data-uji'
  usb_del u3

  usb_add u4 UJIBATAL4 "throttling.bps-write=157286400"
  dev=$(dev_of UJIBATAL4)
  root_guest "dd if=/dev/urandom of=$dev bs=1M count=8 conv=fsync status=none"
  check "batal di tengah: ErrIncomplete" '^RESULT ErrIncomplete' writer_run "$(req UJIBATAL4) -cancel-at 30"
  check "batal di tengah: blok pertama nol" '^nol$' root_guest "echo 3 > /proc/sys/vm/drop_caches; cmp -n 4194304 $dev /dev/zero && echo nol"
  usb_del u4

  usb_add u5 UJICABUT5 "throttling.bps-write=104857600"
  PTY_ARGS=(--on 'PCT write 30' --run "docker exec $C sh -c 'echo device_del u5 | socat - UNIX-CONNECT:/work/server.mon' >/dev/null")
  local t0=$SECONDS
  check "USB dicabut di tengah: ErrIncomplete" '^RESULT ErrIncomplete' writer_run "$(req UJICABUT5)"
  PTY_ARGS=()
  check "USB dicabut: selesai tanpa menggantung" 'detik' sh -c "[ $((SECONDS - t0)) -lt 120 ] && echo $((SECONDS - t0)) detik"
  check "USB dicabut: tidak ada usb-writer tertinggal" '^ok$' guest '! pgrep -x usb-writer && echo ok'
  vm_stop server
}

stage_boot() {
  log "boot USB hasil tulisan helper"
  in_c 'rm -f /work/hasil-usb.qcow2 && qemu-img create -q -f qcow2 -b /work/u1.img -F raw /work/hasil-usb.qcow2'
  new_ssd hasil.qcow2 100G
  vm_start hasil 3072 uefi hasil.qcow2 hasil-usb.qcow2
  check "USB hasil tulisan boot sampai installer" 'mati sendiri' vm_wait hasil 600
  check "installer di USB itu menulis laporan (SSD kecil)" '^STATUS: DIBATALKAN' read_report hasil-usb.qcow2
}

stage_laporan() {
  log "report.Read dengan udisksctl sungguhan"
  in_c 'qemu-img convert -O raw /work/hasil-usb.qcow2 /work/u6.img'
  prepare_server
  usb_add u6 UJILAPOR6
  local dev
  dev=$(dev_of UJILAPOR6)
  check "udisks2 tersedia di VM" 'udisksctl' guest 'command -v udisksctl'
  check "laporan tanpa izin (sesi SSH): ErrNotAuthorized" '^RESULT ErrNotAuthorized' guest './writertest -report'
  # Aturan hanya di VM uji: meniru izin yang dimiliki sesi desktop aktif.
  root_guest 'cat > /etc/polkit-1/rules.d/49-uji.rules <<R
polkit.addRule(function(a, s) {
  if (a.id.indexOf("org.freedesktop.udisks2.filesystem-mount") == 0 && s.user == "kematjaya") return polkit.Result.YES;
});
R
sleep 2'
  check "report.Read membaca DIBATALKAN" '^RESULT ok status="DIBATALKAN"' guest './writertest -report'
  check "report.Read melepas sesudah membaca" '^lepas$' guest "! findmnt -S ${dev}3 && echo lepas"
  root_guest "mkdir -p /media/lapor && mount -o ro ${dev}3 /media/lapor"
  check "report.Read pada partisi yang sudah ter-mount" '^RESULT ok status="DIBATALKAN"' guest './writertest -report'
  check "partisi yang sudah ter-mount dibiarkan" '/media/lapor' guest 'findmnt -n /media/lapor'
  root_guest 'umount /media/lapor'
  [[ -f $W/u1.img ]] && usb_add u1 UJITULIS1 &&
    check "dua partisi LAPORAN: ErrMultiple" '^RESULT ErrMultiple' guest './writertest -report'
  root_guest 'rm /etc/polkit-1/rules.d/49-uji.rules'
  vm_stop server
}

cleanup() {
  [[ ${KEEP:-} == 1 ]] && return
  log "membersihkan"
  docker inspect "$C" >/dev/null 2>&1 || return 0
  # File milik root dari container dihapus dari dalam; out/ disisakan.
  in_c 'find /work -mindepth 1 -maxdepth 1 ! -name out -exec rm -rf {} +; chown -R '"$(id -u):$(id -g)"' /work/out' || true
  docker rm -f "$C" >/dev/null
}
trap cleanup EXIT

start_container
for s in "${STAGES[@]}"; do
  t=$SECONDS
  "stage_$s"
  log "tahap $s: $((SECONDS - t)) detik"
done
log "selesai, hasil di $RESULTS"
exit $FAILED
