// Package autoinstall membuat file autoinstall Ubuntu Server dari config.Config.
package autoinstall

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"usb-server-installer/internal/config"
)

// Files adalah isi file yang ditambahkan ke ISO.
type Files struct{ Autoinstall, GrubCfg, CekBios []byte }

var (
	//go:embed assets/cek-bios.sh
	cekBios string
	//go:embed assets/grub.cfg
	grubCfg string
)

const (
	vgName = "vg-server"
	// Sama dengan batas di config.Validate: openssl memotong yang lebih panjang.
	maxPasswordBytes = 256
)

// HashPassword membuat hash SHA-512 crypt. Password hanya lewat stdin.
func HashPassword(pw string) (string, error) {
	// openssl membaca per baris, jadi baris baru akan memotong password.
	if pw == "" || len(pw) > maxPasswordBytes || strings.ContainsAny(pw, "\x00\r\n") {
		return "", errors.New("password kosong, terlalu panjang, atau memuat baris baru atau karakter nol")
	}
	cmd := exec.Command("openssl", "passwd", "-6", "-stdin")
	cmd.Stdin = strings.NewReader(pw)
	out, err := cmd.Output()
	if err != nil {
		// stderr sengaja tidak disertakan supaya tidak ada isian yang ikut bocor.
		return "", fmt.Errorf("openssl gagal membuat hash password: %w", err)
	}
	hash := strings.TrimSpace(string(out))
	if !strings.HasPrefix(hash, "$6$") {
		return "", errors.New("openssl tidak menghasilkan hash SHA-512")
	}
	return hash, nil
}

