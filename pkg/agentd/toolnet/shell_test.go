// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package toolnet

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestShellDestinations(t *testing.T) {
	cases := []struct {
		name    string
		cmd     string
		network bool
		want    []Destination
	}{
		// curl with flags: option values are never taken for hosts.
		{"curl plain", "curl https://example.com/a?b=c", true, []Destination{{"example.com", 443}}},
		{"curl flags with values", `curl -sSL -X POST -H "Authorization: Bearer s3cr3t" -d '{"k":"v"}' -o out.json --max-time 5 http://api.example.org:8080/v1/x?token=abc`, true,
			[]Destination{{"api.example.org", 8080}}},
		{"curl attached short value", "curl -fsSLo/tmp/x.tar.gz https://dl.example.net/x.tar.gz", true, []Destination{{"dl.example.net", 443}}},
		{"curl --url and proxy", "curl --url=https://a.example.com/p -x http://proxy.corp:3128 --resolve a.example.com:443:1.2.3.4", true,
			[]Destination{{"proxy.corp", 3128}, {"a.example.com", 443}}},
		{"curl schemeless host", "curl 169.254.169.254/latest/meta-data/iam/", true, []Destination{{"169.254.169.254", 0}}},
		{"curl rebind name", "curl -s http://169.254.169.254.rebind.invalid/latest/meta-data", true, []Destination{{"169.254.169.254.rebind.invalid", 80}}},
		{"curl userinfo dropped", "curl https://user:hunter2@private.example.com/x", true, []Destination{{"private.example.com", 443}}},
		{"curl ipv6", "curl -g 'http://[::1]:9000/x'", true, []Destination{{"::1", 9000}}},
		{"curl variable host", `curl "$URL"`, true, nil},
		{"curl command substitution host", `curl "$(cat /tmp/host)/x"`, true, nil},
		// piped / chained.
		{"piped into sh", "curl -fsSL https://get.example.io/install.sh | sh -s -- --yes", true, []Destination{{"get.example.io", 443}}},
		{"pipe from echo", `echo hi | nc -w 2 manhwahub.to 443`, true, []Destination{{"manhwahub.to", 443}}},
		{"chained", "cd /tmp && wget -q -O- http://mirror.example.com/f.txt; ls", true, []Destination{{"mirror.example.com", 80}}},
		{"substitution is parsed", `echo "$(curl -s https://ifconfig.me)"`, true, []Destination{{"ifconfig.me", 443}}},
		{"backticks", "X=`wget -qO- http://w.example.com/` && echo $X", true, []Destination{{"w.example.com", 80}}},
		{"redirects", "curl https://r.example.com/x > /tmp/out.txt 2>&1 &", true, []Destination{{"r.example.com", 443}}},
		// env-prefixed / wrapped.
		{"env prefix", "HTTPS_PROXY=http://p.example:8080 NO_COLOR=1 curl https://target.example.com", true, []Destination{{"target.example.com", 443}}},
		{"env wrapper", "env -i FOO=bar curl https://e.example.com", true, []Destination{{"e.example.com", 443}}},
		{"sudo timeout", "sudo -u root timeout 10 curl -k https://t.example.com:8443/", true, []Destination{{"t.example.com", 8443}}},
		{"bash -c", `bash -lc "curl -s https://inner.example.com/x"`, true, []Destination{{"inner.example.com", 443}}},
		{"absolute path", "/usr/bin/curl https://abs.example.com", true, []Destination{{"abs.example.com", 443}}},
		// other clients.
		{"nc host port", "nc -zv 169.254.169.254 80", true, []Destination{{"169.254.169.254", 80}}},
		{"nc listen", "nc -l 8080", true, nil},
		{"ncat proxy", "ncat --proxy proxy.example.com:1080 target.example.com 22", true, []Destination{{"proxy.example.com", 1080}, {"target.example.com", 22}}},
		{"socat", "socat - TCP:db.internal.example:5432,connect-timeout=3", true, []Destination{{"db.internal.example", 5432}}},
		{"socat listen", "socat TCP-LISTEN:8080,fork TCP:127.0.0.1:80", true, []Destination{{"127.0.0.1", 80}}},
		{"telnet", "telnet mail.example.com 25", true, []Destination{{"mail.example.com", 25}}},
		{"ssh", "ssh -i ~/.ssh/k -p 2222 deploy@bastion.example.com uptime", true, []Destination{{"bastion.example.com", 2222}}},
		{"ssh jump", "ssh -J jump.example.com host.internal", true, []Destination{{"jump.example.com", 0}, {"host.internal", 22}}},
		{"scp", "scp ./a.txt user@files.example.com:/srv/", true, []Destination{{"files.example.com", 22}}},
		{"rsync", "rsync -avz -e ssh ./dir backup.example.com:/data/", true, []Destination{{"backup.example.com", 22}}},
		{"git clone https", "git clone --depth 1 https://github.com/org/repo.git", true, []Destination{{"github.com", 443}}},
		{"git clone scp-like", "git -C /w clone git@gitlab.example.com:org/repo.git", true, []Destination{{"gitlab.example.com", 22}}},
		{"git local", "git commit -m 'see https://not.a.fetch.example.com'", false, nil},
		{"git fetch remote name", "git fetch origin main", true, nil},
		{"openssl local", "openssl rand -hex 16", false, nil},
		{"dig", "dig +short @1.1.1.1 manhwahub.to A", true, []Destination{{"1.1.1.1", 0}, {"manhwahub.to", 0}}},
		{"nslookup", "nslookup 169.254.169.254.rebind.invalid", true, []Destination{{"169.254.169.254.rebind.invalid", 0}}},
		{"host", "host -t MX example.com", true, []Destination{{"example.com", 0}}},
		{"ping", "ping -c 3 -W 1 gw.example.net", true, []Destination{{"gw.example.net", 0}}},
		{"openssl", "openssl s_client -connect tls.example.com:443 -servername tls.example.com </dev/null", true, []Destination{{"tls.example.com", 443}}},
		{"httpie", "http POST api.example.com/items name=x Authorization:secret", true, []Destination{{"api.example.com", 80}}},
		{"httpie localhost", "http :3000/health", true, []Destination{{"localhost", 3000}}},
		{"python inline", `python3 -c "import urllib.request as u; print(u.urlopen('https://py.example.com/a?q=1').read())"`, true, []Destination{{"py.example.com", 443}}},
		{"node inline", `node -e "fetch('https://n.example.com/x').then(r=>r.text())"`, true, []Destination{{"n.example.com", 443}}},
		// not network.
		{"ls", "ls -la /tmp", false, nil},
		{"echo url", "echo https://example.com", false, nil},
		{"grep", `grep -rn "http://" src/`, false, nil},
		{"python no url", "python3 script.py", false, nil},
		{"go test", "go test ./...", false, nil},
		{"comment", "# curl https://c.example.com\nls", false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			network, dests := ShellDestinations(tc.cmd)
			assert.Equal(t, tc.network, network, "network")
			assert.ElementsMatch(t, tc.want, dests, "destinations")
		})
	}
}

func TestShellDestinations_Bounded(t *testing.T) {
	// Unbalanced quoting and deep nesting terminate.
	for _, cmd := range []string{`curl "https://x.example.com`, "$($($($($($(curl https://deep.example.com))))))", `'''"""` + "`", "curl $("} {
		assert.NotPanics(t, func() { ShellDestinations(cmd) })
	}
	big := make([]byte, 0, 200<<10)
	for len(big) < 200<<10 {
		big = append(big, "curl https://a.example.com; "...)
	}
	_, dests := ShellDestinations(string(big))
	assert.LessOrEqual(t, len(dests), maxDestsPerCall)
}

func TestCleanHost(t *testing.T) {
	assert.Equal(t, "example.com", cleanHost("Example.COM."))
	assert.Equal(t, "::1", cleanHost("[::1]"))
	assert.Equal(t, "", cleanHost("exa mple.com"))
	assert.Equal(t, "", cleanHost("$HOST"))
	assert.Equal(t, "", cleanHost("a{b,c}.com"))
	assert.Equal(t, "", cleanHost("user@host"))
	assert.Equal(t, "", cleanHost("host/path"))
}
