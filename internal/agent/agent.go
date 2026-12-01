// Package agent lists the agent providers Londok supports.
package agent

import (
	"github.com/syahronihermawan/londok/internal/agent/claude"
	"github.com/syahronihermawan/londok/internal/agent/opencode"
	"github.com/syahronihermawan/londok/internal/app"
)

// Providers returns the supported agent providers by configuration name.
func Providers() map[string]app.AgentProvider {
	return map[string]app.AgentProvider{claude.Name: claude.Provider{}, opencode.Name: opencode.Provider{}}
}
