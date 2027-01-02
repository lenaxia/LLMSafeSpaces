// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package ghaworkflows

// gha_expr_test.go — a small evaluator for the subset of the GitHub
// Actions expression language the shared trusted-runner expression uses
// (self_hosted_runners_test.go), so its truth table is tested against the
// exact text the workflows carry. Semantics follow
// docs.github.com/actions/learn-github-actions/expressions:
//
//   - precedence: ( ) > ! > == != > && > ||
//   - && and || return an operand, not a bool (`a && b || c` is the
//     ternary idiom); falsy is null, false, 0, NaN and ''
//   - == / != compare strings case-insensitively; mixed types are coerced
//     to numbers (null → 0, '' → 0, a non-numeric string → NaN)
//   - contains(array, item) is element membership with the same equality;
//     contains(string, string) is a case-insensitive substring test
//   - fromJSON parses its argument; a missing property is null

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
)

type exprTok struct {
	kind string // "op", "str", "num", "ident", "(", ")", ","
	val  string
}

func lexExpr(src string) ([]exprTok, error) {
	var out []exprTok
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '(' || c == ')' || c == ',':
			out = append(out, exprTok{kind: string(c)})
			i++
		case strings.HasPrefix(src[i:], "&&"), strings.HasPrefix(src[i:], "||"),
			strings.HasPrefix(src[i:], "=="), strings.HasPrefix(src[i:], "!="):
			out = append(out, exprTok{kind: "op", val: src[i : i+2]})
			i += 2
		case c == '!':
			out = append(out, exprTok{kind: "op", val: "!"})
			i++
		case c == '\'':
			var b strings.Builder
			j := i + 1
			for {
				if j >= len(src) {
					return nil, fmt.Errorf("unterminated string at %d", i)
				}
				if src[j] == '\'' {
					if j+1 < len(src) && src[j+1] == '\'' {
						b.WriteByte('\'')
						j += 2
						continue
					}
					break
				}
				b.WriteByte(src[j])
				j++
			}
			out = append(out, exprTok{kind: "str", val: b.String()})
			i = j + 1
		case c >= '0' && c <= '9':
			j := i
			for j < len(src) && (src[j] >= '0' && src[j] <= '9' || src[j] == '.') {
				j++
			}
			out = append(out, exprTok{kind: "num", val: src[i:j]})
			i = j
		case c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			j := i
			for j < len(src) && (src[j] == '_' || src[j] == '-' || src[j] == '.' ||
				src[j] >= 'a' && src[j] <= 'z' || src[j] >= 'A' && src[j] <= 'Z' || src[j] >= '0' && src[j] <= '9') {
				j++
			}
			out = append(out, exprTok{kind: "ident", val: src[i:j]})
			i = j
		default:
			return nil, fmt.Errorf("unexpected %q at %d", c, i)
		}
	}
	return out, nil
}

type exprParser struct {
	toks []exprTok
	pos  int
	ctx  map[string]any
}

func (p *exprParser) peek() exprTok {
	if p.pos < len(p.toks) {
		return p.toks[p.pos]
	}
	return exprTok{kind: "eof"}
}

func (p *exprParser) isOp(v string) bool { t := p.peek(); return t.kind == "op" && t.val == v }

func (p *exprParser) or() (any, error) {
	l, err := p.and()
	if err != nil {
		return nil, err
	}
	for p.isOp("||") {
		p.pos++
		r, err := p.and()
		if err != nil {
			return nil, err
		}
		if !exprTruthy(l) {
			l = r
		}
	}
	return l, nil
}

func (p *exprParser) and() (any, error) {
	l, err := p.cmp()
	if err != nil {
		return nil, err
	}
	for p.isOp("&&") {
		p.pos++
		r, err := p.cmp()
		if err != nil {
			return nil, err
		}
		if exprTruthy(l) {
			l = r
		}
	}
	return l, nil
}

