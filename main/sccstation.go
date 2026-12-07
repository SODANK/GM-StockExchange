package main

// The station desk: the "sccExchange" RPC service (moduleServices) behind the Stock Exchange
// button the client patch (sccstation_clientpy.go) puts back in the station lobby. The station's
// owner runs the desk (evedb.SCCDeskOperator) and its broker fee follows the pilot's standing
// toward it; the Secure Commerce Commission stays the regulator. The client calls it as
// eve.RemoteSvc('sccExchange').<Method>(...):
//
//   GetBoard()                               -> the listed board, the composite, browser links,
//                                               the operator and the pilot's fee, the movers,
//                                               the pilot's watchlist
//   GetStock(corpID)                         -> quote, today's limits, depth, last trades, events,
//                                               the pilot's free shares and wallet
//   GetChart(corpID, days)                   -> one bar a day for the chart, fair value, limits,
//                                               company-news days
//   GetPortfolio()                           -> where the pilot stands: holdings, waiting orders,
//                                               automatic orders, recent trades
//   Preview(corpID, isBuy, qty, price, days) -> the order worked out: the figures for the order
//                                               form and its words; days 0 is Immediate
//   Place(corpID, isBuy, qty, price, days)   -> the order, through PlaceShareOrder at the desk's fee
//   GetLive(sinceTradeID, wantQuotes)        -> the live tape: fills since the cursor, and the
//                                               quotes when asked for
//   GetWire()                                -> the exchange-wide news wire
//   Cancel(orderID)                          -> cancels one of the pilot's waiting orders
//   Watch(corpID, on)                        -> stars or unstars a stock; the watchlist
//   GetListing()                             -> the pilot's corporation and the SCC: its listing,
//                                               each requirement against its books, whether this
//                                               pilot may apply (sccstation_listing.go)
//   ApplyListing(sector)                     -> files the corporation's application and pays the
//                                               listing fee; the CEO or a Director only
//   ClientError(text)                        -> None; logs a client patch traceback
//
// Every answer is a dict with 'ok' and 'reason', so a refusal reads as a line in the panel rather
// than an error box. The desk is open only to a pilot docked at a station whose operation offers
// the Stock Exchange service (bit 256) and who passes the station's own access rules. The desk is
// the only place to trade or list: the in-game browser pages are read-only. The session is the
// pilot's identity, so nothing is typed in to prove who is asking. Every rule of a trade is
// PlaceShareOrder's.
//
// Registered from init() through nil-by-default seams: a build without this module has no
// sccExchange service and pushes no patch.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	evedb "gurimoon/db"
	"gurimoon/marshal"
	"gurimoon/server"
	"gurimoon/server/character"
)

// sccDeskUp is set once the exchange's tables are in place (startSCCExchange).
var sccDeskUp atomic.Bool

func init() {
	moduleServices["sccExchange"] = handleSCCStationCall
	character.RegisterModuleClientPatch("sccexchange", sccStationPy)
}

const (
	sccDeskDepth      = 7  // order book levels each side, as the stock page
	sccDeskTrades     = 10 // last trades on the quote
	sccDeskMyTrades   = 15 // recent trades on the portfolio
	sccDeskEvents     = 40
	sccDeskEventDays  = 30
	sccDeskStops      = 20
	sccDeskMovers     = 3
	sccDeskLiveTrades = 40
	sccDeskWireItems  = 30
	sccDeskCallBudget = 10 * time.Second
)

// errSCCDesk is a refusal shown to the pilot as is.
type errSCCDesk string

func (e errSCCDesk) Error() string { return string(e) }

const (
	sccDeskClosedText = "The Stock Exchange desk is only open at stations that offer it."
	sccDeskNotListed  = "That corporation is not listed on the exchange."
)

func handleSCCStationCall(cc *callCtx) error {
	args := cc.cs.ArgTuple.Items
	arg := func(i int) marshal.PyRep {
		if i < len(args) {
			return args[i]
		}
		return marshal.PyNone{}
	}
	if cc.cs.Method == "ClientError" {
		// The client patch's tracebacks: its own log reaches only a running logserver.exe.
		text, _ := pyStr(arg(0))
		if len(text) > 4000 {
			text = text[len(text)-4000:]
		}
		log.Printf("[%s] scc desk client error char=%d:\n%s", cc.addr, cc.charID, text)
		return server.SendCallRsp(cc.c, cc.pkt, cc.accountID, marshal.PyNone{})
	}

	ctx, cancel := context.WithTimeout(context.Background(), sccDeskCallBudget)
	defer cancel()
	var rep marshal.PyDict
	var err error
	switch cc.cs.Method {
	case "GetBoard":
		rep, err = sccDeskBoard(ctx, cc)
	case "GetStock":
		rep, err = sccDeskStock(ctx, cc, argInt64(arg(0)))
	case "GetChart":
		rep, err = sccDeskChart(ctx, cc, argInt64(arg(0)), int(argInt64(arg(1))))
	case "GetPortfolio":
		rep, err = sccDeskPortfolio(ctx, cc)
	case "Preview":
		rep, err = sccDeskPreview(ctx, cc, sccDeskOrderArgs(arg))
	case "Place":
		rep, err = sccDeskPlace(ctx, cc, sccDeskOrderArgs(arg))
	case "Cancel":
		rep, err = sccDeskCancel(ctx, cc, argInt64(arg(0)))
	case "Watch":
		rep, err = sccDeskWatch(ctx, cc, argInt64(arg(0)), sccArgBool(arg(1)))
	case "GetLive":
		rep, err = sccDeskLive(ctx, cc, argInt64(arg(0)), sccArgBool(arg(1)), len(args) > 1)
	case "GetWire":
		rep, err = sccDeskWire(ctx, cc)
	case "GetListing":
		rep, err = sccDeskListing(ctx, cc)
	case "ApplyListing":
		sector, _ := pyStr(arg(0))
		rep, err = sccDeskApplyListing(ctx, cc, sector)
	default:
		server.RecordUnhandled(cc.addr, "sccExchange", cc.cs, false)
		return server.SendCallException(cc.c, cc.pkt, cc.accountID, nil)
	}
	if err != nil {
		var pe errSCCDesk
		if !errors.As(err, &pe) {
			log.Printf("[%s] sccExchange.%s char=%d: %v", cc.addr, cc.cs.Method, cc.charID, err)
			err = errSCCDesk("The Stock Exchange desk could not answer just now.")
		}
		rep = sccDeskDict("ok", marshal.PyBool{Value: false}, "reason", marshal.PyString{Value: err.Error()})
	}
	return server.SendCallRsp(cc.c, cc.pkt, cc.accountID, rep)
}

