package esp

// The SCC Exchange as its own site: its chrome, its menu and its pages.
//
// The floor is the front page: composite and movers, the sectors, charts for the four most active
// listings, then the latest disclosures beside the most valuable companies. The whole board is
// /scc/listings (?view=charts for the chart grid), one sector /scc/sector?id=, and the bulletin
// feed /scc/disclosures. Only the floor and the live tape refresh: see
// docs/galnet-igb.md#caching-and-refresh.

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	evedb "gurimoon/db"
)

const (
	sccFeaturedCharts     = 4
	sccFloorDisclosures   = 8
	sccFloorCompanies     = 8
	sccDisclosuresPerPage = 40
)

// writeSCCTopBar is the slim strip above the Exchange's masthead.
func writeSCCTopBar(b *strings.Builder, open bool) {
	status := "<font color=" + sccDown + ">trading halted</font>"
	if open {
		status = "<font color=" + sccUp + ">trading open</font>"
	}
	writeSiteTopBar(b, siteSCC, "<font color="+sccAccent+"><b>SECURE COMMERCE COMMISSION</b></font> <font color="+sccMuted+
		">&middot; Exchange &middot;</font> "+status)
}

// writeSCCHeader is the top of every Exchange page: top bar, the masthead and
// tape (igbexchange_tape.go), the Exchange menu with active marked, and the
// trail for a page below a menu entry.
func (s *NewsServer) writeSCCHeader(ctx context.Context, b *strings.Builder, active string, crumbs ...igbCrumb) {
	writeSiteOpen(b, siteSCC, "SCC Exchange")
	writeSCCTopBar(b, true)
	s.writeSCCMasthead(ctx, b)
	writeSiteMenu(b, siteSCC, active)
	writeSiteCrumbs(b, siteSCC, crumbs...)
}

// sccSectorURL is a sector's page.
func sccSectorURL(sector string) string {
	if i := evedb.SCCSectorIndex(sector); i > 0 {
		return igbSCCURL("/scc/sector", "id", strconv.Itoa(i))
	}
	return igbSCCURL("/scc/sector")
}

// sccCompanyLink is a corporation's name linked to its company page, never to a combat record.
func sccCompanyLink(ticker, name string) string {
	return `<a href="` + igbSCCURL("/scc/stock", "t", ticker) + `" alt="` + htmlAttrEscape("Quote, chart and filing") + `">` +
		igbText(name) + `</a>`
}

// ── the floor ───────────────────────────────────────────────────────────────

