//go:build windows

package cmd

// defaultOwnsTerminalForeground: local Windows provisioning never prompts for a
// sudo password.
func defaultOwnsTerminalForeground() bool { return false }
