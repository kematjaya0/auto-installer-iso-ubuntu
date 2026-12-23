package autoinstall

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"

	"usb-server-installer/internal/config"
)

const (
	testHash = "$6$contohsalt$hashcontoh"
	testKey  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIContohKunciSaja user@host"
)

// parsed adalah bagian autoinstall.yaml yang diperiksa tes.
type parsed struct {
	Autoinstall struct {
		Version  int    `yaml:"version"`
		Timezone string `yaml:"timezone"`
		Identity struct {
			Hostname string `yaml:"hostname"`
			Username string `yaml:"username"`
			Password string `yaml:"password"`
		} `yaml:"identity"`
		SSH struct {
			InstallServer  bool     `yaml:"install-server"`
			AllowPW        bool     `yaml:"allow-pw"`
			AuthorizedKeys []string `yaml:"authorized-keys"`
		} `yaml:"ssh"`
		EarlyCommands []any `yaml:"early-commands"`
		Storage       struct {
			Config []map[string]any `yaml:"config"`
		} `yaml:"storage"`
		LateCommands []any  `yaml:"late-commands"`
		Shutdown     string `yaml:"shutdown"`
	} `yaml:"autoinstall"`
}

func sample() config.Config {
	c := config.Default()
	c.Hostname = "kematjaya-server-2"
	c.Username = "kematjaya"
	c.Password = "rahasia-sekali"
	c.SSHPassword = true
	return c
}

func render(t *testing.T, c config.Config, hash, key string) (Files, parsed) {
	t.Helper()
	f, err := Render(c, hash, key)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	var d parsed
	if err := yaml.Unmarshal(f.Autoinstall, &d); err != nil {
		t.Fatalf("YAML tidak sah: %v\n%s", err, f.Autoinstall)
	}
	if d.Autoinstall.Version != 1 {
		t.Fatalf("version = %d, mau 1\n%s", d.Autoinstall.Version, f.Autoinstall)
	}
	return f, d
}

// commandText menyatukan setiap perintah, baik yang berbentuk teks maupun daftar.
func commandText(cmds []any) []string {
	var out []string
	for _, c := range cmds {
		switch v := c.(type) {
		case string:
			out = append(out, v)
		case []any:
			var args []string
			for _, a := range v {
				args = append(args, a.(string))
			}
			out = append(out, strings.Join(args, " "))
		}
	}
	return out
}

func find(cmds []string, part string) int {
	return slices.IndexFunc(cmds, func(s string) bool { return strings.Contains(s, part) })
}

func storageByID(d parsed) map[string]map[string]any {
	m := map[string]map[string]any{}
	for _, a := range d.Autoinstall.Storage.Config {
		m[a["id"].(string)] = a
	}
	return m
}

func TestRenderStorage(t *testing.T) {
	_, d := render(t, sample(), testHash, testKey)
	s := storageByID(d)
	for id, size := range map[string]string{"lv-root": "50G", "lv-swap": "8G", "lv-var": "350G", "p-efi": "1G", "p-boot": "2G"} {
		if s[id]["size"] != size {
			t.Errorf("%s size = %v, mau %s", id, s[id]["size"], size)
		}
	}
	if s["p-lvm"]["size"] != -1 {
		t.Errorf("p-lvm size = %v", s["p-lvm"]["size"])
	}
	want := map[string]any{"ssd": true, "size": "largest"}
	if !reflect.DeepEqual(s["ssd"]["match"], want) {
		t.Errorf("match = %v", s["ssd"]["match"])
	}
	if s["vg"]["name"] != "vg-server" {
		t.Errorf("vg = %v", s["vg"]["name"])
	}
	if s["ssd"]["preserve"] != false || s["m-swap"]["path"] != "" {
		t.Errorf("preserve/path salah: %v %v", s["ssd"], s["m-swap"])
	}
	for id, path := range map[string]string{"m-root": "/", "m-boot": "/boot", "m-efi": "/boot/efi", "m-var": "/var"} {
		if s[id]["path"] != path {
			t.Errorf("%s path = %v", id, s[id]["path"])
		}
	}

	c := sample()
	c.SwapGB = 0
	_, d = render(t, c, testHash, testKey)
	s = storageByID(d)
	for _, id := range []string{"lv-swap", "f-swap", "m-swap"} {
		if _, ok := s[id]; ok {
			t.Errorf("%s masih ada padahal swap 0", id)
		}
	}
	if _, ok := s["lv-var"]; !ok {
		t.Error("lv-var hilang")
	}
}

