package esp

// SCC Exchange pages in the in-game browser. Canonical paths are /scc/..., and every
// /ig/scc/... address is an alias (igbsite.go). Pages: floor (/scc/), listings, sector?id=,
// disclosures, stock?t=, account, order, cancel, listing, chart.
//
// eve.charID is a plain request header, so anything that moves ISK or shares needs the brokerage
// key the SCC mailed to the pilot (db/sccaccount.go); listing roles come from the database.
// Forms are GET only and never inside a <td> (docs/galnet-igb.md#browser-limits).

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	evedb "gurimoon/db"
)

// The Exchange palette is gunmetal and silver with the Commission's yellow as the one highlight
// (section heads, links, the tape bug, a rating, the selected chart range). Nothing is blue.
// Price moves, gauges, tape cells and chart washes are green or red.
const (
	sccPageBG    = "#0e0e0f"
	sccPanelBG   = "#1a1b1d"
	sccPanelAlt  = "#222326"
	sccBandBG    = "#131415"
	sccText      = "#c9ccd0"
	sccAccent    = "#f2c94c" // section heads: the Commission's yellow
	sccLink      = "#e8c35a"
	sccHeadColor = "#989ca2" // column heads: silver
	sccMuted     = "#787c82"
	sccFigure    = "#f0f1f3" // a price is a number, not a highlight
	sccGold      = "#d9a93a" // the tape's bug: a solid block, a shade deeper
	sccUp        = igbUpColor
	sccDown      = igbDownColor
	sccUpBG      = "#12261a"
	sccDownBG    = "#2c1416"
	sccFlatBG    = "#1c1d20"
)

func igbSCCURL(path string, kv ...string) string {
	u := newsHost + path
	if len(kv) == 0 {
		return u
	}
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	return u
}

func igbSCCStockLink(ticker string) string {
	return `<a href="` + igbSCCURL("/scc/stock", "t", ticker) + `" alt="` + htmlAttrEscape("Quote, chart and filing") +
		`">` + htmlTextEscape(ticker) + `</a>`
}

func igbShortISK(v float64) string {
	a := math.Abs(v)
	switch {
	case a >= 1e12:
		return fmt.Sprintf("%.2fT", v/1e12)
	case a >= 1e9:
		return fmt.Sprintf("%.2fB", v/1e9)
	case a >= 1e6:
		return fmt.Sprintf("%.1fM", v/1e6)
	case a >= 1e4:
		return fmt.Sprintf("%.1fk", v/1e3)
	}
	return igbInt(int64(math.Round(v)))
}

func igbTH(cols ...string) string {
	var b strings.Builder
	b.WriteString("<tr>")
	for _, c := range cols {
		align := ""
		if strings.HasPrefix(c, ">") {
			align, c = " align=right", c[1:]
		}
		b.WriteString("<td" + align + "><font size=3 color=" + sccHeadColor + "><b>" + c + "</b></font></td>")
	}
	b.WriteString("</tr>\n")
	return b.String()
}

func igbTD(v string, right bool) string {
	if right {
		return "<td align=right><font size=4>" + v + "</font></td>"
	}
	return "<td><font size=4>" + v + "</font></td>"
}

func igbH(title string) string {
	return "<br><font size=5><b><font color=" + sccAccent + ">" + title + "</font></b></font><br>\n"
}

func igbNote(s string) string { return "<font size=3 color=" + sccMuted + ">" + s + "</font><br>\n" }

func igbMsg(s string, bad bool) string {
	c := sccUp
	if bad {
		c = sccDown
	}
	return "<font size=4 color=" + c + "><b>" + htmlTextEscape(s) + "</b></font><br>\n"
}

// sccLabel is a small caption over or beside a figure.
func sccLabel(s string) string { return "<font size=3 color=" + sccMuted + ">" + s + "</font>" }

// sccStat is a caption stacked over its figure, one cell of a stats grid.
func sccStat(label, value string) string {
	return sccLabel(label) + "<br><font size=4 color=" + sccFigure + "><b>" + value + "</b></font>"
}

func writeSCCPage(w http.ResponseWriter, b *strings.Builder, refresh int) {
	b.WriteString("<br>" + igbNote("Secure Commerce Commission &middot; prices in ISK per share &middot; "+
		`trade at any station's <a href="`+igbSCCURL("/scc/desks")+`">Stock Exchange desk</a>`))
	finishSitePage(w, b, siteSCC, refresh)
}

