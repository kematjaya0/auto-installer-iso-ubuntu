package writer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fake mengganti pkexec dengan skrip shell; "$1" adalah path helper.
func fake(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pkexec")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	old := pkexecPath
	pkexecPath = p
	t.Cleanup(func() { pkexecPath = old })
	return filepath.Dir(p)
}

var testReq = Request{Device: "/dev/sdz", Serial: "S", Size: 1, ISO: "/a.iso", SHA256: "x"}

func emit(stage, code string) string {
	b, _ := json.Marshal(message{Stage: stage, Code: code})
	return "echo '" + string(b) + "'\n"
}

func TestRunProgress(t *testing.T) {
	dir := fake(t, `d=$(dirname "$0")
echo "$1" > "$d/arg"
head -n1 > "$d/req"
echo '{"stage":"write","done":1,"total":2}'
echo 'bukan json'
head -c 200000 /dev/zero | tr '\0' a; echo
echo 'null'
echo '{"stage":"write","done":-5,"total":2}'
echo '{"stage":"verify","done":2,"total":2}'
echo '{"stage":"done"}'
`)
	var got []string
	err := Run(context.Background(), "/usr/local/libexec/usb-writer", testReq, func(stage string, done, total int64) {
		got = append(got, stage)
		if done < 0 {
			t.Error("done negatif")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"write", "verify"}) {
		t.Fatalf("progres %v", got)
	}
	arg, _ := os.ReadFile(filepath.Join(dir, "arg"))
	var r Request
	line, _ := os.ReadFile(filepath.Join(dir, "req"))
	if string(arg) != "/usr/local/libexec/usb-writer\n" || json.Unmarshal(line, &r) != nil || r != testReq {
		t.Fatalf("arg %q req %q", arg, line)
	}
	if err := Run(context.Background(), "/h", testReq, nil); err != nil {
		t.Fatal(err)
	}
}

func TestRunErrors(t *testing.T) {
	kinds := []error{ErrCancelled, ErrTargetChanged, ErrTooSmall, ErrVerify, ErrIncomplete}
	writing := `echo '{"stage":"write","done":0,"total":2}'` + "\n"
	cases := map[string]struct {
		script string
		want   error // nil: error lain, USB belum diubah
	}{
		"126":                      {"exit 126", ErrCancelled},
		"127":                      {"exit 127", nil},
		"mati tanpa done":          {writing, ErrIncomplete},
		"mati tanpa apa pun":       {"exit 2", ErrIncomplete},
		"exit 0 tanpa apa pun":     {"exit 0", ErrIncomplete},
		"mati kena sinyal":         {writing + "kill -9 $$", ErrIncomplete},
		"127 sesudah menulis":      {writing + "exit 127", ErrIncomplete},
		"baris terpotong":          {`printf '{"stage":"done"'`, ErrIncomplete},
		"sampah saja":              {"echo halo; exit 0", ErrIncomplete},
		"kode tak dikenal":         {emit("error", "apa_ini") + "exit 1", ErrIncomplete},
		"tanpa kode":               {emit("error", "") + "exit 1", ErrIncomplete},
		"batal tapi sudah menulis": {writing + emit("error", codeCancelled) + "exit 1", ErrIncomplete},
	}
	mapped := map[string]error{
		codeCancelled: ErrCancelled, codeTargetChanged: ErrTargetChanged, codeTooSmall: ErrTooSmall,
		codeVerify: ErrVerify, codeIncomplete: ErrIncomplete,
		codeRequest: nil, codeUID: nil, codeISO: nil, codeISOOwner: nil, codeISOOnTarget: nil,
		codeList: nil, codeUnmount: nil, codeBusy: nil, codeDevice: nil,
	}
	for code, want := range mapped {
		cases["kode "+code] = struct {
			script string
			want   error
		}{emit("error", code) + "exit 1", want}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fake(t, "read line\n"+c.script)
			err := Run(context.Background(), "/h", testReq, nil)
			if err == nil {
				t.Fatalf("err = %v", err)
			}
			for _, k := range kinds {
				if errors.Is(err, k) != (k == c.want) {
					t.Fatalf("err = %v; errors.Is(%v) salah", err, k)
				}
			}
		})
	}
}

func TestRunMessages(t *testing.T) {
	// Tiap kode punya pesan sendiri.
	seen := map[string]bool{}
	for _, code := range []string{codeRequest, codeUID, codeISO, codeISOOwner, codeISOOnTarget, codeList, codeUnmount, codeBusy, codeDevice} {
		fake(t, emit("error", code))
		msg := Run(context.Background(), "/h", testReq, nil).Error()
		if seen[msg] {
			t.Errorf("%s: pesan sama %q", code, msg)
		}
		seen[msg] = true
	}
	fake(t, emit("error", codeUnmount))
	if err := Run(context.Background(), "/h", testReq, nil); !strings.Contains(err.Error(), "tutup") {
		t.Errorf("pesan sibuk: %v", err)
	}
}

func TestRunCancelWaits(t *testing.T) {
	dir := fake(t, `read line
echo '{"stage":"write","done":0,"total":2}'
cat >/dev/null
sleep 0.3
touch "$(dirname "$0")/selesai"
echo '{"stage":"error","code":"incomplete"}'
exit 1
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	err := Run(ctx, "/h", testReq, func(string, int64, int64) { cancel() })
	if !errors.Is(err, ErrIncomplete) {
		t.Fatal(err)
	}
	if _, e := os.Stat(filepath.Join(dir, "selesai")); e != nil || time.Since(start) < 300*time.Millisecond {
		t.Fatal("Run kembali sebelum helper selesai, atau helper dibunuh")
	}
}

func TestRunRefuses(t *testing.T) {
	dir := fake(t, `touch "$(dirname "$0")/jalan"`)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(cancelled, "/h", testReq, nil); !errors.Is(err, ErrCancelled) {
		t.Fatal(err)
	}
	big := testReq
	big.ISO = "/" + strings.Repeat("a", 70000)
	bad := testReq
	bad.ISO = "/\xff.iso"
	for name, err := range map[string]error{
		"helper relatif": Run(context.Background(), "usb-writer", testReq, nil),
		"request besar":  Run(context.Background(), "/h", big, nil),
		"bukan UTF-8":    Run(context.Background(), "/h", bad, nil),
	} {
		if err == nil || errors.Is(err, ErrIncomplete) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "jalan")); err == nil {
		t.Fatal("pkexec tidak boleh dijalankan")
	}
	pkexecPath = "/tidak/ada"
	if err := Run(context.Background(), "/h", testReq, nil); err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatal(err)
	}
}

// Helper mengirim pesan error lengkap sebagai rincian, yang diawali kalimat
// sentinelnya sendiri; kalimat itu tidak boleh tampil dua kali.
func TestDetailNotRepeated(t *testing.T) {
	for code, sentinel := range map[string]error{codeIncomplete: ErrIncomplete, codeVerify: ErrVerify} {
		m := &message{Code: code, Detail: fmt.Errorf("%w: menulis ke USB: rusak", sentinel).Error()}
		err := result{writing: true}.fromCode(m)
		if !errors.Is(err, sentinel) {
			t.Fatalf("%s: %v", code, err)
		}
		if want := sentinel.Error() + " (rincian: menulis ke USB: rusak)"; err.Error() != want {
			t.Errorf("%s: %q", code, err)
		}
		if got := (result{}).fromCode(&message{Code: code, Detail: sentinel.Error()}); got.Error() != sentinel.Error() {
			t.Errorf("%s tanpa rincian: %q", code, got)
		}
	}
}
