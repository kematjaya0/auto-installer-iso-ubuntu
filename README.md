# Pembuat USB Ubuntu Server

Aplikasi desktop Linux satu jendela untuk membuat USB yang memasang Ubuntu Server 26.04 tanpa layar. Pilih ISO dan USB, isi nama server, user, password, kunci SSH, ukuran disk, dan paket, lalu tulis. PC target cukup di-boot dari USB itu dan akan mati sendiri setelah selesai.

> **Peringatan:** USB hasilnya **menghapus SSD** PC yang di-boot dengannya, tanpa bertanya.

## Kebutuhan

Komputer pembuat USB (diuji di Linux dengan desktop dan polkit):

- `xorriso`, `openssl`, `mkfs.vfat` (paket `dosfstools`), `lsblk`, `udisksctl` (`udisks2`), `pkexec` (Ubuntu Desktop biasanya sudah punya, Ubuntu Server tidak)
- GTK 3 dan WebKitGTK 4.1
- ISO `ubuntu-26.04-live-server-amd64.iso` dan koneksi ke `releases.ubuntu.com` untuk memeriksa checksum
- Ruang kosong sekitar 3 GB di `~/.cache` selama menulis

PC target:

- amd64 dengan UEFI, mode SATA AHCI
- Satu SSD, minimal `4 + / + swap + /var` GiB (bawaan 412 GiB)
- Jaringan kabel dengan DHCP. Internet diperlukan untuk Docker, Tailscale, dan paket tambahan

## Membangun dan memasang

Butuh Go 1.27.5, Wails v2.17.4, `libgtk-3-dev`, dan `libwebkit2gtk-4.1-dev`.

```sh
packaging/build.sh          # sebagai user biasa
sudo packaging/install.sh
```

Yang dipasang:

| File | Isi |
|---|---|
| `/usr/local/bin/usb-server-installer` | aplikasi, berjalan sebagai user biasa |
| `/usr/local/libexec/usb-writer` | helper penulis USB, dijalankan root lewat `pkexec` |
| `/usr/local/share/applications/usb-server-installer.desktop` | entri menu |

Menghapus: `sudo packaging/install.sh --uninstall`.

## Cara pakai

1. Buka **Pembuat USB Ubuntu Server** dari menu.
2. **ISO:** pilih file ISO. Checksum diperiksa otomatis.
3. **USB:** pasang USB, tekan **Muat ulang**, pilih. Hanya disk USB utuh yang tampil.
4. **Server:** isi nama server, user, password, dan zona waktu.
5. **SSH:** pilih kunci publik (`.pub`). Login SSH dengan password mati kecuali dicentang.
6. **Disk** dan **Paket:** sesuaikan.
7. Tekan **Tulis ke USB…**, periksa model dan isi USB, ketik nama modelnya, lalu masukkan password administrator.
8. Lepas USB, boot PC target darinya (mode UEFI), dan tunggu sampai PC mati sendiri.
9. Pasang USB di komputer ini lagi dan tekan **Baca laporan**.

**Simpan ISO…** membuat file ISO tanpa menulis USB. **Simpan profil…** menyimpan isian tanpa password.

Sesudah server menyala, masuk dengan `ssh user@alamat-IP-server` (Avahi ikut dipasang, jadi `nama-server.local` semestinya juga bisa, tetapi belum diuji). Paket yang gagal dipasang disebut di pesan selamat datang (`/etc/motd`). Tailscale hanya dipasang: jalankan `sudo tailscale up`.

## Arti STATUS di laporan

| STATUS | Arti | Tindakan |
|---|---|---|
| `BERHASIL` | Instalasi selesai | Cabut USB, nyalakan PC |
| `DIBATALKAN` | Pemeriksaan BIOS gagal, SSD tidak disentuh | Perbaiki baris `[GAGAL]` di laporan |
| `INSTALASI DIMULAI` | Instalasi berhenti di tengah jalan | Boot ulang dari USB; kalau berulang, lihat layar PC |
| `SUDAH TERPASANG` | PC sudah jadi, tidak ada yang diubah | Cabut USB, nyalakan PC |

Untuk memasang ulang server yang sudah jadi (**menghapus data**), pilih menu kedua di layar boot USB (menu ini belum diuji).

## Keamanan

- USB menghapus SSD PC apa pun yang di-boot dengannya. Simpan atau hapus setelah dipakai.
- ISO dan USB memuat **hash password** server dan kunci publik SSH. Jaga seperti password.
- ISO sementara dan folder kerja dibuat di `~/.cache/usb-server-installer` dengan mode 0600/0700, dihapus setelah selesai, dan sisa dari aplikasi yang crash dibersihkan saat aplikasi dibuka lagi.
- Helper memeriksa ulang sendiri targetnya: hanya disk USB utuh yang serial dan ukurannya sama dengan yang dipilih, bukan disk sistem. ISO harus milik user yang memanggil.

## Batasan

- Linux saja, Ubuntu Server 26.04 amd64, UEFI, satu SSD. Tanpa RAID, Wi-Fi, atau IP statis.
- Penulisan yang dibatalkan atau gagal di tengah membuat USB belum bisa dipakai; tulis ulang.
- Kalau aplikasi crash saat **Simpan ISO**, file `.iso.part` bisa tertinggal di folder tujuan. File itu memuat hash password; hapus sendiri.
- **Belum diuji di perangkat fisik.** Penulisan USB dan instalasi hanya diuji di QEMU dengan disk virtual.
- Alur tombol **Tulis ke USB** sampai dialog password di desktop belum diuji utuh: helper diuji lewat `pkexec` memakai program uji di server VM, antarmuka diuji terpisah.

## Menjalankan tes

```sh
go test ./...
UBUNTU_ISO=/path/ubuntu-26.04-live-server-amd64.iso go test ./internal/iso
test/vm.sh /path/ubuntu-26.04-live-server-amd64.iso
```

`test/vm.sh` memakai QEMU/OVMF di dalam container Docker. Butuh Docker, `/dev/kvm`, koneksi internet, sekitar 30 GB di `~/.cache/usb-vm-test`, RAM kosong 4 GB, dan `python3` dengan Pillow. Instalasi penuh sekitar 20 menit.
