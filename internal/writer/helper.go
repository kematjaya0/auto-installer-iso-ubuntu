package writer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"usb-server-installer/internal/device"
	"usb-server-installer/internal/iso"
)

const maxRequest = 64 << 10

// target adalah perangkat yang sudah dibuka eksklusif.
type target interface {
	disk
	// ID gagal kalau yang terbuka bukan perangkat blok.
	ID() (size int64, rdev uint64, err error)
	Reread() error
	Close() error
}

// system memisahkan semua yang menyentuh perangkat, supaya bisa diganti di tes.
type system struct {
	list     func(context.Context) ([]device.Device, error)
	unmount  func(mountpoint string) error
	open     func(path string) (target, error)
	rdev     func(path string) (uint64, error)
	attempts int // percobaan membuka saat EBUSY
	delay    time.Duration
}

type codeError struct {
	code string
	err  error
}

func (e *codeError) Error() string { return e.err.Error() }
func (e *codeError) Unwrap() error { return e.err }

func coded(code string, err error) error { return &codeError{code, err} }

func codeOf(err error) string {
	var ce *codeError
	switch {
	case errors.Is(err, ErrIncomplete):
		return codeIncomplete
	case errors.Is(err, ErrVerify):
		return codeVerify
	case errors.Is(err, ErrCancelled):
		return codeCancelled
	case errors.Is(err, ErrTargetChanged):
		return codeTargetChanged
	case errors.Is(err, ErrTooSmall):
		return codeTooSmall
	case errors.As(err, &ce):
		return ce.code
	}
	return codeRequest
}

// Serve menjalankan helper: satu baris Request JSON di stdin, satu pesan JSON per
// baris di stdout. Stdin yang tertutup atau ctx yang selesai berarti batal.
// Hasilnya kode keluar proses. Dipanggil sebagai root oleh cmd/usb-writer.
func Serve(ctx context.Context, stdin io.Reader, stdout io.Writer, pkexecUID string) int {
	return serve(ctx, stdin, stdout, pkexecUID, realSystem())
}

func serve(ctx context.Context, stdin io.Reader, stdout io.Writer, pkexecUID string, sys system) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	enc := json.NewEncoder(stdout)
	// Stdout yang tertutup tidak menghentikan penulisan: hasilnya tetap harus
	// terverifikasi atau tidak bisa boot.
	send := func(m message) { _ = enc.Encode(m) }

	warning, err := run(ctx, cancel, stdin, pkexecUID, sys, func(stage string, done, total int64) {
		send(message{Stage: stage, Done: done, Total: total})
	})
	if err != nil {
		send(message{Stage: "error", Code: codeOf(err), Detail: err.Error()})
		return 1
	}
	send(message{Stage: "done", Code: warning})
	return 0
}

func run(ctx context.Context, cancel context.CancelFunc, stdin io.Reader, pkexecUID string, sys system, p iso.Progress) (warning string, err error) {
	r, err := receive(ctx, cancel, stdin)
	if err != nil {
		return "", err
	}
	if err := r.validate(); err != nil {
		return "", err
	}
	uid, err := strconv.ParseUint(pkexecUID, 10, 32)
	if err != nil {
		return "", coded(codeUID, errors.New("PKEXEC_UID tidak ada atau bukan angka; helper harus dijalankan lewat pkexec"))
	}

	f, info, err := openISO(r.ISO, uint32(uid))
	if err != nil {
		return "", err
	}
	defer f.Close()

	t, err := acquire(ctx, r, info, sys)
	if err != nil {
		if ctx.Err() != nil {
			return "", ErrCancelled
		}
		return "", err
	}
	defer t.Close()

	if ctx.Err() != nil {
		return "", ErrCancelled
	}
	if err := copyTo(ctx, t, f, info.Size(), r.SHA256, p); err != nil {
		return "", err
	}
	if err := t.Reread(); err != nil {
		return codeReread, nil
	}
	return "", nil
}

// receive membaca Request lalu mengawasi stdin: kalau tertutup, ctx dibatalkan.
func receive(ctx context.Context, cancel context.CancelFunc, stdin io.Reader) (Request, error) {
	type result struct {
		r   Request
		err error
	}
	got := make(chan result, 1)
	go func() {
		br := bufio.NewReaderSize(stdin, maxRequest)
		r, err := parseRequest(br)
		got <- result{r, err}
		if err == nil {
			_, _ = io.Copy(io.Discard, br)
			cancel()
		}
	}()
	select {
	case res := <-got:
		if res.err != nil {
			return Request{}, coded(codeRequest, res.err)
		}
		return res.r, nil
	case <-ctx.Done():
		return Request{}, ErrCancelled
	}
}

func parseRequest(br *bufio.Reader) (Request, error) {
	line, err := br.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return Request{}, errors.New("permintaan terlalu panjang")
	case err != nil:
		return Request{}, fmt.Errorf("permintaan tidak lengkap: %w", err)
	}
	var r Request
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Request{}, fmt.Errorf("permintaan rusak: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Request{}, errors.New("permintaan rusak: ada data sesudah JSON")
	}
	return r, nil
}

