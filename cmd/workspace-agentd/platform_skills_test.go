// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// platform_skills_test.go — pins for the docs-derived agent skills
// (tsk-feral-canal-covers):
//
//   - DRIFT PIN (skill == docs): every docs topic folder is exactly one
//     skill, and every skill file but SKILL.md is byte-identical to the
//     topic file in BOTH the embedded tree and the docs/automation/
//     source; SKILL.md's body is the topic README.md verbatim.
//   - FORMAT PINS: SKILL.md frontmatter parses as YAML with the Agent
//     Skills rules both pinned harnesses apply (name = directory name,
//     lowercase-hyphen, <= 64 chars; description present, <= 1024).
//   - MATERIALIZATION: ensurePlatformSkills mirrors the tree, is
//     idempotent, rewrites stale files, removes dropped platform-*
//     skills and never touches anything else in the skills dir.
//   - WIRING: the opencode pre-marshal hook lists the skills dir.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type skillFrontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// splitSkillManifest separates SKILL.md into its frontmatter and body.
func splitSkillManifest(t *testing.T, manifest []byte) (skillFrontmatter, []byte) {
	t.Helper()
	require.True(t, bytes.HasPrefix(manifest, []byte("---\n")), "SKILL.md must open with frontmatter")
	rest := manifest[len("---\n"):]
	end := bytes.Index(rest, []byte("\n---\n"))
	require.GreaterOrEqual(t, end, 0, "SKILL.md frontmatter must be closed")
	var fm skillFrontmatter
	require.NoError(t, yaml.Unmarshal(rest[:end], &fm))
	return fm, rest[end+len("\n---\n"):]
}

func TestPlatformSkills_DriftPin_SkillEqualsDocs(t *testing.T) {
	tree, err := platformSkillTree()
	require.NoError(t, err)
	docs := embeddedDocFiles(t)

	topics := topicFolders(t)
	require.NotEmpty(t, topics)
	var want []string
	for _, topic := range topics {
		want = append(want, platformSkillPrefix+topic)
	}
	assert.ElementsMatch(t, want, sortedKeys(tree), "every docs topic folder is exactly one skill")

	for _, topic := range topics {
		skill := tree[platformSkillPrefix+topic]
		var topicFiles []string
		for rel := range docs {
			if strings.HasPrefix(rel, topic+"/") {
				topicFiles = append(topicFiles, strings.TrimPrefix(rel, topic+"/"))
			}
		}
		var skillFiles []string
		for rel := range skill {
			if rel != platformSkillManifest {
				skillFiles = append(skillFiles, rel)
			}
		}
		assert.ElementsMatch(t, topicFiles, skillFiles, "skill %s carries exactly the topic's files", topic)
		for _, rel := range topicFiles {
			assert.Equal(t, docs[topic+"/"+rel], skill[rel], "%s/%s: embedded bytes verbatim", topic, rel)
			src, err := os.ReadFile(filepath.Join(docsSourceRoot, topic, filepath.FromSlash(rel)))
			require.NoError(t, err)
			assert.Equal(t, src, skill[rel], "%s/%s: equal to the docs/automation source", topic, rel)
		}
		_, body := splitSkillManifest(t, skill[platformSkillManifest])
		assert.Equal(t, docs[topic+"/README.md"], body, "%s SKILL.md body is the topic README verbatim", topic)
	}
}

func TestPlatformSkills_FrontmatterFollowsAgentSkillsRules(t *testing.T) {
	tree, err := platformSkillTree()
	require.NoError(t, err)
	for name, files := range tree {
		fm, _ := splitSkillManifest(t, files[platformSkillManifest])
		assert.Equal(t, name, fm.Name, "the name matches the skill directory (opencode's id, pi's portable rule)")
		assert.LessOrEqual(t, len(fm.Name), 64)
		assert.Regexp(t, `^[a-z0-9]+(-[a-z0-9]+)*$`, fm.Name)
		// Both harnesses drop a skill without a description from the
		// prompt listing; pi warns past 1024 characters.
		assert.NotEmpty(t, fm.Description, name)
		assert.LessOrEqual(t, len(fm.Description), platformSkillDescriptionMax, name)
		assert.True(t, strings.HasPrefix(fm.Description, "Platform docs, "), name)
		assert.Contains(t, fm.Description, "When to read: ", name)
		assert.NotContains(t, fm.Description, "**", "markdown emphasis markers are stripped")
		assert.NotContains(t, fm.Description, "\n")
	}
}

