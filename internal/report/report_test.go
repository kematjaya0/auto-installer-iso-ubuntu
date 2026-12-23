package report

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"usb-server-installer/internal/autoinstall"
	"usb-server-installer/internal/config"
)

// cekBios menjalankan cek-bios.sh asli dengan mount tiruan dan mengembalikan
// laporan-bios.txt yang ditulisnya untuk setiap status di autoinstall.yaml.
func cekBios(t *testing.T) map[string][]byte {
	t.Helper()
	c := config.Default()
	c.Hostname, c.Username, c.Password, c.SSHPassword = "server", "kematjaya", "x", true
	files, err := autoinstall.Render(c, "$6$a$b", "")
	if err != nil {
		t.Fatal(err)
	}
	statuses := regexp.MustCompile(`cek-bios\.sh simpan "([^"]*)"`).FindAllSubmatch(files.Autoinstall, -1)

	dir := t.TempDir()
	script := filepath.Join(dir, "cek-bios.sh")
	out := filepath.Join(dir, "hasil.txt")
	for name, body := range map[string]string{
		script:                         string(files.CekBios),
		filepath.Join(dir, "mount"):    "#!/bin/sh\nexit 0\n",
		filepath.Join(dir, "modprobe"): "#!/bin/sh\nexit 0\n",
		filepath.Join(dir, "umount"):   "#!/bin/sh\ncp \"$1/laporan-bios.txt\" '" + out + "'\n",
	} {
		if err := os.WriteFile(name, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	reports := map[string][]byte{}
	for _, m := range statuses {
		cmd := exec.Command("/bin/sh", script, "simpan", string(m[1]))
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "TMPDIR=" + dir}
		if msg, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cek-bios: %v: %s", err, msg)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		reports[string(m[1])] = b
	}
	return reports
}

func TestParseCekBios(t *testing.T) {
	reports := cekBios(t)
	var got []string
	for status, raw := range reports {
		r := Parse(raw)
		got = append(got, r.Status)
		if !strings.HasPrefix(status, r.Status) || r.Status == "" {
			t.Errorf("Status %q untuk %q", r.Status, status)
		}
		if strings.Contains(r.Text, "\r") || !strings.HasPrefix(r.Text, "STATUS: "+status+"\n== Laporan BIOS ") ||
			!strings.Contains(r.Text, "-- Pengaturan BIOS Dell --\n") {
			t.Errorf("Text = %q", r.Text)
		}
	}
	slices.Sort(got)
	want := []string{StatusSuccess, StatusCancelled, StatusStarted, StatusInstalled}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("status = %v, mau %v", got, want)
	}
}

func TestParse(t *testing.T) {
	tests := []struct{ name, in, status, text string }{
		{"kosong", "", "", ""},
		{"BOM dan CRLF", "\ufeffSTATUS: BERHASIL. ok\r\nisi\r\n", StatusSuccess, "STATUS: BERHASIL. ok\nisi\n"},
		{"tanpa keterangan", "STATUS: DIBATALKAN", StatusCancelled, "STATUS: DIBATALKAN"},
		{"tidak dikenal", "STATUS: GAGAL", "", "STATUS: GAGAL"},
		{"awalan mirip", "STATUS: BERHASILKAH", "", "STATUS: BERHASILKAH"},
		{"awalan diikuti kata", "STATUS: BERHASIL SEBAGIAN", "", "STATUS: BERHASIL SEBAGIAN"},
		{"hanya STATUS pertama", "STATUS: aneh\nSTATUS: BERHASIL\n", "", "STATUS: aneh\nSTATUS: BERHASIL\n"},
		{"STATUS tidak di baris satu", "judul\nSTATUS: SUDAH TERPASANG, x\n", StatusInstalled, "judul\nSTATUS: SUDAH TERPASANG, x\n"},
		{"karakter kontrol", "a\x00b\x1b[31mc\td\u202ee\u0085\n", "", "ab[31mc\tde\n"},
		{"bukan UTF-8", "STATUS: BERHASIL\n\xff\xfe!", StatusSuccess, "STATUS: BERHASIL\n\ufffd!"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Parse([]byte(tt.in)); got != (Report{tt.status, tt.text}) {
				t.Errorf("Parse = %q, mau %q", got, Report{tt.status, tt.text})
			}
		})
	}
}

func TestParseLimit(t *testing.T) {
	for name, in := range map[string]string{
		"ascii":      strings.Repeat("a", maxBytes+100),
		"bukan utf8": strings.Repeat("\xffa", maxBytes),
	} {
		got := Parse([]byte(in)).Text
		if len(got) > maxBytes || len(got) < maxBytes-4 || !utf8.ValidString(got) {
			t.Errorf("%s: panjang %d, utf8 %v", name, len(got), utf8.ValidString(got))
		}
	}
}

type node struct {
	Path        string    `json:"path"`
	Type        string    `json:"type"`
	Tran        *string   `json:"tran"`
	Fstype      *string   `json:"fstype"`
	Label       *string   `json:"label"`
	Mountpoints []*string `json:"mountpoints"`
	Children    []node    `json:"children,omitempty"`
}

