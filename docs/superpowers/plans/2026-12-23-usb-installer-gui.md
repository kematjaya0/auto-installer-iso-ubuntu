# USB Server Installer Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Aplikasi desktop Linux satu jendela yang membuat dan menulis USB autoinstall Ubuntu Server 26.04.

**Architecture:** Paket Go kecil di `internal/` memegang semua logika dan bisa diuji tanpa UI. Wails hanya mengikatnya ke HTML/CSS/JS. Penulisan disk ada di binary terpisah `usb-writer` yang dijalankan lewat `pkexec` dan memeriksa ulang targetnya sendiri.

**Tech Stack:** Go 1.27.5, Wails v2.17.4 (tag `webkit2_41`), JS tanpa framework, `gopkg.in/yaml.v3`, `golang.org/x/sys/unix`, xorriso, mkfs.vfat, openssl, udisksctl, pkexec.

**Spec:** `docs/superpowers/specs/2026-12-23-usb-installer-gui-design.md`

**Referensi teruji:** `~/Downloads/kematjaya-server-2/buat-iso.sh` dan `cek-bios.sh` (disebut "referensi" di bawah).

## Global Constraints

- Linux saja; ISO Ubuntu Server 26.04 amd64; target UEFI dengan satu SSD.
- UI berjalan sebagai user biasa; hanya `usb-writer` yang root.
- Password dan hash-nya tidak pernah masuk profil, log, argumen proses, atau pesan error.
- Hanya disk dengan `type=disk` dan `tran=usb` yang boleh ditampilkan atau ditulis.
- File ISO hasil dan file sementara memakai mode 0600.
- Teks UI dan pesan error berbahasa Indonesia.
- Partisi: `/boot/efi` 1G, `/boot` 2G, sisanya LVM. `MIN_GB = 4 + root + swap + var`.
- Tidak ada pengujian otomatis yang menulis ke perangkat nyata; pakai loop file atau VM.

## Review Focus

1. Password berisi `'`, `"`, `:`, `$`, spasi, atau huruf non-ASCII: harus tetap bisa dipakai login (Task 2).
2. USB dicabut dan diganti di antara memilih dan menulis: ditolak, tidak ada byte yang ditulis (Task 5).
3. USB lebih kecil dari ISO, atau ruang disk habis saat membuat ISO: pesan jelas, tidak ada ISO setengah jadi yang tertinggal (Task 3, 5).
4. Profil merujuk kunci SSH yang sudah tidak ada, atau JSON rusak: profil ditolak dengan pesan, isi form tidak hilang (Task 6).
5. Dialog pkexec dibatalkan, atau proses tulis dibatalkan: UI kembali siap; kalau penulisan sempat dimulai, USB dinyatakan belum bisa dipakai (Task 5, 7).

---

### Task 1: Proyek dan validasi konfigurasi

**Files:** Create `go.mod`, `.gitignore`, `internal/config/config.go`; Test `internal/config/config_test.go`

**Interfaces — Produces:**
```go
type Config struct {
  Hostname, Username, Timezone string
  Password     string `json:"-"`
  SSHKeyPath   string
  SSHPassword  bool
  RootGB, SwapGB, VarGB int
  Docker, Tailscale     bool
  ExtraPackages         []string
}
func Default() Config            // Asia/Jakarta, 50/8/350, Docker true
func (c Config) Validate() error // errors.Join, satu pesan per kolom
func (c Config) MinSSDGB() int
```

- [ ] **Step 1:** Pasang Go 1.27.5 ke `~/.local/go` (SHA256 `174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91`). Minta user menjalankan `sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev`. `git init`, `go mod init usb-server-installer`, abaikan `build/bin/`, `*.iso`.
- [ ] **Step 2: Tulis tes tabel `TestValidate`** — tiap baris mengubah satu kolom dari konfigurasi sah:
  - Hostname: `kematjaya-server-2` sah; `""`, `-a`, `a_b`, 64 huruf ditolak.
  - Username: `kematjaya` sah; `root`, `1abc`, `A b` ditolak.
  - Password kosong ditolak. Timezone `Mars/X` ditolak (`time.LoadLocation`).
  - Tanpa kunci dan `SSHPassword=false` ditolak; tanpa kunci dan `true` sah.
  - `RootGB` < 20, `VarGB` < 20, `SwapGB` < 0 ditolak; `SwapGB` 0 sah.
  - ExtraPackages: `htop` sah; `htop; rm -rf /` ditolak (`^[a-z0-9][a-z0-9+.-]+$`).
  - `Default().MinSSDGB() == 412`.
