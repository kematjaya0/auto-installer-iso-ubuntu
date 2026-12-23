// Package profile menyimpan dan memuat isian form tanpa password.
package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"usb-server-installer/internal/config"
)

const (
	version  = 1
	maxBytes = 64 << 10
)

// file adalah bentuk profil di disk. Config.Password bertag json:"-", jadi
// tidak pernah ditulis maupun dibaca.
type file struct {
	Version int `json:"version"`
	config.Config
}

// Save menulis c ke path secara atomik dengan mode 0600. Isian yang belum
// lengkap boleh disimpan.
func Save(path string, c config.Config) error {
	data, err := json.MarshalIndent(file{version, c}, "", "  ")
	if err != nil {
		return fmt.Errorf("menyimpan profil: %w", err)
	}
	data = append(data, '\n')
	if len(data) > maxBytes {
		return errors.New("menyimpan profil: isian terlalu besar (maksimal 64 KiB)")
	}
	if err := writeAtomic(path, data); err != nil {
		return ioError("menyimpan", err)
	}
	return nil
}

func writeAtomic(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".profil-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	// CreateTemp tunduk pada umask.
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Load memuat profil. Kolom yang tidak ada memakai config.Default(), Password
// selalu kosong, dan Config kosong dikembalikan kalau gagal. Kolom yang terisi
// tetapi tidak sah dilaporkan sebagai config.FieldError.
func Load(path string) (config.Config, error) {
	data, err := read(path)
	if err != nil {
		return config.Config{}, err
	}
	c, err := decode(data)
	if err != nil {
		return config.Config{}, fmt.Errorf("profil ditolak: %w", err)
	}
	if err := check(c); err != nil {
		return config.Config{}, fmt.Errorf("profil ditolak: %w", err)
	}
	return c, nil
}

func read(path string) ([]byte, error) {
	// O_NONBLOCK: membuka FIFO tidak menggantung.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ioError("membuka", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, ioError("membaca", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("membuka profil: bukan file biasa")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, ioError("membaca", err)
	}
	if len(data) > maxBytes {
		return nil, errors.New("membaca profil: file terlalu besar (maksimal 64 KiB)")
	}
	return data, nil
}

// decode tidak pernah memasukkan potongan isi file ke pesan error.
func decode(data []byte) (config.Config, error) {
	var none config.Config
	var keys map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&keys); err != nil {
		var syntax *json.SyntaxError
		var typ *json.UnmarshalTypeError
		switch {
		case errors.Is(err, io.EOF):
			return none, errors.New("file kosong")
		case errors.As(err, &syntax):
			return none, fmt.Errorf("JSON rusak di sekitar byte ke-%d", syntax.Offset)
		case errors.As(err, &typ):
			return none, errors.New("isi file bukan objek JSON")
		}
		return none, errors.New("JSON rusak atau terpotong")
	}
	if _, err := dec.Token(); err != io.EOF {
		return none, errors.New("ada data tambahan sesudah JSON")
	}

	var v int
	if err := json.Unmarshal(keys["version"], &v); err != nil || v != version {
		return none, fmt.Errorf("versi profil tidak ada atau tidak dikenal (yang didukung: %d)", version)
	}
	for k := range keys {
		if strings.EqualFold(k, "Password") {
			return none, errors.New("profil tidak boleh memuat kolom Password, hapus kolom itu")
		}
	}

	out := file{Config: config.Default()}
	strict := json.NewDecoder(bytes.NewReader(data))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&out); err != nil {
		var typ *json.UnmarshalTypeError
		if errors.As(err, &typ) {
			// Field berisi nama kolom milik kita, bukan teks dari file.
			return none, fmt.Errorf("nilai kolom %s salah jenis", strings.TrimPrefix(typ.Field, "Config."))
		}
		return none, errors.New("ada kolom yang tidak dikenal")
	}
	return out.Config, nil
}

// check memakai aturan config.Validate, tetapi mengabaikan kolom yang belum diisi.
func check(c config.Config) error {
	err := c.Validate()
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return err
	}
	empty := map[string]bool{
		"Password":   true, // tidak pernah disimpan
		"Hostname":   c.Hostname == "",
		"Username":   c.Username == "",
		"Timezone":   c.Timezone == "",
		"SSHKeyPath": c.SSHKeyPath == "",
		"RootGB":     c.RootGB == 0,
		"VarGB":      c.VarGB == 0,
	}
	var bad []error
	for _, e := range joined.Unwrap() {
		var fe config.FieldError
		switch {
		case !errors.As(e, &fe):
			bad = append(bad, e)
		case empty[fe.Field]:
		case fe.Field == "SSHKeyPath":
			bad = append(bad, fmt.Errorf("%w (%q)", fe, c.SSHKeyPath))
		default:
			bad = append(bad, fe)
		}
	}
	return errors.Join(bad...)
}

type pathError struct {
	message string
	err     error
}

func (e pathError) Error() string { return e.message }
func (e pathError) Unwrap() error { return e.err }

// ioError menerjemahkan penyebab yang umum; errors.Is tetap bekerja.
func ioError(action string, err error) error {
	cause := "kesalahan sistem berkas"
	var errno syscall.Errno
	switch {
	case errors.Is(err, fs.ErrNotExist):
		cause = "file atau folder tidak ditemukan"
	case errors.Is(err, fs.ErrPermission):
		cause = "izin ditolak"
	case errors.Is(err, syscall.ENOSPC):
		cause = "ruang disk penuh"
	case errors.Is(err, syscall.EISDIR), errors.Is(err, fs.ErrExist):
		cause = "tujuan adalah folder"
	case errors.As(err, &errno):
		cause = fmt.Sprintf("kesalahan sistem berkas (errno %d)", int(errno))
	}
	return pathError{action + " profil: " + cause, err}
}
