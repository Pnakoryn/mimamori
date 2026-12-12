// SPDX-License-Identifier: GPL-3.0-or-later

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/Pnakoryn/mimamori/internal/source/subsplease"
	"github.com/Pnakoryn/mimamori/internal/store"
)

const (
	scheduleBoundKey     = "subsplease:schedule:bound"
	scheduleUnmatchedKey = "subsplease:schedule:unmatched"
	scheduleTimesKey     = "subsplease:schedule:times"
)

// ScheduleUnmatched returns the titles of SubsPlease's schedule the last bind could not
// match to a followed series; nil when it has not run yet.
func ScheduleUnmatched(ctx context.Context, st interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
}) ([]string, error) {
	var out []string
	return out, cacheJSON(ctx, st, scheduleUnmatchedKey, &out)
}

// ScheduleTimes returns the weekday and UTC time of the series (by ID) the last bind found
// in SubsPlease's schedule; nil when it has not run yet.
func ScheduleTimes(ctx context.Context, st interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
}) (map[int64]ScheduleTime, error) {
	raw := map[string]ScheduleTime{}
	if err := cacheJSON(ctx, st, scheduleTimesKey, &raw); err != nil {
		return nil, err
	}
	out := make(map[int64]ScheduleTime, len(raw))
	for k, v := range raw {
		if id, err := strconv.ParseInt(k, 10, 64); err == nil {
			out[id] = v
		}
	}
	return out, nil
}

func cacheJSON(ctx context.Context, st interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
}, key string, v any) error {
	b, err := st.CacheGet(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type scheduleSource interface {
	Schedule(ctx context.Context) ([]subsplease.ScheduleEntry, error)
}

// ScheduleTime is the weekday and UTC time a followed series airs on SubsPlease.
type ScheduleTime struct {
	Weekday string `json:"weekday"`
	Time    string `json:"time"`
}

// bindSchedule locks the series SubsPlease's schedule covers to SubsPlease, at most once per
// subsplease.ScheduleTTL. Only a confident recognition match to a followed series binds, and
// only a series without a lock row; the rest go to the unmatched list.
func (r *runner) bindSchedule(ctx context.Context) (string, error) {
	var src scheduleSource
	for _, s := range r.o.d.Airing {
		if ss, ok := s.(scheduleSource); ok {
			src = ss
			break
		}
	}
	eng := r.o.eng
	st := r.o.d.Store
	if src == nil || eng == nil {
		return "", errors.New("no schedule source")
	}
	if _, err := st.CacheGet(ctx, scheduleBoundKey); err == nil {
		return "subsplease schedule: bound less than 6h ago", nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", err
	}
	entries, err := src.Schedule(ctx)
	if err != nil {
		return "", err
	}
	now := r.o.d.Now()
	matched, locked := 0, 0
	unmatched := []string{}
	times := map[string]ScheduleTime{}
	all, err := st.ListSeries(ctx)
	if err != nil {
		return "", err
	}
	isFollowed, err := r.followedFunc(ctx)
	if err != nil {
		return "", err
	}
	followed := map[int64]bool{}
	for _, s := range all {
		followed[s.ID] = isFollowed(s)
	}
	for _, e := range entries {
		m := eng.IdentifyTitle(e.Title)
		if !m.Identified || m.Confidence < eng.Threshold() || m.SeriesID <= 0 || !followed[m.SeriesID] {
			unmatched = append(unmatched, e.Title)
			continue
		}
		matched++
		times[strconv.FormatInt(m.SeriesID, 10)] = ScheduleTime{Weekday: e.Weekday.String(), Time: e.Time}
		ok, err := st.LockGroupIfUnset(ctx, m.SeriesID, "SubsPlease", "schedule", now)
		if err != nil {
			return "", err
		}
		if ok {
			locked++
		}
	}
	for key, v := range map[string]any{scheduleUnmatchedKey: unmatched, scheduleTimesKey: times} {
		b, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		if err := st.CacheSet(ctx, key, b, 0); err != nil {
			return "", err
		}
	}
	if err := st.CacheSet(ctx, scheduleBoundKey, []byte("1"), subsplease.ScheduleTTL); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("subsplease schedule: %d entries, %d matched, %d locked, %d unmatched",
		len(entries), matched, locked, len(unmatched))
	r.o.d.Log.Info(msg)
	return msg, nil
}
