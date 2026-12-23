// Command writertest memanggil writer.Run dan report.Read seperti aplikasi,
// untuk diuji di server VM yang tidak punya antarmuka. Lihat test/vm.sh.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"usb-server-installer/internal/report"
	"usb-server-installer/internal/writer"
)

const helper = "/usr/local/libexec/usb-writer"

func class(err error) string {
	for name, target := range map[string]error{
		"ErrCancelled": writer.ErrCancelled, "ErrTargetChanged": writer.ErrTargetChanged,
		"ErrTooSmall": writer.ErrTooSmall, "ErrVerify": writer.ErrVerify, "ErrIncomplete": writer.ErrIncomplete,
		"ErrNotFound": report.ErrNotFound, "ErrMultiple": report.ErrMultiple, "ErrNoReport": report.ErrNoReport,
		"ErrNotAuthorized": report.ErrNotAuthorized, "ErrUnmount": report.ErrUnmount,
	} {
		if errors.Is(err, target) {
			return name
		}
	}
	return "lain"
}

func main() {
	var r writer.Request
	flag.StringVar(&r.Device, "device", "", "")
	flag.StringVar(&r.Serial, "serial", "", "")
	flag.Int64Var(&r.Size, "size", 0, "")
	flag.StringVar(&r.ISO, "iso", "", "")
	flag.StringVar(&r.SHA256, "sha", "", "")
	cancelAt := flag.Int64("cancel-at", -1, "batalkan saat penulisan mencapai persen ini")
	readReport := flag.Bool("report", false, "baca laporan")
	flag.Parse()

	if *readReport {
		rep, err := report.Read(context.Background())
		if err != nil {
			fmt.Printf("RESULT %s %v\n", class(err), err)
			return
		}
		first, _, _ := strings.Cut(rep.Text, "\n")
		fmt.Printf("RESULT ok status=%q baris1=%q\n", rep.Status, first)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	last := ""
	err := writer.Run(ctx, helper, r, func(stage string, done, total int64) {
		if total <= 0 {
			return
		}
		percent := done * 100 / total
		if line := fmt.Sprintf("PCT %s %d", stage, percent/10*10); line != last {
			last = line
			fmt.Println(line)
		}
		if stage == "write" && *cancelAt >= 0 && percent >= *cancelAt {
			cancel()
		}
	})
	if err != nil {
		fmt.Printf("RESULT %s %v\n", class(err), err)
		return
	}
	fmt.Println("RESULT ok")
}
