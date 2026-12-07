package db

// SCC Exchange stop orders and price alerts. A stop waits off the book until
// the last trade crosses its trigger, then is placed (stop, stop-limit or
// trailing). Nothing is escrowed while it waits: firing is a PlaceShareOrder, so
// the book's conservation invariants hold. An alert is the same trigger with a
// letter instead of an order.
// See docs/SCC_EXCHANGE.md#stops-and-alerts.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Stop states.
const (
	SCCStopArmed     = 0
	SCCStopTriggered = 1
	SCCStopCancelled = 2
	SCCStopExpired   = 3
	SCCStopFailed    = 4
)

// server_settings keys for stops and alerts.
const (
	SettingSCCStopsEnabled     = "scc.stopsEnabled"
	SettingSCCMaxStopsPerOwner = "scc.maxStopsPerOwner"
)

const (
	SCCMaxStopsPerOwnerDefault = 20
	SCCMaxAlertsPerOwner       = 10
	SCCTrailPctMin             = 0.01
	SCCTrailPctMax             = 0.50
	// sccStopBatch is how many fired stops one pass of the runner places.
	sccStopBatch = 50
	// sccStopMaxPasses bounds one kick; a longer cascade is finished by the next
	// kick or the one-minute sweep.
	sccStopMaxPasses = 10
)

// Stop refusals.
var (
	ErrSCCStopsOff       = errors.New("stop orders are not being accepted at the moment")
	ErrSCCStopWouldFire  = errors.New("that trigger is already crossed: place an ordinary order instead")
	ErrSCCStopBadTrigger = errors.New("the trigger must be a whole number of ISK above zero")
	ErrSCCStopBadTrail   = errors.New("a trailing stop follows the price by between 1% and 50%")
	ErrSCCStopBadLimit   = errors.New("a stop-limit's limit must be on the far side of its trigger")
	ErrSCCStopTooMany    = errors.New("you have as many stops armed as the Commission allows")
	ErrSCCNoSuchStop     = errors.New("no such armed stop")
	ErrSCCAlertTooMany   = errors.New("you have as many price alerts as the Commission allows")
)

func init() {
	sccTableDDL = append(sccTableDDL,
		`sccStops (
			stopID       BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
			corpID       BIGINT NOT NULL,
			ownerID      BIGINT NOT NULL,
			isBuy        TINYINT NOT NULL,
			qty          BIGINT NOT NULL,
			triggerPrice DOUBLE NOT NULL,
			limitPrice   DOUBLE NOT NULL DEFAULT 0,
			trailPct     DOUBLE NOT NULL DEFAULT 0,
			peak         DOUBLE NOT NULL DEFAULT 0,
			placedAt     BIGINT NOT NULL,
			expiresAt    BIGINT NOT NULL,
			state        TINYINT NOT NULL DEFAULT 0,
			triggeredAt  BIGINT NOT NULL DEFAULT 0,
			orderID      BIGINT NOT NULL DEFAULT 0,
			source       TINYINT NOT NULL DEFAULT 0,
			note         VARCHAR(128) NOT NULL DEFAULT '',
			KEY idx_scc_stops_book (corpID, state, isBuy, triggerPrice),
			KEY idx_scc_stops_owner (ownerID, state),
			KEY idx_scc_stops_expiry (state, expiresAt),
			KEY idx_scc_stops_closed (triggeredAt)
		) ENGINE=InnoDB`,
		`sccAlerts (
			alertID   BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
			ownerID   BIGINT NOT NULL,
			corpID    BIGINT NOT NULL,
			above     TINYINT NOT NULL,
			price     DOUBLE NOT NULL,
			createdAt BIGINT NOT NULL,
			firedAt   BIGINT NOT NULL DEFAULT 0,
			KEY idx_scc_alerts_corp (corpID, firedAt),
			KEY idx_scc_alerts_owner (ownerID),
			KEY idx_scc_alerts_fired (firedAt)
		) ENGINE=InnoDB`)
	sccAlterDDL = append(sccAlterDDL,
		`ALTER TABLE sccAccounts ADD COLUMN IF NOT EXISTS alertEvents TINYINT NOT NULL DEFAULT 1`)
}

