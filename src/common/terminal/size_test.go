package terminal

import "testing"

func TestForDimensionsUsesDocumentedModes(t *testing.T) {
	for _, test := range []struct {
		name string
		cols int
		rows int
		want SizeMode
	}{
		{name: "micro columns", cols: 39, rows: 24, want: SizeModeMicro},
		{name: "micro rows", cols: 80, rows: 9, want: SizeModeMicro},
		{name: "minimal", cols: 40, rows: 15, want: SizeModeMinimal},
		{name: "compact", cols: 60, rows: 20, want: SizeModeCompact},
		{name: "standard", cols: 80, rows: 24, want: SizeModeStandard},
		{name: "wide", cols: 120, rows: 40, want: SizeModeWide},
		{name: "ultrawide", cols: 200, rows: 60, want: SizeModeUltrawide},
		{name: "massive", cols: 400, rows: 80, want: SizeModeMassive},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ForDimensions(test.cols, test.rows).Mode; got != test.want {
				t.Fatalf("ForDimensions(%d, %d).Mode = %v, want %v", test.cols, test.rows, got, test.want)
			}
		})
	}
}

func TestForDimensionsUsesSafeDefaults(t *testing.T) {
	got := ForDimensions(0, 0)
	if got.Cols != 80 || got.Rows != 24 || got.Mode != SizeModeStandard {
		t.Fatalf("ForDimensions(0, 0) = %#v", got)
	}
}
