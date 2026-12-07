package esp

// SCC Exchange admin page (/scc).
//
// The board of every listing, the application queue (Approve now / Reject), a per-listing
// drill-down (chart, depth, trades, filing, orders with cancel), the exchange's money and listing
// dials, the brokerage accounts, and the GM levers: list a corporation directly and delist one.
// Approving and delisting run through hooks into the game server so the letters, IPO offering,
// bulletins and client pushes match an in-game application.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	evedb "gurimoon/db"
)

// SCC hooks, set by the game server (cmd/gurimoon/sccexchange.go).
var (
	SCCApproveHook    func(corpID int64, relaxed bool) error
	SCCRejectHook     func(corpID int64, reason string) error
	SCCDelistHook     func(corpID int64, reason string) error
	SCCMailHook       func(charID int64, subject, body string)
	SCCRunFilingsHook func() error
	// SCCBotStatsHook lets a module add a line about its bot investors to
	// the admin page (rolebots: investors by style, makers).
	SCCBotStatsHook func(ctx context.Context) []SCCStatLine
)

// SCCStatLine is one label/value pair a module reports.
type SCCStatLine struct{ Label, Value string }

// sccSettingField is one dial on the settings form.
type sccSettingField struct {
	Key, Label, Unit, Help string
	Value                  string
	Step                   string
	Bool                   bool
}

func (s *Server) handleSCC(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if r.Method == http.MethodPost {
		s.handleSCCAction(w, r, ctx)
		return
	}
	board, err := evedb.SCCBoard(ctx, s.db, -1)
	if err != nil {
		s.render(w, "error.html", map[string]any{"Error": "SCC tables are not ready: " + err.Error(), "Page": "scc"})
		return
	}
	var listed, applied, other []evedb.SCCBoardRow
	for _, b := range board {
		switch b.Status {
		case evedb.SCCListingListed:
			listed = append(listed, b)
		case evedb.SCCListingApplied:
			applied = append(applied, b)
		default:
			other = append(other, b)
		}
	}
	type appRow struct {
		evedb.SCCBoardRow
		Fund     evedb.SCCFundamentals
		Problems []string
		ReadyAt  int64
		By       string
	}
	rules := evedb.LoadSCCRules(ctx, s.db)
	var apps []appRow
	for _, a := range applied {
		f, _ := evedb.LoadSCCFundamentals(ctx, s.db, a.CorpID)
		row := appRow{SCCBoardRow: a, Fund: f, Problems: evedb.SCCEligibility(f, rules),
			ReadyAt: a.AppliedAt + int64(rules.ReviewMinutes*60)}
		if a.AppliedBy != 0 {
			row.By = evedb.SCCOwnerName(ctx, s.db, a.AppliedBy)
		} else {
			row.By = "the SCC (admin)"
		}
		apps = append(apps, row)
	}

	data := map[string]any{
		"Page":     "scc",
		"Msg":      r.URL.Query().Get("msg"),
		"Summary":  evedb.LoadSCCSummary(ctx, s.db),
		"Listed":   listed,
		"Apps":     apps,
		"Other":    other,
		"Rules":    rules,
		"Sectors":  evedb.SCCSectors,
		"Settings": sccSettingFields(rules),
		"Hooks":    SCCApproveHook != nil,
		"Now":      time.Now().Unix(),
	}
	if bulletins, err := evedb.RecentSCCBulletins(ctx, s.db, 0, 25); err == nil {
		data["Bulletins"] = bulletins
	}
	if evs, err := evedb.RecentSCCEvents(ctx, s.db, 0, 0, 30); err == nil {
		data["Events"] = sccEventViews(ctx, s, evs)
	}
	data["Shocks"] = evedb.SCCEventShocks(ctx, s.db, evedb.SCCShockTauDefault)
	data["StopCounts"] = sccStopCounts(ctx, s)
	halted := map[int64]bool{}
	for _, l := range listed {
		if l.Halted(time.Now().Unix()) {
			halted[l.CorpID] = true
		}
	}
	data["HaltedSet"] = halted
	if climate, err := evedb.SCCClimateLatest(ctx, s.db); err == nil {
		data["Climate"] = climate
	}
	if SCCBotStatsHook != nil {
		data["BotStats"] = SCCBotStatsHook(ctx)
	}
	var sectorIdx []map[string]any
	for i, name := range append([]string{"Composite"}, evedb.SCCSectors...) {
		pts := evedb.SCCIndexSeriesCached(ctx, s.db, i, 2)
		row := map[string]any{"ID": i, "Name": name}
		if n := len(pts); n > 0 {
			row["Value"], row["Members"] = pts[n-1].Value, pts[n-1].Members
			if n > 1 && pts[n-2].Value > 0 {
				row["Change"] = (pts[n-1].Value/pts[n-2].Value - 1) * 100
			}
		}
		sectorIdx = append(sectorIdx, row)
	}
	data["Indices"] = sectorIdx
	if corps, err := evedb.ESPListCorps(ctx, s.db, "", 0, "player", corpPickerCap, 0); err == nil {
		data["Corps"] = corps
	}

	if corpID, _ := strconv.ParseInt(r.URL.Query().Get("corp"), 10, 64); corpID != 0 {
		data["Detail"] = s.sccDetail(ctx, corpID)
	}
	s.render(w, "scc.html", data)
}

