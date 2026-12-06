package main

// The SCC Exchange: the server half of material events, stops and alerts. db/sccevents.go files
// events where the world reports them; this file adds the sources only the server sees (tower
// lifecycle, ratings, overdue fees) and the letters to account holders. Bots never open
// brokerage accounts, so every letter goes to a person.

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	evedb "gurimoon/db"
	"gurimoon/tick"
)

const (
	sccStopsTicks = 60 // 1 min: expiry, plus a kick for anything a trade missed
	// sccEventLetterGap is the least time between two event letters to one
	// holder about one stock: a corporation having a bad hour is one letter.
	sccEventLetterGap = 6 * 3600
)

var (
	sccStopsBusy atomic.Bool

	sccEventLetterMu   sync.Mutex
	sccEventLetterLast = map[[2]int64]int64{}
)

// startSCCEvents installs the event sources, the letters and the stop sweep.
// Called by startSCCExchange once its tables exist.
func startSCCEvents(sqldb *sql.DB, tickMgr *tick.Manager) {
	evedb.SubscribeStarbaseEvents(func(ev evedb.StarbaseEvent) {
		kind, text := "", ""
		switch ev.Kind {
		case evedb.StarbaseEventReinforced:
			kind, text = evedb.SCCEventPOSReinforced, "has had a control tower reinforced"
		case evedb.StarbaseEventDestroyed:
			kind, text = evedb.SCCEventPOSDestroyed, "has lost a control tower"
		case evedb.StarbaseEventOutOfFuel:
			kind, text = evedb.SCCEventPOSDark, "has a control tower out of fuel"
		case evedb.StarbaseEventOffline:
			kind, text = evedb.SCCEventPOSDark, "has taken a control tower offline"
		case evedb.StarbaseEventOnline:
			kind, text = evedb.SCCEventPOSOnline, "has brought a control tower online"
		default:
			return
		}
		if name := sccSystemName(sqldb, ev.SolarSystemID); name != "" {
			text += " in " + name
		}
		evedb.GoEmitSCCEvent(sqldb, evedb.SCCEventInput{CorpID: ev.OwnerCorpID, Kind: kind, Text: text})
	})

	evedb.SubscribeSCCEvents(func(ev evedb.SCCEvent) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sccEventLetters(ctx, sqldb, ev)
	})

	evedb.SCCStopNotifyHook = func(ctx context.Context, s evedb.SCCStop, res *evedb.SCCResult, err error) {
		if !evedb.HasSCCAccount(ctx, sqldb, s.OwnerID) {
			return // a bot's stop: bots never had accounts
		}
		go sccStopLetter(sqldb, s, res, err)
	}
	evedb.SCCAlertHook = func(ctx context.Context, a evedb.SCCAlert, last float64) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			name, ticker := sccCorpLabel(ctx, sqldb, a.CorpID)
			dir := "fallen to"
			if a.Above {
				dir = "risen to"
			}
			sccLetter(ctx, sqldb, a.OwnerID, "SCC price alert: "+ticker,
				fmt.Sprintf("%s [%s] has %s %s ISK (your alert was set at %s ISK).\n\n"+
					"This alert has now been used. You can set another from the stock's page on the SCC Exchange.",
					name, ticker, dir, iskWhole(last), iskWhole(a.Price)))
		}()
	}

	tickMgr.RegisterPeriodic("scc-stops", sccStopsTicks, func(uint64) bool {
		if !sccStopsBusy.CompareAndSwap(false, true) {
			return true
		}
		go func() {
			defer sccStopsBusy.Store(false)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if _, err := evedb.ExpireShareStops(ctx, sqldb); err != nil {
				log.Printf("[scc] stop expiry: %v", err)
			}
			evedb.KickSCCStops(ctx, sqldb)
		}()
		return true
	})
}

// sccEventLetters writes each account holder who owns the stock and takes
// event letters, at most once per stock per sccEventLetterGap.
func sccEventLetters(ctx context.Context, sqldb *sql.DB, ev evedb.SCCEvent) {
	now := time.Now().Unix()
	for _, charID := range evedb.SCCEventLetterRecipients(ctx, sqldb, ev.CorpID) {
		key := [2]int64{charID, ev.CorpID}
		sccEventLetterMu.Lock()
		last := sccEventLetterLast[key]
		if now-last < sccEventLetterGap {
			sccEventLetterMu.Unlock()
			continue
		}
		sccEventLetterLast[key] = now
		// The map only needs the last few hours.
		if len(sccEventLetterLast) > 4096 {
			for k, at := range sccEventLetterLast {
				if now-at >= sccEventLetterGap {
					delete(sccEventLetterLast, k)
				}
			}
		}
		sccEventLetterMu.Unlock()
		body := "The Secure Commerce Commission has filed a material event for a stock you hold:\n\n" + ev.Text + ".\n"
		if ev.HaltUntil > 0 {
			body += fmt.Sprintf("\nTrading in %s is suspended until %s (New Eden time) while the news is disseminated. "+
				"Open orders can still be withdrawn.\n", ev.Ticker, time.Unix(ev.HaltUntil, 0).UTC().Format("15:04"))
		}
		body += "\nYou can turn these letters off on the My Brokerage page of the SCC Exchange."
		sccLetter(ctx, sqldb, charID, "SCC material event: "+ev.Ticker, body)
	}
}

// sccStopLetter tells a pilot what their stop did.
func sccStopLetter(sqldb *sql.DB, s evedb.SCCStop, res *evedb.SCCResult, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	name, ticker := sccCorpLabel(ctx, sqldb, s.CorpID)
	side := "sell"
	if s.IsBuy {
		side = "buy"
	}
	head := fmt.Sprintf("Your %s to %s %s shares of %s [%s] (trigger %s ISK) has fired.", s.Kind(), side,
		strconv.FormatInt(s.Qty, 10), name, ticker, iskWhole(s.Trigger))
	var body string
	if err != nil {
		body = head + "\n\nThe order could not be placed: " + s.Note + "."
	} else {
		var filled int64
		var gross float64
		for _, f := range res.Fills {
			filled += f.Qty
			gross += f.Gross
		}
		switch {
		case filled > 0:
			body = head + fmt.Sprintf("\n\n%d shares were filled at an average of %s ISK.", filled, iskWhole(gross/float64(filled)))
		default:
			body = head + "\n\nNo counterparty was found within today's trading limits."
		}
		if res.Rested {
			body += fmt.Sprintf(" %d shares are on the book at %s ISK.", res.Left, iskWhole(res.Price))
		} else if res.Left > 0 && filled > 0 {
			body += fmt.Sprintf(" The remaining %d shares were withdrawn.", res.Left)
		}
	}
	sccLetter(ctx, sqldb, s.OwnerID, "SCC stop fired: "+ticker, body)
}

func sccSystemName(sqldb *sql.DB, systemID int64) string {
	if systemID == 0 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n string
	_ = sqldb.QueryRowContext(ctx, `SELECT solarSystemName FROM mapSolarSystems WHERE solarSystemID = ?`, systemID).Scan(&n)
	return n
}
