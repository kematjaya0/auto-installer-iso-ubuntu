package writer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"usb-server-installer/internal/device"
)

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7+i>>12) | 1 // tidak pernah nol
	}
	return b
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type write struct {
	off  int64
	n    int
	zero bool
}

// memDisk merekam semua penulisan dan bisa dibuat gagal.
type memDisk struct {
	data    []byte
	writes  []write
	events  []string
	failAt  func(off int64, p []byte) error
	onDrop  func(m *memDisk)
	syncErr error
	dropErr error
}

func newDisk(n int) *memDisk { return &memDisk{data: bytes.Repeat([]byte{0xAA}, n)} }

func (m *memDisk) WriteAt(p []byte, off int64) (int, error) {
	if m.failAt != nil {
		if err := m.failAt(off, p); err != nil {
			return 0, err
		}
	}
	if off+int64(len(p)) > int64(len(m.data)) {
		return 0, syscall.ENOSPC
	}
	zero := bytes.Count(p, []byte{0}) == len(p)
	m.writes = append(m.writes, write{off, len(p), zero})
	m.events = append(m.events, "write")
	return copy(m.data[off:], p), nil
}

func (m *memDisk) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m.data)) {
		return 0, io.EOF
	}
	m.events = append(m.events, "read")
	n := copy(p, m.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m *memDisk) Datasync() error { m.events = append(m.events, "datasync"); return m.syncErr }
func (m *memDisk) Sync() error     { m.events = append(m.events, "sync"); return m.syncErr }
func (m *memDisk) DropCache() error {
	m.events = append(m.events, "drop")
	if m.onDrop != nil {
		m.onDrop(m)
	}
	return m.dropErr
}

func (m *memDisk) headZero(n int) bool { return bytes.Count(m.data[:n], []byte{0}) == n }

func tempFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestCopyFile(t *testing.T) {
	// 9 MiB + 123: bukan kelipatan 512, lebih dari dua blok.
	for _, n := range []int{1, 1000, blockSize, blockSize + 1, 2*blockSize + 1<<20 + 123} {
		src := pattern(n)
		dst := tempFile(t, nil)
		var stages []string
		var last int64
		err := Copy(context.Background(), dst, bytes.NewReader(src), int64(n), strings.ToUpper(sum(src)), func(stage string, done, total int64) {
			if len(stages) == 0 || stages[len(stages)-1] != stage {
				stages, last = append(stages, stage), 0
			}
			if done < last || done > total || total != int64(n) {
				t.Errorf("n=%d progres %s %d/%d sesudah %d", n, stage, done, total, last)
			}
			last = done
		})
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		got, _ := os.ReadFile(dst.Name())
		if !bytes.Equal(got, src) {
			t.Fatalf("n=%d: isi berbeda", n)
		}
		if !slices.Equal(stages, []string{"write", "verify"}) || last != int64(n) {
			t.Fatalf("n=%d: tahap %v, terakhir %d", n, stages, last)
		}
	}
}

func TestCopyNilProgress(t *testing.T) {
	src := pattern(100)
	if err := Copy(context.Background(), tempFile(t, nil), bytes.NewReader(src), 100, sum(src), nil); err != nil {
		t.Fatal(err)
	}
}

func TestCopyOrder(t *testing.T) {
	defer func(v int64) { syncEvery = v }(syncEvery)
	syncEvery = blockSize
	n := 3*blockSize + 512
	src := pattern(n)
	m := newDisk(n + 4096)
	if err := copyTo(context.Background(), m, bytes.NewReader(src), int64(n), sum(src), nil); err != nil {
		t.Fatal(err)
	}
	first, last := m.writes[0], m.writes[len(m.writes)-1]
	if first != (write{0, blockSize, true}) {
		t.Fatalf("tulisan pertama harus nol di offset 0: %+v", first)
	}
	if last != (write{0, blockSize, false}) {
		t.Fatalf("tulisan terakhir harus blok pertama: %+v", last)
	}
	for _, w := range m.writes[1 : len(m.writes)-1] {
		if w.off < blockSize {
			t.Fatalf("blok pertama disentuh sebelum akhir: %+v", w)
		}
	}
	if m.events[1] != "sync" {
		t.Fatalf("nol harus di-fsync sebelum data lain: %v", m.events[:3])
	}
	if !slices.Contains(m.events, "datasync") || !slices.Contains(m.events, "drop") {
		t.Fatalf("tanpa datasync/drop: %v", m.events)
	}
	// Sesudah blok pertama ditulis: fsync, buang cache, baca ulang.
	lastWrite := 0
	for i, e := range m.events {
		if e == "write" {
			lastWrite = i
		}
	}
	if got := m.events[lastWrite+1:]; !slices.Equal(got, []string{"sync", "drop", "read"}) {
		t.Fatalf("sesudah blok pertama: %v", got)
	}
	if !bytes.Equal(m.data[:n], src) {
		t.Fatal("isi berbeda")
	}
}

