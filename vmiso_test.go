//go:build vmiso

// Pembuat ISO untuk test/vm.sh: memakai jalur SaveISO milik aplikasi, hanya
// dialog file dan event yang diganti.
package main

import (
	"context"
	"os"
	"testing"
)

func TestVMISO(t *testing.T) {
	src, out := os.Getenv("VM_ISO_SRC"), os.Getenv("VM_ISO_OUT")
	a := newApp()
	a.ctx = context.Background()
	a.saveFile = func(context.Context, fileDialog) (string, error) { return out, nil }
	a.emit = func(context.Context, string, any) {}

	c := a.Defaults()
	c.Hostname, c.Username = "uji-server", "kematjaya"
	c.SSHKeyPath = os.Getenv("VM_SSH_KEY")
	c.SwapGB = 0
	c.Docker, c.Tailscale = true, true
	c.ExtraPackages = []string{"htop", "paket-tidak-ada"}
	res := a.SaveISO(Form{Config: c, Password: os.Getenv("VM_PASSWORD")}, src)
	if !res.OK {
		t.Fatalf("%+v", res)
	}
}
