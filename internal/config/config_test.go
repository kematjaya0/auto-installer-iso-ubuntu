package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func valid() Config {
	c := Default()
	c.Hostname = "kematjaya-server-2"
	c.Username = "kematjaya"
	c.Password = "rahasia-sekali"
	c.SSHPassword = true
	return c
}

// fields mengembalikan nama kolom setiap kesalahan di dalam err.
func fields(t *testing.T, err error) []string {
	t.Helper()
	if err == nil {
		return nil
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		t.Fatalf("bukan hasil errors.Join: %T", err)
	}
	var out []string
	for _, e := range joined.Unwrap() {
		var fe FieldError
		if !errors.As(e, &fe) {
			t.Fatalf("bukan FieldError: %T", e)
		}
		if fe.Message == "" {
			t.Errorf("pesan kosong untuk %s", fe.Field)
		}
		out = append(out, fe.Field)
	}
	return out
}

func TestDefault(t *testing.T) {
	c := Default()
	if c.Timezone != "Asia/Jakarta" || c.RootGB != 50 || c.SwapGB != 8 || c.VarGB != 350 {
		t.Errorf("bawaan salah: %+v", c)
	}
	if !c.Docker || c.Tailscale || c.SSHPassword {
		t.Errorf("pilihan bawaan salah: %+v", c)
	}
	if got := c.MinSSDGB(); got != 412 {
		t.Errorf("MinSSDGB() = %d, mau 412", got)
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(*Config)
		field string // kosong berarti sah
	}{
		{"sah", func(c *Config) {}, ""},

		{"hostname kosong", func(c *Config) { c.Hostname = "" }, "Hostname"},
		{"hostname diawali strip", func(c *Config) { c.Hostname = "-a" }, "Hostname"},
		{"hostname diakhiri strip", func(c *Config) { c.Hostname = "a-" }, "Hostname"},
		{"hostname garis bawah", func(c *Config) { c.Hostname = "a_b" }, "Hostname"},
		{"hostname 63 huruf", func(c *Config) { c.Hostname = strings.Repeat("a", 63) }, ""},
		{"hostname 64 huruf", func(c *Config) { c.Hostname = strings.Repeat("a", 64) }, "Hostname"},
		{"hostname baris baru", func(c *Config) { c.Hostname = "a\n" }, "Hostname"},

		{"username root", func(c *Config) { c.Username = "root" }, "Username"},
		{"username diawali angka", func(c *Config) { c.Username = "1abc" }, "Username"},
		{"username berspasi", func(c *Config) { c.Username = "A b" }, "Username"},
		{"username kosong", func(c *Config) { c.Username = "" }, "Username"},
		{"username 32 huruf", func(c *Config) { c.Username = strings.Repeat("a", 32) }, ""},
		{"username 33 huruf", func(c *Config) { c.Username = strings.Repeat("a", 33) }, "Username"},
		{"username daemon", func(c *Config) { c.Username = "daemon" }, "Username"},
		{"username www-data", func(c *Config) { c.Username = "www-data" }, "Username"},
		{"username sshd", func(c *Config) { c.Username = "sshd" }, "Username"},
		{"username admin", func(c *Config) { c.Username = "admin" }, "Username"},
		{"username sudo", func(c *Config) { c.Username = "sudo" }, "Username"},
		{"username docker", func(c *Config) { c.Username = "docker" }, "Username"},
		{"username systemd", func(c *Config) { c.Username = "systemd-oom" }, "Username"},
		{"username ubuntu", func(c *Config) { c.Username = "ubuntu" }, ""},

		{"password kosong", func(c *Config) { c.Password = "" }, "Password"},
		{"password tanda baca", func(c *Config) { c.Password = `a'b"c:$d e` }, ""},
		{"password non-ASCII", func(c *Config) { c.Password = "sandi-é" }, ""},
		{"password baris baru", func(c *Config) { c.Password = "abc\ndef" }, "Password"},
		{"password nol", func(c *Config) { c.Password = "abc\x00def" }, "Password"},
		{"password 256 byte", func(c *Config) { c.Password = strings.Repeat("a", 256) }, ""},
		{"password 257 byte", func(c *Config) { c.Password = strings.Repeat("a", 257) }, "Password"},

		{"timezone tidak ada", func(c *Config) { c.Timezone = "Mars/X" }, "Timezone"},
		{"timezone kosong", func(c *Config) { c.Timezone = "" }, "Timezone"},
		{"timezone Local", func(c *Config) { c.Timezone = "Local" }, "Timezone"},
		{"timezone UTC", func(c *Config) { c.Timezone = "UTC" }, ""},

		{"tanpa kunci tanpa password SSH", func(c *Config) { c.SSHPassword = false }, "SSHKeyPath"},
		{"tanpa kunci dengan password SSH", func(c *Config) { c.SSHPassword = true }, ""},

		{"root kurang", func(c *Config) { c.RootGB = 19 }, "RootGB"},
		{"root pas", func(c *Config) { c.RootGB = 20 }, ""},
		{"root kelewat besar", func(c *Config) { c.RootGB = 1 << 40 }, "RootGB"},
		{"var kurang", func(c *Config) { c.VarGB = 19 }, "VarGB"},
		{"var pas", func(c *Config) { c.VarGB = 20 }, ""},
		{"swap negatif", func(c *Config) { c.SwapGB = -1 }, "SwapGB"},
		{"swap nol", func(c *Config) { c.SwapGB = 0 }, ""},

		{"paket htop", func(c *Config) { c.ExtraPackages = []string{"htop", "g++", "libssl3.0"} }, ""},
		{"paket injeksi", func(c *Config) { c.ExtraPackages = []string{"htop; rm -rf /"} }, "ExtraPackages"},
		{"paket opsi apt", func(c *Config) { c.ExtraPackages = []string{"--purge"} }, "ExtraPackages"},
		{"paket akhiran hapus", func(c *Config) { c.ExtraPackages = []string{"openssh-server-"} }, "ExtraPackages"},
		{"paket kosong", func(c *Config) { c.ExtraPackages = []string{""} }, "ExtraPackages"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.edit(&c)
			var want []string
			if tt.field != "" {
				want = []string{tt.field}
			}
			if got := fields(t, c.Validate()); !slices.Equal(got, want) {
				t.Errorf("kolom salah = %v, mau %v", got, want)
			}
		})
	}
}

