package packaging

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	ui      = "usr/local/bin/usb-server-installer"
	helper  = "usr/local/libexec/usb-writer"
	desktop = "usr/local/share/applications/usb-server-installer.desktop"
)

// source menyiapkan salinan pohon sumber dengan binary tiruan.
func source(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	for name, from := range map[string]string{
		"packaging/install.sh":                   "install.sh",
		"packaging/usb-server-installer.desktop": "usb-server-installer.desktop",
		"build/bin/usb-server-installer":         "",
		"build/bin/usb-writer":                   "",
	} {
		data := []byte("isi " + name)
		if from != "" {
			var err error
			if data, err = os.ReadFile(from); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return src
}

func install(src, destdir string, args ...string) (string, error) {
	cmd := exec.Command("sh", append([]string{filepath.Join(src, "packaging/install.sh")}, args...)...)
	cmd.Env = []string{"DESTDIR=" + destdir}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func files(t *testing.T, root string) map[string]os.FileMode {
	t.Helper()
	got := map[string]os.FileMode{}
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			info, err := d.Info()
			if err != nil {
				t.Fatal(err)
			}
			rel, _ := filepath.Rel(root, p)
			got[rel] = info.Mode().Perm()
		}
		return nil
	})
	return got
}

func TestInstallAndUninstall(t *testing.T) {
	src, dest := source(t), t.TempDir()
	for range 2 { // memasang ulang harus aman
		if out, err := install(src, dest); err != nil {
			t.Fatal(out)
		}
	}
	got := files(t, dest)
	want := map[string]os.FileMode{ui: 0o755, helper: 0o755, desktop: 0o644}
	if len(got) != len(want) {
		t.Fatalf("file: %v", got)
	}
	for name, mode := range want {
		if got[name] != mode {
			t.Errorf("%s: %o, ingin %o", name, got[name], mode)
		}
	}
	other := filepath.Join(dest, "usr/local/bin/milik-orang")
	if err := os.WriteFile(other, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := install(src, dest, "--uninstall"); err != nil {
		t.Fatal(out)
	}
	if got := files(t, dest); len(got) != 1 {
		t.Errorf("sesudah uninstall: %v", got)
	}
}

func TestInstallRefuses(t *testing.T) {
	t.Run("binary tidak ada", func(t *testing.T) {
		src, dest := source(t), t.TempDir()
		os.Remove(filepath.Join(src, "build/bin/usb-writer"))
		out, err := install(src, dest)
		if err == nil || !strings.Contains(out, "packaging/build.sh") || len(files(t, dest)) != 0 {
			t.Fatalf("%v %s", err, out)
		}
	})
	t.Run("binary symlink", func(t *testing.T) {
		src, dest := source(t), t.TempDir()
		bin := filepath.Join(src, "build/bin/usb-writer")
		os.Remove(bin)
		os.Symlink("/etc/hostname", bin)
		if _, err := install(src, dest); err == nil || len(files(t, dest)) != 0 {
			t.Fatal("symlink diterima")
		}
	})
	t.Run("DESTDIR relatif", func(t *testing.T) {
		if _, err := install(source(t), "relatif"); err == nil {
			t.Fatal("diterima")
		}
	})
	t.Run("argumen asing", func(t *testing.T) {
		dest := t.TempDir()
		if _, err := install(source(t), dest, "--hapus"); err == nil || len(files(t, dest)) != 0 {
			t.Fatal("diterima")
		}
	})
	t.Run("tanpa root", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("sedang root")
		}
		out, err := install(source(t), "")
		if err == nil || !strings.Contains(out, "root") {
			t.Fatalf("%v %s", err, out)
		}
	})
}
