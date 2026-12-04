package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestChownStartupEntryDoesNotFollowSymlinks(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(target, []byte("target"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var chownCalls, lchownCalls []string
	err = chownStartupEntry(link, entries[0], 123, 456,
		func(path string, _, _ int) error {
			chownCalls = append(chownCalls, path)
			return nil
		},
		func(path string, _, _ int) error {
			lchownCalls = append(lchownCalls, path)
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(chownCalls) != 0 {
		t.Fatalf("following chown called for symlink: %v", chownCalls)
	}
	if len(lchownCalls) != 1 || lchownCalls[0] != link {
		t.Fatalf("lchown calls = %v, want [%s]", lchownCalls, link)
	}
}
