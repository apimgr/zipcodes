package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

type BlockType string

const (
	BlockTypeTemporary BlockType = "temporary"
	BlockTypePermanent BlockType = "permanent"
)

type IPBlock struct {
	IP           string     `json:"ip"`
	CIDR         string     `json:"cidr,omitempty"`
	Type         BlockType  `json:"type"`
	Reason       string     `json:"reason"`
	BlockedAt    time.Time  `json:"blocked_at"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	OffenseCount int        `json:"offense_count"`
	AutoBlocked  bool       `json:"auto_blocked"`
}

// AddTemporaryIPBlock persists a temporary block and extends an active block on repeat offenses.
func (db *DB) AddTemporaryIPBlock(address, reason string, blockedAt, expiresAt time.Time) (bool, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.IsValid() || expiresAt.IsZero() || !expiresAt.After(blockedAt) {
		return false, fmt.Errorf("invalid temporary IP block")
	}
	address = ip.Unmap().String()
	created := false
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		var previousExpiry int64
		err := tx.QueryRowContext(ctx, `SELECT expires_at FROM ip_blocks WHERE ip=?`, address).Scan(&previousExpiry)
		if err == nil && previousExpiry > blockedAt.Unix() {
			_, err = tx.ExecContext(ctx, `UPDATE ip_blocks SET reason=?, blocked_at=?, expires_at=MAX(expires_at, ?), offense_count=offense_count+1 WHERE ip=?`, reason, blockedAt.Unix(), expiresAt.Unix(), address)
			return err
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO ip_blocks(ip,reason,blocked_at,expires_at,offense_count,auto_blocked) VALUES(?,?,?,?,1,1) ON CONFLICT(ip) DO UPDATE SET reason=excluded.reason,blocked_at=excluded.blocked_at,expires_at=excluded.expires_at,offense_count=1,auto_blocked=1`, address, reason, blockedAt.Unix(), expiresAt.Unix())
		if err != nil {
			return err
		}
		created = true
		return nil
	})
	return created, err
}

// IsTemporaryIPBlocked checks the persisted temporary block state for one address.
func (db *DB) IsTemporaryIPBlocked(address string, now time.Time) (bool, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false, nil
	}
	var expiresAt int64
	err = db.conn.QueryRowContext(context.Background(), `SELECT expires_at FROM ip_blocks WHERE ip=?`, ip.Unmap().String()).Scan(&expiresAt)
	if err == nil {
		return expiresAt > now.Unix(), nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, err
}

// DeleteTemporaryIPBlock removes one persisted temporary block.
func (db *DB) DeleteTemporaryIPBlock(address string) (bool, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := db.conn.ExecContext(ctx, `DELETE FROM ip_blocks WHERE ip=?`, ip.Unmap().String())
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

// DeleteExpiredIPBlocks removes temporary blocks whose expiry has passed.
func (db *DB) DeleteExpiredIPBlocks(now time.Time) (int64, error) {
	blocks, err := db.CleanupExpiredIPBlocks(now)
	return int64(len(blocks)), err
}

// CleanupExpiredIPBlocks removes expired temporary blocks and returns their audit details.
func (db *DB) CleanupExpiredIPBlocks(now time.Time) ([]IPBlock, error) {
	return db.CleanupExpiredIPBlocksContext(context.Background(), now)
}

// CleanupExpiredIPBlocksContext removes expired blocks under the caller's deadline.
func (db *DB) CleanupExpiredIPBlocksContext(parent context.Context, now time.Time) ([]IPBlock, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	var expired []IPBlock
	err := db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		rows, err := tx.QueryContext(ctx, `SELECT ip,reason,blocked_at,expires_at,offense_count,auto_blocked FROM ip_blocks WHERE expires_at<=? ORDER BY ip`, now.Unix())
		if err != nil {
			return err
		}
		for rows.Next() {
			var block IPBlock
			var blockedAt, expiresAt int64
			var autoBlocked int
			if err := rows.Scan(&block.IP, &block.Reason, &blockedAt, &expiresAt, &block.OffenseCount, &autoBlocked); err != nil {
				_ = rows.Close()
				return err
			}
			block.Type = BlockTypeTemporary
			block.BlockedAt = time.Unix(blockedAt, 0).UTC()
			expiry := time.Unix(expiresAt, 0).UTC()
			block.ExpiresAt = &expiry
			block.AutoBlocked = autoBlocked != 0
			expired = append(expired, block)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM ip_blocks WHERE expires_at<=?`, now.Unix())
		return err
	})
	if err != nil {
		return nil, err
	}
	return expired, nil
}

// ReleaseIPBlocksCoveredBy removes temporary blocks covered by operator allowlist prefixes.
func (db *DB) ReleaseIPBlocksCoveredBy(prefixes []string) ([]IPBlock, error) {
	var networks []netip.Prefix
	for _, value := range prefixes {
		if prefix, err := netip.ParsePrefix(value); err == nil {
			networks = append(networks, prefix.Masked())
		}
	}
	if len(networks) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var released []IPBlock
	err := db.Transaction(ctx, 5*time.Second, func(tx *instrumentedTx) error {
		rows, err := tx.QueryContext(ctx, `SELECT ip,reason,blocked_at,expires_at,offense_count,auto_blocked FROM ip_blocks`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var block IPBlock
			var blockedAt, expiresAt int64
			var autoBlocked int
			if err := rows.Scan(&block.IP, &block.Reason, &blockedAt, &expiresAt, &block.OffenseCount, &autoBlocked); err != nil {
				_ = rows.Close()
				return err
			}
			ip, err := netip.ParseAddr(block.IP)
			if err != nil {
				continue
			}
			matched := false
			for _, prefix := range networks {
				if prefix.Contains(ip.Unmap()) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			block.Type = BlockTypeTemporary
			block.BlockedAt = time.Unix(blockedAt, 0).UTC()
			expiry := time.Unix(expiresAt, 0).UTC()
			block.ExpiresAt = &expiry
			block.AutoBlocked = autoBlocked != 0
			released = append(released, block)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, block := range released {
			if _, err := tx.ExecContext(ctx, `DELETE FROM ip_blocks WHERE ip=?`, block.IP); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return released, nil
}
