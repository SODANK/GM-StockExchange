package db

// Shared reads for the Exchange's front ends: the in-game browser pages and the station desk
// (main/sccstation.go). Both read the board through one memo and value it the same way.

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"time"
)

// SCCStockExchangeServiceBit is the station service the desk opens at: staServices row 256,
// "Stock Exchange", the client's const.stationServiceStockExchange. Stock data grants it to 15
// station operations; the module changes no station data.
const SCCStockExchangeServiceBit = 256

// ErrSCCNoDesk is SCCDeskRefusal's answer for a station that offers no Stock Exchange.
var ErrSCCNoDesk = errors.New("this station has no Stock Exchange")

// SCCDeskAt is whether stationID offers the Stock Exchange service: its operation carries
// bit 256 in staOperationServices, the same rows GetStationItemBits sums into the mask.
func SCCDeskAt(ctx context.Context, db DBTX, stationID int64) (bool, error) {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM staStations s
		JOIN staOperationServices os ON os.operationID = s.operationID AND os.serviceID = ?
		WHERE s.stationID = ?)`, SCCStockExchangeServiceBit, stationID).Scan(&ok)
	return ok, err
}

// SCCDeskRefusal is the station half of the desk's gate, shared by the station desk and the
// rolebots: ErrSCCNoDesk when the station offers no exchange, the station's access-rule text
// when its rules turn charID away, else "" and nil. The exchange's own on/off switch is the
// caller's.
func SCCDeskRefusal(ctx context.Context, db *sql.DB, charID, stationID int64) (string, error) {
	if stationID == 0 {
		return "", ErrSCCNoDesk
	}
	ok, err := SCCDeskAt(ctx, db, stationID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrSCCNoDesk
	}
	return StationServiceRefusal(ctx, db, stationID, charID, SCCStockExchangeServiceBit), nil
}

// SCCDeskStations is every station offering the Stock Exchange, stationID → solarSystemID.
// Bots plan their desk visits from it (the rolebots module memoises it).
func SCCDeskStations(ctx context.Context, db DBTX) (map[int64]int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.stationID, s.solarSystemID FROM staStations s
		JOIN staOperationServices os ON os.operationID = s.operationID AND os.serviceID = ?`,
		SCCStockExchangeServiceBit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var st, sys int64
		if err := rows.Scan(&st, &sys); err != nil {
			return nil, err
		}
		out[st] = sys
	}
	return out, rows.Err()
}

// SCCFairHorizonWeeks is the neutral investor's horizon, the one the tape and the board show.
const SCCFairHorizonWeeks = 16

const sccBoardTTL = 10 * time.Second

var sccBoardMemo = newSCCMemo[[]SCCBoardRow](sccBoardTTL)

// SCCBoardCached is the listed board in ticker order, memoised for ten seconds: the live tape
// reloads every two seconds for every pilot watching, and every open station desk polls it.
// When it goes stale one goroutine reads it again while every caller keeps the last board, so
// no request waits on another's query (sccMemo). Callers must not modify the rows: a caller
// that sorts copies them first (SCCBoardCopy).
func SCCBoardCached(ctx context.Context, db DBTX) []SCCBoardRow {
	return sccBoardMemo.get(ctx, func(ctx context.Context) ([]SCCBoardRow, error) {
		rows, err := SCCBoard(ctx, db, SCCListingListed)
		if err != nil {
			return nil, err
		}
		// The board runs alphabetically, like a station board.
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Ticker < rows[j].Ticker })
		return rows, nil
	})
}

// SCCBoardCopy is the cached board as a slice of the caller's own, to sort or trim.
func SCCBoardCopy(ctx context.Context, db DBTX) []SCCBoardRow {
	return append([]SCCBoardRow(nil), SCCBoardCached(ctx, db)...)
}

// SCCBoardForget drops the board memo, so the next read goes to the database (tests).
func SCCBoardForget() { sccBoardMemo.forget() }

// SCCBoardFairValue is the SCC's projection for a stock (SCCFairValue at the neutral
// investor's sixteen weeks), whole ISK. 0 without a filing.
func SCCBoardFairValue(r SCCBoardRow) float64 {
	if !r.HasFiling {
		return 0
	}
	f := r.Filing
	return math.Floor(SCCFairValue(f.BookPS, f.EPSWeek, SCCFairHorizonWeeks, f.Risk))
}

// SCCBoardUpside is the fair value's distance above (or below) the price.
func SCCBoardUpside(r SCCBoardRow) (float64, bool) {
	fv := SCCBoardFairValue(r)
	if fv <= 0 || r.Price <= 0 {
		return 0, false
	}
	return fv/r.Price - 1, true
}

// SCCBar is one day of a chart: a candle, or a quiet day carrying the last close.
type SCCBar struct {
	Day                    int
	Open, High, Low, Close float64
	Volume                 int64
}

// SCCDailyBars is a listing's last n days as one bar a day, oldest first. Days without trades
// carry the previous close with no volume, and the window opens on the close from before it, so
// a quiet stock still draws a line. Empty when the listing has never traded.
func SCCDailyBars(ctx context.Context, db DBTX, corpID int64, days int) ([]SCCBar, error) {
	candles, err := SCCCandles(ctx, db, corpID, days)
	if err != nil {
		return nil, err
	}
	today := SCCDay(sccNow())
	from := today - days + 1
	var prev float64
	err = db.QueryRowContext(ctx, `SELECT close FROM sccCandles WHERE corpID = ? AND day < ? ORDER BY day DESC LIMIT 1`,
		corpID, from).Scan(&prev)
	if err != nil {
		prev = 0 // no earlier trade: the chart opens on the first candle
	}
	return sccFillBars(candles, prev, from, today), nil
}

