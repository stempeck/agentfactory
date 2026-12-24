# Agent Commands

- `af prime` — Re-inject identity and formula step context
- `af done` — Close current step and advance
- `af mail send <to> -s <subject> -m <message>` — Send a message
- `af mail inbox` — List unread messages
- `af mail read <id>` — Read a message
- `af mail check` — Check for new mail
- `af mail reply <id> -m <message>` — Reply to a message
- `af root` — Print factory root path

## BEGIN AgentFactory Agents

Dispatch work to a specialist agent:
```
af sling --agent <name> "task description"
```

| Agent | Type | Description |
|-------|------|-------------|
| `design` | autonomous | Structured design exploration via parallel specialized analysts. |
| `design-phase-impl` | autonomous | Extract the NEXT pending phase from a reviewed implementation_plan_outline. |
| `design-plan-impl` | autonomous | Convert design skill output into an executable implementation plan outline — Mode A ONLY. |
| `design-v3` | autonomous | Structured design exploration with constraint verification, dependency mapping, and cross-dimension conflict detection for ag... |
| `design-v7` | autonomous | Sub-agent-based design orchestration that captures verbatim source in the main context, then spawns three parallel sub-agents... |
| `factoryworker` | autonomous | Full agent work lifecycle from assignment through PR submission. |
| `gherkin-breakdown` | autonomous | Create Gherkin scenarios from an English requirements document through iterative drafting, review, and validation until the f... |
| `investigate` | autonomous | Investigate a codebase question or bug with structured analysis |
| `manager` | interactive | Interactive agent for human-supervised work |
| `mergepatrol` | autonomous | PR merge processor patrol loop. |
| `minimalworker` | autonomous | Minimal directive executor with no competing identity or lifecycle opinions. |
| `rootcause-all` | autonomous | Systematic root cause analysis on problems using 5-whys, fishbone diagrams, and hypothesis testing. |
| `supervisor` | autonomous | Decision facilitator: keeps the operator's decision ledger and delivers the operator's answers; takes no formula work |
| `ultra-review` | autonomous | Multi-agent pull request review with five parallel specialized reviewers, confidence-scored filtering, and findings posted as... |
## END AgentFactory Agents
