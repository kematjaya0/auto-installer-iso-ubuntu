package main

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Anak proses menjalankan main(); semua kasus berhenti sebelum menyentuh perangkat.
func TestMain(m *testing.M) {
	if os.Getenv("USB_WRITER_CHILD") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func child(args ...string) *exec.Cmd {
	c := exec.Command(os.Args[0], args...)
	c.Env = []string{"USB_WRITER_CHILD=1"}
	return c
}

func TestBadRequest(t *testing.T) {
	c := child()
	c.Stdin = strings.NewReader("halo\n")
	out, err := c.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), `"code":"bad_request"`) {
		t.Fatalf("%v %q", err, out)
	}
}

func TestClosedStdoutDoesNotKill(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	defer w.Close()
	c := child()
	c.Stdin = strings.NewReader("halo\n")
	c.Stdout = w
	var exit *exec.ExitError
	if err := c.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("mati karena SIGPIPE? %v", err)
	}
}

func TestArgumentsRefused(t *testing.T) {
	c := child("--apa")
	c.Stdin = strings.NewReader("")
	var exit *exec.ExitError
	if _, err := c.Output(); !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatal(err)
	}
}
