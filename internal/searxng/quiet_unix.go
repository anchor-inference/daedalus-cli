//go:build !windows

package searxng

import "os/exec"

func quiet(*exec.Cmd) {}