func TestRenderSSH(t *testing.T) {
	for _, allow := range []bool{true, false} {
		c := sample()
		c.SSHPassword = allow
		if !allow {
			c.SSHKeyPath = writeKey(t)
		}
		_, d := render(t, c, testHash, "  "+testKey+"\n")
		ssh := d.Autoinstall.SSH
		if ssh.AllowPW != allow || !ssh.InstallServer {
			t.Errorf("ssh = %+v, mau allow-pw %v", ssh, allow)
		}
		if !slices.Equal(ssh.AuthorizedKeys, []string{testKey}) {
			t.Errorf("kunci = %q", ssh.AuthorizedKeys)
		}
	}

	f, d := render(t, sample(), testHash, " \n")
	if len(d.Autoinstall.SSH.AuthorizedKeys) != 0 || !bytes.Contains(f.Autoinstall, []byte("authorized-keys: []")) {
		t.Errorf("mau daftar kosong:\n%s", f.Autoinstall)
	}
}

// writeKey membuat file kunci publik sah agar lolos config.Validate.
func writeKey(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "k.pub")
	pub, err := ssh.NewPublicKey(ed25519.PublicKey(make([]byte, ed25519.PublicKeySize)))
	if err != nil {
		t.Fatal(err)
	}
	key := ssh.MarshalAuthorizedKey(pub)
	if err := os.WriteFile(p, key, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRenderRefuses(t *testing.T) {
	noLogin := sample()
	noLogin.SSHPassword = false
	noLogin.SSHKeyPath = writeKey(t)
	bad := sample()
	bad.Hostname = "a;reboot"

	tests := []struct {
		name      string
		c         config.Config
		hash, key string
	}{
		{"konfigurasi tidak sah", bad, testHash, testKey},
		{"hash kosong", sample(), "", testKey},
		{"hash bukan SHA-512", sample(), "$1$abc$def", testKey},
		{"password polos", sample(), "rahasia-sekali", testKey},
		{"tanpa kunci tanpa password SSH", noLogin, testHash, "  \n"},
		{"dua baris kunci", sample(), testHash, testKey + "\n" + testKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := Render(tt.c, tt.hash, tt.key)
			if err == nil {
				t.Fatal("harus gagal")
			}
			if f.Autoinstall != nil || f.GrubCfg != nil || f.CekBios != nil {
				t.Error("tidak boleh ada keluaran saat error")
			}
			if tt.hash != "" && strings.Contains(err.Error(), tt.hash) {
				t.Errorf("hash bocor: %v", err)
			}
		})
	}
	var fe config.FieldError
	if _, err := Render(bad, testHash, testKey); !errors.As(err, &fe) {
		t.Errorf("error Validate harus diteruskan: %v", err)
	}
}

func TestRenderRoundTrip(t *testing.T) {
	values := []string{
		`: # "kutip" 'tunggal' `,
		`a: b #c {d} [e] & *f ! | > % @ ` + "`",
		`\n \ é 漢 ${HOME} $(reboot)`,
		"- yes",
	}
	for _, v := range values {
		hash, key := "$6$"+v+"x", testKey+" "+v+"x"
		f, d := render(t, sample(), hash, key)
		if d.Autoinstall.Identity.Password != hash {
			t.Errorf("hash = %q, mau %q", d.Autoinstall.Identity.Password, hash)
		}
		if !slices.Equal(d.Autoinstall.SSH.AuthorizedKeys, []string{key}) {
			t.Errorf("kunci = %q, mau %q", d.Autoinstall.SSH.AuthorizedKeys, key)
		}
		cmds := append(commandText(d.Autoinstall.EarlyCommands), commandText(d.Autoinstall.LateCommands)...)
		if find(cmds, hash) >= 0 || find(cmds, testKey) >= 0 {
			t.Errorf("hash atau kunci masuk ke perintah:\n%s", f.Autoinstall)
		}
	}
}