// sccDeskOpen checks the pilot may use the desk where they are: the exchange is up and switched
// on, and they are docked at a station offering the service whose access rules let them in.
// Every desk call asks, the live tape every few seconds, so a pilot let in is remembered for
// sccDeskGateTTL (sccDeskGates); a refusal is always asked again.
func sccDeskOpen(ctx context.Context, cc *callCtx) error {
	if !sccDeskUp.Load() || cc.sqldb == nil {
		return errSCCDesk("The Stock Exchange is closed.")
	}
	if !evedb.SCCEnabledCached(ctx, cc.sqldb) {
		return errSCCDesk("The exchange is closed by the Commission for now.")
	}
	if cc.stationID == nil || *cc.stationID == 0 {
		return errSCCDesk(sccDeskClosedText)
	}
	key := sccDeskKey{cc.charID, *cc.stationID}
	if sccDeskGates.fresh(key) {
		return nil
	}
	// The station half is one rule with the bots' (evedb.SCCDeskRefusal).
	why, err := evedb.SCCDeskRefusal(ctx, cc.sqldb, cc.charID, *cc.stationID)
	if errors.Is(err, evedb.ErrSCCNoDesk) {
		return errSCCDesk(sccDeskClosedText)
	}
	if err != nil {
		return err
	}
	if why != "" {
		return errSCCDesk(why)
	}
	sccDeskGates.put(key, struct{}{})
	return nil
}

// sccDeskOperator is who runs the desk where the pilot is docked, and the pilot's fee there.
// Call it after sccDeskOpen. It reads the station's owner and the pilot's standings, which
// change slowly, so it is remembered per pilot and station for sccDeskOperatorTTL.
func sccDeskOperator(ctx context.Context, cc *callCtx, cfg evedb.SCCConfig) evedb.SCCOperator {
	key := sccDeskKey{cc.charID, *cc.stationID}
	if op, ok := sccDeskOperators.get(key); ok && op.BaseRate == cfg.BrokerFee {
		return op
	}
	op := evedb.SCCDeskOperator(ctx, cc.sqldb, cc.charID, *cc.stationID, cfg.BrokerFee)
	if ctx.Err() == nil {
		sccDeskOperators.put(key, op)
	}
	return op
}

// sccDeskKey is a pilot at a station.
type sccDeskKey struct{ charID, stationID int64 }

const (
	sccDeskGateTTL     = 20 * time.Second
	sccDeskOperatorTTL = time.Minute
	// sccDeskMemoMax bounds each per-pilot memo. Entries outlive their TTL only until the next
	// insert past this size sweeps them, so the memo is never larger than the pilots who used a
	// desk in the last minute, and never larger than this.
	sccDeskMemoMax = 4096
)

var (
	sccDeskGates     = newSCCDeskMemo[struct{}](sccDeskGateTTL)
	sccDeskOperators = newSCCDeskMemo[evedb.SCCOperator](sccDeskOperatorTTL)
)

// sccDeskMemo is a small per-pilot memo with a TTL and a size bound.
type sccDeskMemo[T any] struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[sccDeskKey]sccDeskMemoEntry[T]
}

type sccDeskMemoEntry[T any] struct {
	v  T
	at time.Time
}

func newSCCDeskMemo[T any](ttl time.Duration) *sccDeskMemo[T] {
	return &sccDeskMemo[T]{ttl: ttl, m: map[sccDeskKey]sccDeskMemoEntry[T]{}}
}

func (d *sccDeskMemo[T]) get(k sccDeskKey) (T, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.m[k]
	if !ok || time.Since(e.at) >= d.ttl {
		var zero T
		return zero, false
	}
	return e.v, true
}

func (d *sccDeskMemo[T]) fresh(k sccDeskKey) bool {
	_, ok := d.get(k)
	return ok
}

func (d *sccDeskMemo[T]) put(k sccDeskKey, v T) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.m) >= sccDeskMemoMax {
		for key, e := range d.m {
			if time.Since(e.at) >= d.ttl {
				delete(d.m, key)
			}
		}
		if len(d.m) >= sccDeskMemoMax {
			d.m = map[sccDeskKey]sccDeskMemoEntry[T]{}
		}
	}
	d.m[k] = sccDeskMemoEntry[T]{v: v, at: time.Now()}
}

// sccDeskOperatorDict is the operator strip: who runs the desk, the pilot's standing and fee, in
// figures and in words.
func sccDeskOperatorDict(op evedb.SCCOperator, cfg evedb.SCCConfig) marshal.PyDict {
	name := op.Name
	if name == "" {
		name = "the station's owners"
	}
	who := "This Stock Exchange desk is run by " + name
	if op.FactionName != "" {
		who += ", of the " + op.FactionName
	}
	who += ". Shares are cleared, rated and taxed by the Secure Commerce Commission."
	var why string
	switch {
	case op.CorpID == 0:
		why = "You pay the base broker fee here."
	case op.PlayerOwned:
		why = fmt.Sprintf("The fee follows the standing %s has set toward you (%s): better standing, lower fee.",
			name, sccDeskStanding(op.CorpStanding))
	case op.FactionID != 0:
		why = fmt.Sprintf("The fee follows your standing toward the %s (%s) and %s (%s): better standing, lower fee.",
			op.FactionName, sccDeskStanding(op.FactionStanding), name, sccDeskStanding(op.CorpStanding))
	default:
		why = fmt.Sprintf("The fee follows your standing toward %s (%s): better standing, lower fee.",
			name, sccDeskStanding(op.CorpStanding))
	}
	next := op.RateAt(1)
	if op.CorpID != 0 && next < op.Rate {
		why += " One more point of standing would make it " + sccDeskRate(next) + "."
	}
	return sccDeskDict(
		"corpID", sccI(op.CorpID), "name", sccS(name), "factionID", sccI(op.FactionID), "faction", sccS(op.FactionName),
		"factionStanding", sccF(op.FactionStanding), "corpStanding", sccF(op.CorpStanding),
		"playerOwned", sccB(op.PlayerOwned), "base", sccF(op.BaseRate), "rate", sccF(op.Rate), "next", sccF(next),
		"tax", sccF(cfg.TxTax), "who", sccS(who), "why", sccS(why))
}

