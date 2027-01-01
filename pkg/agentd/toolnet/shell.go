// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package toolnet

import (
	"path"
	"strings"
)

// Shell-command parsing is BEST-EFFORT by design (documented in
// docs/operator/tool-network-audit.md). It reads the literal command
// text a shell tool was asked to run and recognizes the common network
// clients. It cannot see:
//
//   - hosts held in variables or command substitutions ("curl $URL",
//     "curl $(cat host)") — the call is still recorded, with an empty
//     host;
//   - network access inside scripts, binaries or package managers the
//     command starts ("./fetch.sh", "pip install", "npm ci", "gh", "aws");
//   - aliases, shell functions, or hosts built by string concatenation
//     or encoding (base64, printf).
//
// The DNS-level view of those calls is the sibling workspace DNS audit
// (tsk-olive-teapot-generates); this audit correlates a finding to a
// session when the command names the host.

// maxShellDepth bounds "bash -c", "eval" and "$(...)" recursion.
const maxShellDepth = 4

// maxCommandBytes bounds the parse cost of one command.
const maxCommandBytes = 64 << 10

// networkClients are the command names (argv[0] basename) whose job is
// to open a network connection.
var networkClients = map[string]bool{
	"curl": true, "wget": true, "wget2": true, "http": true, "https": true, "xh": true, "xhs": true,
	"aria2c": true, "axel": true, "lynx": true, "links": true, "elinks": true, "w3m": true,
	"nc": true, "ncat": true, "netcat": true, "socat": true, "telnet": true,
	"ssh": true, "scp": true, "sftp": true, "rsync": true, "mosh": true,
	"ftp": true, "lftp": true, "tftp": true,
	"dig": true, "drill": true, "nslookup": true, "host": true, "kdig": true,
	"ping": true, "ping6": true, "traceroute": true, "traceroute6": true, "tracepath": true,
	"mtr": true, "fping": true, "nmap": true, "masscan": true, "openssl": true, "git": true,
	"websocat": true, "grpcurl": true,
}

// interpreters run inline code; only absolute URLs in their arguments
// are recognized (requests.get("https://…"), fetch("https://…")).
var interpreters = map[string]bool{
	"python": true, "python2": true, "python3": true, "node": true, "nodejs": true,
	"deno": true, "bun": true, "ruby": true, "perl": true, "php": true, "pwsh": true,
	"powershell": true, "lua": true, "Rscript": true, "java": true, "jshell": true,
}

// wrappers precede the real command; flagsWithArg lists their flags
// that consume the next word.
var wrappers = map[string]map[string]bool{
	"sudo":        {"-u": true, "-g": true, "-C": true, "-h": true, "-p": true, "-U": true, "-r": true, "-t": true, "-D": true},
	"doas":        {"-u": true, "-C": true},
	"env":         {"-u": true, "-C": true, "-S": true, "--unset": true, "--chdir": true},
	"command":     {},
	"builtin":     {},
	"exec":        {"-a": true},
	"nohup":       {},
	"time":        {"-f": true, "-o": true},
	"nice":        {"-n": true},
	"ionice":      {"-c": true, "-n": true, "-p": true},
	"timeout":     {"-s": true, "-k": true, "--signal": true, "--kill-after": true},
	"stdbuf":      {"-i": true, "-o": true, "-e": true},
	"xargs":       {"-I": true, "-n": true, "-P": true, "-L": true, "-d": true, "-E": true, "-s": true, "-a": true},
	"watch":       {"-n": true, "-d": true},
	"proxychains": {"-f": true}, "proxychains4": {"-f": true}, "torsocks": {}, "tsocks": {},
	"unbuffer": {}, "setsid": {}, "chronic": {}, "caffeinate": {}, "strace": {"-o": true, "-e": true, "-p": true},
	"ltrace": {"-o": true, "-e": true}, "flock": {"-w": true}, "retry": {"-t": true, "-d": true},
	"then": {}, "do": {}, "else": {}, "!": {}, "if": {}, "elif": {}, "while": {}, "until": {},
}