- [ ] **Step 3:** `go test ./internal/config` → FAIL, lalu implementasikan → PASS.
- [ ] **Step 4:** Commit `feat: validasi konfigurasi server`.

### Task 2: Pembuatan autoinstall

**Files:** Create `internal/autoinstall/autoinstall.go`, `internal/autoinstall/assets/cek-bios.sh`, `assets/grub.cfg`; Test `autoinstall_test.go`

**Interfaces — Consumes:** `config.Config`. **Produces:**
```go
type Files struct{ Autoinstall, GrubCfg, CekBios []byte }
func HashPassword(pw string) (string, error)          // openssl passwd -6 -stdin
func Render(c config.Config, hash, pubKey string) (Files, error)
```

- [ ] **Step 1:** Salin `cek-bios.sh` dan grub.cfg dari referensi. `MIN_GB=412` menjadi `MIN_GB=@MIN_GB@`; judul menu memakai `@HOST@`. VG bernama `vg-server`.
- [ ] **Step 2: Tulis tes** yang mem-parse YAML hasil, bukan membandingkan teks:
  - `TestRenderStorage`: root 50G, swap 8G, var 350G, match `ssd: true, size: largest`; `SwapGB=0` menghapus lv, format, dan mount swap.
  - `TestRenderSSH`: `allow-pw` mengikuti `SSHPassword`; kunci persis satu entri.
  - `TestRenderPackages`: Docker false → tidak ada `docker.io` dan daemon.json; Tailscale true → memakai `https://pkgs.tailscale.com/stable/ubuntu/resolute.noarmor.gpg` dan `resolute.tailscale-keyring.list`; kegagalan paket tidak menggagalkan instalasi.
  - `TestRenderGuards`: urutan early-commands: cek tag `selesai`, lalu cek-bios; late-commands terakhir menulis `BERHASIL`; `shutdown: poweroff`.
  - `TestHashPassword`: untuk `122333`, `a'b"c:$d e`, `sandi-é`, hash cocok dengan `openssl passwd -6 -salt <salt> -stdin`.
  - `TestCekBiosMin`: `MIN_GB=412`, tidak ada `@` placeholder tersisa, `sh -n` lolos.
- [ ] **Step 3:** FAIL → implementasi dengan struct + `yaml.Marshal` → PASS.
- [ ] **Step 4:** Commit `feat: buat konfigurasi autoinstall`.

### Task 3: Pembuatan ISO

**Files:** Create `internal/iso/checksum.go`, `internal/iso/build.go`; Test `iso_test.go`

**Interfaces — Consumes:** `autoinstall.Files`. **Produces:**
```go
type Progress func(stage string, done, total int64)
var ErrChecksum, ErrUnknownISO error
func Verify(ctx context.Context, isoPath, sumsURL string, p Progress) error
func Build(ctx context.Context, src, out string, f autoinstall.Files, p Progress) (sha256 string, err error)
```

- [ ] **Step 1: Tulis tes** dengan `httptest` dan ISO kecil buatan xorriso:
  - `TestVerify`: cocok → nil; satu byte berubah → `ErrChecksum`; nama tidak terdaftar → `ErrUnknownISO`; server 500 → error lain.
  - `TestBuildRefusesExisting`: `out` sudah ada → error, isinya tidak berubah.
  - `TestBuildCleansUp`: xorriso gagal, context dibatalkan, atau ruang kurang → `out` dan file sementara tidak ada.
  - `TestBuildReal` (dilewati tanpa env `UBUNTU_ISO`): hasil memuat `/autoinstall.yaml`, `/cek-bios.sh`, grub.cfg baru, `md5sum.txt` yang sesuai, El Torito BIOS+UEFI, partisi GPT ketiga berlabel `LAPORAN` 40 MiB, mode 0600.
