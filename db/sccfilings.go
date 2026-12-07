package db

// The SCC Exchange: filings, ratings, indices and bulletins. Every hour the SCC files one row
// per listed corporation per day (rewritten each hour), read from core tables so a player
// corporation is filed like a bot-run one. SCCFundamentalsHook lets a module supply richer books;
// the scorecard is SCCScore (sccengine.go).
// See docs/SCC_EXCHANGE.md#filings-ratings-indices.

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// SCCFundamentalsHook is set by a module (rolebots share desk) to replace the core's NAV and
// weekly earnings for a corporation it keeps books for. Called by LoadSCCFundamentals; ok false
// falls back to the core.
var SCCFundamentalsHook func(ctx context.Context, corpID int64) (nav, weeklyEarnings float64, ok bool)

// SCCBuyCapHook is set by a module (rolebots share desk) to cap how many more shares buyerID may
// own of corpID. Called when an order is placed; ok false means no cap.
var SCCBuyCapHook func(ctx context.Context, corpID, buyerID int64) (maxMore int64, ok bool)

// SCCBarredHook is set by a module (rolebots) to say why a corporation may not be listed at all;
// "" is no bar. Called at application, review and each filing pass, which delists a barred
// listing. Nil bars nobody.
var SCCBarredHook func(ctx context.Context, db DBTX, corpID int64) string

// sccCapitalRefTypes are journal lines that move capital, not earnings: donations, shares,
// withdrawals, dividends, market escrow, broker fees and SCC tax. Earnings leave them out.
const sccCapitalRefTypes = "10, 22, 37, 38, 42, 46, 54"

// sccStockHaircut and sccStockTypes value office stock at a liquidity
// discount, bounded to the biggest stacks.
const (
	sccStockHaircut = 0.7
	sccStockTypes   = 150
)

// SCCFundamentals is a corporation's books, as the SCC reads them.
type SCCFundamentals struct {
	CorpID      int64
	Name        string
	Ticker      string
	CEOID       int64
	AllianceID  int64
	Issued      int64
	Treasury    int64
	Outstanding int64
	Wallet      float64
	StockValue  float64
	Obligations float64
	NAV         float64
	// WeeklyEarnings are the last eight whole weeks, oldest first.
	WeeklyEarnings []float64
	Earnings28     float64
	HookEarnings   float64 // the module's weekly figure, when FromHook
	FromHook       bool
	Dividends28    float64
	Members        int
	AvgSec         float64 // the members' average security status (character_.securityRating)
	Joined28       int
	AgeDays        float64
	ISKKilled      float64
	// Barred is why the Commission will not list this corporation at all
	// (SCCBarredHook); "" when it may.
	Barred         string
	ISKLost        float64
	IndustryJobs28 int
	Offices        int
	Outposts       int
	Starbases      int
	ActiveWars     int
	InsiderSell    float64 // fraction, 28d
	CEOChanges     int
}

// BookPS is NAV per outstanding share.
func (f SCCFundamentals) BookPS() float64 {
	if f.Outstanding <= 0 {
		return 0
	}
	return math.Max(0, f.NAV) / float64(f.Outstanding)
}

// WeeklyEarningsNow is the weekly earnings figure valuation uses: the module's when it supplied
// one, else the trailing four weeks' average.
func (f SCCFundamentals) WeeklyEarningsNow() float64 {
	if f.FromHook {
		return f.HookEarnings
	}
	return f.Earnings28 / 4
}

// EPSWeek is weekly earnings per outstanding share.
func (f SCCFundamentals) EPSWeek() float64 {
	if f.Outstanding <= 0 {
		return 0
	}
	return f.WeeklyEarningsNow() / float64(f.Outstanding)
}

// RatingInput is the scorecard's view of these books.
func (f SCCFundamentals) RatingInput() SCCRatingInput {
	weeks := f.WeeklyEarnings
	if f.FromHook && len(weeks) > 0 {
		weeks = append(append([]float64(nil), weeks[:len(weeks)-1]...), f.HookEarnings)
	}
	return SCCRatingInput{NAV: f.NAV, Wallet: f.Wallet, Obligations: f.Obligations, WeeklyEarnings: weeks,
		AgeDays: f.AgeDays, Members: f.Members, ActiveWars: f.ActiveWars, ISKKilled: f.ISKKilled,
		ISKLost: f.ISKLost, InsiderNetSellFrac: f.InsiderSell, CEOChanges: f.CEOChanges}
}

