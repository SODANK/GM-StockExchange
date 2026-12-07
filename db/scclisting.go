package db

// The SCC Exchange listings: application, review, approval, the weekly listing fee and
// delisting. Delisting ends the market, not the ownership: every order is cancelled and
// refunded and the register is left alone. See docs/SCC_EXCHANGE.md#listing.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// The sectors a listing files under. A sector's index ID is its position + 1 and is stored in
// sccIndex, so new sectors are appended, never inserted.
var SCCSectors = []string{"Mining", "Industry", "Commerce", "Security", "Logistics", "Research"}

// SCCSectorIndex is a sector's index ID (the composite is 0).
func SCCSectorIndex(sector string) int {
	for i, s := range SCCSectors {
		if strings.EqualFold(s, sector) {
			return i + 1
		}
	}
	return 0
}

// server_settings keys for listings and the exchange's dials.
const (
	SettingSCCEnabled       = "scc.enabled"
	SettingSCCBotsEnabled   = "scc.botsEnabled"
	SettingSCCBotMakers     = "scc.botMakers"
	SettingSCCReviewMinutes = "scc.reviewMinutes"
	SettingSCCListingFee    = "scc.listingFee"
	SettingSCCWeeklyFee     = "scc.weeklyFee"
	SettingSCCGraceDays     = "scc.graceDays"
	SettingSCCMinAgeDays    = "scc.minAgeDays"
	SettingSCCMinMembers    = "scc.minMembers"
	SettingSCCMinNAV        = "scc.minNAV"
	SettingSCCMinAvgSec     = "scc.minAvgSec"
	SettingSCCNewsPerDay    = "scc.newsPerDay"
	SettingSCCBootstrapped  = "scc.bootstrapped"
	// The station desk's poll rates: how often every open panel asks for the live tape and for
	// the board. A crowded server raises them to slow every desk at once, with no new patch.
	SettingSCCDeskLiveMs  = "scc.deskLiveMs"
	SettingSCCDeskBoardMs = "scc.deskBoardMs"
	// SettingSCCMaxOrdersPerOwner caps the orders one owner may have waiting on the book.
	SettingSCCMaxOrdersPerOwner = "scc.maxOrdersPerOwner"
)

// SCCRules is every listing dial, read from server_settings.
type SCCRules struct {
	Enabled       bool
	BotsEnabled   bool
	BotMakers     int
	ReviewMinutes float64
	ListingFee    float64
	WeeklyFee     float64
	GraceDays     float64
	MinAgeDays    float64
	MinMembers    int
	MinNAV        float64
	// MinAvgSec is the floor on the members' average security status: a corporation at or below
	// it cannot list, and a listed one that stays there for SCCSecGraceSeconds is delisted.
	MinAvgSec  float64
	NewsPerDay int
	// DeskLiveMs and DeskBoardMs are the station desk's poll rates, in milliseconds.
	DeskLiveMs, DeskBoardMs int
	// MaxOrdersPerOwner is how many orders one owner may have waiting on the book at once, across
	// every listing (0 = no cap). The admin's own orders and the treasury's are not counted.
	MaxOrdersPerOwner int
	// Events are the material-event and halt dials (sccevents.go).
	Events SCCEventRules
	// Stops are the stop-order and alert dials (sccstops.go).
	Stops SCCStopRules
	SCCConfig
}

// DefaultSCCRules is the shipped schedule. The listing thresholds are sized to a roster of
// small bot corporations (see docs/SCC_EXCHANGE.md#listing).
func DefaultSCCRules() SCCRules {
	return SCCRules{Enabled: true, BotsEnabled: true, BotMakers: 40, ReviewMinutes: 10,
		ListingFee: 250e3, WeeklyFee: 50e3, GraceDays: 3, MinAgeDays: 1, MinMembers: 3, MinNAV: 1e6,
		MinAvgSec: -5, NewsPerDay: 0, DeskLiveMs: 3000, DeskBoardMs: 12000, MaxOrdersPerOwner: SCCMaxOrdersPerOwnerDefault,
		Events: DefaultSCCEventRules(), Stops: DefaultSCCStopRules(), SCCConfig: DefaultSCCConfig()}
}

