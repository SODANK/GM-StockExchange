package db

// The SCC Exchange sector climate: the macro side of the market. Each sector has a climate in
// -1..1, the 7-day average of its inputs over the 28 days before, squashed per input and
// averaged. It is recomputed once a day from complete days. Sources are read forward by primary
// key from a stored cursor in bounded batches, because market_transactions has no date index.
// See docs/SCC_EXCHANGE.md#sector-climate.

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
)

// SCCBulletinMacro is the weekly macro report's bulletin kind.
const SCCBulletinMacro = "macro"

// Daily metric names (sccMacroDaily.metric).
const (
	sccMetOre       = "mt.ore"
	sccMetMineral   = "mt.mineral"
	sccMetTrade     = "mt.trade"
	sccMetAll       = "mt.all"
	sccMetDestroyed = "km.destroyed"
	sccMetMfg       = "ram.mfg"
	sccMetResearch  = "ram.research"
	sccMetPatents   = "rnd.patents"
	sccMetWars      = "snap.wars"
	sccMetRnDActive = "snap.research"
	sccMetOreBid    = "snap.oreBid"
	sccMetMinBid    = "snap.mineralBid"
)

// sccMacroBatch is how many rows one pass reads per source.
const sccMacroBatch = 50000

// sccMacroPasses bounds how many batches one call reads per source, so a catch-up spreads over
// several filing passes.
const sccMacroPasses = 4

func init() {
	sccTableDDL = append(sccTableDDL,
		`sccMacroCursor (
			source VARCHAR(24) NOT NULL PRIMARY KEY,
			lastID BIGINT NOT NULL DEFAULT 0
		) ENGINE=InnoDB`,
		`sccMacroDaily (
			day    INT NOT NULL,
			metric VARCHAR(24) NOT NULL,
			value  DOUBLE NOT NULL DEFAULT 0,
			PRIMARY KEY (day, metric)
		) ENGINE=InnoDB`,
		`sccClimate (
			day     INT NOT NULL,
			sector  VARCHAR(16) NOT NULL,
			climate DOUBLE NOT NULL DEFAULT 0,
			inputs  VARCHAR(255) NOT NULL DEFAULT '',
			PRIMARY KEY (day, sector)
		) ENGINE=InnoDB`)
}

// ─── pure ───────────────────────────────────────────────────────────────────

// sccClimateGain turns a 7-over-28 ratio into a climate component on a log scale, so a doubling
// and a halving weigh the same. A linear gain read every growing sector as Booming.
const sccClimateGain = 1.25

// SCCClimateComponent is one input's climate: k*ln(avg7/avg28), clamped to +-1, negated for an
// input where more is worse. ok is false when the input has no history. Pure.
func SCCClimateComponent(avg7, avg28 float64, inverted bool) (float64, bool) {
	if avg28 <= 0 {
		return 0, false
	}
	c := -1.0
	if avg7 > 0 {
		c = math.Max(-1, math.Min(1, sccClimateGain*math.Log(avg7/avg28)))
	}
	if inverted {
		c = -c
	}
	return c, true
}

// SCCClimateWord is how the pages say a climate.
func SCCClimateWord(c float64) string {
	switch {
	case c >= 0.5:
		return "Booming"
	case c >= 0.15:
		return "Expanding"
	case c > -0.15:
		return "Steady"
	case c > -0.5:
		return "Cooling"
	}
	return "Contracting"
}

// sccClimateInput is one input of a sector.
type sccClimateInput struct {
	Metric   string
	Label    string
	Inverted bool
}

// SCCClimateInputs is which metrics each sector reads.
var SCCClimateInputs = map[string][]sccClimateInput{
	"Mining":    {{sccMetOre, "ore traded", false}, {sccMetOreBid, "refinery ore bids", false}},
	"Industry":  {{sccMetMfg, "manufacturing installs", false}, {sccMetMinBid, "mineral prices", true}},
	"Commerce":  {{sccMetAll, "market turnover", false}},
	"Security":  {{sccMetDestroyed, "ISK destroyed", false}, {sccMetWars, "wars under way", false}},
	"Logistics": {{sccMetTrade, "trade-goods turnover", false}},
	"Research":  {{sccMetResearch, "research installs", false}, {sccMetRnDActive, "research agreements", false}, {sccMetPatents, "patents won", false}},
}