// ---- pure ----

// SCCStopFires reports whether a stop fires at last: a sell when the price
// has fallen to its trigger, a buy when it has risen to it. Pure.
func SCCStopFires(isBuy bool, trigger, last float64) bool {
	if trigger <= 0 || last <= 0 {
		return false
	}
	if isBuy {
		return last >= trigger
	}
	return last <= trigger
}

// SCCTrailTrigger is where a trailing stop's trigger sits behind its peak (a
// sell's high) or trough (a buy's low), in whole ISK rounded away from the
// price so a trail never fires on rounding alone. Pure.
func SCCTrailTrigger(isBuy bool, peak, trailPct float64) float64 {
	if isBuy {
		return math.Ceil(peak * (1 + trailPct))
	}
	return math.Max(SCCMinPrice, math.Floor(peak*(1-trailPct)))
}

// ---- rules ----

// SCCStopRules are the stop dials.
type SCCStopRules struct {
	Enabled     bool
	MaxPerOwner int
}

// DefaultSCCStopRules is the shipped schedule.
func DefaultSCCStopRules() SCCStopRules {
	return SCCStopRules{Enabled: true, MaxPerOwner: SCCMaxStopsPerOwnerDefault}
}

func loadSCCStopRules(ctx context.Context, db *sql.DB, r *SCCStopRules) {
	if v, ok, err := GetServerSetting(ctx, db, SettingSCCStopsEnabled); err == nil && ok && strings.TrimSpace(v) != "" {
		v = strings.TrimSpace(v)
		r.Enabled = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
	}
	if v, ok, err := GetServerSetting(ctx, db, SettingSCCMaxStopsPerOwner); err == nil && ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 && n <= 1000 {
			r.MaxPerOwner = n
		}
	}
}

// ---- stops ----

// SCCStopRequest is a stop ticket.
type SCCStopRequest struct {
	CorpID  int64
	OwnerID int64
	IsBuy   bool
	Qty     int64
	// Trigger is the fixed trigger; for a trailing stop 0 means "trail from
	// the current price".
	Trigger float64
	// Limit is the stop-limit price; 0 places at the band edge.
	Limit float64
	// TrailPct is the trail (0.01..0.50); 0 is a fixed stop.
	TrailPct   float64
	ExpiryDays int // 1, 3, 7 or 30; 0 = 30
	Source     int
}

// SCCStop is one stop, as plain values.
type SCCStop struct {
	StopID      int64
	CorpID      int64
	OwnerID     int64
	IsBuy       bool
	Qty         int64
	Trigger     float64
	Limit       float64
	TrailPct    float64
	Peak        float64
	PlacedAt    int64
	ExpiresAt   int64
	State       int
	TriggeredAt int64
	OrderID     int64
	Source      int
	Note        string
}

// Kind names the stop for the pages.
func (s SCCStop) Kind() string {
	switch {
	case s.TrailPct > 0:
		return "trailing stop"
	case s.Limit > 0:
		return "stop-limit"
	}
	return "stop"
}

const sccStopCols = `stopID, corpID, ownerID, isBuy, qty, triggerPrice, limitPrice, trailPct, peak,
	placedAt, expiresAt, state, triggeredAt, orderID, source, note`

func scanSCCStop(row interface{ Scan(...any) error }) (SCCStop, error) {
	var s SCCStop
	err := row.Scan(&s.StopID, &s.CorpID, &s.OwnerID, &s.IsBuy, &s.Qty, &s.Trigger, &s.Limit, &s.TrailPct, &s.Peak,
		&s.PlacedAt, &s.ExpiresAt, &s.State, &s.TriggeredAt, &s.OrderID, &s.Source, &s.Note)
	return s, err
}

