# Sprint Board — worked story patterns

**Purpose.** How to write, drive, review and inherit Sprint Board
stories: the standing process rules, the three lifecycles, the board
shapes, and one worked story per use-case theme.

**When to read.** Before `board_create_story` or `board_import_plan`,
before writing a charter, and when a story bounces or lapses. Each file
starts with a greppable header; `grep '^Description:' *.md` here is the
one-line catalog.

**Files, in reading order:**

1. `process-discipline.md`: the rules every charter references (review,
   merge, push, evidence, turn budget and waits).
2. `lifecycle-happy-path.md`: create to done, with the tool move at each stage.
3. `lifecycle-fail-bounce.md`: a fail verdict, and iterating on the same pull request.
4. `lifecycle-salvage.md`: inheriting a lapsed attempt without restarting.
5. `shape-single-story.md`: one story, no plan.
6. `shape-epic-plan.md`: an epic plus stories and dependency edges from one file.
7. `shape-prelim-story.md`: scoping and design first, implementation gated on it.
8. `shape-reviewer-checkable.md`: criteria a reviewer can verify.
9. The use-case examples (read the one closest to your story):
   `code-story.md`, `research-story.md`, `creative-writing-story.md`,
   `data-analytics-story.md`, `data-post-processing-story.md`,
   `batch-content-ops-story.md`.
