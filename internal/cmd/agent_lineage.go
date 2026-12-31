package cmd

type agentLineage struct {
	Role string // AF_ROLE of the nearest agent ancestor; "" when there is none
	Root string
	PID  int
}

// readAgentLineage is a package var, outside ADR-009's external-binary scope, because the suite
// runs inside agent sessions: TestMain must be able to report "no ancestor" or every operator-path
// test classifies as agent.
var readAgentLineage = func() agentLineage { return platformAgentLineage() }