// sccDetailOrders is how many open orders the drill-down lists.
const sccDetailOrders = 300

// sccDetailView is the drill-down for one listing.
type sccDetailView struct {
	CorpID    int64
	Name      string
	Ticker    string
	Listing   evedb.SCCListing
	Filing    evedb.SCCFiling
	HasFiling bool
	Prev      evedb.SCCFiling
	HasPrev   bool
	Depth     []sccDepthRow
	Trades    []sccTradeView
	Orders    []sccOrderView
	Holders   []sccHolderView
	Bulletins []evedb.SCCBulletin
	Band      evedb.SCCBand
	Events    []evedb.SCCEvent
	Stops     []sccStopView
	Shock     float64
	Halted    bool
}

// sccStopView is one armed stop on the drill-down.
type sccStopView struct {
	evedb.SCCStop
	Owner string
}

// sccEventView is one event on the admin page, with its ticker.
type sccEventView struct {
	evedb.SCCEvent
	KindLabel string
}

func sccEventViews(ctx context.Context, s *Server, evs []evedb.SCCEvent) []sccEventView {
	tick := map[int64]string{}
	out := make([]sccEventView, 0, len(evs))
	for _, e := range evs {
		t, ok := tick[e.CorpID]
		if !ok {
			_ = s.db.QueryRowContext(ctx, `SELECT tickerName FROM corporation WHERE corporationID = ?`, e.CorpID).Scan(&t)
			tick[e.CorpID] = t
		}
		e.Ticker = t
		out = append(out, sccEventView{SCCEvent: e, KindLabel: evedb.SCCEventKindLabel(e.Kind)})
	}
	return out
}

// sccStopCounts is armed stops per listing, for the board.
func sccStopCounts(ctx context.Context, s *Server) map[int64]int {
	out := map[int64]int{}
	rows, err := s.db.QueryContext(ctx, `SELECT corpID, COUNT(*) FROM sccStops WHERE state = 0 GROUP BY corpID`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if rows.Scan(&id, &n) == nil {
			out[id] = n
		}
	}
	return out
}

// sccDepthRow pairs the n-th bid with the n-th ask, so a template never
// indexes past the end of the shorter side.
type sccDepthRow struct {
	Bid, Ask       float64
	BidQty, AskQty int64
}

func pairDepth(bids, asks []evedb.SCCBookLevel) []sccDepthRow {
	out := make([]sccDepthRow, max(len(bids), len(asks)))
	for i, b := range bids {
		out[i].Bid, out[i].BidQty = b.Price, b.Qty
	}
	for i, a := range asks {
		out[i].Ask, out[i].AskQty = a.Price, a.Qty
	}
	return out
}

type sccTradeView struct {
	evedb.SCCTrade
	Buyer, Seller string
}

type sccOrderView struct {
	evedb.SCCOrderRow
	Owner string
}

type sccHolderView struct {
	Name   string
	Shares int64
	Pct    float64
}