// sccDeskRate words a fee rate: 0.0031 is "0.31%".
func sccDeskRate(r float64) string { return strconv.FormatFloat(r*100, 'f', 2, 64) + "%" }

// sccDeskStanding words a standing with its sign: "+4.20", "-1.50", "0.00".
func sccDeskStanding(s float64) string {
	if s > 0 {
		return fmt.Sprintf("+%.2f", s)
	}
	return fmt.Sprintf("%.2f", s)
}

// ─── replies ────────────────────────────────────────────────────────────────

func sccDeskDict(kv ...any) marshal.PyDict {
	d := marshal.PyDict{}
	for i := 0; i+1 < len(kv); i += 2 {
		d.Items = append(d.Items, marshal.DictEntry{Key: marshal.PyString{Value: kv[i].(string)}, Value: kv[i+1].(marshal.PyRep)})
	}
	return d
}

func sccDeskOK(kv ...any) marshal.PyDict {
	return sccDeskDict(append([]any{"ok", marshal.PyBool{Value: true}, "reason", marshal.PyString{Value: ""}}, kv...)...)
}

func sccI(v int64) marshal.PyRep {
	if v < 0 {
		return marshal.PyReal{Value: float64(v)} // PyInt is unsigned on the wire
	}
	return marshal.PyInt{Value: uint64(v)}
}
func sccF(v float64) marshal.PyRep { return marshal.PyReal{Value: v} }
func sccS(v string) marshal.PyRep  { return marshal.PyString{Value: v} }
func sccB(v bool) marshal.PyRep    { return marshal.PyBool{Value: v} }
func sccT(items ...marshal.PyRep) marshal.PyRep {
	return marshal.PyTuple{Items: items}
}

// sccDeskYMD is a candle day as (year, month, day), what the client's ChartDirector chartTime takes.
func sccDeskYMD(day int) marshal.PyRep {
	t := time.Unix(int64(day)*86400, 0).UTC()
	return sccT(sccI(int64(t.Year())), sccI(int64(t.Month())), sccI(int64(t.Day())))
}

// sccDeskURL is a page of the Exchange site on Galnet, opened in the in-game browser.
func sccDeskURL(path string, kv ...string) string {
	u := evedb.GalnetHost + path
	if len(kv) == 0 {
		return u
	}
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return u + "?" + q.Encode()
}

// ─── reads ──────────────────────────────────────────────────────────────────

func sccDeskBoard(ctx context.Context, cc *callCtx) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	now := time.Now().Unix()
	board := evedb.SCCBoardCached(ctx, cc.sqldb)
	var rows []marshal.PyRep
	for _, r := range board {
		up, hasFair := evedb.SCCBoardUpside(r)
		rows = append(rows, sccT(sccI(r.CorpID), sccS(r.Ticker), sccS(r.Name), sccF(r.Price), sccF(r.Change),
			sccI(r.Volume1d), sccF(r.MarketCap), sccF(evedb.SCCBoardFairValue(r)), sccF(up), sccB(hasFair),
			sccB(r.Halted(now)), sccS(r.Sector)))
	}
	sum := evedb.SCCSummaryCached(ctx, cc.sqldb)
	// The browser pages are the market's read-only views; trading and listing are the desk's.
	links := sccDeskDict(
		"floor", sccS(sccDeskURL("/scc/")),
		"listings", sccS(sccDeskURL("/scc/listings")),
		"disclosures", sccS(sccDeskURL("/scc/disclosures")),
		"macro", sccS(sccDeskURL("/scc/macro")),
		"tape", sccS(sccDeskURL("/scc/tape")))
	rules := evedb.SCCRulesCached(ctx, cc.sqldb)
	cfg := rules.SCCConfig
	mv := evedb.SCCBoardMovers(board, sccDeskMovers)
	mover := func(rs []evedb.SCCBoardRow) marshal.PyRep {
		var out []marshal.PyRep
		for _, r := range rs {
			out = append(out, sccT(sccI(r.CorpID), sccS(r.Ticker), sccF(r.Change), sccI(r.Volume1d), sccS(r.Name), sccF(r.Price)))
		}
		return marshal.PyList{Items: out}
	}
	var sectors []marshal.PyRep
	for _, name := range evedb.SCCSectors {
		sectors = append(sectors, sccS(name))
	}
	return sccDeskOK("rows", marshal.PyList{Items: rows}, "composite", sccF(sum.Composite),
		"compositePrev", sccF(sum.CompositePrev), "urls", links,
		"operator", sccDeskOperatorDict(sccDeskOperator(ctx, cc, cfg), cfg),
		"movers", sccDeskDict("up", mover(mv.Up), "down", mover(mv.Down), "active", mover(mv.Active)),
		"sectors", marshal.PyList{Items: sectors}, "watch", sccDeskWatchList(ctx, cc),
		// How often the panel polls: the server's to say, so a crowded server can slow every
		// open desk at once (scc.deskLiveMs, scc.deskBoardMs).
		"livePollMs", sccI(int64(rules.DeskLiveMs)), "boardPollMs", sccI(int64(rules.DeskBoardMs))), nil
}

// sccDeskLive is the live tape: the exchange's fills since the client's cursor, each with its move
// against the prior close, and the board's quotes when the panel asks for them (wantQuotes), so
// the tape has something to scroll between trades. The first call (since 0) answers only the
// cursor and the quotes: the panel starts its tape from now. A panel from before wantQuotes
// (one argument) gets the quotes on the old rule.
func sccDeskLive(ctx context.Context, cc *callCtx, since int64, wantQuotes, hasWant bool) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	board := evedb.SCCBoardCached(ctx, cc.sqldb)
	byID := make(map[int64]evedb.SCCBoardRow, len(board))
	for _, r := range board {
		byID[r.CorpID] = r
	}
	var trades []evedb.SCCTrade
	cursor := since
	if since <= 0 && hasWant {
		latest, err := evedb.SCCLatestTradeID(ctx, cc.sqldb)
		if err != nil {
			return marshal.PyDict{}, err
		}
		cursor = latest
	} else {
		var err error
		trades, err = evedb.SCCTradesSince(ctx, cc.sqldb, since, sccDeskLiveTrades)
		if err != nil {
			return marshal.PyDict{}, err
		}
	}
	var ts []marshal.PyRep
	for _, t := range trades {
		cursor = max(cursor, t.TradeID)
		r, ok := byID[t.CorpID]
		if !ok {
			continue
		}
		change := 0.0
		if ref := r.Reference(); ref > 0 {
			change = t.Price/ref - 1
		}
		ts = append(ts, sccT(sccI(t.TradeID), sccI(t.CorpID), sccS(r.Ticker), sccI(t.Qty), sccF(t.Price), sccF(change)))
	}
	var qs []marshal.PyRep
	if !hasWant {
		wantQuotes = since == 0 || len(trades) == 0 || time.Now().Unix()%4 == 0
	}
	if wantQuotes || since <= 0 {
		for _, r := range board {
			qs = append(qs, sccT(sccI(r.CorpID), sccS(r.Ticker), sccF(r.Price), sccF(r.Change)))
		}
	}
	return sccDeskOK("cursor", sccI(cursor), "trades", marshal.PyList{Items: ts}, "quotes", marshal.PyList{Items: qs}), nil
}