func p(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func disk(dev, tran string, children ...node) node {
	return node{Path: dev, Type: "disk", Tran: p(tran), Mountpoints: []*string{nil}, Children: children}
}

func part(dev, fstype, label, mount string) node {
	return node{Path: dev, Type: "part", Fstype: p(fstype), Label: p(label), Mountpoints: []*string{p(mount)}}
}

func stick(mount string) node {
	return disk("/dev/sdb", "usb",
		part("/dev/sdb1", "iso9660", "Ubuntu-Server", ""),
		part("/dev/sdb3", "vfat", "LAPORAN", mount))
}

// fake meniru lsblk dan udisksctl.
type fake struct {
	t     *testing.T
	dir   string // folder yang berperan sebagai mount point
	disks []node
	// autoMount meniru pihak lain yang me-mount tepat sebelum kita.
	autoMount              bool
	mountErr, unmountErr   string
	lsblkFailAfterMount    bool
	noMountpointAfterMount bool
	onMount                func()
	calls                  []string
	mounted, unmounted     bool
}

func (f *fake) setMount(mount string) {
	for i := range f.disks {
		for j := range f.disks[i].Children {
			if c := &f.disks[i].Children[j]; c.Label != nil && *c.Label == "LAPORAN" {
				c.Mountpoints = []*string{p(mount)}
			}
		}
	}
}

func (f *fake) run(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	switch {
	case name == "/usr/bin/lsblk" || name == "/bin/lsblk":
		if f.mounted && f.lsblkFailAfterMount {
			return nil, []byte("rusak"), errors.New("exit status 1")
		}
		out, err := json.Marshal(map[string]any{"blockdevices": f.disks})
		return out, nil, err
	case name == "/usr/bin/udisksctl" && args[0] == "mount":
		if f.onMount != nil {
			f.onMount()
			if err := ctx.Err(); err != nil {
				f.t.Errorf("proses mount ikut dibatalkan: %v", err)
			}
		}
		if f.autoMount {
			f.setMount(f.dir)
			return nil, []byte("Error mounting /dev/sdb3: GDBus.Error:org.freedesktop.UDisks2.Error.AlreadyMounted: already mounted"), errors.New("exit status 1")
		}
		if f.mountErr != "" {
			return nil, []byte(f.mountErr), errors.New("exit status 1")
		}
		f.mounted = true
		if !f.noMountpointAfterMount {
			f.setMount(f.dir)
		}
		return []byte("teks yang tidak boleh diurai\n"), nil, nil
	case name == "/usr/bin/udisksctl" && args[0] == "unmount":
		if f.unmountErr != "" {
			return nil, []byte(f.unmountErr), errors.New("exit status 1")
		}
		f.unmounted = true
		f.setMount("")
		return nil, nil, nil
	}
	f.t.Fatalf("perintah tak terduga: %s %v", name, args)
	return nil, nil, nil
}

func newFake(t *testing.T, disks ...node) *fake {
	f := &fake{t: t, dir: t.TempDir(), disks: disks}
	old := run
	run = f.run
	t.Cleanup(func() { run = old })
	return f
}

func (f *fake) report(content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, "laporan-bios.txt"), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) udisks() []string {
	var out []string
	for _, c := range f.calls {
		if rest, ok := strings.CutPrefix(c, "/usr/bin/udisksctl "); ok {
			out = append(out, rest)
		}
	}
	return out
}

var (
	mountCall   = "mount -b /dev/sdb3 --no-user-interaction -o ro"
	unmountCall = "unmount -b /dev/sdb3 --no-user-interaction"
)

const sample = "STATUS: BERHASIL. Cabut USB.\r\n"

var wantReport = Report{StatusSuccess, "STATUS: BERHASIL. Cabut USB.\n"}

func TestReadMounts(t *testing.T) {
	f := newFake(t, stick(""))
	f.report(sample)
	got, err := Read(context.Background())
	if err != nil || got != wantReport {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if c := f.udisks(); !slices.Equal(c, []string{mountCall, unmountCall}) {
		t.Errorf("perintah udisksctl = %q", c)
	}
}

func TestReadAlreadyMounted(t *testing.T) {
	f := newFake(t, stick(""))
	f.setMount(f.dir)
	f.report(sample)
	got, err := Read(context.Background())
	if err != nil || got != wantReport {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if c := f.udisks(); len(c) != 0 {
		t.Errorf("tidak boleh mount/unmount: %q", c)
	}
}

func TestReadAutomountRace(t *testing.T) {
	f := newFake(t, stick(""))
	f.autoMount = true
	f.report(sample)
	got, err := Read(context.Background())
	if err != nil || got != wantReport {
		t.Fatalf("Read = %q, %v", got, err)
	}
	if c := f.udisks(); !slices.Equal(c, []string{mountCall}) {
		t.Errorf("mount milik pihak lain tidak boleh dilepas: %q", c)
	}
}

func TestReadNotFound(t *testing.T) {
	for name, disks := range map[string][]node{
		"tanpa disk":    {},
		"bukan USB":     {disk("/dev/sda", "sata", part("/dev/sda1", "vfat", "LAPORAN", ""))},
		"label beda":    {disk("/dev/sdb", "usb", part("/dev/sdb1", "vfat", "laporan", ""))},
		"bukan vfat":    {disk("/dev/sdb", "usb", part("/dev/sdb1", "ext4", "LAPORAN", ""))},
		"bukan partisi": {{Path: "/dev/sdb", Type: "disk", Tran: p("usb"), Fstype: p("vfat"), Label: p("LAPORAN")}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, disks...)
			_, err := Read(context.Background())
			if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "USB installer") {
				t.Errorf("err = %v", err)
			}
			if c := f.udisks(); len(c) != 0 {
				t.Errorf("perintah udisksctl = %q", c)
			}
		})
	}
}

