package db

// The SCC module's hold on core: the share market flag, the holder-retire hook and the world
// events that are material to a listed stock. Core emits the events whether or not the module
// is built; this file turns them into SCC material events (sccevents.go).

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"
)

// The module is compiled in: boot must not release escrow, and a departing holder's orders
// are cancelled before its holdings are read.
func init() {
	ShareMarketInstalled = true
	ShareHolderRetireHook = sccRetireHolder
}

// InstallSCCSeams subscribes the exchange to world events. startSCCExchange calls it first.
func InstallSCCSeams(db *sql.DB) {
	SubscribeWorldEvents(func(ev WorldEvent) { sccOnWorldEvent(db, ev) })
}

// sccRetireHolder cancels a departing holder's orders, and when the holder is a corporation
// its whole book, then delists it. ReturnSharesToIssuers runs it before reading holdings.
func sccRetireHolder(ctx context.Context, db DBTX, holderID int64) error {
	if _, err := CancelShareOrdersWhere(ctx, db, holderID, 0); err != nil {
		return fmt.Errorf("cancel orders: %w", err)
	}
	if _, err := CancelShareOrdersWhere(ctx, db, 0, holderID); err != nil {
		return fmt.Errorf("cancel book: %w", err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE sccListings SET status = ?, delistedAt = ?, note = 'corporation closed'
		WHERE corpID = ? AND status IN (?, ?)`,
		SCCListingDelisted, sccNow(), holderID, SCCListingApplied, SCCListingListed); err != nil && !sccTableMissing(err) {
		return fmt.Errorf("delist: %w", err)
	}
	// A departing pilot's stars, and a closed corporation in anyone's watchlist.
	if _, err := db.ExecContext(ctx, `DELETE FROM sccWatch WHERE charID = ? OR corpID = ?`, holderID, holderID); err != nil && !sccTableMissing(err) {
		return fmt.Errorf("watchlist: %w", err)
	}
	// Their unfired price alerts, and anyone's on a closed corporation: none can fire now.
	if _, err := db.ExecContext(ctx, `DELETE FROM sccAlerts WHERE firedAt = 0 AND (ownerID = ? OR corpID = ?)`, holderID, holderID); err != nil && !sccTableMissing(err) {
		return fmt.Errorf("alerts: %w", err)
	}
	return nil
}

// sccOnWorldEvent runs on the world-event queue and must return fast: every branch hands its
// work to a goroutine.
func sccOnWorldEvent(db *sql.DB, ev WorldEvent) {
	switch e := ev.(type) {
	case KillmailRecordedEvent:
		SCCNoteKillmail(db, e.Rec, e.TotalValue)
	case WarEvent:
		sccWarEvents(db, e.DeclaredByID, e.AgainstID, e.Ended)
	case OfficeEvictedEvent:
		GoEmitSCCEvent(db, SCCEventInput{CorpID: e.CorpID, Kind: SCCEventEvicted,
			Text: "has been evicted from an office for unpaid rent"})
	case OutpostCompletedEvent:
		GoEmitSCCEvent(db, SCCEventInput{CorpID: e.CorpID, Kind: SCCEventOutpost,
			Text: "has completed an outpost: " + e.StationName})
	case CorpCEOChangedEvent:
		go sccSafely("ceo change", func(ctx context.Context) {
			GoEmitSCCEvent(db, SCCEventInput{CorpID: e.CorpID, Kind: SCCEventCEOChange,
				Text: "has a new CEO: " + sccOwnerName(ctx, db, e.NewCEOID) + " succeeds " + sccOwnerName(ctx, db, e.OldCEOID)})
		})
	case CorpDividendPaidEvent:
		go sccSafely("dividend", func(ctx context.Context) { SCCDividendBulletin(ctx, db, e.CorpID, e.Total) })
	}
}

func sccSafely(what string, fn func(ctx context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[scc] %s panicked: %v", what, r)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fn(ctx)
}
