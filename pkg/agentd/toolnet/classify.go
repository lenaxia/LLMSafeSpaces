// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package toolnet is the agent tool-call network audit (tsk-leisure-
// cyclone-sings): it decides whether one finished agent tool call was
// network-capable, extracts ONLY the destination host (and port) from
// its arguments, and emits one structured, rate-limited, non-blocking
// audit line per destination for the log pipeline (Vector → Loki,
// {app="agentd", stream="tool-net"}).
//
// Redaction is structural: the Event type has no field that could
// carry a URL path or query string, a request or response body, a
// header, or prompt/message text. The parsers return Destination
// values (validated host + port) and nothing else.
//
// See docs/operator/tool-network-audit.md.
package toolnet

import (
	"encoding/json"
	"strconv"
	"strings"
)

// maxDestsPerCall bounds the destinations one call can report.
const maxDestsPerCall = 16

// maxInputBytes bounds the argument JSON the classifier decodes.
const maxInputBytes = 256 << 10

// Kind says why a call was classified network-capable.
type Kind string

const (
	KindShell Kind = "shell" // a shell command running a network client
	KindFetch Kind = "fetch" // a fetch / search / browser-navigation tool
	KindURL   Kind = "url"   // any other tool (MCP included) given a URL or host argument
)

// Classification is the audit's whole view of one tool call.
type Classification struct {
	Network bool
	Kind    Kind
	Dests   []Destination
}

// shellTools are the harness shell tools (opencode "bash", pi "bash",
// and the common MCP / plugin spellings).
var shellTools = set("bash", "shell", "sh", "zsh", "exec", "terminal", "command", "run", "run_command",
	"run_shell_command", "execute_command", "shell_exec", "exec_command", "run_terminal_cmd", "cmd")

// fetchWords mark tools whose purpose is to reach the network. A tool
// whose name contains one of them is recorded even when no host can be
// read from its arguments (websearch: the destination is the search
// provider; the query is never logged).
var fetchWords = []string{"fetch", "websearch", "web_search", "search_web", "download", "http_request",
	"http_get", "http_post", "curl", "wget", "navigate", "open_url", "goto", "crawl", "scrape",
	"webpage", "visit", "request_url"}

// urlKeys are argument names (lower-cased, '_' and '-' removed) whose
// string values are parsed as URLs; hostKeys hold bare host names.
var (
	urlKeys = set("url", "urls", "uri", "uris", "href", "link", "links", "endpoint", "baseurl", "targeturl",
		"website", "site", "page", "pageurl", "webhook", "webhookurl", "location", "address", "target",
		"src", "remote", "remoteurl", "repourl", "repository", "feed", "feedurl", "imageurl", "apiurl",
		"server", "serverurl", "proxy", "upstream", "origin", "domain", "domains")
	hostKeys = set("host", "hostname", "hosts", "domain", "domains", "server", "ip", "address", "target")
	portKeys = set("port")
)

// maxWalkDepth / maxWalkStrings bound the argument walk.
const (
	maxWalkDepth   = 4
	maxWalkStrings = 128
)

// Classify inspects one tool call: its name and its raw JSON
// arguments (the ABI ToolPart input). It is pure and never fails: an
// unparseable input just yields fewer destinations.
func Classify(tool string, input []byte) Classification {
	name := strings.ToLower(strings.TrimSpace(tool))
	if len(input) > maxInputBytes {
		input = nil
	}
	var args any
	if len(input) > 0 {
		_ = json.Unmarshal(input, &args)
	}
	if m, ok := args.(map[string]any); ok && isShellTool(name) {
		cmd := firstString(m, "command", "cmd", "script", "commandline", "command_line")
		if cmd == "" {
			if argv, ok := m["argv"].([]any); ok {
				parts := make([]string, 0, len(argv))
				for _, a := range argv {
					if s, ok := a.(string); ok {
						parts = append(parts, shellQuote(s))
					}
				}
				cmd = strings.Join(parts, " ")
			}
		}
		if cmd != "" {
			if cls := shellClass(cmd); cls.Network {
				return cls
			}
		}
		// No network client in the command, or no command at all (a
		// suffix match like "<server>_run" may be anything): fall
		// through to the generic argument walk, so a host/endpoint
		// argument is still audited. The walk reads only URL- and
		// host-named keys, never the command text.
	}
	w := argWalk{}
	w.walk(args, "", 0)
	dests := dedupeDests(w.dests)
	if len(dests) > maxDestsPerCall {
		dests = dests[:maxDestsPerCall]
	}
	switch {
	case isFetchTool(name):
		return Classification{Network: true, Kind: KindFetch, Dests: dests}
	case len(dests) > 0:
		return Classification{Network: true, Kind: KindURL, Dests: dests}
	}
	return Classification{}
}

// isShellTool matches a harness shell tool by its whole name or by any
// "_"-separated suffix, which covers every MCP naming form: opencode's
// "<server>_<tool>" (server names may themselves contain '_'), and
// "<server>__<tool>" / "mcp__<server>__<tool>".
func isShellTool(name string) bool {
	if shellTools[name] {
		return true
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '_' && shellTools[name[i+1:]] {
			return true
		}
	}
	return false
}

func shellClass(cmd string) Classification {
	network, dests := ShellDestinations(cmd)
	if !network {
		return Classification{}
	}
	return Classification{Network: true, Kind: KindShell, Dests: dests}
}

func isFetchTool(name string) bool {
	if name == "webfetch" || name == "web_fetch" || name == "fetch" {
		return true
	}
	for _, w := range fetchWords {
		if strings.Contains(name, w) {
			return true
		}
	}
	return false
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// shellQuote single-quotes an argv element so the splitter keeps it
// one word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

type argWalk struct {
	dests   []Destination
	strings int
}

func normKey(k string) string {
	k = strings.ToLower(k)
	k = strings.ReplaceAll(k, "_", "")
	return strings.ReplaceAll(k, "-", "")
}

// walk visits the argument tree. Only values under URL/host keys are
// read, so free text (prompts, queries, bodies) is never scanned.
func (w *argWalk) walk(v any, key string, depth int) {
	if depth > maxWalkDepth || w.strings >= maxWalkStrings || len(w.dests) >= maxDestsPerCall {
		return
	}
	switch t := v.(type) {
	case map[string]any:
		port := 0
		for k, pv := range t {
			if portKeys[normKey(k)] {
				switch p := pv.(type) {
				case float64:
					port = parsePort(jsonInt(p))
				case string:
					port = parsePort(p)
				}
			}
		}
		before := len(w.dests)
		for k, child := range t {
			w.walk(child, normKey(k), depth+1)
		}
		if port != 0 {
			for i := before; i < len(w.dests); i++ {
				if w.dests[i].Port == 0 {
					w.dests[i].Port = port
				}
			}
		}
	case []any:
		for _, child := range t {
			w.walk(child, key, depth+1)
		}
	case string:
		w.strings++
		if urlKeys[key] {
			if d, ok := destFromHostish(t); ok {
				w.dests = append(w.dests, d)
				return
			}
		}
		if hostKeys[key] {
			if d, ok := destFromHostPort(t); ok {
				w.dests = append(w.dests, d)
			}
		}
	}
}

func jsonInt(f float64) string {
	if f != float64(int(f)) {
		return ""
	}
	return strconv.Itoa(int(f))
}
