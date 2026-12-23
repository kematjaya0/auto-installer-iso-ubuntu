package tmpdir

import (
	"os"
	"path/filepath"
	"testing"
)

func mkdirWithFile(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(parts...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rahasia"), []byte("$6$x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestSweep(t *testing.T) {
	base := t.TempDir()
	stale := mkdirWithFile(t, base, "iso-111")
	staleWork := mkdirWithFile(t, base, "usb-iso-222")
	other := mkdirWithFile(t, base, "profil")
	target := mkdirWithFile(t, t.TempDir(), "penting")
	link := filepath.Join(base, "iso-333")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "iso-444")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Folder milik instans yang masih berjalan.
	live, release, err := Create(base, "iso-*")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := os.WriteFile(filepath.Join(live, "autoinstall.iso"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	Sweep(base)

	for _, p := range []string{stale, staleWork} {
		if exists(p) {
			t.Errorf("%s belum dihapus", p)
		}
	}
	for _, p := range []string{other, link, filepath.Join(target, "rahasia"), file, filepath.Join(live, "autoinstall.iso")} {
		if !exists(p) {
			t.Errorf("%s ikut terhapus", p)
		}
	}
}

func TestSweepSkipsOtherOwner(t *testing.T) {
	base := t.TempDir()
	dir := mkdirWithFile(t, base, "iso-1")
	old := uid
	uid = func() int { return old() + 1 }
	defer func() { uid = old }()
	Sweep(base)
	if !exists(dir) {
		t.Fatal("folder milik user lain dihapus")
	}
}

func TestCreateSweepsAndReleases(t *testing.T) {
	base := filepath.Join(t.TempDir(), "belum", "ada")
	first, release, err := Create(base, "iso-*")
	if err != nil {
		t.Fatal(err)
	}
	stale := mkdirWithFile(t, base, "iso-lama")
	second, release2, err := Create(base, "usb-iso-*")
	if err != nil {
		t.Fatal(err)
	}
	if exists(stale) {
		t.Error("sisa lama belum dihapus sebelum membuat yang baru")
	}
	if !exists(first) {
		t.Error("folder yang masih dipakai dihapus")
	}
	if info, err := os.Stat(second); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("mode folder baru: %v %v", info, err)
	}
	release()
	release2()
	if exists(first) || exists(second) {
		t.Error("release tidak menghapus folder")
	}
}

func TestSweepMissingBase(t *testing.T) {
	Sweep(filepath.Join(t.TempDir(), "tidak-ada"))
}
