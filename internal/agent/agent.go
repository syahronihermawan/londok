// Package agent lists the agent providers DevDock supports.
package agent

import (
	"github.com/helloEmsah/devdock/internal/agent/claude"
	"github.com/helloEmsah/devdock/internal/agent/opencode"
	"github.com/helloEmsah/devdock/internal/app"
)

// Providers returns the supported agent providers by configuration name.
func Providers() map[string]app.AgentProvider {
	return map[string]app.AgentProvider{claude.Name: claude.Provider{}, opencode.Name: opencode.Provider{}}
}
