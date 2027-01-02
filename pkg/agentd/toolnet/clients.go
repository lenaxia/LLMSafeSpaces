// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package toolnet

import (
	"strings"
)

// argSpec describes a client's option syntax well enough to tell
// option values from positional arguments.
type argSpec struct {
	// short holds the single-letter options that take a value.
	short string
	// long holds the long (or single-dash word) options that take a value.
	long map[string]bool
	// destShort / destLong mark the options whose value is a destination
	// (a proxy, a jump host, an explicit --url).
	destShort string
	destLong  map[string]bool
	// wordOpts: "-connect"-style options are whole words, never clusters.
	wordOpts bool
}

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

// walkArgs splits args into positionals and destination-option values.
// flagsSeen reports every option word (for -l / --listen checks).
func walkArgs(args []string, spec argSpec) (pos, destVals []string, flagsSeen map[string]bool) {
	flagsSeen = map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return append(pos, args[i+1:]...), destVals, flagsSeen
		case strings.HasPrefix(a, "--") || spec.wordOpts && strings.HasPrefix(a, "-") && len(a) > 1:
			name, val, hasVal := strings.Cut(a, "=")
			flagsSeen[name] = true
			if !hasVal && spec.long[name] && i+1 < len(args) {
				i++
				val, hasVal = args[i], true
			}
			if hasVal && spec.destLong[name] {
				destVals = append(destVals, val)
			}
		case strings.HasPrefix(a, "-") && len(a) > 1:
			for j := 1; j < len(a); j++ {
				c := a[j]
				flagsSeen["-"+string(c)] = true
				if strings.IndexByte(spec.short, c) < 0 {
					continue
				}
				val := a[j+1:]
				if val == "" && i+1 < len(args) {
					i++
					val = args[i]
				}
				if strings.IndexByte(spec.destShort, c) >= 0 && val != "" {
					destVals = append(destVals, val)
				}
				break
			}
		default:
			pos = append(pos, a)
		}
	}
	return pos, destVals, flagsSeen
}

