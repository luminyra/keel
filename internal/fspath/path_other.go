//go:build !darwin && !linux

package fspath

func existing(string) (string, bool) { return "", false }

const aliases = false
