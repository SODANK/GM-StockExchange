package db

import "context"

// SCCBulletinsPage is RecentSCCBulletins with an offset, for the Exchange's
// Disclosures page: newest first, optionally one corporation's and one kind.
func SCCBulletinsPage(ctx context.Context, db DBTX, corpID int64, kind string, limit, offset int) ([]SCCBulletin, error) {
	q := `SELECT id, at, corpID, kind, text, ticker FROM sccBulletins WHERE 1 = 1`
	var args []any
	if corpID != 0 {
		q += ` AND corpID = ?`
		args = append(args, corpID)
	}
	if kind != "" {
		q += ` AND kind = ?`
		args = append(args, kind)
	}
	q += ` ORDER BY id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, max(offset, 0))
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCBulletin
	for rows.Next() {
		var b SCCBulletin
		var ticker int
		if err := rows.Scan(&b.ID, &b.At, &b.CorpID, &b.Kind, &b.Text, &ticker); err != nil {
			return nil, err
		}
		b.Ticker = ticker != 0
		out = append(out, b)
	}
	return out, rows.Err()
}
