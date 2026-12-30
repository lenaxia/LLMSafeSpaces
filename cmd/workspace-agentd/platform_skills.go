// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// platform_skills.go — the platform docs' topic folders as agent skills
// (tsk-feral-canal-covers, the docs-index follow-up).
//
// Both pinned harnesses implement the Agent Skills format (a directory
// holding SKILL.md with name/description frontmatter, sibling files
// alongside) and list each skill's description in the system prompt,
// loading the body on demand — the evidence is in
// docs/architecture/agent-skills.md. A skill makes a docs topic discoverable
// without the agent knowing /sandbox-runtime/docs/.
//
// No second copy: the skills are DERIVED from the same embedded docs
// tree (platformDocsFS) by platformSkillTree, a pure function of the
// bytes this binary was built with. Each topic folder <topic>/ becomes
// platform-<topic>/ holding SKILL.md (generated frontmatter + the
// topic README.md verbatim) and the topic's files, byte-identical.
// init-fs materializes the tree to $runtimeDir/skills/ beside the docs,
// the same way and with the same failure posture; both harness config
// writers point their skill path list at it (opencode: the top-level
// `skills` array; pi: settings.json `skills`).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// platformSkillsPodDir is where init-fs materializes the skills; the
	// path both harness config writers list as a skill source.
	platformSkillsPodDir = "/sandbox-runtime/skills"
	// platformSkillPrefix names every generated skill (platform-<topic>)
	// and marks the skills-root entries this tree owns: a platform-*
	// directory no longer generated is removed on the next boot.
	platformSkillPrefix = "platform-"
	// platformSkillManifest is the skill entry point both harnesses scan for.
	platformSkillManifest = "SKILL.md"
	// platformSkillDescriptionMax is the Agent Skills description limit
	// (pi warns past it; opencode has none).
	platformSkillDescriptionMax = 1024
)

