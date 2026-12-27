package database

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestUpdateCheckStateUpsertsSuccessfulResults(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	if _, exists, err := db.GetUpdateCheckState(); err != nil || exists {
		t.Fatalf("initial update result = exists %t, err %v; want no row", exists, err)
	}
	first := UpdateCheckState{Channel: "stable", CurrentVersion: "1.2.0", LatestVersion: "1.3.0", Available: true, CheckedAt: time.Unix(1_800_000_000, 0)}
	if err := db.SaveUpdateCheckState(first); err != nil {
		t.Fatalf("save first successful update check: %v", err)
	}
	second := UpdateCheckState{Channel: "beta", CurrentVersion: "1.3.0-beta", LatestVersion: "1.3.0-beta", CheckedAt: first.CheckedAt.Add(time.Hour).UTC()}
	if err := db.SaveUpdateCheckState(second); err != nil {
		t.Fatalf("save second successful update check: %v", err)
	}
	got, exists, err := db.GetUpdateCheckState()
	if err != nil || !exists {
		t.Fatalf("GetUpdateCheckState() = exists %t, err %v", exists, err)
	}
	if got != second {
		t.Fatalf("persisted update result = %#v, want %#v", got, second)
	}
}

func TestUpdateCheckStateContextHonorsCancellation(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	state := UpdateCheckState{Channel: "stable", CurrentVersion: "1.2.0", LatestVersion: "1.3.0", Available: true, CheckedAt: time.Unix(1_800_000_000, 0)}
	if err := db.SaveUpdateCheckStateContext(ctx, state); !errors.Is(err, context.Canceled) {
		t.Fatalf("SaveUpdateCheckStateContext() error = %v, want context.Canceled", err)
	}
	if _, exists, err := db.GetUpdateCheckState(); err != nil || exists {
		t.Fatalf("canceled update check persisted state: exists %t, err %v", exists, err)
	}
}

func TestUpdateCheckStateRejectsIncompleteResults(t *testing.T) {
	db, err := Initialize(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	if err := db.SaveUpdateCheckState(UpdateCheckState{}); err == nil {
		t.Fatal("SaveUpdateCheckState accepted an incomplete result")
	}
}
