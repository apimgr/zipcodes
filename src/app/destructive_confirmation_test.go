package app

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestConfirmDestructiveOperationRequiresExactValue(t *testing.T) {
	var prompt bytes.Buffer
	if err := confirmDestructiveOperation(strings.NewReader("owner-1\n"), &prompt, "en", "cli.data_delete_prompt", "owner-1", false, true); err != nil {
		t.Fatalf("matching confirmation error = %v", err)
	}
	if !strings.Contains(prompt.String(), "owner-1") {
		t.Fatalf("confirmation prompt = %q", prompt.String())
	}
	if err := confirmDestructiveOperation(strings.NewReader("owner-2\n"), &bytes.Buffer{}, "en", "cli.data_delete_prompt", "owner-1", false, true); err == nil || err.Error() != "The confirmation did not match; nothing was changed." {
		t.Fatalf("mismatched confirmation error = %v", err)
	}
	if err := confirmDestructiveOperation(strings.NewReader(""), &bytes.Buffer{}, "en", "cli.data_delete_prompt", "owner-1", false, false); !errors.Is(err, errConfirmationRequired) {
		t.Fatalf("noninteractive confirmation error = %v", err)
	}
	if err := confirmDestructiveOperation(nil, nil, "en", "cli.data_delete_prompt", "owner-1", true, false); err != nil {
		t.Fatalf("--yes confirmation error = %v", err)
	}
}
