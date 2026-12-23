// Package writer menulis ISO ke USB. Penulisannya dijalankan helper usb-writer
// sebagai root (Serve); UI memakainya lewat Run.
package writer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"

	"usb-server-installer/internal/device"
	"usb-server-installer/internal/iso"
)

// Request adalah permintaan tulis yang dikirim UI ke helper.
type Request struct {
	Device, Serial string
	Size           int64
	ISO, SHA256    string
}

// ErrVerify dan ErrIncomplete berarti isi USB sudah berubah; error lain tidak.
var (
	ErrCancelled     = errors.New("dibatalkan, USB belum diubah")
	ErrTargetChanged = errors.New("USB yang dipilih berubah atau tidak ditemukan, pilih ulang")
	ErrTooSmall      = errors.New("USB terlalu kecil untuk ISO ini")
	ErrVerify        = errors.New("verifikasi gagal: hasil tulis tidak sama dengan ISO, USB belum bisa dipakai, tulis ulang")
	ErrIncomplete    = errors.New("penulisan tidak selesai, USB belum bisa dipakai, tulis ulang")
)

const blockSize = 4 << 20

// Diperkecil di tes.
var syncEvery int64 = 64 << 20

var devicePath = regexp.MustCompile(`^/dev/sd[a-z]+$`)

// validate memeriksa bentuk Request tanpa menyentuh berkas atau perangkat.
func (r Request) validate() error {
	switch {
	case !devicePath.MatchString(r.Device):
		return fmt.Errorf("%w: %q bukan disk USB utuh", ErrTargetChanged, r.Device)
	case r.Size <= 0:
		return errors.New("ukuran perangkat tidak sah")
	case !filepath.IsAbs(r.ISO) || strings.ContainsRune(r.ISO, 0):
		return errors.New("path ISO harus absolut")
	}
	return checkSHA(r.SHA256)
}

func checkSHA(sha string) error {
	if raw, err := hex.DecodeString(sha); err != nil || len(raw) != sha256.Size {
		return errors.New("SHA256 harus 64 digit heksadesimal")
	}
	return nil
}

// Check memastikan target masih perangkat yang dipilih dan ISO-nya muat. devs
// harus hasil device.List, yang sudah membuang disk sistem dan disk bukan USB.
func Check(r Request, devs []device.Device) error {
	if err := r.validate(); err != nil {
		return err
	}
	if _, err := find(r, devs); err != nil {
		return err
	}
	info, err := os.Lstat(r.ISO)
	if err != nil {
		return fmt.Errorf("file ISO tidak bisa dibaca: %w", err)
	}
	return checkISO(info, r.Size)
}

func find(r Request, devs []device.Device) (device.Device, error) {
	for _, d := range devs {
		if d.Path == r.Device && d.Serial == r.Serial && d.Size == r.Size {
			return d, nil
		}
	}
	return device.Device{}, ErrTargetChanged
}

func checkISO(info fs.FileInfo, deviceSize int64) error {
	switch {
	case !info.Mode().IsRegular():
		return errors.New("ISO bukan file biasa")
	case info.Size() == 0:
		return errors.New("file ISO kosong")
	case info.Size() > deviceSize:
		return ErrTooSmall
	}
	return nil
}

// disk adalah bagian dari perangkat target yang dipakai saat menulis.
type disk interface {
	io.ReaderAt
	io.WriterAt
	Datasync() error
	Sync() error
	// DropCache membuang cache supaya pembacaan berikutnya berasal dari media.
	DropCache() error
}

type fileDisk struct{ *os.File }

func (f fileDisk) Datasync() error { return unix.Fdatasync(int(f.Fd())) }

func (f fileDisk) DropCache() error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeDevice != 0 && info.Mode()&fs.ModeCharDevice == 0 {
		if err := unix.IoctlSetInt(int(f.Fd()), unix.BLKFLSBUF, 0); err != nil {
			return fmt.Errorf("BLKFLSBUF: %w", err)
		}
	}
	return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED)
}

// Copy menulis size byte dari src ke awal dst (harus dibuka baca-tulis), lalu
// membaca ulang untuk mencocokkan SHA256. Blok pertama ditulis paling akhir dan
// dibiarkan nol kalau gagal, supaya USB setengah jadi tidak bisa boot. p boleh
// nil.
func Copy(ctx context.Context, dst *os.File, src io.Reader, size int64, sha string, p iso.Progress) error {
	return copyTo(ctx, fileDisk{dst}, src, size, sha, p)
}

