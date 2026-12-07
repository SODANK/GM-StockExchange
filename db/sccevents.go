package db

// The SCC Exchange, material events and trading halts. A source reports a world event, the SCC
// assigns it a severity in -1..1, and a severe one halts the stock (no new orders, cancels still
// allowed). EmitSCCEvent is best effort and never fails its caller; sources call it after their
// own commit.
// See docs/SCC_EXCHANGE.md#material-events-and-halts.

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
	"time"
)

// Event kinds. Stored in sccEvents.kind (VARCHAR(16)), so values are never renamed.
const (
	SCCEventLoss          = "loss"
	SCCEventKill          = "kill"
	SCCEventWarAgainst    = "war-against"
	SCCEventWarDeclared   = "war-declared"
	SCCEventWarEnded      = "war-ended"
	SCCEventPOSReinforced = "pos-reinforced"
	SCCEventPOSDestroyed  = "pos-destroyed"
	SCCEventPOSDark       = "pos-dark"
	SCCEventPOSOnline     = "pos-online"
	SCCEventOutpost       = "outpost"
	SCCEventCEOChange     = "ceo-change"
	SCCEventRating        = "rating"
	SCCEventDividend      = "dividend"
	SCCEventFeeOverdue    = "fee-overdue"
	SCCEventEvicted       = "evicted"
)

// SCCEventKindLabel is how the pages name a kind.
func SCCEventKindLabel(kind string) string {
	switch kind {
	case SCCEventLoss:
		return "Losses"
	case SCCEventKill:
		return "Engagement"
	case SCCEventWarAgainst:
		return "War declared on"
	case SCCEventWarDeclared:
		return "War declared"
	case SCCEventWarEnded:
		return "War ended"
	case SCCEventPOSReinforced:
		return "Tower reinforced"
	case SCCEventPOSDestroyed:
		return "Tower destroyed"
	case SCCEventPOSDark:
		return "Tower offline"
	case SCCEventPOSOnline:
		return "Tower online"
	case SCCEventOutpost:
		return "Outpost"
	case SCCEventCEOChange:
		return "CEO change"
	case SCCEventRating:
		return "Rating"
	case SCCEventDividend:
		return "Dividend"
	case SCCEventFeeOverdue:
		return "Fees overdue"
	case SCCEventEvicted:
		return "Office evicted"
	}
	return kind
}

// SCCBulletinEvent is the bulletin kind a material event files under.
const SCCBulletinEvent = "event"

// server_settings keys for events and halts.
const (
	SettingSCCEventsEnabled       = "scc.eventsEnabled"
	SettingSCCEventMinSeverity    = "scc.eventMinSeverity"
	SettingSCCHaltSeverity        = "scc.haltSeverity"
	SettingSCCHaltMinutes         = "scc.haltMinutes"
	SettingSCCHaltCooldownMinutes = "scc.haltCooldownMinutes"
)

// Event and halt defaults.
const (
	SCCEventMinSeverityDefault    = 0.05
	SCCHaltSeverityDefault        = 0.5
	SCCHaltMinutesDefault         = 20.0
	SCCHaltCooldownMinutesDefault = 60.0
	// A halt runs haltMinutes x |severity|, clamped to these bounds.
	sccHaltMinSec = 5 * 60
	sccHaltMaxSec = 30 * 60
	// SCCEventRetentionDays is how long events are kept (like bulletins).
	SCCEventRetentionDays = 90
	// SCCShockWindowDays is how far back a shock looks.
	SCCShockWindowDays = 14
)

// ErrSCCHalted refuses an order on a halted stock.
var ErrSCCHalted = errors.New("trading in this stock is suspended pending a Commission disclosure")