var (
	curlSpec = argSpec{
		short:     "AbcCdDeEFHKmoPQrTuUwXxyYzt",
		destShort: "x",
		long: set("--data", "--data-raw", "--data-binary", "--data-urlencode", "--data-ascii", "--json",
			"--header", "--proxy-header", "--request", "--output", "--output-dir", "--user", "--user-agent",
			"--referer", "--cookie", "--cookie-jar", "--form", "--form-string", "--upload-file",
			"--write-out", "--max-time", "--connect-timeout", "--range", "--config", "--cacert", "--capath",
			"--cert", "--key", "--cert-type", "--key-type", "--pass", "--retry", "--retry-delay",
			"--retry-max-time", "--proxy-user", "--speed-limit", "--speed-time", "--time-cond",
			"--limit-rate", "--interface", "--dns-servers", "--dns-interface", "--resolve", "--connect-to",
			"--max-redirs", "--continue-at", "--oauth2-bearer", "--unix-socket", "--abstract-unix-socket",
			"--quote", "--ftp-port", "--local-port", "--max-filesize", "--pinnedpubkey", "--trace",
			"--trace-ascii", "--stderr", "--dump-header", "--variable", "--url", "--proxy", "--preproxy",
			"--socks4", "--socks4a", "--socks5", "--socks5-hostname", "--doh-url", "--aws-sigv4",
			"--ciphers", "--tls-max", "--tlsuser", "--tlspassword", "--telnet-option", "--mail-from",
			"--mail-rcpt", "--mail-auth", "--noproxy", "--netrc-file", "--proto", "--proto-redir",
			"--expect100-timeout", "--happy-eyeballs-timeout-ms", "--keepalive-time", "--parallel-max",
			"--rate", "--etag-save", "--etag-compare", "--hsts", "--alt-svc", "--login-options",
			"--sasl-authzid", "--service-name", "--crlfile", "--engine", "--random-file", "--egd-file"),
		destLong: set("--url", "--proxy", "--preproxy", "--socks4", "--socks4a", "--socks5",
			"--socks5-hostname", "--doh-url"),
	}
	wgetSpec = argSpec{
		short: "OoaPUetTwiBQlADRXIYF",
		long: set("--output-document", "--output-file", "--append-output", "--directory-prefix",
			"--user-agent", "--header", "--post-data", "--post-file", "--body-data", "--body-file",
			"--method", "--execute", "--tries", "--timeout", "--dns-timeout", "--connect-timeout",
			"--read-timeout", "--wait", "--waitretry", "--input-file", "--base", "--quota", "--level",
			"--accept", "--reject", "--domains", "--exclude-domains", "--include-directories",
			"--exclude-directories", "--user", "--password", "--http-user", "--http-password",
			"--ftp-user", "--ftp-password", "--load-cookies", "--save-cookies", "--ca-certificate",
			"--ca-directory", "--certificate", "--private-key", "--limit-rate", "--bind-address",
			"--referer", "--proxy-user", "--proxy-password", "--config", "--rejected-log", "--restrict-file-names"),
	}
	httpieSpec = argSpec{short: "aApoAv", long: set("--auth", "--auth-type", "--output", "--print",
		"--session", "--session-read-only", "--verify", "--cert", "--cert-key", "--proxy", "--timeout",
		"--max-redirects", "--pretty", "--style", "--format-options", "--response-charset", "--response-mime",
		"--boundary", "--raw", "--ssl", "--ciphers", "--default-scheme", "--unix-socket"),
		destLong: set("--proxy")}
	ncSpec = argSpec{short: "pswiqecxXOITVMWb", destShort: "x",
		long: set("--proxy", "--proxy-type", "--proxy-auth", "--output", "--hex-dump", "--sh-exec",
			"--exec", "--lua-exec", "--source", "--source-port", "--wait", "--idle-timeout", "--max-conns",
			"--allow", "--allowfile", "--deny", "--denyfile", "--append-output", "--delay", "--ssl-cert",
			"--ssl-key", "--ssl-trustfile", "--ssl-ciphers", "--ssl-servername", "--ssl-alpn"),
		destLong: set("--proxy")}
	telnetSpec = argSpec{short: "lebnX"}
	sshSpec    = argSpec{short: "bcDEeFIiJLlmOopQRSWwB", destShort: "J"}
	scpSpec    = argSpec{short: "cFiJlLoPSX", destShort: "J"}
	rsyncSpec  = argSpec{short: "eBfTM", long: set("--rsh", "--rsync-path", "--exclude", "--include",
		"--exclude-from", "--include-from", "--files-from", "--filter", "--password-file", "--port",
		"--log-file", "--backup-dir", "--suffix", "--temp-dir", "--compare-dest", "--copy-dest",
		"--link-dest", "--chmod", "--chown", "--timeout", "--contimeout", "--bwlimit", "--address",
		"--sockopts", "--out-format", "--partial-dir", "--max-size", "--min-size")}
	digSpec  = argSpec{short: "bcfkpqtxy"}
	hostSpec = argSpec{short: "tcWNRm"}
	pingSpec = argSpec{short: "cistWwIpQlMmfqNzgAaBPFL"}
	nmapSpec = argSpec{wordOpts: true, long: set("-p", "-oN", "-oX", "-oG", "-oA", "-oS", "-iL", "-iR",
		"-e", "-S", "-D", "-g", "--script", "--script-args", "--exclude", "--excludefile", "--top-ports",
		"--max-retries", "--host-timeout", "--source-port", "--data-length", "--ttl", "--min-rate",
		"--max-rate", "-sI", "-b", "--rate", "--ports", "--adapter-ip", "--adapter-mac", "--router-mac",
		"--output-filename", "--output-format", "-oL", "-oJ", "-oB", "--resume", "--seed", "--dns-servers")}
	opensslSpec = argSpec{wordOpts: true, long: set("-connect", "-proxy", "-servername", "-host", "-port",
		"-cert", "-key", "-CAfile", "-CApath", "-cipher", "-ciphersuites", "-starttls", "-alpn", "-sess_out",
		"-sess_in", "-keylogfile", "-msgfile", "-verify", "-name", "-xmpphost", "-time", "-www"),
		destLong: set("-connect", "-proxy")}
	grpcurlSpec = argSpec{wordOpts: true, long: set("-d", "-H", "-proto", "-import-path", "-protoset",
		"-rpc-header", "-reflect-header", "-authority", "-cacert", "-cert", "-key", "-servername",
		"-max-time", "-connect-timeout", "-format", "-user-agent", "-keepalive-time", "-max-msg-sz",
		"-protoset-out", "-proto-out-dir", "-unix")}
	gitGlobal = argSpec{short: "Cc", long: set("--git-dir", "--work-tree", "--namespace", "--exec-path",
		"--config-env", "--super-prefix")}
	gitSub = argSpec{short: "obju", long: set("--origin", "--branch", "--depth", "--reference",
		"--separate-git-dir", "--template", "--upload-pack", "--receive-pack", "--exec", "--config",
		"--shallow-since", "--shallow-exclude", "--filter", "--jobs", "--recurse-submodules",
		"--server-option", "--push-option", "--refmap", "--negotiation-tip", "--deepen"),
		destLong: set("--remote")}
)