// LoadSCCRules reads every dial; anything missing or malformed keeps its default.
func LoadSCCRules(ctx context.Context, db *sql.DB) SCCRules {
	r := DefaultSCCRules()
	r.SCCConfig = LoadSCCConfig(ctx, db)
	get := func(key string) (string, bool) {
		v, ok, err := GetServerSetting(ctx, db, key)
		return strings.TrimSpace(v), ok && err == nil && strings.TrimSpace(v) != ""
	}
	num := func(key string, dst *float64, lo, hi float64) {
		if v, ok := get(key); ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f >= lo && f <= hi {
				*dst = f
			}
		}
	}
	flag := func(key string, dst *bool) {
		if v, ok := get(key); ok {
			*dst = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
		}
	}
	flag(SettingSCCEnabled, &r.Enabled)
	flag(SettingSCCBotsEnabled, &r.BotsEnabled)
	makers, members, news := float64(r.BotMakers), float64(r.MinMembers), float64(r.NewsPerDay)
	num(SettingSCCBotMakers, &makers, 0, 1000)
	num(SettingSCCMinMembers, &members, 0, 10000)
	num(SettingSCCNewsPerDay, &news, 0, 100)
	r.BotMakers, r.MinMembers, r.NewsPerDay = int(makers), int(members), int(news)
	live, board, maxOrders := float64(r.DeskLiveMs), float64(r.DeskBoardMs), float64(r.MaxOrdersPerOwner)
	num(SettingSCCDeskLiveMs, &live, 1000, 60000)
	num(SettingSCCDeskBoardMs, &board, 3000, 600000)
	num(SettingSCCMaxOrdersPerOwner, &maxOrders, 0, 100000)
	r.DeskLiveMs, r.DeskBoardMs, r.MaxOrdersPerOwner = int(live), int(board), int(maxOrders)
	num(SettingSCCReviewMinutes, &r.ReviewMinutes, 0, 60*24*30)
	num(SettingSCCListingFee, &r.ListingFee, 0, 1e13)
	num(SettingSCCWeeklyFee, &r.WeeklyFee, 0, 1e13)
	num(SettingSCCGraceDays, &r.GraceDays, 0, 365)
	num(SettingSCCMinAgeDays, &r.MinAgeDays, 0, 3650)
	num(SettingSCCMinNAV, &r.MinNAV, 0, 1e15)
	num(SettingSCCMinAvgSec, &r.MinAvgSec, -10, 10)
	loadSCCEventRules(ctx, db, &r.Events)
	loadSCCStopRules(ctx, db, &r.Stops)
	return r
}

// Relaxed is these rules with every listing threshold removed. The security floor stays: it is
// a bar, like SCCBarredHook, not a threshold the admin waives.
func (r SCCRules) Relaxed() SCCRules {
	r.MinAgeDays, r.MinMembers, r.MinNAV = 0, 0, 0
	return r
}

func sccISK(v float64) string { return iskWhole(v) }

// SCCEnabled is the exchange's master switch (default on).
func SCCEnabled(ctx context.Context, db *sql.DB) bool {
	v, ok, err := GetServerSetting(ctx, db, SettingSCCEnabled)
	if err != nil || !ok || strings.TrimSpace(v) == "" {
		return true
	}
	v = strings.TrimSpace(v)
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
}

// Listing refusals.
var (
	ErrSCCAlreadyListed = errors.New("the corporation is already listed or has an application under review")
	ErrSCCBadSector     = errors.New("pick one of the SCC sectors: " + strings.Join(SCCSectors, ", "))
	ErrSCCNotPlayerCorp = errors.New("only player corporations can be listed")
)

