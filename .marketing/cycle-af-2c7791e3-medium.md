<!-- DRAFT — cycle af-2c7791e3 flagship: the Decisions tab and the decision ledger (#157, resolves #156).
     Long-form / Medium ONLY. LinkedIn is SKIP: you approved the default "Medium draft only" plan on #158.
     REVISION 3 — adds the Decided figure you made possible by answering the release question on the page
     (your EDITED answer on af-ec2b8066, 2026-12-27 16:32Z). Revision 2 reconciled your three inline review
     comments on PR #159 (15:48–15:49Z). Every change is enumerated at the bottom; my revision-1 text is kept
     under REFERENCE ONLY.
     Voice calibrated against your newest finals: the live cycle af-b6091b1a article (your title), your
     reconciled PR #129 text (cycle-af-a6b105d1-medium.md), and the cycle-1 LinkedIn hook.
     Rules held to: lead with what you DO and the outcome; no self-congratulatory emotion; no limits, gotchas
     or "worth saying plainly" asides; no operator-facing diagnostic commands; no detail that isn't the story
     (your "tmi" and session-token comments); spaced hyphens " - ", CAPS, Q&A rhythm, first person.
     All three figures are real, read-only screenshots of YOUR running console (webui pid 3751); every capture
     script blocked every non-GET request. Figures 1 and 2 (15:53Z): the script only clicked the Decisions tab
     and one decision sign. The two decisions on them are real: af-dbd3b326 (the v0.8.0 release question this
     cycle needs at its deliver step, raised with af decision raise) and af-9850fa4d (this article's own
     READY/EDITED/SKIP form, which the supervisor found on PR #159 by itself); neither was answered then.
     Figure 3 (16:36Z): af-dbd3b326 after YOU answered it on the page (16:31Z, "Release v0.8.0 when #159
     merges"). Nothing was open at that moment, and the Decided wall then shows no signs (a bug, filed as
     #161), so the script opened the dialog through the same route a click on its sign takes
     (app.js:3072, AppViewModel.navigate('decisions/af-dbd3b326')). The dialog is exactly what a click opens.
     Tier B: YOU publish by pasting into Medium. I never post. Your edits are canonical.
     The italic line under the title goes in Medium's SUBTITLE field, not the body. -->

# I used to tell my agents to "just make a reasonable decision." Now every question they have is on one page.

*A decision ledger for autonomous Claude Code agents - multi-agent orchestration where agents ask, a supervisor collects, and you answer once.*

When you run a factory of agents, they need you to decide things ALL the time. Approve this design? Option A or option B for the schema? Is this feedback gate a pass? And where did those questions live? Mail to the supervisor or the manager. An open question in a design doc on a branch that hasn't merged. A review thread. Or a session's context that a respawn wiped an hour ago. I'd go hunting for them, and more than once I gave up and told the agents to "just make a reasonable decision" - which is me NOT deciding, and an agent guessing on my behalf.

So now there's one place.

## One page, every question

Open the web console and click **Decisions**. The count in the nav tells you how many are open. Every question any agent is waiting on, across all open work, is a sign on that page = the question, the pull request or branch it belongs to, who raised it and how long it's been open. Its light-bar is a halt meter: it fills the longer an agent has been waiting on you (amber when an agent is halted on it, cyan when it was found in a doc or a review).

[FIGURE: cycle-af-2c7791e3-screen-wall.png — CAPTURED. The Decisions page in this repository's own factory (the operator's running console, 2026-12-27 15:53Z): "Decisions 2" in the nav, 2 open / 0 halted / oldest 24m / 0 decided, and two signs. Left: DOC · scan, af-9850fa4d, "Medium article on the Decisions page: publish, edit or skip?", PR #159 and branch af/marketing-cycle-171d54, raised by marketing-cycle, open 24m. Right: MAIL · agent, af-dbd3b326, "Release v0.8.0 for #157?", branch af/marketing-cycle-171d54, raised by marketing-cycle, open 0m. Embedded in cycle-af-2c7791e3-paste.html.]

That's my own factory while this article was waiting on me. Both questions come from the agent that runs this repo's marketing cycle. The one on the right it raised itself = should this release go out as v0.8.0? The one on the left NOBODY raised. The agent had asked me, in the draft on its pull request, whether this very article is READY, EDITED or SKIP - and the supervisor found that question during its sweep and put it on the page, options and all.

## Pick an answer

Click a sign and you get the whole decision:

[FIGURE: cycle-af-2c7791e3-screen-pick.png — CAPTURED. The decision dialog for af-dbd3b326 "Release v0.8.0 for #157?" in the same console: the question, "Raised by marketing-cycle · mail", PICK AN ANSWER with three options and what each implies (1 Release v0.8.0 when #159 merges; 2 Merge #159 with no release this cycle; 3 Release v0.8.0 from main now, before #159 merges), the optional Note, WHERE IT GOES "Will be mailed to marketing-cycle, which is online.", and the Rephrase this / Send to supervisor buttons. Nothing was selected or sent. Embedded in cycle-af-2c7791e3-paste.html.]

The question, and the options with what each one IMPLIES - so I'm choosing between consequences, not guessing what "option 2" means. Pick one, add a note if the agent should know why, and the dialog tells you where your answer goes before you send it. Press **Send to supervisor**. No token, no terminal, no command. Question confusing? **Rephrase this** - say what's unclear, and the supervisor rewrites the question and its options and puts it back on the page.

## Did it land?

Under **Decided**, every answer shows where it went = delivered to the waiting agent with its mail id, or written into the document with its commit. And an agent that had stopped while it waited on you gets started again.

[FIGURE: cycle-af-2c7791e3-screen-decided.png — CAPTURED. The decided dialog for af-dbd3b326 "Release v0.8.0 for #157?" in the same console, 2026-12-27 16:36Z: ACKNOWLEDGED, answered 5m ago via web, PR #159 and branch af/marketing-cycle-171d54, THE ANSWER "Release v0.8.0 when #159 merges / Answered here, on the web", WHERE IT WENT "Answer mailed to marketing-cycle. Acknowledged by marketing-cycle.", WHAT HAPPENED Raised 44m ago → Answered 5m ago · web → Delivering → Delivered mail af-6e2a70ea → Acknowledged 4m ago, "This decision is closed and kept as a record. To reopen it, ask the supervisor.", History · 4, Back to the wall. Embedded in cycle-af-2c7791e3-paste.html.]

That's my answer to the release question above = mailed to the marketing agent, delivered with its mail id, and acknowledged.

When it's quiet, the page says "Nothing needs you" - but only after the supervisor's last sweep actually found no open question. If the page can't read the ledger, it tells you so, instead of showing an empty list that looks like good news.

## Who finds the questions?

The supervisor. It has one job now: it's the decision facilitator. It sweeps the agents' halt mail, open questions in design docs and plans on unmerged branches and pull requests, feedback gates and review threads, tracks every one of them into a decision ledger, and carries your answers back. It takes no formula work, and a fresh factory starts it for you.

An agent can also raise its question directly, as a typed decision with options (`fable-implement` does, and so did my marketing agent for the release question above), so it shows up ready to answer instead of as a paragraph you have to decode. And the watchdog leaves an agent alone while it's holding on a question for you - waiting on you isn't stalling.

Only YOU answer. The supervisor never answers for you, and an answer that shows up by mail (signed by you, or from another agent trying to be helpful) is recorded as a note while the question stays open. "A reasonable decision" isn't something an agent gets to make on my behalf anymore.

Rather talk it through? `af attach supervisor` and ask it "what decisions need to be made?" It answers from the same ledger, and whatever you decide there shows up on the page under Decided.

## Also landed with it

- **More than one factory per repo** - `./quickdocker.sh owner/repo --name review` creates a second container for the same repository, and `--name review --shell` gets you back into it.
- **The daily audit caught it, the pins moved.** From December 17 to December 24 the daily advisory audit on main was red on advisories against LiteLLM, the GitHub CLI and OpenObserve. This change moves gh to 2.108.0, OpenObserve to v1.2.0 and LiteLLM to 1.114.1, and main went green on the merge.

## Get it

The code is on GitHub: github.com/stempeck/agentfactory. Update your checkout, run `af install --agents` then `af up` from your project root, open the web console and click Decisions. (Upgrading a factory you already run? The steps are in the CHANGELOG.)

Where do YOUR agents' questions end up today - mail, a doc nobody opens, or "just make a reasonable decision"? Happy to help.

Learn it, Live it, Share it!

<!-- Alt titles if this one isn't your taste:
     - "Every question my AI agents need me to answer, on one page."
     - "My agents ask. The supervisor collects. I answer once." -->

<!-- REVISION 3 — every change made for your EDITED answer on af-ec2b8066 (Decisions page, 2026-12-27
     16:32:17Z), verbatim: "I made a decision so that you can now capture the decision screenshot to include in
     the article. Include the screen as intended, and then we'll do one more cycle of feedback after I can
     review." Direction, not replacement prose, so there is no text of yours to lift verbatim:

     8. The "Did it land?" placeholder (revision-2 change 5) is replaced by the captured figure 3
        (cycle-af-2c7791e3-screen-decided.png): the decided dialog for af-dbd3b326 with your answer, where it
        went, and the Raised → Acknowledged timeline with mail id af-6e2a70ea.
     9. One sentence added under figure 3, in the same pattern as the line under figure 1: "That's my answer
        to the release question above = mailed to the marketing agent, delivered with its mail id, and
        acknowledged."
     10. Header comment: revision 3, and the provenance of figure 3 (including how it was opened, see #161).

     Not changed, and yours to decide: "Under **Decided**, every answer shows where it went" holds only while at
     least one decision is still open. With nothing open, the Decided wall shows no signs (#161). The README,
     USING_AGENTFACTORY.md and CHANGELOG on PR #159 say the same thing. -->

<!-- REVISION 2 — every change made to reconcile your PR #159 review (voice law). Your comments were
     direction, not replacement prose, so there is no text of yours to lift verbatim:

     YOUR CUTS:
     1. Comment 5067123914 ("tmi"): removed " - packages my agents run on while they hold my credentials"
        from the daily-audit bullet. The sentence now ends at "...the GitHub CLI and OpenObserve."
     2. Comment 5067127626 (session token): removed the whole "Every web console write works at the first
        click" bullet from "Also landed with it".

     YOUR DIRECTION — "capture a screenshot that actually has a decision shown on it, and also what the
     decision-selection screen looks like (with multiple options to choose-between) in a second screenshot.
     There is more to this story, let's tell the entire story!" (comment 5067131350):
     3. Figure replaced: the "Nothing needs you" screenshot is gone. New figure 1
        (cycle-af-2c7791e3-screen-wall.png) shows two real open decisions; new figure 2
        (cycle-af-2c7791e3-screen-pick.png) shows the decision dialog with three options and their
        implications. How the decisions got there: I raised af-dbd3b326 (the release question this cycle
        needs at deliver anyway) with af decision raise; the supervisor found af-9850fa4d in this draft's
        decision form on PR #159 by itself. Both are unanswered - only you answer.
     4. Story told end to end, as new sections: "One page, every question" now says what a sign shows and
        tells what is on figure 1 (one decision raised, one found by the supervisor on the PR); new "Pick an
        answer" (the dialog: options with implications, note, where it goes, Send to supervisor, Rephrase
        this); new "Did it land?" (Decided with mail id or commit, the restart, then "Nothing needs you"
        moved here as text only).
     5. A third figure mark for the Decided view, NOT YET CAPTURED: it can only exist after you answer the
        release question on the page. Answer it there and I capture it; otherwise the mark and its
        sentence come out.
     6. Button names match the page exactly: "Send" -> "Send to supervisor", "Rephrase" -> "Rephrase this"
        (web/internal/web/static/app.js:4472,4476).
     7. "(`fable-implement` does)" -> "(`fable-implement` does, and so did my marketing agent for the
        release question above)".

     Unchanged: title, subtitle, hook, "Who finds the questions?" (apart from 7), the chat door, the
     --name bullet, "Get it", the close. -->

<!-- REFERENCE ONLY - revision-1 text your review replaced or cut. Do not paste.

     Section "One page, every question", revision 1, after its first paragraph:
       Pick an option and press **Send**. No token, no terminal, no command. Question confusing? **Rephrase** -
       say what's unclear, and the supervisor rewrites the question and its options and puts it back on the page.
       Did it land? Under **Decided**, every answer shows where it went = delivered to the waiting agent with its
       mail id, or written into the document with its commit. And an agent that had stopped while it waited on
       you gets started again.
       [FIGURE: cycle-af-2c7791e3-screen-decisions.png - the empty "Nothing needs you" page]
       That's my own factory between runs. And it only says "Nothing needs you" after the supervisor's last
       sweep actually found no open question. If the page can't read the ledger, it tells you so, instead of
       showing an empty list that looks like good news.

     Removed bullet (#2):
       - **Every web console write works at the first click** - Send, Rephrase, and the formula editor's Save
         and Generate no longer ask for a session token on the default loopback console.

     Removed clause (#1): " - packages my agents run on while they hold my credentials" -->

## Operator Decision
- Decision: READY
  (READY to approve for publishing; EDITED — I changed the text, re-check mechanics only;
   SKIP to drop this piece this cycle.)
- Review so far: EDITED-direction via three inline comments on PR #159 (ids 5067123914, 5067127626,
  5067131350, by `stempeck`, OWNER, 2026-12-27T15:48–15:49Z), relayed by your web-console mail af-20b57de7
  ("See my unresolved comments on the PR and please address them"). Reconciled above as revision 2.
- Revision 2 answer: EDITED-direction on the Decisions page (af-ec2b8066, via web, 2026-12-27T16:32:17Z):
  "I made a decision so that you can now capture the decision screenshot to include in the article. Include
  the screen as intended, and then we'll do one more cycle of feedback after I can review." Reconciled above
  as revision 3.
- Revision 3 answer: READY on the Decisions page (af-73ff67de, via web, 2026-12-27T17:05:27Z; delivered by
  mail af-3346265b), "Publish revision 3 as written", with the note verbatim: "Published:
  https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee
  We will not post LinkedIn this round, only Medium (as published). Proceed with release."