var httpMethods = set("GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "CONNECT", "TRACE")

var dnsTypes = set("A", "AAAA", "MX", "TXT", "NS", "SOA", "CNAME", "PTR", "SRV", "ANY", "CAA", "DS",
	"DNSKEY", "HTTPS", "SVCB", "NAPTR", "AXFR", "IXFR", "TLSA", "SPF", "RRSIG", "NSEC", "NSEC3",
	"IN", "CH", "HS")

// clientParser extracts the destinations one client family's arguments
// name. network is false for invocations that do not touch the network
// (git commit, openssl rand).
type clientParser func(name string, args []string) (network bool, dests []Destination)

var clientParsers = map[string]clientParser{}

func init() {
	for names, fn := range map[string]clientParser{
		"curl":              parseCurl,
		"wget wget2":        parseWget,
		"http https xh xhs": parseHTTPie,
		"aria2c axel lynx links elinks w3m websocat lftp": parseURLArgs,
		"nc ncat netcat":  parseNetcat,
		"telnet ftp tftp": parseTelnet,
		"socat":           parseSocat,
		"ssh mosh":        parseSSH,
		"scp sftp":        parseSCP,
		"rsync":           parseRsync,
		"dig drill kdig":  parseDig,
		"nslookup":        parseNslookup,
		"host":            parseHost,
		"ping ping6 fping traceroute traceroute6 tracepath mtr": parsePing,
		"nmap masscan": parseNmap,
		"openssl":      parseOpenSSL,
		"grpcurl":      parseGrpcurl,
		"git":          parseGit,
	} {
		for _, n := range strings.Fields(names) {
			clientParsers[n] = fn
		}
	}
}

// clientDests dispatches to the client family's parser.
func clientDests(name string, args []string) (bool, []Destination) {
	if fn, ok := clientParsers[name]; ok {
		return fn(name, args)
	}
	return true, nil
}

func hostishAll(vals []string) []Destination {
	var out []Destination
	for _, v := range vals {
		if d, ok := destFromHostish(v); ok {
			out = append(out, d)
		}
	}
	return out
}

func bareAll(vals []string) []Destination {
	var out []Destination
	for _, v := range vals {
		if d, ok := destFromHostPort(v); ok {
			out = append(out, d)
		}
	}
	return out
}

func parseCurl(_ string, args []string) (bool, []Destination) {
	pos, dv, _ := walkArgs(args, curlSpec)
	return true, append(hostishAll(pos), hostishAll(dv)...)
}

func parseWget(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, wgetSpec)
	return true, hostishAll(pos)
}

func parseHTTPie(name string, args []string) (bool, []Destination) {
	pos, dv, _ := walkArgs(args, httpieSpec)
	out := hostishAll(dv)
	for _, p := range pos {
		if httpMethods[strings.ToUpper(p)] {
			continue
		}
		if strings.HasPrefix(p, ":") { // httpie's localhost shorthand
			p = "localhost" + p
		}
		if d, ok := destFromHostish(p); ok {
			if d.Port == 0 && !schemeRE.MatchString(p) {
				d.Port = 80
				if name == "https" || name == "xhs" {
					d.Port = 443
				}
			}
			out = append(out, d)
		}
		break // the first non-method positional is the URL
	}
	return true, out
}

func parseURLArgs(_ string, args []string) (bool, []Destination) {
	var pos []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
		}
	}
	return true, hostishAll(pos)
}

// hostThenPort reads "host [port]" positionals.
func hostThenPort(pos []string) []Destination {
	if len(pos) == 0 {
		return nil
	}
	d, ok := destFromHostPort(pos[0])
	if !ok {
		return nil
	}
	if len(pos) > 1 && d.Port == 0 {
		d.Port = parsePort(pos[1])
	}
	return []Destination{d}
}

