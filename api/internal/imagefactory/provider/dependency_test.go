// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package provider

import (
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sort"
	"strings"
	"testing"
)

const (
	modulePath  = "github.com/lenaxia/llmsafespaces"
	providerPkg = modulePath + "/api/internal/imagefactory/provider"
)

// forbiddenForProviders are the platform layers no package under provider/
// may depend on (design §3.1): providers see the domain and SDKs only.
var forbiddenForProviders = []string{
	modulePath + "/api/internal/handlers",
	modulePath + "/api/internal/services/database",
	modulePath + "/api/internal/server",
	modulePath + "/api/internal/app",
}

// nonProviderPkgs are the packages under provider/ that are not providers:
// the seam itself, the suite, and the registration list.
var nonProviderPkgs = map[string]bool{
	providerPkg:                   true,
	providerPkg + "/providertest": true,
	providerPkg + "/all":          true,
}

// listedPackage is the subset of `go list -json` this test reads.
type listedPackage struct {
	ImportPath string
	Deps       []string
}

// dependencyViolations applies the §3.1 rule to a package → transitive
// deps graph:
//   - no package under provider/ depends on handlers, database, server or
//     app (or anything below them);
//   - a provider package depends on no other provider package. Only
//     provider/all may (it is the registration list).
//
// Production deps only: a provider's tests may import providertest, which
// is not a provider.
func dependencyViolations(pkgs []listedPackage) []string {
	var out []string
	for _, p := range pkgs {
		for _, d := range p.Deps {
			for _, bad := range forbiddenForProviders {
				if d == bad || strings.HasPrefix(d, bad+"/") {
					out = append(out, p.ImportPath+" imports "+d)
				}
			}
			if p.ImportPath == providerPkg+"/all" || !strings.HasPrefix(d, providerPkg+"/") {
				continue
			}
			if !nonProviderPkgs[p.ImportPath] && !nonProviderPkgs[d] && !strings.HasPrefix(d, p.ImportPath+"/") {
				out = append(out, p.ImportPath+" imports provider "+d)
			}
		}
	}
	sort.Strings(out)
	return out
}

func goListDeps(t *testing.T, test bool) []listedPackage {
	t.Helper()
	args := []string{"list", "-deps=false", "-json=ImportPath,Deps"}
	if test {
		args = append(args, "-test")
	}
	args = append(args, providerPkg+"/...")
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			t.Fatalf("go list failed: %v\n%s", err, ee.Stderr)
		}
		t.Fatalf("go list failed: %v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	var pkgs []listedPackage
	for {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		t.Fatal("go list returned no packages")
	}
	return pkgs
}

// TestDependencyRule is the enforced form of design §3.1.
func TestDependencyRule(t *testing.T) {
	pkgs := goListDeps(t, false)
	if v := dependencyViolations(pkgs); len(v) > 0 {
		t.Fatalf("provider/ dependency rule violated (design §3.1):\n  %s", strings.Join(v, "\n  "))
	}
	seen := map[string]bool{}
	for _, p := range pkgs {
		seen[p.ImportPath] = true
	}
	for _, want := range []string{providerPkg, providerPkg + "/providertest", providerPkg + "/fake", providerPkg + "/all"} {
		if !seen[want] {
			t.Errorf("go list did not cover %s", want)
		}
	}
}

// Test binaries must not reach the platform layers either (a conformance
// test wiring a real database would defeat the seam). The provider-to-
// provider rule is production-only, so only the forbidden layers apply.
func TestDependencyRule_TestBinaries(t *testing.T) {
	var v []string
	for _, p := range goListDeps(t, true) {
		for _, d := range p.Deps {
			for _, bad := range forbiddenForProviders {
				if d == bad || strings.HasPrefix(d, bad+"/") {
					v = append(v, p.ImportPath+" imports "+d)
				}
			}
		}
	}
	if len(v) > 0 {
		t.Fatalf("provider/ test binaries import platform layers:\n  %s", strings.Join(v, "\n  "))
	}
}

