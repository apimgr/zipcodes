package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIDEAPageRouteInventoryHasRequiredMetadata(t *testing.T) {
	contents, err := os.ReadFile(filepath.Join("..", "..", "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(contents), "\n")
	header := "| Path | Method | Page or action | Auth | Purpose | Form fields | Paired API route |"
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == header {
			start = index
			break
		}
	}
	if start < 0 || start+1 >= len(lines) {
		t.Fatal("IDEA.md page route inventory is missing its required metadata columns")
	}
	rows := 0
	for index := start + 2; index < len(lines); index++ {
		line := strings.TrimSpace(lines[index])
		if line == "" || !strings.HasPrefix(line, "|") {
			break
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 7 {
			t.Errorf("IDEA.md:%d page route row has %d cells; want 7", index+1, len(cells))
			continue
		}
		for _, column := range []int{0, 1, 2, 3, 4, 5, 6} {
			if strings.TrimSpace(cells[column]) == "" {
				t.Errorf("IDEA.md:%d page route cell %d is empty", index+1, column+1)
			}
		}
		rows++
	}
	if rows == 0 {
		t.Fatal("IDEA.md page route inventory has no rows")
	}
}