func parseNetcat(_ string, args []string) (bool, []Destination) {
	pos, dv, flags := walkArgs(args, ncSpec)
	out := bareAll(dv)
	if flags["-l"] || flags["--listen"] {
		return true, out
	}
	return true, append(out, hostThenPort(pos)...)
}

func parseTelnet(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, telnetSpec)
	return true, hostThenPort(pos)
}

func parseSocat(_ string, args []string) (bool, []Destination) {
	var out []Destination
	for _, a := range args {
		if d, ok := socatDest(a); ok {
			out = append(out, d)
		}
	}
	return true, out
}

func jumpHosts(dv []string) []Destination {
	var out []Destination
	for _, j := range dv {
		out = append(out, bareAll(strings.Split(j, ","))...)
	}
	return out
}

func parseSSH(_ string, args []string) (bool, []Destination) {
	pos, dv, _ := walkArgs(args, sshSpec)
	out := jumpHosts(dv)
	if len(pos) > 0 {
		if d, ok := destFromURLOrBare(pos[0]); ok {
			if d.Port == 0 {
				d.Port = sshPort(args)
			}
			out = append(out, d)
		}
	}
	return true, out
}

func parseSCP(name string, args []string) (bool, []Destination) {
	pos, dv, _ := walkArgs(args, scpSpec)
	out := jumpHosts(dv)
	for i, p := range pos {
		if d, ok := scpLike(p); ok {
			out = append(out, d)
		} else if name == "sftp" && i == 0 {
			out = append(out, bareAll([]string{p})...)
		}
	}
	return true, out
}

func parseRsync(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, rsyncSpec)
	var out []Destination
	for _, p := range pos {
		if d, ok := scpLike(p); ok {
			out = append(out, d)
		}
	}
	return true, out
}

func parseDig(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, digSpec)
	var out []Destination
	for i := 0; i < len(args); i++ { // -q NAME / -x ADDR are names too
		if (args[i] == "-q" || args[i] == "-x") && i+1 < len(args) {
			out = append(out, bareAll(args[i+1:i+2])...)
		}
	}
	for _, p := range pos {
		switch {
		case strings.HasPrefix(p, "@"):
			out = append(out, bareAll([]string{strings.TrimPrefix(p, "@")})...)
		case strings.HasPrefix(p, "+"), dnsTypes[strings.ToUpper(p)]:
		default:
			out = append(out, bareAll([]string{p})...)
		}
	}
	return true, out
}

func parseNslookup(_ string, args []string) (bool, []Destination) {
	var pos []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
		}
	}
	return true, bareAll(pos)
}

func parseHost(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, hostSpec)
	return true, bareAll(pos)
}

func parsePing(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, pingSpec)
	return true, bareAll(pos)
}

func parseNmap(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, nmapSpec)
	return true, bareAll(pos)
}

func parseOpenSSL(_ string, args []string) (bool, []Destination) {
	if len(args) == 0 || (args[0] != "s_client" && args[0] != "s_time") {
		return false, nil
	}
	_, dv, _ := walkArgs(args[1:], opensslSpec)
	return true, bareAll(dv)
}

func parseGrpcurl(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, grpcurlSpec)
	for _, p := range pos {
		if d, ok := destFromHostPort(p); ok && d.Port != 0 {
			return true, []Destination{d}
		}
	}
	return true, nil
}

func parseGit(_ string, args []string) (bool, []Destination) {
	pos, _, _ := walkArgs(args, gitGlobal)
	if len(pos) == 0 {
		return false, nil
	}
	switch pos[0] {
	case "clone", "fetch", "pull", "push", "ls-remote", "submodule", "archive":
	case "remote":
		if len(pos) < 2 || (pos[1] != "update" && pos[1] != "show" && pos[1] != "prune") {
			return false, nil
		}
	default:
		return false, nil
	}
	subPos, dv, _ := walkArgs(pos[1:], gitSub)
	var out []Destination
	for _, p := range append(subPos, dv...) {
		if d, ok := scpLike(p); ok {
			out = append(out, d)
		}
	}
	return true, out
}

