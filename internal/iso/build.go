package iso

import (
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"usb-server-installer/internal/autoinstall"
	"usb-server-installer/internal/tmpdir"
)

const (
	spareBytes  = 100 << 20
	reportBytes = 40 << 20
	logTail     = 2000
)

// Diganti di tes.
var (
	freeSpace = func(dir string) (uint64, error) {
		var st syscall.Statfs_t
		if err := syscall.Statfs(dir, &st); err != nil {
			return 0, err
		}
		return st.Bavail * uint64(st.Frsize), nil
	}
	// workBase ada di cache pengguna, bukan /tmp: folder kerja memuat hash
	// password dan sisanya harus bisa disapu (lihat package tmpdir).
	workBase = func() (string, error) {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		return tmpdir.Base(cache), nil
	}
	renameNoReplace = func(from, to string) error {
		return unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	}
)

// Hash password tidak boleh ikut di pesan error.
var hashRe = regexp.MustCompile(`\$[0-9a-z]{1,2}\$\S+`)

// Build menyalin src menjadi out dengan isi f dan partisi FAT32 LAPORAN, lalu
// mengembalikan SHA256 out. File yang sudah ada tidak pernah ditimpa. p boleh nil.
func Build(ctx context.Context, src, out string, f autoinstall.Files, p Progress) (sha256 string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(f.Autoinstall) == 0 || len(f.GrubCfg) == 0 || len(f.CekBios) == 0 {
		return "", errors.New("isi autoinstall belum lengkap")
	}
	if p == nil {
		p = func(string, int64, int64) {}
	}
	// Path absolut tidak bisa dibaca xorriso atau mkfs.vfat sebagai opsi.
	if src, err = filepath.Abs(src); err != nil {
		return "", err
	}
	if out == "" {
		return "", errors.New("nama file ISO hasil belum diisi")
	}
	if out, err = filepath.Abs(out); err != nil {
		return "", err
	}

	srcInfo, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("file ISO asli tidak bisa dibaca: %w", err)
	}
	if !srcInfo.Mode().IsRegular() {
		return "", fmt.Errorf("%s bukan file ISO", src)
	}
	if info, err := os.Stat(out); err == nil && os.SameFile(info, srcInfo) {
		return "", errors.New("ISO asli dan ISO hasil adalah file yang sama, pilih nama hasil lain")
	}
	if _, err := os.Lstat(out); err == nil {
		return "", errExists(out)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("memeriksa %s: %w", out, err)
	}
	if err := checkSpace(filepath.Dir(out), srcInfo.Size()); err != nil {
		return "", err
	}

	xorriso, err := findTool("xorriso")
	if err != nil {
		return "", err
	}
	mkfs, err := findTool("mkfs.vfat")
	if err != nil {
		return "", err
	}

	// O_EXCL memastikan .part ini buatan kita, jadi aman dihapus.
	part := out + ".part"
	partFile, err := os.OpenFile(part, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("file sementara %s sudah ada (mungkin sisa proses yang terhenti atau masih berjalan), hapus atau pindahkan dulu", part)
	}
	if err != nil {
		return "", fmt.Errorf("membuat file di folder tujuan: %w", err)
	}
	defer partFile.Close()
	partInfo, err := partFile.Stat()
	if err != nil {
		os.Remove(part)
		return "", err
	}
	published := false
	defer func() {
		if !published && isSame(part, partInfo) {
			os.Remove(part)
		}
	}()

	base, err := workBase()
	if err != nil {
		return "", fmt.Errorf("membuat folder sementara: %w", err)
	}
	work, release, err := tmpdir.Create(base, "usb-iso-*")
	if err != nil {
		return "", fmt.Errorf("membuat folder sementara: %w", err)
	}
	defer release()
	if work, err = filepath.Abs(work); err != nil {
		return "", err
	}

	if err := prepare(ctx, xorriso, mkfs, src, work, f); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}

	// Progres diperkirakan dari ukuran .part, bukan dari log xorriso.
	total := srcInfo.Size() + reportBytes
	p("build", 0, total)
	in := func(name string) string { return filepath.Join(work, name) }
	err = runTool(ctx, work, func() {
		if info, err := partFile.Stat(); err == nil {
			p("build", min(info.Size(), total-1), total)
		}
	}, xorriso,
		// -no_rc harus pertama: ~/.xorrisorc tidak boleh mengubah hasil.
		// Awalan stdio: mencegah path dibaca sebagai drive optik.
		"-no_rc", "-indev", "stdio:"+src, "-outdev", "stdio:"+part,
		"-map", in("autoinstall.yaml"), "/autoinstall.yaml",
		"-map", in("cek-bios.sh"), "/cek-bios.sh",
		"-map", in("grub.cfg"), "/boot/grub/grub.cfg",
		"-map", in("md5sum.txt"), "/md5sum.txt",
		"-chmod", "0444", "/autoinstall.yaml", "/boot/grub/grub.cfg", "/md5sum.txt", "--",
		"-chmod", "0755", "/cek-bios.sh", "--",
		"-boot_image", "any", "replay",
		"-append_partition", "3", "0x0c", in("laporan.img"))
	if err != nil {
		return "", err
	}
	p("build", total, total)

	if !isSame(part, partInfo) {
		return "", fmt.Errorf("file sementara %s diganti pihak lain selagi dibuat", part)
	}
	if err := partFile.Sync(); err != nil {
		return "", fmt.Errorf("menyimpan ISO: %w", err)
	}
	info, err := partFile.Stat()
	if err != nil {
		return "", err
	}
	sum, err := hashReader(ctx, partFile, info.Size(), "checksum", p)
	if err != nil {
		return "", err
	}
	if err := publish(part, out); err != nil {
		return "", err
	}
	published = true
	return sum, nil
}

