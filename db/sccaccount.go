package db

// SCC brokerage accounts are retired. They were how a pilot proved, in the in-game browser, that
// an order was theirs; trading and listing now happen at the station desk, where the session is
// the pilot's identity. The table stays, because the server keeps every scc* table and an older
// build still reads it, and its alertEvents column still says which of the old account holders
// take material-event letters (SCCEventLetterRecipients).

import "context"

var sccAccountDDL = `sccAccounts (
	charID     BIGINT NOT NULL PRIMARY KEY,
	keyHash    CHAR(64) NOT NULL,
	issuedAt   BIGINT NOT NULL,
	lastUsedAt BIGINT NOT NULL DEFAULT 0,
	failCount  INT NOT NULL DEFAULT 0,
	failAt     BIGINT NOT NULL DEFAULT 0,
	alertEvents TINYINT NOT NULL DEFAULT 1
) ENGINE=InnoDB`

func init() { sccTableDDL = append(sccTableDDL, sccAccountDDL) }

// HasSCCAccount reports whether a pilot opened a brokerage account before they were retired.
// Bots never had one, so the stop letters go only to the pilots who armed stops in the browser.
func HasSCCAccount(ctx context.Context, db DBTX, charID int64) bool {
	var n int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccAccounts WHERE charID = ?`, charID).Scan(&n)
	return n > 0
}