func init() {
	sccTableDDL = append(sccTableDDL, `sccEvents (
		id        BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
		at        BIGINT NOT NULL,
		corpID    BIGINT NOT NULL,
		kind      VARCHAR(16) NOT NULL,
		severity  DOUBLE NOT NULL DEFAULT 0,
		magnitude DOUBLE NOT NULL DEFAULT 0,
		text      VARCHAR(255) NOT NULL DEFAULT '',
		haltUntil BIGINT NOT NULL DEFAULT 0,
		KEY idx_scc_events_corp (corpID, at),
		KEY idx_scc_events_at (at)
	) ENGINE=InnoDB`)
}

// ─── severity (pure) ────────────────────────────────────────────────────────

// SCCLossSteps are the fractions of a corporation's scale at which an hour's losses (or kills)
// become a fresh event, so repeated small losses do not each file a disclosure.
var SCCLossSteps = []float64{0.02, 0.05, 0.10, 0.20, 0.40}

// SCCLossStep is how many steps a fraction has crossed.
func SCCLossStep(frac float64) int {
	n := 0
	for _, s := range SCCLossSteps {
		if frac >= s {
			n++
		}
	}
	return n
}

// SCCEventScale is the ISK a loss or a kill is measured against: the largest of NAV, market cap,
// a typical week of the same thing (28-day total / 4) and a floor. Pure.
func SCCEventScale(nav, marketCap, typical28, floor float64) float64 {
	return math.Max(math.Max(nav, marketCap), math.Max(typical28/4, math.Max(floor, 1)))
}

// SCCEventSeverity is the Commission's materiality assessment, -1..1. magnitude is ISK over scale
// for loss and kill, signed notches for rating, and ignored otherwise. Pure.
func SCCEventSeverity(kind string, magnitude, scale float64, sector string) float64 {
	var s float64
	switch kind {
	case SCCEventLoss:
		if scale > 0 {
			s = -magnitude / scale
		}
	case SCCEventKill:
		// Only a security outfit is paid to win fights.
		if strings.EqualFold(sector, "Security") && scale > 0 {
			s = math.Min(0.25, magnitude/scale)
		}
	case SCCEventWarAgainst:
		s = -0.25
	case SCCEventWarDeclared:
		s = -0.10
		if strings.EqualFold(sector, "Security") {
			s = 0.10
		}
	case SCCEventWarEnded:
		s = 0.15
	case SCCEventPOSReinforced:
		s = -0.15
	case SCCEventPOSDestroyed:
		s = -0.30
	case SCCEventPOSDark:
		s = -0.10
	case SCCEventPOSOnline:
		s = 0.05
	case SCCEventOutpost:
		s = 0.60
	case SCCEventCEOChange:
		s = -0.20
	case SCCEventRating:
		s = math.Max(-0.4, math.Min(0.4, 0.10*magnitude))
	case SCCEventDividend:
		s = 0.10
	case SCCEventFeeOverdue:
		s = -0.25
	case SCCEventEvicted:
		s = -0.15
	}
	return math.Max(-1, math.Min(1, s))
}

// SCCHaltSeconds is how long a severity halts for. Pure.
func SCCHaltSeconds(severity, haltMinutes float64) int64 {
	sec := int64(math.Abs(severity) * haltMinutes * 60)
	return max(sccHaltMinSec, min(sccHaltMaxSec, sec))
}

// SCCShock is the decayed sum of severities: sum of sev * e^(-age/tau). Pure.
func SCCShock(evs []SCCEvent, now int64, tauSec float64) float64 {
	if tauSec <= 0 {
		return 0
	}
	var s float64
	for _, e := range evs {
		age := float64(now - e.At)
		if age < 0 {
			age = 0
		}
		s += e.Severity * math.Exp(-age/tauSec)
	}
	return s
}

// ─── rules ──────────────────────────────────────────────────────────────────

// SCCEventRules are the event and halt dials.
type SCCEventRules struct {
	Enabled             bool
	MinSeverity         float64
	HaltSeverity        float64
	HaltMinutes         float64
	HaltCooldownMinutes float64
}

