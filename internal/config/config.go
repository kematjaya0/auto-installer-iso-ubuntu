// Package config memuat pengaturan server yang akan dipasang beserta validasinya.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Config adalah pengaturan server yang diisi di UI.
type Config struct {
	Hostname, Username, Timezone string
	Password                     string `json:"-"`
	SSHKeyPath                   string
	SSHPassword                  bool
	RootGB, SwapGB, VarGB        int
	Docker, Tailscale            bool
	ExtraPackages                []string
}

// FieldError adalah kesalahan satu kolom. Field memakai nama field Config.
type FieldError struct{ Field, Message string }

func (e FieldError) Error() string { return e.Field + ": " + e.Message }

const (
	minRootGB = 20
	minVarGB  = 20
	// maxGB menjaga MinSSDGB tidak overflow.
	maxGB = 1_000_000
	// openssl passwd memotong password yang lebih panjang tanpa gagal.
	maxPasswordBytes = 256
	maxKeyFileBytes  = 16 << 10
)

var (
	hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	usernameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	packageRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)
)

// Akun dan grup yang sudah dipakai Ubuntu Server atau paket yang dipasang.
var reservedUsernames = strings.Fields(`
	root daemon bin sys sync games man lp mail news uucp proxy www-data backup list irc
	gnats nobody nogroup _apt messagebus sshd ssh syslog uuidd tcpdump tss landscape
	pollinate fwupd-refresh polkitd lxd usbmux dnsmasq admin sudo docker adm tty disk
	kmem dialout fax voice cdrom floppy tape audio dip operator src shadow utmp video
	sasl plugdev staff users crontab netdev input kvm render sgx lpadmin rdma clock
`)

// Default mengembalikan isian awal form.
func Default() Config {
	return Config{
		Timezone: "Asia/Jakarta",
		RootGB:   50,
		SwapGB:   8,
		VarGB:    350,
		Docker:   true,
	}
}

// MinSSDGB adalah ukuran SSD terkecil: /boot/efi dan /boot (dibulatkan 4 GB) plus LVM.
func (c Config) MinSSDGB() int { return 4 + c.RootGB + c.SwapGB + c.VarGB }

// Validate mengembalikan paling banyak satu FieldError per kolom, digabung
// dengan errors.Join. Pesan tidak pernah memuat nilai yang diisikan.
func (c Config) Validate() error {
	var errs []error
	add := func(field, message string) {
		if message != "" {
			errs = append(errs, FieldError{field, message})
		}
	}

	if !hostnameRe.MatchString(c.Hostname) {
		add("Hostname", "Hostname harus 1-63 huruf, angka, atau tanda -, dan tidak diawali atau diakhiri -.")
	}
	add("Username", checkUsername(c.Username))
	add("Password", checkPassword(c.Password))
	add("Timezone", checkTimezone(c.Timezone))
	switch {
	case c.SSHKeyPath != "":
		add("SSHKeyPath", checkPublicKey(c.SSHKeyPath))
	case !c.SSHPassword:
		add("SSHKeyPath", "Pilih kunci publik SSH atau aktifkan login SSH dengan password.")
	}
	add("RootGB", checkSize("/", c.RootGB, minRootGB))
	add("SwapGB", checkSize("swap", c.SwapGB, 0))
	add("VarGB", checkSize("/var", c.VarGB, minVarGB))
	add("ExtraPackages", checkPackages(c.ExtraPackages))

	return errors.Join(errs...)
}

func checkUsername(u string) string {
	switch {
	case !usernameRe.MatchString(u):
		return "Username harus 1-32 karakter: huruf kecil, angka, _ atau -, diawali huruf kecil atau _."
	case slices.Contains(reservedUsernames, u) || strings.HasPrefix(u, "systemd-"):
		return "Username sudah dipakai oleh sistem, pilih nama lain."
	}
	return ""
}

func checkPassword(pw string) string {
	switch {
	case pw == "":
		return "Password wajib diisi."
	case strings.ContainsAny(pw, "\x00\r\n"):
		return "Password tidak boleh memuat baris baru atau karakter nol."
	case len(pw) > maxPasswordBytes:
		return fmt.Sprintf("Password maksimal %d byte.", maxPasswordBytes)
	}
	return ""
}

func checkTimezone(tz string) string {
	const msg = "Timezone tidak dikenal, contoh yang benar: Asia/Jakarta."
	// time.LoadLocation menerima nama-nama ini, tetapi bukan timezone untuk server.
	switch {
	case tz == "", tz == "Local", tz == "localtime", tz == "posixrules",
		strings.HasPrefix(tz, "posix/"), strings.HasPrefix(tz, "right/"):
		return msg
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return msg
	}
	return ""
}

func checkSize(name string, got, minimum int) string {
	if got < minimum || got > maxGB {
		return fmt.Sprintf("Ukuran %s harus antara %d dan %d GB.", name, minimum, maxGB)
	}
	return ""
}

func checkPackages(pkgs []string) string {
	for i, p := range pkgs {
		// Akhiran "-" membuat apt menghapus paket, bukan memasangnya.
		if !packageRe.MatchString(p) || strings.HasSuffix(p, "-") {
			return fmt.Sprintf("Nama paket ke-%d tidak sah.", i+1)
		}
	}
	return ""
}

func checkPublicKey(path string) string {
	const (
		unreadable = "File kunci SSH tidak bisa dibaca."
		invalid    = "File yang dipilih bukan kunci publik OpenSSH yang sah (biasanya berakhiran .pub)."
	)
	// Stat dulu: membuka FIFO bisa menggantung.
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "File kunci SSH tidak ditemukan."
	case err != nil:
		return unreadable
	case !info.Mode().IsRegular():
		return "Kunci SSH yang dipilih bukan file biasa."
	}
	f, err := os.Open(path)
	if err != nil {
		return unreadable
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileBytes+1))
	if err != nil {
		return unreadable
	}
	if bytes.Contains(data, []byte("PRIVATE KEY")) {
		return "Yang dipilih adalah kunci privat. Pilih kunci publiknya (file .pub)."
	}
	if len(data) > maxKeyFileBytes {
		return "File kunci SSH terlalu besar untuk sebuah kunci publik."
	}

	line := strings.TrimSpace(string(data))
	if strings.ContainsAny(line, "\r\n") {
		return "File kunci SSH harus berisi tepat satu kunci publik."
	}
	key, _, options, _, err := ssh.ParseAuthorizedKey([]byte(line))
	// ParseAuthorizedKey tidak mencocokkan nama tipe di awal baris dengan isinya.
	if err != nil || len(options) > 0 || strings.Fields(line)[0] != key.Type() {
		return invalid
	}
	if _, isCert := key.(*ssh.Certificate); isCert || key.Type() == ssh.InsecureKeyAlgoDSA {
		return "Jenis kunci SSH ini tidak didukung, pakai Ed25519 atau RSA."
	}
	return ""
}