// positionalAfterWrapper: wrappers whose first positional is not the
// command (timeout DURATION cmd, flock LOCKFILE cmd, watch is handled
// as a normal wrapper).
var positionalAfterWrapper = map[string]int{"timeout": 1, "flock": 1}

// ShellDestinations reports whether a shell command runs a recognized
// network client (or an interpreter with a URL in its arguments), and
// the destinations it names. Hosts that cannot be read literally are
// omitted; network=true with no destinations means "a network client
// ran, the host is not in the command text".
func ShellDestinations(command string) (network bool, dests []Destination) {
	if len(command) > maxCommandBytes {
		command = command[:maxCommandBytes]
	}
	p := shellParse{}
	p.command(command, 0)
	return p.network, dedupeDests(p.dests)
}

type shellParse struct {
	network bool
	dests   []Destination
}

func (p *shellParse) add(ds ...Destination) {
	for _, d := range ds {
		if len(p.dests) < maxDestsPerCall {
			p.dests = append(p.dests, d)
		}
	}
}

func (p *shellParse) command(cmd string, depth int) {
	if depth > maxShellDepth {
		return
	}
	segs, subs := splitShell(cmd)
	for _, s := range subs {
		p.command(s, depth+1)
	}
	for _, words := range segs {
		p.simple(words, depth)
	}
}

// simple handles one simple command (no pipes or separators).
func (p *shellParse) simple(words []string, depth int) {
	words = stripRedirects(words)
	// Leading VAR=value assignments ("HTTPS_PROXY=… curl …").
	for len(words) > 0 && isAssignment(words[0]) {
		words = words[1:]
	}
	for len(words) > 0 {
		flags, ok := wrappers[path.Base(words[0])]
		if !ok {
			break
		}
		words = skipWrapper(words, flags)
	}
	if len(words) == 0 {
		return
	}
	name := path.Base(words[0])
	args := words[1:]
	switch {
	case name == "bash" || name == "sh" || name == "zsh" || name == "dash" || name == "ksh" || name == "ash" || name == "busybox" && len(args) > 0 && isShellName(args[0]):
		if name == "busybox" {
			args = args[1:]
		}
		for i, a := range args {
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c") && i+1 < len(args) {
				p.command(args[i+1], depth+1)
				return
			}
		}
	case name == "eval":
		p.command(strings.Join(args, " "), depth+1)
	case name == "busybox" && len(args) > 0:
		p.simple(args, depth)
	case networkClients[name]:
		if net, ds := clientDests(name, args); net {
			p.network = true
			p.add(ds...)
		}
	case interpreters[name] || strings.HasPrefix(name, "python3.") || strings.HasPrefix(name, "node"):
		var ds []Destination
		for _, a := range args {
			ds = append(ds, destsInText(a)...)
		}
		if len(ds) > 0 {
			p.network = true
			p.add(ds...)
		}
	}
}

func isShellName(s string) bool {
	switch s {
	case "sh", "ash", "bash":
		return true
	}
	return false
}

// skipWrapper drops one wrapper word plus its flags (and their
// arguments), assignments (env) and leading positionals (timeout's
// duration), returning the wrapped command's words.
func skipWrapper(words []string, flags map[string]bool) []string {
	name := path.Base(words[0])
	words = words[1:]
	skipPositional := positionalAfterWrapper[name]
	for len(words) > 0 {
		w := words[0]
		switch {
		case w == "--":
			return words[1:]
		case name == "env" && isAssignment(w):
			words = words[1:]
		case strings.HasPrefix(w, "-") && w != "-":
			words = words[1:]
			if flags[w] && len(words) > 0 {
				words = words[1:]
			}
		case skipPositional > 0:
			skipPositional--
			words = words[1:]
		default:
			return words
		}
	}
	return words
}

