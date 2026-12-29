// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package covgate

import (
	"fmt"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"
)

// LaneCommand is one `go test` invocation lifted from a workflow job.
type LaneCommand struct {
	Step    string // the step name
	Command string // the original command, continuations joined
}

type laneWorkflow struct {
	Jobs map[string]struct {
		Steps []struct {
			Name             string            `json:"name"`
			Run              string            `json:"run"`
			If               string            `json:"if"`
			Env              map[string]string `json:"env"`
			WorkingDirectory string            `json:"working-directory"`
		} `json:"steps"`
	} `json:"jobs"`
}

var goTestRE = regexp.MustCompile(`(^|\s)go test(\s|$)`)

// LaneCommands returns every `go test` command in job's run steps, in
// order. The coverage lanes re-execute exactly these commands with
// coverage flags, so the measured set can never drift from the gating
// lane's. A go-test step with an `if:`, step `env:` or
// `working-directory:` is refused: re-running it outside its context
// would measure something else, so the shape must be supported
// explicitly first.
func LaneCommands(workflow []byte, job string) ([]LaneCommand, error) {
	var wf laneWorkflow
	if err := yaml.Unmarshal(workflow, &wf); err != nil {
		return nil, fmt.Errorf("parse workflow: %w", err)
	}
	j, ok := wf.Jobs[job]
	if !ok {
		return nil, fmt.Errorf("workflow has no job %q", job)
	}
	var out []LaneCommand
	for _, st := range j.Steps {
		if st.Run == "" {
			continue
		}
		joined := strings.ReplaceAll(st.Run, "\\\n", " ")
		for _, line := range strings.Split(joined, "\n") {
			line = strings.Join(strings.Fields(line), " ")
			if !goTestRE.MatchString(line) || strings.HasPrefix(line, "#") {
				continue
			}
			if st.If != "" || len(st.Env) > 0 || st.WorkingDirectory != "" {
				return nil, fmt.Errorf("step %q: a go test step with if:/env:/working-directory: is not supported by the coverage lane (pkg/covgate LaneCommands)", st.Name)
			}
			out = append(out, LaneCommand{Step: st.Name, Command: line})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("job %q has no go test commands", job)
	}
	return out, nil
}

var raceFlagRE = regexp.MustCompile(`(^|\s)-race(\s|$)`)

// CoverageCommand rewrites a lane command to emit profile: -race is
// dropped (it does not change which blocks run and roughly doubles the
// time), and atomic-mode -coverpkg=./... coverage is added so the
// profile has the same block set as the -short lane's.
func CoverageCommand(cmd, profile string) (string, error) {
	if strings.Contains(cmd, "-cover") {
		return "", fmt.Errorf("command already sets coverage flags: %s", cmd)
	}
	if strings.ContainsAny(cmd, ";&|") && !quotedOnly(cmd, ";&|") {
		return "", fmt.Errorf("compound shell command is not supported: %s", cmd)
	}
	c := raceFlagRE.ReplaceAllString(cmd, " ")
	for raceFlagRE.MatchString(c) {
		c = raceFlagRE.ReplaceAllString(c, " ")
	}
	loc := goTestRE.FindStringIndex(c)
	if loc == nil {
		return "", fmt.Errorf("not a go test command: %s", cmd)
	}
	end := loc[1]
	if strings.HasSuffix(c[:end], " ") {
		end--
	}
	flags := fmt.Sprintf(" -covermode=atomic -coverpkg=./... -coverprofile=%s", shellQuote(profile))
	return strings.Join(strings.Fields(c[:end]+flags+c[end:]), " "), nil
}

// quotedOnly reports whether every occurrence of the chars in s sits
// inside single quotes (a -run alternation like 'A|B' is fine).
func quotedOnly(s, chars string) bool {
	in := false
	for _, r := range s {
		switch {
		case r == '\'':
			in = !in
		case strings.ContainsRune(chars, r) && !in:
			return false
		}
	}
	return true
}

func shellQuote(s string) string {
	if regexp.MustCompile(`^[A-Za-z0-9_./=:-]+$`).MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