// SCCIneligibleError lists every threshold a corporation misses.
type SCCIneligibleError struct{ Reasons []string }

func (e *SCCIneligibleError) Error() string {
	return "the SCC cannot list this corporation: " + strings.Join(e.Reasons, "; ")
}

// SCCSecGraceSeconds is how long a listed corporation's members may average at or below the
// security floor before the filing pass delists it.
const SCCSecGraceSeconds = 24 * 3600

// SCCSecBreach reports whether a corporation's members average at or below the security floor.
// A corporation with no counted members has no average and does not breach. Pure.
func SCCSecBreach(f SCCFundamentals, r SCCRules) bool {
	return f.Members > 0 && f.AvgSec <= r.MinAvgSec
}

// SCCCheck is one listing requirement against a corporation's books: what it needs, what it
// has, and the refusal's wording when it fails. Both front ends show these rows.
type SCCCheck struct {
	Label, Need, Have string
	OK                bool
	Reason            string
}

// SCCListingChecks is every listing threshold against a corporation's fundamentals, in the
// order the listing page shows them. Barred is not a row: SCCEligibility puts it first. Pure.
func SCCListingChecks(f SCCFundamentals, r SCCRules) []SCCCheck {
	avg := "none"
	if f.Members > 0 {
		avg = fmt.Sprintf("%.2f", f.AvgSec)
	}
	return []SCCCheck{
		{"Age", fmt.Sprintf("%.0f day(s)", r.MinAgeDays), fmt.Sprintf("%.1f days", f.AgeDays),
			f.AgeDays >= r.MinAgeDays, fmt.Sprintf("it must be at least %.0f day(s) old", r.MinAgeDays)},
		{"Pilots", fmt.Sprintf("%d", r.MinMembers), fmt.Sprintf("%d", f.Members), f.Members >= r.MinMembers,
			fmt.Sprintf("it needs at least %d pilots (has %d)", r.MinMembers, f.Members)},
		{"Net asset value", sccISK(r.MinNAV) + " ISK", sccISK(f.NAV) + " ISK", f.NAV >= r.MinNAV,
			fmt.Sprintf("its assessed net asset value must be at least %s ISK (is %s)", sccISK(r.MinNAV), sccISK(f.NAV))},
		{"Shares outside the treasury", "1", fmt.Sprintf("%d", f.Outstanding), f.Outstanding > 0,
			"it has no shares outside its treasury, so there is nothing to trade"},
		{"Average pilot security status", fmt.Sprintf("above %.1f", r.MinAvgSec), avg, !SCCSecBreach(f, r),
			fmt.Sprintf("its pilots' average security status must be above %.1f (is %s)", r.MinAvgSec, avg)},
	}
}

// SCCEligibility checks the listing thresholds against a corporation's
// fundamentals. Pure.
func SCCEligibility(f SCCFundamentals, r SCCRules) []string {
	var why []string
	if f.Barred != "" {
		why = append(why, f.Barred)
	}
	for _, c := range SCCListingChecks(f, r) {
		if !c.OK {
			why = append(why, c.Reason)
		}
	}
	return why
}