// sccDeskWire is the exchange-wide news: the Commission's bulletins on every listing, newest
// first, with repeats folded into one line.
func sccDeskWire(ctx context.Context, cc *callCtx) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	tickers := map[int64]string{}
	for _, r := range evedb.SCCBoardCached(ctx, cc.sqldb) {
		tickers[r.CorpID] = r.Ticker
	}
	bs, err := evedb.RecentSCCBulletins(ctx, cc.sqldb, 0, sccDeskWireItems)
	if err != nil {
		return marshal.PyDict{}, err
	}
	var news []evedb.SCCNewsItem
	for _, b := range bs {
		news = append(news, evedb.SCCNewsItem{At: b.At, CorpID: b.CorpID, Kind: b.Kind, Text: b.Text})
	}
	var out []marshal.PyRep
	for _, n := range evedb.SCCDedupeNews(news) {
		out = append(out, sccT(sccS(time.Unix(n.At, 0).UTC().Format("Jan 2 15:04")), sccI(n.CorpID), sccS(tickers[n.CorpID]),
			sccS(sccDeskSentence(n.Kind)), sccS(n.Text), sccI(int64(n.Count))))
	}
	return sccDeskOK("wire", marshal.PyList{Items: out}), nil
}

// sccDeskWatchList is the pilot's starred corporations, as a list of IDs.
func sccDeskWatchList(ctx context.Context, cc *callCtx) marshal.PyRep {
	ids, _ := evedb.SCCWatchList(ctx, cc.sqldb, cc.charID)
	var out []marshal.PyRep
	for _, id := range ids {
		out = append(out, sccI(id))
	}
	return marshal.PyList{Items: out}
}

func sccDeskWatch(ctx context.Context, cc *callCtx, corpID int64, on bool) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	if on {
		if l, ok, err := evedb.GetSCCListing(ctx, cc.sqldb, corpID); err != nil {
			return marshal.PyDict{}, err
		} else if !ok || l.Status != evedb.SCCListingListed {
			return marshal.PyDict{}, errSCCDesk(sccDeskNotListed)
		}
	}
	if err := evedb.SCCSetWatch(ctx, cc.sqldb, cc.charID, corpID, on); err != nil {
		if errors.Is(err, evedb.ErrSCCWatchFull) {
			return marshal.PyDict{}, errSCCDesk(fmt.Sprintf("Your watchlist is full (%d stocks). Unstar one first.", evedb.SCCWatchMax))
		}
		return marshal.PyDict{}, err
	}
	return sccDeskOK("watch", sccDeskWatchList(ctx, cc)), nil
}

func sccDeskStock(ctx context.Context, cc *callCtx, corpID int64) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	l, ok, err := evedb.GetSCCListing(ctx, cc.sqldb, corpID)
	if err != nil {
		return marshal.PyDict{}, err
	}
	if !ok || l.Status != evedb.SCCListingListed {
		return marshal.PyDict{}, errSCCDesk(sccDeskNotListed)
	}
	var row evedb.SCCBoardRow
	for _, r := range evedb.SCCBoardCached(ctx, cc.sqldb) {
		if r.CorpID == corpID {
			row = r
		}
	}
	cfg := evedb.SCCConfigCached(ctx, cc.sqldb)
	band := evedb.SCCPriceBand(l.Reference(), cfg.BandPct)
	bids, asks, err := evedb.SCCDepth(ctx, cc.sqldb, corpID, sccDeskDepth)
	if err != nil {
		return marshal.PyDict{}, err
	}
	levels := func(ls []evedb.SCCBookLevel) marshal.PyRep {
		var out []marshal.PyRep
		for _, x := range ls {
			out = append(out, sccT(sccF(x.Price), sccI(x.Qty), sccI(int64(x.Orders))))
		}
		return marshal.PyList{Items: out}
	}
	trades, _ := evedb.RecentSCCTrades(ctx, cc.sqldb, corpID, 0, sccDeskTrades)
	var tr []marshal.PyRep
	for _, t := range trades {
		tr = append(tr, sccT(sccI(t.At), sccS(time.Unix(t.At, 0).UTC().Format("Jan 2 15:04")), sccI(t.Qty), sccF(t.Price)))
	}
	events, _ := evedb.RecentSCCEvents(ctx, cc.sqldb, corpID, time.Now().Unix()-sccDeskEventDays*86400, sccDeskEvents)
	var news []evedb.SCCNewsItem
	for _, e := range events {
		news = append(news, evedb.SCCNewsItem{At: e.At, CorpID: e.CorpID, Kind: e.Kind, Severity: e.Severity, Text: e.Text})
	}
	var ev []marshal.PyRep
	for _, n := range evedb.SCCDedupeNews(news) {
		ev = append(ev, sccT(sccS(time.Unix(n.At, 0).UTC().Format("Jan 2")), sccS(evedb.SCCEventKindLabel(n.Kind)),
			sccF(n.Severity), sccS(n.Text), sccI(int64(n.Count))))
	}
	var bestBid, bestAsk float64
	if len(bids) > 0 {
		bestBid = bids[0].Price
	}
	if len(asks) > 0 {
		bestAsk = asks[0].Price
	}
	now := time.Now().Unix()
	halt := ""
	if l.Halted(now) {
		halt = "Trading is suspended pending a Commission disclosure until " +
			time.Unix(l.HaltUntil, 0).UTC().Format("15:04") + ". Waiting orders may still be withdrawn."
	}
	price := l.Price()
	change := 0.0
	if ref := l.Reference(); ref > 0 && price > 0 {
		change = price/ref - 1
	}
	grade := ""
	if row.HasFiling {
		grade = row.Filing.Grade
	}
	upside, hasFair := evedb.SCCBoardUpside(row)
	return sccDeskOK(
		"corpID", sccI(corpID), "ticker", sccS(row.Ticker), "name", sccS(row.Name),
		"price", sccF(price), "change", sccF(change), "ref", sccF(l.Reference()),
		"lo", sccF(band.Lo), "hi", sccF(band.Hi), "bestBid", sccF(bestBid), "bestAsk", sccF(bestAsk),
		"fair", sccF(evedb.SCCBoardFairValue(row)), "grade", sccS(grade),
		"cap", sccF(row.MarketCap), "vol1d", sccI(row.Volume1d), "halt", sccS(halt),
		"bids", levels(bids), "asks", levels(asks), "trades", marshal.PyList{Items: tr}, "events", marshal.PyList{Items: ev},
		"free", sccI(evedb.ShareHolding(ctx, cc.sqldb, cc.charID, corpID)),
		"wallet", sccF(evedb.IGBCharacterBalance(ctx, cc.sqldb, cc.charID)),
		"url", sccS(sccDeskURL("/scc/stock", "t", row.Ticker)),
		"brokerFee", sccF(sccDeskOperator(ctx, cc, cfg).Rate), "baseFee", sccF(cfg.BrokerFee), "txTax", sccF(cfg.TxTax),
		"upside", sccF(upside), "hasFair", sccB(hasFair), "sector", sccS(l.Sector)), nil
}

