package database

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"
)

func TestUnixTimestampBoundariesRoundTripThroughJSON(t *testing.T) {
	cases := []struct {
		seconds int64
		want    string
	}{
		{seconds: 2147483647, want: "2038-01-19T03:14:07Z"},
		{seconds: 2147483648, want: "2038-01-19T03:14:08Z"},
		{seconds: 2208988800, want: "2040-01-01T00:00:00Z"},
		{seconds: 253402300799, want: "9999-12-31T23:59:59Z"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			got := unixTime(sql.NullInt64{Int64: tc.seconds, Valid: true})
			if got == nil || got.UTC().Format(time.RFC3339) != tc.want {
				t.Fatalf("unixTime(%d) = %v, want %s", tc.seconds, got, tc.want)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var decoded time.Time
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.UTC().Unix() != tc.seconds {
				t.Fatalf("JSON timestamp %s decoded to Unix %d, want %d", encoded, decoded.UTC().Unix(), tc.seconds)
			}
		})
	}
}
