package database

import (
	"path/filepath"
	"testing"
	"time"
)

func TestHealthRequestStatsPersistAndExpireHourlyBuckets(t *testing.T) {
	db, err := Initialize(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.InitializeHealthStats(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.November, 23, 12, 30, 0, 0, time.UTC)
	currentHour := now.Unix() / 3600
	if err := db.FlushHealthRequestCounts(7, map[int64]uint64{currentHour - 1: 3, currentHour: 4}, currentHour); err != nil {
		t.Fatal(err)
	}
	total, hours, err := db.GetHealthRequestStats(now)
	if err != nil || total != 7 || hours[currentHour-1] != 3 || hours[currentHour] != 4 {
		t.Fatalf("initial request stats = total %d, hours %#v, err %v", total, hours, err)
	}
	if err := db.FlushHealthRequestCounts(2, map[int64]uint64{currentHour - 24: 2}, currentHour); err != nil {
		t.Fatal(err)
	}
	total, hours, err = db.GetHealthRequestStats(now)
	if err != nil || total != 9 || len(hours) != 2 {
		t.Fatalf("expired request stats = total %d, hours %#v, err %v", total, hours, err)
	}
}
