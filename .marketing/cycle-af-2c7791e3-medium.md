<!-- DRAFT — cycle af-2c7791e3 flagship: the Decisions tab and the decision ledger (#157, resolves #156).
     Long-form / Medium ONLY. LinkedIn is SKIP: you approved the default "Medium draft only" plan on #158.
     Voice calibrated against your newest finals: the live cycle af-b6091b1a article (your title), your
     reconciled PR #129 text (cycle-af-a6b105d1-medium.md), and the cycle-1 LinkedIn hook.
     Rules held to:
     - lead with what you DO (click Decisions, pick, Send) and the outcome you get
     - no self-congratulatory emotion
     - no limits, gotchas or "worth saying plainly" asides
     - no operator-facing diagnostic commands (af attach supervisor is the chat door, not a diagnostic)
     - spaced hyphens " - ", CAPS for emphasis, Q&A rhythm, first person
     Every claim below was verified against source at GATE 3 or in this phase. The one figure is a real
     screenshot of YOUR web console's Decisions page (webui pid 3751, built into this factory), taken
     read-only: the script only clicked the Decisions nav link and made no write.
     Tier B: YOU publish by pasting into Medium. I never post. Your edits are canonical: if you change the
     text, I re-check mechanics only and enumerate every change.
     The italic line under the title goes in Medium's SUBTITLE field, not the body. -->

# I used to tell my agents to "just make a reasonable decision." Now every question they have is on one page.

*A decision ledger for autonomous Claude Code agents - multi-agent orchestration where agents ask, a supervisor collects, and you answer once.*

When you run a factory of agents, they need you to decide things ALL the time. Approve this design? Option A or option B for the schema? Is this feedback gate a pass? And where did those questions live? Mail to the supervisor or the manager. An open question in a design doc on a branch that hasn't merged. A review thread. Or a session's context that a respawn wiped an hour ago. I'd go hunting for them, and more than once I gave up and told the agents to "just make a reasonable decision" - which is me NOT deciding, and an agent guessing on my behalf.

So now there's one place.

## One page, every question

Open the web console and click **Decisions**. The count in the nav tells you how many are open. Every question any agent is waiting on, across all open work, is a sign on that page = the question, the options, what each option implies, and the pull request or branch it belongs to. Its light-bar is a halt meter: it fills the longer an agent has been waiting on you (amber when an agent is halted on it, cyan when it was found in a doc or a review).

Pick an option and press **Send**. No token, no terminal, no command. Question confusing? **Rephrase** - say what's unclear, and the supervisor rewrites the question and its options and puts it back on the page.

Did it land? Under **Decided**, every answer shows where it went = delivered to the waiting agent with its mail id, or written into the document with its commit. And an agent that had stopped while it waited on you gets started again.

[FIGURE: cycle-af-2c7791e3-screen-decisions.png — CAPTURED. A real screenshot of the Decisions page in this repository's own factory (the operator's running console, 2026-12-27): "Nothing needs you", the supervisor online and swept 7 minutes earlier, 0 open / 0 halted / 0 decided, the Open / Rephrasing / Decided filters, Halted only, Source (Mail, Doc, Gate, Review), Location (On a PR, Branch only), the halt-meter legend, and the `af attach supervisor` line. Embedded in cycle-af-2c7791e3-paste.html.]

That's my own factory between runs. And it only says "Nothing needs you" after the supervisor's last sweep actually found no open question. If the page can't read the ledger, it tells you so, instead of showing an empty list that looks like good news.

## Who finds the questions?

The supervisor. It has one job now: it's the decision facilitator. It sweeps the agents' halt mail, open questions in design docs and plans on unmerged branches and pull requests, feedback gates and review threads, tracks every one of them into a decision ledger, and carries your answers back. It takes no formula work, and a fresh factory starts it for you.

An agent's formula can raise its question as a typed decision with options (`fable-implement` does), so it shows up ready to answer instead of as a paragraph you have to decode. And the watchdog leaves an agent alone while it's holding on a question for you - waiting on you isn't stalling.

Only YOU answer. The supervisor never answers for you, and an answer that shows up by mail (signed by you, or from another agent trying to be helpful) is recorded as a note while the question stays open. "A reasonable decision" isn't something an agent gets to make on my behalf anymore.

Rather talk it through? `af attach supervisor` and ask it "what decisions need to be made?" It answers from the same ledger, and whatever you decide there shows up on the page under Decided.

## Also landed with it

- **Every web console write works at the first click** - Send, Rephrase, and the formula editor's Save and Generate no longer ask for a session token on the default loopback console.
- **More than one factory per repo** - `./quickdocker.sh owner/repo --name review` creates a second container for the same repository, and `--name review --shell` gets you back into it.
- **The daily audit caught it, the pins moved.** From December 17 to December 24 the daily advisory audit on main was red on advisories against LiteLLM, the GitHub CLI and OpenObserve - packages my agents run on while they hold my credentials. This change moves gh to 2.108.0, OpenObserve to v1.2.0 and LiteLLM to 1.114.1, and main went green on the merge.

## Get it

The code is on GitHub: github.com/stempeck/agentfactory. Update your checkout, run `af install --agents` then `af up` from your project root, open the web console and click Decisions. (Upgrading a factory you already run? The steps are in the CHANGELOG.)

Where do YOUR agents' questions end up today - mail, a doc nobody opens, or "just make a reasonable decision"? Happy to help.

Learn it, Live it, Share it!

<!-- Alt titles if this one isn't your taste:
     - "Every question my AI agents need me to answer, on one page."
     - "My agents ask. The supervisor collects. I answer once." -->

<!-- No text of yours is in this draft yet, so there is no mechanics-change list. If you edit it, your
     version becomes canonical and every change I make to it is listed here. -->

## Operator Decision
- Decision: ______
  (READY to approve for publishing; EDITED — I changed the text, re-check mechanics only;
   SKIP to drop this piece this cycle.)