func TestPlatformSkillDescription(t *testing.T) {
	readme := []byte("# Topic — sub\n\n**Purpose.** What it is\nfor, wrapped.\n\n**When to read.** Before `x`.\n\nMore.\n")
	got, err := platformSkillDescription(readme)
	require.NoError(t, err)
	assert.Equal(t, "Platform docs, Topic — sub: What it is for, wrapped. When to read: Before `x`.", got)

	long := []byte("# T\n\n**Purpose.** " + strings.Repeat("word ", 400) + "\n\n**When to read.** Now.\n")
	got, err = platformSkillDescription(long)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(got), platformSkillDescriptionMax)
	assert.True(t, strings.HasSuffix(got, "word..."), got[len(got)-20:])

	for _, bad := range []string{
		"no title\n\n**Purpose.** a\n\n**When to read.** b\n",
		"# T\n\n**When to read.** b\n",
		"# T\n\n**Purpose.** a\n",
	} {
		_, err := platformSkillDescription([]byte(bad))
		assert.Error(t, err, bad)
	}
}

func TestPlatformSkillManifest_QuotesDescriptionSafely(t *testing.T) {
	readme := []byte("# A: \"b\" #c\n\n**Purpose.** x: y # z <tag> & 'q'\n\n**When to read.** - now\n")
	m, err := platformSkillManifestFor("platform-a", readme)
	require.NoError(t, err)
	fm, body := splitSkillManifest(t, m)
	assert.Equal(t, `Platform docs, A: "b" #c: x: y # z <tag> & 'q' When to read: - now`, fm.Description)
	assert.Equal(t, readme, body)

	_, err = platformSkillManifestFor("Bad_Name", readme)
	assert.Error(t, err)
	_, err = platformSkillManifestFor("platform-a", nil)
	assert.Error(t, err)
}

func assertPlatformSkillsMaterialized(t *testing.T, podSkills string) {
	t.Helper()
	tree, err := platformSkillTree()
	require.NoError(t, err)
	for name, files := range tree {
		for rel, want := range files {
			got, err := os.ReadFile(filepath.Join(podSkills, name, filepath.FromSlash(rel)))
			require.NoError(t, err, "%s/%s must materialize", name, rel)
			assert.Equal(t, want, got, "%s/%s", name, rel)
		}
	}
}

func TestEnsurePlatformSkills_MirrorsIdempotentAndPrunes(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "skills")
	require.NoError(t, ensurePlatformSkills(dst, "v-test"))
	assertPlatformSkillsMaterialized(t, dst)

	// Idempotent: an unchanged file is not rewritten.
	manifest := filepath.Join(dst, "platform-ci", platformSkillManifest)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	require.NoError(t, os.Chtimes(manifest, old, old))
	require.NoError(t, ensurePlatformSkills(dst, "v-test"))
	info, err := os.Stat(manifest)
	require.NoError(t, err)
	assert.True(t, info.ModTime().Equal(old), "an identical file keeps its mtime")

	// Stale bytes are replaced, stale files and dropped platform-*
	// skills removed; anything else in the dir is left alone.
	require.NoError(t, os.WriteFile(manifest, []byte("stale"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "platform-ci", "dropped.md"), []byte("x"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dst, "platform-gone"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "platform-gone", platformSkillManifest), []byte("x"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dst, "user-skill"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "user-skill", platformSkillManifest), []byte("mine"), 0o644))

	require.NoError(t, ensurePlatformSkills(dst, "v-test"))
	assertPlatformSkillsMaterialized(t, dst)
	assert.NoFileExists(t, filepath.Join(dst, "platform-ci", "dropped.md"))
	assert.NoDirExists(t, filepath.Join(dst, "platform-gone"))
	got, err := os.ReadFile(filepath.Join(dst, "user-skill", platformSkillManifest))
	require.NoError(t, err)
	assert.Equal(t, "mine", string(got))
}

func TestInjectPlatformSkills(t *testing.T) {
	cfg := map[string]json.RawMessage{"skills": json.RawMessage(`["./mine"]`)}
	injectPlatformAgentConfig(mcpTestPassword)(cfg)
	injectPlatformAgentConfig(mcpTestPassword)(cfg) // a rebuild must not duplicate it
	var skills []string
	require.NoError(t, json.Unmarshal(cfg["skills"], &skills))
	assert.Equal(t, []string{"./mine", platformSkillsPodDir}, skills)

	empty := map[string]json.RawMessage{}
	injectPlatformSkills(empty)
	assert.JSONEq(t, `["/sandbox-runtime/skills"]`, string(empty["skills"]))

	foreign := map[string]json.RawMessage{"skills": json.RawMessage(`{"x":1}`)}
	injectPlatformSkills(foreign)
	assert.JSONEq(t, `{"x":1}`, string(foreign["skills"]), "a non-array value is left alone")
}
