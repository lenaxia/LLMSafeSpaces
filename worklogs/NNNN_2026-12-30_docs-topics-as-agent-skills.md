# Worklog — platform docs topics as agent skills

2026-12-30 · branch `feat/docs-skills` (stacked on `feat/docs-index`, #2724) · tsk-feral-canal-covers

The owner's docs-index follow-up asked whether both harnesses support
agent skills. If they do, each docs topic folder should become a skill,
generated from the same embedded bytes, installed where each harness
discovers skills, owned by agentd, and drift-tested.

## Research (details in docs/architecture/agent-skills.md)

- The pins are opencode `2.5.1` (`runtimes/opencode/Dockerfile`) and pi
  `1.10.0` (`runtimes/pi/Dockerfile`). I read the source at both tags.
- Both use a `SKILL.md` directory with name/description frontmatter, list
  the descriptions in the system prompt, load the body on demand, and
  resolve sibling files against the skill directory.
- Both take an extra skill path list in config: opencode's top-level
  `skills` array, and pi's `settings.json` `skills`. Both also read
  `~/.agents/skills`, but that is in the user's PVC home, so I did not
  use it.
- Checked against the real code: the pinned opencode binary (`opencode
  serve`, `GET /api/skill`) listed all four generated skills, and pi
  1.10.0's `loadSkills`/`formatSkillsForPrompt`, run from source under
  Node, loaded all four with no diagnostics.

## Decisions

- **Derive the skills, don't generate files into the repo.** The task
  asks for "a build-time generator … from the same embedded bytes (no
  second hand-maintained copy)". The generator, `platformSkillTree`, is a
  pure function over the embedded docs FS, so its output is fixed when
  the binary is built. init-fs runs it when it materializes the docs.
  Committing a generated tree would have meant a third copy of every doc.
- **Install under `/sandbox-runtime/skills/`** (agentd's tmpfs, beside the
  docs) and point both config writers at it, rather than writing into a
  harness's default user skill directory. Those directories live in the
  user's home or the pi agent dir, where users keep their own skills.
- **Naming.** Skills are named `platform-<topic>` (a valid Agent Skills
  name, matching the directory name). The description reads "Platform
  docs, <title>: <Purpose> When to read: <When to read>", capped at 1024
  characters. `SKILL.md` = frontmatter + README verbatim. The README also
  stays as its own file, so the skill directory is the docs folder plus
  one file.
- Dropped topics: `platform-*` directories that are no longer generated
  are removed at boot. Nothing else in the skills dir is touched.
- Docs content and layout are unchanged (they belong to the docs-index
  story).

## Verification

- `go test ./cmd/workspace-agentd/ ./pkg/agent/pi/`: the drift pin
  (skill == embedded docs == docs/automation source), frontmatter rules,
  description builder, materialization (idempotent, prune), the opencode
  hook, the pi writer option, and init-fs's happy path.