// LoadSCCFundamentals reads a corporation's books from the core tables. Each optional table is
// read on its own and a failure only zeroes its line.
func LoadSCCFundamentals(ctx context.Context, db *sql.DB, corpID int64) (SCCFundamentals, error) {
	f := SCCFundamentals{CorpID: corpID}
	if err := db.QueryRowContext(ctx, `SELECT corporationName, tickerName, ceoID, allianceID, shares, balance
		FROM corporation WHERE corporationID = ?`, corpID).Scan(&f.Name, &f.Ticker, &f.CEOID, &f.AllianceID,
		&f.Issued, &f.Wallet); err != nil {
		return f, fmt.Errorf("LoadSCCFundamentals %d: %w", corpID, err)
	}
	f.Treasury = ShareHolding(ctx, db, corpID, corpID)
	f.Outstanding = f.Issued - f.Treasury
	now := sccNow()

	// Office stock at a liquidity discount.
	if rows, err := db.QueryContext(ctx, `SELECT e.typeID, SUM(e.quantity) q FROM entity e
		JOIN crpoffices o ON o.itemID = e.locationID WHERE o.corporationID = ? AND e.ownerID = ?
		GROUP BY e.typeID ORDER BY q DESC LIMIT ?`, corpID, corpID, sccStockTypes); err == nil {
		qty := map[int64]float64{}
		var ids []int64
		for rows.Next() {
			var t int64
			var q float64
			if rows.Scan(&t, &q) == nil {
				qty[t] = q
				ids = append(ids, t)
			}
		}
		rows.Close()
		if len(ids) > 0 {
			if vals, err := TypeValues(ctx, db, ids); err == nil {
				for t, q := range qty {
					f.StockValue += q * vals[t].Value * sccStockHaircut
				}
			}
		}
	}
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount), 0) FROM bills WHERE debtorID = ? AND paid = 0`,
		corpID).Scan(&f.Obligations)
	f.NAV = f.Wallet + f.StockValue - f.Obligations

	// Eight weeks of operating earnings, capital flows left out.
	f.WeeklyEarnings = make([]float64, 8)
	if rows, err := db.QueryContext(ctx, `SELECT transDate, amount FROM market_journal
		WHERE characterID = ? AND transDate >= ? AND refTypeID NOT IN (`+sccCapitalRefTypes+`)`,
		corpID, sccWin32(now-56*86400)); err == nil {
		for rows.Next() {
			var at int64
			var amt float64
			if rows.Scan(&at, &amt) != nil {
				continue
			}
			age := now - sccFromWin32(at)
			if w := 7 - int(age/(7*86400)); w >= 0 && w < 8 {
				f.WeeklyEarnings[w] += amt
			}
			if age < 28*86400 {
				f.Earnings28 += amt
			}
		}
		rows.Close()
	}
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(-SUM(amount), 0) FROM market_journal
		WHERE characterID = ? AND refTypeID = 38 AND transDate >= ?`, corpID, sccWin32(now-28*86400)).Scan(&f.Dividends28)

	_ = db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(AVG(securityRating), 0) FROM character_
		WHERE corporationID = ? AND accountID > 0`, corpID).Scan(&f.Members, &f.AvgSec)
	var first sql.NullInt64
	_ = db.QueryRowContext(ctx, `SELECT MIN(startDate) FROM chrEmployment WHERE corporationID = ?`, corpID).Scan(&first)
	if first.Valid {
		if t := sccFromWin32(first.Int64); t > 0 {
			f.AgeDays = float64(now-t) / 86400
		}
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT characterID) FROM chrEmployment
		WHERE corporationID = ? AND startDate >= ?`, corpID, sccWin32(now-28*86400)).Scan(&f.Joined28)

	since := now - 28*86400
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(totalValue), 0) FROM killmails
		WHERE victimCorpID = ? AND killTime >= ?`, corpID, since).Scan(&f.ISKLost)
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(k.totalValue), 0) FROM killmails k
		WHERE k.killTime >= ? AND k.killID IN (SELECT a.killID FROM killmail_attackers a WHERE a.corpID = ?)`,
		since, corpID).Scan(&f.ISKKilled)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM ramJobs WHERE ownerID = ? AND completedStatusID = 101`,
		corpID).Scan(&f.IndustryJobs28)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM crpoffices WHERE corporationID = ?`, corpID).Scan(&f.Offices)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM staStations WHERE corporationID = ? AND stationID >= 61000000`,
		corpID).Scan(&f.Outposts)
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM starbase WHERE ownerCorpID = ? AND state IN ('online','reinforced')`,
		corpID).Scan(&f.Starbases)
	party := []any{corpID, corpID}
	if f.AllianceID != 0 {
		party = []any{f.AllianceID, f.AllianceID}
	}
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wars WHERE timeFinished IS NULL
		AND (declaredByID = ? OR againstID = ?)`, party...).Scan(&f.ActiveWars)
	f.InsiderSell = sccInsiderNetSell(ctx, db, corpID, f.CEOID, since)

	if SCCFundamentalsHook != nil {
		if nav, wk, ok := SCCFundamentalsHook(ctx, corpID); ok {
			f.NAV, f.HookEarnings, f.FromHook = nav, wk, true
		}
	}
	if SCCBarredHook != nil {
		f.Barred = SCCBarredHook(ctx, db, corpID)
	}
	return f, nil
}

// sccInsiderNetSell is what the CEO and Directors sold net over the window, as a fraction of
// what they hold now plus what they sold (0 when they bought).
func sccInsiderNetSell(ctx context.Context, db *sql.DB, corpID, ceoID, since int64) float64 {
	insiders := sccInsiderIDs(ctx, db, corpID, ceoID)
	if len(insiders) == 0 {
		return 0
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(insiders)), ",")
	args := []any{corpID, since}
	for _, id := range insiders {
		args = append(args, id)
	}
	var sold, bought int64
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(qty), 0) FROM sccTrades WHERE corpID = ? AND at >= ?
		AND sellerID IN (`+ph+`)`, args...).Scan(&sold)
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(qty), 0) FROM sccTrades WHERE corpID = ? AND at >= ?
		AND buyerID IN (`+ph+`)`, args...).Scan(&bought)
	net := sold - bought
	if net <= 0 {
		return 0
	}
	var held int64
	for _, id := range insiders {
		held += ShareHolding(ctx, db, id, corpID) + EscrowedShares(ctx, db, id, corpID)
	}
	return clamp01(float64(net) / float64(held+net))
}

// sccInsiderIDs is the CEO plus every Director.
func sccInsiderIDs(ctx context.Context, db DBTX, corpID, ceoID int64) []int64 {
	ids := []int64{}
	if ceoID != 0 {
		ids = append(ids, ceoID)
	}
	rows, err := db.QueryContext(ctx, `SELECT c.characterID FROM character_ c
		JOIN chrCorporationRoles r ON r.characterID = c.characterID
		WHERE c.corporationID = ? AND (r.corprole & 1) <> 0`, corpID)
	if err != nil {
		return ids
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil && id != ceoID {
			ids = append(ids, id)
		}
	}
	return ids
}

// ─── filings ────────────────────────────────────────────────────────────────

var sccFilingDDL = []string{
	`sccFilings (
		corpID       BIGINT NOT NULL,
		day          INT NOT NULL,
		at           BIGINT NOT NULL,
		nav          DOUBLE NOT NULL DEFAULT 0,
		wallet       DOUBLE NOT NULL DEFAULT 0,
		obligations  DOUBLE NOT NULL DEFAULT 0,
		stockValue   DOUBLE NOT NULL DEFAULT 0,
		outstanding  BIGINT NOT NULL DEFAULT 0,
		bookPS       DOUBLE NOT NULL DEFAULT 0,
		epsWeek      DOUBLE NOT NULL DEFAULT 0,
		earnings28   DOUBLE NOT NULL DEFAULT 0,
		dividends28  DOUBLE NOT NULL DEFAULT 0,
		members      INT NOT NULL DEFAULT 0,
		joined28     INT NOT NULL DEFAULT 0,
		ageDays      DOUBLE NOT NULL DEFAULT 0,
		iskKilled    DOUBLE NOT NULL DEFAULT 0,
		iskLost      DOUBLE NOT NULL DEFAULT 0,
		industryJobs INT NOT NULL DEFAULT 0,
		offices      INT NOT NULL DEFAULT 0,
		outposts     INT NOT NULL DEFAULT 0,
		starbases    INT NOT NULL DEFAULT 0,
		wars         INT NOT NULL DEFAULT 0,
		insiderSell  DOUBLE NOT NULL DEFAULT 0,
		price        DOUBLE NOT NULL DEFAULT 0,
		marketCap    DOUBLE NOT NULL DEFAULT 0,
		score        DOUBLE NOT NULL DEFAULT 0,
		grade        VARCHAR(4) NOT NULL DEFAULT '',
		risk         DOUBLE NOT NULL DEFAULT 0,
		PRIMARY KEY (corpID, day),
		KEY idx_scc_filings_day (day, corpID)
	) ENGINE=InnoDB`,
	`sccIndex (
		indexID INT NOT NULL,
		day     INT NOT NULL,
		value   DOUBLE NOT NULL,
		cap     DOUBLE NOT NULL DEFAULT 0,
		members INT NOT NULL DEFAULT 0,
		PRIMARY KEY (indexID, day)
	) ENGINE=InnoDB`,
	`sccBulletins (
		id     BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
		at     BIGINT NOT NULL,
		corpID BIGINT NOT NULL DEFAULT 0,
		kind   VARCHAR(16) NOT NULL,
		text   VARCHAR(255) NOT NULL,
		ticker TINYINT NOT NULL DEFAULT 0,
		KEY idx_scc_bulletins_at (at),
		KEY idx_scc_bulletins_corp (corpID, at),
		KEY idx_scc_bulletins_kind (kind, id)
	) ENGINE=InnoDB`,
	`sccStakes (
		holderID BIGINT NOT NULL,
		corpID   BIGINT NOT NULL,
		band     INT NOT NULL,
		PRIMARY KEY (holderID, corpID)
	) ENGINE=InnoDB`,
}

func init() { sccTableDDL = append(sccTableDDL, sccFilingDDL...) }

// SCCFiling is one day's disclosure.
type SCCFiling struct {
	CorpID       int64
	Day          int
	At           int64
	NAV          float64
	Wallet       float64
	Obligations  float64
	StockValue   float64
	Outstanding  int64
	BookPS       float64
	EPSWeek      float64
	Earnings28   float64
	Dividends28  float64
	Members      int
	Joined28     int
	AgeDays      float64
	ISKKilled    float64
	ISKLost      float64
	IndustryJobs int
	Offices      int
	Outposts     int
	Starbases    int
	Wars         int
	InsiderSell  float64
	Price        float64
	MarketCap    float64
	Score        float64
	Grade        string
	Risk         float64
}

// PE is price over annualised EPS (0 when earnings are not positive).
func (f SCCFiling) PE() float64 {
	if f.EPSWeek <= 0 {
		return 0
	}
	return f.Price / (f.EPSWeek * 52)
}

// PB is price over book.
func (f SCCFiling) PB() float64 {
	if f.BookPS <= 0 {
		return 0
	}
	return f.Price / f.BookPS
}

// ROE is annualised earnings over NAV.
func (f SCCFiling) ROE() float64 { return SCCWeeklyROE(f.NAV, f.EPSWeek*float64(f.Outstanding)) }

// Yield is the last 28 days' dividends, annualised, over market cap.
func (f SCCFiling) Yield() float64 {
	if f.MarketCap <= 0 {
		return 0
	}
	return f.Dividends28 * 13 / f.MarketCap
}

// Payout is dividends over earnings, 28 days.
func (f SCCFiling) Payout() float64 {
	if f.Earnings28 <= 0 {
		return 0
	}
	return f.Dividends28 / f.Earnings28
}

const sccFilingCols = `corpID, day, at, nav, wallet, obligations, stockValue, outstanding, bookPS, epsWeek,
	earnings28, dividends28, members, joined28, ageDays, iskKilled, iskLost, industryJobs, offices, outposts,
	starbases, wars, insiderSell, price, marketCap, score, grade, risk`

func scanSCCFiling(row interface{ Scan(...any) error }) (SCCFiling, error) {
	var f SCCFiling
	err := row.Scan(&f.CorpID, &f.Day, &f.At, &f.NAV, &f.Wallet, &f.Obligations, &f.StockValue, &f.Outstanding,
		&f.BookPS, &f.EPSWeek, &f.Earnings28, &f.Dividends28, &f.Members, &f.Joined28, &f.AgeDays, &f.ISKKilled,
		&f.ISKLost, &f.IndustryJobs, &f.Offices, &f.Outposts, &f.Starbases, &f.Wars, &f.InsiderSell, &f.Price,
		&f.MarketCap, &f.Score, &f.Grade, &f.Risk)
	return f, err
}

// BuildSCCFiling turns books and a price into a filing. Pure.
func BuildSCCFiling(fu SCCFundamentals, price float64, now int64) SCCFiling {
	r := SCCScore(fu.RatingInput())
	f := SCCFiling{CorpID: fu.CorpID, Day: SCCDay(now), At: now, NAV: fu.NAV, Wallet: fu.Wallet,
		Obligations: fu.Obligations, StockValue: fu.StockValue, Outstanding: fu.Outstanding, BookPS: fu.BookPS(),
		EPSWeek: fu.EPSWeek(), Earnings28: fu.Earnings28, Dividends28: fu.Dividends28, Members: fu.Members,
		Joined28: fu.Joined28, AgeDays: fu.AgeDays, ISKKilled: fu.ISKKilled, ISKLost: fu.ISKLost,
		IndustryJobs: fu.IndustryJobs28, Offices: fu.Offices, Outposts: fu.Outposts, Starbases: fu.Starbases,
		Wars: fu.ActiveWars, InsiderSell: fu.InsiderSell, Price: price, Score: r.Score, Grade: r.Grade, Risk: r.Risk}
	f.MarketCap = price * float64(fu.Outstanding)
	return f
}

func saveSCCFiling(ctx context.Context, db DBTX, f SCCFiling) error {
	_, err := db.ExecContext(ctx, `REPLACE INTO sccFilings (`+sccFilingCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.CorpID, f.Day, f.At, f.NAV, f.Wallet, f.Obligations, f.StockValue, f.Outstanding, f.BookPS, f.EPSWeek,
		f.Earnings28, f.Dividends28, f.Members, f.Joined28, f.AgeDays, f.ISKKilled, f.ISKLost, f.IndustryJobs,
		f.Offices, f.Outposts, f.Starbases, f.Wars, f.InsiderSell, f.Price, f.MarketCap, f.Score, f.Grade, f.Risk)
	return err
}

// LatestSCCFiling is a corporation's most recent filing.
func LatestSCCFiling(ctx context.Context, db DBTX, corpID int64) (SCCFiling, bool) {
	f, err := scanSCCFiling(db.QueryRowContext(ctx, `SELECT `+sccFilingCols+` FROM sccFilings WHERE corpID = ?
		ORDER BY day DESC LIMIT 1`, corpID))
	return f, err == nil
}

// SCCFilingOn is the filing on or before day.
func SCCFilingOn(ctx context.Context, db DBTX, corpID int64, day int) (SCCFiling, bool) {
	f, err := scanSCCFiling(db.QueryRowContext(ctx, `SELECT `+sccFilingCols+` FROM sccFilings WHERE corpID = ?
		AND day <= ? ORDER BY day DESC LIMIT 1`, corpID, day))
	return f, err == nil
}

// SCCFilingsFrom is a listing's filings from day on, oldest first, led by the last one before it
// (the filing in force on day): a chart's whole range in two reads rather than one a day.
func SCCFilingsFrom(ctx context.Context, db DBTX, corpID int64, day int) ([]SCCFiling, error) {
	var out []SCCFiling
	if f, err := scanSCCFiling(db.QueryRowContext(ctx, `SELECT `+sccFilingCols+` FROM sccFilings WHERE corpID = ?
		AND day < ? ORDER BY day DESC LIMIT 1`, corpID, day)); err == nil {
		out = append(out, f)
	}
	rows, err := db.QueryContext(ctx, `SELECT `+sccFilingCols+` FROM sccFilings WHERE corpID = ? AND day >= ?
		ORDER BY day`, corpID, day)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanSCCFiling(rows)
		if err != nil {
			return out, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SCCPrice is a listing's current price: the last trade, else the reference.
func (l SCCListing) Price() float64 {
	if l.LastPrice > 0 {
		return l.LastPrice
	}
	return l.Reference()
}

// SCCFilingRun is what one filing pass did.
type SCCFilingRun struct {
	Filed       int
	RatingMoves []SCCRatingMove
	Delisted    []SCCDelisting // barred, NAV at or below zero for seven straight filings, or the security floor
	// SecWarned are listings whose members fell to the security floor this pass: their
	// SCCSecGraceSeconds started.
	SecWarned []SCCDelisting
}

// SCCDelisting is one listing a filing pass ended, and why.
type SCCDelisting struct {
	CorpID int64
	Reason string
}

// SCCRatingMove is a grade that changed between two days' filings.
type SCCRatingMove struct {
	CorpID   int64
	From, To string
}

// FileSCCFilings files every listed corporation, rolls the reference price to the prior close,
// recomputes the indices and delists anything insolvent for seven straight filings, or whose
// members averaged at or below the security floor for SCCSecGraceSeconds.
func FileSCCFilings(ctx context.Context, db *sql.DB) (SCCFilingRun, error) {
	var run SCCFilingRun
	now := sccNow()
	rules := LoadSCCRules(ctx, db)
	today := SCCDay(now)
	// The band's reference is the prior day's close.
	if _, err := db.ExecContext(ctx, `UPDATE sccListings l
		JOIN (SELECT c.corpID, c.close FROM sccCandles c
		      JOIN (SELECT corpID, MAX(day) d FROM sccCandles WHERE day < ? GROUP BY corpID) m
		        ON m.corpID = c.corpID AND m.d = c.day) p ON p.corpID = l.corpID
		SET l.refPrice = p.close WHERE l.status = ?`, today, SCCListingListed); err != nil {
		return run, fmt.Errorf("FileSCCFilings reference: %w", err)
	}
	listings, err := ListSCCListings(ctx, db, SCCListingListed)
	if err != nil {
		return run, err
	}
	for _, l := range listings {
		fu, err := LoadSCCFundamentals(ctx, db, l.CorpID)
		if err != nil {
			continue
		}
		if fu.Barred != "" {
			if _, err := DelistCorp(ctx, db, l.CorpID, fu.Barred); err == nil {
				run.Delisted = append(run.Delisted, SCCDelisting{l.CorpID, fu.Barred})
			}
			continue
		}
		if sccSecGrace(ctx, db, rules, l, fu, now, &run) {
			continue
		}
		f := BuildSCCFiling(fu, l.Price(), now)
		if prev, ok := SCCFilingOn(ctx, db, l.CorpID, today-1); ok && prev.Grade != "" && prev.Grade != f.Grade {
			run.RatingMoves = append(run.RatingMoves, SCCRatingMove{l.CorpID, prev.Grade, f.Grade})
		}
		if err := saveSCCFiling(ctx, db, f); err != nil {
			return run, fmt.Errorf("FileSCCFilings save: %w", err)
		}
		run.Filed++
		var insolvent int
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccFilings WHERE corpID = ? AND day > ? AND nav <= 0`,
			l.CorpID, today-7).Scan(&insolvent)
		if insolvent >= 7 {
			const why = "net asset value at or below zero for seven days"
			if _, err := DelistCorp(ctx, db, l.CorpID, why); err == nil {
				run.Delisted = append(run.Delisted, SCCDelisting{l.CorpID, why})
			}
		}
	}
	return run, updateSCCIndices(ctx, db, today)
}

