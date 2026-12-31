//go:build !linux

package sandbox

import "os/exec"

// guard is for bwrap, which only Linux has.
type guard struct{}

func newGuard([]string) (*guard, error) { return &guard{}, nil }

func (*guard) attach(*exec.Cmd) {}

func (*guard) env(string) []string { return nil }

func (*guard) release() {}

func release(*exec.Cmd) {}
