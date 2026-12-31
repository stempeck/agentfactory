# ADR-030: A pin moves to the lowest compatible version with no known advisories, and holds while no advisory can affect agentfactory

**Status:** Accepted (operator decision, 2026-11-25)
**Date:** 2026-11-25 (written against commit `411c5577`; the commit that adds this ADR is recorded when it lands)
**Amended:** 2026-11-25 (a standalone tool moves to its newest release with no known advisory); 2026-12-19 (a pin never moves below the version it already holds); 2026-12-29 (an agent harness also moves when its newest release with no known advisory adds a model the pinned release cannot use)

## Context

agentfactory pins every component it installs, and every factory it bootstraps converges to those
pins (ADR-027). A pin carries two kinds of risk:
- **An advisory against the pinned version** is known exposure.
- **A version change is exposure too.** It brings code nobody here has reviewed, and it can break
  the components that depend on it. It also re-opens every exception recorded against the old
  version, and it has to reach every factory.

ADR-027 gives agentfactory the means to notice an advisory and remediate it. It does not say
which version a pin should be, or when a pin with an advisory against it may stay where it is.

Those answers lived in the constraints of individual designs and in operator decisions about
single components. So each remediation decided them again, and a decision made for one version
outlived the version it was made for.

The alternatives:

1. **Always the newest release.** It keeps known advisories few, but every pin becomes a moving
   target. Each upstream release is a change to review, verify and roll out, and the newest
   release is the one the fewest people have run.
2. **Move on every published fix.** This treats every advisory as exposure, whether or not it
   can affect agentfactory, so pins move as often as upstream publishes fixes.
3. **Hold a pin by exception for as long as exceptions can be written.** Pins stay stable, but an
   exception is only as good as its evidence. With no rule for when the hold ends, exceptions
   accumulate until one of them is wrong.
4. **Decide each case on its merits.** ADR-026 rejects this. Different people reach different
   versions from the same facts, and nothing makes the next decision consistent with the last.

## Decision

**When a component is pinned or its pin moves, it goes to the lowest version that has no known
advisory against it and is compatible with every other pin in agentfactory.**

**A pin then stays where it is, with exceptions for advisories that cannot affect agentfactory,
for as long as it meets the security bar. When it stops meeting the bar, or another pin's move
requires it to change, it moves by the first rule, and every exception that no longer applies is
removed.**

What the terms mean:

- **The security bar.** A version meets the bar when every known advisory against it is either:
  - fixed in that version, or
  - covered by a reviewed exception whose evidence shows the advisory cannot affect agentfactory.

  The burden is on the exception. Evidence that covers only some of the ways agentfactory installs,
  configures or runs the component does not excuse the advisory. Exceptions expire and are
  re-reviewed (ADR-027).
- **The lowest version.** The oldest release at or above the current pin with no known advisory
  against it (2026-12-19 amendment). Exceptions hold a pin in place; they never select the version
  a pin moves to. A move goes no further than that and compatibility require, because each step
  further is change that buys no security.
- **Compatible with every other pin.** Versions are judged across all of agentfactory at once. If
  a move requires another component to change, that component moves too, by the same rule, and
  not to its newest release.
- **Stops meeting the bar.** A new advisory that no exception can cover, or an exception that
  fails its re-review.
- **A completed move.** A move is complete when four things hold:
  - the component is shown to still do its job in agentfactory;
  - the moved version has no known advisory against it;
  - the old version's exceptions are gone;
  - everything that states the pin agrees with it.
- **A different selection rule.** A component may follow one only through its own recorded
  decision that states why. It still has to meet the security bar.

**Example.** In November 2026 the LiteLLM gateway's pin stopped meeting the bar: an advisory
against it affected the gateway that agents share, and no exception could cover it.
- **The new pin.** The lowest LiteLLM release that cleared every known advisory became the pin.
- **A forced move.** That release needed a newer idna than the issue store's pin allowed, so idna
  moved to the lowest release that met the new requirement and had no known advisory against it,
  not to idna's newest.
- **A new package.** An HTTP library the release brought in was pinned at the lowest release that
  cleared its own advisories.
- **The old exceptions.** Every exception recorded for the old LiteLLM version was removed.

## Consequences

**Accepted costs:**
- Choosing a version is deliberate work. Package managers resolve to the newest compatible
  release, so each candidate is checked against the advisory data and against every other pin.
- Pins sit behind upstream's newest releases, sometimes far behind.
- A pin that is held carries exceptions, and each one is re-reviewed before it expires. The
  review is the price of not moving.
- An advisory that no exception can cover forces a move, even when the move is costly.

**Earned properties:**
- Anyone who applies the rule to the same advisory data and pins reaches the same version: the
  operator, an implementer or the healing loop.
- Pins change only when security or compatibility requires it, so factories receive fewer and
  smaller changes.
- Every known advisory against every pin is either fixed or carries reviewed evidence that it
  cannot affect agentfactory.
- No exception outlives the version it was written for.

## Amendment (2026-11-25): A standalone tool moves to its newest release with no known advisory

**Status:** Accepted (operator decision, 2026-11-25).

