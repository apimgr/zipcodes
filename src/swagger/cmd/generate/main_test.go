package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGeneratedSnapshotsMatchCommittedFiles(t *testing.T) {
	if err := generate(false); err != nil {
		t.Fatal(err)
	}
}

func TestCheckOrPromoteNeverRewritesSnapshotsDuringValidation(t *testing.T) {
	directory := t.TempDir()
	snapshotPath := filepath.Join(directory, "snapshot.json")
	candidatePath := filepath.Join(directory, "candidate.json")
	if err := os.WriteFile(snapshotPath, []byte("committed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidatePath, []byte("generated"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkOrPromote(snapshotPath, candidatePath, false); err == nil {
		t.Fatal("validation accepted a drifted snapshot")
	}
	snapshot, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot) != "committed" {
		t.Fatalf("validation rewrote committed snapshot: %q", snapshot)
	}
}

func TestCheckOrPromoteExplicitlyPromotesReviewedCandidate(t *testing.T) {
	directory := t.TempDir()
	snapshotPath := filepath.Join(directory, "snapshot.graphql")
	candidatePath := filepath.Join(directory, "candidate.graphql")
	if err := os.WriteFile(snapshotPath, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidatePath, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkOrPromote(snapshotPath, candidatePath, true); err != nil {
		t.Fatal(err)
	}
	snapshot, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(snapshot) != "new" {
		t.Fatalf("promoted snapshot = %q, want new", snapshot)
	}
}
