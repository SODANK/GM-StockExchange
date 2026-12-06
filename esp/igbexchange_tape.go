package esp

// The SCC quote tape: the ticker every Exchange page wears, the live tape page, and the
// headlines the billboards in space scroll.
//
// The in-game browser cannot animate (no marquee, no scripting, a GIF loads as its first frame),
// so the tape steps: each load starts a little further along the list and the live tape page
// reloads every two seconds. See docs/galnet-igb.md#caching-and-refresh. The billboards in space
// pan a texture filled from /mb/news-headlines.asp. Every figure on the tape is public: the last
// price, the day's move, and the SCC's fair value with the upside to it.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	evedb "gurimoon/db"
)

const (
	sccTapeTTL        = 10 * time.Second
	sccTapeWidth      = 6 // quotes on one band
	sccTapeStepSec    = 2 // the live tape advances one quote per step
	sccFloorRefresh   = 20
	sccTapePageReload = 2
	sccFairHorizonWks = evedb.SCCFairHorizonWeeks // the neutral investor's horizon
)

// sccTapeBoard is the listed board in ticker order, memoised in db for ten seconds: the live
// tape page reloads every two seconds for every pilot watching it, and the station desk polls
// the same memo.
func sccTapeBoard(ctx context.Context, db evedb.DBTX) []evedb.SCCBoardRow {
	return evedb.SCCBoardCached(ctx, db)
}

// sccFairValue is the SCC's projection for a stock (evedb.SCCBoardFairValue).
func sccFairValue(r evedb.SCCBoardRow) float64 { return evedb.SCCBoardFairValue(r) }

// sccUpside is the fair value's distance above (or below) the price.
func sccUpside(r evedb.SCCBoardRow) (float64, bool) { return evedb.SCCBoardUpside(r) }

// writeSCCTape draws one band of the tape: n quotes starting at offset, wrapping round the board.
// The browser has no CSS, so each quote is its own cell tinted green or red by the day's move,
// with an arrow image (sccArrowPNG) beside the ticker, and the band opens on a solid block of the
// Commission's gold carrying bug as its caption ("" draws none).
func writeSCCTape(b *strings.Builder, rows []evedb.SCCBoardRow, offset, n int, bug string) {
	b.WriteString("<table width=100% bgcolor=" + sccBandBG + "><tr>")
	if bug != "" {
		b.WriteString("<td width=62 align=center valign=middle bgcolor=" + sccGold + "><font size=5 color=" + sccPageBG +
			"><b>SCC</b></font><br><font size=2 color=" + sccPageBG + "><b>" + bug + "</b></font></td>")
	}
	if len(rows) == 0 {
		b.WriteString("<td><font size=3 color=" + sccMuted + ">The tape is quiet: no stock is listed on the exchange today.</font></td></tr></table>\n")
		return
	}
	n = min(n, len(rows))
	for k := 0; k < n; k++ {
		r := rows[(offset+k)%len(rows)]
		dir := sccDir(r.Change)
		move := "<font size=4 color=" + dir.fg + "><b>" + fmt.Sprintf("%+.1f%%", r.Change*100) + "</b></font>"
		if r.Halted(time.Now().Unix()) {
			move = "<font size=4>" + sccHaltTag() + "</font>"
		}
		b.WriteString("<td width=3></td><td valign=top bgcolor=" + dir.bg + ">" + sccArrowImg(dir.key) +
			" <font size=5><b>" + igbSCCStockLink(r.Ticker) + "</b></font> &nbsp;<font size=5 color=" + sccFigure + "><b>" +
			igbWhole(r.Price) + "</b></font><br>" + move + " &nbsp;<font size=2 color=" + sccMuted + ">FAIR</font> ")
		if up, ok := sccUpside(r); ok {
			b.WriteString("<font size=3 color=" + sccAccent + ">" + igbWhole(sccFairValue(r)) + "</font> <font size=3>" +
				sccSignedPct(up) + "</font>")
		} else {
			b.WriteString("<font size=3 color=" + sccMuted + ">awaiting filing</font>")
		}
		b.WriteString("</td>")
	}
	b.WriteString("</tr></table>\n")
}

// sccDirection is how one move is dressed: text colour, cell tint, and the
// arrow image's key.
type sccDirection struct{ key, fg, bg string }

