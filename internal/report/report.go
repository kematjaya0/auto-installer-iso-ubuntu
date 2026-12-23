// Package report membaca laporan cek-bios dari partisi LAPORAN di USB installer.
package report

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// Report adalah isi laporan-bios.txt. Status kosong berarti tidak dikenal.
type Report struct{ Status, Text string }

// Status yang ditulis autoinstall lewat cek-bios.sh.
const (
	StatusSuccess   = "BERHASIL"
	StatusCancelled = "DIBATALKAN"
	StatusStarted   = "INSTALASI DIMULAI"
	StatusInstalled = "SUDAH TERPASANG"
)

var (
	ErrNotFound      = errors.New("partisi LAPORAN tidak ditemukan, pasang USB installer lalu coba lagi")
	ErrMultiple      = errors.New("ada lebih dari satu partisi LAPORAN, cabut salah satu USB installer")
	ErrNoReport      = errors.New("laporan belum ada, kemungkinan PC belum boot dari USB installer")
	ErrNotAuthorized = errors.New("tidak diizinkan membuka USB, jalankan dari sesi desktop di komputer ini")
	// ErrUnmount disertai Report yang tetap terisi.
	ErrUnmount = errors.New("laporan terbaca, tetapi partisi LAPORAN gagal dilepas; lepas lewat pengelola file sebelum mencabut USB")
)

const (
	maxBytes   = 64 << 10
	fileName   = "laporan-bios.txt"
	label      = "LAPORAN"
	udisksctl  = "/usr/bin/udisksctl"
	cmdTimeout = 30 * time.Second
)

var statuses = []string{StatusSuccess, StatusCancelled, StatusStarted, StatusInstalled}

// run diganti di tes.
var run = execCommand