// platformSkillName is the Agent Skills name rule pi validates: lowercase
// letters, digits and single inner hyphens, at most 64 characters.
var platformSkillName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// platformSkillTree derives the skills tree from the embedded docs tree:
// skill directory name → file name → bytes. Every topic folder becomes
// one skill; the index (the tree root) is not a skill.
func platformSkillTree() (map[string]map[string][]byte, error) {
	docs, err := embeddedPlatformDocs()
	if err != nil {
		return nil, err
	}
	out := map[string]map[string][]byte{}
	var errs []error
	for _, topic := range sortedKeys(docs) {
		if topic == "" || strings.Contains(topic, "/") {
			continue // the index, and any nested folder (rides its topic's walk below)
		}
		name := platformSkillPrefix + topic
		files := map[string][]byte{}
		for rel, b := range docs {
			if rel == topic || strings.HasPrefix(rel, topic+"/") {
				sub := strings.TrimPrefix(strings.TrimPrefix(rel, topic), "/")
				for f, data := range b {
					files[pathJoinSlash(sub, f)] = data
				}
			}
		}
		manifest, err := platformSkillManifestFor(name, files["README.md"])
		if err != nil {
			errs = append(errs, fmt.Errorf("platform-skills %s: %w", topic, err))
			continue
		}
		files[platformSkillManifest] = manifest
		out[name] = files
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

func pathJoinSlash(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// platformSkillManifestFor renders a topic's SKILL.md: frontmatter
// (name, description) followed by the topic README.md verbatim.
func platformSkillManifestFor(name string, readme []byte) ([]byte, error) {
	if len(name) > 64 || !platformSkillName.MatchString(name) {
		return nil, fmt.Errorf("skill name %q is not a valid Agent Skills name", name)
	}
	if len(readme) == 0 {
		return nil, errors.New("topic folder has no README.md")
	}
	desc, err := platformSkillDescription(readme)
	if err != nil {
		return nil, err
	}
	// A JSON string is a valid YAML double-quoted scalar: no escaping
	// rules of our own to get wrong.
	var q bytes.Buffer
	enc := json.NewEncoder(&q)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(desc); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	b.WriteString("name: " + name + "\n")
	b.WriteString("description: " + strings.TrimSpace(q.String()) + "\n")
	b.WriteString("---\n")
	b.Write(readme)
	return b.Bytes(), nil
}

// platformSkillDescription builds the description from a topic README's
// first lines: the H1 title, then the **Purpose.** and **When to read.**
// paragraphs (the layout the docs tree pins for every topic README),
// whitespace-collapsed and capped at the Agent Skills limit.
func platformSkillDescription(readme []byte) (string, error) {
	lines := strings.Split(strings.ReplaceAll(string(readme), "\r\n", "\n"), "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "# ") {
		return "", errors.New("README.md does not start with an H1 title")
	}
	title := strings.TrimSpace(strings.TrimPrefix(lines[0], "# "))
	purpose := readmeParagraph(lines, "**Purpose.**")
	when := readmeParagraph(lines, "**When to read.**")
	if purpose == "" || when == "" {
		return "", errors.New("README.md lacks a **Purpose.** or **When to read.** paragraph")
	}
	desc := fmt.Sprintf("Platform docs, %s: %s When to read: %s", title, purpose, when)
	if len(desc) > platformSkillDescriptionMax {
		cut := strings.LastIndex(desc[:platformSkillDescriptionMax-3], " ")
		if cut <= 0 {
			cut = platformSkillDescriptionMax - 3
		}
		desc = strings.TrimRight(desc[:cut], " ,;:") + "..."
	}
	return desc, nil
}

// readmeParagraph returns the paragraph that starts with marker (marker
// removed), joined onto one line; "" when absent.
func readmeParagraph(lines []string, marker string) string {
	for i, l := range lines {
		if !strings.HasPrefix(l, marker) {
			continue
		}
		parts := []string{strings.TrimPrefix(l, marker)}
		for _, next := range lines[i+1:] {
			if strings.TrimSpace(next) == "" {
				break
			}
			parts = append(parts, next)
		}
		return strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	}
	return ""
}

// ensurePlatformSkills materializes the derived skills tree into dstDir
// with the docs' mechanism (mirrorPlatformDocsDir: identical files
// untouched, stale ones rewritten atomically, dropped ones removed) and
// removes platform-* skill directories that are no longer generated, so
// a dropped topic stops being advertised. Directories that are not
// platform-* are never touched. Advisory content: the caller logs and
// never blocks boot on the error.
func ensurePlatformSkills(dstDir, buildVersion string) error {
	tree, err := platformSkillTree()
	if err != nil {
		return err
	}
	//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		return fmt.Errorf("platform-skills dir %s: %w", dstDir, err)
	}
	var errs []error
	for _, name := range sortedKeys(tree) {
		byDir := map[string]map[string][]byte{}
		for rel, data := range tree[name] {
			d, f := filepath.Split(filepath.FromSlash(rel))
			d = filepath.ToSlash(filepath.Join(name, d))
			if byDir[d] == nil {
				byDir[d] = map[string][]byte{}
			}
			byDir[d][f] = data
		}
		for _, d := range sortedKeys(byDir) {
			if err := mirrorPlatformDocsDir(dstDir, d, byDir[d], buildVersion); err != nil {
				errs = append(errs, err)
			}
		}
	}
	existing, err := os.ReadDir(dstDir)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("platform-skills dir read %s: %w", dstDir, err))...)
	}
	for _, e := range existing {
		if !strings.HasPrefix(e.Name(), platformSkillPrefix) {
			continue
		}
		if _, ok := tree[e.Name()]; ok {
			continue
		}
		//nolint:gosec // G703: paths are the init-fs runtime dir joined with names from the embedded tree (package constants), never user input
		if err := os.RemoveAll(filepath.Join(dstDir, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("platform-skills remove stale %s: %w", e.Name(), err))
		}
	}
	return errors.Join(errs...)
}
