//go:build !unix

package tools

import "testing"

func childPID(t *testing.T, _ string) int {
	t.Skip("needs Unix processes")
	return 0
}

func waitGone(t *testing.T, _ int) { t.Skip("needs Unix processes") }
