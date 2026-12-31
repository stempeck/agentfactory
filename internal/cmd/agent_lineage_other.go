//go:build !linux

package cmd

func platformAgentLineage() agentLineage { return agentLineage{} }
