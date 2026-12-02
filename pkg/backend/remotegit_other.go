//go:build !unix

package backend

import "os/exec"

// killProcessGroupOnCancel leaves cmd as it is: process groups are a Unix
// feature. Cancelling the context kills git alone, and runRemoteGit's wait
// delay closes the output pipes its helpers hold.
func killProcessGroupOnCancel(*exec.Cmd) {}
