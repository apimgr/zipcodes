package update

import (
	"reflect"
	"testing"
)

func TestStripManualUpdateCommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "update subcommand",
			args: []string{"--update", "rollback", "--config", "/etc/zipcodes"},
			want: []string{"--config", "/etc/zipcodes"},
		},
		{
			name: "update default preserves following flags",
			args: []string{"--update", "--config", "/etc/zipcodes"},
			want: []string{"--config", "/etc/zipcodes"},
		},
		{
			name: "update equals",
			args: []string{"--update=rollback", "--port", "8080"},
			want: []string{"--port", "8080"},
		},
		{
			name: "maintenance update subcommand",
			args: []string{"--maintenance", "update", "rollback", "--data", "/var/lib/zipcodes"},
			want: []string{"--data", "/var/lib/zipcodes"},
		},
		{
			name: "maintenance update default preserves following flags",
			args: []string{"--maintenance", "update", "--config", "/etc/zipcodes"},
			want: []string{"--config", "/etc/zipcodes"},
		},
		{
			name: "maintenance update equals",
			args: []string{"--maintenance=update", "rollback", "--logs", "/var/log/zipcodes"},
			want: []string{"--logs", "/var/log/zipcodes"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := stripManualUpdateCommand(test.args); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("stripManualUpdateCommand(%q) = %q, want %q", test.args, got, test.want)
			}
		})
	}
}
