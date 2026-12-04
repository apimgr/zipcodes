package server

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/apimgr/zipcodes/src/common/i18n"
)

// MarshalJSON writes core counters first, followed by registered project
// counters in their registration order.
func (stats healthStats) MarshalJSON() ([]byte, error) {
	var output bytes.Buffer
	output.WriteByte('{')
	fields := []struct {
		key   string
		value int64
	}{
		{"requests_total", stats.RequestsTotal},
		{"requests_24h", stats.Requests24h},
		{"active_connections", int64(stats.ActiveConns)},
	}
	for _, stat := range stats.ProjectStats {
		fields = append(fields, struct {
			key   string
			value int64
		}{stat.Key, stat.Value})
	}
	for index, field := range fields {
		if index != 0 {
			output.WriteByte(',')
		}
		key, err := json.Marshal(field.key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(field.value)
		if err != nil {
			return nil, err
		}
		output.Write(key)
		output.WriteByte(':')
		output.Write(value)
	}
	output.WriteByte('}')
	return output.Bytes(), nil
}

// MarshalJSON preserves the canonical core-check order followed by registered
// dataset checks in registration order.
func (checks healthChecks) MarshalJSON() ([]byte, error) {
	var output bytes.Buffer
	output.WriteByte('{')
	fields := []struct {
		key string
		val string
	}{
		{"database", checks.Database},
		{"cache", checks.Cache},
		{"disk", checks.Disk},
		{"scheduler", checks.Scheduler},
	}
	if checks.Tor != "" {
		fields = append(fields, struct{ key, val string }{"tor", checks.Tor})
	}
	if checks.I2P != "" {
		fields = append(fields, struct{ key, val string }{"i2p", checks.I2P})
	}
	fields = append(fields, struct{ key, val string }{"data_zipcodes", checks.Zipcodes})
	for _, dataset := range checks.Datasets {
		fields = append(fields, struct{ key, val string }{dataset.Key, dataset.Status})
	}
	for index, field := range fields {
		if index != 0 {
			output.WriteByte(',')
		}
		key, err := json.Marshal(field.key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(field.val)
		if err != nil {
			return nil, err
		}
		output.Write(key)
		output.WriteByte(':')
		output.Write(value)
	}
	output.WriteByte('}')
	return output.Bytes(), nil
}

func writeHealthJSON(w http.ResponseWriter, r *http.Request, status int, response healthResponse) {
	encoded, err := json.MarshalIndent(response, "", "  ")
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		http.Error(w, i18n.T(i18n.FromContext(r.Context()), "errors.service_unavailable", nil), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(encoded, '\n'))
}