- [ ] **Step 2:** FAIL → implementasi: argumen xorriso sama dengan referensi, tulis ke `out + ".part"` lalu rename; cek ruang kosong ≥ ukuran ISO + 100 MiB lebih dulu → PASS, termasuk dengan `UBUNTU_ISO`.
- [ ] **Step 3:** Commit `feat: verifikasi dan pembuatan ISO`.

### Task 4: Daftar USB

**Files:** Create `internal/device/device.go`; Test `device_test.go`, `testdata/lsblk.json`

**Interfaces — Produces:**
```go
type Device struct {
  Path, Model, Serial string; Size int64
  Labels, Mounts, PartPaths []string
}
func Parse(lsblkJSON []byte) ([]Device, error)
func List(ctx context.Context) ([]Device, error)
func Contents(d Device) []string   // maks. 20 nama teratas dari partisi yang ter-mount
```
Perintah: `lsblk -J -b -o PATH,SIZE,TYPE,TRAN,RM,RO,MODEL,SERIAL,LABEL,MOUNTPOINTS` (hasil bersarang lewat `children` atau datar; dukung keduanya).

- [ ] **Step 1: Tulis `TestParse`** dengan fixture berisi SSD SATA, NVMe, USB Cruzer Blade, USB read-only, USB ukuran 0, dan disk USB yang memuat `/`: hanya Cruzer Blade yang keluar, dengan label `UBUNTU 24_0`; `null` di `mountpoints` diabaikan.
- [ ] **Step 2:** FAIL → implementasi → PASS. Commit `feat: daftar perangkat USB`.

### Task 5: Helper penulis USB

**Files:** Create `internal/writer/writer.go`, `cmd/usb-writer/main.go`, `internal/writer/client.go`; Test `writer_test.go`, `client_test.go`

**Interfaces — Consumes:** `device.List`. **Produces:**
```go
type Request struct{ Device, Serial string; Size int64; ISO, SHA256 string }
func Check(r Request, devs []device.Device) error      // identitas, ukuran, bukan disk sistem
func Copy(ctx context.Context, dst *os.File, src io.Reader, size int64, sha string, p iso.Progress) error
func Run(ctx context.Context, helper string, r Request, p iso.Progress) error  // pkexec
var ErrCancelled, ErrTargetChanged, ErrTooSmall, ErrVerify, ErrIncomplete error
```
Helper menerima `Request` sebagai JSON di stdin dan mengirim satu JSON per baris di stdout: `{"stage":"write|verify|done|error","done":N,"total":N,"code":"..."}`. Stdin yang tertutup berarti batal, karena UI tidak bisa menghentikan proses root.

- [ ] **Step 1: Tulis tes**
  - `TestCheck`: serial beda, ukuran beda, atau perangkat hilang → `ErrTargetChanged`; ISO lebih besar → `ErrTooSmall`; ISO bukan file biasa → error.
  - `TestCopy` ke file biasa: isi identik; sha salah → `ErrVerify`; context batal → `ErrIncomplete`.
  - `TestRun` dengan helper palsu: exit 126 → `ErrCancelled`; progres diteruskan; mati tanpa `done` → `ErrIncomplete`.
- [ ] **Step 2:** FAIL → implementasi: helper memanggil `device.List` sendiri, unmount partisi target, membuka perangkat dengan `O_EXCL`, menulis blok 4 MiB, `fsync`, `BLKFLSBUF`, membaca ulang untuk SHA256, lalu `BLKRRPART`. Fd tetap terbuka sampai verifikasi selesai → PASS.
- [ ] **Step 3:** Commit `feat: helper penulis USB`.

### Task 6: Profil dan laporan

**Files:** Create `internal/profile/profile.go`, `internal/report/report.go`; Test `profile_test.go`, `report_test.go`

