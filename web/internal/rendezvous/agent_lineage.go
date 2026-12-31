// A copy of internal/cmd/agent_lineage.go, with agent_lineage_linux.go and agent_lineage_other.go:
// this module may not import the root one, and internal/cmd/lineage_copy_pin_test.go keeps the
// copies token-for-token equal.

package rendezvous

type agentLineage struct {
	Role string // AF_ROLE of the nearest agent ancestor; "" when there is none
	Root string
	PID  int
}

var readAgentLineage = func() agentLineage { return platformAgentLineage() }
