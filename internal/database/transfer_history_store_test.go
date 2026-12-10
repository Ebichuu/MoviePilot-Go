package database

import (
	"slices"
	"testing"
	"time"
)

func TestBucketTransferHistoryByDayTimezoneBoundary(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation(Asia/Shanghai): %v", err)
	}
	fixedPlus8 := time.FixedZone("CST+8", 8*3600)

	// 2026-05-10 01:00:00 Asia/Shanghai == 2026-05-09 17:00:00 UTC.
	transferAt := time.Date(2026, 5, 10, 1, 0, 0, 0, shanghai)
	if got := transferAt.UTC().Format(time.RFC3339); got != "2026-05-09T17:00:00Z" {
		t.Fatalf("transferAt.UTC() = %s, want 2026-05-09T17:00:00Z", got)
	}
	// Reference "now" at 2026-05-10 12:00:00 Asia/Shanghai == 2026-05-10 04:00:00 UTC,
	// so both Asia/Shanghai and UTC share calendar date 2026-05-10 for "today".
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, shanghai)

	// Under Asia/Shanghai, 01:00 CST belongs to today (index 2).
	if got := bucketTransferHistoryByDay([]time.Time{transferAt.UTC()}, now, 3, shanghai); !slices.Equal(got, []int{0, 0, 1}) {
		t.Fatalf("Asia/Shanghai counts = %v, want [0 0 1]", got)
	}
	// Under UTC, 17:00 previous UTC day belongs to yesterday (index 1).
	if got := bucketTransferHistoryByDay([]time.Time{transferAt.UTC()}, now, 3, time.UTC); !slices.Equal(got, []int{0, 1, 0}) {
		t.Fatalf("UTC counts = %v, want [0 1 0]", got)
	}
	// FixedZone(+8) matches Asia/Shanghai without requiring an IANA name in SQL.
	if got := bucketTransferHistoryByDay([]time.Time{transferAt.UTC()}, now, 3, fixedPlus8); !slices.Equal(got, []int{0, 0, 1}) {
		t.Fatalf("FixedZone(+8) counts = %v, want [0 0 1]", got)
	}
	// time.Local matches Go's local date comparison rather than hardcoded UTC.
	localNow := now.In(time.Local)
	localToday := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.Local)
	localTransfer := transferAt.In(time.Local)
	wantLocal := make([]int, 3)
	for offset := 0; offset < 3; offset++ {
		if localToday.AddDate(0, 0, -(2-offset)).Format("2006-01-02") == localTransfer.Format("2006-01-02") {
			wantLocal[offset] = 1
		}
	}
	if got := bucketTransferHistoryByDay([]time.Time{transferAt.UTC()}, now, 3, time.Local); !slices.Equal(got, wantLocal) {
		t.Fatalf("time.Local counts = %v, want %v", got, wantLocal)
	}

	// Out-of-window timestamps are ignored; invalid days normalize to 7.
	tooOld := time.Date(2026, 5, 7, 23, 59, 59, 0, shanghai)
	tomorrow := time.Date(2026, 5, 11, 0, 0, 0, 0, shanghai)
	if got := bucketTransferHistoryByDay([]time.Time{tooOld, transferAt, tomorrow}, now, 3, shanghai); !slices.Equal(got, []int{0, 0, 1}) {
		t.Fatalf("out-of-window filtering = %v, want [0 0 1]", got)
	}
	if got := bucketTransferHistoryByDay([]time.Time{transferAt}, now, 0, shanghai); len(got) != 7 || got[6] != 1 {
		t.Fatalf("normalized days=0 counts = %v, want len 7 with today=1", got)
	}
	if got := bucketTransferHistoryByDay([]time.Time{transferAt}, now, 40, shanghai); len(got) != 7 || got[6] != 1 {
		t.Fatalf("normalized days=40 counts = %v, want len 7 with today=1", got)
	}

	// DST transition sanity (America/New_York spring forward on 2026-03-08).
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation(America/New_York): %v", err)
	}
	dstNow := time.Date(2026, 3, 9, 10, 0, 0, 0, ny)
	dstEarly := time.Date(2026, 3, 8, 23, 30, 0, 0, ny) // 2026-03-09 03:30 UTC
	if got := bucketTransferHistoryByDay([]time.Time{dstEarly.UTC()}, dstNow, 3, ny); !slices.Equal(got, []int{0, 1, 0}) {
		t.Fatalf("DST America/New_York counts = %v, want [0 1 0]", got)
	}
	if got := bucketTransferHistoryByDay([]time.Time{dstEarly.UTC()}, dstNow, 3, time.UTC); !slices.Equal(got, []int{0, 0, 1}) {
		t.Fatalf("DST UTC counts = %v, want [0 0 1]", got)
	}
}

func TestTransferHistoryMonthWindowTimezoneBoundary(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation(Asia/Shanghai): %v", err)
	}
	// 2026-05-01 01:00:00 Asia/Shanghai == 2026-04-30 17:00:00 UTC.
	earlyMayCST := time.Date(2026, 5, 1, 1, 0, 0, 0, shanghai)
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, shanghai)

	cstStart, cstNext := transferHistoryMonthWindow(now, shanghai)
	if earlyMayCST.Before(cstStart) || !earlyMayCST.Before(cstNext) {
		t.Fatalf("earlyMayCST %v should fall inside Asia/Shanghai May [%v, %v)", earlyMayCST, cstStart, cstNext)
	}

	utcStart, utcNext := transferHistoryMonthWindow(now, time.UTC)
	if !earlyMayCST.Before(utcStart) {
		t.Fatalf("earlyMayCST %v (UTC %v) should be before UTC May start %v (next %v)", earlyMayCST, earlyMayCST.UTC(), utcStart, utcNext)
	}
}

func TestStoreEffectiveLocation(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation(Asia/Shanghai): %v", err)
	}
	var nilStore *Store
	if got := nilStore.effectiveLocation(nil); got != time.Local {
		t.Fatalf("nil store effectiveLocation(nil) = %v, want time.Local", got)
	}
	if got := nilStore.effectiveLocation(time.UTC); got != time.UTC {
		t.Fatalf("nil store effectiveLocation(UTC) = %v, want UTC", got)
	}

	store := &Store{}
	if got := store.effectiveLocation(nil); got != time.Local {
		t.Fatalf("unset store effectiveLocation(nil) = %v, want time.Local", got)
	}
	store.SetLocation(shanghai)
	if got := store.effectiveLocation(nil); got != shanghai {
		t.Fatalf("configured store effectiveLocation(nil) = %v, want Asia/Shanghai", got)
	}
	if got := store.effectiveLocation(time.UTC); got != time.UTC {
		t.Fatalf("explicit loc should override store location: got %v, want UTC", got)
	}
}
