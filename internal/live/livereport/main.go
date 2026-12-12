// SPDX-License-Identifier: GPL-3.0-or-later

// Command livereport reads `go test -json` output on stdin and prints a pass/skip/fail table
// for the live suite. It also scans everything the tests printed for the configured secrets;
// finding one fails the run, and the offending output is shown masked.
//
//	go test -tags live -json ./internal/live/ | go run ./internal/live/livereport
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"text/tabwriter"

	"github.com/Pnakoryn/mimamori/internal/live"
)

type event struct {
	Action string
	Test   string
	Output string
}

type result struct {
	name   string
	status string // pass, skip, fail
	note   string
}

// noteRE matches the "file_test.go:12: message" lines t.Log and t.Skip produce.
var noteRE = regexp.MustCompile(`^\s*\w+_test\.go:\d+: (.*)$`)

func main() {
	env, err := live.LoadEnv()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "livereport:", err)
		os.Exit(2)
	}
	secrets := env.Secrets()
	code, err := report(os.Stdin, os.Stdout, secrets)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "livereport:", err)
		os.Exit(2)
	}
	os.Exit(code)
}

// report writes the table to w and returns the exit code: 1 on a failure or a leaked secret.
func report(r io.Reader, w io.Writer, secrets []string) (int, error) {
	var (
		order   []string
		results = map[string]*result{}
		notes   = map[string][]string{}
		leaked  bool
		other   []string // package-level output (build errors, panics)
	)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		var ev event
		if json.Unmarshal([]byte(line), &ev) != nil {
			if !isNoise(line) {
				other = append(other, line)
			}
			continue
		}
		if live.Leaks(ev.Output, secrets) || live.Leaks(line, secrets) {
			leaked = true
		}
		if ev.Test == "" {
			if ev.Action == "output" && !isNoise(ev.Output) {
				other = append(other, strings.TrimRight(ev.Output, "\n"))
			}
			continue
		}
		res := results[ev.Test]
		if res == nil {
			res = &result{name: ev.Test}
			results[ev.Test] = res
			order = append(order, ev.Test)
		}
		switch ev.Action {
		case "output":
			if m := noteRE.FindStringSubmatch(strings.TrimRight(ev.Output, "\n")); m != nil {
				notes[ev.Test] = append(notes[ev.Test], m[1])
			}
		case "pass", "skip", "fail":
			res.status = ev.Action
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}

	counts := map[string]int{}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "RESULT\tTEST\tDETAIL")
	for _, name := range order {
		res := results[name]
		if res.status == "" {
			continue
		}
		// A parent's note repeats its children's; show only the last line of each test.
		if n := notes[name]; len(n) > 0 {
			res.note = n[len(n)-1]
		}
		counts[res.status]++
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", strings.ToUpper(res.status), name, live.MaskAll(res.note, secrets))
	}
	if err := tw.Flush(); err != nil {
		return 0, err
	}
	_, _ = fmt.Fprintf(w, "\n%d passed, %d skipped, %d failed\n", counts["pass"], counts["skip"], counts["fail"])

	code := 0
	if len(counts) == 0 {
		code = 1
		_, _ = fmt.Fprintln(w, "\nFAIL: no tests ran")
	}
	if counts["fail"] > 0 {
		code = 1
		_, _ = fmt.Fprintln(w, "\nFailure output:")
		for _, name := range order {
			if results[name].status == "fail" {
				for _, n := range notes[name] {
					_, _ = fmt.Fprintf(w, "  %s: %s\n", name, live.MaskAll(n, secrets))
				}
			}
		}
	}
	if leaked {
		code = 1
		_, _ = fmt.Fprintln(w, "\nFAIL: a secret value appeared in the test output (it is masked above); fix the test that printed it")
	}
	if len(other) > 0 && (code != 0 || len(order) == 0) {
		code = 1
		_, _ = fmt.Fprintln(w, "\nBuild/package output:")
		for _, l := range other {
			_, _ = fmt.Fprintln(w, "  "+live.MaskAll(l, secrets))
		}
	}
	return code, nil
}

// isNoise reports whether a package-level output line is just go test's own summary.
func isNoise(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || s == "FAIL" || s == "PASS" || strings.HasPrefix(s, "ok") || strings.HasPrefix(s, "FAIL	") ||
		strings.HasPrefix(s, "exit status") || strings.HasPrefix(s, "--- ") || strings.HasPrefix(s, "=== ")
}