func TestCopyFailures(t *testing.T) {
	n := 2*blockSize + 1000
	src := pattern(n)
	cases := []struct {
		name  string
		setup func(m *memDisk, cancel context.CancelFunc) (io.Reader, string)
		stage string // tahap saat batal
		want  []error
	}{
		{name: "sha salah", want: []error{ErrVerify}, setup: func(*memDisk, context.CancelFunc) (io.Reader, string) {
			return bytes.NewReader(src), sum([]byte("lain"))
		}},
		{name: "batal saat menulis", stage: "write", want: []error{ErrIncomplete, context.Canceled}},
		{name: "batal saat verifikasi", stage: "verify", want: []error{ErrIncomplete, context.Canceled}},
		{name: "ENOSPC", want: []error{ErrIncomplete, syscall.ENOSPC}, setup: func(m *memDisk, _ context.CancelFunc) (io.Reader, string) {
			m.data = m.data[:blockSize+10]
			return bytes.NewReader(src), sum(src)
		}},
		{name: "EIO di blok pertama", want: []error{ErrIncomplete, syscall.EIO}, setup: func(m *memDisk, _ context.CancelFunc) (io.Reader, string) {
			m.failAt = func(off int64, p []byte) error {
				if off == 0 && p[0] != 0 {
					m.data[0] = p[0] // tulisan setengah jadi
					return syscall.EIO
				}
				return nil
			}
			return bytes.NewReader(src), sum(src)
		}},
		{name: "baca ulang beda", want: []error{ErrVerify}, setup: func(m *memDisk, _ context.CancelFunc) (io.Reader, string) {
			m.onDrop = func(m *memDisk) { m.data[blockSize+5] ^= 1 }
			return bytes.NewReader(src), sum(src)
		}},
		{name: "blok pertama beda", want: []error{ErrVerify}, setup: func(m *memDisk, _ context.CancelFunc) (io.Reader, string) {
			drops := 0
			m.onDrop = func(m *memDisk) {
				if drops++; drops == 2 {
					m.data[5] ^= 1
				}
			}
			return bytes.NewReader(src), sum(src)
		}},
		{name: "cache tidak bisa dibuang", want: []error{ErrIncomplete}, setup: func(m *memDisk, _ context.CancelFunc) (io.Reader, string) {
			m.dropErr = syscall.EIO
			return bytes.NewReader(src), sum(src)
		}},
		{name: "sumber pendek", want: []error{ErrIncomplete}, setup: func(*memDisk, context.CancelFunc) (io.Reader, string) {
			return bytes.NewReader(src[:n-1]), sum(src)
		}},
		{name: "sumber panjang", want: []error{ErrIncomplete}, setup: func(*memDisk, context.CancelFunc) (io.Reader, string) {
			return bytes.NewReader(append(slices.Clone(src), 1)), sum(src)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newDisk(n + 4096)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var r io.Reader = bytes.NewReader(src)
			sha := sum(src)
			if c.setup != nil {
				r, sha = c.setup(m, cancel)
			}
			err := copyTo(ctx, m, r, int64(n), sha, func(stage string, done, _ int64) {
				if stage == c.stage && done > 0 {
					cancel()
				}
			})
			for _, want := range c.want {
				if !errors.Is(err, want) {
					t.Fatalf("err = %v, ingin %v", err, want)
				}
			}
			if errors.Is(err, ErrVerify) && errors.Is(err, ErrIncomplete) {
				t.Fatalf("dua jenis sekaligus: %v", err)
			}
			if !m.headZero(min(blockSize, len(m.data))) {
				t.Fatal("blok pertama harus nol")
			}
		})
	}
}

