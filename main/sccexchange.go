package main

// The SCC Exchange, the server half: boot, sweeps, letters and pushes. The exchange itself is
// db/sccengine.go (arithmetic), db/sccexchange.go (book, escrow, settlement), db/scclisting.go
// (applications, review, fees, delisting) and db/sccfilings.go (filings, ratings, indices,
// bulletins).
//
// Every exchange operation reaches announceSCCResult through evedb.SCCResultObserver:
// OnAccountChange per wallet, OnShareChange per holding (which re-weighs open votes), and the
// stake and insider disclosures. Letters to CEOs are written from the SCC's own corporation.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	evedb "gurimoon/db"
	"gurimoon/esp"
	"gurimoon/marshal"
	"gurimoon/server"
	"gurimoon/tick"
)

const (
	sccExpiryTicks  = 300  // 5 min: orders past their expiry come home
	sccReviewTicks  = 60   // 1 min: applications whose review period has run
	sccFilingsTicks = 3600 // hourly: filings, ratings, indices, the reference roll
	sccFeesTicks    = 3600 // hourly check; each listing is billed once a week
	sccExpiryBatch  = 500
	// sccIPOFloatFrac is the share of the issue the treasury's first
	// offering puts on the book at the IPO price.
	sccIPOFloatFrac = 0.10
)

var (
	sccExpiryBusy  atomic.Bool
	sccReviewBusy  atomic.Bool
	sccFilingsBusy atomic.Bool
	sccFeesBusy    atomic.Bool
)

// The exchange starts with the other overlay modules (modulehooks.go).
func init() { moduleBootHooks = append(moduleBootHooks, startSCCExchange) }

// startSCCExchange creates the exchange's tables, installs its core seams, observer and admin
// hooks, and registers its sweeps. A failure to create the tables is logged and leaves the
// exchange off; it never stops a boot.
func startSCCExchange(sqldb *sql.DB, sessReg *esp.SessionRegistry, tickMgr *tick.Manager) {
	if err := evedb.EnsureSCCTables(context.Background(), sqldb); err != nil {
		log.Printf("[scc] exchange disabled: %v", err)
		return
	}
	evedb.InstallSCCSeams(sqldb)
	sccDeskUp.Store(true) // the station desk (sccstation.go) answers from here on
	evedb.SCCResultObserver = func(ctx context.Context, r *evedb.SCCResult) {
		announceSCCResult(ctx, sqldb, sessReg, r)
		evedb.SCCDisclose(ctx, sqldb, r, evedb.SCCRulesCached(ctx, sqldb).NewsPerDay)
	}
	startSCCEvents(sqldb, tickMgr)
	esp.SCCApproveHook = func(corpID int64, relaxed bool) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return sccReview(ctx, sqldb, corpID, relaxed)
	}
	esp.SCCRejectHook = func(corpID int64, reason string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := evedb.RejectListing(ctx, sqldb, evedb.LoadSCCRules(ctx, sqldb), corpID, reason); err != nil {
			return err
		}
		sccLetterToCEO(ctx, sqldb, corpID, "SCC listing application declined",
			"The Secure Commerce Commission has declined your corporation's listing application.\n\nReason: "+
				reason+"\n\nThe listing fee has been refunded to the corporation's wallet.")
		return nil
	}
	esp.SCCDelistHook = func(corpID int64, reason string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return sccDelist(ctx, sqldb, corpID, reason)
	}
	esp.SCCMailHook = func(charID int64, subject, body string) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sccLetter(ctx, sqldb, charID, subject, body)
	}
	esp.SCCRunFilingsHook = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		ran, err := sccFileOnce(ctx, sqldb)
		if !ran {
			return errors.New("a filing pass is already running; its results appear when it finishes")
		}
		evedb.SCCMemosForget()
		return err
	}

	sweep := func(name string, every uint64, busy *atomic.Bool, timeout time.Duration, fn func(ctx context.Context)) {
		// Periodics fire synchronously on the tick goroutine, so each sweep runs off it and never
		// overlaps itself.
		tickMgr.RegisterPeriodic(name, every, func(uint64) bool {
			if !busy.CompareAndSwap(false, true) {
				return true
			}
			go func() {
				defer busy.Store(false)
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				defer cancel()
				fn(ctx)
			}()
			return true
		})
	}
	sweep("scc-expiry", sccExpiryTicks, &sccExpiryBusy, 2*time.Minute, func(ctx context.Context) {
		res, err := evedb.ExpireShareOrders(ctx, sqldb, sccExpiryBatch)
		if err != nil {
			log.Printf("[scc] expiry: %v", err)
		}
		if len(res) > 0 {
			log.Printf("[scc] expired %d orders", len(res))
		}
	})
	sweep("scc-review", sccReviewTicks, &sccReviewBusy, 2*time.Minute, func(ctx context.Context) {
		if !evedb.SCCEnabled(ctx, sqldb) {
			return
		}
		due, err := evedb.DueSCCReviews(ctx, sqldb, evedb.LoadSCCRules(ctx, sqldb))
		if err != nil {
			log.Printf("[scc] review: %v", err)
			return
		}
		for _, corpID := range due {
			if err := sccReview(ctx, sqldb, corpID, false); err != nil {
				log.Printf("[scc] review corp=%d: %v", corpID, err)
			}
		}
	})
	sweep("scc-filings", sccFilingsTicks, &sccFilingsBusy, 10*time.Minute, func(ctx context.Context) {
		if err := sccFile(ctx, sqldb); err != nil {
			log.Printf("[scc] filings: %v", err)
		}
	})
	sweep("scc-fees", sccFeesTicks, &sccFeesBusy, 5*time.Minute, func(ctx context.Context) {
		sccFees(ctx, sqldb)
	})
	// One filing pass at boot, so the board is never empty after a restart.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if _, err := sccFileOnce(ctx, sqldb); err != nil {
			log.Printf("[scc] boot filings: %v", err)
		}
	}()
}