func (p *exprParser) cmp() (any, error) {
	l, err := p.unary()
	if err != nil {
		return nil, err
	}
	for p.isOp("==") || p.isOp("!=") {
		op := p.peek().val
		p.pos++
		r, err := p.unary()
		if err != nil {
			return nil, err
		}
		eq := exprEqual(l, r)
		l = eq == (op == "==")
	}
	return l, nil
}

func (p *exprParser) unary() (any, error) {
	if p.isOp("!") {
		p.pos++
		v, err := p.unary()
		if err != nil {
			return nil, err
		}
		return !exprTruthy(v), nil
	}
	return p.primary()
}

func (p *exprParser) primary() (any, error) {
	t := p.peek()
	p.pos++
	switch t.kind {
	case "(":
		v, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != ")" {
			return nil, fmt.Errorf("expected ) at token %d", p.pos)
		}
		p.pos++
		return v, nil
	case "str":
		return t.val, nil
	case "num":
		f, err := strconv.ParseFloat(t.val, 64)
		return f, err
	case "ident":
		switch t.val {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		}
		if p.peek().kind == "(" {
			p.pos++
			var args []any
			for p.peek().kind != ")" {
				a, err := p.or()
				if err != nil {
					return nil, err
				}
				args = append(args, a)
				if p.peek().kind == "," {
					p.pos++
				} else if p.peek().kind != ")" {
					return nil, fmt.Errorf("expected , or ) in %s()", t.val)
				}
			}
			p.pos++
			return exprCall(t.val, args)
		}
		var cur any = p.ctx
		for _, part := range strings.Split(t.val, ".") {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, nil
			}
			cur = m[part]
		}
		return cur, nil
	}
	return nil, fmt.Errorf("unexpected token %v", t)
}

func exprCall(name string, args []any) (any, error) {
	switch strings.ToLower(name) {
	case "fromjson":
		if len(args) != 1 {
			return nil, fmt.Errorf("fromJSON takes 1 argument")
		}
		var v any
		if err := json.Unmarshal([]byte(exprString(args[0])), &v); err != nil {
			return nil, fmt.Errorf("fromJSON: %w", err)
		}
		return v, nil
	case "contains":
		if len(args) != 2 {
			return nil, fmt.Errorf("contains takes 2 arguments")
		}
		if arr, ok := args[0].([]any); ok {
			for _, e := range arr {
				if exprEqual(e, args[1]) {
					return true, nil
				}
			}
			return false, nil
		}
		return strings.Contains(strings.ToLower(exprString(args[0])), strings.ToLower(exprString(args[1]))), nil
	case "startswith":
		if len(args) != 2 {
			return nil, fmt.Errorf("startsWith takes 2 arguments")
		}
		return strings.HasPrefix(strings.ToLower(exprString(args[0])), strings.ToLower(exprString(args[1]))), nil
	case "format":
		if len(args) < 1 {
			return nil, fmt.Errorf("format takes a format string")
		}
		f := exprString(args[0])
		var b strings.Builder
		for i := 0; i < len(f); i++ {
			switch {
			case strings.HasPrefix(f[i:], "{{"):
				b.WriteByte('{')
				i++
			case strings.HasPrefix(f[i:], "}}"):
				b.WriteByte('}')
				i++
			case f[i] == '{':
				end := strings.IndexByte(f[i:], '}')
				if end < 0 {
					return nil, fmt.Errorf("format: unclosed {")
				}
				n, err := strconv.Atoi(f[i+1 : i+end])
				if err != nil || n < 0 || n+1 >= len(args) {
					return nil, fmt.Errorf("format: bad placeholder %s", f[i:i+end+1])
				}
				b.WriteString(exprString(args[n+1]))
				i += end
			default:
				b.WriteByte(f[i])
			}
		}
		return b.String(), nil
	}
	return nil, fmt.Errorf("unsupported function %s", name)
}

func exprString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func exprNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return 0
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return math.NaN()
		}
		return f
	}
	return math.NaN()
}