// DefaultSCCEventRules is the shipped schedule.
func DefaultSCCEventRules() SCCEventRules {
	return SCCEventRules{Enabled: true, MinSeverity: SCCEventMinSeverityDefault, HaltSeverity: SCCHaltSeverityDefault,
		HaltMinutes: SCCHaltMinutesDefault, HaltCooldownMinutes: SCCHaltCooldownMinutesDefault}
}

func loadSCCEventRules(ctx context.Context, db *sql.DB, r *SCCEventRules) {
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
	if v, ok := get(SettingSCCEventsEnabled); ok {
		r.Enabled = v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "on")
	}
	num(SettingSCCEventMinSeverity, &r.MinSeverity, 0, 1)
	// A halt severity above 1 never halts.
	num(SettingSCCHaltSeverity, &r.HaltSeverity, 0.05, 2)
	num(SettingSCCHaltMinutes, &r.HaltMinutes, 1, 600)
	num(SettingSCCHaltCooldownMinutes, &r.HaltCooldownMinutes, 0, 24*60)
}

// ─── the event ──────────────────────────────────────────────────────────────

// SCCEventInput is what a source reports.
type SCCEventInput struct {
	CorpID int64
	Kind   string
	// Magnitude: ISK for loss and kill (the increment since the last event of the window), signed
	// notches for rating.
	Magnitude float64
	// Text is the predicate after the corporation's name, e.g. "has lost 120M ISK of ships in the
	// past hour".
	Text string
	// NoBulletin: the source already files its own (rating, dividend).
	NoBulletin bool
}

// SCCEvent is one filed event.
type SCCEvent struct {
	ID        int64
	At        int64
	CorpID    int64
	Kind      string
	Severity  float64
	Magnitude float64
	Text      string
	HaltUntil int64
	// Ticker and Name are filled for subscribers and pages, never stored.
	Ticker string
	Name   string
}

// Good reports a positive severity.
func (e SCCEvent) Good() bool { return e.Severity > 0 }

var (
	sccEventSubsMu sync.RWMutex
	sccEventSubs   []func(SCCEvent)
)

// SubscribeSCCEvents registers fn for every filed event. fn runs on its own
// goroutine behind a recover, like the starbase lifecycle events.
func SubscribeSCCEvents(fn func(SCCEvent)) {
	if fn == nil {
		return
	}
	sccEventSubsMu.Lock()
	sccEventSubs = append(sccEventSubs, fn)
	sccEventSubsMu.Unlock()
}

func emitSCCEventSubs(ev SCCEvent) {
	sccEventSubsMu.RLock()
	subs := append([]func(SCCEvent){}, sccEventSubs...)
	sccEventSubsMu.RUnlock()
	for _, fn := range subs {
		go func(fn func(SCCEvent)) {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[scc] event subscriber panicked on %s/%d: %v", ev.Kind, ev.CorpID, r)
				}
			}()
			fn(ev)
		}(fn)
	}
}

