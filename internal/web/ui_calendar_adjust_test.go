package web

import (
	"testing"
	"time"

	"github.com/Pnakoryn/mimamori/internal/orchestrator"
)

func TestScheduleAdjustCrossesMidnight(t *testing.T) {
	t.Parallel()
	adj := scheduleAdjust("SubsPlease", true, orchestrator.ScheduleTime{Weekday: "Tuesday", Time: "00:00"})
	if adj == nil {
		t.Fatal("no adjust")
	}
	got := adj(time.Date(2026, 11, 16, 23, 30, 0, 0, time.UTC)) // Monday
	if want := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if scheduleAdjust("Erai-raws", true, orchestrator.ScheduleTime{Time: "00:00"}) != nil {
		t.Error("adjust for another group")
	}
}