func (s *NewsServer) handleIGBSCC(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	var b strings.Builder
	s.writeSCCHeader(ctx, &b, "floor")

	board, err := evedb.SCCBoard(ctx, s.db, evedb.SCCListingListed)
	if err != nil {
		log.Printf("igb: SCCBoard: %v", err)
		b.WriteString("<font size=4>The exchange is not available.</font>")
		writeSCCPage(w, &b, sccFloorRefresh)
		return
	}
	if len(board) == 0 {
		b.WriteString("<br><font size=4>No corporation is listed yet. A CEO or Director can apply at any station's ")
		b.WriteString(`<a href="` + igbSCCURL("/scc/desks") + `">Stock Exchange desk</a>.</font><br>`)
		s.writeBulletins(ctx, &b, 0, 12)
		writeSCCPage(w, &b, sccFloorRefresh)
		return
	}

	s.writeSCCCompositeAndMovers(ctx, &b, board)
	s.writeSCCSectorStrip(ctx, &b)

	// Featured: the most active listings only, because every chart on the floor is refetched on
	// every reload.
	active := append([]evedb.SCCBoardRow(nil), board...)
	sort.SliceStable(active, func(i, j int) bool {
		if active[i].Value7d != active[j].Value7d {
			return active[i].Value7d > active[j].Value7d
		}
		return active[i].MarketCap > active[j].MarketCap
	})
	if len(active) > sccFeaturedCharts {
		active = active[:sccFeaturedCharts]
	}
	b.WriteString(igbH("Featured") + sccChartLegend() + " &nbsp;<font size=3><a href=\"" +
		igbSCCURL("/scc/listings", "view", "charts") + "\">every listing as a chart &raquo;</a></font><br>\n")
	writeSCCChartGrid(&b, active)

	// Latest disclosures beside the most valuable companies, row for row.
	bulletins, _ := evedb.RecentSCCBulletins(ctx, s.db, 0, sccFloorDisclosures)
	byCap := append([]evedb.SCCBoardRow(nil), board...)
	sort.SliceStable(byCap, func(i, j int) bool { return byCap[i].MarketCap > byCap[j].MarketCap })
	if len(byCap) > sccFloorCompanies {
		byCap = byCap[:sccFloorCompanies]
	}
	tickers := sccTickersByCorp(board)
	b.WriteString("<br><table width=100% bgcolor=" + sccPanelBG + "><tr><td colspan=2 valign=bottom><font size=5><b><font color=" +
		sccAccent + ">Latest disclosures</font></b></font> <font size=3><a href=\"" + igbSCCURL("/scc/disclosures") +
		"\">all &raquo;</a></font></td><td width=12></td><td colspan=3 valign=bottom><font size=5><b><font color=" + sccAccent +
		">Most valuable companies</font></b></font> <font size=3><a href=\"" + igbSCCURL("/scc/listings") +
		"\">the board &raquo;</a></font></td></tr>\n")
	for i := 0; i < max(len(bulletins), len(byCap)); i++ {
		bg := sccPanelBG
		if i%2 == 1 {
			bg = sccPanelAlt
		}
		b.WriteString("<tr>")
		if i < len(bulletins) {
			x := bulletins[i]
			b.WriteString("<td width=90 valign=top bgcolor=" + bg + "><font size=3 color=" + sccMuted + ">" +
				time.Unix(x.At, 0).UTC().Format("01-02 15:04") + "</font>" + sccTickerTag(tickers[x.CorpID]) +
				"</td><td valign=top bgcolor=" + bg + "><font size=3>" + igbText(x.Text) + "</font></td>")
		} else {
			b.WriteString("<td bgcolor=" + bg + "></td><td bgcolor=" + bg + "></td>")
		}
		b.WriteString("<td></td>")
		if i < len(byCap) {
			c := byCap[i]
			b.WriteString("<td width=36 bgcolor=" + bg + `><a href="` + igbSCCURL("/scc/stock", "t", c.Ticker) + `">` +
				igbCorpLogo(c.CorpID, 32) + "</a></td><td bgcolor=" + bg + "><font size=4><b>" + igbSCCStockLink(c.Ticker) +
				"</b></font> <font size=3>" + sccCompanyLink(c.Ticker, c.Name) + "</font><br><font size=2 color=" + sccMuted + ">" +
				igbText(c.Sector) + "</font></td><td align=right bgcolor=" + bg + "><font size=4 color=" + sccFigure + ">" +
				igbShortISK(c.MarketCap) + "</font><br><font size=3>" + igbSign(c.Change) + "</font></td>")
		} else {
			b.WriteString("<td bgcolor=" + bg + "></td><td bgcolor=" + bg + "></td><td bgcolor=" + bg + "></td>")
		}
		b.WriteString("</tr>\n")
	}
	b.WriteString("</table>\n")
	writeSCCPage(w, &b, sccFloorRefresh)
}

// sccTickersByCorp maps a board's corporations to their tickers.
func sccTickersByCorp(board []evedb.SCCBoardRow) map[int64]string {
	m := make(map[int64]string, len(board))
	for _, r := range board {
		m[r.CorpID] = r.Ticker
	}
	return m
}

// sccTickerTag is a bulletin's ticker, linked, under its timestamp.
func sccTickerTag(t string) string {
	if t == "" {
		return ""
	}
	return "<br><font size=3><b>" + igbSCCStockLink(t) + "</b></font>"
}

