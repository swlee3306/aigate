//go:build !unix

package reposync

import "os/exec"

func setProcessGroup(cmd *exec.Cmd) {}
