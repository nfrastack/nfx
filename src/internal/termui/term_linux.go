// SPDX-FileCopyrightText: © 2026 Nfrastack <code@nfrastack.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux

package termui

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"unsafe"
)

type termios struct {
	Iflag, Oflag, Cflag, Lflag uint32
	Line                       byte
	Cc                         [32]byte
	Ispeed, Ospeed             uint32
}

const ioctlReadTermios = 0x5401  // TCGETS
const ioctlWriteTermios = 0x5402 // TCSETS
const ioctlWinsz = 0x5413        // TIOCGWINSZ

type winsize struct {
	Rows, Cols, Xpixel, Ypixel uint16
}

func Size(fd uintptr) (int, int) {
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(ioctlWinsz), uintptr(unsafe.Pointer(&ws)))
	if errno != 0 || ws.Cols == 0 {
		return 80, 24
	}
	return int(ws.Cols), int(ws.Rows)
}

func MakeRaw(fd uintptr) (func(), error) {
	var old termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(ioctlReadTermios), uintptr(unsafe.Pointer(&old)))
	if errno != 0 {
		return nil, fmt.Errorf("tcgetattr: %v", errno)
	}
	raw := old
	raw.Iflag &^= 0x0001 | 0x0002 | 0x0010 | 0x0020 | 0x0040 | 0x0100 // BRKINT ICRNL INPCK ISTRIP IXON IUTF8-ish
	raw.Oflag &^= 0x0001                                              // OPOST
	raw.Lflag &^= 0x0008 | 0x0002 | 0x0001 | 0x8000                   // ECHO ICANON ISIG IEXTEN
	raw.Cflag &^= 0x0100                                              // PARENB
	raw.Cflag |= 0x0020                                               // CS8
	raw.Cc[6] = 1                                                     // VMIN
	raw.Cc[5] = 0                                                     // VTIME
	_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(ioctlWriteTermios), uintptr(unsafe.Pointer(&raw)))
	if errno != 0 {
		return nil, fmt.Errorf("tcsetattr: %v", errno)
	}
	return func() {
		syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(ioctlWriteTermios), uintptr(unsafe.Pointer(&old)))
	}, nil
}

func IsTTY(f *os.File) bool {
	var t termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(ioctlReadTermios), uintptr(unsafe.Pointer(&t)))
	return errno == 0
}

var _ io.Writer
