// Command usb-server-installer adalah jendela untuk membuat dan menulis USB
// autoinstall Ubuntu Server.
package main

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
)

// Disebut satu per satu supaya binding hasil generate tidak ikut tertanam.
//
//go:embed frontend/index.html frontend/style.css frontend/main.js
var assets embed.FS

// quietLogger membuang semua pesan Wails. Saat sebuah binding gagal, Wails
// mencatat pesan mentah dari JS, yang memuat argumen termasuk password.
type quietLogger struct{}

func (quietLogger) Print(string)   {}
func (quietLogger) Trace(string)   {}
func (quietLogger) Debug(string)   {}
func (quietLogger) Info(string)    {}
func (quietLogger) Warning(string) {}
func (quietLogger) Error(string)   {}

// Fatal tetap memberi tahu bahwa aplikasi berhenti, tanpa isi pesannya.
func (quietLogger) Fatal(string) {
	fmt.Fprintln(os.Stderr, "usb-server-installer: kesalahan fatal pada antarmuka")
}

func main() {
	frontend, err := fs.Sub(assets, "frontend")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	app := newApp()

	// Ctrl+C dan SIGTERM melewati jalur tutup yang sama dengan tombol jendela,
	// supaya helper root tidak ditinggal dan ISO sementara terhapus.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for range signals {
			app.quitRequested()
		}
	}()

	err = wails.Run(&options.App{
		Title:         "Pembuat USB Ubuntu Server",
		Width:         860,
		Height:        760,
		MinWidth:      480,
		MinHeight:     560,
		AssetServer:   &assetserver.Options{Assets: frontend},
		Logger:        quietLogger{},
		OnStartup:     app.startup,
		OnBeforeClose: app.beforeClose,
		Bind:          []any{app},
		Linux: &linux.Options{
			ProgramName:      "usb-server-installer",
			WebviewGpuPolicy: linux.WebviewGpuPolicyNever,
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
