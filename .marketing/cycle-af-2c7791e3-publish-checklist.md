<!-- PUBLISH CHECKLIST — cycle af-2c7791e3. Tier B = YOU publish; I handle mechanics and NEVER post.
     Record each published URL (or SKIP) in the form at the bottom. Then I update the repo homepage,
     verify every page (Phase 6), and update the ledger (Phase 7). -->

# Publish checklist — cycle af-2c7791e3

Flagship: **Answer what your agents ask from one page: the Decisions tab and the decision ledger** (#157, resolves #156).

Tier A is **merged to `main`** (PR #159, `772c2862`), and **v0.8.0 is released** on that commit with
binaries (https://github.com/stempeck/agentfactory/releases/tag/v0.8.0).

**Already resolved: nothing is waiting on you.** You published the Medium article yourself and recorded its URL
in your READY answer on the Decisions page (`af-73ff67de`, 2026-12-27T17:05:27Z), and you set LinkedIn to SKIP in
the same note. Both are recorded below.

## Order — Medium only (there is no LinkedIn piece this cycle)

### 1. Medium (long-form) — PUBLISHED by you
- **Approved copy:** revision 3 in `.marketing/cycle-af-2c7791e3-medium.md` (READY "Publish revision 3 as written").
- **Paste vehicle:** `.marketing/cycle-af-2c7791e3-paste.html`, with the three figures
  (`cycle-af-2c7791e3-screen-{wall,pick,decided}.png`) in the same folder. Not refreshed: you had already
  published from it, and its only link is the repo. Phase 6 deletes it as regenerable scaffolding.
- Checks I run in Phase 6 against the live page (you don't need to): no literal `#`, `**` or backticks came
  along with the paste; all three figures and their captions survived; the italic subtitle is in the subtitle
  field (it doubles as Google's meta description), not sitting as a body paragraph; the 5 runbook topics are set
  (AI Agents, Claude, Artificial Intelligence, Software Engineering, Agentic AI). The live URL's slug differs from
  the draft title, so I also compare the live title and body against the approved copy.
- If anything needs fixing after it's live, Medium keeps the same URL; I'll hand you exact
  "search for / replace with" pairs to run in Medium's editor.

### 2. LinkedIn (short-form) — SKIP
- Not drafted: you approved the default "Medium draft only" plan on #158 and restated it with your READY:
  "We will not post LinkedIn this round, only Medium (as published)."

### 3. Repo homepage — I handle this (not you)
- The recorded Medium URL's host (`https://medium.com`) is on the runbook's `### homepage-allowlist`, so I set the
  repo homepage to it. It was the cycle af-b6091b1a article.

## Operator Record
- Medium URL: https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee
- LinkedIn URL: SKIP
- Source: transcribed by the agent from your READY answer on decision af-73ff67de (Decisions page, via web,
  2026-12-27T17:05:27Z; confirmed in `af decision list --json`, not from mail alone), verbatim: "Published:
  https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee
  We will not post LinkedIn this round, only Medium (as published). Proceed with release."