// sccFileOnce runs a filing pass unless one is already under way (sccFilingsBusy, shared with
// the hourly sweep): two passes at once would read and write the same day's filings and indices.
func sccFileOnce(ctx context.Context, sqldb *sql.DB) (ran bool, err error) {
	if !sccFilingsBusy.CompareAndSwap(false, true) {
		return false, nil
	}
	defer sccFilingsBusy.Store(false)
	return true, sccFile(ctx, sqldb)
}

// sccFilePending is set while a pass asked for by sccFileSoon waits to run: a review sweep that
// approves five listings asks five times and gets one pass.
var sccFilePending atomic.Bool

// sccFileSoon runs a filing pass now, or as soon as the pass under way finishes, off the caller's
// goroutine: an approval files its new listing without waiting for the next hour.
func sccFileSoon(sqldb *sql.DB) {
	if !sccFilePending.CompareAndSwap(false, true) {
		return
	}
	go func() {
		for deadline := time.Now().Add(20 * time.Minute); time.Now().Before(deadline); time.Sleep(5 * time.Second) {
			if !sccFilingsBusy.CompareAndSwap(false, true) {
				continue
			}
			// From here a new approval asks for a pass of its own: this one may read the
			// listings before it.
			sccFilePending.Store(false)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			err := sccFile(ctx, sqldb)
			cancel()
			sccFilingsBusy.Store(false)
			if err != nil {
				log.Printf("[scc] filings after review: %v", err)
			}
			return
		}
		sccFilePending.Store(false) // given up: the hourly pass files it
	}()
}

// announceSCCResult pushes everything one exchange operation changed. A wallet ID is a pilot
// or a corporation (the bands never meet), so both deliveries are attempted, as in
// pushShareChange.
func announceSCCResult(ctx context.Context, sqldb *sql.DB, sessReg *esp.SessionRegistry, r *evedb.SCCResult) {
	if r == nil {
		return
	}
	for owner, bal := range r.Wallets {
		args := marshal.PyTuple{Items: []marshal.PyRep{
			marshal.PyString{Value: "cash"},
			marshal.PyInt{Value: uint64(owner)},
			marshal.PyReal{Value: bal},
		}}
		server.NotifyCharacter(sessReg, owner, "OnAccountChange", "clientID", args)
		notifyCorp(sessReg, owner, "OnAccountChange", args)
	}
	if len(r.Shares) > 0 {
		deltas := make([]evedb.ShareDelta, 0, len(r.Shares))
		for _, d := range r.Shares {
			if d.HolderID != evedb.SCCCorpID {
				deltas = append(deltas, d)
			}
		}
		announceShareChange(ctx, sqldb, sessReg, r.CorpID, deltas, 0, 0)
	}
}

// sccLetter mails a pilot from the Secure Commerce Commission.
func sccLetter(ctx context.Context, sqldb *sql.DB, charID int64, subject, body string) {
	if charID == 0 {
		return
	}
	created := int64(server.Win32TimeNow())
	msgID, err := evedb.SendEveMail(ctx, sqldb, charID, evedb.SCCCorpID, subject, body, created)
	if err != nil {
		log.Printf("[scc] letter to %d: %v", charID, err)
		return
	}
	if msgID != 0 {
		pushMailNotification(charID, msgID, evedb.SCCCorpID, subject, created)
	}
}