// sccSecGrace runs the security floor's clock on one listing: it starts when the members'
// average first falls to the floor, stops when it recovers, and delists once it has run
// SCCSecGraceSeconds. True when the listing was delisted.
func sccSecGrace(ctx context.Context, db *sql.DB, r SCCRules, l SCCListing, fu SCCFundamentals, now int64,
	run *SCCFilingRun) bool {
	if !SCCSecBreach(fu, r) {
		if l.SecLowSince != 0 {
			_, _ = db.ExecContext(ctx, `UPDATE sccListings SET secLowSince = 0 WHERE corpID = ?`, l.CorpID)
		}
		return false
	}
	if l.SecLowSince == 0 {
		if _, err := db.ExecContext(ctx, `UPDATE sccListings SET secLowSince = ? WHERE corpID = ? AND status = ?`,
			now, l.CorpID, SCCListingListed); err == nil {
			run.SecWarned = append(run.SecWarned, SCCDelisting{l.CorpID,
				fmt.Sprintf("its pilots' average security status is %.2f, at or below %.1f", fu.AvgSec, r.MinAvgSec)})
		}
		return false
	}
	if now-l.SecLowSince < SCCSecGraceSeconds {
		return false
	}
	why := fmt.Sprintf("its pilots' average security status stayed at or below %.1f for 24 hours", r.MinAvgSec)
	if _, err := DelistCorp(ctx, db, l.CorpID, why); err != nil {
		return false
	}
	run.Delisted = append(run.Delisted, SCCDelisting{l.CorpID, why})
	return true
}

