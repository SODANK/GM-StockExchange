package main

// The station desk's Listing tab: a corporation applies for its SCC listing here. The session is
// the pilot's identity and the game's own records say whether they are the CEO or a Director
// (evedb.SCCCanManageListing), so nothing is typed in to prove it. Every rule of a listing is
// evedb.ApplyForListing's and evedb.SCCListingChecks'; this file only words them.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	evedb "gurimoon/db"
	"gurimoon/marshal"
)

// sccDeskCorp is the corporation the pilot belongs to, read from the database.
func sccDeskCorp(ctx context.Context, cc *callCtx) int64 {
	var corpID int64
	_ = cc.sqldb.QueryRowContext(ctx, `SELECT corporationID FROM character_ WHERE characterID = ?`, cc.charID).Scan(&corpID)
	return corpID
}

const sccDeskNPCCorpText = "Only player corporations can be listed on the SCC Exchange, and yours is an NPC corporation."

const sccDeskManagerText = "Only the corporation's CEO or a Director can list it."

// sccDeskListing is where the pilot's corporation stands with the SCC: its listing, each
// requirement against its books, and whether this pilot may apply.
func sccDeskListing(ctx context.Context, cc *callCtx) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	db := cc.sqldb
	corpID := sccDeskCorp(ctx, cc)
	if !evedb.IsSCCPlayerCorp(ctx, db, corpID) {
		return sccDeskOK("playerCorp", sccB(false), "status", sccS(sccDeskNPCCorpText)), nil
	}
	var name, ticker string
	_ = db.QueryRowContext(ctx, `SELECT corporationName, tickerName FROM corporation WHERE corporationID = ?`, corpID).
		Scan(&name, &ticker)
	rules := evedb.SCCRulesCached(ctx, db)
	manager := evedb.SCCCanManageListing(ctx, db, cc.charID, corpID)
	l, has, err := evedb.GetSCCListing(ctx, db, corpID)
	if err != nil {
		return marshal.PyDict{}, err
	}

	state, status, warning := "none", "Not listed on the SCC Exchange.", ""
	switch {
	case has && l.Status == evedb.SCCListingListed:
		state = "listed"
		status = fmt.Sprintf("Listed in the %s sector at %s a share (IPO %s).", l.Sector,
			sccDeskWhole(l.Price()), sccDeskWhole(l.IPOPrice))
		if l.SecLowSince > 0 {
			by := time.Unix(l.SecLowSince+evedb.SCCSecGraceSeconds, 0).UTC().Format("2006-01-02 15:04")
			warning = fmt.Sprintf("Your pilots' average security status is at or below %.1f. Unless it rises above "+
				"%.1f by %s UTC, the corporation will be delisted.", rules.MinAvgSec, rules.MinAvgSec, by)
		}
	case has && l.Status == evedb.SCCListingApplied:
		state = "applied"
		ready := time.Unix(l.AppliedAt+int64(rules.ReviewMinutes*60), 0).UTC().Format("15:04")
		status = fmt.Sprintf("Application under review (%s sector); the decision is due by %s UTC.", l.Sector, ready)
	case has:
		state = l.StatusName()
		status = sccDeskSentence(l.StatusName()) + "."
		if l.Note != "" {
			status = sccDeskSentence(l.StatusName()) + ": " + l.Note + "."
		}
	}

	f, err := evedb.LoadSCCFundamentals(ctx, db, corpID)
	if err != nil {
		return marshal.PyDict{}, err
	}
	var checks []marshal.PyRep
	ready := f.Barred == ""
	for _, c := range evedb.SCCListingChecks(f, rules) {
		checks = append(checks, sccT(sccS(c.Label), sccS(c.Need), sccS(c.Have), sccB(c.OK)))
		ready = ready && c.OK
	}
	var sectors []marshal.PyRep
	for _, s := range evedb.SCCSectors {
		sectors = append(sectors, sccS(s))
	}
	open := state != "listed" && state != "applied"
	note := ""
	switch {
	case !open:
	case !manager:
		note = sccDeskManagerText
	case f.Barred != "":
		note = "The Commission will not list the corporation: " + f.Barred + "."
	case !ready:
		note = "The corporation does not meet every requirement yet."
	default:
		note = fmt.Sprintf("Applying charges the %s listing fee to the corporation's wallet. The Commission reviews "+
			"the application within %.0f minute(s) and writes to the CEO.", sccDeskISK(rules.ListingFee), rules.ReviewMinutes)
	}
	return sccDeskOK("playerCorp", sccB(true), "corpID", sccI(corpID), "name", sccS(name), "ticker", sccS(ticker),
		"state", sccS(state), "status", sccS(status), "warning", sccS(warning),
		"manager", sccB(manager), "canApply", sccB(open && manager && ready), "note", sccS(note),
		"fee", sccF(rules.ListingFee), "weeklyFee", sccF(rules.WeeklyFee),
		"checks", marshal.PyList{Items: checks}, "sectors", sccT(sectors...), "sector", sccS(l.Sector)), nil
}

// sccDeskApplyListing files the pilot's corporation's application in a sector and pays the fee.
func sccDeskApplyListing(ctx context.Context, cc *callCtx, sector string) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	db := cc.sqldb
	corpID := sccDeskCorp(ctx, cc)
	if !evedb.IsSCCPlayerCorp(ctx, db, corpID) {
		return marshal.PyDict{}, errSCCDesk(sccDeskNPCCorpText)
	}
	if !evedb.SCCCanManageListing(ctx, db, cc.charID, corpID) {
		return marshal.PyDict{}, errSCCDesk(sccDeskManagerText)
	}
	rules := evedb.LoadSCCRules(ctx, db)
	err := evedb.ApplyForListing(ctx, db, rules, corpID, cc.charID, sector)
	var inel *evedb.SCCIneligibleError
	switch {
	case err == nil:
	case errors.As(err, &inel):
		return marshal.PyDict{}, errSCCDesk("The Commission cannot accept the application yet: " +
			strings.Join(inel.Reasons, "; ") + ".")
	case errors.Is(err, evedb.ErrInsufficientFunds):
		return marshal.PyDict{}, errSCCDesk("The corporation's wallet cannot cover the " +
			sccDeskISK(rules.ListingFee) + " listing fee.")
	case errors.Is(err, evedb.ErrSCCAlreadyListed), errors.Is(err, evedb.ErrSCCBadSector),
		errors.Is(err, evedb.ErrSCCNotPlayerCorp):
		return marshal.PyDict{}, errSCCDesk(sccDeskSentence(err.Error()) + ".")
	default:
		return marshal.PyDict{}, err
	}
	if i := evedb.SCCSectorIndex(sector); i > 0 {
		sector = evedb.SCCSectors[i-1]
	}
	var name, ticker string
	_ = db.QueryRowContext(ctx, `SELECT corporationName, tickerName FROM corporation WHERE corporationID = ?`, corpID).
		Scan(&name, &ticker)
	_ = evedb.PostSCCBulletin(ctx, db, corpID, evedb.SCCBulletinApply,
		fmt.Sprintf("%s [%s] has applied for a listing in the %s sector", name, ticker, sector), false, 0)
	return sccDeskOK("message", sccS(fmt.Sprintf("Application filed and the %s listing fee paid. The Commission "+
		"reviews it within %.0f minute(s) and will write to the CEO.", sccDeskISK(rules.ListingFee), rules.ReviewMinutes))), nil
}
