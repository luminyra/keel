//go:build !unix

package main

import "os/exec"

// hookGroup leaves the process as it is where there are no process groups.
func hookGroup(*exec.Cmd) {}
