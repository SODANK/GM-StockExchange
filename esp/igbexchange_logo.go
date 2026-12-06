package esp

// The Commission's emblem. The in-game browser draws corplogo:<corpID> through the client's
// uix.GetCorpLogo, and for NPC corporations that is uix.tempcorppaths: every NPC corp ID maps to a
// cell of its hand-drawn logo atlas (the SCC is cell 3_4). The Exchange pages therefore wear the
// real SCC emblem for the price of one <img> tag. The corporation is found by its name, so the
// masthead follows whichever row the database calls the Secure Commerce Commission;
// evedb.SCCCorpID is the fallback.

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"time"

	evedb "gurimoon/db"
)

const sccCorpName = "Secure Commerce Commission"

var sccCorpMemo struct {
	sync.Mutex
	id   int64
	name string
	at   time.Time
}

// sccCommission answers the Commission's corporationID and its name as the
// database spells it, memoised for an hour (a corporation does not move).
func sccCommission(ctx context.Context, db *sql.DB) (int64, string) {
	sccCorpMemo.Lock()
	defer sccCorpMemo.Unlock()
	if sccCorpMemo.id != 0 && time.Since(sccCorpMemo.at) < time.Hour {
		return sccCorpMemo.id, sccCorpMemo.name
	}
	id, name := int64(evedb.SCCCorpID), sccCorpName
	if db != nil {
		var gotID int64
		var gotName string
		if err := db.QueryRowContext(ctx, `SELECT corporationID, corporationName FROM corporation
			WHERE corporationName = ? ORDER BY corporationID LIMIT 1`, sccCorpName).Scan(&gotID, &gotName); err == nil && gotID != 0 {
			id, name = gotID, gotName
		}
	}
	sccCorpMemo.id, sccCorpMemo.name, sccCorpMemo.at = id, name, time.Now()
	return id, name
}

// sccEmblem is the Commission's logo at the given size, with its name as the
// hover text.
func (s *NewsServer) sccEmblem(ctx context.Context, size int) string {
	id, name := sccCommission(ctx, s.db)
	return strings.Replace(igbCorpLogo(id, size), "<img ", `<img alt="`+htmlAttrEscape(name)+`" `, 1)
}