func isAssignment(w string) bool {
	eq := strings.IndexByte(w, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range w[:eq] {
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// stripRedirects drops redirection operators and their targets
// (">out", "2>&1", "> file", "<<EOF").
func stripRedirects(words []string) []string {
	out := words[:0:0]
	for i := 0; i < len(words); i++ {
		w := words[i]
		j := 0
		for j < len(w) && w[j] >= '0' && w[j] <= '9' {
			j++
		}
		if j < len(w) && (w[j] == '>' || w[j] == '<') || strings.HasPrefix(w, "&>") {
			op := strings.TrimLeft(w[j:], "<>&|")
			if op == "" && !strings.HasSuffix(w, "&") {
				i++ // the target is the next word
			}
			continue
		}
		out = append(out, w)
	}
	return out
}

// splitShell tokenizes a command line into simple commands (split on
// | || & && ; newline and parentheses outside quotes) and returns the
// bodies of $(...) and `...` substitutions separately for recursion.
// Quotes are removed from words; backslash escapes are honored.
func splitShell(s string) (segs [][]string, subs []string) {
	var (
		words []string
		cur   strings.Builder
		inTok bool
	)
	flushWord := func() {
		if inTok {
			words = append(words, cur.String())
			cur.Reset()
			inTok = false
		}
	}
	flushSeg := func() {
		flushWord()
		if len(words) > 0 {
			segs = append(segs, words)
			words = nil
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && i+1 < len(rs):
			if rs[i+1] != '\n' {
				cur.WriteRune(rs[i+1])
				inTok = true
			}
			i++
		case c == '\'':
			inTok = true
			end := indexRune(rs, i+1, '\'')
			cur.WriteString(string(rs[i+1 : end]))
			i = end
		case c == '"':
			inTok = true
			j := i + 1
			for ; j < len(rs) && rs[j] != '"'; j++ {
				switch {
				case rs[j] == '\\' && j+1 < len(rs):
					j++
					cur.WriteRune(rs[j])
				case rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(':
					end := matchParen(rs, j+1)
					subs = append(subs, string(rs[j+2:end]))
					cur.WriteRune('$') // a dynamic value: the word is not a literal host
					j = end
				case rs[j] == '`':
					end := indexRune(rs, j+1, '`')
					subs = append(subs, string(rs[j+1:end]))
					cur.WriteRune('$')
					j = end
				default:
					cur.WriteRune(rs[j])
				}
			}
			i = j
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			end := matchParen(rs, i+1)
			subs = append(subs, string(rs[i+2:end]))
			cur.WriteRune('$')
			inTok = true
			i = end
		case c == '`':
			end := indexRune(rs, i+1, '`')
			subs = append(subs, string(rs[i+1:end]))
			cur.WriteRune('$')
			inTok = true
			i = end
		case c == '#' && !inTok:
			// A comment runs to the end of the line.
			for i < len(rs) && rs[i] != '\n' {
				i++
			}
			flushSeg()
		case c == '&' && inTok && strings.HasSuffix(cur.String(), ">"):
			cur.WriteRune(c) // 2>&1
		case c == '|' || c == ';' || c == '&' || c == '\n' || c == '(' || c == ')' || c == '{' && !inTok || c == '}' && !inTok:
			flushSeg()
		case c == ' ' || c == '\t' || c == '\r':
			flushWord()
		default:
			cur.WriteRune(c)
			inTok = true
		}
	}
	flushSeg()
	return segs, subs
}

func indexRune(rs []rune, from int, r rune) int {
	for j := from; j < len(rs); j++ {
		if rs[j] == r {
			return j
		}
	}
	return len(rs)
}

// matchParen returns the index of the ')' closing the '(' at open (or
// len(rs) when unbalanced).
func matchParen(rs []rune, open int) int {
	depth := 0
	for j := open; j < len(rs); j++ {
		switch rs[j] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return len(rs)
}

func dedupeDests(ds []Destination) []Destination {
	if len(ds) < 2 {
		return ds
	}
	seen := make(map[Destination]bool, len(ds))
	out := ds[:0]
	for _, d := range ds {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}
