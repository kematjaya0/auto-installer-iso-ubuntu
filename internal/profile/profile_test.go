package profile

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/crypto/ssh"

	"usb-server-installer/internal/config"
)

const secret = "Sandi-Rahasia-9!"

func writeKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "id.pub")
	if err := os.WriteFile(p, ssh.MarshalAuthorizedKey(sshPub), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func full(t *testing.T) config.Config {
	return config.Config{
		Hostname: "kematjaya-server-2", Username: "kematjaya", Timezone: "Asia/Makassar",
		Password: secret, SSHKeyPath: writeKey(t), SSHPassword: true,
		RootGB: 60, SwapGB: 0, VarGB: 100, Docker: false, Tailscale: true,
		ExtraPackages: []string{"htop", "tmux"},
	}
}

func put(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "profil.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSaveLoad(t *testing.T) {
	c := full(t)
	p := filepath.Join(t.TempDir(), "profil.json")
	// File lama yang terbuka untuk semua harus diganti dengan mode 0600.
	if err := os.WriteFile(p, []byte("lama"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "password") ||
		strings.Contains(string(raw), `"Password"`) {
		t.Errorf("password ikut tersimpan:\n%s", raw)
	}
	if !strings.Contains(string(raw), "\n  \"version\": 1,\n") {
		t.Errorf("JSON tidak rapi atau tanpa versi:\n%s", raw)
	}
	t.Logf("contoh profil:\n%s", raw)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o600 {
		t.Errorf("mode = %v, mau 0600", info.Mode())
	}
	assertOnlyFile(t, filepath.Dir(p), "profil.json")

	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	want := c
	want.Password = ""
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, mau %+v", got, want)
	}
}

func assertOnlyFile(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		t.Errorf("isi folder = %v, mau hanya %s", entries, name)
	}
}

func TestSaveIncomplete(t *testing.T) {
	for name, c := range map[string]config.Config{
		"bawaan":       config.Default(),
		"semua nol":    {},
		"baru nama":    {Hostname: "server"},
		"paket kosong": {Timezone: "UTC", ExtraPackages: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "p.json")
			if err := Save(p, c); err != nil {
				t.Fatal(err)
			}
			got, err := Load(p)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c) {
				t.Errorf("Load = %+v, mau %+v", got, c)
			}
		})
	}
}

func TestSaveFailureLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "profil.json")
	// Target berupa folder: rename gagal setelah file sementara ditulis.
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	err := Save(target, config.Default())
	if err == nil || !strings.Contains(err.Error(), "profil") {
		t.Errorf("err = %v", err)
	}
	assertOnlyFile(t, dir, "profil.json")

	err = Save(filepath.Join(dir, "tidak-ada", "p.json"), config.Default())
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "tidak ditemukan") {
		t.Errorf("err = %v", err)
	}
}

func TestSaveTooLarge(t *testing.T) {
	p := filepath.Join(t.TempDir(), "p.json")
	err := Save(p, config.Config{Hostname: strings.Repeat("a", maxBytes)})
	if err == nil || !strings.Contains(err.Error(), "terlalu besar") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("file tetap dibuat: %v", err)
	}
}

func TestLoadMissingColumnsUseDefault(t *testing.T) {
	got, err := Load(put(t, `{"version":1,"Hostname":"server"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := config.Default()
	want.Hostname = "server"
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Load = %+v, mau %+v", got, want)
	}
}

func TestLoadExactlyMaxSize(t *testing.T) {
	body := `{"version":1}`
	if _, err := Load(put(t, body+strings.Repeat(" ", maxBytes-len(body)))); err != nil {
		t.Errorf("64 KiB harus diterima: %v", err)
	}
}

func TestLoadRejects(t *testing.T) {
	dir := t.TempDir()
	missingKey := filepath.Join(dir, "hilang.pub")
	badKey := put(t, "bukan kunci ISI-SENSITIF\n")
	quoted := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	tests := []struct {
		name, content string
		want          []string
	}{
		{"kosong", ``, []string{"kosong"}},
		{"rusak", `{"version":1,"Hostname":ISI-SENSITIF}`, []string{"JSON rusak"}},
		{"terpotong", `{"version":1,"Hostname":"ISI-SENSITIF`, []string{"JSON rusak"}},
		{"bukan objek", `["ISI-SENSITIF"]`, []string{"objek JSON"}},
		{"null", `null`, []string{"versi"}},
		{"data sesudah JSON", `{"version":1} {"ISI-SENSITIF":1}`, []string{"data tambahan"}},
		{"sampah sesudah JSON", `{"version":1} ISI-SENSITIF`, []string{"data tambahan"}},
		{"tanpa versi", `{"Hostname":"a"}`, []string{"versi"}},
		{"versi lain", `{"version":2,"ISI-SENSITIF":1}`, []string{"versi"}},
		{"versi teks", `{"version":"ISI-SENSITIF"}`, []string{"versi"}},
		{"kolom tak dikenal", `{"version":1,"ISI-SENSITIF":1}`, []string{"tidak dikenal"}},
		{"Password", `{"version":1,"Password":"ISI-SENSITIF"}`, []string{"Password"}},
		{"password kecil", `{"version":1,"password":""}`, []string{"Password"}},
		{"salah jenis", `{"version":1,"RootGB":"ISI-SENSITIF"}`, []string{"RootGB", "jenis"}},
		{"terlalu besar", `{"version":1}` + strings.Repeat(" ", maxBytes), []string{"terlalu besar"}},
		{"kunci hilang", `{"version":1,"SSHKeyPath":` + quoted(missingKey) + `}`, []string{missingKey, "tidak ditemukan"}},
		{"kunci tidak sah", `{"version":1,"SSHKeyPath":` + quoted(badKey) + `}`, []string{badKey, "bukan kunci publik"}},
		{"hostname", `{"version":1,"Hostname":"ISI_SENSITIF"}`, []string{"Hostname"}},
		{"username", `{"version":1,"Username":"root"}`, []string{"Username"}},
		{"timezone", `{"version":1,"Timezone":"Mars/ISI-SENSITIF"}`, []string{"Timezone"}},
		{"root kecil", `{"version":1,"RootGB":5}`, []string{"RootGB"}},
		{"var negatif", `{"version":1,"VarGB":-1}`, []string{"VarGB"}},
		{"swap negatif", `{"version":1,"SwapGB":-1}`, []string{"SwapGB"}},
		{"paket", `{"version":1,"ExtraPackages":["ISI-SENSITIF; rm"]}`, []string{"ExtraPackages"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Load(put(t, tt.content))
			if err == nil {
				t.Fatalf("harus gagal, dapat %+v", got)
			}
			if !reflect.DeepEqual(got, config.Config{}) {
				t.Errorf("config harus kosong saat gagal: %+v", got)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("pesan %q tidak memuat %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "SENSITIF") {
				t.Errorf("isi file bocor: %q", err)
			}
		})
	}
}

func TestLoadFieldError(t *testing.T) {
	_, err := Load(put(t, `{"version":1,"Username":"root"}`))
	var fe config.FieldError
	if !errors.As(err, &fe) || fe.Field != "Username" {
		t.Errorf("harus memuat FieldError Username: %v", err)
	}
}

func TestLoadNotRegular(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fifo, t.TempDir(), os.DevNull} {
		if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "bukan file biasa") {
			t.Errorf("Load(%s) = %v", p, err)
		}
	}
	_, err := Load(filepath.Join(t.TempDir(), "tidak-ada.json"))
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "tidak ditemukan") {
		t.Errorf("err = %v", err)
	}
}