// updateSCCIndices chain-links the composite and every sector index: today's value is
// yesterday's times the cap growth of the listings present on both days. Base 1000 on the first
// day an index has members.
func updateSCCIndices(ctx context.Context, db *sql.DB, today int) error {
	caps := func(day int) (map[int64]float64, map[int64]string, error) {
		rows, err := db.QueryContext(ctx, `SELECT f.corpID, f.marketCap, l.sector FROM sccFilings f
			JOIN sccListings l ON l.corpID = f.corpID WHERE f.day = ? AND f.marketCap > 0`, day)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close()
		c, s := map[int64]float64{}, map[int64]string{}
		for rows.Next() {
			var id int64
			var cap float64
			var sec string
			if rows.Scan(&id, &cap, &sec) == nil {
				c[id], s[id] = cap, sec
			}
		}
		return c, s, rows.Err()
	}
	now, sectors, err := caps(today)
	if err != nil {
		return fmt.Errorf("SCC index caps: %w", err)
	}
	var prevDay sql.NullInt64
	_ = db.QueryRowContext(ctx, `SELECT MAX(day) FROM sccFilings WHERE day < ?`, today).Scan(&prevDay)
	prev := map[int64]float64{}
	if prevDay.Valid {
		prev, _, _ = caps(int(prevDay.Int64))
	}
	for idx := 0; idx <= len(SCCSectors); idx++ {
		in := func(id int64) bool { return idx == 0 || SCCSectorIndex(sectors[id]) == idx }
		var total, both, bothPrev float64
		members := 0
		for id, c := range now {
			if !in(id) {
				continue
			}
			total += c
			members++
			if p, ok := prev[id]; ok {
				both += c
				bothPrev += p
			}
		}
		if members == 0 {
			continue
		}
		value := 1000.0
		var last float64
		err := db.QueryRowContext(ctx, `SELECT value FROM sccIndex WHERE indexID = ? AND day < ?
			ORDER BY day DESC LIMIT 1`, idx, today).Scan(&last)
		if err == nil && last > 0 {
			value = last
			if bothPrev > 0 {
				value = last * both / bothPrev
			}
		}
		if _, err := db.ExecContext(ctx, `REPLACE INTO sccIndex (indexID, day, value, cap, members) VALUES (?, ?, ?, ?, ?)`,
			idx, today, value, total, members); err != nil {
			return fmt.Errorf("SCC index save: %w", err)
		}
	}
	return nil
}

