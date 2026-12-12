// SPDX-License-Identifier: GPL-3.0-or-later

package subsplease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ScheduleTTL is how long the schedule is cached; the schedule changes once a season.
const ScheduleTTL = 6 * time.Hour

const scheduleCacheKey = "subsplease:schedule:raw"

// ScheduleEntry is one show of SubsPlease's weekly schedule.
type ScheduleEntry struct {
	Title   string
	Page    string
	Weekday time.Weekday
	Time    string // "HH:MM", UTC
}

var weekdays = map[string]time.Weekday{
	"Sunday": time.Sunday, "Monday": time.Monday, "Tuesday": time.Tuesday, "Wednesday": time.Wednesday,
	"Thursday": time.Thursday, "Friday": time.Friday, "Saturday": time.Saturday,
}

func (c *Client) scheduleURL() string {
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + "/api/"
	u.RawQuery = url.Values{"f": {"schedule"}, "tz": {"UTC"}}.Encode()
	return u.String()
}

// Schedule returns the weekly schedule (times in UTC), cached for ScheduleTTL like the feed.
func (c *Client) Schedule(ctx context.Context) ([]ScheduleEntry, error) {
	if body, ok := c.cacheGet(ctx, scheduleCacheKey); ok {
		if es, err := parseSchedule(body); err == nil {
			return es, nil
		}
	}
	body, err := c.fetch(ctx, c.scheduleURL())
	if err != nil {
		return nil, err
	}
	es, err := parseSchedule(body)
	if err != nil {
		return nil, err
	}
	if c.opts.Store != nil && c.opts.CacheTTL >= 0 {
		_ = c.opts.Store.CacheSet(ctx, scheduleCacheKey, body, ScheduleTTL)
	}
	return es, nil
}

func parseSchedule(body []byte) ([]ScheduleEntry, error) {
	var raw struct {
		Schedule map[string][]struct {
			Title string `json:"title"`
			Page  string `json:"page"`
			Time  string `json:"time"`
		} `json:"schedule"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("subsplease: schedule: %w", err)
	}
	if raw.Schedule == nil {
		return nil, errors.New("subsplease: schedule: response has no schedule")
	}
	var out []ScheduleEntry
	for _, name := range []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"} {
		for _, e := range raw.Schedule[name] {
			out = append(out, ScheduleEntry{Title: e.Title, Page: e.Page, Weekday: weekdays[name], Time: e.Time})
		}
	}
	return out, nil
}