// writeSCCCompositeAndMovers is the floor's first row: the composite chart
// with the market's movers in one panel beside it.
func (s *NewsServer) writeSCCCompositeAndMovers(ctx context.Context, b *strings.Builder, board []evedb.SCCBoardRow) {
	sum := sccSummaryMemo(ctx, s.db)
	gainers, losers := []evedb.SCCBoardRow{}, []evedb.SCCBoardRow{}
	for _, r := range board {
		switch sccDir(r.Change).key {
		case "up":
			gainers = append(gainers, r)
		case "down":
			losers = append(losers, r)
		}
	}
	sort.Slice(gainers, func(i, j int) bool { return gainers[i].Change > gainers[j].Change })
	sort.Slice(losers, func(i, j int) bool { return losers[i].Change < losers[j].Change })
	active := append([]evedb.SCCBoardRow(nil), board...)
	sort.Slice(active, func(i, j int) bool { return active[i].Value7d > active[j].Value7d })
	const moverRows = 5
	b.WriteString("<br><table width=100% bgcolor=" + sccPanelBG + "><tr><td valign=top width=566 rowspan=" +
		strconv.Itoa(moverRows+2) + ">")
	b.WriteString("<font size=5><b><font color=" + sccAccent + ">SCC Composite</font></b></font>")
	if sum.Composite > 0 {
		chg := 0.0
		if sum.CompositePrev > 0 {
			chg = sum.Composite/sum.CompositePrev - 1
		}
		b.WriteString(" &nbsp; <font size=6 color=" + sccFigure + "><b>" + fmt.Sprintf("%.1f", sum.Composite) +
			"</b></font> <font size=4>" + igbSign(chg) + "</font>")
	}
	b.WriteString("<br><img src=\"" + sccChartURL("index", "0", "w", "560", "h", "210") + "\" width=560 height=210></td>")
	b.WriteString("<td colspan=2 valign=top>" + sccStat("LISTED", strconv.Itoa(sum.Listed)) + "</td>" +
		"<td colspan=2 valign=top>" + sccStat("MARKET CAP", igbShortISK(sum.TotalCap)+" ISK") + "</td>" +
		"<td colspan=2 valign=top>" + sccStat("ON THE BOOK", igbInt(int64(sum.OpenOrders))+" orders") + "</td></tr>\n")
	b.WriteString("<tr>")
	for _, t := range []string{"Top gainers", "Top losers", "Most active, 7d"} {
		b.WriteString("<td colspan=2><font size=3 color=" + sccAccent + "><b>" + t + "</b></font></td>")
	}
	b.WriteString("</tr>\n")
	mover := func(rows []evedb.SCCBoardRow, i int, val func(evedb.SCCBoardRow) string) string {
		if i >= len(rows) {
			if i == 0 {
				return "<td colspan=2><font size=3 color=" + sccMuted + ">none today</font></td>"
			}
			return "<td></td><td></td>"
		}
		return "<td><font size=4><b>" + igbSCCStockLink(rows[i].Ticker) + "</b></font></td><td align=right><font size=4>" +
			val(rows[i]) + "</font>&nbsp;&nbsp;</td>"
	}
	pct := func(r evedb.SCCBoardRow) string { return igbSign(r.Change) }
	for i := 0; i < moverRows; i++ {
		b.WriteString("<tr>" + mover(gainers, i, pct) + mover(losers, i, pct) + mover(active, i, func(r evedb.SCCBoardRow) string {
			if r.Value7d <= 0 {
				return "<font color=" + sccMuted + ">&mdash;</font>"
			}
			return "<font color=" + sccFigure + ">" + igbShortISK(r.Value7d) + "</font>"
		}) + "</tr>\n")
	}
	b.WriteString("</table>\n")
}

// writeSCCSectorStrip is one cell per sector across a fixed ~850px of
// sparkline, each linking to the sector's own page.
func (s *NewsServer) writeSCCSectorStrip(ctx context.Context, b *strings.Builder) {
	cellPct := strconv.Itoa(100/len(evedb.SCCSectors)) + "%"
	sparkW := strconv.Itoa(850 / len(evedb.SCCSectors))
	climate := evedb.SCCSectorClimate(ctx, s.db)
	b.WriteString("<table width=100% bgcolor=" + sccPanelAlt + "><tr>")
	for i, name := range evedb.SCCSectors {
		pts, _ := evedb.SCCIndexSeries(ctx, s.db, i+1, 2)
		b.WriteString("<td valign=top width=" + cellPct + "><font size=3><b><a href=\"" + sccSectorURL(name) + "\">" + name +
			"</a></b></font><br>")
		if c, ok := climate[name]; ok {
			b.WriteString("<a href=\"" + igbSCCURL("/scc/macro") + "\">" + sccClimateCell(c, 3) + "</a><br>")
		}
		if len(pts) == 0 {
			b.WriteString("<font size=4 color=" + sccMuted + ">no listings</font></td>")
			continue
		}
		last := pts[len(pts)-1]
		chg := 0.0
		if len(pts) > 1 && pts[0].Value > 0 {
			chg = last.Value/pts[0].Value - 1
		}
		b.WriteString("<font size=5 color=" + sccFigure + "><b>" + fmt.Sprintf("%.1f", last.Value) + "</b></font> <font size=3>" +
			igbSign(chg) + " &middot; " + strconv.Itoa(last.Members) + "</font><br><a href=\"" + sccSectorURL(name) +
			"\"><img src=\"" + sccChartURL("index", strconv.Itoa(i+1), "w", sparkW, "h", "40") + "\" width=" + sparkW +
			" height=40></a></td>")
	}
	b.WriteString("</tr></table>\n")
}