// EmitSCCEvent files one material event: the row, the bulletin, a halt when
// severe enough, and the subscribers. Returns ok false (and no error) when
// the corporation is not listed, events are off, or the event is immaterial.
func EmitSCCEvent(ctx context.Context, db *sql.DB, in SCCEventInput) (SCCEvent, bool, error) {
	ev := SCCEvent{CorpID: in.CorpID, Kind: in.Kind, Magnitude: in.Magnitude}
	if db == nil || in.CorpID == 0 {
		return ev, false, nil
	}
	rules := LoadSCCRules(ctx, db)
	if !rules.Enabled || !rules.Events.Enabled {
		return ev, false, nil
	}
	l, ok, err := GetSCCListing(ctx, db, in.CorpID)
	if err != nil {
		if sccTableMissing(err) {
			return ev, false, nil
		}
		return ev, false, err
	}
	if !ok || l.Status != SCCListingListed {
		return ev, false, nil
	}
	scale := 1.0
	if in.Kind == SCCEventLoss || in.Kind == SCCEventKill {
		f, _ := LatestSCCFiling(ctx, db, in.CorpID)
		typical := f.ISKLost
		if in.Kind == SCCEventKill {
			typical = f.ISKKilled
		}
		scale = SCCEventScale(f.NAV, f.MarketCap, typical, 10*rules.MinNAV)
	}
	ev.Severity = SCCEventSeverity(in.Kind, in.Magnitude, scale, l.Sector)
	if math.Abs(ev.Severity) < rules.Events.MinSeverity || ev.Severity == 0 {
		return ev, false, nil
	}
	_ = db.QueryRowContext(ctx, `SELECT corporationName, tickerName FROM corporation WHERE corporationID = ?`,
		in.CorpID).Scan(&ev.Name, &ev.Ticker)
	ev.Text = clampText(fmt.Sprintf("%s [%s] %s", ev.Name, ev.Ticker, strings.TrimSpace(in.Text)), 255)
	ev.At = sccNow()

	// The halt is written first so the row records it.
	if math.Abs(ev.Severity) >= rules.Events.HaltSeverity {
		until := ev.At + SCCHaltSeconds(ev.Severity, rules.Events.HaltMinutes)
		r, err := db.ExecContext(ctx, `UPDATE sccListings SET haltUntil = ?, haltReason = ?, lastHaltAt = ?
			WHERE corpID = ? AND status = ? AND lastHaltAt <= ? AND haltUntil < ?`,
			until, clampText(SCCEventKindLabel(in.Kind)+": "+strings.TrimSpace(in.Text), 128), ev.At,
			in.CorpID, SCCListingListed, ev.At-int64(rules.Events.HaltCooldownMinutes*60), until)
		if err == nil {
			if n, _ := r.RowsAffected(); n > 0 {
				ev.HaltUntil = until
			}
		}
	}
	res, err := db.ExecContext(ctx, `INSERT INTO sccEvents (at, corpID, kind, severity, magnitude, text, haltUntil)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, ev.At, ev.CorpID, ev.Kind, ev.Severity, ev.Magnitude, ev.Text, ev.HaltUntil)
	if err != nil {
		return ev, false, fmt.Errorf("EmitSCCEvent: %w", err)
	}
	ev.ID, _ = res.LastInsertId()
	forgetSCCShock(ev.CorpID)
	if !in.NoBulletin {
		text := "Material event: " + ev.Text
		if ev.HaltUntil > 0 {
			text += "; trading halted pending dissemination"
		}
		// Only the gravest reach the news ticker, still capped by newsPerDay.
		_ = PostSCCBulletin(ctx, db, ev.CorpID, SCCBulletinEvent, text, math.Abs(ev.Severity) >= 0.5, rules.NewsPerDay)
	}
	emitSCCEventSubs(ev)
	return ev, true, nil
}

// GoEmitSCCEvent is EmitSCCEvent on its own goroutine with its own context and logged errors;
// the form every source uses.
func GoEmitSCCEvent(db *sql.DB, in SCCEventInput) {
	if db == nil {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[scc] event %s/%d panicked: %v", in.Kind, in.CorpID, r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, _, err := EmitSCCEvent(ctx, db, in); err != nil {
			log.Printf("[scc] event %s corp=%d: %v", in.Kind, in.CorpID, err)
		}
	}()
}

func clampText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// ─── halts ──────────────────────────────────────────────────────────────────

// Halted reports whether the stock is halted at now.
func (l SCCListing) Halted(now int64) bool { return l.HaltUntil > now }

// SetSCCHalt halts a listing until the given instant (an admin action; 0 or
// a past instant resumes it). It is not an event and does not touch the
// cooldown.
func SetSCCHalt(ctx context.Context, db *sql.DB, corpID, until int64, reason string) error {
	r, err := db.ExecContext(ctx, `UPDATE sccListings SET haltUntil = ?, haltReason = ? WHERE corpID = ? AND status = ?`,
		until, clampText(reason, 128), corpID, SCCListingListed)
	if err != nil {
		return fmt.Errorf("SetSCCHalt: %w", err)
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("corporation %d is not listed", corpID)
	}
	return nil
}

// ─── reading ────────────────────────────────────────────────────────────────

const sccEventCols = `id, at, corpID, kind, severity, magnitude, text, haltUntil`

func scanSCCEvent(row interface{ Scan(...any) error }) (SCCEvent, error) {
	var e SCCEvent
	err := row.Scan(&e.ID, &e.At, &e.CorpID, &e.Kind, &e.Severity, &e.Magnitude, &e.Text, &e.HaltUntil)
	return e, err
}

// RecentSCCEvents lists events newest first (corpID 0 = every listing; since
// 0 = no lower bound).
func RecentSCCEvents(ctx context.Context, db DBTX, corpID, since int64, limit int) ([]SCCEvent, error) {
	q := `SELECT ` + sccEventCols + ` FROM sccEvents WHERE at >= ?`
	args := []any{since}
	if corpID != 0 {
		q += ` AND corpID = ?`
		args = append(args, corpID)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		if sccTableMissing(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var out []SCCEvent
	for rows.Next() {
		if e, err := scanSCCEvent(rows); err == nil {
			out = append(out, e)
		}
	}
	return out, rows.Err()
}

// sccSmallMapSweep is the size past which a per-corporation memo drops its expired entries
// before it takes a new one, so it holds about the listings in use, never every one ever seen.
const sccSmallMapSweep = 256

// SCCShockTauDefault is the shock's decay constant: three days.
const SCCShockTauDefault = 3 * 86400.0

var (
	sccShockMu   sync.Mutex
	sccShockMemo = map[int64]sccShockEntry{}
)

type sccShockEntry struct {
	at  int64
	evs []SCCEvent
}

func forgetSCCShock(corpID int64) {
	sccShockMu.Lock()
	delete(sccShockMemo, corpID)
	sccShockMu.Unlock()
}

// SCCEventShock is a listing's current shock (SCCShock over the last two
// weeks of its events), memoised for a minute per listing.
func SCCEventShock(ctx context.Context, db DBTX, corpID int64, tauSec float64) float64 {
	now := sccNow()
	sccShockMu.Lock()
	e, ok := sccShockMemo[corpID]
	sccShockMu.Unlock()
	if !ok || now-e.at >= 60 {
		evs, err := RecentSCCEvents(ctx, db, corpID, now-SCCShockWindowDays*86400, 200)
		if err != nil {
			return 0
		}
		e = sccShockEntry{at: now, evs: evs}
		sccShockMu.Lock()
		if len(sccShockMemo) >= sccSmallMapSweep {
			for id, old := range sccShockMemo {
				if now-old.at >= 60 {
					delete(sccShockMemo, id)
				}
			}
		}
		sccShockMemo[corpID] = e
		sccShockMu.Unlock()
	}
	return SCCShock(e.evs, now, tauSec)
}

// SCCEventShocks is every listing's shock in one read.
func SCCEventShocks(ctx context.Context, db DBTX, tauSec float64) map[int64]float64 {
	now := sccNow()
	out := map[int64]float64{}
	evs, err := RecentSCCEvents(ctx, db, 0, now-SCCShockWindowDays*86400, 20000)
	if err != nil {
		return out
	}
	by := map[int64][]SCCEvent{}
	for _, e := range evs {
		by[e.CorpID] = append(by[e.CorpID], e)
	}
	for id, es := range by {
		out[id] = SCCShock(es, now, tauSec)
	}
	return out
}

// PurgeSCCEvents drops events past retention.
func PurgeSCCEvents(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `DELETE FROM sccEvents WHERE at < ?`, sccNow()-SCCEventRetentionDays*86400)
	if sccTableMissing(err) {
		return nil
	}
	return err
}

// ─── sources ────────────────────────────────────────────────────────────────

// sccListedMemo is the listed set, refreshed every minute, so a source that fires on every
// killmail skips unlisted corporations without a query.
var (
	sccListedMu   sync.Mutex
	sccListedAt   int64
	sccListedSet  map[int64]bool
	sccListedFail int64
)

// SCCIsListed reports whether a corporation is listed, from a one-minute memo.
func SCCIsListed(ctx context.Context, db DBTX, corpID int64) bool {
	if corpID == 0 {
		return false
	}
	now := sccNow()
	sccListedMu.Lock()
	defer sccListedMu.Unlock()
	if sccListedSet == nil || now-sccListedAt >= 60 {
		if now-sccListedFail < 60 && sccListedSet == nil {
			return false
		}
		rows, err := db.QueryContext(ctx, `SELECT corpID FROM sccListings WHERE status = ?`, SCCListingListed)
		if err != nil {
			sccListedFail = now
			return sccListedSet[corpID]
		}
		set := map[int64]bool{}
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				set[id] = true
			}
		}
		rows.Close()
		sccListedSet, sccListedAt = set, now
	}
	return sccListedSet[corpID]
}

// sccCombatWindow accumulates one corporation's losses (or kills) over an
// hour-long window anchored at the first one, emitting at each step.
type sccCombatWindow struct {
	start   int64
	sum     float64
	emitted float64
	step    int
}

var (
	sccCombatMu sync.Mutex
	sccCombat   = map[string]*sccCombatWindow{} // "loss:corpID" / "kill:corpID"
)

// sccNoteCombat adds value to a window and reports the increment to emit,
// the window total and whether a new step was crossed. scale is the
// corporation's SCCEventScale.
func sccNoteCombat(key string, now int64, value, scale float64) (inc, total float64, fire bool) {
	sccCombatMu.Lock()
	defer sccCombatMu.Unlock()
	w := sccCombat[key]
	if w == nil || now-w.start >= 3600 {
		if len(sccCombat) >= sccSmallMapSweep {
			for k, old := range sccCombat {
				if now-old.start >= 3600 {
					delete(sccCombat, k)
				}
			}
		}
		w = &sccCombatWindow{start: now}
		sccCombat[key] = w
	}
	w.sum += value
	if scale <= 0 {
		return 0, w.sum, false
	}
	if st := SCCLossStep(w.sum / scale); st > w.step {
		w.step = st
		inc = w.sum - w.emitted
		w.emitted = w.sum
		return inc, w.sum, true
	}
	return 0, w.sum, false
}

// SCCNoteKillmail feeds one recorded death to the loss and kill windows of
// any listed corporation on either side. RecordKillmail calls it after its
// commit, so the core death path and a module's own deaths are both counted.
func SCCNoteKillmail(db *sql.DB, rec KillmailRecord, totalValue float64) {
	if db == nil || totalValue <= 0 {
		return
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[scc] killmail note panicked: %v", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		now := sccNow()
		scaleOf := func(corpID int64, kill bool) float64 {
			f, _ := LatestSCCFiling(ctx, db, corpID)
			typical := f.ISKLost
			if kill {
				typical = f.ISKKilled
			}
			return SCCEventScale(f.NAV, f.MarketCap, typical, 10*DefaultSCCRules().MinNAV)
		}
		if SCCIsListed(ctx, db, rec.VictimCorpID) {
			if inc, total, fire := sccNoteCombat("loss:"+strconv.FormatInt(rec.VictimCorpID, 10), now,
				totalValue, scaleOf(rec.VictimCorpID, false)); fire {
				if _, _, err := EmitSCCEvent(ctx, db, SCCEventInput{CorpID: rec.VictimCorpID, Kind: SCCEventLoss,
					Magnitude: inc, Text: "has lost " + sccISK(total) + " ISK of ships and cargo in the past hour"}); err != nil {
					log.Printf("[scc] loss event corp=%d: %v", rec.VictimCorpID, err)
				}
			}
		}
		seen := map[int64]bool{}
		for _, a := range rec.Attackers {
			c := a.CorpID
			if c == 0 || seen[c] || c == rec.VictimCorpID ||
				(rec.VictimAllianceID != 0 && a.AllianceID == rec.VictimAllianceID) {
				continue
			}
			seen[c] = true
			if !SCCIsListed(ctx, db, c) {
				continue
			}
			if inc, total, fire := sccNoteCombat("kill:"+strconv.FormatInt(c, 10), now, totalValue, scaleOf(c, true)); fire {
				if _, _, err := EmitSCCEvent(ctx, db, SCCEventInput{CorpID: c, Kind: SCCEventKill, Magnitude: inc,
					Text: "has destroyed " + sccISK(total) + " ISK of hostile assets in the past hour"}); err != nil {
					log.Printf("[scc] kill event corp=%d: %v", c, err)
				}
			}
		}
	}()
}

// SCCOwnerCorps resolves a war party (a corporation or an alliance) to the corporations it
// stands for.
func SCCOwnerCorps(ctx context.Context, db DBTX, ownerID int64) []int64 {
	var n int
	if db.QueryRowContext(ctx, `SELECT COUNT(*) FROM corporation WHERE corporationID = ?`, ownerID).Scan(&n) == nil && n > 0 {
		return []int64{ownerID}
	}
	rows, err := db.QueryContext(ctx, `SELECT corporationID FROM corporation WHERE allianceID = ?`, ownerID)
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

// sccWarEvents files the war events for both parties.
func sccWarEvents(db *sql.DB, declaredByID, againstID int64, ended bool) {
	if db == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		by, against := sccOwnerLabel(ctx, db, declaredByID), sccOwnerLabel(ctx, db, againstID)
		for _, c := range SCCOwnerCorps(ctx, db, declaredByID) {
			if !SCCIsListed(ctx, db, c) {
				continue
			}
			in := SCCEventInput{CorpID: c, Kind: SCCEventWarDeclared, Text: "has declared war on " + against}
			if ended {
				in = SCCEventInput{CorpID: c, Kind: SCCEventWarEnded, Text: "is no longer at war with " + against}
			}
			GoEmitSCCEvent(db, in)
		}
		for _, c := range SCCOwnerCorps(ctx, db, againstID) {
			if !SCCIsListed(ctx, db, c) {
				continue
			}
			in := SCCEventInput{CorpID: c, Kind: SCCEventWarAgainst, Text: "has had war declared on it by " + by}
			if ended {
				in = SCCEventInput{CorpID: c, Kind: SCCEventWarEnded, Text: "is no longer at war with " + by}
			}
			GoEmitSCCEvent(db, in)
		}
	}()
}

// sccOwnerLabel names a corporation or an alliance.
func sccOwnerLabel(ctx context.Context, db DBTX, id int64) string {
	var n string
	if db.QueryRowContext(ctx, `SELECT corporationName FROM corporation WHERE corporationID = ?`, id).Scan(&n) == nil && n != "" {
		return n
	}
	if db.QueryRowContext(ctx, `SELECT allianceName FROM alliances WHERE allianceID = ?`, id).Scan(&n) == nil && n != "" {
		return n
	}
	return sccOwnerName(ctx, db, id)
}

// SCCGradeNotches is how many grades a rating moved, positive for an upgrade.
// An unknown grade reads as D. Pure.
func SCCGradeNotches(from, to string) float64 {
	idx := func(g string) int {
		for i, x := range sccGrades {
			if x.Grade == g {
				return i
			}
		}
		return len(sccGrades) - 1
	}
	return float64(idx(from) - idx(to))
}

// SCCNow is the exchange's clock, for a module that must compare against the
// instants the exchange stamps (halts, events) rather than its own sim time.
func SCCNow() int64 { return sccNow() }
