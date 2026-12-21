// Package core contains the application-wide values and logic that is shared
// by all run modes. It must stay independent of MCP transports, operating
// system services and platform specific code.
package core

// Name is the program name used in messages and in the version line.
const Name = "obsidian-mcp"

// HealthPath is the HTTP path of the built-in liveness endpoint used by the
// container healthcheck. It is independent of the MCP endpoint path.
const HealthPath = "/healthz"

// Version is the program version. It can be overridden at build time:
//
//	go build -ldflags "-X obsidian-mcp/internal/core.Version=1.2.3"
var Version = "0.1.1"

// VersionLine returns the single line printed by the version command.
func VersionLine() string {
	return Name + " " + Version
}
