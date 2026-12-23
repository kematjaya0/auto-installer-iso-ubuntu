package iso

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"usb-server-installer/internal/autoinstall"
)

const secretHash = "$6$garamrahasia$hashyangtidakbolehbocor"

var testFiles = autoinstall.Files{
	Autoinstall: []byte("autoinstall:\n  identity:\n    password: " + secretHash + "\n"),
	GrubCfg:     []byte("menuentry \"baru\" {}\n"),
	CekBios:     []byte("#!/bin/sh\nexit 0\n"),
}

// Nama yang sengaja memuat karakter yang biasanya merepotkan.
const awkward = `it's "a":b=c, d*?[e] $f é\g`

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, stderr.String())
	}
	return stdout.String()
}

// smallISO membuat ISO kecil dengan md5sum.txt, grub.cfg, dan boot El Torito.
func smallISO(t *testing.T, path string) {
	t.Helper()
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, "boot/grub"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(tree, "boot/grub/grub.cfg"), []byte("lama\n"))
	write(t, filepath.Join(tree, "boot/eltorito.img"), make([]byte, 2048))
	write(t, filepath.Join(tree, "md5sum.txt"),
		[]byte("aaaa  ./boot/grub/grub.cfg\nbbbb  ./casper/vmlinuz\n"))
	run(t, "xorriso", "-no_rc", "-as", "mkisofs", "-r", "-V", "UJI", "-b", "boot/eltorito.img",
		"-no-emul-boot", "-boot-load-size", "4", "-o", path, tree)
}

func extract(t *testing.T, isoPath, name string) []byte {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "x")
	run(t, "xorriso", "-no_rc", "-osirrox", "on", "-indev", "stdio:"+isoPath, "-extract", name, dst)
	return read(t, dst)
}

// setup menyiapkan src, folder tujuan, dan TMPDIR tersendiri.
func setup(t *testing.T) (src, outDir, tmp string) {
	t.Helper()
	tmp, outDir = t.TempDir(), t.TempDir()
	src = filepath.Join(t.TempDir(), "asli.iso")
	smallISO(t, src)
	t.Setenv("TMPDIR", tmp)
	// Folder kerja diarahkan ke TMPDIR tes, bukan cache pengguna.
	old := workBase
	workBase = func() (string, error) { return os.Getenv("TMPDIR"), nil }
	t.Cleanup(func() { workBase = old })
	return src, outDir, tmp
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func wantEmpty(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if n := names(t, d); len(n) != 0 {
			t.Errorf("%s masih berisi %q", d, n)
		}
	}
}