func (s *Server) sccDetail(ctx context.Context, corpID int64) *sccDetailView {
	l, ok, _ := evedb.GetSCCListing(ctx, s.db, corpID)
	if !ok {
		return nil
	}
	d := &sccDetailView{CorpID: corpID, Listing: l, Band: evedb.SCCPriceBand(l.Reference(), evedb.LoadSCCConfig(ctx, s.db).BandPct)}
	_ = s.db.QueryRowContext(ctx, `SELECT corporationName, tickerName FROM corporation WHERE corporationID = ?`,
		corpID).Scan(&d.Name, &d.Ticker)
	d.Filing, d.HasFiling = evedb.LatestSCCFiling(ctx, s.db, corpID)
	if d.HasFiling {
		d.Prev, d.HasPrev = evedb.SCCFilingOn(ctx, s.db, corpID, d.Filing.Day-28)
	}
	bids, asks, _ := evedb.SCCDepth(ctx, s.db, corpID, 10)
	d.Depth = pairDepth(bids, asks)
	names := map[int64]string{}
	name := func(id int64) string {
		if n, ok := names[id]; ok {
			return n
		}
		n := evedb.SCCOwnerName(ctx, s.db, id)
		if id == corpID {
			n = "Treasury"
		}
		names[id] = n
		return n
	}
	trades, _ := evedb.RecentSCCTrades(ctx, s.db, corpID, 0, 30)
	for _, t := range trades {
		d.Trades = append(d.Trades, sccTradeView{t, name(t.BuyerID), name(t.SellerID)})
	}
	// The book as the admin reads it: a market maker's ladder can run to thousands of rows.
	orders, _ := evedb.ListShareOrdersN(ctx, s.db, corpID, 0, sccDetailOrders)
	for _, o := range orders {
		d.Orders = append(d.Orders, sccOrderView{o, name(o.OwnerID)})
	}
	if holders, err := evedb.BeneficialShareHolders(ctx, s.db, corpID); err == nil {
		var issued int64
		_ = s.db.QueryRowContext(ctx, `SELECT shares FROM corporation WHERE corporationID = ?`, corpID).Scan(&issued)
		for i, h := range holders {
			if i >= 15 {
				break
			}
			v := sccHolderView{Name: name(h.HolderID), Shares: h.Shares}
			if issued > 0 {
				v.Pct = float64(h.Shares) * 100 / float64(issued)
			}
			d.Holders = append(d.Holders, v)
		}
	}
	d.Bulletins, _ = evedb.RecentSCCBulletins(ctx, s.db, corpID, 15)
	d.Events, _ = evedb.RecentSCCEvents(ctx, s.db, corpID, 0, 15)
	d.Shock = evedb.SCCEventShock(ctx, s.db, corpID, evedb.SCCShockTauDefault)
	d.Halted = l.Halted(time.Now().Unix())
	if stops, err := evedb.ListShareStops(ctx, s.db, corpID, 0, true, 50); err == nil {
		for _, st := range stops {
			d.Stops = append(d.Stops, sccStopView{st, name(st.OwnerID)})
		}
	}
	return d
}