// Tanpa satu pun byte ditulis.
func TestCopyNothingWritten(t *testing.T) {
	src := pattern(1000)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	bg := context.Background()
	for name, c := range map[string]struct {
		ctx  context.Context
		size int64
		sha  string
		want error
	}{
		"batal sebelum mulai": {cancelled, 1000, sum(src), ErrIncomplete},
		"kosong":              {bg, 0, sum(src), nil},
		"sha cacat":           {bg, 1000, "abc", nil},
		"sumber pendek":       {bg, 1001, sum(src), nil},
	} {
		m := newDisk(4096)
		err := copyTo(c.ctx, m, bytes.NewReader(src), c.size, c.sha, nil)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %v", name, err)
		}
		if c.want == nil && (errors.Is(err, ErrIncomplete) || errors.Is(err, ErrVerify)) {
			t.Errorf("%s: USB belum diubah, tetapi err = %v", name, err)
		}
		if len(m.writes) != 0 {
			t.Errorf("%s: ada tulisan %v", name, m.writes)
		}
	}
}

func TestCheck(t *testing.T) {
	dir := t.TempDir()
	file := func(name string, n int) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pattern(n), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := file("a.iso", 1000)
	link := filepath.Join(dir, "link.iso")
	fifo := filepath.Join(dir, "fifo.iso")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	devs := []device.Device{{Path: "/dev/sdz", Serial: "S1", Size: 4096}}
	ok := Request{Device: "/dev/sdz", Serial: "S1", Size: 4096, ISO: good, SHA256: sum(nil)}
	if err := Check(ok, devs); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		change func(*Request)
		want   error
	}{
		"serial":        {func(r *Request) { r.Serial = "S2" }, ErrTargetChanged},
		"ukuran":        {func(r *Request) { r.Size = 4097 }, ErrTargetChanged},
		"hilang":        {func(r *Request) { r.Device = "/dev/sdy" }, ErrTargetChanged},
		"partisi":       {func(r *Request) { r.Device = "/dev/sdz1" }, ErrTargetChanged},
		"nvme":          {func(r *Request) { r.Device = "/dev/nvme0n1" }, ErrTargetChanged},
		"terlalu besar": {func(r *Request) { r.ISO = file("big.iso", 4097) }, ErrTooSmall},
		"direktori":     {func(r *Request) { r.ISO = dir }, nil},
		"symlink":       {func(r *Request) { r.ISO = link }, nil},
		"fifo":          {func(r *Request) { r.ISO = fifo }, nil},
		"kosong":        {func(r *Request) { r.ISO = file("0.iso", 0) }, nil},
		"tidak ada":     {func(r *Request) { r.ISO = good + "x" }, nil},
		"relatif":       {func(r *Request) { r.ISO = "a.iso" }, nil},
		"sha pendek":    {func(r *Request) { r.SHA256 = "ab" }, nil},
		"sha bukan hex": {func(r *Request) { r.SHA256 = strings.Repeat("g", 64) }, nil},
	} {
		r := ok
		c.change(&r)
		err := Check(r, devs)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// Daftar dengan path yang tidak sah tetap ditolak.
	bad := []device.Device{{Path: "/dev/sdz1", Serial: "S1", Size: 4096}}
	r := ok
	r.Device = "/dev/sdz1"
	if err := Check(r, bad); !errors.Is(err, ErrTargetChanged) {
		t.Errorf("partisi di daftar: %v", err)
	}
}

// shortRead gagal di tengah membaca ulang offset 0.
type shortRead struct{ *memDisk }

func (s shortRead) ReadAt(p []byte, off int64) (int, error) {
	if off == 0 {
		return copy(p, s.data[:len(p)/2]), syscall.EIO
	}
	return s.memDisk.ReadAt(p, off)
}

// Buffer yang terisi sebagian tidak boleh dipakai untuk mengosongkan blok pertama.
func TestCopyFirstBlockReadFails(t *testing.T) {
	src := pattern(blockSize + 7)
	m := newDisk(2 * blockSize)
	err := copyTo(context.Background(), shortRead{m}, bytes.NewReader(src), int64(len(src)), sum(src), nil)
	if !errors.Is(err, ErrVerify) || !errors.Is(err, syscall.EIO) {
		t.Fatal(err)
	}
	if !m.headZero(blockSize) {
		t.Fatal("blok pertama harus nol")
	}
}