// sccDeskChartDays are the chart's ranges: a week, a month, three months, a year.
var sccDeskChartDays = map[int]bool{7: true, 30: true, 90: true, 365: true}

func sccDeskChart(ctx context.Context, cc *callCtx, corpID int64, days int) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	if !sccDeskChartDays[days] {
		days = 90
	}
	l, ok, err := evedb.GetSCCListing(ctx, cc.sqldb, corpID)
	if err != nil {
		return marshal.PyDict{}, err
	}
	if !ok {
		return marshal.PyDict{}, errSCCDesk(sccDeskNotListed)
	}
	bars, err := evedb.SCCDailyBars(ctx, cc.sqldb, corpID, days)
	if err != nil {
		return marshal.PyDict{}, err
	}
	var out []marshal.PyRep
	for _, b := range bars {
		out = append(out, sccT(sccDeskYMD(b.Day), sccF(b.Open), sccF(b.High), sccF(b.Low), sccF(b.Close), sccI(b.Volume)))
	}
	// Company-news days, as indices into the bars: the gold markers.
	var marks []marshal.PyRep
	if len(bars) > 0 {
		events, _ := evedb.RecentSCCEvents(ctx, cc.sqldb, corpID, int64(bars[0].Day)*86400, 50)
		seen := map[int]bool{}
		for _, e := range events {
			d := evedb.SCCDay(e.At)
			i := d - bars[0].Day
			if i >= 0 && i < len(bars) && !seen[i] {
				seen[i] = true
				marks = append(marks, sccI(int64(i)))
			}
		}
	}
	var fair float64
	for _, r := range evedb.SCCBoardCached(ctx, cc.sqldb) {
		if r.CorpID == corpID {
			fair = evedb.SCCBoardFairValue(r)
		}
	}
	band := evedb.SCCPriceBand(l.Reference(), evedb.SCCConfigCached(ctx, cc.sqldb).BandPct)
	return sccDeskOK("days", sccI(int64(days)), "bars", marshal.PyList{Items: out}, "marks", marshal.PyList{Items: marks},
		"fair", sccF(fair), "lo", sccF(band.Lo), "hi", sccF(band.Hi)), nil
}