// IsSCCPlayerCorp reports whether corpID is a player corporation.
func IsSCCPlayerCorp(ctx context.Context, db DBTX, corpID int64) bool {
	var n int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM corporation c WHERE c.corporationID = ? AND c.deleted = 0
		AND NOT EXISTS (SELECT 1 FROM crpNPCCorporations n WHERE n.corporationID = c.corporationID)`, corpID).Scan(&n)
	return n > 0
}

// SCCCanManageListing is the role gate on applying and on treasury orders: the CEO or a
// Director, read from the database and never from anything the client sends.
func SCCCanManageListing(ctx context.Context, db DBTX, charID, corpID int64) bool {
	var ceo, memberOf int64
	_ = db.QueryRowContext(ctx, `SELECT ceoID FROM corporation WHERE corporationID = ?`, corpID).Scan(&ceo)
	if ceo != 0 && ceo == charID {
		return true
	}
	_ = db.QueryRowContext(ctx, `SELECT corporationID FROM character_ WHERE characterID = ?`, charID).Scan(&memberOf)
	if memberOf != corpID {
		return false
	}
	var role uint64
	_ = db.QueryRowContext(ctx, `SELECT corprole FROM chrCorporationRoles WHERE characterID = ?`, charID).Scan(&role)
	return role&1 != 0 // corp.RoleDirector
}

// ApplyForListing files an application and charges the listing fee from the
// corporation's wallet, in one transaction. The caller has checked the role.
func ApplyForListing(ctx context.Context, db *sql.DB, r SCCRules, corpID, byChar int64, sector string) error {
	if !IsSCCPlayerCorp(ctx, db, corpID) {
		return ErrSCCNotPlayerCorp
	}
	if SCCSectorIndex(sector) == 0 {
		return ErrSCCBadSector
	}
	sector = SCCSectors[SCCSectorIndex(sector)-1]
	if l, ok, err := GetSCCListing(ctx, db, corpID); err != nil {
		return err
	} else if ok && (l.Status == SCCListingListed || l.Status == SCCListingApplied) {
		return ErrSCCAlreadyListed
	}
	f, err := LoadSCCFundamentals(ctx, db, corpID)
	if err != nil {
		return err
	}
	if why := SCCEligibility(f, r); len(why) > 0 {
		return &SCCIneligibleError{why}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if r.ListingFee > 0 {
		if err := sccWalletTx(ctx, tx, nil, corpID, -r.ListingFee, RefBrokerFee, corpID, SCCCorpID, corpID,
			"SCC listing fee"); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sccListings (corpID, status, sector, appliedAt, appliedBy, note)
		VALUES (?, ?, ?, ?, ?, '')
		ON DUPLICATE KEY UPDATE status = VALUES(status), sector = VALUES(sector), appliedAt = VALUES(appliedAt),
			appliedBy = VALUES(appliedBy), note = '', secLowSince = 0`,
		corpID, SCCListingApplied, sector, sccNow(), byChar); err != nil {
		return fmt.Errorf("ApplyForListing: %w", err)
	}
	return tx.Commit()
}

// ReclassifySCCListing moves a listed corporation to another sector. There is no fee or review
// and the listing is unchanged. The indices chain-link on each member's own cap growth
// (updateSCCIndices), so a move shifts neither sector. Returns the old sector and whether
// anything changed.
func ReclassifySCCListing(ctx context.Context, db DBTX, corpID int64, sector string) (string, bool, error) {
	idx := SCCSectorIndex(sector)
	if idx == 0 {
		return "", false, ErrSCCBadSector
	}
	sector = SCCSectors[idx-1]
	l, ok, err := GetSCCListing(ctx, db, corpID)
	if err != nil || !ok || l.Status != SCCListingListed || l.Sector == sector {
		return l.Sector, false, err
	}
	res, err := db.ExecContext(ctx, `UPDATE sccListings SET sector = ? WHERE corpID = ? AND status = ? AND sector = ?`,
		sector, corpID, SCCListingListed, l.Sector)
	if err != nil {
		return l.Sector, false, fmt.Errorf("ReclassifySCCListing: %w", err)
	}
	n, _ := res.RowsAffected()
	return l.Sector, n == 1, nil
}

