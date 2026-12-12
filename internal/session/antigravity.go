package session

import (
	"fmt"
	"strings"

	"al.essio.dev/pkg/shellescape"
)

// antigravityCommand returns the command used to launch an Antigravity session,
// preferring the instance's stored command, then a configured custom tool
// command, and finally the default "agy" executable.
func (i *Instance) antigravityCommand(baseCommand string) string {
	if strings.TrimSpace(baseCommand) != "" {
		return baseCommand
	}
	if def := GetToolDef(i.Tool); def != nil && strings.TrimSpace(def.Command) != "" {
		return def.Command
	}
	return "agy"
}

// buildAntigravityLaunchCommand wraps an Antigravity command with the
// configured env sources plus AGENTDECK_INSTANCE_ID / AGENTDECK_PROFILE exports
// so agy and any lifecycle hooks it spawns inherit them even when tmux starts
// the command as the initial pane process before SetEnvironment runs (#3416).
func (i *Instance) buildAntigravityLaunchCommand(cmd string) string {
	envPrefix := fmt.Sprintf("export AGENTDECK_INSTANCE_ID=%s; export AGENTDECK_PROFILE=%s; ",
		shellescape.Quote(i.ID), shellescape.Quote(sessionProfileEnvValue()))
	return i.buildEnvSourceCommand() + envPrefix + cmd
}

// buildAntigravityCommand builds the launch command for Antigravity or an
// Antigravity-compatible custom tool. It preserves any custom-tool generic
// resume/dangerous flags while guaranteeing AGENTDECK_INSTANCE_ID and
// AGENTDECK_PROFILE are exported before the process starts.
func (i *Instance) buildAntigravityCommand(baseCommand string) string {
	cmd := i.antigravityCommand(baseCommand)
	if def := GetToolDef(i.Tool); def != nil {
		generic := i.buildGenericCommand(cmd)
		envSource := i.buildEnvSourceCommand()
		cmd = strings.TrimPrefix(generic, envSource)
	}
	return i.buildAntigravityLaunchCommand(cmd)
}