// fakeXorriso membungkus xorriso asli: langkah yang menulis ISO diganti body.
// Di dalam body, $part adalah file keluaran.
func fakeXorriso(t *testing.T, body string) {
	t.Helper()
	real, err := exec.LookPath("xorriso")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := `#!/bin/sh
part= prev=
for a in "$@"; do
  [ "$prev" = -outdev ] && part=${a#stdio:}
  prev=$a
done
if [ -n "$part" ]; then
` + body + `
fi
exec '` + real + `' "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "xorriso"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func sumsServer(t *testing.T, status int, body string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestVerify(t *testing.T) {
	data := bytes.Repeat([]byte("iso"), 1<<20)
	path := filepath.Join(t.TempDir(), "ubuntu uji.iso")
	write(t, path, data)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	other := strings.Repeat("0", 64)
	list := other + " *ubuntu uji.iso.zsync\n" + other + " *xubuntu uji.iso\n" + sum + " *ubuntu uji.iso\n"
	url := sumsServer(t, 200, list)

	var done, total int64
	err := Verify(context.Background(), path, url, func(stage string, d, n int64) {
		if stage != "verify" || d < done {
			t.Errorf("progres %q %d setelah %d", stage, d, done)
		}
		done, total = d, n
	})
	if err != nil || done != int64(len(data)) || total != done {
		t.Fatalf("cocok: err=%v progres=%d/%d", err, done, total)
	}

	changed := slices.Clone(data)
	changed[len(changed)/2] ^= 1
	write(t, path, changed)
	if err := Verify(context.Background(), path, url, nil); !errors.Is(err, ErrChecksum) {
		t.Errorf("satu byte berubah: %v", err)
	}

	unknown := sumsServer(t, 200, other+" *ubuntu uji.iso.zsync\n")
	if err := Verify(context.Background(), path, unknown, nil); !errors.Is(err, ErrUnknownISO) {
		t.Errorf("nama tidak terdaftar: %v", err)
	}

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for name, u := range map[string]string{
		"status 500":       sumsServer(t, 500, list),
		"tidak tersambung": gone.URL,
		"bukan daftar":     sumsServer(t, 200, "<html>login hotel</html>"),
	} {
		hashed := false
		err := Verify(context.Background(), path, u, func(string, int64, int64) { hashed = true })
		if err == nil || errors.Is(err, ErrChecksum) || errors.Is(err, ErrUnknownISO) ||
			!strings.Contains(err.Error(), "checksum") || hashed {
			t.Errorf("%s: err=%v hash=%v", name, err, hashed)
		}
	}
}

func TestVerifyCancel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.iso")
	write(t, path, make([]byte, 8<<20))
	url := sumsServer(t, 200, strings.Repeat("0", 64)+" *a.iso\n")
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err := Verify(ctx, path, url, func(string, int64, int64) { calls++; cancel() })
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}

	block := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer s.Close()
	defer close(block)
	ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := Verify(ctx, path, s.URL, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("batal saat mengunduh: %v", err)
	}
	if httpClient.Timeout <= 0 {
		t.Error("HTTP tanpa timeout")
	}
}

func TestBuild(t *testing.T) {
	for _, name := range []string{"biasa", awkward} {
		t.Run(name, func(t *testing.T) {
			src, outDir, tmp := setup(t)
			dir := filepath.Join(outDir, name)
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			odd := filepath.Join(dir, name+".asli.iso")
			if err := os.Rename(src, odd); err != nil {
				t.Fatal(err)
			}
			odd2 := filepath.Join(tmp, name)
			if err := os.Mkdir(odd2, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", odd2)
			out := filepath.Join(dir, name+".iso")

			var stages []string
			sum, err := Build(context.Background(), odd, out, testFiles, func(stage string, done, total int64) {
				if done > total {
					t.Errorf("progres %s %d/%d", stage, done, total)
				}
				if len(stages) == 0 || stages[len(stages)-1] != stage {
					stages = append(stages, stage)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"build", "checksum"}; !slices.Equal(stages, want) {
				t.Errorf("tahap %q, ingin %q", stages, want)
			}
			if want := fmt.Sprintf("%x", sha256.Sum256(read(t, out))); sum != want {
				t.Errorf("sha256 %s, ingin %s", sum, want)
			}
			info, err := os.Stat(out)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("mode %v %v", info.Mode(), err)
			}
			for n, want := range map[string][]byte{
				"/autoinstall.yaml":   testFiles.Autoinstall,
				"/cek-bios.sh":        testFiles.CekBios,
				"/boot/grub/grub.cfg": testFiles.GrubCfg,
				"/md5sum.txt": []byte(fmt.Sprintf("bbbb  ./casper/vmlinuz\n%x  ./boot/grub/grub.cfg\n",
					md5.Sum(testFiles.GrubCfg))),
			} {
				if got := extract(t, out, n); !bytes.Equal(got, want) {
					t.Errorf("%s = %q, ingin %q", n, got, want)
				}
			}
			if got := names(t, dir); len(got) != 2 {
				t.Errorf("sisa file di tujuan: %q", got)
			}
			wantEmpty(t, odd2)
		})
	}
}

func TestBuildRefusesExisting(t *testing.T) {
	src, outDir, tmp := setup(t)
	original := read(t, src)
	refused := func(name, out, mention string) {
		t.Helper()
		_, err := Build(context.Background(), src, out, testFiles, nil)
		if err == nil || !strings.Contains(err.Error(), mention) {
			t.Errorf("%s: err = %v, ingin memuat %q", name, err, mention)
		}
		wantEmpty(t, tmp)
	}

	out := filepath.Join(outDir, "ada.iso")
	write(t, out, []byte("punya orang"))
	refused("out ada", out, "sudah ada")
	if string(read(t, out)) != "punya orang" {
		t.Error("out berubah")
	}

	other := filepath.Join(outDir, "baru.iso")
	write(t, other+".part", []byte("sisa"))
	refused("part ada", other, other+".part")
	if string(read(t, other+".part")) != "sisa" {
		t.Error("file .part milik orang lain berubah")
	}
	if _, err := os.Lstat(other); err == nil {
		t.Error("out terbuat")
	}

	dangling := filepath.Join(outDir, "gantung.iso")
	if err := os.Symlink(filepath.Join(outDir, "tidak-ada"), dangling); err != nil {
		t.Fatal(err)
	}
	refused("symlink gantung", dangling, "sudah ada")

	link := filepath.Join(outDir, "tautan.iso")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	refused("src = out", src, "sama")
	refused("out symlink ke src", link, "sama")
	if !bytes.Equal(read(t, src), original) {
		t.Error("src berubah")
	}
}

func TestBuildDoesNotOverwriteLateOut(t *testing.T) {
	fallback := func(string, string) error { return unix.EINVAL }
	for name, rename := range map[string]func(string, string) error{"renameat2": nil, "cadangan": fallback} {
		t.Run(name, func(t *testing.T) {
			src, outDir, tmp := setup(t)
			if rename != nil {
				old := renameNoReplace
				renameNoReplace = rename
				t.Cleanup(func() { renameNoReplace = old })
			}
			out := filepath.Join(outDir, "hasil.iso")
			_, err := Build(context.Background(), src, out, testFiles, func(stage string, _, _ int64) {
				if stage == "checksum" {
					write(t, out, []byte("muncul belakangan"))
				}
			})
			if err == nil || !strings.Contains(err.Error(), "sudah ada") {
				t.Fatalf("err = %v", err)
			}
			if string(read(t, out)) != "muncul belakangan" {
				t.Error("out ditimpa")
			}
			if got := names(t, outDir); len(got) != 1 {
				t.Errorf("sisa: %q", got)
			}
			wantEmpty(t, tmp)

			// Tanpa gangguan, jalur yang sama tetap menghasilkan file 0600.
			if err := os.Remove(out); err != nil {
				t.Fatal(err)
			}
			if _, err := Build(context.Background(), src, out, testFiles, nil); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(out)
			if err != nil || info.Mode().Perm() != 0o600 || info.Size() == 0 {
				t.Errorf("%v %v", info, err)
			}
			if got := names(t, outDir); len(got) != 1 {
				t.Errorf("sisa: %q", got)
			}
		})
	}
}

func TestBuildCleansUp(t *testing.T) {
	t.Run("xorriso gagal", func(t *testing.T) {
		src, outDir, tmp := setup(t)
		// Cek mode selagi file masih ada, lalu gagal dengan log yang memuat hash.
		modes := filepath.Join(t.TempDir(), "modes")
		fakeXorriso(t, `echo setengah > "$part"
stat -c '%a' "$part" "$TMPDIR"/* "$TMPDIR"/*/autoinstall.yaml > '`+modes+`'
i=0; while [ $i -lt 1000 ]; do echo "baris log $i"; i=$((i+1)); done
echo 'xorriso : FAILURE : password `+secretHash+` ujung-log' >&2
exit 5`)
		_, err := Build(context.Background(), src, filepath.Join(outDir, "h.iso"), testFiles, nil)
		if err == nil || !strings.Contains(err.Error(), "ujung-log") {
			t.Fatalf("err = %v", err)
		}
		for _, leak := range []string{secretHash, "garamrahasia", "hashyangtidak", "baris log 1\n"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("pesan memuat %q: %v", leak, err)
			}
		}
		if got := string(read(t, modes)); got != "600\n700\n600\n" {
			t.Errorf("mode part, workdir, autoinstall = %q", got)
		}
		wantEmpty(t, outDir, tmp)
	})

	t.Run("src bukan ISO", func(t *testing.T) {
		src, outDir, tmp := setup(t)
		write(t, src, bytes.Repeat([]byte("x"), 1<<20))
		_, err := Build(context.Background(), src, filepath.Join(outDir, "h.iso"), testFiles, nil)
		if err == nil || !strings.Contains(err.Error(), "md5sum.txt") {
			t.Fatalf("err = %v", err)
		}
		wantEmpty(t, outDir, tmp)
	})

	t.Run("batal saat xorriso jalan", func(t *testing.T) {
		src, outDir, tmp := setup(t)
		pidFile := filepath.Join(t.TempDir(), "pid")
		fakeXorriso(t, `echo setengah > "$part"
echo $$ > '`+pidFile+`'
exec sleep 60`)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			for ctx.Err() == nil {
				if b, _ := os.ReadFile(pidFile); strings.HasSuffix(string(b), "\n") {
					cancel()
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		start := time.Now()
		_, err := Build(ctx, src, filepath.Join(outDir, "h.iso"), testFiles, nil)
		if !errors.Is(err, context.Canceled) || time.Since(start) > 30*time.Second {
			t.Fatalf("err = %v setelah %v", err, time.Since(start))
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(read(t, pidFile))))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("proses xorriso %d masih ada: %v", pid, err)
		}
		wantEmpty(t, outDir, tmp)
	})

	t.Run("batal saat checksum", func(t *testing.T) {
		src, outDir, tmp := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		_, err := Build(ctx, src, filepath.Join(outDir, "h.iso"), testFiles, func(stage string, _, _ int64) {
			if stage == "checksum" {
				cancel()
			}
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		wantEmpty(t, outDir, tmp)
	})

	t.Run("ruang kurang", func(t *testing.T) {
		src, outDir, tmp := setup(t)
		info, err := os.Stat(src)
		if err != nil {
			t.Fatal(err)
		}
		old := freeSpace
		t.Cleanup(func() { freeSpace = old })
		freeSpace = func(string) (uint64, error) { return uint64(info.Size()) + 100<<20 - 1, nil }
		_, err = Build(context.Background(), src, filepath.Join(outDir, "h.iso"), testFiles, nil)
		if err == nil || !strings.Contains(err.Error(), "butuh 101 MiB") ||
			!strings.Contains(err.Error(), "tersedia 100 MiB") {
			t.Fatalf("err = %v", err)
		}
		wantEmpty(t, outDir, tmp)
	})

	t.Run("isi kosong", func(t *testing.T) {
		src, outDir, tmp := setup(t)
		_, err := Build(context.Background(), src, filepath.Join(outDir, "h.iso"), autoinstall.Files{}, nil)
		if err == nil {
			t.Fatal("tanpa error")
		}
		wantEmpty(t, outDir, tmp)
	})
}

var (
	// Kolom LBA dibuang karena bergeser mengikuti isi.
	bootLine = []string{"El Torito boot img :", "El Torito img path :", "El Torito img opts :",
		"System area options:", "System area summary:", "Partition offset   :"}
)

func elTorito(t *testing.T, isoPath string) []string {
	t.Helper()
	report := run(t, "xorriso", "-no_rc", "-indev", "stdio:"+isoPath,
		"-report_el_torito", "plain", "-report_system_area", "plain")
	var out []string
	for _, line := range strings.Split(report, "\n") {
		for _, prefix := range bootLine {
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			if prefix == bootLine[0] {
				line = strings.Join(strings.Fields(line)[:12], " ")
			}
			out = append(out, line)
		}
	}
	return out
}

// gpt mengembalikan "tipe flags ukuran" dan awal tiap partisi.
func gpt(t *testing.T, isoPath string) (parts []string, starts []int64) {
	t.Helper()
	report := run(t, "xorriso", "-no_rc", "-indev", "stdio:"+isoPath, "-report_system_area", "plain")
	var guid, flags string
	for _, line := range strings.Split(report, "\n") {
		f := strings.Fields(line)
		switch {
		case strings.HasPrefix(line, "GPT type GUID"):
			guid = f[len(f)-1]
		case strings.HasPrefix(line, "GPT partition flags"):
			flags = f[len(f)-1]
		case strings.HasPrefix(line, "GPT start and size"):
			start, err := strconv.ParseInt(f[len(f)-2], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			parts, starts = append(parts, guid+" "+flags+" "+f[len(f)-1]), append(starts, start)
		}
	}
	return parts, starts
}

func TestBuildReal(t *testing.T) {
	real := os.Getenv("UBUNTU_ISO")
	if real == "" {
		t.Skip("set UBUNTU_ISO untuk menjalankan")
	}
	real, err := filepath.Abs(real)
	if err != nil {
		t.Fatal(err)
	}
	// Nama aneh juga diuji di sini: hanya ISO asli yang memakai interval reader xorriso.
	dir := filepath.Join(t.TempDir(), awkward)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, awkward+".asli.iso")
	if err := os.Symlink(real, src); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, awkward+".iso")

	start := time.Now()
	sum, err := Build(context.Background(), src, out, testFiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Build %v", time.Since(start).Round(time.Second))

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		t.Errorf("sha256 %s, file %s", sum, got)
	}
	if info, err := f.Stat(); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", info.Mode(), err)
	}

	for n, want := range map[string][]byte{
		"/autoinstall.yaml": testFiles.Autoinstall, "/cek-bios.sh": testFiles.CekBios,
		"/boot/grub/grub.cfg": testFiles.GrubCfg,
	} {
		if got := extract(t, out, n); !bytes.Equal(got, want) {
			t.Errorf("%s berbeda", n)
		}
	}
	var want []string
	for _, line := range strings.Split(strings.TrimSuffix(string(extract(t, real, "/md5sum.txt")), "\n"), "\n") {
		if !strings.HasSuffix(line, " ./boot/grub/grub.cfg") {
			want = append(want, line)
		}
	}
	want = append(want, fmt.Sprintf("%x  ./boot/grub/grub.cfg", md5.Sum(testFiles.GrubCfg)))
	if got := string(extract(t, out, "/md5sum.txt")); got != strings.Join(want, "\n")+"\n" {
		t.Error("md5sum.txt tidak sesuai")
	}

	boot := elTorito(t, out)
	if want := elTorito(t, real); !slices.Equal(boot, want) {
		t.Errorf("boot:\n%s\ningin seperti ISO asli:\n%s", strings.Join(boot, "\n"), strings.Join(want, "\n"))
	}
	all := strings.Join(boot, "\n")
	for _, s := range []string{"BIOS", "UEFI", "grub2-mbr", "GPT"} {
		if !strings.Contains(all, s) {
			t.Errorf("laporan boot tanpa %s", s)
		}
	}

	parts, starts := gpt(t, out)
	srcParts, _ := gpt(t, real)
	if len(parts) != 3 {
		t.Fatalf("partisi %q", parts)
	}
	const basicData = "a2a0d0ebe5b9334487c068b6b72699c7"
	if parts[1] != srcParts[1] {
		t.Errorf("partisi EFI %q, asli %q", parts[1], srcParts[1])
	}
	if !strings.HasPrefix(parts[0], basicData+" 0x1000000000000001 ") || starts[0] != 64 {
		t.Errorf("partisi ISO %q mulai %d", parts[0], starts[0])
	}
	if want := basicData + " 0x0000000000000000 81920"; parts[2] != want {
		t.Errorf("partisi LAPORAN %q, ingin %q", parts[2], want)
	}
	sector := make([]byte, 512)
	if _, err := f.ReadAt(sector, starts[2]*512); err != nil {
		t.Fatal(err)
	}
	// Label dan jenis di boot sector FAT32.
	if got := string(sector[71:90]); got != "LAPORAN    FAT32   " {
		t.Errorf("boot sector partisi 3: %q", got)
	}
}

func TestWorkDirInCache(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	base, err := workBase()
	if err != nil || base != filepath.Join(cache, "usb-server-installer") {
		t.Fatalf("%q %v", base, err)
	}
}

func TestBuildRemovesStaleWork(t *testing.T) {
	src, outDir, tmp := setup(t)
	stale := filepath.Join(tmp, "usb-iso-crash")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(context.Background(), src, filepath.Join(outDir, "h.iso"), testFiles, nil); err != nil {
		t.Fatal(err)
	}
	wantEmpty(t, tmp)
}
