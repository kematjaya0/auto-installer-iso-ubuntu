# Desain: aplikasi pembuat USB Ubuntu Server otomatis

Disetujui 2026-12-23. Linux dulu, Go + Wails.

## Tujuan
Satu jendela mirip Rufus untuk membuat USB yang memasang Ubuntu Server tanpa layar: pilih ISO dan USB, isi pengaturan server, SSH, disk, dan paket, lalu tulis.

## Cakupan versi pertama
- Linux, ISO Ubuntu Server 26.04 amd64, target UEFI dengan satu SSD.
- ISO: pilih file, cocokkan SHA256 dengan releases.ubuntu.com.
- Server: hostname, user, password, timezone.
- SSH: pilih kunci publik; login password mati secara bawaan. Tolak konfigurasi tanpa kunci dan tanpa login password.
- Disk: ukuran `/`, swap, `/var`; batas minimal SSD dihitung dari angka itu.
- Paket: Docker, Tailscale (hanya dipasang, tanpa token), paket apt tambahan.
- Profil: simpan/muat JSON tanpa password maupun hash-nya.
- Keluaran: simpan ISO, atau tulis ke USB dengan progres dan verifikasi baca ulang.
- Baca laporan dari partisi LAPORAN.

## Bukan tujuan
Windows/macOS, distro lain, RAID/multi-disk, mengubah BIOS, setup PostgreSQL HA, menyimpan token.

## Anti-tujuan
Menghapus disk yang salah. Aplikasi hanya menampilkan disk USB, menampilkan isinya, dan meminta nama perangkat diketik. Helper memeriksa ulang sendiri.

## Pendekatan
- Go + Wails (dipilih): ringan, UI HTML/CSS, mudah menangani disk dan proses.
- Python + Qt: paling cepat dibuat, distribusi lebih repot.
- Rust + Tauri: aman dan ringan, pengembangan lebih lama.

## Susunan
- UI berjalan sebagai user biasa. Penulisan USB lewat helper terpisah yang dijalankan `pkexec`.
- Helper menolak target yang bukan disk USB utuh, disk sistem, atau yang identitasnya (serial, ukuran) berubah sejak dipilih.
- Pembuatan autoinstall, grub.cfg, dan ISO dipindahkan dari `buat-iso.sh`; `cek-bios.sh` dipakai dengan batas SSD sebagai parameter. xorriso tetap dipakai.
- YAML dibuat dengan pustaka, bukan penggabungan teks, supaya input tidak bisa menyisipkan konfigurasi.

## Diserahkan ke pembuat
Tata letak rinci, nama paket Go, bentuk pesan progres.
