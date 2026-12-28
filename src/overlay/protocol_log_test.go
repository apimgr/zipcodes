package overlay

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/apimgr/zipcodes/src/logging"
)

func TestProtocolLogWriterRoutesCompleteAndFinalLines(t *testing.T) {
	directory := t.TempDir()
	manager, err := logging.Configure(directory, logging.Config{Files: map[string]logging.FileConfig{
		"protocol.i2p.daemon": {Filename: "i2pd.log", Format: "text", Enabled: true, Rotate: "never", Keep: "none"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })

	writer := newProtocolLogWriter("protocol.i2p.daemon")
	if _, err := writer.Write([]byte("first line\npartial")); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte(" final")); err != nil {
		t.Fatal(err)
	}
	writer.Flush()
	contents, err := os.ReadFile(filepath.Join(directory, "i2pd.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(contents), "first line\npartial final\n"; got != want {
		t.Fatalf("protocol log contents = %q, want %q", got, want)
	}
}