func TestRenderNeverContainsPassword(t *testing.T) {
	f, _ := render(t, sample(), testHash, testKey)
	for _, b := range [][]byte{f.Autoinstall, f.GrubCfg, f.CekBios} {
		if bytes.Contains(b, []byte("rahasia-sekali")) {
			t.Error("password polos ikut tertulis")
		}
	}
}

func TestRenderPackages(t *testing.T) {
	late := func(edit func(*config.Config)) []string {
		c := sample()
		edit(&c)
		_, d := render(t, c, testHash, testKey)
		return commandText(d.Autoinstall.LateCommands)
	}

	none := late(func(c *config.Config) { c.Docker = false })
	for _, part := range []string{"docker", "daemon.json", "tailscale"} {
		if find(none, part) >= 0 {
			t.Errorf("tidak boleh ada %s: %q", part, none)
		}
	}
	if find(none, "avahi-daemon") < 0 {
		t.Error("avahi harus selalu dipasang")
	}

	all := late(func(c *config.Config) {
		c.Tailscale = true
		c.ExtraPackages = []string{"htop", "g++"}
	})
	ts := find(all, "apt-get install -y tailscale")
	if ts < 0 {
		t.Fatalf("tailscale tidak dipasang: %q", all)
	}
	for _, part := range []string{
		"https://pkgs.tailscale.com/stable/ubuntu/resolute.noarmor.gpg",
		"https://pkgs.tailscale.com/stable/ubuntu/resolute.tailscale-keyring.list",
		"/usr/share/keyrings/tailscale-archive-keyring.gpg",
		"/etc/apt/sources.list.d/tailscale.list",
		"apt-get update",
		"rm -f",
	} {
		if !strings.Contains(all[ts], part) {
			t.Errorf("perintah tailscale tidak memuat %s:\n%s", part, all[ts])
		}
	}
	if find(all, "tailscale up") >= 0 || find(all, "authkey") >= 0 {
		t.Error("tidak boleh ada token atau tailscale up")
	}

	// Setiap kelompok paket punya perintah sendiri yang tidak bisa gagal.
	var installs []string
	for _, cmd := range all {
		if !strings.Contains(cmd, "apt-get install") {
			continue
		}
		installs = append(installs, cmd)
		i := strings.LastIndex(cmd, "|| echo '")
		if i < 0 || !strings.HasSuffix(strings.TrimSpace(cmd), ">> /target/etc/motd") {
			t.Errorf("kegagalan tidak dicatat ke motd:\n%s", cmd)
		}
	}
	if len(installs) != 5 {
		t.Fatalf("mau 5 perintah pemasangan, ada %d: %q", len(installs), installs)
	}
	for i, pkg := range []string{"avahi-daemon", "docker.io docker-compose-v2", "apt-get install -y tailscale", "apt-get install -y htop'", "apt-get install -y g++'"} {
		if !strings.Contains(installs[i], pkg) {
			t.Errorf("perintah %d tidak memuat %q:\n%s", i, pkg, installs[i])
		}
	}
	// Paket tambahan: satu perintah per paket, pesannya hanya menyebut paket itu.
	for i, want := range map[int][2]string{3: {"htop", "g++"}, 4: {"g++", "htop"}} {
		if !strings.Contains(installs[i], "apt install "+want[0]+"'") || strings.Contains(installs[i], want[1]) {
			t.Errorf("perintah paket %s salah:\n%s", want[0], installs[i])
		}
		if strings.Contains(installs[i], "apt-get update &&") {
			t.Errorf("apt-get update diulang:\n%s", installs[i])
		}
	}
	update := "curtin in-target -- apt-get update || true"
	if u := slices.Index(all, update); u < 0 || u != slices.Index(all, installs[3])-1 ||
		slices.Index(all[u+1:], update) >= 0 {
		t.Errorf("mau satu apt-get update tepat sebelum paket tambahan: %q", all)
	}
	if find(none, "apt-get update || true") >= 0 {
		t.Error("tanpa paket tambahan tidak perlu apt-get update terpisah")
	}
	if find(all, "daemon.json") < 0 {
		t.Error("daemon.json hilang")
	}
}

