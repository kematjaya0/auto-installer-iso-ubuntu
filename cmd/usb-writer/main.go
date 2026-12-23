// Command usb-writer menulis ISO ke USB sebagai root lewat pkexec. Protokolnya
// ada di package writer.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"usb-server-installer/internal/writer"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usb-writer tidak menerima argumen")
		os.Exit(2)
	}
	uid := os.Getenv("PKEXEC_UID")
	os.Clearenv()
	// Dengan Notify, pipa yang tertutup menghasilkan EPIPE, bukan mematikan proses.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer stop()
	os.Exit(writer.Serve(ctx, os.Stdin, os.Stdout, uid))
}
