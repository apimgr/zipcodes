package requestid

import (
	"context"
	"testing"
)

func TestContextRequestID(t *testing.T) {
	const value = "550e8400-e29b-41d4-a716-446655440000"
	if got := FromContext(WithContext(context.Background(), value)); got != value {
		t.Fatalf("request ID = %q, want %q", got, value)
	}
	if got := FromContext(context.TODO()); got != "" {
		t.Fatalf("empty context request ID = %q", got)
	}
}