func sccDeskPortfolio(ctx context.Context, cc *callCtx) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	db := cc.sqldb
	tickers := map[int64]string{}
	refs := map[int64]float64{}
	for _, r := range evedb.SCCBoardCached(ctx, db) {
		tickers[r.CorpID] = r.Ticker
		refs[r.CorpID] = r.Reference()
	}
	ticker := func(corpID int64) string {
		if t, ok := tickers[corpID]; ok {
			return t
		}
		var t string
		_ = db.QueryRowContext(ctx, `SELECT tickerName FROM corporation WHERE corporationID = ?`, corpID).Scan(&t)
		tickers[corpID] = t
		return t
	}
	wallet := evedb.IGBCharacterBalance(ctx, db, cc.charID)
	holdings, err := evedb.SCCHoldings(ctx, db, cc.charID)
	if err != nil {
		return marshal.PyDict{}, err
	}
	pos, _ := evedb.SCCPositions(ctx, db, cc.charID)
	cost := map[int64]evedb.SCCPositionRow{}
	var realised float64
	for _, p := range pos {
		cost[p.CorpID] = p
		realised += p.Realized
	}
	// The portfolio arithmetic (the retired My Brokerage page used the same), plus
	// the scoreboard: today's swing against the prior close, and the best and worst holding.
	var worth, unreal, swing float64
	var best, worst marshal.PyRep = marshal.PyNone{}, marshal.PyNone{}
	bestPct, worstPct := math.Inf(-1), math.Inf(1)
	var hs []marshal.PyRep
	for _, h := range holdings {
		n := h.Free + h.Escrowed
		worth += float64(n) * h.LastPrice
		if ref := refs[h.CorpID]; ref > 0 && h.LastPrice > 0 {
			swing += float64(n) * (h.LastPrice - ref)
		}
		avg, gain, hasCost := 0.0, 0.0, false
		if p, ok := cost[h.CorpID]; ok && p.Shares > 0 && h.LastPrice > 0 {
			avg = p.Cost / float64(p.Shares)
			held := float64(min(p.Shares, n))
			gain = (h.LastPrice - avg) * held
			unreal += gain
			hasCost = true
			if avg > 0 {
				pct := h.LastPrice/avg - 1
				if pct > bestPct {
					bestPct, best = pct, sccT(sccI(h.CorpID), sccS(ticker(h.CorpID)), sccF(pct), sccF(gain))
				}
				if pct < worstPct {
					worstPct, worst = pct, sccT(sccI(h.CorpID), sccS(ticker(h.CorpID)), sccF(pct), sccF(gain))
				}
			}
		}
		hs = append(hs, sccT(sccI(h.CorpID), sccS(ticker(h.CorpID)), sccI(h.Free), sccI(h.Escrowed), sccF(h.LastPrice),
			sccF(float64(n)*h.LastPrice), sccF(avg), sccF(gain), sccB(hasCost), sccB(h.Listed)))
	}
	orders, err := evedb.ListShareOrders(ctx, db, 0, cc.charID)
	if err != nil {
		return marshal.PyDict{}, err
	}
	var setAside float64
	var ords []marshal.PyRep
	for _, o := range orders {
		if o.IsBuy {
			setAside += o.EscrowISK
		}
		expires := ""
		if o.ExpiresAt > 0 {
			expires = time.Unix(o.ExpiresAt, 0).UTC().Format("Jan 2 15:04")
		}
		ords = append(ords, sccT(sccI(o.OrderID), sccS(ticker(o.CorpID)), sccB(o.IsBuy), sccI(o.QtyOpen), sccI(o.QtyOrig),
			sccF(o.Price), sccF(o.EscrowISK), sccS(expires)))
	}
	stops, _ := evedb.ListShareStops(ctx, db, 0, cc.charID, true, sccDeskStops)
	var ss []marshal.PyRep
	for _, s := range stops {
		ss = append(ss, sccT(sccI(s.StopID), sccS(ticker(s.CorpID)), sccB(s.IsBuy), sccI(s.Qty), sccS(s.Kind()),
			sccF(s.Trigger), sccF(s.Limit), sccF(s.TrailPct)))
	}
	trades, _ := evedb.RecentSCCTrades(ctx, db, 0, cc.charID, sccDeskMyTrades)
	var ts []marshal.PyRep
	for _, t := range trades {
		bought := t.BuyerID == cc.charID
		ts = append(ts, sccT(sccS(time.Unix(t.At, 0).UTC().Format("Jan 2 15:04")), sccS(ticker(t.CorpID)), sccB(bought),
			sccI(t.Qty), sccF(t.Price)))
	}
	return sccDeskOK("wallet", sccF(wallet), "worth", sccF(worth), "setAside", sccF(setAside),
		"unrealised", sccF(unreal), "realised", sccF(realised),
		"holdings", marshal.PyList{Items: hs}, "orders", marshal.PyList{Items: ords},
		"stops", marshal.PyList{Items: ss}, "trades", marshal.PyList{Items: ts},
		"daySwing", sccF(swing), "best", best, "worst", worst,
		"tradesWeek", sccI(int64(evedb.SCCTradeCount(ctx, db, cc.charID, time.Now().Unix()-7*86400)))), nil
}

// ─── orders ─────────────────────────────────────────────────────────────────

// sccDeskOrder is one order ticket from the desk, the market's way: a price, a share count and a
// duration. days 0 is Immediate: it trades at the price or better with whoever is there and
// cancels the rest, paying the broker fee only on what fills.
type sccDeskOrder struct {
	corpID int64
	isBuy  bool
	qty    int64
	price  float64
	days   int
}

func sccDeskOrderArgs(arg func(int) marshal.PyRep) sccDeskOrder {
	return sccDeskOrder{corpID: argInt64(arg(0)), isBuy: sccArgBool(arg(1)), qty: argInt64(arg(2)),
		price: sccArgFloat(arg(3)), days: int(argInt64(arg(4)))}
}

func sccArgFloat(r marshal.PyRep) float64 {
	switch v := r.(type) {
	case marshal.PyReal:
		return v.Value
	case marshal.PyInt:
		return float64(v.Value)
	}
	return 0
}

func sccArgBool(r marshal.PyRep) bool {
	switch v := r.(type) {
	case marshal.PyBool:
		return v.Value
	case marshal.PyInt:
		return v.Value != 0
	}
	return false
}

// sccDeskTicket is one desk order worked out: the figures PlaceShareOrder will be asked for, the
// operator's fee, and what the order meets on the book at its price.
type sccDeskTicket struct {
	fig    evedb.SCCOrderFigures
	l      evedb.SCCListing
	ticker string
	op     evedb.SCCOperator
	cfg    evedb.SCCConfig // with the operator's fee
	sweep  evedb.SCCSweepFigures
}

// fillFee is the broker fee the order pays: on the whole order when it may wait, on what fills
// now when it is immediate.
func (t sccDeskTicket) fillFee() float64 {
	if t.fig.FeeOnFill {
		return evedb.SCCRoundFee(t.sweep.Value * t.op.Rate)
	}
	return t.fig.Fee
}

// sccDeskWorkOut validates a desk order and works out its figures, the browser ticket's way
// (evedb.SCCWorkOutOrder) at the operator's fee, and sweeps the book up to its price.
func sccDeskWorkOut(ctx context.Context, cc *callCtx, o sccDeskOrder) (sccDeskTicket, error) {
	var t sccDeskTicket
	l, ok, err := evedb.GetSCCListing(ctx, cc.sqldb, o.corpID)
	if err != nil {
		return t, err
	}
	t.l = l
	if !ok || l.Status != evedb.SCCListingListed {
		return t, errSCCDesk(sccDeskNotListed)
	}
	_ = cc.sqldb.QueryRowContext(ctx, `SELECT tickerName FROM corporation WHERE corporationID = ?`, o.corpID).Scan(&t.ticker)
	if o.price < 1 {
		return t, errSCCDesk("Enter the price per share, a whole number of ISK.")
	}
	base := evedb.SCCConfigCached(ctx, cc.sqldb)
	t.op = sccDeskOperator(ctx, cc, base)
	t.cfg = t.op.Config(base)
	band := evedb.SCCPriceBand(l.Reference(), base.BandPct)
	t.fig, err = evedb.SCCWorkOutOrder(o.isBuy, o.qty, math.Floor(o.price), o.days, band, t.cfg)
	if err != nil {
		return t, errSCCDesk(fmt.Sprintf("%s (today's trading limits are %s to %s ISK).",
			sccDeskSentence(err.Error()), sccDeskWhole(band.Lo), sccDeskWhole(band.Hi)))
	}
	t.sweep, err = evedb.SCCSweep(ctx, cc.sqldb, o.corpID, cc.charID, o.isBuy, t.fig.Qty,
		evedb.SCCSweepLimit(band, o.isBuy, t.fig.EffPrice))
	return t, err
}