func TestRenderGuards(t *testing.T) {
	c := sample()
	c.Timezone = "Asia/Makassar"
	f, d := render(t, c, testHash, testKey)
	early := commandText(d.Autoinstall.EarlyCommands)
	if len(early) != 2 {
		t.Fatalf("early-commands = %q", early)
	}
	for _, part := range []string{"pasang_ulang", "vg_tags 2>", "selesai", "SUDAH TERPASANG"} {
		if !strings.Contains(early[0], part) {
			t.Errorf("cek tag tidak memuat %q", part)
		}
	}
	for _, part := range []string{"sh /cdrom/cek-bios.sh", "DIBATALKAN", "INSTALASI DIMULAI"} {
		if !strings.Contains(early[1], part) {
			t.Errorf("cek bios tidak memuat %q", part)
		}
	}
	late := commandText(d.Autoinstall.LateCommands)
	if !strings.Contains(late[len(late)-1], "BERHASIL") {
		t.Errorf("late terakhir = %q", late[len(late)-1])
	}
	if find(late, "vgchange --addtag selesai vg-server") != len(late)-2 {
		t.Errorf("tag selesai harus sebelum laporan: %q", late)
	}
	if find(late, "/usr/share/zoneinfo/Asia/Makassar /etc/localtime") < 0 || d.Autoinstall.Timezone != "Asia/Makassar" {
		t.Error("timezone salah")
	}
	if d.Autoinstall.Shutdown != "poweroff" {
		t.Errorf("shutdown = %q", d.Autoinstall.Shutdown)
	}
	if bytes.Contains(f.Autoinstall, []byte("vg-server2")) {
		t.Error("masih memakai vg-server2")
	}
	grub := string(f.GrubCfg)
	for _, part := range []string{`menuentry "Pasang kematjaya-server-2 (MENGHAPUS SSD)"`, "Pasang ulang", "autoinstall noprompt pasang_ulang ---"} {
		if !strings.Contains(grub, part) {
			t.Errorf("grub.cfg tidak memuat %q", part)
		}
	}
	if strings.Contains(grub, "@") {
		t.Error("masih ada placeholder di grub.cfg")
	}
}

func shSyntax(t *testing.T, script string) {
	t.Helper()
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("sh -n gagal: %v\n%s\n%s", err, out, script)
	}
}

func TestCommandsSyntax(t *testing.T) {
	full := sample()
	full.Tailscale = true
	full.ExtraPackages = []string{"htop", "libssl3.0"}
	minimal := sample()
	minimal.Docker = false
	minimal.SwapGB = 0
	for _, c := range []config.Config{full, minimal} {
		_, d := render(t, c, testHash, testKey)
		n := 0
		for _, cmd := range append(d.Autoinstall.EarlyCommands, d.Autoinstall.LateCommands...) {
			s, ok := cmd.(string)
			if !ok {
				continue
			}
			n++
			shSyntax(t, s)
			// sh -n tidak memeriksa isi sh -c '...', jadi periksa terpisah.
			if _, rest, ok := strings.Cut(s, "sh -c '"); ok {
				inner, _, ok := strings.Cut(rest, "'")
				if !ok {
					t.Errorf("kutip sh -c tidak ditutup: %s", s)
				}
				shSyntax(t, inner)
			}
		}
		if n == 0 {
			t.Error("tidak ada perintah teks")
		}
	}
}

func TestCekBiosMin(t *testing.T) {
	for _, tt := range []struct {
		varGB int
		want  string
	}{{350, "MIN_GB=412 "}, {100, "MIN_GB=162 "}} {
		c := sample()
		c.VarGB = tt.varGB
		f, _ := render(t, c, testHash, testKey)
		if !bytes.Contains(f.CekBios, []byte(tt.want)) {
			t.Errorf("tidak ada %q", tt.want)
		}
		if bytes.Contains(f.CekBios, []byte("@MIN_GB@")) || bytes.Contains(f.CekBios, []byte("@HOST@")) {
			t.Error("masih ada placeholder")
		}
		shSyntax(t, string(f.CekBios))
	}
}

func TestHashPassword(t *testing.T) {
	for _, pw := range []string{"122333", `a'b"c:$d e`, "sandi-é", "  spasi tepi  ", `-stdin \n`, strings.Repeat("p", 256)} {
		hash, err := HashPassword(pw)
		if err != nil {
			t.Fatalf("%q: %v", pw, err)
		}
		parts := strings.Split(hash, "$")
		if len(parts) != 4 || parts[1] != "6" || strings.ContainsAny(hash, " \r\n") {
			t.Fatalf("hash = %q", hash)
		}
		cmd := exec.Command("openssl", "passwd", "-6", "-salt", parts[2], "-stdin")
		cmd.Stdin = strings.NewReader(pw)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(out)); got != hash {
			t.Errorf("%q: hash %q, openssl %q", pw, hash, got)
		}
	}
}