// PlaceShareStop arms a stop. Nothing moves: the shares and the ISK are
// checked again when it fires. Returns the stop as stored.
func PlaceShareStop(ctx context.Context, db *sql.DB, req SCCStopRequest) (SCCStop, error) {
	rules := LoadSCCRules(ctx, db)
	if !rules.Enabled || !rules.Stops.Enabled {
		return SCCStop{}, ErrSCCStopsOff
	}
	if req.OwnerID == req.CorpID {
		return SCCStop{}, ErrSCCSelfIssuer
	}
	if req.OwnerID == SCCCorpID || req.OwnerID == 0 {
		return SCCStop{}, fmt.Errorf("the SCC does not trade")
	}
	if req.Qty <= 0 || req.Qty > SCCMaxQty {
		return SCCStop{}, ErrSCCBadQty
	}
	l, ok, err := GetSCCListing(ctx, db, req.CorpID)
	if err != nil {
		return SCCStop{}, err
	}
	if !ok || l.Status != SCCListingListed {
		return SCCStop{}, ErrSCCNotListed
	}
	last := l.Price()
	if req.TrailPct != 0 {
		if req.TrailPct < SCCTrailPctMin || req.TrailPct > SCCTrailPctMax {
			return SCCStop{}, ErrSCCStopBadTrail
		}
		if req.Trigger == 0 {
			req.Trigger = SCCTrailTrigger(req.IsBuy, last, req.TrailPct)
		}
	}
	if req.Trigger < SCCMinPrice || req.Trigger > SCCMaxPrice || req.Trigger != math.Trunc(req.Trigger) {
		return SCCStop{}, ErrSCCStopBadTrigger
	}
	if SCCStopFires(req.IsBuy, req.Trigger, last) {
		return SCCStop{}, ErrSCCStopWouldFire
	}
	if req.Limit != 0 {
		if req.Limit < SCCMinPrice || req.Limit != math.Trunc(req.Limit) ||
			(req.IsBuy && req.Limit < req.Trigger) || (!req.IsBuy && req.Limit > req.Trigger) {
			return SCCStop{}, ErrSCCStopBadLimit
		}
	}
	days := req.ExpiryDays
	if days == 0 {
		days = 30
	}
	validDays := false
	for _, d := range SCCOrderExpiryDays {
		validDays = validDays || d == days
	}
	if !validDays {
		return SCCStop{}, ErrSCCBadExpiry
	}
	if !req.IsBuy {
		have := ShareHolding(ctx, db, req.OwnerID, req.CorpID) + EscrowedShares(ctx, db, req.OwnerID, req.CorpID)
		if have < req.Qty {
			return SCCStop{}, ErrNotEnoughShares
		}
	}
	var armed int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccStops WHERE ownerID = ? AND state = 0`, req.OwnerID).Scan(&armed)
	if armed >= rules.Stops.MaxPerOwner {
		return SCCStop{}, ErrSCCStopTooMany
	}
	now := sccNow()
	peak := 0.0
	if req.TrailPct > 0 {
		peak = last
	}
	res, err := db.ExecContext(ctx, `INSERT INTO sccStops
		(corpID, ownerID, isBuy, qty, triggerPrice, limitPrice, trailPct, peak, placedAt, expiresAt, state, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		req.CorpID, req.OwnerID, req.IsBuy, req.Qty, req.Trigger, req.Limit, req.TrailPct, peak,
		now, now+int64(days)*86400, req.Source)
	if err != nil {
		return SCCStop{}, fmt.Errorf("PlaceShareStop: %w", err)
	}
	id, _ := res.LastInsertId()
	return SCCStop{StopID: id, CorpID: req.CorpID, OwnerID: req.OwnerID, IsBuy: req.IsBuy, Qty: req.Qty,
		Trigger: req.Trigger, Limit: req.Limit, TrailPct: req.TrailPct, Peak: peak, PlacedAt: now,
		ExpiresAt: now + int64(days)*86400, Source: req.Source}, nil
}

// CancelShareStop disarms one stop. byOwner 0 is the system.
func CancelShareStop(ctx context.Context, db DBTX, stopID, byOwner int64) error {
	q := `UPDATE sccStops SET state = ?, triggeredAt = ? WHERE stopID = ? AND state = 0`
	args := []any{SCCStopCancelled, sccNow(), stopID}
	if byOwner != 0 {
		q += ` AND ownerID = ?`
		args = append(args, byOwner)
	}
	r, err := db.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrSCCNoSuchStop
	}
	return nil
}