// ─── accumulation ───────────────────────────────────────────────────────────

// sccAnyTimeToUnix reads a stored instant that may be Unix seconds or a
// Win32 FILETIME (the client's unit, which several tables store).
func sccAnyTimeToUnix(v int64) int64 {
	if v > 1e15 {
		return (v - win32Epoch1970) / 10_000_000
	}
	return v
}

type sccDailyKey struct {
	day    int
	metric string
}

type sccDailyAcc map[sccDailyKey]float64

func (a sccDailyAcc) add(day int, metric string, v float64) { a[sccDailyKey{day, metric}] += v }

func (a sccDailyAcc) flush(ctx context.Context, db *sql.DB) error {
	for k, v := range a {
		if v == 0 {
			continue
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO sccMacroDaily (day, metric, value) VALUES (?, ?, ?)
			ON DUPLICATE KEY UPDATE value = value + VALUES(value)`, k.day, k.metric, v); err != nil {
			return err
		}
	}
	return nil
}

func sccMacroCursorGet(ctx context.Context, db *sql.DB, source string) int64 {
	var id int64
	_ = db.QueryRowContext(ctx, `SELECT lastID FROM sccMacroCursor WHERE source = ?`, source).Scan(&id)
	return id
}

func sccMacroCursorSet(ctx context.Context, db *sql.DB, source string, id int64) error {
	_, err := db.ExecContext(ctx, `REPLACE INTO sccMacroCursor (source, lastID) VALUES (?, ?)`, source, id)
	return err
}

// sccMacroSource reads one source forward from its cursor. q selects (id, time, value, class)
// with the cursor as its first parameter, then extra; bucket files one row. Totals and cursor
// are written per batch, so a crash between them counts one batch twice. behind reports that
// the pass limit stopped it short of the end.
func sccMacroSource(ctx context.Context, db *sql.DB, source, q string, extra []any,
	bucket func(acc sccDailyAcc, at int64, value float64, class int64)) (behind bool, err error) {
	for pass := 0; pass < sccMacroPasses; pass++ {
		cur := sccMacroCursorGet(ctx, db, source)
		rows, err := db.QueryContext(ctx, q, append([]any{cur}, extra...)...)
		if err != nil {
			if sccTableMissing(err) {
				return false, nil
			}
			return false, fmt.Errorf("macro %s: %w", source, err)
		}
		acc := sccDailyAcc{}
		n := 0
		last := cur
		for rows.Next() {
			var id, at, class int64
			var v float64
			if rows.Scan(&id, &at, &v, &class) != nil {
				continue
			}
			n++
			last = max(last, id)
			bucket(acc, sccAnyTimeToUnix(at), v, class)
		}
		rows.Close()
		if err := acc.flush(ctx, db); err != nil {
			return false, fmt.Errorf("macro %s flush: %w", source, err)
		}
		if last > cur {
			if err := sccMacroCursorSet(ctx, db, source, last); err != nil {
				return false, err
			}
		}
		if n < sccMacroBatch {
			return false, nil
		}
	}
	return true, nil
}

// AccumulateSCCMacro advances every source and writes today's snapshots.
// behind reports that some source still has history to catch up on.
func AccumulateSCCMacro(ctx context.Context, db *sql.DB) (behind bool, err error) {
	var errs []string
	note := func(err error) {
		if err != nil {
			errs = append(errs, err.Error())
		}
	}
	src := func(b bool, err error) {
		behind = behind || b
		note(err)
	}
	// Market turnover, classed by category and group. The SCC's own seeding snapshots are not
	// trades.
	src(sccMacroSource(ctx, db, "market", `SELECT t.transactionID, t.transactionDateTime, t.quantity * t.price,
			CASE WHEN g.categoryID = 25 THEN 1 WHEN it.groupID = 18 THEN 2
			     WHEN it.groupID IN (`+tradeGoodGroupList+`) THEN 3 ELSE 0 END
		  FROM market_transactions t
		  JOIN invTypes it ON it.typeID = t.typeID
		  JOIN invGroups g ON g.groupID = it.groupID
		 WHERE t.transactionID > ? AND t.characterID NOT IN (?, ?)
		 ORDER BY t.transactionID LIMIT `+fmt.Sprint(sccMacroBatch),
		[]any{SeederCharID, AdminSeederCharID},
		func(acc sccDailyAcc, at int64, v float64, class int64) {
			d := SCCDay(at)
			acc.add(d, sccMetAll, v)
			switch class {
			case 1:
				acc.add(d, sccMetOre, v)
			case 2:
				acc.add(d, sccMetMineral, v)
			case 3:
				acc.add(d, sccMetTrade, v)
			}
		}))
	src(sccMacroSource(ctx, db, "killmails", `SELECT killID, killTime, totalValue, 0 FROM killmails
		 WHERE killID > ? ORDER BY killID LIMIT `+fmt.Sprint(sccMacroBatch), nil,
		func(acc sccDailyAcc, at int64, v float64, _ int64) { acc.add(SCCDay(at), sccMetDestroyed, v) }))
	src(sccMacroSource(ctx, db, "ramJobs", `SELECT jobID, installTime, runs, activityID FROM ramJobs
		 WHERE jobID > ? ORDER BY jobID LIMIT `+fmt.Sprint(sccMacroBatch), nil,
		func(acc sccDailyAcc, at int64, _ float64, activity int64) {
			if activity == 1 {
				acc.add(SCCDay(at), sccMetMfg, 1)
			} else {
				acc.add(SCCDay(at), sccMetResearch, 1)
			}
		}))
	src(sccMacroSource(ctx, db, "patents", `SELECT offerID, wonAt, 1, 0 FROM rndPatentOffers
		 WHERE offerID > ? ORDER BY offerID LIMIT `+fmt.Sprint(sccMacroBatch), nil,
		func(acc sccDailyAcc, at int64, _ float64, _ int64) { acc.add(SCCDay(at), sccMetPatents, 1) }))

	// Snapshots: what is true right now, kept as today's value.
	today := SCCDay(sccNow())
	snap := func(metric, q string, args ...any) {
		var v sql.NullFloat64
		if err := db.QueryRowContext(ctx, q, args...).Scan(&v); err != nil {
			if !sccTableMissing(err) {
				note(fmt.Errorf("macro %s: %w", metric, err))
			}
			return
		}
		if !v.Valid {
			return
		}
		_, err := db.ExecContext(ctx, `REPLACE INTO sccMacroDaily (day, metric, value) VALUES (?, ?, ?)`, today, metric, v.Float64)
		note(err)
	}
	snap(sccMetWars, `SELECT COUNT(*) FROM wars WHERE timeFinished IS NULL`)
	snap(sccMetRnDActive, `SELECT COUNT(*) FROM characterresearch`)
	snap(sccMetOreBid, `SELECT AVG(o.price / it.basePrice) FROM market_orders o
		JOIN invTypes it ON it.typeID = o.typeID JOIN invGroups g ON g.groupID = it.groupID
		WHERE o.charID = ? AND o.bid = 1 AND o.orderState = 1 AND g.categoryID = 25 AND it.basePrice > 0`, SeederCharID)
	snap(sccMetMinBid, `SELECT AVG(o.price / it.basePrice) FROM market_orders o
		JOIN invTypes it ON it.typeID = o.typeID
		WHERE o.charID = ? AND o.bid = 1 AND o.orderState = 1 AND it.groupID = 18 AND it.basePrice > 0`, SeederCharID)
	if len(errs) > 0 {
		return behind, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return behind, nil
}

// ─── climate ────────────────────────────────────────────────────────────────

// SCCClimateRow is one sector's climate on one day.
type SCCClimateRow struct {
	Day     int
	Sector  string
	Climate float64
	Inputs  string
}

// Word is the climate in a word.
func (r SCCClimateRow) Word() string { return SCCClimateWord(r.Climate) }

// sccMetricWindows reads, per metric, the average daily value over days [today-7, today-1] and
// over the 28 days before those.
func sccMetricWindows(ctx context.Context, db DBTX, today int) (avg7, avg28 map[string]float64, err error) {
	rows, err := db.QueryContext(ctx, `SELECT metric,
			SUM(CASE WHEN day >= ? THEN value ELSE 0 END),
			SUM(CASE WHEN day < ? THEN value ELSE 0 END),
			SUM(CASE WHEN day >= ? THEN 1 ELSE 0 END),
			SUM(CASE WHEN day < ? THEN 1 ELSE 0 END)
		  FROM sccMacroDaily WHERE day >= ? AND day < ? GROUP BY metric`,
		today-7, today-7, today-7, today-7, today-35, today)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	avg7, avg28 = map[string]float64{}, map[string]float64{}
	for rows.Next() {
		var m string
		var s7, s28 float64
		var n7, n28 int
		if rows.Scan(&m, &s7, &s28, &n7, &n28) != nil {
			continue
		}
		// Flows (counts and turnover) average over the whole window, since a day with no row had none
		// of it. Snapshots average over the days they were taken.
		if strings.HasPrefix(m, "snap.") {
			if n7 > 0 {
				avg7[m] = s7 / float64(n7)
			}
			if n28 > 0 {
				avg28[m] = s28 / float64(n28)
			}
		} else {
			avg7[m], avg28[m] = s7/7, s28/28
		}
	}
	return avg7, avg28, rows.Err()
}

// ComputeSCCClimate computes one day's climate for every sector. Pure apart
// from the read.
func ComputeSCCClimate(ctx context.Context, db DBTX, today int) ([]SCCClimateRow, error) {
	avg7, avg28, err := sccMetricWindows(ctx, db, today)
	if err != nil {
		return nil, err
	}
	var out []SCCClimateRow
	for _, sector := range SCCSectors {
		var sum float64
		var n int
		var parts []string
		for _, in := range SCCClimateInputs[sector] {
			c, ok := SCCClimateComponent(avg7[in.Metric], avg28[in.Metric], in.Inverted)
			if !ok {
				parts = append(parts, in.Label+": no history")
				continue
			}
			sum += c
			n++
			parts = append(parts, fmt.Sprintf("%s %s / %s", in.Label, sccShort(avg7[in.Metric]), sccShort(avg28[in.Metric])))
		}
		row := SCCClimateRow{Day: today, Sector: sector, Inputs: clampText(strings.Join(parts, "; "), 255)}
		if n > 0 {
			row.Climate = sum / float64(n)
		}
		out = append(out, row)
	}
	return out, nil
}

func sccShort(v float64) string {
	a := math.Abs(v)
	switch {
	case a >= 1e9:
		return fmt.Sprintf("%.1fB", v/1e9)
	case a >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case a >= 1e3:
		return fmt.Sprintf("%.1fk", v/1e3)
	case a >= 10:
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

// SCCMacroRun is what one macro pass did.
type SCCMacroRun struct {
	NewDay  bool            // today's climate was computed by this pass
	Climate []SCCClimateRow // today's climate, when NewDay
	Weekly  bool            // and it is the first of a week: file the macro report
}

// RefreshSCCMacro is the filing pass's macro step: accumulate, then compute today's climate if
// nobody has yet. It waits while a source is still catching up, so a day is not fixed on
// partial data.
func RefreshSCCMacro(ctx context.Context, db *sql.DB) (SCCMacroRun, error) {
	var run SCCMacroRun
	behind, accErr := AccumulateSCCMacro(ctx, db)
	if behind {
		return run, accErr
	}
	today := SCCDay(sccNow())
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccClimate WHERE day = ?`, today).Scan(&n); err != nil {
		return run, err
	}
	if n > 0 {
		return run, accErr
	}
	rows, err := ComputeSCCClimate(ctx, db, today)
	if err != nil {
		return run, err
	}
	for _, r := range rows {
		if _, err := db.ExecContext(ctx, `REPLACE INTO sccClimate (day, sector, climate, inputs) VALUES (?, ?, ?, ?)`,
			r.Day, r.Sector, r.Climate, r.Inputs); err != nil {
			return run, err
		}
	}
	forgetSCCClimate()
	run.NewDay, run.Climate = true, rows
	// SCCDay 0 was a Thursday, so the week's first day (Monday) is (today+3)%7 == 0.
	run.Weekly = (today+3)%7 == 0
	return run, accErr
}

// SCCMacroReportText is the weekly bulletin: the strongest and weakest sector.
func SCCMacroReportText(rows []SCCClimateRow) string {
	if len(rows) == 0 {
		return ""
	}
	s := append([]SCCClimateRow(nil), rows...)
	sort.SliceStable(s, func(i, j int) bool { return s[i].Climate > s[j].Climate })
	best, worst := s[0], s[len(s)-1]
	return fmt.Sprintf("SCC Macro Report: %s leads the economy (%s, %+.2f); %s trails (%s, %+.2f)",
		best.Sector, strings.ToLower(best.Word()), best.Climate, worst.Sector, strings.ToLower(worst.Word()), worst.Climate)
}

// SCCClimateLatest is the most recent day's climate, every sector.
func SCCClimateLatest(ctx context.Context, db DBTX) ([]SCCClimateRow, error) {
	rows, err := db.QueryContext(ctx, `SELECT day, sector, climate, inputs FROM sccClimate
		WHERE day = (SELECT MAX(day) FROM sccClimate)`)
	if err != nil {
		if sccTableMissing(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	by := map[string]SCCClimateRow{}
	for rows.Next() {
		var r SCCClimateRow
		if rows.Scan(&r.Day, &r.Sector, &r.Climate, &r.Inputs) == nil {
			by[r.Sector] = r
		}
	}
	var out []SCCClimateRow
	for _, s := range SCCSectors {
		if r, ok := by[s]; ok {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// SCCClimatePoint is one day of a sector's climate.
type SCCClimatePoint struct {
	Day     int
	Climate float64
}

// SCCClimateSeries is a sector's climate over the last days, oldest first.
func SCCClimateSeries(ctx context.Context, db DBTX, sector string, days int) ([]SCCClimatePoint, error) {
	rows, err := db.QueryContext(ctx, `SELECT day, climate FROM sccClimate WHERE sector = ? AND day >= ? ORDER BY day`,
		sector, SCCDay(sccNow())-days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCClimatePoint
	for rows.Next() {
		var p SCCClimatePoint
		if rows.Scan(&p.Day, &p.Climate) == nil {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

var (
	sccClimateMu   sync.Mutex
	sccClimateAt   int64
	sccClimateMemo map[string]float64
)

func forgetSCCClimate() {
	sccClimateMu.Lock()
	sccClimateAt = 0
	sccClimateMu.Unlock()
}

// SCCSectorClimate is every sector's current climate, memoised ten minutes.
// A sector with no climate yet reads 0.
func SCCSectorClimate(ctx context.Context, db DBTX) map[string]float64 {
	now := sccNow()
	sccClimateMu.Lock()
	defer sccClimateMu.Unlock()
	if sccClimateMemo != nil && now-sccClimateAt < 600 {
		return sccClimateMemo
	}
	m := map[string]float64{}
	if rows, err := SCCClimateLatest(ctx, db); err == nil {
		for _, r := range rows {
			m[r.Sector] = r.Climate
		}
	}
	sccClimateMemo, sccClimateAt = m, now
	return m
}
