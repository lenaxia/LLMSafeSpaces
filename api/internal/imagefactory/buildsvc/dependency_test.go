// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package buildsvc_test

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// TestDependencyRule pins design §3.1 for the core: buildsvc's production
// code imports the provider seam (the interface) and never a concrete
// provider, a handler, the server or the app. Test code may import
// provider/fake (the reference provider) — that is what the suite is for.
func TestDependencyRule(t *testing.T) {
	const mod = "github.com/lenaxia/llmsafespaces"
	const providerPkg = mod + "/api/internal/imagefactory/provider"
	out, err := exec.Command("go", "list", "-json=ImportPath,Deps", mod+"/api/internal/imagefactory/buildsvc").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var pkg struct {
		ImportPath string
		Deps       []string
	}
	if err := json.Unmarshal(out, &pkg); err != nil {
		t.Fatalf("decode go list: %v", err)
	}
	forbidden := []string{mod + "/api/internal/handlers", mod + "/api/internal/server", mod + "/api/internal/app"}
	sawSeam := false
	for _, d := range pkg.Deps {
		if d == providerPkg {
			sawSeam = true
		}
		for _, bad := range forbidden {
			if d == bad || strings.HasPrefix(d, bad+"/") {
				t.Errorf("buildsvc depends on %s", d)
			}
		}
		if strings.HasPrefix(d, providerPkg+"/") {
			t.Errorf("buildsvc depends on a concrete provider package %s (only the provider seam is allowed)", d)
		}
	}
	if !sawSeam {
		t.Fatalf("non-vacuity: buildsvc must depend on %s", providerPkg)
	}
}
