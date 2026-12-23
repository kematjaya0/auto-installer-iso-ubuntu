package writer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"usb-server-installer/internal/device"
)

type fakeTarget struct {
	*memDisk
	size    int64
	rdev    uint64
	reread  error
	rereads int
	closed  bool
}

func (f *fakeTarget) ID() (int64, uint64, error) { return f.size, f.rdev, nil }
func (f *fakeTarget) Reread() error              { f.rereads++; return f.reread }
func (f *fakeTarget) Close() error               { f.closed = true; return nil }

// rig adalah helper dengan sistem tiruan: tidak ada perangkat yang disentuh.
type rig struct {
	t         *testing.T
	req       Request
	src       []byte
	dev       device.Device
	target    *fakeTarget
	sys       system
	uid       string
	calls     []string
	lists     int
	change    func(n int, devs []device.Device) []device.Device
	rdevs     map[string]uint64
	openErrs  []error
	unmountEr error
}

func newRig(t *testing.T) *rig {
	src := pattern(blockSize + 100)
	path := filepath.Join(t.TempDir(), "a.iso")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	size := int64(3 * blockSize)
	g := &rig{t: t, src: src, uid: strconv.Itoa(os.Getuid()),
		req:    Request{Device: "/dev/sdz", Serial: "S1", Size: size, ISO: path, SHA256: sum(src)},
		dev:    device.Device{Path: "/dev/sdz", Serial: "S1", Size: size, Mounts: []string{"/media/u/A", "/media/u/A/dalam"}, PartPaths: []string{"/dev/sdz1"}},
		target: &fakeTarget{memDisk: newDisk(int(size)), size: size, rdev: 2000},
		rdevs:  map[string]uint64{"/dev/sdz": 2000, "/dev/sdz1": 2001},
	}
	g.sys = system{
		list: func(ctx context.Context) ([]device.Device, error) {
			g.lists++
			g.calls = append(g.calls, "list")
			time.Sleep(5 * time.Millisecond) // lsblk juga butuh waktu
			devs := []device.Device{g.dev}
			if g.change != nil {
				devs = g.change(g.lists, devs)
			}
			return devs, ctx.Err()
		},
		unmount: func(m string) error {
			g.calls = append(g.calls, "unmount "+m)
			if g.unmountEr != nil {
				return g.unmountEr
			}
			g.dev.Mounts = slices.DeleteFunc(slices.Clone(g.dev.Mounts), func(s string) bool { return s == m })
			return nil
		},
		open: func(p string) (target, error) {
			g.calls = append(g.calls, "open "+p)
			if len(g.openErrs) > 0 {
				err := g.openErrs[0]
				g.openErrs = g.openErrs[1:]
				return nil, err
			}
			return g.target, nil
		},
		rdev: func(p string) (uint64, error) {
			if v, ok := g.rdevs[p]; ok {
				return v, nil
			}
			return 0, syscall.ENOENT
		},
		attempts: 3,
		delay:    time.Millisecond,
	}
	return g
}

// run menjalankan helper dengan stdin yang tetap terbuka.
func (g *rig) run(ctx context.Context) (int, []message) {
	g.t.Helper()
	line, _ := json.Marshal(g.req)
	r, w := io.Pipe()
	defer w.Close()
	go w.Write(append(line, '\n'))
	var out bytes.Buffer
	code := serve(ctx, r, &out, g.uid, g.sys)
	return code, parseLines(g.t, out.String())
}