**A standalone tool moves to its newest release that has no known advisory against it. Every
other component moves to the lowest version, as the Decision above states. A pin of either kind
stays where it is, with its exceptions, for as long as it meets the security bar.**

What the terms mean:

- **A standalone tool.** A program or toolchain that agentfactory installs and runs in its own
  right, not a package resolved into a dependency set that other pins share. The installers, the
  language toolchain, the agent harnesses and the runtime they run on are standalone tools, and
  so are the command-line tools and services agentfactory installs as programs.
- **Not a standalone tool.** A package resolved together with other pins, even one that runs as
  a service. The LiteLLM gateway is such a package, so it keeps the lowest-version rule.
- **Its newest release.** The newest release with no known advisory against it, on the release
  line or channel the tool's pin follows, such as a stable channel or a long-term-support line.
- **Why the rule differs.** The lowest-version rule exists because a move can break the packages
  resolved together with the component. A standalone tool is resolved with nothing else
  agentfactory pins, so that reason does not apply to it. The operator's earlier decisions for
  these tools already chose their newest clean release.
- **Holding.** Holding does not change. A pin of either kind stays with reviewed exceptions while
  it meets the bar, and it moves when it stops meeting the bar.

**What it supersedes.**
- ADR-027's rule that a Node.js pin behind its newest security release is a finding with no
  exception. Node.js is a standalone tool: it moves to the newest release with no known advisory
  on its line, and like every pin it may hold with reviewed exceptions while it meets the bar.
- As the authority for selecting their pins, design #743's operator decisions for pip and wheel,
  the Go toolchain, Claude Code and Codex. Where one required a tool to be on its newest secure
  release at all times, the holding rule above replaces that.

## Amendment (2026-12-19): A pin never moves below the version it already holds

**Status:** Accepted (operator decision, 2026-12-19).

**A pin never moves below the version it already holds. The lowest version is the oldest release
at or above the current pin with no known advisory against it.**

What the terms mean:

- **A pin.** Every pin, of either kind: a standalone tool, a package resolved with others, and a
  pin that another pin's move requires to change.
- **Why there is a floor.** Projects test that a newer release works with what an older one left
  behind. They rarely test the reverse, so an older release may not support changes a newer one
  introduced. Upstream also patches older release lines, so the oldest release with no known
  advisory can sit below the pin.
- **A rollback.** When a pin stops meeting the bar and no release at or above it is free of known
  advisories, going lower is a rollback, not a move under this rule. It needs the operator's
  recorded decision, and evidence that nothing the newer version wrote will break the older one.

**Accepted cost.** A patched release on an older line is passed over, even when it is the smaller
change for a factory that has not yet reached the current pin.

## Amendment (2026-12-29): An agent harness also moves when its newest clean release adds models

**Status:** Accepted (operator decision, 2026-12-29).

**An agent harness also moves when the newest release on the channel its pin follows, with no known
advisory against it, adds a model the pinned release cannot use. It moves to that release, and no
exception holds it. The `models-behind` finding of `.github/advisory-audit.sh` names that release.**

What the terms mean:

- **An agent harness.** A standalone tool that runs the agents' model sessions: Claude Code and
  Codex.
- **The channel its pin follows.** Claude Code's stable channel, and Codex's releases without
  prereleases. A release counts only once it is on that channel, however long that takes.
- **A model the pinned release cannot use.** One the vendor's own release data ties to a release
  newer than the pin: Codex's model catalog states the oldest client each model serves, and Claude
  Code's changelog announces each model a release adds. A model the pinned release already names does
  not count.
- **Why the rule differs.** A harness that cannot use the models its vendor serves leaves every agent
  on models the vendor is retiring, which is a cost no advisory measures. The move stays inside the
  security bar: it goes only to a release with no known advisory, and never below the pin.
- **What moves with it.** The gateway model lists that route to a model the release supersedes
  gain a lane for the newer model of the same family, and their aliases route to it. The model
  profiles in `.agentfactory/models.json` do not move: they stay where the operator puts them, so no
  agent switches models until the operator moves its profile.

**What it supersedes.** For agent harnesses, the Decision's earned property that pins change only
when security or compatibility requires it.

## Corpus links

- Related ADRs: [ADR-026](ADR-026-most-secure-way-to-run-an-agent.md) (the commitment this rule
  serves), [ADR-027](ADR-027-bootstrap-convergence-contract.md) (the exception register, the
  decay job and the healing loop that apply it),
  [ADR-024](ADR-024-gateway-shims-and-litellm-pin-gate.md) (how a gateway move is shown to still
  work), [ADR-019](ADR-019-no-container-recreation.md) (why every change reaches every factory).
- Supersedes, as the authority for choosing a pin: design #743's lowest-fixed-version constraint,
  and the operator decision that held the gateway at LiteLLM 1.93.2 (cited as text: the OSS
  repository does not carry `.designs/`).
- Supersedes, by the 2026-11-25 amendment: the Node.js clause of
  [ADR-027](ADR-027-bootstrap-convergence-contract.md), and, as the authority for selecting their
  pins, design #743's operator decisions for pip and wheel, the Go toolchain, Claude Code and Codex.