// sccChartLegend names what the charts draw, in the charts' own colours.
func sccChartLegend() string {
	return "<font size=4 color=" + sccHeadColor + "><font color=" + sccUp + "><b>&mdash;</b></font> above / <font color=" + sccDown +
		"><b>&mdash;</b></font> below where the range opened (<font color=#80838a><b>. . .</b></font>) &nbsp; " +
		"<font color=#eceef0><b>- -</b></font> SCC fair value &nbsp; <font color=#6a6c70><b>||||</b></font> treasury corridor &nbsp; " +
		"<font color=" + sccAccent + "><b>|</b></font> company news</font>"
}

func (s *NewsServer) sccClosed(w http.ResponseWriter, ctx context.Context) bool {
	if evedb.SCCEnabledCached(ctx, s.db) {
		return false
	}
	var b strings.Builder
	writeSiteOpen(&b, siteSCC, "SCC Exchange")
	writeSCCTopBar(&b, false)
	writeSiteMasthead(&b, siteSCC, "")
	b.WriteString("<br><font size=4>The exchange is closed by the Commission.</font><br>")
	writeSCCPage(w, &b, 0)
	return true
}

func (s *NewsServer) writeBulletins(ctx context.Context, b *strings.Builder, corpID int64, n int) {
	list, err := evedb.RecentSCCBulletins(ctx, s.db, corpID, n)
	if err != nil || len(list) == 0 {
		return
	}
	title := "SCC bulletins"
	if corpID != 0 {
		title = "Filings and notices"
	}
	b.WriteString(igbH(title))
	b.WriteString("<table width=100% bgcolor=" + sccPanelBG + ">\n")
	for _, x := range list {
		b.WriteString("<tr><td width=130 valign=top><font size=3 color=" + sccMuted + ">" +
			time.Unix(x.At, 0).UTC().Format("01-02 15:04") + "</font></td>" + igbTD(htmlTextEscape(x.Text), false) + "</tr>\n")
	}
	b.WriteString("</table>\n")
}

// ── one stock ───────────────────────────────────────────────────────────────

