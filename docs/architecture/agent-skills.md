# Agent skills from the platform docs

Each topic folder of the platform docs (`docs/automation/<topic>/`) also
ships as an agent skill named `platform-<topic>`. The harness lists the
skill's description in the system prompt and loads the body when the
task calls for it, so an agent finds the docs without knowing the
`/sandbox-runtime/docs/` path.

## How it works

- **Source.** The skills are derived from the docs tree the agentd binary
  embeds (`cmd/workspace-agentd/embedded_docs/`, drift-pinned to
  `docs/automation/`). `platformSkillTree`
  (`cmd/workspace-agentd/platform_skills.go`) is a pure function of those
  embedded bytes, so there is no second copy to maintain, and the skills
  always match the binary's platform version, like the docs.
- **Shape.** `<topic>/` becomes `platform-<topic>/`, holding:
  - `SKILL.md`: frontmatter `name: platform-<topic>` and a `description`
    built from the topic README's first lines (the H1 title, then the
    **Purpose.** and **When to read.** paragraphs, capped at 1024
    characters), followed by the topic `README.md` verbatim;
  - every file of the topic folder, byte-identical (including
    `README.md`).
- **Install.** init-fs materializes the tree at `/sandbox-runtime/skills/`
  right after the docs, using the docs' mechanism and failure posture
  (idempotent, atomic writes, stale files removed, never blocks boot). It
  also removes `platform-*` skills that are no longer generated, and
  leaves anything else in that directory alone.
- **Discovery.** Both harness config writers list that directory:
  - opencode: the agent config's top-level `skills` array
    (`injectPlatformSkills`, in the same pre-marshal hook that adds the
    platform MCP entry and plugin);
  - pi: `settings.json` `skills` (`pi.WithPlatformSkillPaths`, set for
    every writer in `newPiConfigWriter`).

  Neither writer drops a user's own entries. A `skills` value that is not
  a list is left alone.
- **Drift test.** `platform_skills_test.go` checks that every topic is
  exactly one skill, that every skill file except `SKILL.md` is
  byte-identical to the embedded docs and to `docs/automation/`, that the
  `SKILL.md` body is the README verbatim, and that the frontmatter
  follows the Agent Skills rules both harnesses apply.

Adding a topic folder to the docs adds a skill with no Go change, as long
as its README keeps the title / **Purpose.** / **When to read.** layout
(the generator rejects a README without it, and the test catches that).

## Findings: how the pinned harnesses discover and load skills

Researched against the pinned sources: opencode `v2.5.1`
(`runtimes/opencode/Dockerfile`, `anomalyco/opencode` tag `v2.5.1`) and
pi `v1.10.0` (`runtimes/pi/Dockerfile`, `earendil-works/pi` tag
`v1.10.0`). Both were then checked by running the real code (below).

### opencode 2.5.1

- **Format.** A directory containing `SKILL.md`, with optional YAML
  frontmatter `name`, `description`, `metadata`, and
  `disable-model-invocation` (`packages/core/src/config/plugin/skill-file.ts`).
  The id is the directory name. The name defaults to the id. Frontmatter
  is parsed with gray-matter (`config/markdown.ts`). A loose `*.md` file
  at a source root also counts as a skill.
- **Discovery** (`config/plugin/skill.ts`, `config/discovery.ts`,
  `config/plugin/skill-scan.ts`):
  - `skill/` and `skills/` under every config directory: `/etc/opencode`,
    `~/.config/opencode` (`$XDG_CONFIG_HOME/opencode`), and every
    project `.opencode/` from the root down to the working directory;
  - compatibility roots: `~/.claude/skills`, `~/.agents/skills`, and
    project `.claude/skills` and `.agents/skills`;
  - **configurable:** the config's top-level `skills` array of paths or
    URLs (`packages/schema/src/config.ts`: "Additional paths or URLs to
    discover skills from"; `~/` expands, relative paths resolve against
    the working directory).

  The scan recurses up to depth 6, skips dot-directories, follows
  symlinks, and watches the sources, so changes are rescanned live.
- **How the description is surfaced** (`skill/instructions.ts`): an
  `<available_skills>` block in the system instructions with each skill's
  id, name and description. A skill with no description, or with
  autoinvoke disabled, is not listed. The `skill` tool loads the body.
- **Sibling files** (`skill.ts` `prepare` / `toModelOutput`): the loaded
  skill reports `Base directory for this skill: <dir>`, states that
  relative paths resolve against it, and lists up to 10 sibling files
  (sampled).

### pi 1.10.0

- **Format.** It implements the Agent Skills specification
  (`packages/coding-agent/docs/skills.md`). A directory containing
  `SKILL.md`, with YAML frontmatter (`name`, `description`, `license`,
  `compatibility`, `metadata`, `allowed-tools`,
  `disable-model-invocation`). The name must be lowercase letters, digits
  and hyphens, at most 64 characters. The description must be at most
  1024 characters, and a skill without one is not loaded
  (`src/core/skills.ts`).
- **Discovery** (`src/core/package-manager.ts`
  `addAutoDiscoveredResources`, `collectSkillEntries`):
  - user: `<agentDir>/skills/` (`PI_CODING_AGENT_DIR`, default
    `~/.pi/agent`) and `~/.agents/skills/`;
  - project (only for trusted projects): `.pi/skills/`, plus
    `.agents/skills/` in the working directory and its ancestors up to the
    git root;
  - **configurable:** `settings.json` `skills` (files or directories,
    `docs/settings.md`); user-settings entries resolve against the agent
    dir. Also the `--skill <path>` CLI flag and pi packages.

  Directories are scanned recursively for `SKILL.md`, honoring ignore
  files. `--no-skills` turns discovery off; agentd does not pass it.
- **How the description is surfaced** (`src/core/system-prompt.ts`,
  `formatSkillsForPrompt`): a `<skills>` section with an
  `<available_skills>` block listing each skill's name, description and
  `SKILL.md` location, telling the model to read the file with the
  `read` tool. This applies with a custom system prompt too. It needs the
  `read` or `bash` tool, which pi keeps by default (the platform's
  `defaultTools` only adds tools). A skill with
  `disable-model-invocation` is not listed. `/skill:<name>` loads one
  explicitly.
- **Sibling files.** Yes: "Resolve relative paths against the skill's
  directory (parent of SKILL.md)". The docs show `scripts/`,
  `references/` and `assets/` alongside `SKILL.md`.

### Verification against the real code

- **opencode.** I ran the pinned `opencode v2.5.1` binary (`opencode
  serve`) with a config whose `skills` array named the materialized tree,
  once via `OPENCODE_CONFIG` and once via the XDG config file.
  `GET /api/skill` listed `platform-ci`, `platform-sprint-board`,
  `platform-triggers` and `platform-workflows` with their generated
  descriptions. The log showed `skill source loaded …
  skills=["platform-ci","platform-sprint-board","platform-triggers","platform-workflows"]`.
  Skills load asynchronously after server start: the first listing can
  come back before the skill plugin has booted.
- **pi.** I ran `loadSkills` and `formatSkillsForPrompt` from the `v1.10.0`
  source under Node, with the tree as a skill path: all four skills
  loaded with no diagnostics, and the prompt block listed them with their
  `SKILL.md` locations.