func copyTo(ctx context.Context, dst disk, src io.Reader, size int64, sha string, p iso.Progress) (err error) {
	if size <= 0 {
		return errors.New("file ISO kosong")
	}
	if err := checkSHA(sha); err != nil {
		return err
	}
	// Pemanggil yang perlu membedakan "belum ada yang ditulis" memeriksa ctx
	// sebelum memanggil; di sini jawabannya sengaja yang paling hati-hati.
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %w", ErrIncomplete, ctx.Err())
	}
	if p == nil {
		p = func(string, int64, int64) {}
	}

	// Blok pertama ditahan di memori sampai sisanya terbukti benar.
	first := make([]byte, min(size, blockSize))
	if _, err := io.ReadFull(src, first); err != nil {
		return coded(codeISO, fmt.Errorf("membaca file ISO: %w", err))
	}

	p("write", 0, size)
	zero := make([]byte, len(first))
	defer func() {
		if err == nil {
			return
		}
		// ErrVerify berdiri sendiri; sebab lain menjadi ErrIncomplete.
		if !errors.Is(err, ErrVerify) {
			err = fmt.Errorf("%w: %w", ErrIncomplete, err)
		}
		if zerr := writeSync(dst, zero, 0); zerr != nil {
			err = fmt.Errorf("%w (blok pertama gagal dikosongkan, jangan dipakai untuk boot: %v)", err, zerr)
		}
	}()
	if err := writeSync(dst, zero, 0); err != nil {
		return fmt.Errorf("menulis ke USB: %w", err)
	}

	got, err := writeRest(ctx, dst, src, first, size, p)
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, sha) {
		return fmt.Errorf("%w (isi file ISO tidak cocok dengan SHA256)", ErrVerify)
	}

	// Sisa isi diverifikasi selagi blok pertama masih nol.
	if err := dst.DropCache(); err != nil {
		return fmt.Errorf("membuang cache USB: %w", err)
	}
	if err := verifyRest(ctx, dst, first, size, sha, p); err != nil {
		return err
	}

	if err := writeSync(dst, first, 0); err != nil {
		return fmt.Errorf("menulis blok pertama: %w", err)
	}
	if err := dst.DropCache(); err != nil {
		return fmt.Errorf("membuang cache USB: %w", err)
	}
	back := make([]byte, len(first)) // bukan zero: itu masih dipakai pembersihan
	if err := readAt(dst, back, 0); err != nil {
		return fmt.Errorf("%w (%w)", ErrVerify, err)
	}
	if !bytes.Equal(back, first) {
		return ErrVerify
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	p("verify", size, size)
	return nil
}

func writeSync(dst disk, b []byte, off int64) error {
	if _, err := dst.WriteAt(b, off); err != nil {
		return err
	}
	return dst.Sync()
}

func readAt(dst disk, b []byte, off int64) error {
	n, err := dst.ReadAt(b, off)
	if n == len(b) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("membaca ulang USB: %w", err)
}

// writeRest menulis semua sesudah blok pertama dan mengembalikan SHA256 seluruh
// sumber.
func writeRest(ctx context.Context, dst disk, src io.Reader, first []byte, size int64, p iso.Progress) (string, error) {
	h := sha256.New()
	h.Write(first)
	buf := make([]byte, blockSize)
	var unsynced int64
	for off := int64(len(first)); off < size; {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		b := buf[:min(size-off, blockSize)]
		if _, err := io.ReadFull(src, b); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return "", errors.New("file ISO lebih pendek dari ukuran semula")
			}
			return "", fmt.Errorf("membaca file ISO: %w", err)
		}
		h.Write(b)
		if _, err := dst.WriteAt(b, off); err != nil {
			return "", fmt.Errorf("menulis ke USB: %w", err)
		}
		off += int64(len(b))
		if unsynced += int64(len(b)); unsynced >= syncEvery {
			if err := dst.Datasync(); err != nil {
				return "", fmt.Errorf("menulis ke USB: %w", err)
			}
			unsynced = 0
		}
		// Blok pertama dihitung belakangan.
		p("write", off-int64(len(first)), size)
	}
	switch n, err := io.ReadFull(src, buf[:1]); {
	case n != 0:
		return "", errors.New("file ISO lebih panjang dari ukuran semula")
	case err != io.EOF:
		return "", fmt.Errorf("membaca file ISO: %w", err)
	}
	if err := dst.Sync(); err != nil {
		return "", fmt.Errorf("menulis ke USB: %w", err)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	p("write", size, size)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifyRest menghitung SHA256 dari blok pertama di memori ditambah sisanya yang
// dibaca ulang dari USB.
func verifyRest(ctx context.Context, dst disk, first []byte, size int64, sha string, p iso.Progress) error {
	h := sha256.New()
	h.Write(first)
	buf := make([]byte, blockSize)
	p("verify", 0, size)
	for off := int64(len(first)); off < size; {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b := buf[:min(size-off, blockSize)]
		if err := readAt(dst, b, off); err != nil {
			return fmt.Errorf("%w (%w)", ErrVerify, err)
		}
		h.Write(b)
		off += int64(len(b))
		p("verify", off-int64(len(first)), size)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), sha) {
		return ErrVerify
	}
	return nil
}
