<!-- PUBLISH CHECKLIST — cycle af-d58272f2. Tier B = YOU publish; I handle mechanics and NEVER post.
     Record the published URL (or SKIP) in the form at the bottom. Then I update the repo homepage,
     verify the live page (Phase 6), and update the ledger (Phase 7). -->

# Publish checklist — cycle af-d58272f2

Flagship: **singularity: an agent that improves your repository, one proven pull request at a time** (#165,
resolves #164).

Tier A is **merged to `main`** (PR #167, `0f5ae474`), and **v0.9.0 is released** on that commit with
binaries (https://github.com/stempeck/agentfactory/releases/tag/v0.9.0).

**What's waiting on you: one line in the form below, whenever it suits you.** You said you'll post the Medium
article later and asked me not to hold for it. Nothing else in the cycle is waiting. This step still closes only
on a recorded URL or SKIP, so that the page gets checked and the ledger stays true:
- **The URL, once it's live:** I check the live page against the approved copy (Phase 6), point the repo
  homepage at it, and add it to the ledger.
- **SKIP:** closes this cycle now with no Medium row. You can still post the article whenever you like, but
  this cycle won't check the page or move the homepage.

## Order — Medium only (there is no LinkedIn piece this cycle)

### 1. Medium (long-form) — yours to publish
- **Approved copy:** revision 3 in `.marketing/cycle-af-d58272f2-medium.md`. You approved it on #167
  ("APPROVE", 2027-01-01T05:46:56Z). The body is unchanged on `main`; the only edit since then is the recorded
  decision form.
- **Paste vehicle:** `.marketing/cycle-af-d58272f2-paste.html` on `main`, with the four figures
  (`cycle-af-d58272f2-screen-{claim,prove,judges,pr}.png`) beside it. It doesn't need refreshing: its only link is
  the repository, which is stable, and there are no placeholders left. I checked it this step: no literal `#`,
  `**`, backticks or `](` in the body text; 4 of 4 images; 7 section headings.
- **Steps:**
  1. `git pull` on `main`, then open `.marketing/cycle-af-d58272f2-paste.html` in a browser. The figures load
     from the same folder.
  2. In Medium, start a new story and type the title:
     `Every agent in my factory waits for me to hand it work. This one finds its own - and has to PROVE it.`
  3. In the browser tab: select all, copy. In Medium: paste over the story body.
  4. Subtitle: put this line in the small-T subtitle style under the title, not as a body paragraph. It is
     also Google's meta description:
     `A self-improving Claude Code agent for multi-agent orchestration - a ruler it can't touch, blind judges, and my merge as the score.`
  5. Check all four figures came through the paste, and no stray alt text or `#` came with them.
  6. Publish settings: exactly 5 topics: **AI Agents, Claude, Artificial Intelligence, Software Engineering,
     Agentic AI**.
  7. Publish, then paste the URL into the form below.
- **Open note (raised on #167 at deliver; your approved text stands):** the sentence "`fable-review` and
  `fable-increment` go over it before I ever do." isn't true of #170 yet. #170 is still open with no reviews,
  because this run had no `pr-review-increment-workflow` label. To change it, do so in Medium's editor before you
  publish. If you don't, I publish-check against the approved copy as it is.
- If anything needs fixing after it's live, Medium keeps the same URL. I'll give you exact "search for / replace
  with" pairs to run in Medium's editor.

### 2. LinkedIn (short-form) — SKIP
- Not drafted: on #166 you approved the default plan, "Medium draft only".

### 3. Repo homepage — mine to do (not yours)
- Once a Medium URL is recorded, I check its host against the runbook's `### homepage-allowlist`
  (`https://medium.com`) and set the repo homepage to it. It points at the cycle af-2c7791e3 article now.

## Operator Record
- Medium URL: SKIP
- LinkedIn URL: SKIP
- Source: Medium SKIP was copied by the agent from your web-console mail af-7072fc49 (2027-01-01T17:14:50Z,
  subject "Not publishing to medium for now, wrap it up"). Verbatim: "Not publishing to medium for now, wrap it up.
  Don't expect that to happen." LinkedIn SKIP is your "Medium draft only" approval on #166.
- Homepage: not changed, because no article shipped. It still points at the cycle af-2c7791e3 article.
