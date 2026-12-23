package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/unix"

	"usb-server-installer/internal/autoinstall"
	"usb-server-installer/internal/config"
	"usb-server-installer/internal/device"
	"usb-server-installer/internal/iso"
	"usb-server-installer/internal/profile"
	"usb-server-installer/internal/report"
	"usb-server-installer/internal/tmpdir"
	"usb-server-installer/internal/writer"
)

const (
	// helperPath sengaja konstanta: program ini dijalankan sebagai root, jadi
	// tidak boleh bisa diganti lewat env atau argumen.
	helperPath = "/usr/local/libexec/usb-writer"
	sumsURL    = "https://releases.ubuntu.com/26.04/SHA256SUMS"

	// isoExtra adalah perkiraan tambahan ukuran ISO hasil: partisi LAPORAN
	// 40 MiB dan file autoinstall.
	isoExtra        = 41 << 20
	progressEvery   = 100 * time.Millisecond
	listTimeout     = 30 * time.Second
	maxKeyFileBytes = 16 << 10
)

var errBusy = errors.New("masih ada pekerjaan lain yang berjalan, tunggu atau batalkan dulu")

// Form adalah isian dari JS. Config.Password bertag json:"-", jadi password
// diterima lewat kolom terpisah dan tidak pernah dikirim balik.
type Form struct {
	config.Config
	Password string
}

func (f Form) config() config.Config {
	c := f.Config
	c.Password = f.Password
	pkgs := []string{}
	for _, p := range c.ExtraPackages {
		if p = strings.TrimSpace(p); p != "" {
			pkgs = append(pkgs, p)
		}
	}
	c.ExtraPackages = pkgs
	return c
}

// FieldError adalah kesalahan satu kolom; Field memakai nama field Config, atau
// "ISO" dan "Device".
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type Result struct {
	OK        bool         `json:"ok"`
	Cancelled bool         `json:"cancelled"`
	Error     string       `json:"error"`
	Fields    []FieldError `json:"fields"`
	// USBChanged berarti isi USB sudah berubah tetapi belum bisa dipakai.
	USBChanged bool   `json:"usbChanged"`
	Path       string `json:"path"`
}

type USB struct {
	Path     string   `json:"path"`
	Model    string   `json:"model"`
	Serial   string   `json:"serial"`
	Size     int64    `json:"size"`
	Labels   []string `json:"labels"`
	Contents []string `json:"contents"`
}

type DevicesResult struct {
	Devices []USB  `json:"devices"`
	Error   string `json:"error"`
}

type PathResult struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

type ProfileResult struct {
	Result
	Config config.Config `json:"config"`
}

type ReportResult struct {
	OK        bool   `json:"ok"`
	Cancelled bool   `json:"cancelled"`
	Status    string `json:"status"`
	Text      string `json:"text"`
	Warning   string `json:"warning"`
	Error     string `json:"error"`
}