func parseLines(t *testing.T, s string) []message {
	t.Helper()
	var msgs []message
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		var m message
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("baris bukan JSON: %q", l)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func (g *rig) wantError(code string, msgs []message, exit int) {
	g.t.Helper()
	last := msgs[len(msgs)-1]
	if exit != 1 || last.Stage != "error" || last.Code != code {
		g.t.Fatalf("exit %d, pesan %+v, ingin kode %q", exit, last, code)
	}
}

func (g *rig) untouched() {
	g.t.Helper()
	if len(g.target.writes) != 0 {
		g.t.Fatalf("ada byte ditulis: %v", g.target.writes)
	}
}

func (g *rig) noUnmount() {
	g.t.Helper()
	for _, c := range g.calls {
		if strings.HasPrefix(c, "unmount") || strings.HasPrefix(c, "open") {
			g.t.Fatalf("tidak boleh ada unmount/open: %v", g.calls)
		}
	}
}

func TestServeOK(t *testing.T) {
	g := newRig(t)
	exit, msgs := g.run(context.Background())
	if exit != 0 || msgs[len(msgs)-1].Stage != "done" || msgs[len(msgs)-1].Code != "" {
		t.Fatalf("exit %d %+v", exit, msgs)
	}
	want := []string{"list", "unmount /media/u/A/dalam", "unmount /media/u/A", "open /dev/sdz", "list"}
	if !slices.Equal(g.calls, want) {
		t.Fatalf("urutan %v", g.calls)
	}
	if !bytes.Equal(g.target.data[:len(g.src)], g.src) || g.target.rereads != 1 || !g.target.closed {
		t.Fatal("isi, reread, atau close salah")
	}
	if msgs[0].Stage != "write" || msgs[0].Done != 0 {
		t.Fatalf("penanda mulai menulis: %+v", msgs[0])
	}
}

func TestServeRereadWarning(t *testing.T) {
	g := newRig(t)
	g.target.reread = syscall.EBUSY
	exit, msgs := g.run(context.Background())
	if last := msgs[len(msgs)-1]; exit != 0 || last.Stage != "done" || last.Code != codeReread {
		t.Fatalf("exit %d %+v", exit, last)
	}
}

func TestServeRefusesBeforeUnmount(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		setup func(g *rig)
		code  string
	}{
		"tanpa PKEXEC_UID":   {func(g *rig) { g.uid = "" }, codeUID},
		"UID bukan angka":    {func(g *rig) { g.uid = "abc" }, codeUID},
		"UID negatif":        {func(g *rig) { g.uid = "-1" }, codeUID},
		"ISO milik UID lain": {func(g *rig) { g.uid = strconv.Itoa(os.Getuid() + 1) }, codeISOOwner},
		"ISO symlink": {func(g *rig) {
			link := filepath.Join(dir, "l")
			os.Symlink(g.req.ISO, link)
			g.req.ISO = link
		}, codeISO},
		"ISO FIFO": {func(g *rig) {
			fifo := filepath.Join(dir, "p")
			syscall.Mkfifo(fifo, 0o600)
			g.req.ISO = fifo
		}, codeISO},
		"ISO direktori":    {func(g *rig) { g.req.ISO = dir }, codeISO},
		"ISO tidak ada":    {func(g *rig) { g.req.ISO += "x" }, codeISO},
		"ISO relatif":      {func(g *rig) { g.req.ISO = "a.iso" }, codeRequest},
		"ISO kosong":       {func(g *rig) { os.Truncate(g.req.ISO, 0) }, codeISO},
		"sha cacat":        {func(g *rig) { g.req.SHA256 = "1" }, codeRequest},
		"ukuran nol":       {func(g *rig) { g.req.Size = 0 }, codeRequest},
		"path partisi":     {func(g *rig) { g.req.Device = "/dev/sdz1" }, codeTargetChanged},
		"serial beda":      {func(g *rig) { g.req.Serial = "X" }, codeTargetChanged},
		"perangkat hilang": {func(g *rig) { g.change = func(int, []device.Device) []device.Device { return nil } }, codeTargetChanged},
		"terlalu kecil":    {func(g *rig) { g.req.Size, g.dev.Size = 10, 10 }, codeTooSmall},
		"ISO di partisi target": {func(g *rig) {
			var st syscall.Stat_t
			syscall.Stat(g.req.ISO, &st)
			g.rdevs["/dev/sdz1"] = uint64(st.Dev)
		}, codeISOOnTarget},
		"ISO di bawah mount target": {func(g *rig) { g.dev.Mounts = []string{filepath.Dir(g.req.ISO)} }, codeISOOnTarget},
		"lsblk gagal": {func(g *rig) {
			g.sys.list = func(context.Context) ([]device.Device, error) { return nil, errors.New("rusak") }
		}, codeList},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			c.setup(g)
			exit, msgs := g.run(context.Background())
			g.wantError(c.code, msgs, exit)
			g.noUnmount()
			g.untouched()
		})
	}
}

func TestServeTargetChangesBeforeWrite(t *testing.T) {
	for name, setup := range map[string]func(g *rig){
		"serial berubah": func(g *rig) {
			g.change = func(n int, d []device.Device) []device.Device {
				if n > 1 {
					d[0].Serial = "LAIN"
				}
				return d
			}
		},
		"hilang": func(g *rig) {
			g.change = func(n int, d []device.Device) []device.Device {
				if n > 1 {
					return nil
				}
				return d
			}
		},
		"ukuran fd beda":   func(g *rig) { g.target.size-- },
		"major:minor beda": func(g *rig) { g.target.rdev = 3000 },
		"path berpindah sesudah daftar kedua": func(g *rig) {
			g.change = func(n int, d []device.Device) []device.Device {
				if n > 1 {
					g.rdevs["/dev/sdz"] = 3000
				}
				return d
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			setup(g)
			exit, msgs := g.run(context.Background())
			g.wantError(codeTargetChanged, msgs, exit)
			g.untouched()
			if !g.target.closed {
				t.Fatal("fd tidak ditutup")
			}
		})
	}
}