func sccDir(frac float64) sccDirection {
	switch {
	case frac > 0.00005:
		return sccDirection{"up", sccUp, sccUpBG}
	case frac < -0.00005:
		return sccDirection{"down", sccDown, sccDownBG}
	}
	return sccDirection{"flat", sccMuted, sccFlatBG}
}

func sccSignedPct(frac float64) string {
	c := newsTextColor
	switch {
	case frac > 0.005:
		c = sccUp
	case frac < -0.005:
		c = sccDown
	}
	return "<font color=" + c + ">" + fmt.Sprintf("%+.0f%%", frac*100) + "</font>"
}

var (
	sccSummaryMu sync.Mutex
	sccSummary   evedb.SCCSummary
	sccSummaryAt time.Time
)

// sccSummaryMemo is the headline numbers, memoised like the tape: every
// Exchange page's masthead reads them.
func sccSummaryMemo(ctx context.Context, db evedb.DBTX) evedb.SCCSummary {
	sccSummaryMu.Lock()
	defer sccSummaryMu.Unlock()
	if time.Since(sccSummaryAt) >= sccTapeTTL {
		sccSummary, sccSummaryAt = evedb.LoadSCCSummary(ctx, db), time.Now()
	}
	return sccSummary
}

// sccBreadth counts the board's advancers, decliners and unchanged.
func sccBreadth(rows []evedb.SCCBoardRow) (up, down, flat int) {
	for _, r := range rows {
		switch sccDir(r.Change).key {
		case "up":
			up++
		case "down":
			down++
		default:
			flat++
		}
	}
	return
}

// sccBreadthBar is the board's breadth as one pipe bar: green advancing,
// red declining, grey unchanged.
func sccBreadthBar(up, down, flat, width int) string {
	total := up + down + flat
	if total == 0 {
		return ""
	}
	g := int(math.Round(float64(width*up) / float64(total)))
	r := int(math.Round(float64(width*down) / float64(total)))
	if g+r > width {
		r = width - g
	}
	return "<font color=" + sccUp + "><b>" + strings.Repeat("|", g) + "</b></font><font color=" + sccDown + "><b>" +
		strings.Repeat("|", r) + "</b></font><font color=#45474b><b>" + strings.Repeat("|", width-g-r) + "</b></font>"
}

// writeSCCMasthead is the top of every Exchange page: the Commission's name,
// the market's breadth and turnover, the exchange clock, the composite, and a
// band of the tape that starts a little further along on every load.
func (s *NewsServer) writeSCCMasthead(ctx context.Context, b *strings.Builder) {
	now := time.Now().UTC()
	comp := "&mdash;"
	if pts, _ := evedb.SCCIndexSeries(ctx, s.db, 0, 2); len(pts) > 0 {
		last := pts[len(pts)-1]
		chg := 0.0
		if len(pts) > 1 && pts[0].Value > 0 {
			chg = last.Value/pts[0].Value - 1
		}
		comp = sccArrowImg(sccDir(chg).key, sccPanelBG) + " <font color=" + sccFigure + "><b>" + fmt.Sprintf("%.1f", last.Value) +
			"</b></font> <font size=4>" + igbSign(chg) + "</font>"
	}
	_, commission := sccCommission(ctx, s.db)
	rows := sccTapeBoard(ctx, s.db)
	b.WriteString("<table width=100% bgcolor=" + sccPanelBG + "><tr><td width=72 valign=middle>" + s.sccEmblem(ctx, 64) + "</td>" +
		"<td valign=middle><font size=3 color=" + sccAccent + "><b>" + htmlTextEscape(strings.ToUpper(commission)) + "</b></font><br>" +
		"<font size=7 color=" + sccFigure + "><b>SCC Exchange</b></font></td>")
	// The middle of the masthead is the market at a glance: how much of the
	// board is up, how much is down, and how much changed hands.
	b.WriteString("<td valign=middle>")
	if len(rows) > 0 {
		up, down, flat := sccBreadth(rows)
		sum := sccSummaryMemo(ctx, s.db)
		b.WriteString(sccLabel("MARKET BREADTH") + "<br><font size=4><font color=" + sccUp + "><b>" + strconv.Itoa(up) +
			"</b></font> " + sccLabel("up") + " &nbsp;<font color=" + sccDown + "><b>" + strconv.Itoa(down) + "</b></font> " +
			sccLabel("down") + " &nbsp;<font color=" + sccFigure + "><b>" + strconv.Itoa(flat) + "</b></font> " + sccLabel("unchanged") +
			"</font><br><font size=3>" + sccBreadthBar(up, down, flat, 36) + "</font><br>" +
			sccLabel("24H TURNOVER") + " <font size=3 color=" + sccFigure + "><b>" + igbShortISK(sum.Value24h) + " ISK</b></font> " +
			sccLabel("in "+igbInt(int64(sum.Trades24h))+" fills &middot; cap "+igbShortISK(sum.TotalCap)))
	}
	b.WriteString("</td><td align=right valign=middle><font size=3 color=" + sccMuted + ">EXCHANGE TIME</font> <font size=4 color=" + sccFigure +
		"><b>" + now.Format("15:04") + "</b></font> <font size=3 color=" + sccUp + ">&middot; trading open</font><br>" +
		"<font size=3 color=" + sccMuted + ">SCC COMPOSITE</font> <font size=5>" + comp + "</font></td></tr></table>\n")
	offset := 0
	if len(rows) > 0 {
		offset = int(now.Unix()/sccFloorRefresh) % len(rows)
	}
	writeSCCTape(b, rows, offset, sccTapeWidth, "TAPE")
}

