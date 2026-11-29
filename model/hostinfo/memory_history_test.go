// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package hostinfo

import (
	"testing"
	"time"
)

func TestMemoryHistorySummaryPeakAndAverage(t *testing.T) {
	var h memoryHistory
	base := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	h.add(base, 100)
	h.add(base.Add(time.Minute), 300)
	h.add(base.Add(2*time.Minute), 200)

	got := h.summary(base.Add(2 * time.Minute))
	if got.Samples != 3 || got.PeakBytes != 300 || got.AvgBytes != 200 {
		t.Fatalf("summary = %+v, want 3 samples, peak 300, avg 200", got)
	}
	if !got.PeakAt.Equal(base.Add(time.Minute)) || !got.Since.Equal(base) {
		t.Fatalf("peak at %v since %v", got.PeakAt, got.Since)
	}
}

func TestMemoryHistoryDropsSamplesOlderThanWindow(t *testing.T) {
	var h memoryHistory
	base := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	h.add(base, 900)
	later := base.Add(memoryHistoryWindow + time.Minute)
	h.add(later, 100)

	if len(h.samples) != 1 {
		t.Fatalf("kept %d samples, want only the one inside the window", len(h.samples))
	}
	got := h.summary(later)
	if got.PeakBytes != 100 || got.AvgBytes != 100 || got.Samples != 1 {
		t.Fatalf("summary = %+v, old peak should have aged out", got)
	}
}

func TestMemoryHistoryEmpty(t *testing.T) {
	var h memoryHistory
	if got := h.summary(time.Now()); got.Samples != 0 || got.PeakBytes != 0 || !got.Since.IsZero() {
		t.Fatalf("empty summary = %+v", got)
	}
}