func sccLetterToCEO(ctx context.Context, sqldb *sql.DB, corpID int64, subject, body string) {
	var ceo int64
	_ = sqldb.QueryRowContext(ctx, `SELECT ceoID FROM corporation WHERE corporationID = ?`, corpID).Scan(&ceo)
	sccLetter(ctx, sqldb, ceo, subject, body)
}

func sccCorpLabel(ctx context.Context, sqldb *sql.DB, corpID int64) (name, ticker string) {
	_ = sqldb.QueryRowContext(ctx, `SELECT corporationName, tickerName FROM corporation WHERE corporationID = ?`,
		corpID).Scan(&name, &ticker)
	return
}

// sccReview reviews one application: approval lists it, prices the IPO,
// puts the treasury's first offering on the book and announces it; a
// rejection refunds the fee. Both write to the CEO.
func sccReview(ctx context.Context, sqldb *sql.DB, corpID int64, relaxed bool) error {
	rules := evedb.LoadSCCRules(ctx, sqldb)
	review := rules
	if relaxed {
		review = rules.Relaxed()
	}
	out, err := evedb.ReviewListing(ctx, sqldb, review, corpID)
	name, ticker := sccCorpLabel(ctx, sqldb, corpID)
	if err != nil && !out.Approved {
		if len(out.Reasons) > 0 {
			sccLetterToCEO(ctx, sqldb, corpID, "SCC listing application declined",
				fmt.Sprintf("The Secure Commerce Commission has reviewed the listing application of %s and cannot "+
					"list it at this time:\n\n- %s\n\nThe listing fee has been refunded. You may apply again once "+
					"these are met.", name, strings.Join(out.Reasons, "\n- ")))
			return nil
		}
		return err
	}
	ipo := out.Listing.IPOPrice
	var issued int64
	_ = sqldb.QueryRowContext(ctx, `SELECT shares FROM corporation WHERE corporationID = ?`, corpID).Scan(&issued)
	offer := min(out.Fund.Treasury, int64(float64(issued)*sccIPOFloatFrac))
	offered := int64(0)
	if offer > 0 {
		if _, err := evedb.PlaceShareOrder(ctx, sqldb, rules.SCCConfig, evedb.SCCPlaceRequest{CorpID: corpID,
			OwnerID: corpID, Qty: offer, Price: ipo, ExpiryDays: 7, Source: evedb.SCCSourceTreasury}); err != nil {
			log.Printf("[scc] IPO offering corp=%d: %v", corpID, err)
		} else {
			offered = offer
		}
	}
	_ = evedb.PostSCCBulletin(ctx, sqldb, corpID, evedb.SCCBulletinIPO,
		fmt.Sprintf("IPO: %s [%s] lists on the SCC Exchange at %s ISK a share", name, ticker, iskWhole(ipo)),
		true, rules.NewsPerDay)
	body := fmt.Sprintf("The Secure Commerce Commission is pleased to confirm that %s [%s] is now listed on the "+
		"SCC Exchange in the %s sector.\n\nIPO price: %s ISK a share (book value %s ISK plus half the goodwill "+
		"in your earnings).\n", name, ticker, out.Listing.Sector, iskWhole(ipo), iskWhole(out.Fund.BookPS()))
	if offered > 0 {
		body += fmt.Sprintf("Your treasury's first offering of %d shares is on the book at the IPO price for seven days.\n", offered)
	}
	body += fmt.Sprintf("\nA listing maintenance fee of %s ISK is charged weekly to the corporation's wallet. "+
		"Treasury orders can be placed from the Listing page of the SCC Exchange in the in-game browser.",
		iskWhole(rules.WeeklyFee))
	sccLetterToCEO(ctx, sqldb, corpID, "Your corporation is listed on the SCC Exchange", body)
	evedb.SCCBoardForget() // the new listing shows on the board at once
	sccFileSoon(sqldb)
	return nil
}

// sccDelist ends a listing and says so.
func sccDelist(ctx context.Context, sqldb *sql.DB, corpID int64, reason string) error {
	if _, err := evedb.DelistCorp(ctx, sqldb, corpID, reason); err != nil {
		return err
	}
	sccAnnounceDelisting(ctx, sqldb, corpID, reason)
	return nil
}

func sccAnnounceDelisting(ctx context.Context, sqldb *sql.DB, corpID int64, reason string) {
	name, ticker := sccCorpLabel(ctx, sqldb, corpID)
	_ = evedb.PostSCCBulletin(ctx, sqldb, corpID, evedb.SCCBulletinDelist,
		fmt.Sprintf("%s [%s] has been delisted from the SCC Exchange: %s", name, ticker, reason),
		true, evedb.LoadSCCRules(ctx, sqldb).NewsPerDay)
	sccLetterToCEO(ctx, sqldb, corpID, "Your corporation has been delisted",
		fmt.Sprintf("The Secure Commerce Commission has delisted %s [%s] from the SCC Exchange.\n\nReason: %s\n\n"+
			"Every open order has been cancelled and refunded. Delisting ends the market in your stock, not its "+
			"ownership: your shareholders keep their shares, their dividends and their votes.", name, ticker, reason))
}

