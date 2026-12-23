package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"usb-server-installer/internal/autoinstall"
	"usb-server-installer/internal/config"
	"usb-server-installer/internal/device"
	"usb-server-installer/internal/iso"
	"usb-server-installer/internal/report"
	"usb-server-installer/internal/tmpdir"
	"usb-server-installer/internal/writer"
)

const secret = `rahasia'"$: é`

type fake struct {
	t   *testing.T
	app *App

	mu       sync.Mutex
	calls    []string
	events   []ProgressEvent
	devices  []device.Device
	requests []writer.Request
	built    []string // path keluaran build
	quits    int
}

func (f *fake) log(s string) { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }

func (f *fake) count(s string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == s {
			n++
		}
	}
	return n
}

func (f *fake) form() Form {
	c := config.Default()
	c.Hostname, c.Username = "server-1", "kematjaya"
	c.SSHPassword = true
	return Form{Config: c, Password: secret}
}

func (f *fake) iso() string {
	p := filepath.Join(f.t.TempDir(), "ubuntu.iso")
	if err := os.WriteFile(p, []byte("isi iso"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return p
}

var cruzer = device.Device{Path: "/dev/sdz", Model: "Cruzer Blade", Serial: "S1", Size: 16e9}

func usb() USB { return USB{Path: "/dev/sdz", Model: "Cruzer Blade", Serial: "S1", Size: 16e9} }

func newFake(t *testing.T) *fake {
	f := &fake{t: t, devices: []device.Device{cruzer}}
	cache := t.TempDir()
	out := filepath.Join(t.TempDir(), "hasil.iso")
	a := newApp()
	f.app = a
	a.ctx = context.Background()
	a.verify = func(ctx context.Context, p, url string, pr iso.Progress) error {
		f.log("verify")
		if url != "https://releases.ubuntu.com/26.04/SHA256SUMS" {
			t.Errorf("url %q", url)
		}
		return nil
	}
	a.hash = func(pw string) (string, error) { f.log("hash"); return "$6$x$y", nil }
	a.render = func(c config.Config, h, k string) (autoinstall.Files, error) {
		f.log("render")
		return autoinstall.Files{}, nil
	}
	a.build = func(ctx context.Context, src, out string, _ autoinstall.Files, pr iso.Progress) (string, error) {
		f.log("build")
		f.mu.Lock()
		f.built = append(f.built, out)
		f.mu.Unlock()
		return "abc", os.WriteFile(out, []byte("hasil"), 0o600)
	}
	a.listDevices = func(context.Context) ([]device.Device, error) { return f.devices, nil }
	a.contents = func(device.Device) []string { return nil }
	a.onDevice = func(string, device.Device) bool { return false }
	a.checkHelper = func(p string) error {
		if p != "/usr/local/libexec/usb-writer" {
			t.Errorf("helper %q", p)
		}
		return nil
	}
	a.writeUSB = func(ctx context.Context, helper string, r writer.Request, pr iso.Progress) error {
		f.log("write")
		if helper != "/usr/local/libexec/usb-writer" {
			t.Errorf("helper %q", helper)
		}
		f.requests = append(f.requests, r)
		return nil
	}
	a.cacheDir = func() (string, error) { return cache, nil }
	a.saveFile = func(context.Context, fileDialog) (string, error) { f.log("dialog"); return out, nil }
	a.openFile = func(context.Context, fileDialog) (string, error) { return "", nil }
	a.emit = func(_ context.Context, name string, data any) {
		if e, ok := data.(ProgressEvent); ok {
			f.mu.Lock()
			f.events = append(f.events, e)
			f.mu.Unlock()
		}
	}
	a.quit = func(context.Context) { f.mu.Lock(); f.quits++; f.mu.Unlock() }
	return f
}

// noTemp memastikan tidak ada sisa di folder cache.
func (f *fake) noTemp() {
	f.t.Helper()
	root, _ := f.app.cacheDir()
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && (!d.IsDir() || strings.HasPrefix(d.Name(), "iso-")) && p != root {
			f.t.Errorf("sisa sementara: %s", p)
		}
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestWriteSuccess(t *testing.T) {
	f := newFake(t)
	a := f.app
	var mode os.FileMode
	build := a.build
	a.build = func(ctx context.Context, src, out string, x autoinstall.Files, p iso.Progress) (string, error) {
		if info, err := os.Stat(filepath.Dir(out)); err == nil {
			mode = info.Mode().Perm()
		}
		return build(ctx, src, out, x, p)
	}
	res := a.WriteUSB(f.form(), f.iso(), usb(), "Cruzer Blade")
	if !res.OK || res.Error != "" {
		t.Fatalf("%+v", res)
	}
	root, _ := a.cacheDir()
	r := f.requests[0]
	if r.SHA256 != "abc" || r.ISO != f.built[0] || r.Device != "/dev/sdz" || r.Serial != "S1" || r.Size != 16e9 {
		t.Errorf("request %+v", r)
	}
	if !strings.HasPrefix(r.ISO, root+string(os.PathSeparator)) || mode != 0o700 {
		t.Errorf("ISO %s, mode folder %o", r.ISO, mode)
	}
	f.noTemp()
}

func TestWriteConfirmation(t *testing.T) {
	for _, bad := range []string{"", "cruzer blade", "Cruzer Blade ", "/dev/sdz", "Cruzer"} {
		f := newFake(t)
		res := f.app.WriteUSB(f.form(), f.iso(), usb(), bad)
		if res.OK || res.Error == "" || len(f.calls) != 0 {
			t.Errorf("%q: %+v, calls %v", bad, res, f.calls)
		}
	}
	f := newFake(t)
	f.devices[0].Model = ""
	d := usb()
	d.Model = ""
	if res := f.app.WriteUSB(f.form(), f.iso(), d, ""); res.OK || f.count("write") != 0 {
		t.Error("konfirmasi kosong diterima")
	}
	if res := f.app.WriteUSB(f.form(), f.iso(), d, "/dev/sdz"); !res.OK {
		t.Errorf("%+v", res)
	}
}

func TestDeviceChanged(t *testing.T) {
	for name, change := range map[string]func(*device.Device){
		"serial": func(d *device.Device) { d.Serial = "S2" },
		"ukuran": func(d *device.Device) { d.Size = 8e9 },
		"path":   func(d *device.Device) { d.Path = "/dev/sdy" },
		"model":  func(d *device.Device) { d.Model = "Lain" },
	} {
		f := newFake(t)
		change(&f.devices[0])
		res := f.app.WriteUSB(f.form(), f.iso(), usb(), "Cruzer Blade")
		if res.OK || res.USBChanged || res.Error == "" || f.count("build") != 0 || f.count("write") != 0 {
			t.Errorf("%s: %+v %v", name, res, f.calls)
		}
	}
}

func TestEarlyRejection(t *testing.T) {
	for name, change := range map[string]func(*fake, *USB){
		"helper tidak ada": func(f *fake, _ *USB) {
			f.app.checkHelper = func(string) error { return errors.New("jalankan packaging/install.sh") }
		},
		"ISO di USB target": func(f *fake, _ *USB) {
			f.app.onDevice = func(string, device.Device) bool { return true }
		},
		"USB kecil": func(f *fake, d *USB) {
			f.devices[0].Size, d.Size = 1<<20, 1<<20
		},
	} {
		f := newFake(t)
		d := usb()
		change(f, &d)
		res := f.app.WriteUSB(f.form(), f.iso(), d, "Cruzer Blade")
		if res.OK || res.Error == "" || res.USBChanged || f.count("build") != 0 || f.count("write") != 0 {
			t.Errorf("%s: %+v %v", name, res, f.calls)
		}
		f.noTemp()
	}
}

func TestSaveWithoutHelper(t *testing.T) {
	f := newFake(t)
	f.app.checkHelper = func(string) error { return errors.New("tidak ada") }
	if res := f.app.SaveISO(f.form(), f.iso()); !res.OK || !strings.HasSuffix(res.Path, "hasil.iso") {
		t.Errorf("%+v", res)
	}
}

func TestCheckHelperFile(t *testing.T) {
	own := filepath.Join(t.TempDir(), "usb-writer")
	os.WriteFile(own, nil, 0o755)
	for _, p := range []string{own, own + "-tidak-ada", filepath.Dir(own)} {
		err := checkHelperFile(p)
		if os.Getuid() != 0 && (err == nil || !strings.Contains(err.Error(), "packaging/install.sh")) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if err := checkHelperFile("/usr/bin/env"); err != nil {
		t.Error(err)
	}
}

func TestFieldErrors(t *testing.T) {
	f := newFake(t)
	form := f.form()
	form.Hostname, form.Password = "", ""
	res := f.app.SaveISO(form, "")
	got := map[string]bool{}
	for _, e := range res.Fields {
		got[e.Field] = e.Message != ""
	}
	if res.OK || res.Error != "" || !got["Hostname"] || !got["Password"] || !got["ISO"] || len(f.calls) != 0 {
		t.Errorf("%+v %v", res, f.calls)
	}
	if fields := f.app.Validate(f.form()); fields == nil || len(fields) != 0 {
		t.Errorf("Validate sah: %#v", fields)
	}
}

func TestEmptyPackagesAndSlices(t *testing.T) {
	f := newFake(t)
	form := f.form()
	form.ExtraPackages = []string{""}
	f.app.render = func(c config.Config, _, _ string) (autoinstall.Files, error) {
		if c.ExtraPackages == nil || len(c.ExtraPackages) != 0 || c.Password != secret {
			t.Errorf("paket %#v", c.ExtraPackages)
		}
		return autoinstall.Files{}, nil
	}
	f.app.SaveISO(form, f.iso())
	f.devices = nil
	f.app.homeDir = func() (string, error) { return t.TempDir(), nil }
	for _, v := range []any{f.app.ListDevices(), f.app.ListSSHKeys(), f.app.Defaults(), f.app.Validate(f.form())} {
		b, _ := json.Marshal(v)
		if strings.Contains(string(b), "null") {
			t.Errorf("null: %s", b)
		}
	}
}

func TestOneJobAndCancel(t *testing.T) {
	f := newFake(t)
	started := make(chan struct{})
	f.app.build = func(ctx context.Context, _, out string, _ autoinstall.Files, _ iso.Progress) (string, error) {
		os.WriteFile(out, []byte("x"), 0o600)
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}
	src := f.iso()
	done := make(chan Result)
	go func() { done <- f.app.WriteUSB(f.form(), src, usb(), "Cruzer Blade") }()
	<-started
	for name, res := range map[string]Result{
		"verify": f.app.VerifyISO(src),
		"save":   f.app.SaveISO(f.form(), src),
		"write":  f.app.WriteUSB(f.form(), src, usb(), "Cruzer Blade"),
	} {
		if res.OK || res.Error != errBusy.Error() {
			t.Errorf("%s: %+v", name, res)
		}
	}
	if r := f.app.ReadReport(); r.Error != errBusy.Error() {
		t.Errorf("report: %+v", r)
	}
	f.app.Cancel()
	res := <-done
	if !res.Cancelled || res.USBChanged || res.OK {
		t.Errorf("%+v", res)
	}
	f.noTemp()
	// Siap lagi.
	if res := f.app.VerifyISO(src); !res.OK {
		t.Errorf("%+v", res)
	}
}

func TestWriteErrors(t *testing.T) {
	for name, c := range map[string]struct {
		err                error
		cancelled, changed bool
	}{
		"pkexec batal":  {writer.ErrCancelled, true, false},
		"tidak selesai": {fmt.Errorf("%w: %w", writer.ErrIncomplete, context.Canceled), true, true},
		"verifikasi":    {writer.ErrVerify, false, true},
		"berubah":       {writer.ErrTargetChanged, false, false},
	} {
		f := newFake(t)
		f.app.writeUSB = func(context.Context, string, writer.Request, iso.Progress) error { return c.err }
		res := f.app.WriteUSB(f.form(), f.iso(), usb(), "Cruzer Blade")
		if res.OK || res.Cancelled != c.cancelled || res.USBChanged != c.changed || res.Error == "" {
			t.Errorf("%s: %+v", name, res)
		}
		f.noTemp()
	}
}

func TestBuildFailureRemovesTemp(t *testing.T) {
	f := newFake(t)
	f.app.build = func(_ context.Context, _, out string, _ autoinstall.Files, _ iso.Progress) (string, error) {
		os.WriteFile(out+".part", []byte("x"), 0o600)
		return "", errors.New("xorriso gagal")
	}
	res := f.app.WriteUSB(f.form(), f.iso(), usb(), "Cruzer Blade")
	if res.OK || f.count("write") != 0 {
		t.Errorf("%+v", res)
	}
	f.noTemp()
}

func TestPasswordNeverLeaks(t *testing.T) {
	r, w, _ := os.Pipe()
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	log.SetOutput(w)
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr; log.SetOutput(oldErr) }()

	var all []any
	for _, fail := range []bool{false, true} {
		f := newFake(t)
		if fail {
			f.app.writeUSB = func(context.Context, string, writer.Request, iso.Progress) error { return writer.ErrVerify }
		}
		all = append(all, f.app.WriteUSB(f.form(), f.iso(), usb(), "Cruzer Blade"))
		all = append(all, f.app.SaveISO(f.form(), f.iso()), f.events)
		bad := f.form()
		bad.Hostname = "_"
		all = append(all, f.app.SaveISO(bad, f.iso()), f.app.Validate(bad))
	}
	var l quietLogger
	for _, m := range []func(string){l.Print, l.Trace, l.Debug, l.Info, l.Warning, l.Error, l.Fatal} {
		m("process message error: " + secret)
	}
	w.Close()
	out, _ := io.ReadAll(r)
	data, _ := json.Marshal(all)
	for _, s := range []string{string(out), string(data)} {
		if strings.Contains(s, "rahasia") {
			t.Errorf("password bocor: %s", s)
		}
	}
}

func TestVerifyCache(t *testing.T) {
	f := newFake(t)
	src := f.iso()
	f.app.VerifyISO(src)
	f.app.SaveISO(f.form(), src)
	if n := f.count("verify"); n != 1 {
		t.Fatalf("verify %d kali", n)
	}
	os.Chtimes(src, time.Now(), time.Now().Add(time.Hour))
	f.app.VerifyISO(src)
	if n := f.count("verify"); n != 2 {
		t.Errorf("mtime berubah: %d", n)
	}
	// File pengganti dengan ukuran dan mtime sama (inode beda).
	info, _ := os.Stat(src)
	os.WriteFile(src+".baru", []byte("isi ISO"), 0o600)
	os.Chtimes(src+".baru", info.ModTime(), info.ModTime())
	os.Rename(src+".baru", src)
	f.app.VerifyISO(src)
	if n := f.count("verify"); n != 3 {
		t.Errorf("inode berubah: %d", n)
	}
}

func TestVerifyFailureNotCached(t *testing.T) {
	f := newFake(t)
	f.app.verify = func(context.Context, string, string, iso.Progress) error { f.log("verify"); return iso.ErrChecksum }
	src := f.iso()
	f.app.VerifyISO(src)
	res := f.app.SaveISO(f.form(), src)
	if res.OK || res.Error == "" || f.count("verify") != 2 || f.count("build") != 0 {
		t.Errorf("%+v %v", res, f.calls)
	}
}

func TestISOChangedDuringBuild(t *testing.T) {
	f := newFake(t)
	src := f.iso()
	build := f.app.build
	var out string
	f.app.build = func(ctx context.Context, s, o string, x autoinstall.Files, p iso.Progress) (string, error) {
		out = o
		sum, err := build(ctx, s, o, x, p)
		os.WriteFile(src, []byte("diganti orang"), 0o600)
		return sum, err
	}
	res := f.app.SaveISO(f.form(), src)
	if _, err := os.Stat(out); res.OK || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%+v %v", res, err)
	}
}

func TestProgressThrottle(t *testing.T) {
	f := newFake(t)
	now := time.Unix(0, 0)
	f.app.now = func() time.Time { return now }
	f.app.verify = func(_ context.Context, _, _ string, p iso.Progress) error {
		for i := range 1000 {
			now = now.Add(time.Millisecond)
			p("verify", int64(i), 2000)
		}
		return nil
	}
	f.app.VerifyISO(f.iso())
	var n int
	var last ProgressEvent
	for _, e := range f.events {
		if e.Stage == "iso" && e.Total > 0 {
			n, last = n+1, e
		}
	}
	if n > 12 || n < 2 || last.Done != 999 {
		t.Errorf("%d event, terakhir %+v", n, last)
	}
}

func TestCloseWhileBusy(t *testing.T) {
	f := newFake(t)
	if f.app.beforeClose(context.Background()) {
		t.Fatal("menganggur harus boleh ditutup")
	}
	started, release := make(chan struct{}), make(chan struct{})
	f.app.writeUSB = func(ctx context.Context, _ string, _ writer.Request, _ iso.Progress) error {
		close(started)
		<-ctx.Done()
		<-release // helper masih membereskan
		return writer.ErrIncomplete
	}
	src := f.iso()
	done := make(chan Result)
	go func() { done <- f.app.WriteUSB(f.form(), src, usb(), "Cruzer Blade") }()
	<-started
	if !f.app.beforeClose(context.Background()) || !f.app.beforeClose(context.Background()) {
		t.Fatal("harus dicegah")
	}
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	early := f.quits
	f.mu.Unlock()
	if early != 0 {
		t.Fatal("menutup sebelum helper selesai")
	}
	close(release)
	<-done
	deadline := time.Now().Add(time.Second)
	for {
		f.mu.Lock()
		n := f.quits
		f.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("quit", n)
		}
		time.Sleep(time.Millisecond)
	}
	f.noTemp()
	if f.app.beforeClose(context.Background()) {
		t.Error("sesudah selesai harus boleh ditutup")
	}
	if res := f.app.VerifyISO(src); res.OK {
		t.Error("pekerjaan baru diterima saat menutup")
	}
}

func TestSaveDialog(t *testing.T) {
	f := newFake(t)
	src := f.iso()
	f.app.saveFile = func(context.Context, fileDialog) (string, error) { return "", nil }
	if res := f.app.SaveISO(f.form(), src); !res.Cancelled || res.Error != "" || f.count("verify") != 0 {
		t.Errorf("%+v", res)
	}
	exists := filepath.Join(t.TempDir(), "ada.iso")
	os.WriteFile(exists, []byte("lama"), 0o600)
	f.app.saveFile = func(context.Context, fileDialog) (string, error) { return exists, nil }
	res := f.app.SaveISO(f.form(), src)
	b, _ := os.ReadFile(exists)
	if res.OK || !strings.Contains(res.Error, "sudah ada") || string(b) != "lama" || f.count("verify") != 0 {
		t.Errorf("%+v", res)
	}
	noext := filepath.Join(t.TempDir(), "server")
	f.app.saveFile = func(context.Context, fileDialog) (string, error) { return noext, nil }
	if res := f.app.SaveISO(f.form(), src); res.Path != noext+".iso" {
		t.Errorf("%+v", res)
	}
}

func TestReadReport(t *testing.T) {
	f := newFake(t)
	f.app.readReport = func(context.Context) (report.Report, error) {
		return report.Report{Status: report.StatusSuccess, Text: "STATUS: BERHASIL"}, report.ErrUnmount
	}
	if r := f.app.ReadReport(); !r.OK || r.Status != "BERHASIL" || r.Text == "" || r.Warning == "" || r.Error != "" {
		t.Errorf("%+v", r)
	}
	f.app.readReport = func(context.Context) (report.Report, error) { return report.Report{}, report.ErrNotFound }
	if r := f.app.ReadReport(); r.OK || r.Error != report.ErrNotFound.Error() {
		t.Errorf("%+v", r)
	}
}

func TestProfile(t *testing.T) {
	f := newFake(t)
	p := filepath.Join(t.TempDir(), "profil.json")
	f.app.saveFile = func(context.Context, fileDialog) (string, error) { return p, nil }
	f.app.openFile = func(context.Context, fileDialog) (string, error) { return p, nil }
	if res := f.app.SaveProfile(f.form()); !res.OK {
		t.Fatalf("%+v", res)
	}
	data, _ := os.ReadFile(p)
	if strings.Contains(string(data), "rahasia") {
		t.Error("password tersimpan")
	}
	got := f.app.LoadProfile()
	if !got.OK || got.Config.Hostname != "server-1" || got.Config.ExtraPackages == nil {
		t.Errorf("%+v", got)
	}
	os.WriteFile(p, []byte("{rusak"), 0o600)
	if got := f.app.LoadProfile(); got.OK || got.Error == "" {
		t.Errorf("%+v", got)
	}
}

func TestFormJSON(t *testing.T) {
	var form Form
	if err := json.Unmarshal([]byte(`{"Hostname":"a","Password":"p","RootGB":50}`), &form); err != nil {
		t.Fatal(err)
	}
	c := form.config()
	if c.Hostname != "a" || c.Password != "p" || c.RootGB != 50 {
		t.Errorf("%+v", c.Hostname)
	}
}

func TestOnDevice(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.iso")
	os.WriteFile(p, []byte("x"), 0o600)
	link := filepath.Join(t.TempDir(), "link.iso")
	os.Symlink(p, link)
	d := device.Device{Path: "/dev/tidak-ada", Mounts: []string{dir}}
	if !onDevice(p, d) || !onDevice(link, d) {
		t.Error("ISO di mount target tidak dikenali")
	}
	if onDevice(p, device.Device{Path: "/dev/tidak-ada", Mounts: []string{dir + "x"}}) {
		t.Error("salah tolak")
	}
}

func TestStartupRemovesStaleTemp(t *testing.T) {
	f := newFake(t)
	cache, _ := f.app.cacheDir()
	stale := filepath.Join(cache, "usb-server-installer", "iso-crash")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	f.app.startup(context.Background())
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("sisa crash masih ada: %v", err)
	}
}

func TestRunningTempSurvivesOtherInstance(t *testing.T) {
	f := newFake(t)
	cache, _ := f.app.cacheDir()
	f.app.writeUSB = func(ctx context.Context, helper string, r writer.Request, p iso.Progress) error {
		tmpdir.Sweep(tmpdir.Base(cache)) // instans lain mulai
		_, err := os.Stat(r.ISO)
		return err
	}
	f.app.build = func(ctx context.Context, src, out string, x autoinstall.Files, p iso.Progress) (string, error) {
		return "abc", os.WriteFile(out, []byte("x"), 0o600)
	}
	if res := f.app.WriteUSB(f.form(), f.iso(), usb(), "Cruzer Blade"); !res.OK {
		t.Fatalf("%+v", res)
	}
	f.noTemp()
}
