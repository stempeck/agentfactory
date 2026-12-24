package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/session"
)

type decisionDoor string

const (
	decisionDoorOperator          decisionDoor = "operator"
	decisionDoorSupervisorSession decisionDoor = "supervisor-session"
	decisionDoorAgent             decisionDoor = "agent"
)

const (
	decisionViaCLI   = "cli"
	decisionViaChat  = "chat"
	decisionViaAgent = "agent"
)

const decisionNoOperatorAttachedRefusal = "no operator is attached to this session; an answer given here cannot be recorded as the operator's"

const (
	decisionRaiseOperatorRefusal = "af decision raise is for agents; the operator answers on the Decisions page or in af attach supervisor"
	decisionViaInSupervisorRef   = "--via is not accepted in a supervisor session"
	decisionViaRuleRefusal       = "--via must match ^[a-z]{1,16}$"
	decisionOperatorActor        = "operator"
)

var decisionViaRule = regexp.MustCompile(`^[a-z]{1,16}$`)

// decisionCallerInfo is decisionCaller's answer plus the attached-client count the chat door saw, which the
// answered event records; the count comes from the same probe that opened the door, never a second one.
type decisionCallerInfo struct {
	door    decisionDoor
	actor   string
	via     string
	clients int
}

func decisionCaller(cmd *cobra.Command, verb string) (door decisionDoor, actor, via string, err error) {
	info, err := decisionCallerDetail(cmd, verb)
	return info.door, info.actor, info.via, err
}

// decisionCallerDetail decides operator context by callerAuthority alone, never by cwd, so an operator shell
// that has cd'd into an agent directory is still the operator (P2:F-6).
func decisionCallerDetail(cmd *cobra.Command, verb string) (decisionCallerInfo, error) {
	viaFlag := cmd.Flags().Lookup("via")
	viaChanged := viaFlag != nil && viaFlag.Changed

	if callerAuthority() == AuthorityOperator {
		info := decisionCallerInfo{door: decisionDoorOperator, actor: decisionOperatorActor, via: decisionViaCLI}
		if verb == "raise" {
			return info, decisionRefused(decisionRaiseOperatorRefusal)
		}
		if viaChanged {
			if err := validateDecisionVia(viaFlag.Value.String()); err != nil {
				return info, decisionRefused(err.Error())
			}
			info.via = viaFlag.Value.String()
		}
		return info, nil
	}

	wd, err := getWd()
	if err != nil {
		return decisionCallerInfo{}, err
	}
	root, err := resolveInvokerRootWarn(wd, io.Discard)
	if err != nil {
		return decisionCallerInfo{}, err
	}

	if verb == "raise" {
		agent, err := resolveAgentName(wd, root)
		if err != nil {
			return decisionCallerInfo{}, fmt.Errorf("af decision raise cannot tell which agent is raising: %w", err)
		}
		door := decisionDoorAgent
		if supervisorSession(wd, root) {
			door = decisionDoorSupervisorSession
		}
		return decisionCallerInfo{door: door, actor: agent, via: decisionViaAgent}, nil
	}

	if !supervisorSession(wd, root) {
		info := decisionCallerInfo{door: decisionDoorAgent}
		switch {
		case verb == "list":
			return info, nil
		case verb == "reopen":
			return info, decisionRefused("af decision reopen is for the operator")
		case viaChanged:
			return info, decisionRefused(decisionAgentSessionRefusal(verb))
		}
		return info, decisionRefused("af decision " + verb + " is for the supervisor or the operator")
	}

	info := decisionCallerInfo{door: decisionDoorSupervisorSession, actor: escalationTarget, via: decisionViaChat}
	switch verb {
	case "reopen":
		return info, decisionRefused("af decision reopen is for the operator")
	case "answer", "rephrase":
		if viaChanged {
			return info, decisionRefused(decisionViaInSupervisorRef)
		}
		info.clients = supervisorAttachedClients()
		if info.clients <= 0 {
			return info, decisionRefused(decisionNoOperatorAttachedRefusal)
		}
	}
	return info, nil
}

// decisionAgentSessionRefusal is H-8 (DD:684): a --via label from an agent session is what a console started
// inside an agent's pane sends, so the sentence names the session the console has to leave.
func decisionAgentSessionRefusal(verb string) string {
	name := ""
	if os.Getenv("TMUX") != "" {
		if cur, err := newCmdTmux().CurrentSessionName(); err == nil {
			name = cur
		}
	}
	if name == "" {
		name = session.SessionName(os.Getenv("AF_ROLE"))
	}
	return fmt.Sprintf("af decision %s was run inside agent session %s; only the operator can answer. "+
		"If this came from the web console, restart the console from an operator shell", verb, name)
}

func supervisorSession(wd, root string) bool {
	if !isSelfTmuxSession(session.SessionName(escalationTarget)) {
		return false
	}
	agent, err := resolveAgentName(wd, root)
	return err == nil && agent == escalationTarget
}

func chatDoor(wd, root string) bool {
	return supervisorSession(wd, root) && supervisorAttachedClients() > 0
}

// supervisorAttachedClients fails closed: a probe error counts as nobody attached (RL-16, DD:1062).
func supervisorAttachedClients() int {
	n, err := newCmdTmux().AttachedClients(session.SessionName(escalationTarget))
	if err != nil {
		return 0
	}
	return n
}

func validateDecisionVia(via string) error {
	if !decisionViaRule.MatchString(via) {
		return errors.New(decisionViaRuleRefusal)
	}
	return nil
}
