//go:build !windows

package cmd

import (
	"os"

	"golang.org/x/sys/unix"
)

// defaultOwnsTerminalForeground reports whether this process group is the
// foreground process group of the controlling terminal. A background job can
// open /dev/tty, but Ansible stops on SIGTTOU when it sets up its prompt there.
func defaultOwnsTerminalForeground() bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer func() { _ = tty.Close() }()
	foreground, err := unix.IoctlGetInt(int(tty.Fd()), unix.TIOCGPGRP) // #nosec G115 -- file descriptors fit in int.
	return err == nil && foreground == unix.Getpgrp()
}
