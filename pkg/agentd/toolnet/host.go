// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package toolnet

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Destination is the ONLY thing the audit keeps about where a tool call
// went: a validated host name (or IP literal) and, when known, a port.
// Never a path, query string, fragment, userinfo, header or body.
type Destination struct {
	Host string
	Port int
}

// maxHostLen is the DNS name bound (RFC 1035).
const maxHostLen = 253

// hostLabel is a lenient DNS label: letters, digits, '-' and '_' (the
// underscore appears in real service names such as _dmarc). Anything
// else — spaces, '$', braces, quotes, '@', '/' — is not a host, and the
// candidate is dropped rather than logged.
var hostLabel = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,62})$`)

// cleanHost validates and normalizes a host candidate. It returns ""
// for anything that is not a plain DNS name or IP literal, so a raw
// token (which could carry a secret or a path) is never logged.
func cleanHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > maxHostLen {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil {
		return ip.String()
	}
	for _, label := range strings.Split(h, ".") {
		if !hostLabel.MatchString(label) {
			return ""
		}
	}
	return h
}

// schemePorts are the default ports of the schemes the parsers accept.
var schemePorts = map[string]int{
	"http": 80, "https": 443, "ws": 80, "wss": 443, "ftp": 21, "ftps": 990,
	"ssh": 22, "sftp": 22, "scp": 22, "git": 9418, "rsync": 873, "telnet": 23,
	"gopher": 70, "ldap": 389, "ldaps": 636, "smtp": 25, "smtps": 465,
	"imap": 143, "imaps": 993, "pop3": 110, "pop3s": 995, "dict": 2628,
	"tftp": 69, "mqtt": 1883, "redis": 6379, "postgres": 5432, "postgresql": 5432,
	"mysql": 3306, "mongodb": 27017, "amqp": 5672, "socks5": 1080, "socks5h": 1080,
	"socks4": 1080, "socks4a": 1080,
}

// parsePort returns a valid TCP/UDP port or 0.
func parsePort(s string) int {
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0
	}
	return p
}

// schemeRE matches a URL scheme prefix.
var schemeRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)

// destFromURL extracts the host (and the explicit or scheme-default
// port) from an absolute URL. Userinfo, path, query and fragment are
// parsed away and never returned.
func destFromURL(raw string) (Destination, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return Destination{}, false
	}
	host := cleanHost(u.Hostname())
	if host == "" {
		return Destination{}, false
	}
	port := parsePort(u.Port())
	if port == 0 {
		port = schemePorts[strings.ToLower(u.Scheme)]
	}
	return Destination{Host: host, Port: port}, true
}

// destFromHostish extracts a destination from a URL, or from a bare
// "host", "host:port", "host/path" or "host:port/path" token (curl and
// wget accept scheme-less URLs). Bare tokens must look like a network
// name — a dotted name, an IP literal or localhost — so that plain
// words and file names without a dot are not reported as hosts.
func destFromHostish(tok string) (Destination, bool) {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return Destination{}, false
	}
	if schemeRE.MatchString(tok) {
		return destFromURL(tok)
	}
	if strings.HasPrefix(tok, "[") { // [v6]:port/path
		if end := strings.Index(tok, "]"); end > 0 {
			host := cleanHost(tok[1:end])
			if host == "" {
				return Destination{}, false
			}
			rest := tok[end+1:]
			port := 0
			if strings.HasPrefix(rest, ":") {
				p := rest[1:]
				if i := strings.IndexAny(p, "/?#"); i >= 0 {
					p = p[:i]
				}
				port = parsePort(p)
			}
			return Destination{Host: host, Port: port}, true
		}
		return Destination{}, false
	}
	if i := strings.IndexAny(tok, "/?#"); i >= 0 {
		tok = tok[:i]
	}
	if strings.Contains(tok, "@") { // user@host (userinfo never kept)
		tok = tok[strings.LastIndex(tok, "@")+1:]
	}
	host, port := tok, 0
	if strings.Count(tok, ":") == 1 {
		h, p, _ := strings.Cut(tok, ":")
		host, port = h, parsePort(p)
		if port == 0 && p != "" {
			return Destination{}, false
		}
	} else if ip := net.ParseIP(tok); ip == nil && strings.Contains(tok, ":") {
		return Destination{}, false
	}
	host = cleanHost(host)
	if host == "" || !looksNetworky(host) {
		return Destination{}, false
	}
	return Destination{Host: host, Port: port}, true
}

// looksNetworky: an IP literal, localhost, or a dotted name whose last
// label is not all digits (so "1.5" or "v2.0" style version strings are
// not hosts) and is not a common file extension.
func looksNetworky(host string) bool {
	if net.ParseIP(host) != nil || host == "localhost" {
		return true
	}
	dot := strings.LastIndex(host, ".")
	if dot <= 0 || dot == len(host)-1 {
		return false
	}
	tld := host[dot+1:]
	if _, err := strconv.Atoi(tld); err == nil {
		return false
	}
	return !fileExtensions[tld]
}

// fileExtensions are final labels that almost always name a file, not a
// TLD, in shell arguments ("-o out.json", "report.txt"). A real host on
// one of these TLDs (e.g. ".zip") written without a scheme is missed;
// with a scheme it is always extracted.
var fileExtensions = map[string]bool{
	"json": true, "txt": true, "log": true, "html": true, "htm": true, "xml": true,
	"yaml": true, "yml": true, "toml": true, "csv": true, "tsv": true, "md": true,
	"sh": true, "py": true, "js": true, "ts": true, "go": true, "rs": true, "rb": true,
	"tar": true, "gz": true, "tgz": true, "bz2": true, "xz": true, "zst": true, "zip": true,
	"png": true, "jpg": true, "jpeg": true, "gif": true, "svg": true, "pdf": true,
	"pem": true, "crt": true, "key": true, "pub": true, "conf": true, "cfg": true,
	"ini": true, "env": true, "lock": true, "sum": true, "mod": true, "bin": true,
	"out": true, "tmp": true, "bak": true, "old": true, "deb": true, "rpm": true,
}

// urlInText finds absolute URLs inside free text (an interpreter's
// inline script, for example). Only the host part is ever kept.
var urlInText = regexp.MustCompile(`(?i)\b(?:https?|wss?|ftps?)://[^\s'"<>\\(){}|;,` + "`" + `]+`)

func destsInText(s string) []Destination {
	var out []Destination
	for _, m := range urlInText.FindAllString(s, maxDestsPerCall) {
		if d, ok := destFromURL(m); ok {
			out = append(out, d)
		}
	}
	return out
}