// cancelShareStopsWhere disarms every stop of one owner or one listing.
func cancelShareStopsWhere(ctx context.Context, db DBTX, ownerID, corpID int64) error {
	col, arg := "ownerID", ownerID
	if ownerID == 0 {
		col, arg = "corpID", corpID
	}
	_, err := db.ExecContext(ctx, `UPDATE sccStops SET state = ?, triggeredAt = ?, note = 'withdrawn'
		WHERE state = 0 AND `+col+` = ?`, SCCStopCancelled, sccNow(), arg)
	if sccTableMissing(err) {
		return nil
	}
	return err
}

// ListShareStops lists stops (corpID 0 = every listing, ownerID 0 = every
// owner). armedOnly leaves out the closed ones; closed ones newest first.
func ListShareStops(ctx context.Context, db DBTX, corpID, ownerID int64, armedOnly bool, limit int) ([]SCCStop, error) {
	q := `SELECT ` + sccStopCols + ` FROM sccStops WHERE 1 = 1`
	var args []any
	if corpID != 0 {
		q += ` AND corpID = ?`
		args = append(args, corpID)
	}
	if ownerID != 0 {
		q += ` AND ownerID = ?`
		args = append(args, ownerID)
	}
	if armedOnly {
		q += ` AND state = 0 ORDER BY corpID, isBuy, triggerPrice`
	} else {
		q += ` ORDER BY state = 0 DESC, stopID DESC`
	}
	q += ` LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		if sccTableMissing(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []SCCStop
	for rows.Next() {
		if s, err := scanSCCStop(rows); err == nil {
			out = append(out, s)
		}
	}
	return out, rows.Err()
}

// SCCStopDensity is the coarse view of resting stops the stock page prints:
// how many shares of sell stops sit below the price and buy stops above it,
// and the nearest trigger of each.
type SCCStopDensity struct {
	SellQty     int64
	SellNearest float64
	BuyQty      int64
	BuyNearest  float64
}

// StopDensity reads one listing's armed stops in aggregate.
func StopDensity(ctx context.Context, db DBTX, corpID int64) SCCStopDensity {
	var d SCCStopDensity
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(qty), 0), COALESCE(MAX(triggerPrice), 0) FROM sccStops
		WHERE corpID = ? AND state = 0 AND isBuy = 0`, corpID).Scan(&d.SellQty, &d.SellNearest)
	_ = db.QueryRowContext(ctx, `SELECT COALESCE(SUM(qty), 0), COALESCE(MIN(triggerPrice), 0) FROM sccStops
		WHERE corpID = ? AND state = 0 AND isBuy = 1`, corpID).Scan(&d.BuyQty, &d.BuyNearest)
	return d
}

// ExpireShareStops closes stops past their expiry.
func ExpireShareStops(ctx context.Context, db *sql.DB) (int64, error) {
	r, err := db.ExecContext(ctx, `UPDATE sccStops SET state = ?, triggeredAt = ? WHERE state = 0 AND expiresAt <= ?`,
		SCCStopExpired, sccNow(), sccNow())
	if err != nil {
		if sccTableMissing(err) {
			return 0, nil
		}
		return 0, err
	}
	return r.RowsAffected()
}

// PurgeSCCStops drops closed stops and fired alerts past trade retention.
func PurgeSCCStops(ctx context.Context, db *sql.DB) error {
	cut := sccNow() - SCCTradeRetentionDays*86400
	if _, err := db.ExecContext(ctx, `DELETE FROM sccStops WHERE state <> 0 AND triggeredAt < ?`, cut); err != nil && !sccTableMissing(err) {
		return err
	}
	_, err := db.ExecContext(ctx, `DELETE FROM sccAlerts WHERE firedAt > 0 AND firedAt < ?`, cut)
	if sccTableMissing(err) {
		return nil
	}
	return err
}

// ---- alerts ----

// SCCAlert is one price alert.
type SCCAlert struct {
	AlertID   int64
	OwnerID   int64
	CorpID    int64
	Above     bool
	Price     float64
	CreatedAt int64
	FiredAt   int64
}