func execCommand(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// Parse membersihkan laporan dan mengambil status dari baris STATUS pertama.
func Parse(b []byte) Report {
	text := clean(string(b[:min(len(b), maxBytes)]))
	// Penggantian byte rusak bisa memperpanjang teks.
	if len(text) > maxBytes {
		n := maxBytes
		for !utf8.RuneStart(text[n]) {
			n--
		}
		text = text[:n]
	}
	return Report{Status: status(text), Text: text}
}

// clean membuang BOM, \r, dan karakter kontrol atau format selain \n dan tab.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

func status(text string) string {
	for line := range strings.SplitSeq(text, "\n") {
		value, ok := strings.CutPrefix(line, "STATUS:")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		for _, s := range statuses {
			// Keterangan sesudah status dipisah koma atau titik.
			rest, ok := strings.CutPrefix(value, s)
			if ok && (rest == "" || rest[0] == ',' || rest[0] == '.') {
				return s
			}
		}
		return ""
	}
	return ""
}

type lsblkNode struct {
	Path, Type, Tran, Fstype, Label *string
	Mountpoints                     []*string
	Children                        []lsblkNode
}

type partition struct{ path, mount string }

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func lsblkPath() (string, error) {
	for _, p := range []string{"/usr/bin/lsblk", "/bin/lsblk"} {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", errors.New("lsblk tidak ditemukan di /usr/bin atau /bin")
}

// find mengembalikan satu-satunya partisi vfat berlabel LAPORAN di disk USB.
func find(ctx context.Context) (partition, error) {
	var none partition
	bin, err := lsblkPath()
	if err != nil {
		return none, err
	}
	stdout, stderr, err := run(ctx, bin, "-J", "--tree=PATH", "-o", "PATH,TYPE,TRAN,FSTYPE,LABEL,MOUNTPOINTS")
	if err != nil {
		return none, commandError(ctx, "membaca daftar perangkat", stderr, err)
	}
	var out struct{ Blockdevices []lsblkNode }
	if err := json.Unmarshal(stdout, &out); err != nil {
		return none, fmt.Errorf("keluaran lsblk rusak: %w", err)
	}

	found := map[string]partition{}
	var walk func(nodes []lsblkNode, usb bool)
	walk = func(nodes []lsblkNode, usb bool) {
		for _, n := range nodes {
			// Hanya disk yang punya TRAN pasti; partisi mewarisinya.
			onUSB := usb || str(n.Type) == "disk" && str(n.Tran) == "usb"
			if onUSB && str(n.Type) == "part" && str(n.Fstype) == "vfat" && str(n.Label) == label {
				p := partition{path: str(n.Path)}
				for _, m := range n.Mountpoints {
					if filepath.IsAbs(str(m)) {
						p.mount = *m
						break
					}
				}
				found[p.path] = p
			}
			walk(n.Children, onUSB)
		}
	}
	walk(out.Blockdevices, false)

	switch len(found) {
	case 0:
		return none, ErrNotFound
	case 1:
		for _, p := range found {
			return p, nil
		}
	}
	return none, ErrMultiple
}

// Read membaca laporan dari USB installer. Partisi yang sudah ter-mount dibiarkan;
// yang di-mount di sini selalu dilepas lagi.
func Read(ctx context.Context) (r Report, err error) {
	part, err := find(ctx)
	if err != nil {
		return Report{}, err
	}
	if part.mount == "" {
		dev := part.path
		mounted, mountErr := mount(ctx, dev)
		if mountErr != nil {
			return Report{}, mountErr
		}
		if mounted {
			defer func() {
				// Error baca lebih penting daripada error unmount.
				if unmount(ctx, dev) != nil && err == nil {
					err = ErrUnmount
				}
			}()
		}
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
		// Mount point diambil dari lsblk, bukan dari teks udisksctl.
		if part, err = find(ctx); err != nil {
			return Report{}, err
		}
		if part.path != dev || part.mount == "" {
			return Report{}, errors.New("partisi LAPORAN tidak ter-mount, coba cabut dan pasang lagi USB")
		}
	}
	return readFile(part.mount)
}

// mount melaporkan true kalau partisi di-mount oleh kita.
func mount(ctx context.Context, dev string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Tidak ikut dibatalkan: klien yang dibunuh di tengah jalan tidak bisa
	// memastikan apakah udisks sudah me-mount.
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cmdTimeout)
	defer cancel()
	_, stderr, err := run(mctx, udisksctl, "mount", "-b", dev, "--no-user-interaction", "-o", "ro")
	switch {
	case err == nil:
		return true, nil
	case bytes.Contains(stderr, []byte("AlreadyMounted")): // keduluan automounter
		return false, nil
	case bytes.Contains(stderr, []byte("NotAuthorized")):
		return false, ErrNotAuthorized
	}
	if mctx.Err() != nil {
		// Hasilnya tidak pasti, coba lepas.
		_ = unmount(ctx, dev)
	}
	return false, commandError(mctx, "membuka partisi LAPORAN", stderr, err)
}

// unmount tetap berjalan walau ctx sudah batal.
func unmount(ctx context.Context, dev string) error {
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cmdTimeout)
	defer cancel()
	_, _, err := run(uctx, udisksctl, "unmount", "-b", dev, "--no-user-interaction")
	return err
}

func commandError(ctx context.Context, action string, stderr []byte, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s dihentikan: %w", action, ctx.Err())
	}
	msg := strings.Join(strings.Fields(clean(string(stderr))), " ")
	return fmt.Errorf("%s gagal: %w: %s", action, err, msg)
}

func readFile(dir string) (Report, error) {
	const notRegular = fileName + " di USB bukan file biasa"
	// O_NOFOLLOW menolak symlink; O_NONBLOCK supaya FIFO tidak menggantung.
	f, err := os.OpenFile(filepath.Join(dir, fileName), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Report{}, ErrNoReport
	case errors.Is(err, syscall.ELOOP):
		return Report{}, errors.New(notRegular)
	case err != nil:
		return Report{}, fmt.Errorf("membuka %s gagal: %w", fileName, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Report{}, fmt.Errorf("membaca %s gagal: %w", fileName, err)
	}
	if !info.Mode().IsRegular() {
		return Report{}, errors.New(notRegular)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return Report{}, fmt.Errorf("membaca %s gagal: %w", fileName, err)
	}
	return Parse(data), nil
}
