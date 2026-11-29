# Multi-agent work and context

- Date: 2026-11-16
- Status: research record; it describes what was found then, not current behavior.
- Source: `spec/history/onedrive-go-program-2026-11-10/` (the handbook, the builder and reviewer
  rules, and `context-measures-2026-11-16.md`), in git history before commit cae38767.

These findings come from running a long refactor with one coordinating session,
writer agents in their own worktrees, and reviewer agents, on a 2-core development host. The
rules that still apply are in [lessons.md](../lessons.md), "Agent work".

**Context budget (measured)**
- Compaction came at about 167K tokens. The first request after one was 134–137K with an 80–88 KB summary, but 92K with a 10 KB summary.
- Per cycle, the session's own output was 30–40K tokens and tool results 9–15K.
- The tool list was 238 KB, 186 KB of it tools never used. Denying the unused tools took the post-compaction request from 92K to 66K, about 100K of room per cycle.
- Three compactions in a row happened because the plan and the analyses (790 KB) were re-read whole after each one.
- Rules that followed:
  - never load a large plan or analysis whole: read one entry, or a section by heading and line range;
  - a compaction summary is three short paragraphs: the goal and the newest user instruction verbatim, where to resume, and what is in flight;
  - working knowledge lives in files, not in the summary;
  - state is refreshed after every event (merge, hand-back, push, user message), before the next action.
- Keep tool output small. Run builds, tests and lint through a quiet runner that logs everything and prints the exit status and tail. Grep single files with `-l` or `-m N`; never count matches per file across a tree; never print files that hold very long single lines.
- A hook that refuses large reads in the coordinating session (big files, unbounded diffs, CI logs) works. It does not cap a subagent's hand-back, so hand-backs need their own word limit.
- One wide `grep -o` on an instruction file re-attached the whole file to context. Keep greps on such files few.

**Briefing builders**
- **Keep briefs short and in a file.** About 50 lines naming:
  - the rules file and the entry to implement;
  - the worktree;
  - the report file;
  - what done means;
  - the checks to run;
  - the form of the final message.
- **The launch prompt says only "read that file and follow it".**
- **The analysis a brief points to carries no authority.** The builder checks every claim against the code, follows the code where they disagree, and reports the difference.
- **Reports:**
  - at most 60 lines: what changed, tests added, checks run;
  - deviations, only those that change behaviour, scope or an interface;
  - "Also fixed";
  - "Not fixed", as `file:line`, the fault and the fix.
- **Final message:** at most 200 words.
- **Fix what you find where you are.** A smell in a file the change touches is fixed in that change. Anything else is written down and becomes planned work the same day. A "not fixed" entry is never accepted as is: fix it, send it back, or plan it.
- **Re-read every brief against the standing rules before launching.** One draft handed the builder a live test that only the coordinator may run.
- **Builders run only the tests of the packages they touch.** On a 2-core host there is one lint at a time (one golangci-lint run takes about 4 GB) and one full verify at a time. Every heavy run goes behind a host-wide lock.
- **Builders never push or open pull requests, and never run live tests.** Live proof of a product fix is the coordinator's.
- **Check every hand-back for:**
  - process words and plan IDs in code, tests, docs or the commit message (a repository reader has none of them);
  - model names in commit trailers (one slipped through once);
  - escape sequences such as backslash-u, which a subagent's Edit or Write once turned into the literal character.
- **A builder whose context fills ("Prompt is too long") cannot be resumed.** Replace it with a new builder and a brief that first checks the earlier commit against the reviewed one.
- **Up to three builders (usually two) at once on a 2-core host.** More just queue behind the heavy-run lock.

**Briefing reviewers**
- **Read-only, with no builds or tests.** If a question needs a run, the reviewer lists the exact command.
- **Review in this order:**
  1. the decision, item by item, with each deviation judged;
  2. every report claim checked against the code;
  3. faults (lost data, races, dropped or misclassified errors, missing deadlines, locks held across I/O);
  4. tests (each fix has one that fails without it, and an absence is proven by a handled signal, never a wait window);
  5. the "not fixed" entries;
  6. house rules.
- **Hand-back:** full findings go to a file, ranked must fix / should fix / note. The message is at most 250 words, with a one-word verdict.
- **The coordinator verifies each finding** with a tight grep or a short read before acting. It reads a diff itself only when the diff is under about 300 lines.
- **Mechanical diffs (moves, renames) are checked with tools, not read.**

**What went wrong, generalized**
- **Stale "still running" notes after a compaction were wrong.** Task notifications, the agent list and the worktree's `git log` decide what is running. Never read a subagent's transcript file.
- **Several of the coordinator's own hypotheses and planned review items were wrong** until checked against the code. Do not guess causes: say "unknown" when a cause cannot be checked, and never swap a refuted guess for a new one.
- **Read the clock before writing any time; never estimate it.**
- **A long idle period, with the cause unchecked, let a usable service window go by.** Keep a state file current enough that any restart can pick the work up at once.
- **Service outages need a written rule.** Merge on the checks that need no live service, and record which changes owe a live rerun. Reviews and local gates never wait for the service.
- **A clean rebase can still break the build** (a removed export, a lint rule tripped by the combination with main). After every rebase, run build, vet and the touched tests.
- **A user-quota limit on the temp filesystem failed a gate** while `df` still showed free space. Clean Go temp directories before heavy runs.