func TestHashPasswordRefuses(t *testing.T) {
	// openssl membaca per baris dan memotong password panjang tanpa gagal.
	for _, pw := range []string{"", "satu-RAHASIA\ndua", "RAHASIA\r", "RAHASIA\x00x", strings.Repeat("R", 257)} {
		hash, err := HashPassword(pw)
		if err == nil || hash != "" {
			t.Errorf("%q harus ditolak", pw)
		} else if strings.Contains(err.Error(), "RAHASIA") || strings.Contains(err.Error(), "RRRR") {
			t.Errorf("password bocor: %v", err)
		}
	}
}

func TestHashPasswordNotInArgs(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "record")
	// openssl palsu mencatat argumen, env, dan stdin lalu gagal.
	fake := "#!/bin/sh\n{ echo \"$@\"; env; echo ===; cat; } > \"" + record + "\"\ncat \"" + record + "\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "openssl"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const secret = "Sangat-Rahasia-42"
	_, err := HashPassword(secret)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("error = %v", err)
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	before, after, _ := strings.Cut(string(b), "\n===\n")
	if strings.Contains(before, secret) {
		t.Error("password ada di argumen atau env")
	}
	if after != secret {
		t.Errorf("stdin = %q", after)
	}
}

// Hanya kondisi if yang dijalankan, dengan vgs dan cmdline palsu. Badan if tidak pernah dijalankan.
func TestInstalledCondition(t *testing.T) {
	if !strings.HasPrefix(guardInstalled, "if "+installedCond+"; then\n") {
		t.Fatalf("guardInstalled tidak memakai installedCond:\n%s", guardInstalled)
	}
	tests := []struct {
		name    string
		vgs     [][2]string // nama VG, tag
		fail    bool
		cmdline string
		want    bool
	}{
		{"vg-server bertag", [][2]string{{"vg-server", "selesai"}}, false, "autoinstall", true},
		{"vg-server2 bertag", [][2]string{{"vg-server2", "selesai"}}, false, "autoinstall", true},
		{"satu dari beberapa bertag", [][2]string{{"data", ""}, {"lama", "cadangan,selesai"}, {"vg-server", ""}}, false, "autoinstall", true},
		{"tanpa tag", [][2]string{{"vg-server", ""}, {"data", "cadangan"}}, false, "autoinstall", false},
		{"tidak ada VG", nil, false, "autoinstall", false},
		{"vgs gagal", nil, true, "autoinstall", false},
		{"pasang ulang", [][2]string{{"vg-server", "selesai"}}, false, "autoinstall pasang_ulang ---", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			// Seperti vgs asli: argumen nama VG membatasi keluaran ke VG itu.
			fake := "#!/bin/sh\n[ \"$1 $2 $3\" = '--noheadings -o vg_tags' ] || exit 3\n"
			if tt.fail {
				fake += "exit 5\n"
			}
			for _, vg := range tt.vgs {
				fake += fmt.Sprintf("[ -z \"$4\" ] || [ \"$4\" = '%s' ] && echo '  %s'\n", vg[0], vg[1])
			}
			fake += "exit 0\n"
			cmdline := filepath.Join(dir, "cmdline")
			if err := os.WriteFile(filepath.Join(dir, "vgs"), []byte(fake), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cmdline, []byte(tt.cmdline+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(installedCond, "/proc/cmdline") {
				t.Fatal("kondisi tidak membaca /proc/cmdline")
			}
			cond := strings.ReplaceAll(installedCond, "/proc/cmdline", cmdline)
			cmd := exec.Command("sh", "-c", "if "+cond+"; then echo ya; else echo tidak; fi")
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			want := "tidak"
			if tt.want {
				want = "ya"
			}
			if got := strings.TrimSpace(string(out)); got != want {
				t.Errorf("terdeteksi = %s, mau %s", got, want)
			}
		})
	}
}