// Render membuat autoinstall.yaml, grub.cfg, dan cek-bios.sh untuk c.
func Render(c config.Config, hash, pubKey string) (Files, error) {
	if err := c.Validate(); err != nil {
		return Files{}, err
	}
	if !strings.HasPrefix(hash, "$6$") {
		return Files{}, errors.New("hash password harus berupa SHA-512 crypt")
	}
	pubKey = strings.TrimSpace(pubKey)
	if strings.ContainsAny(pubKey, "\x00\r\n") {
		return Files{}, errors.New("kunci publik SSH harus satu baris")
	}
	keys := []string{}
	if pubKey != "" {
		keys = append(keys, pubKey)
	} else if !c.SSHPassword {
		return Files{}, errors.New("kunci publik SSH kosong dan login password mati, server tidak akan bisa diakses")
	}

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	err := enc.Encode(document{autoinstall{
		Version:  1,
		Locale:   "en_US.UTF-8",
		Keyboard: keyboard{"us"},
		Timezone: c.Timezone,
		Source:   source{"ubuntu-server"},
		Identity: identity{c.Hostname, c.Username, hash},
		SSH:      sshConfig{InstallServer: true, AllowPW: c.SSHPassword, AuthorizedKeys: keys},
		Network: network{Version: 2, Ethernets: map[string]ethernet{
			"lan": {Match: map[string]string{"name": "en*"}, DHCP4: true},
		}},
		APT:           apt{"offline-install"},
		EarlyCommands: []string{guardInstalled, guardBIOS},
		Storage:       storageFor(c),
		LateCommands:  lateCommands(c),
		Shutdown:      "poweroff",
	}})
	if err != nil {
		return Files{}, fmt.Errorf("membuat autoinstall.yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return Files{}, fmt.Errorf("membuat autoinstall.yaml: %w", err)
	}

	return Files{
		Autoinstall: buf.Bytes(),
		GrubCfg:     []byte(strings.ReplaceAll(grubCfg, "@HOST@", c.Hostname)),
		CekBios:     []byte(strings.ReplaceAll(cekBios, "@MIN_GB@", strconv.Itoa(c.MinSSDGB()))),
	}, nil
}

type document struct {
	Autoinstall autoinstall `yaml:"autoinstall"`
}

type autoinstall struct {
	Version       int       `yaml:"version"`
	Locale        string    `yaml:"locale"`
	Keyboard      keyboard  `yaml:"keyboard"`
	Timezone      string    `yaml:"timezone"`
	Source        source    `yaml:"source"`
	Identity      identity  `yaml:"identity"`
	SSH           sshConfig `yaml:"ssh"`
	Network       network   `yaml:"network"`
	APT           apt       `yaml:"apt"`
	EarlyCommands []string  `yaml:"early-commands"`
	Storage       storage   `yaml:"storage"`
	LateCommands  []any     `yaml:"late-commands"` // string (shell) atau []string (tanpa shell)
	Shutdown      string    `yaml:"shutdown"`
}

type keyboard struct {
	Layout string `yaml:"layout"`
}

type source struct {
	ID string `yaml:"id"`
}

type identity struct {
	Hostname string `yaml:"hostname"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

type sshConfig struct {
	InstallServer  bool     `yaml:"install-server"`
	AllowPW        bool     `yaml:"allow-pw"`
	AuthorizedKeys []string `yaml:"authorized-keys"`
}

type network struct {
	Version   int                 `yaml:"version"`
	Ethernets map[string]ethernet `yaml:"ethernets"`
}

type ethernet struct {
	Match map[string]string `yaml:"match"`
	DHCP4 bool              `yaml:"dhcp4"`
}

type apt struct {
	Fallback string `yaml:"fallback"`
}

type storage struct {
	Swap   swap     `yaml:"swap"`
	Config []action `yaml:"config"`
}

type swap struct {
	Size int `yaml:"size"`
}

type diskMatch struct {
	SSD  bool   `yaml:"ssd"`
	Size string `yaml:"size"`
}

// action adalah satu entri storage curtin.
type action struct {
	ID         string     `yaml:"id"`
	Type       string     `yaml:"type"`
	Match      *diskMatch `yaml:"match,omitempty"`
	Ptable     string     `yaml:"ptable,omitempty"`
	Device     string     `yaml:"device,omitempty"`
	Volgroup   string     `yaml:"volgroup,omitempty"`
	Volume     string     `yaml:"volume,omitempty"`
	Name       string     `yaml:"name,omitempty"`
	Devices    []string   `yaml:"devices,omitempty"`
	Size       any        `yaml:"size,omitempty"` // "50G" atau -1
	Fstype     string     `yaml:"fstype,omitempty"`
	Flag       string     `yaml:"flag,omitempty"`
	GrubDevice bool       `yaml:"grub_device,omitempty"`
	Wipe       string     `yaml:"wipe,omitempty"`
	Path       *string    `yaml:"path,omitempty"` // swap memakai path kosong
	Preserve   *bool      `yaml:"preserve,omitempty"`
}

func storageFor(c config.Config) storage {
	preserve := new(bool)
	part := func(id string, size any) action {
		return action{ID: id, Type: "partition", Device: "ssd", Size: size, Wipe: "superblock", Preserve: preserve}
	}
	lv := func(name string, gb int) action {
		return action{ID: "lv-" + name, Type: "lvm_partition", Volgroup: "vg", Name: name,
			Size: fmt.Sprintf("%dG", gb), Wipe: "superblock", Preserve: preserve}
	}
	format := func(id, volume, fstype string) action {
		return action{ID: id, Type: "format", Volume: volume, Fstype: fstype, Preserve: preserve}
	}
	mount := func(id, device, path string) action {
		return action{ID: id, Type: "mount", Device: device, Path: &path}
	}

	efi := part("p-efi", "1G")
	efi.Flag, efi.GrubDevice = "boot", true
	hasSwap := c.SwapGB > 0

	actions := []action{
		{ID: "ssd", Type: "disk", Match: &diskMatch{SSD: true, Size: "largest"}, Ptable: "gpt",
			Wipe: "superblock-recursive", Preserve: preserve},
		efi,
		part("p-boot", "2G"),
		part("p-lvm", -1),
		{ID: "vg", Type: "lvm_volgroup", Name: vgName, Devices: []string{"p-lvm"}, Preserve: preserve},
		lv("root", c.RootGB),
	}
	if hasSwap {
		actions = append(actions, lv("swap", c.SwapGB))
	}
	actions = append(actions,
		lv("var", c.VarGB),
		format("f-efi", "p-efi", "fat32"),
		format("f-boot", "p-boot", "ext4"),
		format("f-root", "lv-root", "ext4"),
	)
	if hasSwap {
		actions = append(actions, format("f-swap", "lv-swap", "swap"))
	}
	actions = append(actions,
		format("f-var", "lv-var", "ext4"),
		mount("m-root", "f-root", "/"),
		mount("m-boot", "f-boot", "/boot"),
		mount("m-efi", "f-efi", "/boot/efi"),
		mount("m-var", "f-var", "/var"),
	)
	if hasSwap {
		actions = append(actions, mount("m-swap", "f-swap", ""))
	}
	return storage{Swap: swap{0}, Config: actions}
}

// Tag "selesai" dipasang di akhir instalasi yang berhasil. Semua VG diperiksa,
// supaya server dengan nama VG lain (misalnya vg-server2) tidak terhapus.
const installedCond = `! grep -qw pasang_ulang /proc/cmdline && vgs --noheadings -o vg_tags 2>/dev/null | grep -qw selesai`

const guardInstalled = `if ` + installedCond + `; then
  sh /cdrom/cek-bios.sh simpan "SUDAH TERPASANG, tidak ada yang diubah. Cabut USB lalu nyalakan PC." || true
  systemctl poweroff
  sleep infinity
fi
`

// Berhenti sebelum SSD disentuh kalau pengaturan BIOS tidak cocok.
const guardBIOS = `if ! sh /cdrom/cek-bios.sh; then
  sh /cdrom/cek-bios.sh simpan "DIBATALKAN, SSD tidak disentuh. Perbaiki baris [GAGAL]." || true
  systemctl poweroff
  sleep infinity
fi
sh /cdrom/cek-bios.sh simpan "INSTALASI DIMULAI. Kalau status ini tidak berubah, instalasi gagal di tengah jalan." || true
`

// Daftar apt Tailscale hanya dipasang kalau kedua unduhan utuh, dan dicabut lagi
// kalau apt menolaknya. curl sudah ada di target (ubuntu-server-minimal).
const tailscaleScript = `
  key=/usr/share/keyrings/tailscale-archive-keyring.gpg
  list=/etc/apt/sources.list.d/tailscale.list
  mkdir -p /usr/share/keyrings
  if curl -fsSL --retry 3 --connect-timeout 30 --max-time 120 -o $key.tmp https://pkgs.tailscale.com/stable/ubuntu/resolute.noarmor.gpg &&
    curl -fsSL --retry 3 --connect-timeout 30 --max-time 120 -o $list.tmp https://pkgs.tailscale.com/stable/ubuntu/resolute.tailscale-keyring.list &&
    mv $key.tmp $key && mv $list.tmp $list && apt-get update; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y tailscale
  else
    rm -f $key.tmp $list.tmp $list $key
    exit 1
  fi
`

// optional menjalankan script di sistem target. Kegagalannya hanya dicatat di
// motd supaya server yang sudah bisa diakses lewat SSH tetap jadi. script dan
// failure tidak boleh memuat tanda kutip tunggal.
func optional(script, failure string) string {
	return "curtin in-target -- sh -c '" + script + "' \\\n  || echo '" + failure + "' >> /target/etc/motd\n"
}

// aptInstall memakai nama paket tetap atau yang sudah lolos config.Validate.
func aptInstall(packages, label string) string {
	return optional(
		"apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y "+packages,
		label+" gagal dipasang. Jalankan: sudo apt update && sudo apt install "+packages)
}

func lateCommands(c config.Config) []any {
	var cmds []any
	if c.Docker {
		cmds = append(cmds,
			"mkdir -p /target/etc/docker",
			`echo '{"log-driver": "json-file", "log-opts": {"max-size": "20m", "max-file": "5"}}' > /target/etc/docker/daemon.json`)
	}
	cmds = append(cmds, aptInstall("avahi-daemon", "Avahi"))
	if c.Docker {
		cmds = append(cmds, aptInstall("docker.io docker-compose-v2", "Docker"))
	}
	if c.Tailscale {
		cmds = append(cmds, optional(tailscaleScript,
			"Tailscale gagal dipasang. Ikuti petunjuk di https://tailscale.com/download/linux"))
	}
	if len(c.ExtraPackages) > 0 {
		cmds = append(cmds, "curtin in-target -- apt-get update || true")
	}
	// Satu perintah per paket: satu nama yang salah tidak membatalkan yang lain.
	for _, pkg := range c.ExtraPackages {
		cmds = append(cmds, optional(
			"DEBIAN_FRONTEND=noninteractive apt-get install -y "+pkg,
			"Paket "+pkg+" gagal dipasang. Jalankan: sudo apt update && sudo apt install "+pkg))
	}
	return append(cmds,
		"install -m 755 /cdrom/cek-bios.sh /target/usr/local/sbin/cek-bios",
		// Bentuk daftar dijalankan tanpa shell.
		[]string{"curtin", "in-target", "--", "ln", "-sf", "/usr/share/zoneinfo/" + c.Timezone, "/etc/localtime"},
		"vgchange --addtag selesai "+vgName,
		`sh /cdrom/cek-bios.sh simpan "BERHASIL. Cabut USB lalu nyalakan PC." || true`,
	)
}