// writeSCCChartGrid is listings as charts, two to a row.
func writeSCCChartGrid(b *strings.Builder, rows []evedb.SCCBoardRow) {
	b.WriteString("<table width=100%>")
	for i, r := range rows {
		if i%2 == 0 {
			b.WriteString("<tr>")
		}
		bg := sccPanelBG
		if (i/2)%2 == 1 {
			bg = sccPanelAlt
		}
		grade := ""
		if r.HasFiling {
			grade = r.Filing.Grade
		}
		vs := ""
		if up, ok := sccUpside(r); ok {
			vs = " &middot; " + sccSignedPct(-up/(1+up)) + " vs fair"
		}
		b.WriteString("<td valign=top width=50% bgcolor=" + bg + "><font size=5><b>" + igbSCCStockLink(r.Ticker) +
			"</b></font> <font size=3 color=" + sccMuted + ">" + igbText(r.Name) + " &middot; " + igbText(r.Sector) +
			"</font> <font size=4 color=" + sccAccent + "><b>" + grade + "</b></font><br>" +
			sccArrowImg(sccDir(r.Change).key, bg) + " <font size=4><font color=" + sccFigure + "><b>" + igbWhole(r.Price) +
			"</b></font> " + sccChangeCell(r) + vs + "</font><br><a href=\"" + igbSCCURL("/scc/stock", "t", r.Ticker) +
			"\"><img src=\"" + sccChartURL("t", r.Ticker, "band", "1", "w", "430", "h", "180") + "\" width=430 height=180></a></td>")
		if i%2 == 1 || i == len(rows)-1 {
			b.WriteString("</tr>\n")
		}
	}
	b.WriteString("</table>\n")
}

// ── listings ────────────────────────────────────────────────────────────────

// sccSortKeys are the board's sortable columns, all descending.
var sccSortKeys = map[string]func(evedb.SCCBoardRow) float64{
	"cap": func(r evedb.SCCBoardRow) float64 { return r.MarketCap },
	"chg": func(r evedb.SCCBoardRow) float64 { return r.Change },
	"yield": func(r evedb.SCCBoardRow) float64 {
		if !r.HasFiling {
			return -1e18
		}
		return r.Filing.YieldPct()
	},
	"pe": func(r evedb.SCCBoardRow) float64 {
		// Cheapest earnings first: a lower positive P/E sorts higher; none last.
		if !r.HasFiling || r.Filing.PE() <= 0 {
			return -1e18
		}
		return -r.Filing.PE()
	},
	"vol": func(r evedb.SCCBoardRow) float64 { return float64(r.Volume7d) },
	"upside": func(r evedb.SCCBoardRow) float64 {
		if u, ok := sccUpside(r); ok {
			return u
		}
		return -1e18
	},
}

// sortSCCBoard orders a board by one of sccSortKeys, ties by ticker.
func sortSCCBoard(rows []evedb.SCCBoardRow, key string) {
	f, ok := sccSortKeys[key]
	if !ok {
		f = sccSortKeys["cap"]
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := f(rows[i]), f(rows[j])
		if a != b {
			return a > b
		}
		return rows[i].Ticker < rows[j].Ticker
	})
}

func (s *NewsServer) handleSCCListings(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	sortKey := r.URL.Query().Get("sort")
	if _, ok := sccSortKeys[sortKey]; !ok {
		sortKey = "cap"
	}
	view := r.URL.Query().Get("view")
	if view != "charts" {
		view = ""
	}
	var b strings.Builder
	s.writeSCCHeader(ctx, &b, "listings")
	board, err := evedb.SCCBoard(ctx, s.db, evedb.SCCListingListed)
	if err != nil {
		log.Printf("igb: SCCBoard: %v", err)
		b.WriteString("<font size=4>The board is not available.</font>")
		writeSCCPage(w, &b, 0)
		return
	}
	sortSCCBoard(board, sortKey)
	writeSCCListings(&b, board, sortKey, view, "/scc/listings")
	writeSCCPage(w, &b, 0)
}