// sccFillBars lays candles (oldest first, sparse) onto one bar a day from..to. Before the first
// trade with no earlier close there is nothing to draw, so the bars start at the first candle.
func sccFillBars(candles []SCCCandle, prevClose float64, from, to int) []SCCBar {
	var out []SCCBar
	i := 0
	for i < len(candles) && candles[i].Day < from {
		prevClose = candles[i].Close
		i++
	}
	for d := from; d <= to; d++ {
		if i < len(candles) && candles[i].Day == d {
			c := candles[i]
			out = append(out, SCCBar{Day: d, Open: c.Open, High: c.High, Low: c.Low, Close: c.Close, Volume: c.Volume})
			prevClose = c.Close
			i++
			continue
		}
		if prevClose > 0 {
			out = append(out, SCCBar{Day: d, Open: prevClose, High: prevClose, Low: prevClose, Close: prevClose})
		}
	}
	return out
}

// SCCMovers is the desk's movers strip: today's biggest risers and fallers against the prior
// close, and the most traded, each at most n long.
type SCCMovers struct {
	Up, Down, Active []SCCBoardRow
}

// SCCBoardMovers picks the movers from a board (SCCBoardCached). Stocks that have not moved, or
// not traded, are left out.
func SCCBoardMovers(rows []SCCBoardRow, n int) SCCMovers {
	var m SCCMovers
	pick := func(keep func(SCCBoardRow) bool, before func(a, b SCCBoardRow) bool) []SCCBoardRow {
		var out []SCCBoardRow
		for _, r := range rows {
			if !keep(r) {
				continue
			}
			out = append(out, r)
			for j := len(out) - 1; j > 0 && before(out[j], out[j-1]); j-- {
				out[j], out[j-1] = out[j-1], out[j]
			}
			if len(out) > n {
				out = out[:n]
			}
		}
		return out
	}
	m.Up = pick(func(r SCCBoardRow) bool { return r.Change > 0 }, func(a, b SCCBoardRow) bool { return a.Change > b.Change })
	m.Down = pick(func(r SCCBoardRow) bool { return r.Change < 0 }, func(a, b SCCBoardRow) bool { return a.Change < b.Change })
	m.Active = pick(func(r SCCBoardRow) bool { return r.Volume1d > 0 }, func(a, b SCCBoardRow) bool { return a.Volume1d > b.Volume1d })
	return m
}

// SCCTradeCount is how many trades ownerID took part in since the given instant.
func SCCTradeCount(ctx context.Context, db DBTX, ownerID, since int64) int {
	var n int
	_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccTrades WHERE (buyerID = ? OR sellerID = ?) AND at >= ?`,
		ownerID, ownerID, since).Scan(&n)
	return n
}

// SCCTradesSince is the exchange's fills after tradeID sinceID, oldest first, at most limit: the
// station desk's live tape. sinceID 0 starts at the newest limit fills.
func SCCTradesSince(ctx context.Context, db DBTX, sinceID int64, limit int) ([]SCCTrade, error) {
	if sinceID <= 0 {
		recent, err := RecentSCCTrades(ctx, db, 0, 0, limit)
		for i, j := 0, len(recent)-1; i < j; i, j = i+1, j-1 {
			recent[i], recent[j] = recent[j], recent[i]
		}
		return recent, err
	}
	rows, err := db.QueryContext(ctx, `SELECT tradeID, corpID, buyerID, sellerID, qty, price, tax, at, isTreasury
		FROM sccTrades WHERE tradeID > ? ORDER BY tradeID LIMIT ?`, sinceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SCCTrade
	for rows.Next() {
		var t SCCTrade
		if err := rows.Scan(&t.TradeID, &t.CorpID, &t.BuyerID, &t.SellerID, &t.Qty, &t.Price, &t.Tax, &t.At, &t.IsTreasury); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SCCLatestTradeID is the newest fill's ID, 0 before the first: where a live tape starts.
func SCCLatestTradeID(ctx context.Context, db DBTX) (int64, error) {
	var id int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(tradeID), 0) FROM sccTrades`).Scan(&id)
	return id, err
}

// SCCNewsItem is one line of the desk's news: a company's material event or an exchange bulletin.
type SCCNewsItem struct {
	At       int64
	CorpID   int64
	Kind     string
	Severity float64
	Text     string
	Count    int // how many identical lines this one stands for
}

// SCCDedupeNews collapses runs of the same company, kind and text on the same UTC day into one
// line with a count. The order is kept.
func SCCDedupeNews(items []SCCNewsItem) []SCCNewsItem {
	var out []SCCNewsItem
	for _, it := range items {
		if it.Count < 1 {
			it.Count = 1
		}
		if n := len(out); n > 0 {
			last := &out[n-1]
			if last.CorpID == it.CorpID && last.Kind == it.Kind && last.Text == it.Text && SCCDay(last.At) == SCCDay(it.At) {
				last.Count += it.Count
				continue
			}
		}
		out = append(out, it)
	}
	return out
}