// PlaceSCCAlert arms an alert: a letter when the last trade reaches price
// (from below when above, from above otherwise).
func PlaceSCCAlert(ctx context.Context, db *sql.DB, ownerID, corpID int64, above bool, price float64) (SCCAlert, error) {
	if price < SCCMinPrice || price > SCCMaxPrice {
		return SCCAlert{}, ErrSCCBadPrice
	}
	if !SCCIsListed(ctx, db, corpID) {
		if l, ok, _ := GetSCCListing(ctx, db, corpID); !ok || l.Status != SCCListingListed {
			return SCCAlert{}, ErrSCCNotListed
		}
	}
	var n int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccAlerts WHERE ownerID = ? AND firedAt = 0`, ownerID).Scan(&n)
	if n >= SCCMaxAlertsPerOwner {
		return SCCAlert{}, ErrSCCAlertTooMany
	}
	now := sccNow()
	r, err := db.ExecContext(ctx, `INSERT INTO sccAlerts (ownerID, corpID, above, price, createdAt) VALUES (?, ?, ?, ?, ?)`,
		ownerID, corpID, above, price, now)
	if err != nil {
		return SCCAlert{}, fmt.Errorf("PlaceSCCAlert: %w", err)
	}
	id, _ := r.LastInsertId()
	return SCCAlert{AlertID: id, OwnerID: ownerID, CorpID: corpID, Above: above, Price: price, CreatedAt: now}, nil
}

// CancelSCCAlert removes an unfired alert of the owner's.
func CancelSCCAlert(ctx context.Context, db *sql.DB, alertID, ownerID int64) error {
	r, err := db.ExecContext(ctx, `DELETE FROM sccAlerts WHERE alertID = ? AND ownerID = ? AND firedAt = 0`, alertID, ownerID)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return errors.New("no such alert")
	}
	return nil
}

// ListSCCAlerts lists an owner's alerts, armed first.
func ListSCCAlerts(ctx context.Context, db DBTX, ownerID int64, limit int) ([]SCCAlert, error) {
	rows, err := db.QueryContext(ctx, `SELECT alertID, ownerID, corpID, above, price, createdAt, firedAt FROM sccAlerts
		WHERE ownerID = ? ORDER BY firedAt = 0 DESC, alertID DESC LIMIT ?`, ownerID, limit)
	if err != nil {
		if sccTableMissing(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []SCCAlert
	for rows.Next() {
		var a SCCAlert
		if rows.Scan(&a.AlertID, &a.OwnerID, &a.CorpID, &a.Above, &a.Price, &a.CreatedAt, &a.FiredAt) == nil {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

// SCCEventLetterRecipients is every account holder who takes event letters and
// owns shares of corpID, held or on sale. Bots have no accounts.
func SCCEventLetterRecipients(ctx context.Context, db DBTX, corpID int64) []int64 {
	rows, err := db.QueryContext(ctx, `SELECT a.charID FROM sccAccounts a WHERE a.alertEvents = 1 AND (
		EXISTS (SELECT 1 FROM crpcharshares s WHERE s.characterID = a.charID AND s.corporationID = ? AND s.shares > 0)
		OR EXISTS (SELECT 1 FROM sccOrders o WHERE o.ownerID = a.charID AND o.corpID = ? AND o.isBuy = 0 AND o.state = 0))`,
		corpID, corpID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// ---- the runner ----

// SCCStopNotifyHook is set by the server and called when a stop fires (err
// nil, res the placement) or fails (err set), to letter the owner. SCCAlertHook
// is the alert counterpart. Both run on the runner's goroutine; they must not block.
var (
	SCCStopNotifyHook func(ctx context.Context, s SCCStop, res *SCCResult, err error)
	SCCAlertHook      func(ctx context.Context, a SCCAlert, last float64)
)

// sccStopAutoKick lets the SQL tests call RunSCCStops themselves instead of
// racing a goroutine.
var sccStopAutoKick = true

// RunSCCStops runs a listing's stops and alerts on the caller's goroutine until
// a pass fires nothing (bounded). It must not hold the listing's book lock.
// Returns how many passes fired anything.
func RunSCCStops(ctx context.Context, db *sql.DB, cfg SCCConfig, corpID int64) int {
	n := 0
	for pass := 0; pass < sccStopMaxPasses; pass++ {
		if !runSCCStopsOnce(ctx, db, cfg, corpID) {
			break
		}
		n++
	}
	return n
}

type sccStopFlag struct{ busy, again atomic.Bool }

var sccStopFlags sync.Map // corpID to *sccStopFlag

// sccStopKick runs the listing's stops and alerts on their own goroutine,
// single-flight: a kick during a run makes it go round once more.
func sccStopKick(db *sql.DB, cfg SCCConfig, corpID int64) {
	if db == nil || !sccStopAutoKick {
		return
	}
	v, _ := sccStopFlags.LoadOrStore(corpID, &sccStopFlag{})
	f := v.(*sccStopFlag)
	f.again.Store(true)
	if !f.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[scc] stop runner corp=%d panicked: %v", corpID, r)
			}
			f.busy.Store(false)
			if f.again.Load() {
				sccStopKick(db, cfg, corpID)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		// A pass that fired anything looks again, since its placements moved the
		// price. Each pass consumes what it fires, so the loop ends.
		for pass := 0; pass < sccStopMaxPasses && f.again.Swap(false); pass++ {
			if runSCCStopsOnce(ctx, db, cfg, corpID) {
				f.again.Store(true)
			}
		}
	}()
}

// KickSCCStops is the sweep's entry: every listing with anything armed.
func KickSCCStops(ctx context.Context, db *sql.DB) {
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT corpID FROM sccStops WHERE state = 0
		UNION SELECT DISTINCT corpID FROM sccAlerts WHERE firedAt = 0`)
	if err != nil {
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	cfg := SCCConfigCached(ctx, db)
	for _, id := range ids {
		sccStopKick(db, cfg, id)
	}
}

