<!-- PUBLISH CHECKLIST — cycle af-48b34859. Tier B = YOU publish; I handle mechanics and NEVER post.
     Record each published URL (or SKIP) in the form at the bottom. Then I update the repo homepage,
     verify every page (Phase 6), and update the ledger (Phase 7). -->

# Publish checklist — cycle af-48b34859

Flagship: **Deliver on branches instead of pull requests: `af remoteonly`** (#149, #150).

Tier A is **merged to `main`** (PR #152, `346c1df8`), and **v0.7.0 is released** on that commit with
binaries (https://github.com/stempeck/agentfactory/releases/tag/v0.7.0).

**Already resolved: nothing is waiting on you.** Your mail af-f2832e91 (2026-12-14T12:44:09Z):
"we will not be actually posting the Medium article or LinkedIn for this update". Both pieces are
recorded SKIP below. The steps stay here in case you change your mind later. The Medium draft is on
`main`, so it can be posted any time.

## Order — Medium FIRST (there is no LinkedIn piece this cycle)

### 1. Medium (long-form) — SKIP this cycle
- **Reference copy:** `.marketing/cycle-af-48b34859-medium.md`.
- **Paste vehicle:** `.marketing/cycle-af-48b34859-paste.html`, with the figure
  `cycle-af-48b34859-screen-refusal.png` in the same folder. It is not refreshed this cycle: nothing is
  being published, and its only link is the repo. Phase 6 deletes it as regenerable scaffolding, and
  `md2paste.py` (kept verbatim in the marketing-cycle memory vault) rebuilds it from the `.md` if you publish later.
- Mechanics, if you publish later: open the vehicle in a browser, select everything BELOW the dashed
  line, copy it and paste it over the story BODY. Put the title and the italic subtitle in their own
  fields; the subtitle doubles as the Google meta description. Use the 5 runbook topics. Before you
  publish, check that the figure survived and that no literal `#`, `**` or backticks came along.

### 2. LinkedIn (short-form) — SKIP
- Not drafted: the plan you approved on #151 was "Medium only", and af-f2832e91 confirms it.

### 3. Repo homepage — I handle this (not you)
- Unchanged. No article shipped, so there is no URL to check against `### homepage-allowlist`. It stays
  https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e
  (cycle af-b6091b1a).

## Operator Record
- Medium URL: SKIP
- LinkedIn URL: SKIP
- Source: transcribed by the agent from operator af mail af-f2832e91 (web console, 2026-12-14T12:44:09Z),
  verbatim: "APPROVED - merged, please proceed to release stage, we will not be actually posting the
  Medium article or LinkedIn for this update, however we should proceed with the release."