// The checker itself must flag each forbidden layer, nested packages
// under them, and provider-to-provider imports — otherwise the live test
// above passes vacuously.
func TestDependencyViolations_Detects(t *testing.T) {
	gh := providerPkg + "/githubrunner"
	cb := providerPkg + "/codebuildecr"
	cases := []struct {
		name string
		pkg  listedPackage
		want string
	}{
		{"handlers", listedPackage{gh, []string{modulePath + "/api/internal/handlers"}}, gh + " imports " + modulePath + "/api/internal/handlers"},
		{"database", listedPackage{providerPkg, []string{modulePath + "/api/internal/services/database"}}, "imports " + modulePath + "/api/internal/services/database"},
		{"server", listedPackage{providerPkg + "/providertest", []string{modulePath + "/api/internal/server"}}, "imports " + modulePath + "/api/internal/server"},
		{"app", listedPackage{providerPkg + "/all", []string{modulePath + "/api/internal/app"}}, "imports " + modulePath + "/api/internal/app"},
		{"nested below a layer", listedPackage{cb, []string{modulePath + "/api/internal/handlers/sub"}}, "imports " + modulePath + "/api/internal/handlers/sub"},
		{"provider imports provider", listedPackage{cb, []string{gh}}, cb + " imports provider " + gh},
		{"fake imports provider", listedPackage{providerPkg + "/fake", []string{gh}}, "imports provider " + gh},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := dependencyViolations([]listedPackage{tc.pkg})
			if len(v) != 1 || !strings.Contains(v[0], tc.want) {
				t.Fatalf("violations = %v, want one containing %q", v, tc.want)
			}
		})
	}
}

func TestDependencyViolations_Allows(t *testing.T) {
	gh := providerPkg + "/githubrunner"
	ok := []listedPackage{
		{gh, []string{providerPkg, modulePath + "/api/internal/imagefactory", modulePath + "/pkg/interfaces", "net/http"}},
		{gh, []string{gh + "/internal/ghapi"}}, // a provider's own sub-packages
		{providerPkg + "/all", []string{gh, providerPkg + "/codebuildecr"}},
		{providerPkg + "/fake", []string{providerPkg}},
		{providerPkg + "/providertest", []string{providerPkg}},
		{gh, []string{modulePath + "/api/internal/handlersx"}}, // prefix without a path boundary is a different package
		{gh, []string{modulePath + "/api/internal/services/databasefoo"}},
	}
	if v := dependencyViolations(ok); len(v) > 0 {
		t.Fatalf("false positives: %v", v)
	}
}

// consumerPkgs may use the provider seam but never a concrete provider
// (design §3.1): only app.go selects one, through provider/all.
var consumerPkgs = []string{
	modulePath + "/api/internal/handlers",
	modulePath + "/api/internal/imagefactory/buildsvc",
	modulePath + "/api/internal/services/workspace",
	modulePath + "/controller/...",
}

// concreteProviderDeps lists the concrete provider packages (and
// provider/all) among deps.
func concreteProviderDeps(deps []string) []string {
	var out []string
	for _, d := range deps {
		if strings.HasPrefix(d, providerPkg+"/") && !nonProviderPkgs[d] || d == providerPkg+"/all" {
			out = append(out, d)
		}
	}
	return out
}

func TestConsumersImportNoConcreteProvider(t *testing.T) {
	args := append([]string{"list", "-deps=false", "-json=ImportPath,Deps"}, consumerPkgs...)
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	n := 0
	for {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		n++
		if bad := concreteProviderDeps(p.Deps); len(bad) > 0 {
			t.Errorf("%s imports concrete providers %v (only app.go may, via provider/all)", p.ImportPath, bad)
		}
	}
	if n < len(consumerPkgs) {
		t.Fatalf("go list covered %d packages, want ≥ %d", n, len(consumerPkgs))
	}
}

func TestConcreteProviderDeps_Detects(t *testing.T) {
	got := concreteProviderDeps([]string{providerPkg, providerPkg + "/providertest", providerPkg + "/githubrunner", providerPkg + "/all", "net/http"})
	if strings.Join(got, ",") != providerPkg+"/githubrunner,"+providerPkg+"/all" {
		t.Fatalf("concreteProviderDeps = %v", got)
	}
}