// sccDeskStandingNote says what standing toward the operator did to this order's fee.
func sccDeskStandingNote(t sccDeskTicket) string {
	if t.op.CorpID == 0 {
		return ""
	}
	value := t.fig.Value
	if t.fig.FeeOnFill {
		value = t.sweep.Value
	}
	d := evedb.SCCRoundFee(value*t.op.BaseRate) - t.fillFee()
	switch {
	case d >= 0.01:
		return "Your standing with " + t.op.Name + " saves you " + sccDeskISK(d) + " on this order."
	case d <= -0.01:
		return "Your standing with " + t.op.Name + " costs you " + sccDeskISK(-d) + " more on this order."
	}
	return ""
}

// sccDeskDuration words an order's duration.
func sccDeskDuration(days int) string {
	switch days {
	case 0:
		return "Immediate"
	case 1:
		return "a day"
	case 7:
		return "a week"
	case 30:
		return "a month"
	}
	return fmt.Sprintf("%d days", days)
}

func sccDeskPreview(ctx context.Context, cc *callCtx, o sccDeskOrder) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	t, err := sccDeskWorkOut(ctx, cc, o)
	if err != nil {
		return marshal.PyDict{}, err
	}
	f, l, sw := t.fig, t.l, t.sweep
	wallet := evedb.IGBCharacterBalance(ctx, cc.sqldb, cc.charID)
	free := evedb.ShareHolding(ctx, cc.sqldb, cc.charID, o.corpID)
	fee := t.fillFee()
	rests := int64(0)
	if f.Days > 0 {
		rests = f.Qty - sw.Fillable
	}
	// What the wallet sees: for an immediate order, what trades now; for one that waits, the ISK
	// it sets aside (a buy) or would take if every share sold (a sell).
	var total, tax float64
	switch {
	case f.IsBuy && f.FeeOnFill:
		total = -(sw.Value + fee)
	case f.IsBuy:
		total = -(f.Value + fee)
	case f.FeeOnFill:
		tax = evedb.SCCRoundFee(sw.Value * t.cfg.TxTax)
		total = sw.Value - tax - fee
	default:
		tax = f.Tax
		total = f.Proceeds() - fee
	}

	verb, other := "buy", "sellers"
	if !f.IsBuy {
		verb, other = "sell", "buyers"
	}
	var head string
	switch {
	case sw.Fillable == f.Qty:
		head = fmt.Sprintf("All %s shares %s now, at an average of %s ISK.", sccDeskInt(f.Qty), sccDeskPast(verb), sccDeskWhole(sw.AvgPrice()))
	case sw.Fillable > 0 && f.FeeOnFill:
		head = fmt.Sprintf("%s of the %s shares %s now, at an average of %s ISK; the rest is cancelled.",
			sccDeskInt(sw.Fillable), sccDeskInt(f.Qty), sccDeskPast(verb), sccDeskWhole(sw.AvgPrice()))
	case sw.Fillable > 0:
		head = fmt.Sprintf("%s of the %s shares %s now, at an average of %s ISK; %s wait at %s ISK for %s.",
			sccDeskInt(sw.Fillable), sccDeskInt(f.Qty), sccDeskPast(verb), sccDeskWhole(sw.AvgPrice()),
			sccDeskInt(rests), sccDeskWhole(f.EffPrice), sccDeskDuration(f.Days))
	case f.FeeOnFill:
		head = fmt.Sprintf("No %s at %s ISK or better right now: an Immediate order would trade nothing, and cost nothing.",
			other, sccDeskWhole(f.EffPrice))
	default:
		head = fmt.Sprintf("No %s at %s ISK or better right now: all %s shares wait for %s.",
			other, sccDeskWhole(f.EffPrice), sccDeskInt(f.Qty), sccDeskDuration(f.Days))
	}
	var lines []marshal.PyRep
	line := func(label string, v string) { lines = append(lines, sccT(sccS(label), sccS(v))) }
	if f.IsBuy {
		line("Cash in your wallet", sccDeskISK(wallet))
		line("Left after this", sccDeskISK(wallet+total))
	} else {
		line("Shares you own that are free to sell", sccDeskInt(free))
		line("Cash in your wallet (for the fee)", sccDeskISK(wallet))
	}

	warn := ""
	switch f.Shortfall(wallet, free) {
	case evedb.SCCShortWallet:
		warn = "Your wallet is short by " + sccDeskISK(f.LeavesWallet()-wallet) + ": this order would be refused."
	case evedb.SCCShortShares:
		warn = "Only " + sccDeskInt(free) + " shares are free to sell (shares already up for sale do not count): this order would be refused."
	case evedb.SCCShortFee:
		warn = "Your wallet cannot cover the " + sccDeskISK(f.Fee) + " broker fee: this order would be refused."
	}
	if warn == "" && l.Halted(time.Now().Unix()) {
		warn = "Trading is suspended pending a Commission disclosure: this order would be refused."
	}
	var next string
	switch {
	case f.FeeOnFill:
		next = "Immediate: you trade with the best " + other + " first, each at their own price, never worse than yours. " +
			"Whatever cannot trade at once is cancelled, and the broker fee is charged only on what trades."
	case f.IsBuy:
		next = "The ISK for every share is set aside now and the broker fee is paid now. You buy from the cheapest sellers " +
			"first at their own price, and any difference comes back. What is left waits for " + sccDeskDuration(f.Days) +
			"; cancel it under Portfolio at any time and the unspent ISK comes back."
	default:
		next = "The broker fee is paid now. Your shares go to the Commission's depository while they wait (they still earn " +
			"dividends). You sell to the highest buyers first at their own price. What is left waits for " +
			sccDeskDuration(f.Days) + "; cancel it under Portfolio at any time to take the shares back."
	}
	note := "Today's trading limits are " + sccDeskWhole(f.Band.Lo) + " to " + sccDeskWhole(f.Band.Hi) + " ISK a share."
	if s := sccDeskStandingNote(t); s != "" {
		note = s + " " + note
	}
	return sccDeskOK("head", sccS(head), "lines", marshal.PyList{Items: lines}, "warn", sccS(warn),
		"next", sccS(next), "note", sccS(note), "canPlace", sccB(warn == ""),
		"fee", sccF(fee), "feeRate", sccF(t.op.Rate), "feeOnFill", sccB(f.FeeOnFill), "tax", sccF(tax),
		"total", sccF(total), "fillNow", sccI(sw.Fillable), "fillAvg", sccF(sw.AvgPrice()),
		"rests", sccI(rests), "restDays", sccI(int64(f.Days))), nil
}

