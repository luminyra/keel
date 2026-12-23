package fspath

import (
	"runtime"
	"syscall"
	"unsafe"
)

const oSearch = 0x40000000 // O_SEARCH: needs no permission to list the directory

// The system calls that package syscall does not offer on macOS.
const (
	sysOpenat   = 463
	sysRenameat = 465
	sysUnlinkat = 472
	sysMkdirat  = 475
)

func openat(dir int, name string, flag int, perm uint32) (int, error) {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return -1, err
	}
	fd, _, errno := syscall.Syscall6(sysOpenat, uintptr(dir), uintptr(unsafe.Pointer(p)), uintptr(flag), uintptr(perm), 0, 0)
	runtime.KeepAlive(p)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

func mkdirat(dir int, name string, perm uint32) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(sysMkdirat, uintptr(dir), uintptr(unsafe.Pointer(p)), uintptr(perm))
	runtime.KeepAlive(p)
	return orNil(errno)
}

func renameat(dir int, from, to string) error {
	p, err := syscall.BytePtrFromString(from)
	if err != nil {
		return err
	}
	q, err := syscall.BytePtrFromString(to)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall6(sysRenameat, uintptr(dir), uintptr(unsafe.Pointer(p)), uintptr(dir), uintptr(unsafe.Pointer(q)), 0, 0)
	runtime.KeepAlive(p)
	runtime.KeepAlive(q)
	return orNil(errno)
}

func unlinkat(dir int, name string) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(sysUnlinkat, uintptr(dir), uintptr(unsafe.Pointer(p)), 0)
	runtime.KeepAlive(p)
	return orNil(errno)
}

func orNil(errno syscall.Errno) error {
	if errno != 0 {
		return errno
	}
	return nil
}