// destFromHostPort reads a bare "[user@]host[:port]" (or "[v6]:port",
// or a URL). Unlike destFromHostish it accepts single-label names
// ("nc db 5432") because the argument position already says "host";
// all-digit labels are still refused.
func destFromHostPort(s string) (Destination, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Destination{}, false
	}
	if schemeRE.MatchString(s) {
		return destFromURL(s)
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if strings.HasPrefix(s, "[") {
		return destFromHostish(s)
	}
	host, port := s, 0
	if strings.Count(s, ":") == 1 {
		h, p, _ := strings.Cut(s, ":")
		host, port = h, parsePort(p)
	}
	h := cleanHost(host)
	if h == "" || !hasLetterOrIP(h) {
		return Destination{}, false
	}
	return Destination{Host: h, Port: port}, true
}

func destFromURLOrBare(s string) (Destination, bool) {
	if schemeRE.MatchString(s) {
		return destFromURL(s)
	}
	return destFromHostPort(s)
}

// hasLetterOrIP refuses pure numbers ("60", "443") posing as hosts.
func hasLetterOrIP(h string) bool {
	if strings.Count(h, ".") == 3 || strings.Contains(h, ":") {
		return true // IPv4 / IPv6 literal (already validated by cleanHost)
	}
	for _, r := range h {
		if r >= 'a' && r <= 'z' {
			return true
		}
	}
	return false
}

// scpLike reads "[user@]host:path", "host::module" (rsync) or a URL.
// Local paths ("./a:b", "/x:y", "C:\dir") are not hosts.
func scpLike(s string) (Destination, bool) {
	if schemeRE.MatchString(s) {
		return destFromURL(s)
	}
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return Destination{}, false
	}
	before := s[:colon]
	if strings.ContainsAny(before, "/\\") {
		return Destination{}, false
	}
	if i := strings.LastIndex(before, "@"); i >= 0 {
		before = before[i+1:]
	} else if !strings.Contains(before, ".") && before != "localhost" {
		return Destination{}, false // "origin:branch", "HEAD:refs/…", ssh-config aliases
	}
	h := cleanHost(before)
	if h == "" || !hasLetterOrIP(h) {
		return Destination{}, false
	}
	port := 22
	if strings.HasPrefix(s[colon:], "::") {
		port = 873
	}
	return Destination{Host: h, Port: port}, true
}

// sshPort reads ssh's -p PORT (default 22).
func sshPort(args []string) int {
	for i, a := range args {
		if a == "-p" && i+1 < len(args) {
			if p := parsePort(args[i+1]); p != 0 {
				return p
			}
		}
		if strings.HasPrefix(a, "-p") && len(a) > 2 {
			if p := parsePort(a[2:]); p != 0 {
				return p
			}
		}
	}
	return 22
}

// socatDest reads a socat address ("TCP:host:port,opts",
// "OPENSSL:host:port", "UDP4-SENDTO:host:port", "PROXY:proxy:host:port").
// Listening and local addresses are not destinations.
func socatDest(a string) (Destination, bool) {
	typ, rest, ok := strings.Cut(a, ":")
	if !ok {
		return Destination{}, false
	}
	typ = strings.ToUpper(typ)
	if strings.Contains(typ, "LISTEN") || strings.Contains(typ, "RECV") {
		return Destination{}, false
	}
	switch typ {
	case "TCP", "TCP4", "TCP6", "TCP-CONNECT", "TCP4-CONNECT", "TCP6-CONNECT", "UDP", "UDP4", "UDP6",
		"UDP-CONNECT", "UDP4-CONNECT", "UDP6-CONNECT", "UDP-SENDTO", "UDP4-SENDTO", "UDP6-SENDTO",
		"OPENSSL", "OPENSSL-CONNECT", "SSL", "SOCKS", "SOCKS4", "SOCKS4A", "SOCKS5", "PROXY", "PROXY-CONNECT":
	default:
		return Destination{}, false
	}
	if i := strings.IndexByte(rest, ','); i >= 0 {
		rest = rest[:i]
	}
	// host:port — the host is everything before the LAST colon (a PROXY
	// address's leading proxy host is taken as the destination).
	i := strings.IndexByte(rest, ':')
	if i <= 0 {
		return destFromHostPort(rest)
	}
	host := rest[:i]
	port := parsePort(rest[i+1:])
	if strings.Count(rest, ":") > 1 {
		port = 0 // PROXY/SOCKS: proxy host first; its port is an option
	}
	h := cleanHost(host)
	if h == "" || !hasLetterOrIP(h) {
		return Destination{}, false
	}
	return Destination{Host: h, Port: port}, true
}
