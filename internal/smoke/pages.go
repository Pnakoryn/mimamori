// SPDX-License-Identifier: GPL-3.0-or-later

package smoke

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// CheckPages names the page-latency check.
const CheckPages = "pages"

const (
	pageLoads     = 5
	pageFloorMs   = 300  // below this a page is never slow, whatever the ratio
	pageNoBaseMs  = 1000 // the limit of a page with no baseline time
	pageFailRatio = 2.0
	pageWarnRatio = 1.5
	// seriesPageKey is the key of the series page in Baseline.Pages, whatever its id.
	seriesPageKey = "/series/{id}"
)

// pageVerdict judges the median load time of a page against its baseline time.
func pageVerdict(medianMs, baselineMs int64, hasBaseline bool) (Status, string) {
	if !hasBaseline {
		if medianMs > pageNoBaseMs {
			return Fail, fmt.Sprintf("over %d ms with no baseline to compare with", pageNoBaseMs)
		}
		return Pass, ""
	}
	if medianMs > pageFloorMs {
		switch {
		case float64(medianMs) > pageFailRatio*float64(baselineMs):
			return Fail, fmt.Sprintf("more than %.0f× the baseline and over %d ms", pageFailRatio, pageFloorMs)
		case float64(medianMs) > pageWarnRatio*float64(baselineMs):
			return Warn, fmt.Sprintf("more than %.1f× the baseline and over %d ms", pageWarnRatio, pageFloorMs)
		}
	}
	return Pass, ""
}

// pagePaths are the pages the check loads; seriesID (0: none) adds the series page.
func pagePaths(seriesID int64) []string {
	p := []string{"/", "/series"}
	if seriesID != 0 {
		p = append(p, "/series/"+strconv.FormatInt(seriesID, 10))
	}
	return append(p, "/plan", "/calendar", "/approvals", "/settings")
}

// busiestSeries is the series with the most episodes on disk (the lowest id on a tie); 0 when none.
func busiestSeries(details map[int64]*SeriesDetail) int64 {
	var best int64
	most := 0
	for id, d := range details {
		if n := len(d.present()); n > most || (n == most && n > 0 && id < best) {
			best, most = id, n
		}
	}
	return best
}

// checkPages loads each page pageLoads times with GET and judges the median against base
// (nil: no baseline). It returns the medians by baseline key, for the next baseline.
func checkPages(ctx context.Context, a *api, seriesID int64, base *Baseline) (Check, map[string]int64) {
	c := Check{Name: CheckPages, Status: Pass}
	medians := map[string]int64{}
	for _, path := range pagePaths(seriesID) {
		key := path
		if seriesID != 0 && path == "/series/"+strconv.FormatInt(seriesID, 10) {
			key = seriesPageKey
		}
		times := make([]int64, 0, pageLoads)
		var failed error
		for range pageLoads {
			start := time.Now()
			err := a.get(ctx, path, nil)
			if err != nil {
				failed = err
				break
			}
			times = append(times, time.Since(start).Milliseconds())
		}
		if failed != nil {
			c.note(Fail, "%s: %v", path, failed)
			continue
		}
		slices.Sort(times)
		med := times[len(times)/2]
		medians[key] = med
		var b int64
		has := false
		if base != nil {
			b, has = base.Pages[key]
		}
		st, why := pageVerdict(med, b, has)
		line := fmt.Sprintf("%s: %d ms (no baseline)", path, med)
		if has {
			line = fmt.Sprintf("%s: %d ms (baseline %d ms, %.1f×)", path, med, b, float64(med)/float64(max(b, 1)))
		}
		if why != "" {
			line += ": " + why
		}
		c.note(st, "%s", line)
	}
	c.Summary = fmt.Sprintf("%d pages, median of %d loads", len(medians), pageLoads)
	return c, medians
}