func TestValidateCollectsAll(t *testing.T) {
	c := Config{ExtraPackages: []string{"a b", "c d"}, SwapGB: -1}
	want := []string{"Hostname", "Username", "Password", "Timezone", "SSHKeyPath", "RootGB", "SwapGB", "VarGB", "ExtraPackages"}
	if got := fields(t, c.Validate()); !slices.Equal(got, want) {
		t.Errorf("kolom salah = %v, mau %v", got, want)
	}
}

func TestValidateNeverLeaksPassword(t *testing.T) {
	const secret = "S3cr3t-Unik\n"
	c := Config{Password: secret, Hostname: secret, Username: secret, Timezone: secret,
		SSHKeyPath: "/tidak/ada", ExtraPackages: []string{secret}}
	err := c.Validate()
	if err == nil {
		t.Fatal("harus gagal")
	}
	if strings.Contains(err.Error(), "S3cr3t") {
		t.Errorf("password bocor ke pesan: %v", err)
	}
}

func TestPasswordNotSerialized(t *testing.T) {
	b, err := json.Marshal(valid())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "rahasia-sekali") || strings.Contains(string(b), `"Password"`) {
		t.Errorf("password ikut tersimpan: %s", b)
	}
}

func TestValidateSSHKey(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	blob := strings.Fields(line)[1]
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	private := string(pem.EncodeToMemory(block))

	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	tests := []struct {
		name string
		path string
		want string // potongan pesan; kosong berarti sah
	}{
		{"sah", write("ok.pub", line+" user@host\n"), ""},
		{"sah CRLF", write("crlf.pub", line+"\r\n"), ""},
		{"tidak ada", filepath.Join(dir, "hilang.pub"), "tidak ditemukan"},
		{"direktori", dir, "bukan file biasa"},
		{"perangkat", os.DevNull, "bukan file biasa"},
		{"kosong", write("kosong.pub", ""), "bukan kunci publik"},
		{"sampah", write("sampah.pub", "isi-SENSITIF\n"), "bukan kunci publik"},
		{"tipe palsu", write("palsu.pub", "isi-SENSITIF "+blob+"\n"), "bukan kunci publik"},
		{"dengan opsi", write("opsi.pub", `command="id" `+line+"\n"), "bukan kunci publik"},
		{"dua kunci", write("dua.pub", line+"\n"+line+"\n"), "tepat satu"},
		{"kunci privat", write("id_ed25519", private), "kunci privat"},
		{"publik lalu privat", write("campur", line+"\n"+private), "kunci privat"},
		{"terlalu besar", write("besar.pub", line+" "+strings.Repeat("x", 20000)), "terlalu besar"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			c.SSHPassword = false
			c.SSHKeyPath = tt.path
			err := c.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("harus sah: %v", err)
				}
				return
			}
			if got := fields(t, err); !slices.Equal(got, []string{"SSHKeyPath"}) {
				t.Fatalf("kolom salah = %v", got)
			}
			msg := err.Error()
			if !strings.Contains(msg, tt.want) {
				t.Errorf("pesan %q tidak memuat %q", msg, tt.want)
			}
			if strings.Contains(msg, "SENSITIF") || strings.Contains(msg, blob) || strings.Contains(msg, "BEGIN") {
				t.Errorf("isi file bocor: %q", msg)
			}
		})
	}
}
