// SPDX-License-Identifier: GPL-3.0-or-later

package planner

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
)

// Write prints the plan for a dry run: picks with their reasons, unresolved episodes,
// the queries sent and source errors.
func (p *Plan) Write(w io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan at %s: %d %s, %d %s with unresolved episodes, %d of %d queries",
		p.At.Format(time.RFC3339), len(p.Picks), plural(len(p.Picks), "pick", "picks"),
		len(p.Unresolved), plural(len(p.Unresolved), "series", "series"), len(p.Queries), p.Budget)
	if len(p.Attention) > 0 {
		fmt.Fprintf(&b, ", %d series need attention", len(p.Attention))
	}
	if len(p.Held) > 0 {
		n := 0
		for _, h := range p.Held {
			n += len(h.Episodes)
		}
		fmt.Fprintf(&b, ", %d %s held back by gates", n, plural(n, "episode", "episodes"))
	}
	b.WriteString("\n")

	if len(p.Picks) > 0 {
		b.WriteString("\nPicks\n")
		rows := [][]string{{"SERIES", "EPISODES", "KIND", "RELEASE"}}
		for _, pk := range p.Picks {
			kind := "single"
			switch {
			case pk.Batch:
				kind = "batch"
			case pk.Upgrade != nil:
				kind = "upgrade"
			}
			rows = append(rows, []string{pk.SeriesTitle, formatEpisodes(pk.Episodes), kind, pk.Release.Title})
		}
		table(&b, rows)
		for _, pk := range p.Picks {
			fmt.Fprintf(&b, "  %s (%s):\n", pk.Release.Title, pk.Release.InfoHash)
			for _, r := range pk.Reasons {
				fmt.Fprintf(&b, "    - %s\n", r)
			}
		}
	}

	if len(p.Unresolved) > 0 {
		b.WriteString("\nUnresolved\n")
		rows := [][]string{{"SERIES", "EPISODES", "REASON"}}
		for _, u := range p.Unresolved {
			rows = append(rows, []string{u.SeriesTitle, formatEpisodes(u.Episodes), u.Reason})
		}
		table(&b, rows)
	}

	if len(p.Attention) > 0 {
		b.WriteString("\nNeeds attention (not planned)\n")
		rows := [][]string{{"SERIES", "EPISODES", "REASON"}}
		for _, a := range p.Attention {
			for i, why := range a.Reasons {
				if i == 0 {
					rows = append(rows, []string{a.SeriesTitle, formatEpisodes(a.Episodes), why})
				} else {
					rows = append(rows, []string{"", "", why})
				}
			}
		}
		table(&b, rows)
	}

	if len(p.Held) > 0 {
		b.WriteString("\nHeld back by gates\n")
		rows := [][]string{{"SERIES", "EPISODES", "GATE", "REASON"}}
		for _, h := range p.Held {
			why := h.Reason
			if h.Release != "" {
				why += ": " + h.Release
			}
			rows = append(rows, []string{h.SeriesTitle, formatEpisodes(h.Episodes), string(h.Gate), why})
		}
		table(&b, rows)
	}

	if len(p.Queries) > 0 {
		b.WriteString("\nQueries\n")
		var rows [][]string
		for _, q := range p.Queries {
			res := fmt.Sprintf("%d results", q.Results)
			switch {
			case q.Err != "":
				res = "error: " + q.Err
			case q.Truncated:
				res += " (cut off)"
			}
			purpose := string(q.Purpose)
			if q.Fallback || q.Purpose == PurposeAiring {
				purpose += " @" + q.Source
			}
			rows = append(rows, []string{purpose, describeQuery(q.Query), res})
		}
		table(&b, rows)
	}

	if len(p.Errors) > 0 {
		b.WriteString("\nErrors\n")
		for _, e := range p.Errors {
			fmt.Fprintf(&b, "  %s\n", e)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// table writes indented, aligned rows.
func table(b *strings.Builder, rows [][]string) {
	tw := tabwriter.NewWriter(b, 0, 4, 2, ' ', 0)
	for _, r := range rows {
		_, _ = io.WriteString(tw, "  "+strings.Join(r, "\t")+"\n")
	}
	_ = tw.Flush()
}