// openISO membuka ISO sekali; fd ini dipakai sampai selesai. Pemiliknya harus
// pemanggil pkexec supaya helper tidak bisa dipakai membaca file milik orang lain.
func openISO(path string, uid uint32) (*os.File, fs.FileInfo, error) {
	// O_NONBLOCK: membuka FIFO tidak menggantung.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, coded(codeISO, fmt.Errorf("file ISO tidak bisa dibuka: %w", err))
	}
	info, err := f.Stat()
	switch {
	case err != nil:
		err = coded(codeISO, err)
	case !info.Mode().IsRegular() || info.Size() == 0:
		err = coded(codeISO, errors.New("ISO bukan file biasa atau kosong"))
	default:
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			err = coded(codeISOOwner, errors.New("file ISO bukan milik pengguna yang menjalankan aplikasi"))
		}
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

// lookup mendaftar ulang perangkat dan menjalankan Check.
func lookup(ctx context.Context, r Request, info fs.FileInfo, sys system) (device.Device, error) {
	devs, err := sys.list(ctx)
	if err != nil {
		return device.Device{}, coded(codeList, err)
	}
	// Ukuran dari fd yang akan dipakai, bukan hanya dari path.
	if err := checkISO(info, r.Size); err != nil {
		return device.Device{}, err
	}
	d, err := find(r, devs)
	if err != nil {
		return device.Device{}, err
	}
	if onTarget(r.ISO, info, d, sys) {
		return device.Device{}, coded(codeISOOnTarget, errors.New("file ISO berada di USB target"))
	}
	if err := Check(r, devs); err != nil {
		if errors.Is(err, ErrTooSmall) {
			return device.Device{}, err
		}
		return device.Device{}, coded(codeISO, err)
	}
	return d, nil
}

func onTarget(path string, info fs.FileInfo, d device.Device, sys system) bool {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		for _, part := range append(slices.Clone(d.PartPaths), d.Path) {
			if rdev, err := sys.rdev(part); err == nil && rdev == uint64(st.Dev) {
				return true
			}
		}
	}
	// Btrfs, LUKS, dan FUSE tidak memakai nomor perangkat partisinya.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return slices.ContainsFunc(d.Mounts, func(m string) bool {
		return strings.HasPrefix(path, strings.TrimSuffix(m, "/")+"/")
	})
}

func unmountAll(d device.Device, sys system) error {
	mounts := slices.Clone(d.Mounts)
	slices.Sort(mounts)
	slices.Reverse(mounts) // yang bersarang lebih dulu
	for _, m := range mounts {
		err := sys.unmount(m)
		// EINVAL dan ENOENT: sudah dilepas pihak lain.
		if err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOENT) {
			return coded(codeUnmount, fmt.Errorf("melepas %s: %w", m, err))
		}
	}
	return nil
}

// acquire memeriksa target, melepasnya, membukanya eksklusif, lalu memastikan fd
// itu masih perangkat yang dipilih. Belum ada byte yang ditulis di sini.
func acquire(ctx context.Context, r Request, info fs.FileInfo, sys system) (target, error) {
	d, err := lookup(ctx, r, info, sys)
	if err != nil {
		return nil, err
	}
	var t target
	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return nil, ErrCancelled
		}
		if err := unmountAll(d, sys); err != nil {
			return nil, err
		}
		if t, err = sys.open(r.Device); err == nil {
			break
		}
		if !errors.Is(err, syscall.EBUSY) {
			return nil, coded(codeDevice, fmt.Errorf("membuka %s: %w", r.Device, err))
		}
		if attempt >= sys.attempts {
			return nil, coded(codeBusy, fmt.Errorf("membuka %s: %w", r.Device, err))
		}
		select {
		case <-ctx.Done():
			return nil, ErrCancelled
		case <-time.After(sys.delay):
		}
		// Automount mungkin memasangnya lagi.
		if d, err = lookup(ctx, r, info, sys); err != nil {
			return nil, err
		}
	}
	if err := confirm(ctx, r, info, t, sys); err != nil {
		t.Close()
		return nil, err
	}
	return t, nil
}

// confirm memeriksa bahwa fd dan path menunjuk perangkat yang sama, sebelum dan
// sesudah daftar perangkat dibaca ulang.
func confirm(ctx context.Context, r Request, info fs.FileInfo, t target, sys system) error {
	size, rdev, err := t.ID()
	if err != nil {
		return coded(codeDevice, err)
	}
	samePath := func() bool {
		now, err := sys.rdev(r.Device)
		return err == nil && now == rdev
	}
	if size != r.Size || !samePath() {
		return ErrTargetChanged
	}
	if _, err := lookup(ctx, r, info, sys); err != nil {
		return err
	}
	if !samePath() {
		return ErrTargetChanged
	}
	return nil
}
