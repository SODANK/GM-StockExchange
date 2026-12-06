package db

// The station desk's watchlist: the stocks a pilot starred, pinned at the top of the desk's
// tree. Kept here rather than in the client, since the desk writes no client settings.

import (
	"context"
	"errors"
	"fmt"
)

// SCCWatchMax is how many stocks one pilot may star.
const SCCWatchMax = 50

// ErrSCCWatchFull refuses a star past SCCWatchMax.
var ErrSCCWatchFull = errors.New("the watchlist is full")

func init() {
	sccTableDDL = append(sccTableDDL, `sccWatch (
		charID  BIGINT NOT NULL,
		corpID  BIGINT NOT NULL,
		addedAt BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (charID, corpID)
	) ENGINE=InnoDB`)
}

// SCCWatchList is the corporations charID starred, oldest first.
func SCCWatchList(ctx context.Context, db DBTX, charID int64) ([]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT corpID FROM sccWatch WHERE charID = ? ORDER BY addedAt, corpID`, charID)
	if err != nil {
		return nil, fmt.Errorf("SCCWatchList: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// SCCSetWatch stars (on) or unstars a corporation for charID. Starring one already starred is
// no change.
func SCCSetWatch(ctx context.Context, db DBTX, charID, corpID int64, on bool) error {
	if !on {
		_, err := db.ExecContext(ctx, `DELETE FROM sccWatch WHERE charID = ? AND corpID = ?`, charID, corpID)
		return err
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccWatch WHERE charID = ?`, charID).Scan(&n); err != nil {
		return fmt.Errorf("SCCSetWatch: %w", err)
	}
	var have int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccWatch WHERE charID = ? AND corpID = ?`, charID, corpID).Scan(&have)
	if have > 0 {
		return nil
	}
	if n >= SCCWatchMax {
		return ErrSCCWatchFull
	}
	_, err := db.ExecContext(ctx, `INSERT IGNORE INTO sccWatch (charID, corpID, addedAt) VALUES (?, ?, ?)`,
		charID, corpID, sccNow())
	return err
}
