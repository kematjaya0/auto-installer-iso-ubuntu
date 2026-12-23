// Package iso memeriksa ISO Ubuntu Server dan membuat ISO autoinstall darinya.
package iso

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Progress melaporkan kemajuan satu tahap dalam byte.
type Progress func(stage string, done, total int64)

var (
	// ErrChecksum berarti isi ISO tidak sama dengan rilis resmi.
	ErrChecksum error = errors.New("checksum ISO tidak cocok: file rusak atau berubah, unduh ulang")
	// ErrUnknownISO berarti nama file ISO tidak ada di daftar checksum.
	ErrUnknownISO error = errors.New("nama file ISO tidak dikenal di daftar checksum resmi")
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

const maxSumsBytes = 1 << 20

// Verify mencocokkan SHA256 isoPath dengan baris bernama sama di sumsURL.
// p boleh nil.
func Verify(ctx context.Context, isoPath, sumsURL string, p Progress) error {
	f, size, err := openRegular(isoPath)
	if err != nil {
		return err
	}
	defer f.Close()

	// Daftar diunduh sebelum menghitung hash supaya salah nama atau tidak ada
	// internet cepat ketahuan.
	want, err := officialSum(ctx, sumsURL, filepath.Base(isoPath))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	got, err := hashReader(ctx, f, size, "verify", p)
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, want) {
		return ErrChecksum
	}
	return nil
}

// openRegular menolak selain file biasa; membuka FIFO bisa menggantung.
func openRegular(path string) (*os.File, int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, fmt.Errorf("file ISO tidak bisa dibaca: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s bukan file ISO", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("file ISO tidak bisa dibaca: %w", err)
	}
	return f, info.Size(), nil
}

// officialSum mengambil hash name dari daftar berformat "<hash> *<nama>".
func officialSum(ctx context.Context, url, name string) (string, error) {
	const unreachable = "situs checksum tidak bisa dihubungi, periksa koneksi internet"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("%s: %w", unreachable, err)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s: %w", unreachable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s (jawaban server: %s)", unreachable, resp.Status)
	}

	valid := false
	lines := bufio.NewScanner(io.LimitReader(resp.Body, maxSumsBytes))
	for lines.Scan() {
		sum, file, ok := strings.Cut(lines.Text(), " *")
		if raw, err := hex.DecodeString(sum); !ok || err != nil || len(raw) != sha256.Size {
			continue
		}
		if file == name {
			return sum, nil
		}
		valid = true
	}
	if err := lines.Err(); err != nil {
		return "", fmt.Errorf("%s: %w", unreachable, err)
	}
	// Halaman login Wi-Fi juga menjawab 200.
	if !valid {
		return "", errors.New("jawaban situs checksum bukan daftar checksum, periksa koneksi internet")
	}
	return "", fmt.Errorf("%w: %s", ErrUnknownISO, name)
}

// hashReader menghitung SHA256 r sambil melaporkan progres.
func hashReader(ctx context.Context, r io.Reader, size int64, stage string, p Progress) (string, error) {
	h := sha256.New()
	buf := make([]byte, 1<<20)
	var done int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := r.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			done += int64(n)
			if p != nil {
				p(stage, done, max(size, done))
			}
		}
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), ctx.Err()
		}
		if err != nil {
			return "", fmt.Errorf("membaca file ISO: %w", err)
		}
	}
}