func errExists(out string) error {
	return fmt.Errorf("%s sudah ada, hapus atau pindahkan dulu", out)
}

func isSame(path string, info fs.FileInfo) bool {
	now, err := os.Lstat(path)
	return err == nil && os.SameFile(now, info)
}

func checkSpace(dir string, isoSize int64) error {
	free, err := freeSpace(dir)
	if err != nil {
		return fmt.Errorf("memeriksa ruang kosong di %s: %w", dir, err)
	}
	need := uint64(isoSize) + spareBytes
	if free < need {
		return fmt.Errorf("ruang disk di %s tidak cukup: butuh %d MiB, tersedia %d MiB",
			dir, (need+1<<20-1)>>20, free>>20)
	}
	return nil
}

// findTool juga mencari di sbin, yang sering tidak ada di PATH user biasa.
func findTool(name string) (string, error) {
	for _, candidate := range []string{name, "/usr/sbin/" + name, "/sbin/" + name} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s belum terpasang", name)
}

// prepare menulis semua file yang akan dimasukkan ke ISO ke folder work.
func prepare(ctx context.Context, xorriso, mkfs, src, work string, f autoinstall.Files) error {
	in := func(name string) string { return filepath.Join(work, name) }
	err := runTool(ctx, work, nil, xorriso, "-no_rc", "-osirrox", "on",
		"-indev", "stdio:"+src, "-extract", "/md5sum.txt", in("md5.asli"))
	if err != nil {
		return fmt.Errorf("membaca md5sum.txt dari ISO asli (pastikan itu ISO Ubuntu Server): %w", err)
	}
	original, err := os.ReadFile(in("md5.asli"))
	if err != nil {
		return fmt.Errorf("membaca md5sum.txt dari ISO asli: %w", err)
	}

	for name, data := range map[string][]byte{
		"autoinstall.yaml": f.Autoinstall,
		"cek-bios.sh":      f.CekBios,
		"grub.cfg":         f.GrubCfg,
		"md5sum.txt":       updateMD5(original, f.GrubCfg),
		"laporan.img":      nil,
	} {
		if err := os.WriteFile(in(name), data, 0o600); err != nil {
			return fmt.Errorf("menulis file sementara: %w", err)
		}
	}
	if err := os.Truncate(in("laporan.img"), reportBytes); err != nil {
		return fmt.Errorf("menulis file sementara: %w", err)
	}
	if err := runTool(ctx, work, nil, mkfs, "-F", "32", "-n", "LAPORAN", in("laporan.img")); err != nil {
		return fmt.Errorf("membuat partisi LAPORAN: %w", err)
	}
	return nil
}

// updateMD5 mengganti baris grub.cfg, sama seperti skrip rujukan.
func updateMD5(original, grubCfg []byte) []byte {
	var b strings.Builder
	for _, line := range strings.SplitAfter(string(original), "\n") {
		trimmed := strings.TrimSuffix(line, "\n")
		if line == "" || strings.HasSuffix(trimmed, " ./boot/grub/grub.cfg") {
			continue
		}
		b.WriteString(trimmed + "\n")
	}
	fmt.Fprintf(&b, "%x  ./boot/grub/grub.cfg\n", md5.Sum(grubCfg))
	return []byte(b.String())
}

// runTool menjalankan program tanpa shell dan baru kembali setelah prosesnya
// berhenti, termasuk saat ctx dibatalkan. tick, kalau ada, dipanggil berkala.
func runTool(ctx context.Context, work string, tick func(), path string, args ...string) error {
	log, err := os.CreateTemp(work, "log-*")
	if err != nil {
		return fmt.Errorf("membuat file sementara: %w", err)
	}
	defer log.Close()

	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("menjalankan %s: %w", filepath.Base(path), err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return fmt.Errorf("%s gagal: %w\n%s", filepath.Base(path), err, tail(log))
			}
			return nil
		case <-ticker.C:
			if tick != nil {
				tick()
			}
		}
	}
}

// tail mengembalikan akhir log dengan hash password disamarkan.
func tail(log *os.File) string {
	info, err := log.Stat()
	if err != nil {
		return ""
	}
	start := max(info.Size()-logTail, 0)
	data, err := io.ReadAll(io.NewSectionReader(log, start, logTail))
	if err != nil {
		return ""
	}
	// Disamarkan sebelum dipotong per baris; baris pertama yang terpotong dibuang.
	text := string(data)
	if start > 0 {
		_, text, _ = strings.Cut(text, "\n")
	}
	return strings.TrimSpace(hashRe.ReplaceAllString(text, "[disembunyikan]"))
}

// publish memindahkan part ke out tanpa pernah menimpa out.
func publish(part, out string) error {
	err := renameNoReplace(part, out)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrExist):
		return errExists(out)
	}
	// Sebagian sistem file (FUSE, jaringan) tidak mendukung RENAME_NOREPLACE:
	// klaim dulu namanya dengan O_EXCL, lalu timpa file kosong milik sendiri itu.
	claim, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return errExists(out)
	}
	if err != nil {
		return fmt.Errorf("menyimpan %s: %w", out, err)
	}
	claim.Close()
	if err := os.Rename(part, out); err != nil {
		os.Remove(out)
		return fmt.Errorf("menyimpan %s: %w", out, err)
	}
	return nil
}