// DueSCCReviews lists applications whose review period has run.
func DueSCCReviews(ctx context.Context, db *sql.DB, r SCCRules) ([]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT corpID FROM sccListings WHERE status = ? AND appliedAt <= ?
		ORDER BY appliedAt`, SCCListingApplied, sccNow()-int64(r.ReviewMinutes*60))
	if err != nil {
		return nil, fmt.Errorf("DueSCCReviews: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// SCCReviewOutcome is what a review decided.
type SCCReviewOutcome struct {
	CorpID   int64
	Approved bool
	Reasons  []string // on a rejection
	Listing  SCCListing
	Fund     SCCFundamentals
}

// ReviewListing approves an application that still meets the thresholds, pricing its IPO, or
// rejects it and refunds the fee. The admin's "skip thresholds" passes Relaxed rules, which do
// not affect IPO pricing.
func ReviewListing(ctx context.Context, db *sql.DB, r SCCRules, corpID int64) (SCCReviewOutcome, error) {
	out := SCCReviewOutcome{CorpID: corpID}
	l, ok, err := GetSCCListing(ctx, db, corpID)
	if err != nil {
		return out, err
	}
	if !ok || l.Status != SCCListingApplied {
		return out, fmt.Errorf("corporation %d has no application under review", corpID)
	}
	f, err := LoadSCCFundamentals(ctx, db, corpID)
	if err != nil {
		return out, err
	}
	out.Fund = f
	if why := SCCEligibility(f, r); len(why) > 0 {
		out.Reasons = why
		return out, RejectListing(ctx, db, r, corpID, strings.Join(why, "; "))
	}
	book := f.BookPS()
	fair := book + math.Max(0, f.EPSWeek())*16
	ipo := SCCIPOPrice(book, fair)
	now := sccNow()
	if _, err := db.ExecContext(ctx, `UPDATE sccListings SET status = ?, listedAt = ?, ipoPrice = ?, refPrice = ?,
		lastPrice = 0, lastTradeAt = 0, lastFeeAt = ?, delistedAt = 0, note = '', secLowSince = 0
		WHERE corpID = ? AND status = ?`,
		SCCListingListed, now, ipo, ipo, now, corpID, SCCListingApplied); err != nil {
		return out, fmt.Errorf("ReviewListing: %w", err)
	}
	out.Approved = true
	out.Listing, _, err = GetSCCListing(ctx, db, corpID)
	return out, err
}

// RejectListing turns an application down and refunds the listing fee.
func RejectListing(ctx context.Context, db *sql.DB, r SCCRules, corpID int64, reason string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// An application the SCC filed itself (force-list) paid no fee, so none is refunded.
	var appliedBy int64
	_ = tx.QueryRowContext(ctx, `SELECT appliedBy FROM sccListings WHERE corpID = ?`, corpID).Scan(&appliedBy)
	res, err := tx.ExecContext(ctx, `UPDATE sccListings SET status = ?, note = ? WHERE corpID = ? AND status = ?`,
		SCCListingRejected, clampNote(reason), corpID, SCCListingApplied)
	if err != nil {
		return fmt.Errorf("RejectListing: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("corporation %d has no application under review", corpID)
	}
	if r.ListingFee > 0 && appliedBy != 0 {
		if err := sccWalletTx(ctx, tx, nil, corpID, r.ListingFee, RefBrokerFee, SCCCorpID, corpID, corpID,
			"SCC listing fee refund"); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func clampNote(s string) string {
	if len(s) > 255 {
		return s[:255]
	}
	return s
}

// DelistCorp ends a listing: every order on the book is cancelled and
// refunded, in one transaction with the status change. Returns what the
// cancellations gave back, for pushes.
func DelistCorp(ctx context.Context, db *sql.DB, corpID int64, reason string) ([]*SCCResult, error) {
	mu := sccBookLock(corpID)
	mu.Lock()
	defer mu.Unlock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE sccListings SET status = ?, delistedAt = ?, note = ?
		WHERE corpID = ? AND status IN (?, ?)`,
		SCCListingDelisted, sccNow(), clampNote(reason), corpID, SCCListingListed, SCCListingApplied)
	if err != nil {
		return nil, fmt.Errorf("DelistCorp: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, fmt.Errorf("corporation %d is not listed", corpID)
	}
	out, err := CancelShareOrdersWhere(ctx, tx, 0, corpID)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	sccObserve(out...)
	return out, nil
}