// runSCCStopsOnce is one pass: ratchet trails, fire alerts, fire stops.
// Returns false when there is nothing more this listing can do now.
func runSCCStopsOnce(ctx context.Context, db *sql.DB, cfg SCCConfig, corpID int64) bool {
	l, ok, err := GetSCCListing(ctx, db, corpID)
	if err != nil || !ok || l.Status != SCCListingListed {
		return false
	}
	now := sccNow()
	if l.Halted(now) || l.LastPrice <= 0 {
		return false
	}
	last := l.LastPrice

	// A sell's peak only rises, a buy's trough only falls, and the trigger only
	// moves toward the price.
	_, _ = db.ExecContext(ctx, `UPDATE sccStops SET peak = GREATEST(peak, ?),
		triggerPrice = GREATEST(triggerPrice, GREATEST(?, FLOOR(GREATEST(peak, ?) * (1 - trailPct))))
		WHERE corpID = ? AND state = 0 AND isBuy = 0 AND trailPct > 0 AND peak < ?`,
		last, SCCMinPrice, last, corpID, last)
	_, _ = db.ExecContext(ctx, `UPDATE sccStops SET peak = LEAST(peak, ?),
		triggerPrice = LEAST(triggerPrice, CEIL(LEAST(peak, ?) * (1 + trailPct)))
		WHERE corpID = ? AND state = 0 AND isBuy = 1 AND trailPct > 0 AND peak > ?`,
		last, last, corpID, last)

	sccFireAlerts(ctx, db, corpID, last, now)

	rows, err := db.QueryContext(ctx, `(SELECT `+sccStopCols+` FROM sccStops
			WHERE corpID = ? AND state = 0 AND isBuy = 0 AND expiresAt > ? AND triggerPrice >= ?
			ORDER BY triggerPrice DESC, stopID LIMIT ?)
		UNION ALL (SELECT `+sccStopCols+` FROM sccStops
			WHERE corpID = ? AND state = 0 AND isBuy = 1 AND expiresAt > ? AND triggerPrice <= ?
			ORDER BY triggerPrice ASC, stopID LIMIT ?)`,
		corpID, now, last, sccStopBatch, corpID, now, last, sccStopBatch)
	if err != nil {
		if !sccTableMissing(err) {
			log.Printf("[scc] stops corp=%d: %v", corpID, err)
		}
		return false
	}
	var fired []SCCStop
	for rows.Next() {
		if s, err := scanSCCStop(rows); err == nil {
			fired = append(fired, s)
		}
	}
	rows.Close()
	if len(fired) == 0 {
		return false
	}
	band := SCCPriceBand(l.Reference(), cfg.BandPct)
	for _, s := range fired {
		// Claim it: a stop fires once.
		r, err := db.ExecContext(ctx, `UPDATE sccStops SET state = ?, triggeredAt = ? WHERE stopID = ? AND state = 0`,
			SCCStopTriggered, now, s.StopID)
		if err != nil {
			continue
		}
		if n, _ := r.RowsAffected(); n == 0 {
			continue
		}
		s.State, s.TriggeredAt = SCCStopTriggered, now
		res, perr := sccPlaceStop(ctx, db, cfg, s, band)
		if perr != nil {
			s.State, s.Note = SCCStopFailed, clampText(sccSentenceDB(perr.Error()), 128)
			_, _ = db.ExecContext(ctx, `UPDATE sccStops SET state = ?, note = ? WHERE stopID = ?`, s.State, s.Note, s.StopID)
		} else {
			s.OrderID = res.OrderID
			s.Note = clampText(fmt.Sprintf("filled %d of %d", res.FilledQty(), s.Qty), 128)
			_, _ = db.ExecContext(ctx, `UPDATE sccStops SET orderID = ?, note = ? WHERE stopID = ?`, s.OrderID, s.Note, s.StopID)
		}
		if SCCStopNotifyHook != nil {
			SCCStopNotifyHook(ctx, s, res, perr)
		}
	}
	return true
}

