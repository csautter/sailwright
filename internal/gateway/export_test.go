package gateway

// EnableWindowsAgentPathsForTest lets the external tests use drive paths as agent
// paths on any host. The returned function restores the previous setting.
func EnableWindowsAgentPathsForTest() func() {
	previous := windowsAgentPaths
	windowsAgentPaths = true
	return func() { windowsAgentPaths = previous }
}