func TestServeBusy(t *testing.T) {
	g := newRig(t)
	g.unmountEr = syscall.EBUSY
	exit, msgs := g.run(context.Background())
	g.wantError(codeUnmount, msgs, exit)
	g.untouched()
	if slices.ContainsFunc(g.calls, func(c string) bool { return strings.HasPrefix(c, "open") }) {
		t.Fatal("perangkat dibuka padahal masih ter-mount")
	}

	g = newRig(t)
	g.openErrs = []error{syscall.EBUSY, syscall.EBUSY}
	if exit, msgs = g.run(context.Background()); exit != 0 {
		t.Fatalf("coba ulang gagal: %+v", msgs)
	}

	g = newRig(t)
	g.openErrs = []error{syscall.EBUSY, syscall.EBUSY, syscall.EBUSY}
	exit, msgs = g.run(context.Background())
	g.wantError(codeBusy, msgs, exit)

	g = newRig(t)
	g.openErrs = []error{syscall.EACCES}
	exit, msgs = g.run(context.Background())
	g.wantError(codeDevice, msgs, exit)
}

func TestServeWriteErrors(t *testing.T) {
	g := newRig(t)
	g.target.failAt = func(off int64, _ []byte) error {
		if off > 0 {
			return syscall.EIO
		}
		return nil
	}
	exit, msgs := g.run(context.Background())
	g.wantError(codeIncomplete, msgs, exit)

	g = newRig(t)
	g.req.SHA256 = sum(nil)
	exit, msgs = g.run(context.Background())
	g.wantError(codeVerify, msgs, exit)
	if !g.target.headZero(blockSize) {
		t.Fatal("blok pertama harus nol")
	}
}

func TestServeRequest(t *testing.T) {
	good := newRig(t)
	line, _ := json.Marshal(good.req)
	for name, in := range map[string]string{
		"kosong":            "",
		"tanpa baris baru":  string(line),
		"bukan JSON":        "halo\n",
		"kolom tak dikenal": strings.Replace(string(line), "{", `{"Extra":1,`, 1) + "\n",
		"dua objek":         string(line) + string(line) + "\n",
		"terlalu panjang":   strings.Repeat(" ", 64<<10) + string(line) + "\n",
	} {
		g := newRig(t)
		var out bytes.Buffer
		exit := serve(context.Background(), strings.NewReader(in), &out, g.uid, g.sys)
		g.wantError(codeRequest, parseLines(t, out.String()), exit)
		if len(g.calls) != 0 {
			t.Errorf("%s: %v", name, g.calls)
		}
	}
}

func TestServeStdinClosed(t *testing.T) {
	g := newRig(t)
	line, _ := json.Marshal(g.req)
	var out bytes.Buffer
	exit := serve(context.Background(), strings.NewReader(string(line)+"\n"), &out, g.uid, g.sys)
	g.wantError(codeCancelled, parseLines(t, out.String()), exit)
	g.noUnmount()
	g.untouched()
}

// closeOn menutup stdin begitu tahap stage muncul.
type closeOn struct {
	bytes.Buffer
	stage string
	close func()
}

func (c *closeOn) Write(p []byte) (int, error) {
	if strings.Contains(string(p), `"stage":"`+c.stage+`"`) {
		c.close()
		time.Sleep(20 * time.Millisecond)
	}
	return c.Buffer.Write(p)
}

func TestServeStdinClosedWhileWriting(t *testing.T) {
	for _, stage := range []string{"write", "verify"} {
		g := newRig(t)
		line, _ := json.Marshal(g.req)
		r, w := io.Pipe()
		go w.Write(append(line, '\n'))
		out := &closeOn{stage: stage, close: func() { w.Close() }}
		exit := serve(context.Background(), r, out, g.uid, g.sys)
		g.wantError(codeIncomplete, parseLines(t, out.String()), exit)
		if !g.target.headZero(blockSize) {
			t.Fatalf("%s: blok pertama harus nol", stage)
		}
	}
}

func TestServeSignalWhileWaiting(t *testing.T) {
	g := newRig(t)
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	exit := serve(ctx, r, &out, g.uid, g.sys)
	g.wantError(codeCancelled, parseLines(t, out.String()), exit)
	g.untouched()
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, syscall.EPIPE }

func TestServeBrokenStdout(t *testing.T) {
	g := newRig(t)
	line, _ := json.Marshal(g.req)
	r, w := io.Pipe()
	defer w.Close()
	go w.Write(append(line, '\n'))
	if exit := serve(context.Background(), r, brokenWriter{}, g.uid, g.sys); exit != 0 {
		t.Fatalf("exit %d", exit)
	}
	if !bytes.Equal(g.target.data[:len(g.src)], g.src) {
		t.Fatal("penulisan harus tetap selesai dan terverifikasi")
	}
}

func TestOpenDeviceRejectsNonBlock(t *testing.T) {
	f := tempFile(t, []byte("x"))
	d, err := openDevice(f.Name())
	if err != nil {
		return
	}
	defer d.Close()
	if _, _, err := d.ID(); err == nil {
		t.Fatal("file biasa diterima sebagai perangkat blok")
	}
}