// SCCIndexPoint is one day of an index.
type SCCIndexPoint struct {
	Day     int
	Value   float64
	Cap     float64
	Members int
}

// SCCIndexSeries is an index's last n days, oldest first.
func SCCIndexSeries(ctx context.Context, db DBTX, indexID, days int) ([]SCCIndexPoint, error) {
	rows, err := db.QueryContext(ctx, `SELECT day, value, cap, members FROM sccIndex WHERE indexID = ? AND day > ?
		ORDER BY day`, indexID, SCCDay(sccNow())-days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCIndexPoint
	for rows.Next() {
		var p SCCIndexPoint
		if rows.Scan(&p.Day, &p.Value, &p.Cap, &p.Members) == nil {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// ─── candles and trades ─────────────────────────────────────────────────────

// SCCCandle is one day of one listing.
type SCCCandle struct {
	Day                    int
	Open, High, Low, Close float64
	Volume                 int64
	Value                  float64
	Trades                 int
}

// SCCCandles is a listing's last n days of candles, oldest first.
func SCCCandles(ctx context.Context, db DBTX, corpID int64, days int) ([]SCCCandle, error) {
	rows, err := db.QueryContext(ctx, `SELECT day, open, high, low, close, volume, value, trades FROM sccCandles
		WHERE corpID = ? AND day > ? ORDER BY day`, corpID, SCCDay(sccNow())-days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCCandle
	for rows.Next() {
		var c SCCCandle
		if rows.Scan(&c.Day, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume, &c.Value, &c.Trades) == nil {
			out = append(out, c)
		}
	}
	return out, rows.Err()
}

// SCCTrade is one fill, as plain values.
type SCCTrade struct {
	TradeID           int64
	CorpID            int64
	BuyerID, SellerID int64
	Qty               int64
	Price             float64
	Tax               float64
	At                int64
	IsTreasury        bool
}

// RecentSCCTrades lists the latest fills on one book (corpID) or of one
// participant (holderID), newest first.
func RecentSCCTrades(ctx context.Context, db DBTX, corpID, holderID int64, limit int) ([]SCCTrade, error) {
	q := `SELECT tradeID, corpID, buyerID, sellerID, qty, price, tax, at, isTreasury FROM sccTrades WHERE 1=1`
	var args []any
	if corpID != 0 {
		q += ` AND corpID = ?`
		args = append(args, corpID)
	}
	if holderID != 0 {
		q += ` AND (buyerID = ? OR sellerID = ?)`
		args = append(args, holderID, holderID)
	}
	q += ` ORDER BY tradeID DESC LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCTrade
	for rows.Next() {
		var t SCCTrade
		if rows.Scan(&t.TradeID, &t.CorpID, &t.BuyerID, &t.SellerID, &t.Qty, &t.Price, &t.Tax, &t.At, &t.IsTreasury) == nil {
			out = append(out, t)
		}
	}
	return out, rows.Err()
}

// SCCBookLevel is one price level of one side of a book.
type SCCBookLevel struct {
	Price  float64
	Qty    int64
	Orders int
}

// SCCDepth is the book aggregated by price: bids dearest first, asks
// cheapest first, at most n levels each.
func SCCDepth(ctx context.Context, db DBTX, corpID int64, n int) (bids, asks []SCCBookLevel, err error) {
	read := func(isBuy bool, order string) ([]SCCBookLevel, error) {
		rows, err := db.QueryContext(ctx, `SELECT price, SUM(qtyOpen), COUNT(*) FROM sccOrders
			WHERE corpID = ? AND isBuy = ? AND state = 0 AND expiresAt > ? GROUP BY price ORDER BY price `+order+` LIMIT ?`,
			corpID, isBuy, sccNow(), n)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []SCCBookLevel
		for rows.Next() {
			var l SCCBookLevel
			if rows.Scan(&l.Price, &l.Qty, &l.Orders) == nil {
				out = append(out, l)
			}
		}
		return out, rows.Err()
	}
	if bids, err = read(true, "DESC"); err != nil {
		return nil, nil, err
	}
	asks, err = read(false, "ASC")
	return bids, asks, err
}

// SCCPositionRow is one holder's exchange position in one listing.
type SCCPositionRow struct {
	CorpID   int64
	Shares   int64 // bought on the exchange and still held
	Cost     float64
	Realized float64
}

// SCCPositions lists a holder's exchange positions.
func SCCPositions(ctx context.Context, db DBTX, holderID int64) ([]SCCPositionRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT corpID, shares, cost, realized FROM sccPositions WHERE holderID = ?`, holderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCPositionRow
	for rows.Next() {
		var p SCCPositionRow
		if rows.Scan(&p.CorpID, &p.Shares, &p.Cost, &p.Realized) == nil {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// SCCHoldingRow is one stock a holder owns, beneficially.
type SCCHoldingRow struct {
	CorpID    int64
	Free      int64 // on the register
	Escrowed  int64 // behind open asks
	Listed    bool
	LastPrice float64
}

// SCCHoldings lists every corporation a holder owns shares of, free and
// escrowed, with the listing's price where there is one.
func SCCHoldings(ctx context.Context, db DBTX, holderID int64) ([]SCCHoldingRow, error) {
	by := map[int64]*SCCHoldingRow{}
	rows, err := db.QueryContext(ctx, `SELECT corporationID, shares FROM crpcharshares WHERE characterID = ? AND shares > 0
		AND corporationID <> ?`, holderID, holderID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c, n int64
		if rows.Scan(&c, &n) == nil {
			by[c] = &SCCHoldingRow{CorpID: c, Free: n}
		}
	}
	rows.Close()
	if rows, err := db.QueryContext(ctx, `SELECT corpID, SUM(qtyOpen) FROM sccOrders WHERE ownerID = ? AND isBuy = 0
		AND state = 0 GROUP BY corpID`, holderID); err == nil {
		for rows.Next() {
			var c, n int64
			if rows.Scan(&c, &n) == nil {
				if by[c] == nil {
					by[c] = &SCCHoldingRow{CorpID: c}
				}
				by[c].Escrowed = n
			}
		}
		rows.Close()
	}
	out := make([]SCCHoldingRow, 0, len(by))
	for _, h := range by {
		if l, ok, _ := GetSCCListing(ctx, db, h.CorpID); ok {
			h.Listed = l.Status == SCCListingListed
			h.LastPrice = l.Price()
		}
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool {
		return float64(out[i].Free+out[i].Escrowed)*out[i].LastPrice > float64(out[j].Free+out[j].Escrowed)*out[j].LastPrice
	})
	return out, nil
}

// ─── bulletins ──────────────────────────────────────────────────────────────

// Bulletin kinds.
const (
	SCCBulletinIPO      = "ipo"
	SCCBulletinStake    = "stake"
	SCCBulletinInsider  = "insider"
	SCCBulletinDividend = "dividend"
	SCCBulletinDelist   = "delist"
	SCCBulletinRating   = "rating"
	SCCBulletinApply    = "listing"
)

// SCCBulletin is one public notice.
type SCCBulletin struct {
	ID     int64
	At     int64
	CorpID int64
	Kind   string
	Text   string
	Ticker bool
}

// PostSCCBulletin files a public notice. ticker also runs it in the client's news ticker
// (eve_news), capped at newsPerDay.
func PostSCCBulletin(ctx context.Context, db *sql.DB, corpID int64, kind, text string, ticker bool, newsPerDay int) error {
	if len(text) > 255 {
		text = text[:255]
	}
	if ticker && newsPerDay > 0 {
		var today int
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccBulletins WHERE ticker = 1 AND at >= ?`,
			sccNow()-86400).Scan(&today)
		if today >= newsPerDay {
			ticker = false
		}
	} else {
		ticker = false
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sccBulletins (at, corpID, kind, text, ticker) VALUES (?, ?, ?, ?, ?)`,
		sccNow(), corpID, kind, text, ticker); err != nil {
		return fmt.Errorf("PostSCCBulletin: %w", err)
	}
	if ticker {
		_, _ = InsertNews(db, NewsArticle{Date: time.Unix(sccNow(), 0), Title: text, Author: "Secure Commerce Commission",
			Body: text, ShowTicker: true, Published: true})
	}
	return nil
}

// RecentSCCBulletins lists the latest notices (corpID 0 = all), newest first.
func RecentSCCBulletins(ctx context.Context, db DBTX, corpID int64, limit int) ([]SCCBulletin, error) {
	q := `SELECT id, at, corpID, kind, text, ticker FROM sccBulletins`
	var args []any
	if corpID != 0 {
		q += ` WHERE corpID = ?`
		args = append(args, corpID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCBulletin
	for rows.Next() {
		var b SCCBulletin
		if rows.Scan(&b.ID, &b.At, &b.CorpID, &b.Kind, &b.Text, &b.Ticker) == nil {
			out = append(out, b)
		}
	}
	return out, rows.Err()
}

// PurgeSCCBulletins drops notices older than 90 days.
func PurgeSCCBulletins(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM sccBulletins WHERE at < ?`, sccNow()-90*86400)
	return err
}

// sccStakeBands are the beneficial-ownership reporting thresholds, in percent
// of the float.
var sccStakeBands = []int{5, 10, 15, 20}

func sccStakeBand(pct float64) int {
	band := 0
	for _, b := range sccStakeBands {
		if pct >= float64(b) {
			band = b
		}
	}
	return band
}

// SCCDisclose files the notices one exchange operation calls for: a holder crossing a stake band
// (either way) and any trade by the CEO or a Director. Best effort; the trade has already
// committed.
func SCCDisclose(ctx context.Context, db *sql.DB, res *SCCResult, newsPerDay int) {
	if res == nil || len(res.Fills) == 0 {
		return
	}
	corpID := res.CorpID
	fu := struct {
		name, ticker string
		ceo          int64
		issued       int64
	}{}
	_ = db.QueryRowContext(ctx, `SELECT corporationName, tickerName, ceoID, shares FROM corporation WHERE corporationID = ?`,
		corpID).Scan(&fu.name, &fu.ticker, &fu.ceo, &fu.issued)
	float := fu.issued - ShareHolding(ctx, db, corpID, corpID)
	if float <= 0 {
		return
	}
	seen := map[int64]bool{}
	for _, f := range res.Fills {
		for _, h := range []int64{f.BuyerID, f.SellerID} {
			if seen[h] || h == corpID {
				continue
			}
			seen[h] = true
			pct := float64(ShareHolding(ctx, db, h, corpID)+EscrowedShares(ctx, db, h, corpID)) * 100 / float64(float)
			band := sccStakeBand(pct)
			var prev int
			_ = db.QueryRowContext(ctx, `SELECT band FROM sccStakes WHERE holderID = ? AND corpID = ?`, h, corpID).Scan(&prev)
			if band == prev {
				continue
			}
			_, _ = db.ExecContext(ctx, `REPLACE INTO sccStakes (holderID, corpID, band) VALUES (?, ?, ?)`, h, corpID, band)
			who := sccOwnerName(ctx, db, h)
			var text string
			if band > prev {
				text = fmt.Sprintf("%s now holds %.1f%% of %s [%s] (beneficial ownership report)", who, pct, fu.name, fu.ticker)
			} else {
				text = fmt.Sprintf("%s has reduced its stake in %s [%s] to %.1f%%", who, fu.name, fu.ticker, pct)
			}
			_ = PostSCCBulletin(ctx, db, corpID, SCCBulletinStake, text, band >= 10 && band > prev, newsPerDay)
		}
	}
	insiders := map[int64]bool{}
	for _, id := range sccInsiderIDs(ctx, db, corpID, fu.ceo) {
		insiders[id] = true
	}
	type agg struct {
		qty   int64
		value float64
	}
	bought, sold := map[int64]*agg{}, map[int64]*agg{}
	for _, f := range res.Fills {
		for _, side := range []struct {
			id int64
			m  map[int64]*agg
		}{{f.BuyerID, bought}, {f.SellerID, sold}} {
			if insiders[side.id] {
				if side.m[side.id] == nil {
					side.m[side.id] = &agg{}
				}
				side.m[side.id].qty += f.Qty
				side.m[side.id].value += f.Gross
			}
		}
	}
	file := func(m map[int64]*agg, verb string) {
		for id, a := range m {
			role := "Director"
			if id == fu.ceo {
				role = "CEO"
			}
			_ = PostSCCBulletin(ctx, db, corpID, SCCBulletinInsider, fmt.Sprintf("Insider filing: %s (%s) %s %s shares of %s [%s] at %s ISK average",
				sccOwnerName(ctx, db, id), role, verb, sccISK(float64(a.qty)), fu.name, fu.ticker,
				sccISK(a.value/float64(a.qty))), false, newsPerDay)
		}
	}
	file(bought, "bought")
	file(sold, "sold")
}

// sccOwnerName names a pilot or a corporation.
func sccOwnerName(ctx context.Context, db DBTX, id int64) string {
	var n string
	if db.QueryRowContext(ctx, `SELECT characterName FROM character_ WHERE characterID = ?`, id).Scan(&n) == nil && n != "" {
		return n
	}
	if db.QueryRowContext(ctx, `SELECT corporationName FROM corporation WHERE corporationID = ?`, id).Scan(&n) == nil && n != "" {
		return n
	}
	return fmt.Sprintf("#%d", id)
}

// SCCOwnerName is sccOwnerName for other packages.
func SCCOwnerName(ctx context.Context, db DBTX, id int64) string { return sccOwnerName(ctx, db, id) }

// SCCDividendBulletin files a dividend notice for a listed corporation.
func SCCDividendBulletin(ctx context.Context, db *sql.DB, corpID int64, total float64) {
	if l, ok, _ := GetSCCListing(ctx, db, corpID); !ok || l.Status != SCCListingListed {
		return
	}
	var name, ticker string
	var issued int64
	_ = db.QueryRowContext(ctx, `SELECT corporationName, tickerName, shares FROM corporation WHERE corporationID = ?`,
		corpID).Scan(&name, &ticker, &issued)
	out := issued - ShareHolding(ctx, db, corpID, corpID)
	per := ""
	if out > 0 {
		per = fmt.Sprintf(" (%s ISK a share)", sccISK(total/float64(out)))
	}
	r := LoadSCCRules(ctx, db)
	_ = PostSCCBulletin(ctx, db, corpID, SCCBulletinDividend,
		fmt.Sprintf("%s [%s] has paid a dividend of %s ISK%s", name, ticker, sccISK(total), per), true, r.NewsPerDay)
	GoEmitSCCEvent(db, SCCEventInput{CorpID: corpID, Kind: SCCEventDividend, Magnitude: total,
		Text: "has paid a dividend of " + sccISK(total) + " ISK" + per, NoBulletin: true})
}