// SCCFeeOutcome is one listing's weekly maintenance run.
type SCCFeeOutcome struct {
	CorpID   int64
	Paid     bool
	Delisted bool
	Overdue  bool
}

// ChargeListingFees bills every listing whose week has run. A corporation
// that cannot pay is overdue; past the grace period it is delisted.
func ChargeListingFees(ctx context.Context, db *sql.DB, r SCCRules) ([]SCCFeeOutcome, error) {
	now := sccNow()
	rows, err := db.QueryContext(ctx, `SELECT corpID, lastFeeAt FROM sccListings WHERE status = ? AND lastFeeAt <= ?`,
		SCCListingListed, now-7*86400)
	if err != nil {
		return nil, fmt.Errorf("ChargeListingFees: %w", err)
	}
	type due struct{ corpID, last int64 }
	var dues []due
	for rows.Next() {
		var d due
		if rows.Scan(&d.corpID, &d.last) == nil {
			dues = append(dues, d)
		}
	}
	rows.Close()
	var out []SCCFeeOutcome
	for _, d := range dues {
		o := SCCFeeOutcome{CorpID: d.corpID}
		err := func() error {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if r.WeeklyFee > 0 {
				if err := sccWalletTx(ctx, tx, nil, d.corpID, -r.WeeklyFee, RefBrokerFee, d.corpID, SCCCorpID,
					d.corpID, "SCC listing maintenance"); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE sccListings SET lastFeeAt = ? WHERE corpID = ?`,
				d.last+7*86400, d.corpID); err != nil {
				return err
			}
			return tx.Commit()
		}()
		switch {
		case err == nil:
			o.Paid = true
		case errors.Is(err, ErrInsufficientFunds):
			o.Overdue = true
			if float64(now-(d.last+7*86400)) > r.GraceDays*86400 {
				if _, derr := DelistCorp(ctx, db, d.corpID, "listing maintenance unpaid"); derr == nil {
					o.Delisted = true
				}
			}
		default:
			return out, err
		}
		out = append(out, o)
	}
	return out, nil
}

// ListSCCListings lists every listing row in a status (-1 = all), newest
// first.
func ListSCCListings(ctx context.Context, db DBTX, status int) ([]SCCListing, error) {
	q := `SELECT ` + sccListingCols + ` FROM sccListings`
	var args []any
	if status >= 0 {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY status, GREATEST(listedAt, appliedAt) DESC`
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("ListSCCListings: %w", err)
	}
	defer rows.Close()
	var out []SCCListing
	for rows.Next() {
		l, err := scanSCCListing(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// SCCListingByTicker resolves a ticker (case-insensitive) or a numeric
// corporation ID to a corporation that has a listing row.
func SCCListingByTicker(ctx context.Context, db DBTX, t string) (int64, bool) {
	t = strings.TrimSpace(t)
	if id, err := strconv.ParseInt(t, 10, 64); err == nil {
		if _, ok, _ := GetSCCListing(ctx, db, id); ok {
			return id, true
		}
	}
	var id int64
	err := db.QueryRowContext(ctx, `SELECT l.corpID FROM sccListings l JOIN corporation c ON c.corporationID = l.corpID
		WHERE UPPER(c.tickerName) = UPPER(?) ORDER BY l.status = 1 DESC LIMIT 1`, t).Scan(&id)
	return id, err == nil
}

// sccSince is a unix instant n days back from the exchange clock.
func sccSince(days int) int64 { return sccNow() - int64(days)*86400 }

// sccWin32 converts a unix instant to a Win32 FILETIME (journal transDate).
func sccWin32(unix int64) uint64 { return uint64(unix)*10_000_000 + win32Epoch1970 }

// sccFromWin32 converts a Win32 FILETIME to unix seconds.
func sccFromWin32(ft int64) int64 {
	if ft <= win32Epoch1970 {
		return 0
	}
	return (ft - win32Epoch1970) / 10_000_000
}