// sccPlaceStop turns a fired stop into its order. A sell is sized to what the
// owner still holds free; a stop-limit's limit is pulled inside today's band.
func sccPlaceStop(ctx context.Context, db *sql.DB, cfg SCCConfig, s SCCStop, band SCCBand) (*SCCResult, error) {
	qty := s.Qty
	if !s.IsBuy {
		qty = min(qty, ShareHolding(ctx, db, s.OwnerID, s.CorpID))
		if qty <= 0 {
			return nil, ErrNotEnoughShares
		}
	}
	req := SCCPlaceRequest{CorpID: s.CorpID, OwnerID: s.OwnerID, IsBuy: s.IsBuy, Qty: qty, Source: s.Source}
	if s.Limit > 0 {
		req.Price = math.Max(math.Ceil(band.Lo), math.Min(math.Floor(band.Hi), s.Limit))
		req.ExpiryDays = 1
	}
	return PlaceShareOrder(ctx, db, cfg, req)
}

func sccFireAlerts(ctx context.Context, db *sql.DB, corpID int64, last float64, now int64) {
	rows, err := db.QueryContext(ctx, `SELECT alertID, ownerID, corpID, above, price, createdAt, firedAt FROM sccAlerts
		WHERE corpID = ? AND firedAt = 0 AND ((above = 1 AND price <= ?) OR (above = 0 AND price >= ?)) LIMIT 200`,
		corpID, last, last)
	if err != nil {
		return
	}
	var as []SCCAlert
	for rows.Next() {
		var a SCCAlert
		if rows.Scan(&a.AlertID, &a.OwnerID, &a.CorpID, &a.Above, &a.Price, &a.CreatedAt, &a.FiredAt) == nil {
			as = append(as, a)
		}
	}
	rows.Close()
	for _, a := range as {
		r, err := db.ExecContext(ctx, `UPDATE sccAlerts SET firedAt = ? WHERE alertID = ? AND firedAt = 0`, now, a.AlertID)
		if err != nil {
			continue
		}
		if n, _ := r.RowsAffected(); n == 0 {
			continue
		}
		a.FiredAt = now
		if SCCAlertHook != nil {
			SCCAlertHook(ctx, a, last)
		}
	}
}

// sccSentenceDB capitalises an error for a stored note.
func sccSentenceDB(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
