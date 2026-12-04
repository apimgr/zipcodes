package paths

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSafePathNormalizesIdentifiersAndRejectsInvalidSegments(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "/myadmin/", want: "myadmin"},
		{input: "//my//admin///", want: "my/admin"},
		{input: "", want: ""},
	}
	for _, test := range tests {
		got, err := SafePath(test.input)
		if err != nil || got != test.want {
			t.Errorf("SafePath(%q) = %q, %v; want %q", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"/../admin", "/server/admin/..", "....", "/Admin", "/bad<script>"} {
		if got, err := SafePath(input); err == nil {
			t.Errorf("SafePath(%q) = %q, nil; want rejection", input, got)
		}
	}
	if _, err := SafePath(strings.Repeat("a", 65)); err != ErrPathTooLong {
		t.Errorf("SafePath(overlong segment) error = %v; want ErrPathTooLong", err)
	}
}

func TestSafeResourcePathPreservesValidFileNames(t *testing.T) {
	for _, input := range []string{"/static/css/main.css", "Report_2024.pdf", "report..pdf"} {
		got, err := SafeResourcePath(input)
		want := strings.Trim(input, "/")
		if err != nil || got != want {
			t.Errorf("SafeResourcePath(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"", "/", "../secret", "a/../secret", ".hidden", `folder\file`, "bad name"} {
		if got, err := SafeResourcePath(input); err == nil {
			t.Errorf("SafeResourcePath(%q) = %q, nil; want rejection", input, got)
		}
	}
	if _, err := SafeResourcePath(strings.Repeat("a", 256)); err != ErrPathTooLong {
		t.Errorf("SafeResourcePath(overlong segment) error = %v; want ErrPathTooLong", err)
	}
}

func TestSafeFilePathStaysWithinItsBase(t *testing.T) {
	base := t.TempDir()
	got, err := SafeFilePath(base, "images/Logo.svg")
	if err != nil || got != filepath.Join(base, "images", "Logo.svg") {
		t.Fatalf("SafeFilePath() = %q, %v", got, err)
	}
	if _, err := SafeFilePath(base, "../outside"); err == nil {
		t.Fatal("SafeFilePath accepted traversal")
	}
	if _, err := SafeFilePath("", "file.txt"); err == nil {
		t.Fatal("SafeFilePath accepted an empty base directory")
	}
}
