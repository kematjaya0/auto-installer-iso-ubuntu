// Package tmpdir membuat folder kerja yang bisa memuat hash password, dan
// menghapus sisanya dari proses yang mati. Setiap folder dikunci (flock) selama
// dipakai, jadi milik instans yang masih berjalan tidak pernah disentuh.
package tmpdir

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Hanya folder dengan awalan ini yang dihapus.
var prefixes = []string{"iso-", "usb-iso-"}

// Diganti di tes.
var uid = os.Geteuid

// Base mengembalikan folder kerja aplikasi di dalam cache pengguna.
func Base(cacheDir string) string { return filepath.Join(cacheDir, "usb-server-installer") }

// Sweep menghapus folder sisa di base. Semua kegagalan diabaikan: yang tidak
// pasti dibiarkan.
func Sweep(base string) {
	unlock, ok := lockBase(base)
	if !ok {
		return
	}
	defer unlock()
	sweep(base)
}

// Create menyapu base lalu membuat folder baru yang terkunci. release menghapus
// folder itu dan harus dipanggil.
func Create(base, pattern string) (dir string, release func(), err error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", nil, err
	}
	// Kunci base menutup celah antara membuat folder dan menguncinya.
	unlock, ok := lockBase(base)
	if ok {
		defer unlock()
		sweep(base)
	}
	dir, err = os.MkdirTemp(base, pattern)
	if err != nil {
		return "", nil, err
	}
	// Sistem file tanpa flock: foldernya tetap dipakai, hanya tidak disapu,
	// karena penyapu juga tidak akan bisa menguncinya.
	held, _ := lock(dir, unix.LOCK_EX|unix.LOCK_NB)
	return dir, func() {
		os.RemoveAll(dir)
		if held != nil {
			held.Close()
		}
	}, nil
}

func lockBase(base string) (unlock func(), ok bool) {
	f, err := os.Open(base)
	if err != nil {
		return nil, false
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		f.Close()
		return nil, false
	}
	return func() { f.Close() }, true
}

// lock membuka folder asli (bukan symlink) milik user ini dan menguncinya.
func lock(dir string, how int) (*os.File, bool) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, false
	}
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || int(st.Uid) != uid() || unix.Flock(int(f.Fd()), how) != nil {
		f.Close()
		return nil, false
	}
	return f, true
}

func sweep(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !hasPrefix(e.Name()) {
			continue
		}
		dir := filepath.Join(base, e.Name())
		if f, ok := lock(dir, unix.LOCK_EX|unix.LOCK_NB); ok {
			os.RemoveAll(dir)
			f.Close()
		}
	}
}

func hasPrefix(name string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