// writeSCCListings is the board, or the chart grid, with sort links that carry
// the view and toggles that carry the sort. path is the page the links
// return to (the listings page, or a sector's).
func writeSCCListings(b *strings.Builder, board []evedb.SCCBoardRow, sortKey, view, path string, extra ...string) {
	link := func(sk, vw string) string {
		return igbSCCURL(path, append([]string{"sort", sk, "view", vw}, extra...)...)
	}
	b.WriteString("<br><font size=5><b><font color=" + sccAccent + ">" + strconv.Itoa(len(board)) + " listings</font></b></font> &nbsp;<font size=3>")
	if view == "charts" {
		b.WriteString(`<a href="` + link(sortKey, "") + `">Table</a> &middot; <font color=` + sccAccent + `><b>Charts</b></font>`)
	} else {
		b.WriteString(`<font color=` + sccAccent + `><b>Table</b></font> &middot; <a href="` + link(sortKey, "charts") + `">Charts</a>`)
	}
	b.WriteString("</font><br>\n")
	if len(board) == 0 {
		b.WriteString("<font size=4 color=" + sccMuted + ">Nothing is listed here.</font><br>")
		return
	}
	if view == "charts" {
		b.WriteString(sccChartLegend() + "<br>\n")
		writeSCCChartGrid(b, board)
		return
	}
	cols := []struct{ label, key, width string }{
		{"", "", "4%"}, {"Ticker", "", "6%"}, {"Corporation", "", "19%"}, {"Sector", "", "9%"}, {">Last", "", "8%"},
		{">Day", "chg", "7%"}, {">Fair value", "", "8%"}, {">Upside", "upside", "7%"}, {">Market cap", "cap", "9%"},
		{"Rating", "", "5%"}, {">P/E", "pe", "5%"}, {">Yield", "yield", "6%"}, {">Vol 7d", "vol", "7%"},
	}
	b.WriteString("<table width=100% bgcolor=" + sccPanelBG + "><tr>")
	for _, c := range cols {
		align, label := "", c.label
		if strings.HasPrefix(label, ">") {
			align, label = " align=right", label[1:]
		}
		switch {
		case c.key == "":
			label = "<font color=" + sccHeadColor + ">" + label + "</font>"
		case c.key == sortKey:
			label = "<font color=" + sccAccent + ">" + label + " &darr;</font>"
		default:
			label = `<a href="` + link(c.key, view) + `" alt="Sort by ` + stripHTML(label) + `">` + label + `</a>`
		}
		b.WriteString("<td" + align + " width=" + c.width + "><font size=3><b>" + label + "</b></font></td>")
	}
	b.WriteString("</tr>\n")
	for i, r := range board {
		pe, yield, grade := "&mdash;", "&mdash;", "&mdash;"
		if r.HasFiling {
			if v := r.Filing.PE(); v > 0 {
				pe = fmt.Sprintf("%.1f", v)
			}
			yield = fmt.Sprintf("%.1f%%", r.Filing.YieldPct())
			grade = r.Filing.Grade
		}
		fv, up := "&mdash;", "&mdash;"
		if u, ok := sccUpside(r); ok {
			fv, up = igbWhole(sccFairValue(r)), sccSignedPct(u)
		}
		row := "<tr>"
		if i%2 == 1 {
			row = "<tr bgcolor=" + sccPanelAlt + ">"
		}
		b.WriteString(row + `<td><a href="` + igbSCCURL("/scc/stock", "t", r.Ticker) + `">` + igbCorpLogo(r.CorpID, 32) + "</a></td>" +
			igbTD("<b>"+igbSCCStockLink(r.Ticker)+"</b>", false) +
			igbTD(sccCompanyLink(r.Ticker, r.Name), false) + igbTD(`<a href="`+sccSectorURL(r.Sector)+`">`+igbText(r.Sector)+`</a>`, false) +
			igbTD("<font color="+sccFigure+">"+igbWhole(r.Price)+"</font>", true) + igbTD(sccChangeCell(r), true) +
			igbTD(fv, true) + igbTD(up, true) +
			igbTD(igbShortISK(r.MarketCap), true) + igbTD(grade, false) + igbTD(pe, true) + igbTD(yield, true) +
			igbTD(igbInt(r.Volume7d), true) + "</tr>\n")
	}
	b.WriteString("</table>\n")
	b.WriteString(igbNote("Fair value is the Commission's projection: book value plus sixteen weeks of earnings (four weeks of losses), discounted for the stock's rating."))
}