// sccDeskPast is a verb's past participle, for "bought" and "sold".
func sccDeskPast(verb string) string {
	if verb == "buy" {
		return "bought"
	}
	return "sold"
}

func sccDeskPlace(ctx context.Context, cc *callCtx, o sccDeskOrder) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	t, err := sccDeskWorkOut(ctx, cc, o)
	if err != nil {
		return marshal.PyDict{}, err
	}
	f, l, ticker := t.fig, t.l, t.ticker
	res, err := evedb.PlaceShareOrder(ctx, cc.sqldb, t.cfg, evedb.SCCPlaceRequest{CorpID: o.corpID, OwnerID: cc.charID,
		IsBuy: f.IsBuy, Qty: f.Qty, Price: f.EffPrice, ExpiryDays: f.Days, Source: evedb.SCCSourceHuman,
		FeeBy: t.op.CorpID, FeeRate: t.op.Rate})
	if err != nil {
		var capErr *evedb.SCCHolderCapError
		switch {
		case errors.Is(err, evedb.ErrInsufficientFunds):
			return marshal.PyDict{}, errSCCDesk("Your wallet cannot cover the order and its broker fee.")
		case errors.Is(err, evedb.ErrNotEnoughShares):
			return marshal.PyDict{}, errSCCDesk("You do not hold that many shares (shares already on sale are not counted).")
		case errors.Is(err, evedb.ErrSCCHalted):
			return marshal.PyDict{}, errSCCDesk("Trading in " + ticker + " is suspended pending a Commission disclosure until " +
				time.Unix(l.HaltUntil, 0).UTC().Format("15:04") + ". Waiting orders may still be withdrawn.")
		case errors.As(err, &capErr), errors.Is(err, evedb.ErrSCCNotListed), errors.Is(err, evedb.ErrSCCSelfIssuer),
			errors.Is(err, evedb.ErrSCCOutOfBand), errors.Is(err, evedb.ErrSCCBadQty), errors.Is(err, evedb.ErrSCCBadPrice),
			errors.Is(err, evedb.ErrSCCBadExpiry), errors.Is(err, evedb.ErrSCCTooManyOrders):
			return marshal.PyDict{}, errSCCDesk(sccDeskSentence(err.Error()) + ".")
		}
		return marshal.PyDict{}, err
	}
	filled := res.FilledQty()
	var value float64
	for _, fl := range res.Fills {
		value += float64(fl.Qty) * fl.Price
	}
	verb := "bought"
	if !f.IsBuy {
		verb = "sold"
	}
	var msg string
	switch {
	case filled > 0 && res.Rested:
		msg = fmt.Sprintf("You %s %s shares of %s at an average of %s ISK. The other %s are waiting to be filled.",
			verb, sccDeskInt(filled), ticker, sccDeskWhole(value/float64(filled)), sccDeskInt(res.Left))
	case filled > 0 && res.Left > 0:
		msg = fmt.Sprintf("You %s %s shares of %s at an average of %s ISK. The other %s could not trade at your price and were cancelled.",
			verb, sccDeskInt(filled), ticker, sccDeskWhole(value/float64(filled)), sccDeskInt(res.Left))
	case filled > 0:
		msg = fmt.Sprintf("You %s %s shares of %s at an average of %s ISK.", verb, sccDeskInt(filled), ticker,
			sccDeskWhole(value/float64(filled)))
	case res.Rested:
		msg = fmt.Sprintf("Your order for %s shares of %s is waiting to be filled for %s.", sccDeskInt(f.Qty), ticker, sccDeskDuration(f.Days))
	default:
		msg = "Nothing could trade at your price just now, so the Immediate order was cancelled."
	}
	msg += " Broker fee paid: " + sccDeskISK(res.BrokerFee) + "."
	return sccDeskOK("message", sccS(msg), "orderID", sccI(res.OrderID), "filled", sccI(filled), "rested", sccB(res.Rested)), nil
}

func sccDeskCancel(ctx context.Context, cc *callCtx, orderID int64) (marshal.PyDict, error) {
	if err := sccDeskOpen(ctx, cc); err != nil {
		return marshal.PyDict{}, err
	}
	if _, err := evedb.CancelShareOrder(ctx, cc.sqldb, orderID, cc.charID); err != nil {
		if !errors.Is(err, evedb.ErrSCCNoSuchOrder) {
			log.Printf("[%s] sccExchange.Cancel char=%d order=%d: %v", cc.addr, cc.charID, orderID, err)
		}
		return marshal.PyDict{}, errSCCDesk("That order is no longer waiting: it may have filled, expired or been cancelled already.")
	}
	return sccDeskOK("message", sccS("Your order is cancelled; whatever it had set aside is back with you.")), nil
}

// ─── words ──────────────────────────────────────────────────────────────────

// sccDeskSentence capitalises an engine error for the pilot.
func sccDeskSentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func sccDeskInt(n int64) string {
	s := fmt.Sprintf("%d", n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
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

func sccDeskWhole(v float64) string { return sccDeskInt(int64(math.Round(v))) }

func sccDeskISK(v float64) string {
	cents := int64(math.Round(math.Abs(v) * 100))
	s := sccDeskInt(cents/100) + fmt.Sprintf(".%02d ISK", cents%100)
	if v < 0 && cents > 0 {
		return "-" + s
	}
	return s
}

// sccDeskDistance is how far a limit sits from the last trade (esp's sccDistance, in plain text).
func sccDeskDistance(isBuy bool, price, last float64) string {
	if last <= 0 || price <= 0 {
		return ""
	}
	switch {
	case isBuy && price < last:
		return fmt.Sprintf("Your price is %.0f%% below the last trade of %s, so you may wait until someone sells that low.",
			(last-price)/last*100, sccDeskWhole(last))
	case !isBuy && price > last:
		return fmt.Sprintf("Your price is %.0f%% above the last trade of %s, so you may wait until someone pays that much.",
			(price-last)/last*100, sccDeskWhole(last))
	}
	return "The last trade was " + sccDeskWhole(last) + ", so this is likely to fill at once if anyone is on the other side."
}
