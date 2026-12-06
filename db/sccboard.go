package db

// The SCC Exchange board: every listing with its quote, its week and its latest filing, in a
// handful of aggregate reads rather than a query per row. Both the in-game Exchange Floor and
// the admin /scc page read this.

import (
	"context"
	"fmt"
	"sort"
)

// SCCBoardRow is one listing as a quote board shows it.
type SCCBoardRow struct {
	SCCListing
	Name       string
	Ticker     string
	Price      float64
	Change     float64 // fraction vs the reference (prior close)
	MarketCap  float64
	Volume1d   int64
	Volume7d   int64
	Value7d    float64
	Trades7d   int
	OpenOrders int
	Filing     SCCFiling
	HasFiling  bool
}

// ChangePct is Change in percent.
func (r SCCBoardRow) ChangePct() float64 { return r.Change * 100 }

// SectorID is the listing's sector index.
func (r SCCBoardRow) SectorID() int { return SCCSectorIndex(r.Sector) }

// YieldPct, ROEPct and PayoutPct are the filing's ratios in percent.
func (f SCCFiling) YieldPct() float64  { return f.Yield() * 100 }
func (f SCCFiling) ROEPct() float64    { return f.ROE() * 100 }
func (f SCCFiling) PayoutPct() float64 { return f.Payout() * 100 }

// StatusName names a listing status.
func (l SCCListing) StatusName() string {
	switch l.Status {
	case SCCListingApplied:
		return "under review"
	case SCCListingListed:
		return "listed"
	case SCCListingDelisted:
		return "delisted"
	case SCCListingRejected:
		return "rejected"
	}
	return "?"
}

// SCCBoard reads every listing in a status (-1 = all), largest market cap
// first.
func SCCBoard(ctx context.Context, db DBTX, status int) ([]SCCBoardRow, error) {
	q := `SELECT ` + prefixCols("l.", sccListingCols) + `, c.corporationName, c.tickerName
		FROM sccListings l JOIN corporation c ON c.corporationID = l.corpID`
	var args []any
	if status >= 0 {
		q += ` WHERE l.status = ?`
		args = append(args, status)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("SCCBoard: %w", err)
	}
	var out []SCCBoardRow
	idx := map[int64]int{}
	for rows.Next() {
		var r SCCBoardRow
		l := &r.SCCListing
		if err := rows.Scan(&l.CorpID, &l.Status, &l.Sector, &l.AppliedAt, &l.AppliedBy, &l.ListedAt,
			&l.DelistedAt, &l.IPOPrice, &l.RefPrice, &l.LastPrice, &l.LastTradeAt, &l.LastFeeAt, &l.Note,
			&l.HaltUntil, &l.HaltReason, &l.LastHaltAt, &l.SecLowSince,
			&r.Name, &r.Ticker); err != nil {
			rows.Close()
			return nil, err
		}
		r.Price = l.Price()
		if ref := l.Reference(); ref > 0 {
			r.Change = r.Price/ref - 1
		}
		idx[l.CorpID] = len(out)
		out = append(out, r)
	}
	rows.Close()
	if len(out) == 0 {
		return out, nil
	}
	today := SCCDay(sccNow())
	if rows, err := db.QueryContext(ctx, `SELECT corpID, SUM(volume), SUM(value), SUM(trades),
		SUM(IF(day = ?, volume, 0)) FROM sccCandles WHERE day > ? GROUP BY corpID`, today, today-7); err == nil {
		for rows.Next() {
			var id, v, v1 int64
			var val float64
			var tr int
			if rows.Scan(&id, &v, &val, &tr, &v1) == nil {
				if i, ok := idx[id]; ok {
					out[i].Volume7d, out[i].Value7d, out[i].Trades7d, out[i].Volume1d = v, val, tr, v1
				}
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT corpID, COUNT(*) FROM sccOrders WHERE state = 0 GROUP BY corpID`); err == nil {
		for rows.Next() {
			var id int64
			var n int
			if rows.Scan(&id, &n) == nil {
				if i, ok := idx[id]; ok {
					out[i].OpenOrders = n
				}
			}
		}
		rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT `+prefixCols("f.", sccFilingCols)+` FROM sccFilings f
		JOIN (SELECT corpID, MAX(day) d FROM sccFilings GROUP BY corpID) m ON m.corpID = f.corpID AND m.d = f.day`); err == nil {
		for rows.Next() {
			if f, err := scanSCCFiling(rows); err == nil {
				if i, ok := idx[f.CorpID]; ok {
					out[i].Filing, out[i].HasFiling = f, true
					out[i].MarketCap = out[i].Price * float64(f.Outstanding)
				}
			}
		}
		rows.Close()
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Status != out[j].Status {
			return out[i].Status < out[j].Status
		}
		return out[i].MarketCap > out[j].MarketCap
	})
	return out, nil
}

// prefixCols qualifies a comma-separated column list.
func prefixCols(prefix, cols string) string {
	var b []byte
	field := true
	for i := 0; i < len(cols); i++ {
		c := cols[i]
		if field && c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			b = append(b, prefix...)
			field = false
		}
		b = append(b, c)
		if c == ',' {
			field = true
		}
	}
	return string(b)
}

