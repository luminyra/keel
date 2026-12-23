//go:build !darwin && !linux

package fspath

import "os"

// FilePath returns where an open file really is. ok is false when the
// system cannot tell, which is always the case here.
func FilePath(*os.File) (path string, ok bool) { return "", false }

func existing(string) (string, bool) { return "", false }

const aliases = false