func (s *NewsServer) handleIGBSCCStock(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	t := strings.TrimSpace(r.URL.Query().Get("t"))
	var b strings.Builder
	corpID, ok := evedb.SCCListingByTicker(ctx, s.db, t)
	l, _, _ := evedb.GetSCCListing(ctx, s.db, corpID)
	if !ok {
		s.writeSCCHeader(ctx, &b, "", igbCrumb{"Listings", igbSCCURL("/scc/listings")}, igbCrumb{"Not found", ""})
		b.WriteString("<font size=3>No listing has the ticker &quot;" + htmlTextEscape(t) + "&quot;.</font><br>")
		writeSCCPage(w, &b, 0)
		return
	}
	var name, ticker string
	var issued int64
	_ = s.db.QueryRowContext(ctx, `SELECT corporationName, tickerName, shares FROM corporation WHERE corporationID = ?`,
		corpID).Scan(&name, &ticker, &issued)
	s.writeSCCHeader(ctx, &b, "", igbCrumb{"Listings", igbSCCURL("/scc/listings")}, igbCrumb{igbText(ticker), ""})
	b.WriteString(sccHaltBanner(l, ticker))

	price := l.Price()
	chg := 0.0
	if ref := l.Reference(); ref > 0 {
		chg = price/ref - 1
	}
	f, hasF := evedb.LatestSCCFiling(ctx, s.db, corpID)
	bids, asks, _ := evedb.SCCDepth(ctx, s.db, corpID, sccLadderLevels)
	candles, _ := evedb.SCCCandles(ctx, s.db, corpID, 1)
	var volToday int64
	var trToday int
	dayLo, dayHi := 0.0, 0.0
	for _, c := range candles {
		volToday += c.Volume
		trToday += c.Trades
		if c.Low > 0 && (dayLo == 0 || c.Low < dayLo) {
			dayLo = c.Low
		}
		dayHi = math.Max(dayHi, c.High)
	}

	// The quote: identity and price on the left, every figure in a two-row grid beside it.
	dash := "&mdash;"
	bestBid, bestAsk, spread := dash, dash, dash
	if len(bids) > 0 {
		bestBid = "<font color=" + sccUp + ">" + igbWhole(bids[0].Price) + "</font>"
	}
	if len(asks) > 0 {
		bestAsk = "<font color=" + sccDown + ">" + igbWhole(asks[0].Price) + "</font>"
	}
	if len(bids) > 0 && len(asks) > 0 {
		gap := asks[0].Price - bids[0].Price
		spread = igbWhole(gap) + " <font size=2 color=" + sccMuted + ">" + fmt.Sprintf("%.1f%%", gap*100/asks[0].Price) + "</font>"
	}
	dayRange := dash
	if dayHi > 0 {
		dayRange = igbWhole(dayLo) + " &ndash; " + igbWhole(dayHi)
	}
	pe, pb, yield, grade, cap, fair, vsFair := dash, dash, dash, dash, dash, dash, dash
	if hasF {
		if v := f.PE(); v > 0 {
			pe = fmt.Sprintf("%.1f", v)
		}
		pb = fmt.Sprintf("%.2f", f.PB())
		yield = fmt.Sprintf("%.1f%%", f.YieldPct())
		grade = "<font color=" + sccAccent + ">" + f.Grade + "</font> <font size=2 color=" + sccMuted + ">" + fmt.Sprintf("%.0f", f.Score) + "</font>"
		cap = igbShortISK(price * float64(f.Outstanding))
		row := evedb.SCCBoardRow{SCCListing: l, Price: price, Filing: f, HasFiling: true}
		if u, ok := sccUpside(row); ok {
			fair, vsFair = igbWhole(sccFairValue(row)), sccSignedPct(-u/(1+u))
		}
	}
	b.WriteString("<table width=100% bgcolor=" + sccPanelBG + "><tr><td width=70 valign=top rowspan=2>" + igbCorpLogo(corpID, 64) +
		"</td><td valign=top rowspan=2 width=34%>")
	b.WriteString("<font size=5><b><font color=" + sccFigure + ">" + htmlTextEscape(ticker) + "</font></b></font> ")
	// The company masthead: where an investor goes next is the company's own
	// portal and its public record, never a combat board.
	grade0 := ""
	if hasF {
		grade0 = " <font size=4 color=" + sccAccent + "><b>" + f.Grade + "</b></font>"
	}
	b.WriteString("<font size=4 color=" + sccFigure + ">" + igbText(name) + "</font>" + grade0 + "<br><font size=2 color=" + sccMuted + ">" +
		`<a href="` + sccSectorURL(l.Sector) + `">` + igbText(l.Sector) + "</a> &middot; " + htmlTextEscape(l.StatusName()) +
		` &middot; <a href="` + newsHost + `/corp/profile?id=` + strconv.FormatInt(corpID, 10) + `">Corporate Portal</a>` +
		` &middot; <a href="` + concordCorpURL(corpID) + `">DED dossier</a></font><br>`)
	b.WriteString(sccArrowImg(sccDir(chg).key, sccPanelBG) + " <font size=6 color=" + sccFigure + "><b>" + igbWhole(price) +
		"</b></font> <font size=4>" + igbSign(chg) + "</font><br>")
	if l.Status == evedb.SCCListingListed {
		b.WriteString(`<font size=3>Trade ` + igbText(ticker) + ` at any station's <a href="` + igbSCCURL("/scc/desks") +
			`">Stock Exchange desk</a></font>`)
	}
	b.WriteString("</td>")
	cell := func(label, value string) string { return "<td valign=top>" + sccStat(label, value) + "</td>" }
	b.WriteString(cell("BID", bestBid) + cell("ASK", bestAsk) + cell("SPREAD", spread) + cell("DAY RANGE", dayRange) +
		cell("VOLUME TODAY", igbInt(volToday)+" <font size=2 color="+sccMuted+">in "+strconv.Itoa(trToday)+"</font>") +
		cell("PRIOR CLOSE", igbWhole(l.Reference())) + "</tr>\n<tr>")
	b.WriteString(cell("SCC FAIR VALUE", fair) + cell("PRICE VS FAIR", vsFair) + cell("MARKET CAP", cap) +
		cell("P/E &middot; P/B", pe+" <font color="+sccMuted+">&middot;</font> "+pb) + cell("YIELD", yield) + cell("RATING", grade) +
		"</tr></table>\n")

	// The chart, and the order book as a ladder beside it: asks stacked over
	// the spread in red, bids under it in green, each with its depth bar.
	rng := r.URL.Query().Get("r")
	if _, ok := sccChartRanges[rng]; !ok {
		rng = "1m"
	}
	var maxQ int64 = 1
	for _, x := range append(append([]evedb.SCCBookLevel(nil), bids...), asks...) {
		maxQ = max(maxQ, x.Qty)
	}
	ladder := 2 + len(asks) + len(bids)
	if len(asks)+len(bids) == 0 {
		ladder = 2
	}
	b.WriteString("<br><table width=100% bgcolor=" + sccPanelBG + "><tr><td valign=top width=636 rowspan=" + strconv.Itoa(ladder) +
		"><img src=\"" + sccChartURL("t", ticker, "r", rng, "band", "1", "w", "630", "h", "260") + "\" width=630 height=260><br><font size=4>")
	for _, rr := range []string{"1d", "1w", "1m", "3m", "1y"} {
		if rr == rng {
			b.WriteString("<font color=" + sccAccent + "><b>[" + rr + "]</b></font> &nbsp;")
		} else {
			b.WriteString(`<a href="` + igbSCCURL("/scc/stock", "t", ticker, "r", rr) + `">` + rr + `</a> &nbsp;`)
		}
	}
	b.WriteString("</font><br>" + sccChartLegend() + "</td>")
	b.WriteString("<td colspan=3 valign=top><font size=4><b><font color=" + sccAccent + ">Order book</font></b></font> " +
		sccLabel(igbInt(int64(len(asks)))+" asks &middot; "+igbInt(int64(len(bids)))+" bids") + "</td></tr>\n")
	level := func(x evedb.SCCBookLevel, c string) string {
		return "<tr><td align=right><font size=3 color=" + c + "><b>" + igbWhole(x.Price) + "</b></font></td><td align=right><font size=3>" +
			igbInt(x.Qty) + "</font></td><td><font size=2>" + igbBar(float64(x.Qty)/float64(maxQ), 14, c) + "</font></td></tr>\n"
	}
	if len(asks)+len(bids) == 0 {
		b.WriteString("<tr><td colspan=3 valign=top><font size=3 color=" + sccMuted + ">The book is empty.</font></td></tr>\n")
	} else {
		for i := len(asks) - 1; i >= 0; i-- {
			b.WriteString(level(asks[i], sccDown))
		}
		mid := sccLabel("one-sided book")
		if len(bids) > 0 && len(asks) > 0 {
			mid = sccLabel("spread") + " <font size=3 color=" + sccFigure + ">" + igbWhole(asks[0].Price-bids[0].Price) + "</font>"
		}
		b.WriteString("<tr><td colspan=3 align=center bgcolor=" + sccPanelAlt + ">" + mid + "</td></tr>\n")
		for _, x := range bids {
			b.WriteString(level(x, sccUp))
		}
	}
	b.WriteString("</table>\n")
	if d := evedb.StopDensity(ctx, s.db, corpID); d.SellQty > 0 || d.BuyQty > 0 {
		var parts []string
		if d.SellQty > 0 {
			parts = append(parts, "<font color="+sccDown+">"+igbInt(d.SellQty)+"</font> shares behind sell stops, the nearest at "+
				igbWhole(d.SellNearest))
		}
		if d.BuyQty > 0 {
			parts = append(parts, "<font color="+sccUp+">"+igbInt(d.BuyQty)+"</font> shares behind buy stops, the nearest at "+
				igbWhole(d.BuyNearest))
		}
		b.WriteString("<font size=3 color=" + sccMuted + ">Resting stops: " + strings.Join(parts, " &middot; ") + "</font><br>\n")
	}
	s.writeSCCEvents(ctx, &b, corpID, 8)

	// The tape for this stock, with holders and announcements beside it. Buyer and seller sit next
	// to each other so a trade reads as one sentence.
	side := s.sccStockSide(ctx, corpID, issued)
	trades, _ := evedb.RecentSCCTrades(ctx, s.db, corpID, 0, 15)
	rows := 2 + max(len(trades), 1)
	b.WriteString("<br><table width=100% bgcolor=" + sccPanelBG + "><tr><td colspan=5><font size=4><b><font color=" + sccAccent +
		">Last trades</font></b></font></td><td width=3 rowspan=" + strconv.Itoa(rows) + "></td><td valign=top width=40% rowspan=" +
		strconv.Itoa(rows) + " bgcolor=" + sccPanelAlt + ">" + side + "</td></tr>\n")
	b.WriteString(igbTH("Time", ">Price", ">Shares", "Buyer", "Seller"))
	if len(trades) == 0 {
		b.WriteString("<tr><td colspan=5 valign=top><font size=3 color=" + sccMuted + ">No trades yet.</font></td></tr>\n")
	}
	names := map[int64]string{}
	nm := func(id int64) string {
		if id == corpID {
			return "<font color=" + sccAccent + ">Treasury</font>"
		}
		if n, ok := names[id]; ok {
			return n
		}
		n := htmlTextEscape(evedb.SCCOwnerName(ctx, s.db, id))
		names[id] = n
		return n
	}
	for i, t := range trades {
		// A tick is coloured by the trade before it, the way a tape is read.
		c := sccFigure
		if i+1 < len(trades) {
			switch prev := trades[i+1].Price; {
			case t.Price > prev:
				c = sccUp
			case t.Price < prev:
				c = sccDown
			}
		}
		row := "<tr>"
		if i%2 == 1 {
			row = "<tr bgcolor=" + sccPanelAlt + ">"
		}
		b.WriteString(row + "<td><font size=3 color=" + sccMuted + ">" + time.Unix(t.At, 0).UTC().Format("01-02 15:04") + "</font></td>" +
			igbTD("<font color="+c+"><b>"+igbWhole(t.Price)+"</b></font>", true) + igbTD(igbInt(t.Qty), true) +
			"<td><font size=3>" + nm(t.BuyerID) + "</font></td><td><font size=3>" + nm(t.SellerID) + "</font></td></tr>\n")
	}
	b.WriteString("</table>\n")

	// The filing, with the 28-day change coloured by whether it is good news, and the ratios
	// and rating beside it.
	if hasF {
		prev, hasPrev := evedb.SCCFilingOn(ctx, s.db, corpID, f.Day-28)
		type fline struct {
			label     string
			now, then float64
			isk       bool
			better    int // +1 more is better, -1 less is better, 0 neutral
		}
		lines := []fline{
			{"Net asset value", f.NAV, prev.NAV, true, 1},
			{"Book value / share", f.BookPS, prev.BookPS, false, 1},
			{"Earnings, 28 days", f.Earnings28, prev.Earnings28, true, 1},
			{"EPS / week", f.EPSWeek, prev.EPSWeek, false, 1},
			{"Dividends, 28 days", f.Dividends28, prev.Dividends28, true, 1},
			{"Pilots", float64(f.Members), float64(prev.Members), false, 1},
			{"ISK destroyed, 28 days", f.ISKKilled, prev.ISKKilled, true, 1},
			{"ISK lost, 28 days", f.ISKLost, prev.ISKLost, true, -1},
			{"Industry jobs delivered", float64(f.IndustryJobs), float64(prev.IndustryJobs), false, 1},
		}
		rows := 2 + len(lines)
		b.WriteString("<br><table width=100% bgcolor=" + sccPanelBG + "><tr><td colspan=4><font size=4><b><font color=" + sccAccent +
			">SCC filing</font></b></font> " + sccLabel(time.Unix(f.At, 0).UTC().Format("2006-01-02")) + "</td><td width=3 rowspan=" +
			strconv.Itoa(rows) + "></td><td valign=top width=40% rowspan=" + strconv.Itoa(rows) + " bgcolor=" + sccPanelAlt + ">" +
			sccFilingRatios(f) + "</td></tr>\n")
		b.WriteString(igbTH("Line", ">Now", ">28 days ago", ">Change"))
		for i, x := range lines {
			fmtv := func(v float64) string {
				if x.isk {
					return igbShortISK(v)
				}
				return igbWhole(v)
			}
			old, delta := dash, dash
			if hasPrev {
				old = fmtv(x.then)
				delta = sccFilingDelta(x.now, x.then, x.better)
			}
			row := "<tr>"
			if i%2 == 1 {
				row = "<tr bgcolor=" + sccPanelAlt + ">"
			}
			b.WriteString(row + "<td><font size=3>" + x.label + "</font></td>" + igbTD("<font color="+sccFigure+">"+fmtv(x.now)+"</font>", true) +
				igbTD("<font color="+sccMuted+">"+old+"</font>", true) + igbTD(delta, true) + "</tr>\n")
		}
		b.WriteString("</table>\n")
	}
	// Company pages refresh on demand: a reload mid-read loses the reader's
	// place, and the quote is one click away.
	writeSCCPage(w, &b, 0)
}