// handleIGBSCCTape is the live tape: every listing, two bands deep, stepping
// one quote along every two seconds.
func (s *NewsServer) handleIGBSCCTape(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	var b strings.Builder
	writeSiteOpen(&b, siteSCC, "SCC Exchange")
	writeSCCTopBar(&b, true)
	writeSiteMenu(&b, siteSCC, "tape")
	now := time.Now().UTC()
	rows := sccTapeBoard(ctx, s.db)
	b.WriteString("<table><tr><td width=40 valign=middle>" + s.sccEmblem(ctx, 32) + "</td><td valign=middle>" +
		"<font size=4 color=" + sccAccent + "><b>SCC EXCHANGE &middot; LIVE TAPE &middot; " + now.Format("15:04:05") + "</b></font></td></tr></table>\n")
	step := 0
	if len(rows) > 0 {
		step = int(now.Unix()/sccTapeStepSec) % len(rows)
	}
	writeSCCTape(&b, rows, step, sccTapeWidth, "LIVE")
	if len(rows) > sccTapeWidth {
		writeSCCTape(&b, rows, step+sccTapeWidth, sccTapeWidth, "LIVE")
	}
	// The whole board, as the tape's legend.
	if len(rows) > 0 {
		b.WriteString("<br><table width=100%>\n" + igbTH("Stock", ">Last", ">Day", ">Fair value", ">Upside", "Rating"))
		for _, r := range rows {
			fv, up, grade := "&mdash;", "&mdash;", "&mdash;"
			if u, ok := sccUpside(r); ok {
				fv, up = igbWhole(sccFairValue(r)), sccSignedPct(u)
			}
			if r.HasFiling {
				grade = r.Filing.Grade
			}
			b.WriteString("<tr>" + igbTD("<b>"+igbSCCStockLink(r.Ticker)+"</b>", false) + igbTD(igbWhole(r.Price), true) +
				igbTD(sccChangeCell(r), true) + igbTD(fv, true) + igbTD(up, true) + igbTD(grade, false) + "</tr>\n")
		}
		b.WriteString("</table>\n")
	}
	b.WriteString(igbNote("Fair value is the Commission's projection: book value plus sixteen weeks of earnings (four weeks of losses), " +
		"discounted for the stock's rating."))
	writeSCCPage(w, &b, sccTapePageReload)
}

// SCCBillboardCaptions is the market's contribution to the headline ticker the billboards in
// space scroll: a handful of quotes, rotating through the board a minute at a time. Plain ASCII,
// because the billboard is drawn with an 8x13 bitmap font.
func SCCBillboardCaptions(ctx context.Context, db evedb.DBTX, n int) []string {
	rows := sccTapeBoard(ctx, db)
	if len(rows) == 0 || n <= 0 {
		return nil
	}
	start := int(time.Now().Unix()/60) % len(rows)
	var out []string
	for k := 0; k < min(n, len(rows)); k++ {
		r := rows[(start+k)%len(rows)]
		cap := fmt.Sprintf("SCC %s %s %+.1f%%", r.Ticker, igbWhole(r.Price), r.Change*100)
		if up, ok := sccUpside(r); ok {
			cap += fmt.Sprintf(" fair %s", igbWhole(sccFairValue(r)))
			_ = up
		}
		out = append(out, cap)
	}
	return out
}
