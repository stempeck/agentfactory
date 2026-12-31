//go:build !linux

package rendezvous

func platformAgentLineage() agentLineage { return agentLineage{} }
