//go:build !windows

package main

import "os/exec"

func hideWindow(c *exec.Cmd) {}
func openPath(p string)      {}
func openURL(u string)       {}
func totalRAM() int          { return 8192 }
func setupConsole()          {}
