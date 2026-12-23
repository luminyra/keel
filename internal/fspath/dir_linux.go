package fspath

import "syscall"

const oSearch = 0x200000 // O_PATH: needs no permission to list the directory

func openat(dir int, name string, flag int, perm uint32) (int, error) {
	return syscall.Openat(dir, name, flag, perm)
}

func mkdirat(dir int, name string, perm uint32) error { return syscall.Mkdirat(dir, name, perm) }

func renameat(dir int, from, to string) error { return syscall.Renameat(dir, from, dir, to) }

func unlinkat(dir int, name string) error { return syscall.Unlinkat(dir, name) }