func exprEqual(a, b any) bool {
	as, aok := a.(string)
	bs, bok := b.(string)
	if aok && bok {
		return strings.EqualFold(as, bs)
	}
	if a == nil && b == nil {
		return true
	}
	_, aArr := a.([]any)
	_, bArr := b.([]any)
	_, aMap := a.(map[string]any)
	_, bMap := b.(map[string]any)
	if aArr || bArr || aMap || bMap {
		return false
	}
	return exprNumber(a) == exprNumber(b)
}

func exprTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0 && !math.IsNaN(x)
	}
	return true
}

// evalGHExpr evaluates src, with or without its ${{ }} wrapper.
func evalGHExpr(src string, ctx map[string]any) (any, error) {
	s := strings.TrimSpace(src)
	if strings.HasPrefix(s, "${{") && strings.HasSuffix(s, "}}") {
		s = strings.TrimSpace(s[3 : len(s)-2])
	}
	toks, err := lexExpr(s)
	if err != nil {
		return nil, err
	}
	p := &exprParser{toks: toks, ctx: ctx}
	v, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.pos != len(toks) {
		return nil, fmt.Errorf("trailing tokens from %d", p.pos)
	}
	return v, nil
}

// TestGHExprEvaluator pins the evaluator to the documented semantics the
// trusted-runner truth table depends on.
func TestGHExprEvaluator(t *testing.T) {
	ctx := map[string]any{
		"github": map[string]any{"actor": "lenaxia", "event_name": "push", "event": map[string]any{}},
		"vars":   map[string]any{"CI_RUNNER": "llmsafespaces-ci"},
	}
	for _, c := range []struct {
		src  string
		want any
	}{
		{`true && 'a' || 'b'`, "a"},
		{`false && 'a' || 'b'`, "b"},
		{`true && '' || 'b'`, "b"},
		{`'x' || 'y' && ''`, "x"}, // && binds tighter than ||
		{`!'' && 'yes'`, "yes"},
		{`!github.triggering_actor`, true},
		{`github.actor == 'LENAXIA'`, true},
		{`github.actor != 'lenaxia'`, false},
		{`github.event.pull_request.head.repo.full_name == 'a/b'`, false},
		{`github.event.pull_request.head.repo.full_name == ''`, true},
		{`contains(fromJSON('["a","b[bot]"]'), 'B[BOT]')`, true},
		{`contains(fromJSON('["a","b[bot]"]'), 'b')`, false},
		{`contains(fromJSON('["a"]'), github.missing)`, false},
		{`contains('llmsafespaces-ci', 'SAFE')`, true},
		{`vars.CI_RUNNER || 'ubuntu-24.04'`, "llmsafespaces-ci"},
		{`vars.UNSET || 'ubuntu-24.04'`, "ubuntu-24.04"},
		{`vars.CI_RUNNER && format('{0}-small', vars.CI_RUNNER) || 'ubuntu-24.04'`, "llmsafespaces-ci-small"},
		{`vars.UNSET && format('{0}-small', vars.UNSET) || 'ubuntu-24.04'`, "ubuntu-24.04"},
		{`format('{{{0}}}-{1}', 'a', 'b')`, "{a}-b"},
		{`startsWith('Ubuntu-24.04', 'ubuntu-')`, true},
		{`startsWith('llmsafespaces-home', 'ubuntu-')`, false},
		{`!startsWith(vars.UNSET, 'ubuntu-')`, true},
		{`(false || true) && 'z'`, "z"},
		{`false || true && 'z'`, "z"},
		{`'it''s'`, "it's"},
	} {
		got, err := evalGHExpr(c.src, ctx)
		if err != nil {
			t.Errorf("%s: %v", c.src, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s = %#v, want %#v", c.src, got, c.want)
		}
	}
	for _, bad := range []string{`(true`, `'open`, `a ==`, `nope(1)`, `true true`, `format('{1}', 'a')`} {
		if _, err := evalGHExpr(bad, ctx); err == nil {
			t.Errorf("%s: want a parse/eval error", bad)
		}
	}
}