// sccFile runs one filing pass and files its notices.
func sccFile(ctx context.Context, sqldb *sql.DB) error {
	run, err := evedb.FileSCCFilings(ctx, sqldb)
	for _, m := range run.RatingMoves {
		name, ticker := sccCorpLabel(ctx, sqldb, m.CorpID)
		verb := "upgraded"
		if evedb.SCCRiskForGrade(m.To) > evedb.SCCRiskForGrade(m.From) {
			verb = "downgraded"
		}
		_ = evedb.PostSCCBulletin(ctx, sqldb, m.CorpID, evedb.SCCBulletinRating,
			fmt.Sprintf("SCC rating: %s [%s] %s from %s to %s", name, ticker, verb, m.From, m.To), false, 0)
		evedb.GoEmitSCCEvent(sqldb, evedb.SCCEventInput{CorpID: m.CorpID, Kind: evedb.SCCEventRating,
			Magnitude: evedb.SCCGradeNotches(m.From, m.To),
			Text:      fmt.Sprintf("was %s by the SCC from %s to %s", verb, m.From, m.To), NoBulletin: true})
	}
	for _, d := range run.Delisted {
		sccAnnounceDelisting(ctx, sqldb, d.CorpID, d.Reason)
	}
	for _, w := range run.SecWarned {
		name, ticker := sccCorpLabel(ctx, sqldb, w.CorpID)
		floor := evedb.LoadSCCRules(ctx, sqldb).MinAvgSec
		sccLetterToCEO(ctx, sqldb, w.CorpID, "SCC listing at risk: pilot security status",
			fmt.Sprintf("The Secure Commerce Commission does not list corporations whose pilots' average security "+
				"status is at or below %.1f. The Commission's latest filing found that %s [%s] is there: %s.\n\n"+
				"Unless the average rises above %.1f within 24 hours, the corporation will be delisted.",
				floor, name, ticker, w.Reason, floor))
	}
	// The sector climate rides the same pass: daily totals advance every
	// hour, the climate itself is fixed once a day (db/sccmacro.go).
	macro, merr := evedb.RefreshSCCMacro(ctx, sqldb)
	if merr != nil {
		log.Printf("[scc] macro: %v", merr)
	}
	if macro.NewDay && macro.Weekly {
		if text := evedb.SCCMacroReportText(macro.Climate); text != "" {
			_ = evedb.PostSCCBulletin(ctx, sqldb, 0, evedb.SCCBulletinMacro, text, true, evedb.LoadSCCRules(ctx, sqldb).NewsPerDay)
		}
	}
	return err
}

// sccFees bills the weekly listing fees and trims old history.
func sccFees(ctx context.Context, sqldb *sql.DB) {
	rules := evedb.LoadSCCRules(ctx, sqldb)
	outs, err := evedb.ChargeListingFees(ctx, sqldb, rules)
	if err != nil {
		log.Printf("[scc] fees: %v", err)
	}
	for _, o := range outs {
		switch {
		case o.Delisted:
			sccAnnounceDelisting(ctx, sqldb, o.CorpID, "listing maintenance unpaid")
		case o.Overdue:
			sccLetterToCEO(ctx, sqldb, o.CorpID, "SCC listing maintenance overdue",
				fmt.Sprintf("The weekly listing maintenance fee of %s ISK could not be collected from your "+
					"corporation's wallet. Unless it can be collected within %.0f day(s) of falling due, the "+
					"corporation will be delisted.", iskWhole(rules.WeeklyFee), rules.GraceDays))
			evedb.GoEmitSCCEvent(sqldb, evedb.SCCEventInput{CorpID: o.CorpID, Kind: evedb.SCCEventFeeOverdue,
				Text: "could not pay its SCC listing maintenance fee and faces delisting"})
		}
	}
	if _, _, err := evedb.PurgeSCCHistory(ctx, sqldb); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("[scc] retention: %v", err)
	}
	_ = evedb.PurgeSCCBulletins(ctx, sqldb)
	_ = evedb.PurgeSCCEvents(ctx, sqldb)
	_ = evedb.PurgeSCCStops(ctx, sqldb)
	if err := evedb.PurgeSCCDelisted(ctx, sqldb); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("[scc] retention: %v", err)
	}
}

// iskWhole formats whole ISK with thousands separators.
func iskWhole(v float64) string {
	s := fmt.Sprintf("%.0f", v)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