// ── sectors ─────────────────────────────────────────────────────────────────

func (s *NewsServer) handleSCCSector(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	id, _ := strconv.Atoi(r.URL.Query().Get("id"))
	var b strings.Builder
	if id < 1 || id > len(evedb.SCCSectors) {
		// No sector picked: the strip of all of them is the index of this page.
		s.writeSCCHeader(ctx, &b, "sectors")
		b.WriteString(igbH("Sectors"))
		s.writeSCCSectorStrip(ctx, &b)
		writeSCCPage(w, &b, 0)
		return
	}
	name := evedb.SCCSectors[id-1]
	s.writeSCCHeader(ctx, &b, "", igbCrumb{"Sectors", igbSCCURL("/scc/sector")}, igbCrumb{name, ""})
	pts, _ := evedb.SCCIndexSeries(ctx, s.db, id, 2)
	b.WriteString("<br><table width=100% bgcolor=" + sccPanelBG + "><tr><td valign=top width=636>")
	b.WriteString("<font size=6><b><font color=" + sccAccent + ">" + name + "</font></b></font>")
	if len(pts) > 0 {
		last := pts[len(pts)-1]
		chg := 0.0
		if len(pts) > 1 && pts[0].Value > 0 {
			chg = last.Value/pts[0].Value - 1
		}
		b.WriteString(" &nbsp;<font size=6 color=" + sccFigure + "><b>" + fmt.Sprintf("%.1f", last.Value) + "</b></font> <font size=4>" +
			igbSign(chg) + "</font>")
	}
	b.WriteString("<br><img src=\"" + sccChartURL("index", strconv.Itoa(id), "w", "630", "h", "240") + "\" width=630 height=240></td>")
	b.WriteString("<td valign=top>")
	if len(pts) > 0 {
		last := pts[len(pts)-1]
		b.WriteString(sccStat("MEMBERS", strconv.Itoa(last.Members)) + "<br><br>" + sccStat("SECTOR CAP", igbShortISK(last.Cap)+" ISK"))
		if c, ok := evedb.SCCSectorClimate(ctx, s.db)[name]; ok {
			b.WriteString("<br><br>" + sccLabel("CLIMATE") + "<br><a href=\"" + igbSCCURL("/scc/macro") + "\">" + sccClimateCell(c, 4) + "</a>")
		}
	} else {
		b.WriteString(sccLabel("No company is listed in this sector yet."))
	}
	b.WriteString("</td></tr></table>\n")

	board, err := evedb.SCCBoard(ctx, s.db, evedb.SCCListingListed)
	if err != nil {
		log.Printf("igb: SCCBoard: %v", err)
	}
	var members []evedb.SCCBoardRow
	for _, r := range board {
		if strings.EqualFold(r.Sector, name) {
			members = append(members, r)
		}
	}
	sortKey := r.URL.Query().Get("sort")
	if _, ok := sccSortKeys[sortKey]; !ok {
		sortKey = "cap"
	}
	view := r.URL.Query().Get("view")
	if view != "charts" {
		view = ""
	}
	sortSCCBoard(members, sortKey)
	writeSCCListings(&b, members, sortKey, view, "/scc/sector", "id", strconv.Itoa(id))
	writeSCCPage(w, &b, 0)
}

// ── disclosures ─────────────────────────────────────────────────────────────