**Interfaces — Produces:**
```go
func Save(path string, c config.Config) error
func Load(path string) (config.Config, error)
type Report struct{ Status, Text string }
func Parse(b []byte) Report
func Read(ctx context.Context) (Report, error)  // cari LABEL=LAPORAN, mount via udisksctl, baca, unmount bila tadi belum ter-mount
```

- [ ] **Step 1: Tulis tes:** simpan-muat menghasilkan konfigurasi sama tanpa password; file tidak memuat teks `password` atau nilainya; JSON rusak, kolom tak dikenal, dan kunci SSH yang hilang → error yang menyebut penyebabnya. `Parse` membuang `\r` dan mengenali keempat status di referensi (`BERHASIL`, `DIBATALKAN`, `INSTALASI DIMULAI`, `SUDAH TERPASANG`).
- [ ] **Step 2:** FAIL → implementasi → PASS. Commit `feat: profil dan pembaca laporan`.

### Task 7: Jendela Wails

**Files:** Create `main.go`, `app.go`, `wails.json`, `frontend/index.html`, `frontend/style.css`, `frontend/main.js`; Test `app_test.go`

**Interfaces — Consumes:** semua di atas. **Produces** (dipanggil JS): `Defaults`, `PickISO`, `VerifyISO`, `ListDevices`, `ListSSHKeys` (`~/.ssh/*.pub`), `Validate`, `SaveISO`, `WriteUSB(cfg, isoPath, device, konfirmasi)`, `Cancel`, `SaveProfile`, `LoadProfile`, `ReadReport`. Event progres: `progress {stage, done, total}`.

- [ ] **Step 1: Tulis tes** dengan fungsi build/write tiruan: konfirmasi harus sama persis dengan model USB (`Cruzer Blade`), kalau tidak helper tidak dipanggil; pekerjaan kedua saat satu berjalan ditolak; `ErrCancelled` mengembalikan status siap; ISO sementara dihapus setelah sukses, gagal, atau batal.
- [ ] **Step 2:** FAIL → implementasi `app.go` → PASS.
- [ ] **Step 3:** Buat UI sesuai sketsa: ISO, USB, Server, SSH, Disk, Paket, Profil, lalu `Simpan ISO` dan `Tulis ke USB`. Kesalahan tampil di samping kolomnya. Dialog tulis menampilkan model, ukuran, label, dan isi USB. Semua kontrol berlabel dan bisa dipakai lewat keyboard; ikut tema terang/gelap. Kalau batal atau gagal setelah mulai menulis: "USB belum bisa dipakai, tulis ulang."
- [ ] **Step 4:** `wails build -tags webkit2_41` berhasil; jalankan dan ambil screenshot jendela terang, gelap, dan dialog konfirmasi.
- [ ] **Step 5:** Commit `feat: antarmuka Wails`.

### Task 8: Uji menyeluruh dan pemasangan

**Files:** Create `test/vm.sh`, `packaging/usb-server-installer.desktop`, `packaging/install.sh`, `README.md`

- [ ] **Step 1:** `test/vm.sh <iso>` menjalankan QEMU/OVMF di container sementara dengan SSD virtual, seperti uji referensi: instalasi penuh, login SSH, partisi, Docker, Tailscale terpasang; lalu boot ulang dari USB dan data tetap ada; mode Legacy dan SSD kecil ditolak.
- [ ] **Step 2:** Jalankan dengan ISO dari aplikasi, password `a'b"c:$d e`, dan `SwapGB=0`. Semua pemeriksaan lolos, termasuk `sudo` dengan password itu.
- [ ] **Step 3:** `install.sh` memasang UI ke `/usr/local/bin`, helper ke `/usr/local/libexec/usb-writer` (root, 0755), dan file desktop. UI hanya menjalankan helper dari jalur itu.
- [ ] **Step 4:** Dengan izin user, tulis USB nyata lewat UI dan cocokkan verifikasinya.
- [ ] **Step 5:** README berisi kebutuhan, pemasangan, cara pakai, dan batasan. Commit `docs: pemasangan dan pengujian`.
