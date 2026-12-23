//go:build !unix

package fspath

import "os"

func linked(os.FileInfo) bool { return false }