// sccLadderLevels is how deep each side of a stock page's order ladder goes.
const sccLadderLevels = 7

// sccStockSide is the panel beside a stock's trades: owners of 5% or more,
// then the corporation's own filings and notices.
func (s *NewsServer) sccStockSide(ctx context.Context, corpID, issued int64) string {
	var b strings.Builder
	b.WriteString("<font size=4><b><font color=" + sccAccent + ">Owners of 5% or more</font></b></font><br>")
	n := 0
	if holders, err := evedb.BeneficialShareHolders(ctx, s.db, corpID); err == nil && issued > 0 {
		for _, h := range holders {
			pct := float64(h.Shares) * 100 / float64(issued)
			if pct < 5 {
				break
			}
			who := htmlTextEscape(evedb.SCCOwnerName(ctx, s.db, h.HolderID))
			if h.HolderID == corpID {
				who = "<font color=" + sccAccent + ">Treasury</font>"
			}
			b.WriteString("<font size=2>" + igbBar(pct/100, 16, sccFigure) + "</font> <font size=3 color=" + sccFigure + "><b>" +
				fmt.Sprintf("%.1f%%", pct) + "</b></font> <font size=3>" + who + "</font> " + sccLabel(igbInt(h.Shares)+" sh") + "<br>")
			n++
		}
	}
	if n == 0 {
		b.WriteString(sccLabel("No holder owns 5% of the issue.") + "<br>")
	}
	if list, err := evedb.RecentSCCBulletins(ctx, s.db, corpID, 8); err == nil && len(list) > 0 {
		b.WriteString("<br><font size=4><b><font color=" + sccAccent + ">Filings and notices</font></b></font><br>")
		for _, x := range list {
			b.WriteString("<font size=3 color=" + sccMuted + ">" + time.Unix(x.At, 0).UTC().Format("01-02 15:04") + "</font> <font size=3>" +
				htmlTextEscape(x.Text) + "</font><br>")
		}
	}
	return b.String()
}