// SCCSummary is the exchange at a glance.
type SCCSummary struct {
	Listed        int
	Applications  int
	Composite     float64
	CompositePrev float64
	TotalCap      float64
	Value24h      float64
	Trades24h     int
	OpenOrders    int
	Accounts      int
	Sink24h       float64
}

// LoadSCCSummary reads the headline numbers.
func LoadSCCSummary(ctx context.Context, db DBTX) SCCSummary {
	var s SCCSummary
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(status = 1), 0), COALESCE(SUM(status = 0), 0) FROM sccListings`).
		Scan(&s.Listed, &s.Applications)
	_ = db.QueryRowContext(ctx, `SELECT value, cap FROM sccIndex WHERE indexID = 0 ORDER BY day DESC LIMIT 1`).
		Scan(&s.Composite, &s.TotalCap)
	_ = db.QueryRowContext(ctx, `SELECT value FROM sccIndex WHERE indexID = 0 ORDER BY day DESC LIMIT 1 OFFSET 1`).
		Scan(&s.CompositePrev)
	since := sccNow() - 86400
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(qty * price), 0), COUNT(*) FROM sccTrades WHERE at >= ?`,
		since).Scan(&s.Value24h, &s.Trades24h)
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(-SUM(amount), 0) FROM market_journal
		WHERE refTypeID IN (46, 54) AND transDate >= ? AND reason LIKE 'SCC%'`, sccWin32(since)).Scan(&s.Sink24h)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccOrders WHERE state = 0`).Scan(&s.OpenOrders)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccAccounts`).Scan(&s.Accounts)
	return s
}

// ForceSCCApplication files an application on the admin's behalf without the
// fee, backdated so the next review takes it at once.
func ForceSCCApplication(ctx context.Context, db DBTX, corpID int64, sector string) error {
	if SCCSectorIndex(sector) == 0 {
		return ErrSCCBadSector
	}
	if l, ok, err := GetSCCListing(ctx, db, corpID); err != nil {
		return err
	} else if ok && l.Status == SCCListingListed {
		return ErrSCCAlreadyListed
	}
	_, err := db.ExecContext(ctx, `INSERT INTO sccListings (corpID, status, sector, appliedAt, appliedBy, note)
		VALUES (?, ?, ?, ?, 0, 'filed by the SCC') ON DUPLICATE KEY UPDATE status = VALUES(status),
		sector = VALUES(sector), appliedAt = VALUES(appliedAt), appliedBy = 0, note = VALUES(note)`,
		corpID, SCCListingApplied, SCCSectors[SCCSectorIndex(sector)-1], sccNow()-86400*365)
	return err
}
