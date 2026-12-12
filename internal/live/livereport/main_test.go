// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"bytes"
	"strings"
	"testing"
)

const sample = `{"Action":"output","Test":"TestA","Output":"    a_test.go:9: hello\n"}
{"Action":"pass","Test":"TestA"}
{"Action":"output","Test":"TestB","Output":"    b_test.go:3: E2E_X not set\n"}
{"Action":"skip","Test":"TestB"}
`

func TestReportAllSkipExitsZero(t *testing.T) {
	var out bytes.Buffer
	code, err := report(strings.NewReader(sample), &out, nil)
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v\n%s", code, err, out.String())
	}
	for _, want := range []string{"PASS", "SKIP", "E2E_X not set", "1 passed, 1 skipped, 0 failed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in\n%s", want, out.String())
		}
	}
}

func TestReportFailureAndLeak(t *testing.T) {
	in := sample + `{"Action":"output","Test":"TestC","Output":"    c_test.go:1: password hunter2xyz rejected\n"}
{"Action":"fail","Test":"TestC"}
`
	var out bytes.Buffer
	code, _ := report(strings.NewReader(in), &out, []string{"hunter2xyz"})
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if strings.Contains(out.String(), "hunter2xyz") {
		t.Fatalf("report leaked the secret:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "secret value appeared") || !strings.Contains(out.String(), "FAIL") {
		t.Fatalf("leak not reported:\n%s", out.String())
	}
}

func TestReportBuildErrorFails(t *testing.T) {
	var out bytes.Buffer
	code, _ := report(strings.NewReader("# pkg\nfoo.go:1: syntax error\n"), &out, nil)
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
}