// sccFilingDelta is a filing line's 28-day change, green when it is good
// news for a shareholder and red when it is not.
func sccFilingDelta(now, then float64, better int) string {
	if now == then {
		return "<font color=" + sccMuted + ">0</font>"
	}
	var txt string
	if then != 0 {
		txt = fmt.Sprintf("%+.0f%%", (now-then)*100/math.Abs(then))
	} else {
		txt = "new"
	}
	c := sccFigure
	switch good := (now > then) == (better > 0); {
	case better == 0:
	case good:
		c = sccUp
	default:
		c = sccDown
	}
	return "<font color=" + c + ">" + txt + "</font>"
}

// sccFilingRatios is the panel beside a filing: the rating, then the ratios
// and real estate that feed it.
func sccFilingRatios(f evedb.SCCFiling) string {
	var b strings.Builder
	b.WriteString("<font size=4><b><font color=" + sccAccent + ">Rating</font></b></font><br><font size=7 color=" + sccAccent + "><b>" +
		f.Grade + "</b></font> <font size=4 color=" + sccFigure + ">" + fmt.Sprintf("%.0f", f.Score) + "</font>" + sccLabel(" / 100") +
		"<br><font size=2>" + igbBar(f.Score/100, 30, sccAccent) + "</font><br><br>")
	kv := func(label, value string) {
		b.WriteString(sccLabel(label) + " <font size=3 color=" + sccFigure + "><b>" + value + "</b></font><br>")
	}
	roe := fmt.Sprintf("%.1f%%", f.ROEPct())
	if f.ROEPct() > 0 {
		roe = "<font color=" + sccUp + ">" + roe + "</font>"
	} else if f.ROEPct() < 0 {
		roe = "<font color=" + sccDown + ">" + roe + "</font>"
	}
	kv("RETURN ON EQUITY", roe)
	kv("PAYOUT", fmt.Sprintf("%.0f%%", f.PayoutPct()))
	wars := strconv.Itoa(f.Wars)
	if f.Wars > 0 {
		wars = "<font color=" + sccDown + ">" + wars + "</font>"
	}
	kv("WARS", wars)
	kv("AGE", fmt.Sprintf("%.0f days", f.AgeDays))
	kv("OFFICES &middot; OUTPOSTS &middot; TOWERS", fmt.Sprintf("%d &middot; %d &middot; %d", f.Offices, f.Outposts, f.Starbases))
	return b.String()
}

func (s *NewsServer) handleIGBSCCChart(w http.ResponseWriter, r *http.Request) {
	serveSCCChart(w, r, s.db, sccIGBTheme, "igb")
}
