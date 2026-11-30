<!-- PUBLISH CHECKLIST — cycle af-b6091b1a. Tier B = YOU publish; I handle mechanics and NEVER post.
     Operator: Glenn Stempeck (Medium @glennstempeck). Record the published URL (or SKIP) as a comment on
     the notify issue; I transcribe it into the form below, update the repo homepage, verify the page
     (Phase 6), and update the ledger (Phase 7). -->

# Publish checklist — cycle af-b6091b1a

Flagship: **two new agents turn a reviewed plan into a pull request**: `rapid-soldesign-engineer` and
`design-phase-impl` (#143).

Tier A is **merged to `main`** (PR #145, merge commit `47a1df5e`), and **v0.6.0 is released** on that commit:
https://github.com/stempeck/agentfactory/releases/tag/v0.6.0. The Medium draft was approved **READY** on
#145. Its only link is the repo, and both figures are live on `main`, so you can publish now.

## Order — Medium only

LinkedIn is **SKIP** by your call on #144 ("APPROVE + MEDIUM (no LinkedIn)"). There is nothing else to post.

### 1. Medium (long-form)
- **Reference copy:** `.marketing/cycle-af-b6091b1a-medium.md` (on `main`).
- **Paste vehicle:** `.marketing/cycle-af-b6091b1a-paste.html`, READY and **refreshed at Phase 5**. It
  carries the approved copy unchanged, and both figures now load from their live URLs on the `v0.6.0` tag
  instead of from files beside it, so the copied body carries `https` images Medium can fetch. The refresh is
  on the cycle branch (commit `682f2902`), not yet on `main`, so the copy in your checkout of `main` is
  the old one. Medium ignores pasted markdown, so paste from the **HTML vehicle**, never the `.md`.

Mechanics:
1. Download the refreshed vehicle and open it in a browser:
   ```
   curl -fsSL https://raw.githubusercontent.com/stempeck/agentfactory/682f29021d98308c51020be3590853396e5d8bfa/.marketing/cycle-af-b6091b1a-paste.html -o ~/Downloads/af-medium-paste.html && open ~/Downloads/af-medium-paste.html
   ```
   Then **Select-All → Copy → paste over the Medium story BODY**.
2. **Title:** `I hand my agent factory a reviewed plan. It hands me back a pull request.` (two alternates
   are in the draft's trailing comment if you prefer one).
3. **Subtitle** (small-T field, also Google's meta description): *"Two new autonomous agents for Claude Code
   build a reviewed plan phase by phase, into a pull request - multi-agent orchestration with
   agentfactory."*
4. **Topics (exactly 5):** `AI Agents`, `Claude`, `Artificial Intelligence`, `Software Engineering`,
   `Agentic AI`.
5. **Check before you hit publish:**
   - Both figures survived the paste: the pipeline diagram after the first section's opening paragraph,
     and the Sling screen in "Or don't type anything at all".
   - No stray `#`, `**`, backtick fence or alt text rode along.
   - The subtitle sits in the subtitle field, not as a body paragraph.
   - If a figure did not come through, add it from these files (both return HTTP 200):
     - https://raw.githubusercontent.com/stempeck/agentfactory/main/.marketing/cycle-af-b6091b1a-diagram.png
     - https://raw.githubusercontent.com/stempeck/agentfactory/main/.marketing/cycle-af-b6091b1a-screen-sling.png
6. Publish → **comment the Medium URL on the notify issue.**

### 2. Repo homepage — I handle this (not you)
Once you record the Medium URL, I validate it against the runbook homepage-allowlist (`https://medium.com`)
and run `gh repo edit stempeck/agentfactory --homepage <url>`. The homepage currently points at the
af-91fe0795 article. If the host isn't allowlisted, I refuse and flag it instead of guessing.

## Form — record each published URL (or SKIP)

- **Medium URL:** https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e   (operator mail af-bd8e10ea, 2026-11-29: "medium was already published"; checked live in headless Chromium: HTTP 200, author Glenn Stempeck)
- **LinkedIn URL:** SKIP   (operator chose "Medium only" on #144)
- **Notes:** You published under your own title, "GitHub issues turned into autonomous solution design, plan,
  implementation, code review with fixes ready to merge". Your edits are canonical. The URL host
  `https://medium.com` passed the runbook allowlist, and the repo homepage now points at the article
  (it was the af-91fe0795 article). v0.6.0 was already released at deliver.

Once the Medium URL is recorded (or SKIP), I verify the published page with a fetch and a screenshot
(Phase 6), update the homepage, delete the regenerable paste vehicle from the tree, and update the
announced-features ledger and write the cycle report (Phase 7).