func (s *NewsServer) handleSCCDisclosures(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	q := r.URL.Query()
	ticker := strings.ToUpper(strings.TrimSpace(q.Get("t")))
	kind := sccDisclosureKind(q.Get("k"))
	page, _ := strconv.Atoi(q.Get("page"))
	if page < 0 {
		page = 0
	}
	var corpID int64
	if ticker != "" {
		corpID, _ = evedb.SCCListingByTicker(ctx, s.db, ticker)
	}
	var b strings.Builder
	s.writeSCCHeader(ctx, &b, "disclosures")
	tickers := sccTickersByCorp(sccTapeBoard(ctx, s.db))

	b.WriteString(igbH("Disclosures"))
	b.WriteString(`<form action="` + newsHost + `/scc/disclosures" method="get"><font size=3>Company ticker: </font>` +
		`<input type="text" name="t" value="` + htmlAttrEscape(ticker) + `" size="8">`)
	if kind != "" {
		b.WriteString(`<input type="hidden" name="k" value="` + htmlAttrEscape(kind) + `">`)
	}
	b.WriteString(` <input type="submit" value="Filter">`)
	if ticker != "" {
		b.WriteString(` <font size=3><a href="` + igbSCCURL("/scc/disclosures", "k", kind) + `">every company</a></font>`)
	}
	b.WriteString("</form>\n")
	// The kinds, as a row of links: the one in force in the accent colour.
	b.WriteString("<font size=3>")
	for i, k := range sccDisclosureKinds {
		if i > 0 {
			b.WriteString(" &middot; ")
		}
		if k.key == kind {
			b.WriteString("<font color=" + sccAccent + "><b>" + k.label + "</b></font>")
		} else {
			b.WriteString(`<a href="` + igbSCCURL("/scc/disclosures", "t", ticker, "k", k.key) + `">` + k.label + `</a>`)
		}
	}
	b.WriteString("</font><br>\n")
	if ticker != "" && corpID == 0 {
		b.WriteString("<font size=4>No listing has the ticker &quot;" + igbText(ticker) + "&quot;.</font><br>")
		writeSCCPage(w, &b, 0)
		return
	}

	list, err := evedb.SCCBulletinsPage(ctx, s.db, corpID, kind, sccDisclosuresPerPage+1, page*sccDisclosuresPerPage)
	if err != nil {
		log.Printf("igb: SCCBulletinsPage: %v", err)
	}
	more := len(list) > sccDisclosuresPerPage
	if more {
		list = list[:sccDisclosuresPerPage]
	}
	if len(list) == 0 {
		b.WriteString("<font size=4 color=" + sccMuted + ">Nothing has been disclosed.</font><br>")
	} else {
		b.WriteString("<table width=100% bgcolor=" + sccPanelBG + ">\n")
		for i, x := range list {
			bg := sccPanelBG
			if i%2 == 1 {
				bg = sccPanelAlt
			}
			tag := "&nbsp;"
			if t := tickers[x.CorpID]; t != "" {
				tag = "<font size=4><b>" + igbSCCStockLink(t) + "</b></font>"
			}
			b.WriteString("<tr><td width=140 valign=top bgcolor=" + bg + "><font size=3 color=" + sccMuted + ">" +
				igbYCTime(time.Unix(x.At, 0)) + "</font></td><td width=70 valign=top bgcolor=" + bg + ">" + tag +
				"</td><td valign=top bgcolor=" + bg + "><font size=4>" + igbText(x.Text) + "</font></td></tr>\n")
		}
		b.WriteString("</table>\n")
	}
	b.WriteString("<font size=3>")
	if page > 0 {
		b.WriteString(`<a href="` + igbSCCURL("/scc/disclosures", "t", ticker, "k", kind, "page", strconv.Itoa(page-1)) + `">&laquo; newer</a> &nbsp;`)
	}
	if more {
		b.WriteString(`<a href="` + igbSCCURL("/scc/disclosures", "t", ticker, "k", kind, "page", strconv.Itoa(page+1)) + `">older &raquo;</a>`)
	}
	b.WriteString("</font><br>")
	writeSCCPage(w, &b, 0)
}

// sccDisclosureKinds is the Disclosures page's kind filter, "" first.
var sccDisclosureKinds = []struct{ key, label string }{
	{"", "All"},
	{evedb.SCCBulletinEvent, "Material events"},
	{evedb.SCCBulletinRating, "Ratings"},
	{evedb.SCCBulletinDividend, "Dividends"},
	{evedb.SCCBulletinStake, "Ownership"},
	{evedb.SCCBulletinInsider, "Insiders"},
	{evedb.SCCBulletinIPO, "Listings"},
	{evedb.SCCBulletinDelist, "Delistings"},
	{evedb.SCCBulletinMacro, "Macro"},
}

// sccDisclosureKind accepts only a kind the filter offers.
func sccDisclosureKind(k string) string {
	for _, x := range sccDisclosureKinds {
		if x.key == k {
			return k
		}
	}
	return ""
}
