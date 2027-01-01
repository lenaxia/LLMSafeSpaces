// Copyright (C) 2027 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package workspace

// Workspace DNS audit label parity (tsk-olive-teapot-generates).
//
// The cluster-side DNS audit (deploy/observability/dns-audit/) finds
// workspace pods and their workspace id by the labels this package puts
// on the pod: the Hubble exporter filters on app + component, and the
// Vector remap reads the workspace id from LabelWorkspace (and the owner
// from LabelOwnerUser). A rename here with no matching change there
// makes every workspace DNS query silently unexportable or unattributed,
// so these tests read the ops-side spec files and pin the names.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func dnsAuditSpecFile(t *testing.T, name string) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	p := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "deploy", "observability", "dns-audit", name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func TestDNSAudit_ExportFilterMatchesWorkspacePodLabels(t *testing.T) {
	spec := dnsAuditSpecFile(t, "cilium-hubble-export.values.yaml")
	want := "k8s:" + LabelApp + "=" + AppName + ",k8s:" + LabelComponent + "=" + ComponentWorkspace
	for _, key := range []string{`"source_label":["` + want + `"]`, `"destination_label":["` + want + `"]`} {
		if !strings.Contains(spec, key) {
			t.Errorf("hubble export allowList must select workspace pods by the controller's labels: want %s in cilium-hubble-export.values.yaml", key)
		}
	}
}

func TestDNSAudit_RemapReadsWorkspaceLabels(t *testing.T) {
	spec := dnsAuditSpecFile(t, "vector-dns-audit.yaml")
	for _, label := range []string{LabelWorkspace, LabelOwnerUser} {
		if !strings.Contains(spec, `"k8s:`+label+`=`) {
			t.Errorf("vector remap must read pod label %q (k8s:%s=...)", label, label)
		}
	}
}
