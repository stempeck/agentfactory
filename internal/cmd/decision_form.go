package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/decision"
)

func newDecisionFormCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "form <id>",
		Short: "Print the feedback form an answered gate decision releases (supervisor or operator)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			v, err := openDecisionVerb(cmd, "form")
			if err != nil {
				return err
			}
			d, err := v.deliverable(args[0])
			if err != nil {
				return err
			}
			form, err := decisionGateRendering(d)
			if err != nil {
				return err
			}
			// Not runDecisionVerb's Fprintln: the rendering ends with its own newline, and the supervisor
			// commits these bytes, which deliver --commit compares to a fresh rendering.
			_, err = fmt.Fprint(cmd.OutOrStdout(), form)
			return err
		},
	}
}

// decisionGateRendering renders the counted answer of a rendered GATE decision, refusing anything the
// formula's interlock would hold on: what form prints, deliver --commit requires.
func decisionGateRendering(d decision.Decision) (string, error) {
	n, err := decisionGateRendered(d)
	if err != nil {
		return "", err
	}
	verdict, err := decision.GateVerdict(d.Answer.Choice)
	if err != nil {
		return "", decisionRefusedf("decision %s: %v", d.ID, err)
	}
	form := decision.RenderGateForm(n, decision.GateAnswer{Verdict: verdict, Note: d.Answer.Text, Via: d.Answer.Via})
	if !decision.ReleasesGate(form) {
		return "", decisionRefusedf("the answer to decision %s would not release the gate", d.ID)
	}
	return form, nil
}
