package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// UpdateCheckState is the last successful server release-channel check.
type UpdateCheckState struct {
	Channel        string
	CurrentVersion string
	LatestVersion  string
	Available      bool
	CheckedAt      time.Time
}

// SaveUpdateCheckState replaces the singleton result after a successful check.
func (db *DB) SaveUpdateCheckState(state UpdateCheckState) error {
	return db.SaveUpdateCheckStateContext(context.Background(), state)
}

// SaveUpdateCheckStateContext replaces the singleton result using the supplied context.
func (db *DB) SaveUpdateCheckStateContext(ctx context.Context, state UpdateCheckState) error {
	if db == nil || db.conn == nil {
		return errors.New("database is unavailable")
	}
	if ctx == nil {
		return errors.New("update check context is unavailable")
	}
	state.Channel = strings.TrimSpace(state.Channel)
	state.CurrentVersion = strings.TrimSpace(state.CurrentVersion)
	state.LatestVersion = strings.TrimSpace(state.LatestVersion)
	if state.Channel == "" || state.CurrentVersion == "" || state.LatestVersion == "" || state.CheckedAt.IsZero() {
		return errors.New("update check result is incomplete")
	}
	available := 0
	if state.Available {
		available = 1
	}
	_, err := db.conn.ExecContext(ctx, `INSERT INTO update_check_state(id,channel,current_version,latest_version,available,checked_at)
		VALUES('server',?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET channel=excluded.channel,current_version=excluded.current_version,
		latest_version=excluded.latest_version,available=excluded.available,checked_at=excluded.checked_at`,
		state.Channel, state.CurrentVersion, state.LatestVersion, available, state.CheckedAt.UTC().Unix())
	return err
}

// GetUpdateCheckState returns the last successful check, if one has been recorded.
func (db *DB) GetUpdateCheckState() (UpdateCheckState, bool, error) {
	if db == nil || db.conn == nil {
		return UpdateCheckState{}, false, errors.New("database is unavailable")
	}
	var state UpdateCheckState
	var available int
	var checkedAt int64
	err := db.conn.QueryRow(`SELECT channel,current_version,latest_version,available,checked_at
		FROM update_check_state WHERE id='server'`).Scan(&state.Channel, &state.CurrentVersion, &state.LatestVersion, &available, &checkedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UpdateCheckState{}, false, nil
	}
	if err != nil {
		return UpdateCheckState{}, false, err
	}
	state.Available = available != 0
	state.CheckedAt = time.Unix(checkedAt, 0).UTC()
	return state, true, nil
}