// ProgressEvent dikirim sebagai event "progress". Total 0 berarti tahap yang
// lamanya tidak diketahui.
type ProgressEvent struct {
	Stage string `json:"stage"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
}

type fileDialog struct {
	Title, DefaultName, DefaultDir, FilterName, Pattern string
	ShowHidden                                          bool
}

// deps adalah semua yang menyentuh dunia luar, supaya bisa diganti di tes.
type deps struct {
	verify      func(ctx context.Context, isoPath, url string, p iso.Progress) error
	hash        func(pw string) (string, error)
	render      func(c config.Config, hash, pubKey string) (autoinstall.Files, error)
	build       func(ctx context.Context, src, out string, f autoinstall.Files, p iso.Progress) (string, error)
	listDevices func(ctx context.Context) ([]device.Device, error)
	contents    func(d device.Device) []string
	onDevice    func(path string, d device.Device) bool
	checkHelper func(path string) error
	writeUSB    func(ctx context.Context, helper string, r writer.Request, p iso.Progress) error
	readReport  func(ctx context.Context) (report.Report, error)
	cacheDir    func() (string, error)
	homeDir     func() (string, error)
	openFile    func(ctx context.Context, d fileDialog) (string, error)
	saveFile    func(ctx context.Context, d fileDialog) (string, error)
	emit        func(ctx context.Context, name string, data any)
	quit        func(ctx context.Context)
	now         func() time.Time
}

// isoID mengenali ISO yang sudah diverifikasi tanpa membacanya lagi.
type isoID struct {
	path       string
	dev, inode uint64
	size       int64
	mtime      int64
}

func identify(path string) (isoID, bool) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return isoID{}, false
	}
	return isoID{path, uint64(st.Dev), st.Ino, st.Size, st.Mtim.Nano()}, true
}

type job struct {
	cancel context.CancelFunc
	done   chan struct{}
}

type App struct {
	deps

	mu       sync.Mutex
	ctx      context.Context // konteks Wails
	job      *job
	closing  bool
	verified isoID // hanya disentuh pekerjaan yang sedang berjalan
}

func newApp() *App {
	return &App{deps: deps{
		verify:      iso.Verify,
		hash:        autoinstall.HashPassword,
		render:      autoinstall.Render,
		build:       iso.Build,
		listDevices: device.List,
		contents:    device.Contents,
		onDevice:    onDevice,
		checkHelper: checkHelperFile,
		writeUSB:    writer.Run,
		readReport:  report.Read,
		cacheDir:    os.UserCacheDir,
		homeDir:     os.UserHomeDir,
		openFile:    openFileDialog,
		saveFile:    saveFileDialog,
		emit: func(ctx context.Context, name string, data any) {
			runtime.EventsEmit(ctx, name, data)
		},
		quit: runtime.Quit,
		now:  time.Now,
	}}
}

func openFileDialog(ctx context.Context, d fileDialog) (string, error) {
	return runtime.OpenFileDialog(ctx, runtime.OpenDialogOptions{
		Title:            d.Title,
		DefaultDirectory: d.DefaultDir,
		ShowHiddenFiles:  d.ShowHidden,
		Filters:          []runtime.FileFilter{{DisplayName: d.FilterName, Pattern: d.Pattern}},
	})
}

func saveFileDialog(ctx context.Context, d fileDialog) (string, error) {
	return runtime.SaveFileDialog(ctx, runtime.SaveDialogOptions{
		Title:           d.Title,
		DefaultFilename: d.DefaultName,
		Filters:         []runtime.FileFilter{{DisplayName: d.FilterName, Pattern: d.Pattern}},
	})
}

// Siklus hidup jendela.

func (a *App) startup(ctx context.Context) {
	// Sisa dari aplikasi yang crash bisa memuat hash password.
	if cache, err := a.cacheDir(); err == nil {
		tmpdir.Sweep(tmpdir.Base(cache))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ctx = ctx
}

func (a *App) wailsContext() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ctx
}

// beforeClose mencegah jendela tertutup selagi ada pekerjaan: pekerjaannya
// dibatalkan, ditunggu sampai selesai (termasuk helper root), baru ditutup.
func (a *App) beforeClose(ctx context.Context) bool {
	a.mu.Lock()
	j, first := a.job, !a.closing
	a.closing = a.closing || j != nil
	a.mu.Unlock()
	if j == nil {
		return false
	}
	j.cancel()
	if first {
		a.emit(ctx, "closing", nil)
		go func() {
			<-j.done
			a.quit(ctx)
		}()
	}
	return true
}

func (a *App) quitRequested() {
	ctx := a.wailsContext()
	if ctx == nil { // jendela belum ada, tidak mungkin ada pekerjaan
		os.Exit(1)
	}
	a.quit(ctx)
}

// begin mengambil satu-satunya slot pekerjaan panjang. end harus dipanggil.
func (a *App) begin() (ctx context.Context, end func(), err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job != nil || a.closing {
		return nil, nil, errBusy
	}
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{cancel, make(chan struct{})}
	a.job = j
	return ctx, func() {
		cancel()
		a.mu.Lock()
		a.job = nil
		a.mu.Unlock()
		close(j.done)
	}, nil
}

// Cancel membatalkan pekerjaan yang sedang berjalan, kalau ada.
func (a *App) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job != nil {
		a.job.cancel()
	}
}

// progress membatasi event progres; flush mengirim yang terakhir tertahan.
func (a *App) progress() (report iso.Progress, flush func()) {
	var (
		mu      sync.Mutex
		last    time.Time
		stage   string
		pending *ProgressEvent
	)
	ctx := a.wailsContext()
	report = func(s string, done, total int64) {
		mu.Lock()
		defer mu.Unlock()
		e := ProgressEvent{s, done, total}
		now := a.now()
		if s == stage && (total <= 0 || done < total) && now.Sub(last) < progressEvery {
			pending = &e
			return
		}
		stage, last, pending = s, now, nil
		a.emit(ctx, "progress", e)
	}
	flush = func() {
		mu.Lock()
		defer mu.Unlock()
		if pending != nil {
			a.emit(ctx, "progress", *pending)
			pending = nil
		}
	}
	return report, flush
}

// Isian form.

func (a *App) Defaults() config.Config {
	c := config.Default()
	c.ExtraPackages = []string{}
	return c
}

func fieldErrors(err error) []FieldError {
	out := []FieldError{}
	var walk func(error)
	walk = func(err error) {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			for _, e := range joined.Unwrap() {
				walk(e)
			}
			return
		}
		var fe config.FieldError
		if errors.As(err, &fe) {
			out = append(out, FieldError(fe))
		}
	}
	walk(err)
	return out
}

func (a *App) Validate(f Form) []FieldError { return fieldErrors(f.config().Validate()) }

func (a *App) inputErrors(c config.Config, isoPath string) []FieldError {
	fields := fieldErrors(c.Validate())
	if isoPath == "" {
		fields = append([]FieldError{{"ISO", "Pilih file ISO Ubuntu Server dulu."}}, fields...)
	}
	return fields
}

func (a *App) pick(d fileDialog) PathResult {
	path, err := a.openFile(a.wailsContext(), d)
	if err != nil {
		return PathResult{Error: "dialog file gagal dibuka: " + err.Error()}
	}
	return PathResult{Path: path}
}

func (a *App) PickISO() PathResult {
	return a.pick(fileDialog{Title: "Pilih ISO Ubuntu Server 26.04", FilterName: "ISO (*.iso)", Pattern: "*.iso"})
}

func (a *App) PickSSHKey() PathResult {
	d := fileDialog{Title: "Pilih kunci publik SSH", FilterName: "Kunci publik (*.pub)", Pattern: "*.pub", ShowHidden: true}
	if home, err := a.homeDir(); err == nil {
		if dir := filepath.Join(home, ".ssh"); isDir(dir) {
			d.DefaultDir = dir
		}
	}
	return a.pick(d)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func (a *App) ListSSHKeys() []string {
	keys := []string{}
	home, err := a.homeDir()
	if err != nil {
		return keys
	}
	dir := filepath.Join(home, ".ssh")
	entries, err := os.ReadDir(dir) // sudah terurut
	if err != nil {
		return keys
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && strings.HasSuffix(e.Name(), ".pub") {
			keys = append(keys, path)
		}
	}
	return keys
}

func (a *App) ListDevices() DevicesResult {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()
	res := DevicesResult{Devices: []USB{}}
	devs, err := a.listDevices(ctx)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	for _, d := range devs {
		res.Devices = append(res.Devices, USB{d.Path, d.Model, d.Serial, d.Size,
			append([]string{}, d.Labels...), append([]string{}, a.contents(d)...)})
	}
	return res
}

// Pekerjaan panjang.

func failure(ctx context.Context, err error) Result {
	res := Result{
		Fields:     []FieldError{},
		Error:      err.Error(),
		USBChanged: errors.Is(err, writer.ErrVerify) || errors.Is(err, writer.ErrIncomplete),
		Cancelled:  errors.Is(err, writer.ErrCancelled) || errors.Is(err, context.Canceled) || ctx.Err() != nil,
	}
	if res.Cancelled && !res.USBChanged {
		res.Error = "dibatalkan"
	}
	return res
}

func rejected(message string) Result { return Result{Fields: []FieldError{}, Error: message} }

func invalid(fields []FieldError) Result { return Result{Fields: fields} }

func succeeded(path string) Result { return Result{OK: true, Fields: []FieldError{}, Path: path} }

func (a *App) VerifyISO(isoPath string) Result {
	ctx, end, err := a.begin()
	if err != nil {
		return rejected(err.Error())
	}
	defer end()
	if isoPath == "" {
		return invalid([]FieldError{{"ISO", "Pilih file ISO Ubuntu Server dulu."}})
	}
	p, flush := a.progress()
	defer flush()
	if _, err := a.verifyCached(ctx, isoPath, p); err != nil {
		return failure(ctx, err)
	}
	return succeeded(isoPath)
}

// verifyCached memverifikasi ISO asli, kecuali file yang sama persis sudah
// pernah lolos.
func (a *App) verifyCached(ctx context.Context, isoPath string, p iso.Progress) (isoID, error) {
	before, known := identify(isoPath)
	if known && before == a.verified {
		return before, nil
	}
	p("check", 0, 0)
	err := a.verify(ctx, isoPath, sumsURL, func(_ string, done, total int64) {
		// Dibedakan dari verifikasi baca ulang USB, yang juga bernama "verify".
		p("iso", done, total)
	})
	if err != nil {
		return isoID{}, err
	}
	after, ok := identify(isoPath)
	if !known || !ok || after != before {
		return isoID{}, errISOChanged
	}
	a.verified = after
	return after, nil
}

var errISOChanged = errors.New("file ISO berubah selagi diproses, ulangi")

// buildISO memverifikasi ISO asli lalu membuat ISO autoinstall di out.
func (a *App) buildISO(ctx context.Context, c config.Config, src, out string, p iso.Progress) (string, error) {
	id, err := a.verifyCached(ctx, src, p)
	if err != nil {
		return "", err
	}
	p("prepare", 0, 0)
	hash, err := a.hash(c.Password)
	if err != nil {
		return "", err
	}
	key, err := readPublicKey(c.SSHKeyPath)
	if err != nil {
		return "", err
	}
	files, err := a.render(c, hash, key)
	if err != nil {
		return "", err
	}
	sum, err := a.build(ctx, src, out, files, p)
	if err != nil {
		return "", err
	}
	if now, ok := identify(src); !ok || now != id {
		os.Remove(out) // build tidak pernah menimpa, jadi ini pasti buatan kita
		return "", errISOChanged
	}
	return sum, nil
}

func readPublicKey(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	// O_NONBLOCK: membuka FIFO tidak menggantung.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errors.New("file kunci SSH tidak bisa dibaca")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes))
	if err != nil {
		return "", errors.New("file kunci SSH tidak bisa dibaca")
	}
	return strings.TrimSpace(string(data)), nil
}

func (a *App) SaveISO(f Form, isoPath string) Result {
	ctx, end, err := a.begin()
	if err != nil {
		return rejected(err.Error())
	}
	defer end()
	c := f.config()
	if fields := a.inputErrors(c, isoPath); len(fields) > 0 {
		return invalid(fields)
	}

	out, err := a.saveFile(a.wailsContext(), fileDialog{Title: "Simpan ISO autoinstall",
		DefaultName: c.Hostname + ".iso", FilterName: "ISO (*.iso)", Pattern: "*.iso"})
	switch {
	case err != nil:
		return rejected("dialog file gagal dibuka: " + err.Error())
	case out == "" || ctx.Err() != nil:
		return Result{Cancelled: true, Fields: []FieldError{}}
	}
	if !strings.EqualFold(filepath.Ext(out), ".iso") {
		out += ".iso"
	}
	// Diperiksa sebelum verifikasi yang lama. build tetap menolak menimpa.
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		return rejected(out + " sudah ada atau tidak bisa diperiksa. Pakai nama lain; file lama tidak ditimpa.")
	}

	p, flush := a.progress()
	defer flush()
	if _, err := a.buildISO(ctx, c, isoPath, out, p); err != nil {
		return failure(ctx, err)
	}
	return succeeded(out)
}

// WriteUSB membuat ISO sementara lalu menulisnya ke target. confirmation harus
// sama persis dengan model USB, atau path-nya kalau model kosong.
func (a *App) WriteUSB(f Form, isoPath string, target USB, confirmation string) Result {
	want := target.Model
	if want == "" {
		want = target.Path
	}
	if target.Path == "" {
		return invalid([]FieldError{{"Device", "Pilih USB tujuan dulu."}})
	}
	if confirmation != want {
		return rejected("ketikan konfirmasi tidak sama dengan model USB, tidak ada yang diubah")
	}

	ctx, end, err := a.begin()
	if err != nil {
		return rejected(err.Error())
	}
	defer end()
	c := f.config()
	if fields := a.inputErrors(c, isoPath); len(fields) > 0 {
		return invalid(fields)
	}
	if err := a.checkHelper(helperPath); err != nil {
		return rejected(err.Error())
	}
	if err := a.checkTarget(ctx, isoPath, target); err != nil {
		return failure(ctx, err)
	}

	dir, release, err := a.tempDir()
	if err != nil {
		return rejected("folder sementara tidak bisa dibuat: " + err.Error())
	}
	defer release()

	p, flush := a.progress()
	defer flush()
	out := filepath.Join(dir, "autoinstall.iso")
	sum, err := a.buildISO(ctx, c, isoPath, out, p)
	if err != nil {
		return failure(ctx, err)
	}
	if ctx.Err() != nil {
		return failure(ctx, ctx.Err())
	}
	p("auth", 0, 0)
	err = a.writeUSB(ctx, helperPath, writer.Request{
		Device: target.Path, Serial: target.Serial, Size: target.Size, ISO: out, SHA256: sum,
	}, p)
	if err != nil {
		return failure(ctx, err)
	}
	return succeeded("")
}

// checkTarget menolak lebih awal apa yang kelak juga ditolak helper.
func (a *App) checkTarget(ctx context.Context, isoPath string, target USB) error {
	lctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	devs, err := a.listDevices(lctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(devs, func(d device.Device) bool {
		return d.Path == target.Path && d.Serial == target.Serial && d.Size == target.Size && d.Model == target.Model
	})
	if i < 0 {
		return writer.ErrTargetChanged
	}
	info, err := os.Stat(isoPath)
	if err != nil {
		return fmt.Errorf("file ISO tidak bisa dibaca: %w", err)
	}
	if a.onDevice(isoPath, devs[i]) {
		return errors.New("file ISO asli berada di USB target, yang akan dihapus. Pindahkan dulu ke disk komputer")
	}
	if info.Size()+isoExtra > target.Size {
		return writer.ErrTooSmall
	}
	return nil
}

// tempDir membuat folder 0700 di cache pengguna, bukan /tmp yang sering berupa
// RAM. release menghapusnya.
func (a *App) tempDir() (string, func(), error) {
	cache, err := a.cacheDir()
	if err != nil {
		return "", nil, err
	}
	return tmpdir.Create(tmpdir.Base(cache), "iso-*")
}

// onDevice melaporkan apakah path berada di salah satu partisi d.
func onDevice(path string, d device.Device) bool {
	var file unix.Stat_t
	if unix.Stat(path, &file) == nil {
		for _, p := range append(slices.Clone(d.PartPaths), d.Path) {
			var st unix.Stat_t
			if unix.Stat(p, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFBLK && st.Rdev == file.Dev {
				return true
			}
		}
	}
	// Sebagian sistem file tidak memakai nomor perangkat partisinya.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return slices.ContainsFunc(d.Mounts, func(m string) bool {
		return strings.HasPrefix(path, strings.TrimSuffix(m, "/")+"/")
	})
}

// checkHelperFile memastikan helper dan folder di atasnya hanya bisa diubah root.
func checkHelperFile(path string) error {
	refuse := func(reason string) error {
		return fmt.Errorf("helper penulis USB belum terpasang dengan benar (%s). Dari folder sumber jalankan packaging/build.sh, lalu sudo packaging/install.sh", reason)
	}
	for p, isFile := path, true; ; p, isFile = filepath.Dir(p), false {
		var st unix.Stat_t
		stat := unix.Stat
		if isFile {
			stat = unix.Lstat
		}
		if err := stat(p, &st); err != nil {
			return refuse(p + " tidak ada")
		}
		switch {
		case isFile && st.Mode&unix.S_IFMT != unix.S_IFREG:
			return refuse(p + " bukan file biasa")
		case st.Uid != 0:
			return refuse(p + " bukan milik root")
		// Grup root boleh menulis; grup lain dan semua orang tidak.
		case st.Mode&0o002 != 0 || st.Mode&0o020 != 0 && st.Gid != 0:
			return refuse(p + " bisa diubah selain root")
		}
		if p == filepath.Dir(p) {
			return nil
		}
	}
}

// Profil dan laporan.

var profileDialog = fileDialog{FilterName: "Profil (*.json)", Pattern: "*.json", DefaultName: "profil-server.json"}

func (a *App) SaveProfile(f Form) Result {
	d := profileDialog
	d.Title = "Simpan profil"
	path, err := a.saveFile(a.wailsContext(), d)
	switch {
	case err != nil:
		return rejected("dialog file gagal dibuka: " + err.Error())
	case path == "":
		return Result{Cancelled: true, Fields: []FieldError{}}
	}
	if filepath.Ext(path) == "" {
		path += ".json"
	}
	c := f.config()
	c.Password = ""
	if err := profile.Save(path, c); err != nil {
		return rejected(err.Error())
	}
	return succeeded(path)
}

func (a *App) LoadProfile() ProfileResult {
	res := ProfileResult{Result: Result{Fields: []FieldError{}}, Config: a.Defaults()}
	d := profileDialog
	d.Title = "Muat profil"
	path, err := a.openFile(a.wailsContext(), d)
	switch {
	case err != nil:
		res.Error = "dialog file gagal dibuka: " + err.Error()
		return res
	case path == "":
		res.Cancelled = true
		return res
	}
	c, err := profile.Load(path)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if c.ExtraPackages == nil {
		c.ExtraPackages = []string{}
	}
	res.OK, res.Path, res.Config = true, path, c
	return res
}

func (a *App) ReadReport() ReportResult {
	ctx, end, err := a.begin()
	if err != nil {
		return ReportResult{Error: err.Error()}
	}
	defer end()
	r, err := a.readReport(ctx)
	res := ReportResult{OK: true, Status: r.Status, Text: r.Text}
	switch {
	case errors.Is(err, report.ErrUnmount):
		res.Warning = err.Error()
	case err != nil:
		return ReportResult{Error: err.Error(), Cancelled: ctx.Err() != nil}
	}
	return res
}
