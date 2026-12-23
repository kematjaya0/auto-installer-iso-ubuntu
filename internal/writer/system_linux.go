package writer

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"usb-server-installer/internal/device"
)

func realSystem() system {
	return system{
		list: device.List,
		// Tanpa lazy atau force: yang masih dipakai harus gagal.
		unmount:  func(m string) error { return unix.Unmount(m, unix.UMOUNT_NOFOLLOW) },
		open:     openDevice,
		rdev:     blockRdev,
		attempts: 10,
		delay:    500 * time.Millisecond,
	}
}

type blockTarget struct{ fileDisk }

// openDevice membuka eksklusif; O_EXCL gagal dengan EBUSY selagi ada yang
// memasang atau memakai perangkatnya.
func openDevice(path string) (target, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return blockTarget{fileDisk{f}}, nil
}

func (b blockTarget) ID() (int64, uint64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(b.Fd()), &st); err != nil {
		return 0, 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return 0, 0, errors.New("target bukan perangkat blok")
	}
	var size uint64
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, b.Fd(), unix.BLKGETSIZE64, uintptr(unsafe.Pointer(&size))); errno != 0 {
		return 0, 0, fmt.Errorf("BLKGETSIZE64: %w", errno)
	}
	return int64(size), st.Rdev, nil
}

func (b blockTarget) Reread() error { return unix.IoctlSetInt(int(b.Fd()), unix.BLKRRPART, 0) }

func blockRdev(path string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return 0, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return 0, fmt.Errorf("%s bukan perangkat blok", path)
	}
	return st.Rdev, nil
}