func sccSettingFields(r evedb.SCCRules) []sccSettingField {
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	return []sccSettingField{
		{Key: evedb.SettingSCCEnabled, Label: "Exchange open", Value: b(r.Enabled), Bool: true,
			Help: "Closed: no new applications or reviews. Open orders, expiry and filings keep running."},
		{Key: evedb.SettingSCCBotsEnabled, Label: "Bots trade", Value: b(r.BotsEnabled), Bool: true,
			Help: "Turns the rolebots investors, market makers and listing CEOs off without closing the market."},
		{Key: evedb.SettingSCCBotMakers, Label: "Bot market makers", Value: strconv.Itoa(r.BotMakers), Step: "1",
			Help: "Greedy traders that quote both sides; this is the liquidity a pilot meets at 3 a.m."},
		{Key: evedb.SettingSCCBrokerFee, Label: "Broker fee", Value: f(r.BrokerFee), Step: "0.0001",
			Help: "Fraction of order value at placement (0.005 = 0.5%)."},
		{Key: evedb.SettingSCCTxTax, Label: "Transaction tax", Value: f(r.TxTax), Step: "0.0001",
			Help: "Fraction of the seller's proceeds, per fill."},
		{Key: evedb.SettingSCCBandPct, Label: "Price band", Value: f(r.BandPct), Step: "0.01",
			Help: "An order more than this fraction off the prior close is refused."},
		{Key: evedb.SettingSCCListingFee, Label: "Listing fee", Unit: "ISK", Value: f(r.ListingFee), Step: "1",
			Help: "Charged on application, refunded on rejection."},
		{Key: evedb.SettingSCCWeeklyFee, Label: "Weekly maintenance", Unit: "ISK", Value: f(r.WeeklyFee), Step: "1"},
		{Key: evedb.SettingSCCGraceDays, Label: "Maintenance grace", Unit: "days", Value: f(r.GraceDays), Step: "0.5"},
		{Key: evedb.SettingSCCReviewMinutes, Label: "Review period", Unit: "minutes", Value: f(r.ReviewMinutes), Step: "1"},
		{Key: evedb.SettingSCCMinAgeDays, Label: "Minimum age", Unit: "days", Value: f(r.MinAgeDays), Step: "0.5"},
		{Key: evedb.SettingSCCMinMembers, Label: "Minimum pilots", Value: strconv.Itoa(r.MinMembers), Step: "1"},
		{Key: evedb.SettingSCCMinNAV, Label: "Minimum NAV", Unit: "ISK", Value: f(r.MinNAV), Step: "1"},
		{Key: evedb.SettingSCCMinAvgSec, Label: "Security floor", Unit: "average", Value: f(r.MinAvgSec), Step: "0.1",
			Help: "A corporation whose pilots average this security status or lower cannot list; a listed one that stays there for 24 hours is delisted. Skip thresholds does not waive it."},
		{Key: evedb.SettingSCCNewsPerDay, Label: "News ticker cap", Unit: "a day", Value: strconv.Itoa(r.NewsPerDay), Step: "1",
			Help: "How many SCC bulletins a day may also run in the client's news ticker."},
		{Key: evedb.SettingSCCEventsEnabled, Label: "Material events", Value: b(r.Events.Enabled), Bool: true,
			Help: "Losses, wars, towers, outposts, CEO changes and the rest reach the market as disclosures with a weight."},
		{Key: evedb.SettingSCCEventMinSeverity, Label: "Event threshold", Value: f(r.Events.MinSeverity), Step: "0.01",
			Help: "An event weighing less than this (0..1) is not filed at all."},
		{Key: evedb.SettingSCCHaltSeverity, Label: "Halt threshold", Value: f(r.Events.HaltSeverity), Step: "0.05",
			Help: "An event at least this heavy halts the stock. Above 1 never halts."},
		{Key: evedb.SettingSCCHaltMinutes, Label: "Halt length", Unit: "minutes at weight 1", Value: f(r.Events.HaltMinutes), Step: "1",
			Help: "Scaled by the event's weight, never under 5 or over 30 minutes."},
		{Key: evedb.SettingSCCHaltCooldownMinutes, Label: "Halt cooldown", Unit: "minutes", Value: f(r.Events.HaltCooldownMinutes), Step: "1",
			Help: "No stock is halted again by an event inside this window: a pirate cannot keep one frozen."},
		{Key: evedb.SettingSCCStopsEnabled, Label: "Stop orders", Value: b(r.Stops.Enabled), Bool: true,
			Help: "Off refuses new stops; armed ones keep firing."},
		{Key: evedb.SettingSCCMaxStopsPerOwner, Label: "Stops per owner", Value: strconv.Itoa(r.Stops.MaxPerOwner), Step: "1"},
		{Key: evedb.SettingSCCMaxOrdersPerOwner, Label: "Orders per owner", Value: strconv.Itoa(r.MaxOrdersPerOwner), Step: "1",
			Help: "Orders one pilot, bot or corporation may have waiting at once, across every listing. 0 = no cap."},
		{Key: evedb.SettingSCCDeskLiveMs, Label: "Desk tape poll", Unit: "ms", Value: strconv.Itoa(r.DeskLiveMs), Step: "500",
			Help: "How often every open station desk asks for new trades (1000-60000). Raise it if a crowd of open desks loads the server."},
		{Key: evedb.SettingSCCDeskBoardMs, Label: "Desk board poll", Unit: "ms", Value: strconv.Itoa(r.DeskBoardMs), Step: "1000",
			Help: "How often every open station desk reloads the board, the movers and the open stock (3000-600000)."},
	}
}

