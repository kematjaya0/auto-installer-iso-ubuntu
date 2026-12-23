package writer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"usb-server-installer/internal/iso"
)

const (
	maxLine   = 16 << 10
	maxDetail = 300
)

// Diganti di tes.
var pkexecPath = "/usr/bin/pkexec"

// codeMessages berisi kode yang pasti berarti USB belum diubah.
var codeMessages = map[string]error{
	codeCancelled:     ErrCancelled,
	codeTargetChanged: ErrTargetChanged,
	codeTooSmall:      ErrTooSmall,
	codeRequest:       errors.New("permintaan ditolak helper penulis USB"),
	codeUID:           errors.New("helper penulis USB harus dijalankan lewat pkexec"),
	codeISO:           errors.New("file ISO tidak bisa dipakai: harus file biasa, tidak kosong, dan bukan symlink"),
	codeISOOwner:      errors.New("file ISO harus milik pengguna yang menjalankan aplikasi"),
	codeISOOnTarget:   errors.New("file ISO berada di USB target, pindahkan dulu ke disk komputer"),
	codeList:          errors.New("daftar perangkat tidak bisa dibaca"),
	codeUnmount:       errors.New("USB sedang dipakai, tutup file dan jendela yang membuka isinya lalu coba lagi"),
	codeBusy:          errors.New("USB masih dipakai program lain, tutup programnya atau cabut lalu pasang lagi"),
	codeDevice:        errors.New("perangkat USB tidak bisa dibuka"),
}

// Run menjalankan helper lewat pkexec dan baru kembali sesudah prosesnya
// selesai. Membatalkan ctx hanya menutup stdin helper, karena proses root tidak
// bisa dihentikan dari sini. Error selain ErrVerify dan ErrIncomplete berarti
// USB belum diubah. p boleh nil.
func Run(ctx context.Context, helper string, r Request, p iso.Progress) error {
	if ctx.Err() != nil {
		return ErrCancelled
	}
	if !filepath.IsAbs(helper) {
		return fmt.Errorf("path helper harus absolut: %q", helper)
	}
	// JSON diam-diam mengganti byte yang bukan UTF-8, jadi path-nya berubah.
	if !utf8.ValidString(r.ISO) {
		return errors.New("nama file ISO bukan UTF-8, ganti namanya")
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if line = append(line, '\n'); len(line) > maxRequest {
		return errors.New("permintaan terlalu panjang")
	}

	// Bukan CommandContext: helper tidak boleh dibunuh di tengah penulisan.
	cmd := exec.Command(pkexecPath, helper)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("menjalankan pkexec: %w", err)
	}
	closeStdin := sync.OnceFunc(func() { stdin.Close() })
	// Gagal menulis berarti helper sudah keluar; kode keluarnya yang menjelaskan.
	_, _ = stdin.Write(line)
	stop := context.AfterFunc(ctx, closeStdin)

	res := readMessages(stdout, p)
	waitErr := cmd.Wait()
	stop()
	closeStdin()
	return res.outcome(waitErr)
}

type result struct {
	lines   int
	writing bool
	done    bool
	failed  *message
}

// readMessages membaca sampai helper menutup stdout. Baris yang rusak atau
// terlalu panjang diabaikan; pipa tetap dikuras supaya helper tidak tertahan.
func readMessages(r io.Reader, p iso.Progress) result {
	var res result
	br := bufio.NewReaderSize(r, maxLine)
	long := false
	for {
		line, err := br.ReadSlice('\n')
		if len(line) > 0 {
			res.lines++
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			long = true
			continue
		case err != nil:
			// Baris tanpa akhiran baru dianggap terpotong.
			_, _ = io.Copy(io.Discard, br)
			return res
		case long:
			long = false
			continue
		}
		var m message
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		switch m.Stage {
		case "write", "verify":
			res.writing = true
			if p != nil && m.Done >= 0 && m.Total >= m.Done {
				p(m.Stage, m.Done, m.Total)
			}
		case "done":
			res.done = true
		case "error":
			res.failed = &m
		}
	}
}

func (res result) outcome(waitErr error) error {
	if m := res.failed; m != nil {
		return res.fromCode(m)
	}
	if res.done {
		return nil
	}
	var exit *exec.ExitError
	if res.lines == 0 && errors.As(waitErr, &exit) {
		switch exit.ExitCode() {
		case 126:
			return ErrCancelled
		case 127:
			return errors.New("otorisasi gagal atau helper penulis USB tidak ditemukan")
		}
	}
	// Tidak pasti apakah sempat menulis, jadi dianggap sudah.
	if waitErr != nil {
		return fmt.Errorf("%w (helper berhenti: %w)", ErrIncomplete, waitErr)
	}
	return fmt.Errorf("%w (helper berhenti tanpa laporan)", ErrIncomplete)
}

func (res result) fromCode(m *message) error {
	detail := clean(m.Detail)
	var err error
	switch m.Code {
	case codeVerify:
		err = ErrVerify
	case codeIncomplete:
		err = ErrIncomplete
	default:
		known, ok := codeMessages[m.Code]
		switch {
		case !ok || res.writing:
			err = ErrIncomplete
		default:
			err = known
		}
	}
	// Rincian dari helper diawali kalimat error-nya sendiri.
	detail = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(detail, err.Error()), ":"))
	// Sentinel yang sudah jelas tidak perlu rincian.
	if detail == "" || m.Code == codeCancelled || m.Code == codeTargetChanged || m.Code == codeTooSmall {
		return err
	}
	return fmt.Errorf("%w (rincian: %s)", err, detail)
}

// clean merapikan teks dari helper sebelum tampil di UI.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	r := []rune(strings.Join(strings.Fields(s), " "))
	return string(r[:min(len(r), maxDetail)])
}