func TestReadMultiple(t *testing.T) {
	f := newFake(t, stick(""), disk("/dev/sdc", "usb", part("/dev/sdc3", "vfat", "LAPORAN", "")))
	_, err := Read(context.Background())
	if !errors.Is(err, ErrMultiple) || !strings.Contains(err.Error(), "abut") {
		t.Errorf("err = %v", err)
	}
	if c := f.udisks(); len(c) != 0 {
		t.Errorf("perintah udisksctl = %q", c)
	}
}

func TestReadBadFile(t *testing.T) {
	tests := []struct {
		name  string
		setup func(path string) error
		want  string
		is    error
	}{
		{"tidak ada", func(string) error { return nil }, "belum boot dari USB", ErrNoReport},
		{"symlink", func(path string) error { return os.Symlink("/etc/hostname", path) }, "bukan file biasa", nil},
		{"folder", func(path string) error { return os.Mkdir(path, 0o700) }, "bukan file biasa", nil},
		{"fifo", func(path string) error { return syscall.Mkfifo(path, 0o600) }, "bukan file biasa", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t, stick(""))
			if err := tt.setup(filepath.Join(f.dir, "laporan-bios.txt")); err != nil {
				t.Fatal(err)
			}
			got, err := Read(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) || got != (Report{}) {
				t.Errorf("Read = %q, %v", got, err)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, mau %v", err, tt.is)
			}
			if !f.unmounted {
				t.Error("tidak di-unmount")
			}
		})
	}
}

func TestReadMountFails(t *testing.T) {
	for _, code := range []string{"NotAuthorized", "NotAuthorizedCanObtain", "NotAuthorizedDismissed"} {
		f := newFake(t, stick(""))
		f.mountErr = "Error mounting /dev/sdb3: GDBus.Error:org.freedesktop.UDisks2.Error." + code + ": x"
		_, err := Read(context.Background())
		if !errors.Is(err, ErrNotAuthorized) {
			t.Errorf("%s: err = %v", code, err)
		}
		if c := f.udisks(); !slices.Equal(c, []string{mountCall}) {
			t.Errorf("perintah udisksctl = %q", c)
		}
	}
	f := newFake(t, stick(""))
	f.mountErr = "wrong fs type"
	_, err := Read(context.Background())
	if err == nil || errors.Is(err, ErrNotAuthorized) || !strings.Contains(err.Error(), "wrong fs type") {
		t.Errorf("err = %v", err)
	}
}

func TestReadFailsAfterMount(t *testing.T) {
	for name, set := range map[string]func(*fake){
		"lsblk gagal":       func(f *fake) { f.lsblkFailAfterMount = true },
		"tanpa mount point": func(f *fake) { f.noMountpointAfterMount = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, stick(""))
			set(f)
			if _, err := Read(context.Background()); err == nil {
				t.Error("harus gagal")
			}
			if !f.unmounted {
				t.Error("tidak di-unmount")
			}
		})
	}
}

func TestReadCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newFake(t, stick(""))
	f.report(sample)
	f.onMount = cancel
	got, err := Read(ctx)
	if !errors.Is(err, context.Canceled) || got != (Report{}) {
		t.Errorf("Read = %q, %v", got, err)
	}
	if !f.unmounted {
		t.Error("tidak di-unmount setelah batal")
	}

	f = newFake(t, stick(""))
	if _, err := Read(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if c := f.udisks(); len(c) != 0 {
		t.Errorf("ctx sudah batal tetapi menjalankan %q", c)
	}
}

func TestReadUnmountFails(t *testing.T) {
	f := newFake(t, stick(""))
	f.report(sample)
	f.unmountErr = "target is busy"
	got, err := Read(context.Background())
	if !errors.Is(err, ErrUnmount) || got != wantReport {
		t.Errorf("Read = %q, %v", got, err)
	}
}

func TestExecCommand(t *testing.T) {
	stdout, stderr, err := execCommand(context.Background(), "/bin/sh", "-c", `echo "$LC_ALL"; echo salah >&2; exit 3`)
	if string(stdout) != "C\n" || string(stderr) != "salah\n" || err == nil {
		t.Errorf("%q %q %v", stdout, stderr, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := execCommand(ctx, "/bin/sleep", "5"); err == nil {
		t.Error("harus dihentikan")
	}
}