func (s *Server) handleSCCAction(w http.ResponseWriter, r *http.Request, ctx context.Context) {
	if err := r.ParseForm(); err != nil {
		http.Redirect(w, r, "/scc?msg="+url.QueryEscape("Bad form: "+err.Error()), http.StatusSeeOther)
		return
	}
	back := "/scc"
	corpID := espFormInt(r, "corpID")
	var msg string
	hooksDown := "The game server has not wired the SCC hooks — this action is unavailable."
	switch r.FormValue("action") {
	case "approve":
		if SCCApproveHook == nil {
			msg = hooksDown
			break
		}
		if err := SCCApproveHook(corpID, r.FormValue("relaxed") != ""); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = "Reviewed. The CEO has the SCC's letter; an approval put the IPO offering on the book."
			back = "/scc?corp=" + strconv.FormatInt(corpID, 10)
		}
	case "reject":
		if SCCRejectHook == nil {
			msg = hooksDown
			break
		}
		reason := strings.TrimSpace(r.FormValue("reason"))
		if reason == "" {
			reason = "declined by the Commission"
		}
		if err := SCCRejectHook(corpID, reason); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = "Application declined and the fee refunded."
		}
	case "forcelist":
		if SCCApproveHook == nil {
			msg = hooksDown
			break
		}
		if err := evedb.ForceSCCApplication(ctx, s.db, corpID, r.FormValue("sector")); err != nil {
			msg = "Error: " + err.Error()
			break
		}
		if err := SCCApproveHook(corpID, r.FormValue("relaxed") != ""); err != nil {
			msg = "Filed, but the review refused it: " + err.Error()
			break
		}
		l, _, _ := evedb.GetSCCListing(ctx, s.db, corpID)
		if l.Status == evedb.SCCListingListed {
			msg = fmt.Sprintf("Listed at an IPO price of %s ISK.", formatISK(l.IPOPrice))
		} else {
			msg = "The review declined it: " + l.Note
		}
		back = "/scc?corp=" + strconv.FormatInt(corpID, 10)
	case "delist":
		if SCCDelistHook == nil {
			msg = hooksDown
			break
		}
		reason := strings.TrimSpace(r.FormValue("reason"))
		if reason == "" {
			reason = "delisted by the Commission"
		}
		if err := SCCDelistHook(corpID, reason); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = "Delisted. Every order was cancelled and refunded; the register is untouched."
		}
	case "cancel":
		if _, err := evedb.CancelShareOrder(ctx, s.db, espFormInt(r, "orderID"), 0); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = "Order cancelled and its escrow returned."
		}
		back = "/scc?corp=" + strconv.FormatInt(corpID, 10)
	case "settings":
		for _, f := range sccSettingFields(evedb.LoadSCCRules(ctx, s.db)) {
			v := strings.TrimSpace(r.FormValue(f.Key))
			if f.Bool {
				v = "0"
				if r.FormValue(f.Key) != "" {
					v = "1"
				}
			} else if v == "" {
				continue
			} else if _, err := strconv.ParseFloat(v, 64); err != nil {
				msg = fmt.Sprintf("%s: %q is not a number", f.Label, v)
				break
			}
			if err := evedb.SetServerSetting(ctx, s.db, f.Key, v); err != nil {
				msg = "Error: " + err.Error()
				break
			}
		}
		evedb.SCCSettingsForget() // the desks and pages read the dials through a short memo
		if msg == "" {
			msg = "Settings saved."
		}
	case "file":
		if SCCRunFilingsHook == nil {
			msg = hooksDown
			break
		}
		if err := SCCRunFilingsHook(); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = "Filings, ratings and indices recomputed."
		}
	case "halt":
		mins := espFormInt(r, "minutes")
		if mins <= 0 {
			mins = 15
		}
		reason := strings.TrimSpace(r.FormValue("reason"))
		if reason == "" {
			reason = "Halted by the Commission"
		}
		if err := evedb.SetSCCHalt(ctx, s.db, corpID, time.Now().Unix()+mins*60, reason); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = fmt.Sprintf("Trading halted for %d minutes. Cancels still go through.", mins)
		}
		back = "/scc?corp=" + strconv.FormatInt(corpID, 10)
	case "resume":
		if err := evedb.SetSCCHalt(ctx, s.db, corpID, 0, ""); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = "Trading resumed."
		}
		back = "/scc?corp=" + strconv.FormatInt(corpID, 10)
	case "cancelstop":
		if err := evedb.CancelShareStop(ctx, s.db, espFormInt(r, "stopID"), 0); err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = "Stop disarmed."
		}
		back = "/scc?corp=" + strconv.FormatInt(corpID, 10)
	case "purge":
		tr, or, err := evedb.PurgeSCCHistory(ctx, s.db)
		if err != nil {
			msg = "Error: " + err.Error()
		} else {
			msg = fmt.Sprintf("Dropped %d trades and %d closed orders older than %d days.", tr, or, evedb.SCCTradeRetentionDays)
		}
	default:
		msg = "Unknown action."
	}
	if strings.Contains(back, "?") {
		back += "&msg=" + url.QueryEscape(msg)
	} else {
		back += "?msg=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) handleSCCChart(w http.ResponseWriter, r *http.Request) {
	serveSCCChart(w, r, s.db, sccAdminTheme, "admin")
}
