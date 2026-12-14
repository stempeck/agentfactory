package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
)

// remoteonlyRefusal is read by the agent after the harness prefix "PreToolUse:Bash hook error: ", so it
// starts lower-case and names no file: an agent that is told where the mode lives goes and edits it.
const remoteonlyRefusal = "the operator has turned off opening new pull requests in this factory (remote-only delivery is on), so this was refused and nothing in this command ran. Run it again without the pull-request command, then push the branch: git push origin HEAD:<that branch> for an existing pull request's branch, otherwise git push -u origin HEAD. Do not look for another way to open a pull request. This is factory state, not a learning."

const (
	remoteonlyGuardErrPayload = "payload"
	remoteonlyGuardErrState   = "state"
	remoteonlyGuardErrLex     = "lex"
	remoteonlyGuardErrPanic   = "panic"
)

// remoteonlyGuardClassify is a seam so a test can force the classifier panic the guard must survive.
var remoteonlyGuardClassify = classifyRemoteonly

var remoteonlyGuardCmd = &cobra.Command{
	Use:    "guard",
	Short:  "PreToolUse hook: refuse an MCP pull-request create while remote-only delivery is on",
	Hidden: true,
	RunE:   runRemoteonlyGuard,
}

func init() {
	remoteonlyCmd.AddCommand(remoteonlyGuardCmd)
}

// runRemoteonlyGuard returns nil on every path: the refusal lives in the JSON it prints, and a non-zero
// exit would be read by Claude Code as a hook malfunction (ADR-007).
func runRemoteonlyGuard(cmd *cobra.Command, _ []string) error {
	p, outcome := readContainmentHookPayload(cmd)
	switch outcome {
	case containmentPayloadUsable:
		remoteonlyGuardDecide(cmd.OutOrStdout(), p)
	case containmentPayloadInvalid:
		remoteonlyGuardPayloadError()
	}
	return nil
}

// remoteonlyGuardDecide reports whether it wrote a deny. Every failure to resolve its inputs admits (ADR-007's
// remote-only exception, condition 2), and a refusal that cannot be recorded admits too, so that every refusal
// `af remoteonly status` cannot show is one that never happened. It runs first on every Bash, Write and Edit
// call with the mode off as well, and a panic exits 2, which Claude Code reads as a blocking hook error, so any
// panic on the path admits. Once the mode has read on, the panic is recorded too, so status shows the admit.
func remoteonlyGuardDecide(out io.Writer, p containmentPayload) (denied bool) {
	var root string
	on := false
	defer func() {
		if recover() != nil {
			denied = false
			if on {
				remoteonlyGuardRecordPanic(root, p.Cwd)
			}
		}
	}()
	root, ok := remoteonlyGuardRoot(p.Cwd)
	if !ok {
		return false
	}
	state, _ := remoteonlyState(root)
	on = state == remoteonlyStateOn
	if state != remoteonlyStateOn {
		if state == remoteonlyStateUnreadable {
			remoteonlyGuardError(root, p.Cwd, remoteonlyGuardErrState)
		}
		return false
	}
	route, errCode := remoteonlyGuardRoute(p)
	if errCode != "" {
		remoteonlyGuardError(root, p.Cwd, errCode)
		return false
	}
	if route == "" {
		return false
	}
	agent, err := resolveAgentName(p.Cwd, root)
	if err != nil || agent == "" {
		return false
	}
	if err := appendRemoteonlyEvent(root, remoteonlyEventRefused, agent, route); err != nil {
		return false
	}
	emitDispatchDeny(out, remoteonlyRefusal)
	return true
}

// remoteonlyGuardRoot falls back to AF_ROOT by a bare directory test, because a session that has wandered out
// of its tree still has AF_ROOT exported, and the factory-root walk is confined to its allowlisted resolvers.
func remoteonlyGuardRoot(cwd string) (string, bool) {
	if root, err := resolveInvokerRootWarn(cwd, io.Discard); err == nil {
		return root, true
	}
	afRoot := os.Getenv("AF_ROOT")
	if afRoot == "" {
		return "", false
	}
	if info, err := os.Stat(config.ConfigDir(afRoot)); err != nil || !info.IsDir() {
		return "", false
	}
	return afRoot, true
}

// remoteonlyGuardRoute decodes command into a pointer so that an absent command is a payload error while an
// empty one is a command that opens nothing.
func remoteonlyGuardRoute(p containmentPayload) (route, errCode string) {
	command := ""
	if p.ToolName == "Bash" {
		var in struct {
			Command *string `json:"command"`
		}
		if err := json.Unmarshal(p.ToolInput, &in); err != nil || in.Command == nil {
			return "", remoteonlyGuardErrPayload
		}
		command = *in.Command
	}
	route, err := remoteonlyGuardClassifySafely(p.ToolName, command)
	if err != nil {
		return "", remoteonlyGuardErrLex
	}
	return route, ""
}

// remoteonlyGuardClassifySafely recovers a classifier panic: the guard runs first on every Bash call, and a
// panic exits 2, which Claude Code reads as a blocking hook error.
func remoteonlyGuardClassifySafely(toolName, command string) (route string, err error) {
	defer func() {
		if r := recover(); r != nil {
			route, err = "", fmt.Errorf("remote-only classifier panic: %v", r)
		}
	}()
	return remoteonlyGuardClassify(toolName, command)
}

// remoteonlyGuardRecordPanic runs inside a deferred recover, where a second panic would escape, so it recovers
// its own.
func remoteonlyGuardRecordPanic(root, cwd string) {
	defer func() { _ = recover() }()
	remoteonlyGuardError(root, cwd, remoteonlyGuardErrPanic)
}

func remoteonlyGuardError(root, cwd, code string) {
	agent, _ := resolveAgentName(cwd, root)
	_ = appendRemoteonlyEvent(root, remoteonlyEventGuardError, agent, code)
}

func remoteonlyGuardPayloadError() {
	cwd, err := getWd()
	if err != nil {
		return
	}
	root, ok := remoteonlyGuardRoot(cwd)
	if !ok {
		return
	}
	if state, _ := remoteonlyState(root); state == remoteonlyStateOn {
		remoteonlyGuardError(root, cwd, remoteonlyGuardErrPayload)
	}
}
