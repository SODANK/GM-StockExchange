package esp

// SCC Exchange in the in-game browser: material events, halts and the economic indicators
// (db/sccevents.go, db/sccmacro.go). The stock page carries the halt banner, the material events
// panel and the resting-stop line. The browser no longer arms stops or sets alerts.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	evedb "gurimoon/db"
)

// sccHaltBanner is the HALTED strip a halted stock's page opens on. The time
// is at size 4: the size-2 font loses ':'.
func sccHaltBanner(l evedb.SCCListing, ticker string) string {
	now := time.Now().Unix()
	if !l.Halted(now) {
		return ""
	}
	reason := strings.TrimSpace(l.HaltReason)
	if reason == "" {
		reason = "Commission action"
	}
	return "<table width=100% bgcolor=" + sccDownBG + "><tr><td><font size=5 color=" + sccDown + "><b>TRADING HALTED</b></font> " +
		"<font size=4 color=" + sccFigure + ">" + htmlTextEscape(ticker) + " is suspended pending a Commission disclosure until <b>" +
		time.Unix(l.HaltUntil, 0).UTC().Format("15:04") + "</b> (New Eden time).</font><br><font size=3 color=" + sccText + ">" +
		igbText(reason) + ". Open orders may still be withdrawn; new orders and stops wait for the reopening.</font></td></tr></table><br>\n"
}

// sccHaltTag replaces a change figure on the board and the tape.
func sccHaltTag() string {
	return "<font color=" + sccDown + "><b>HALT</b></font>"
}

// sccSeverityBar draws an event's materiality: green for good news, red for
// bad, one bar per tenth.
func sccSeverityBar(sev float64) string {
	c := sccUp
	if sev < 0 {
		c = sccDown
	}
	return "<font size=2>" + igbBar(math.Abs(sev), 10, c) + "</font>"
}

// writeSCCEvents is a stock's material events panel (corpID 0: every listing).
func (s *NewsServer) writeSCCEvents(ctx context.Context, b *strings.Builder, corpID int64, n int) {
	evs, err := evedb.RecentSCCEvents(ctx, s.db, corpID, time.Now().Unix()-30*86400, n)
	if err != nil || len(evs) == 0 {
		return
	}
	b.WriteString("<br><table width=100% bgcolor=" + sccPanelBG + "><tr><td colspan=4><font size=4><b><font color=" + sccAccent +
		">Material events</font></b></font> " + sccLabel("the Commission's assessment of how much each matters") + "</td></tr>\n")
	b.WriteString(igbTH("Filed", "Event", "Weight", "Disclosure"))
	for i, e := range evs {
		row := "<tr>"
		if i%2 == 1 {
			row = "<tr bgcolor=" + sccPanelAlt + ">"
		}
		text := htmlTextEscape(e.Text)
		if e.HaltUntil > 0 {
			text += " <font size=3 color=" + sccDown + ">(halted to " + time.Unix(e.HaltUntil, 0).UTC().Format("15:04") + ")</font>"
		}
		b.WriteString(row + "<td><font size=3 color=" + sccMuted + ">" + time.Unix(e.At, 0).UTC().Format("01-02 15:04") +
			"</font></td><td><font size=3>" + htmlTextEscape(evedb.SCCEventKindLabel(e.Kind)) + "</font></td><td>" +
			sccSeverityBar(e.Severity) + "</td><td><font size=3>" + text + "</font></td></tr>\n")
	}
	b.WriteString("</table>\n")
}

// sccChangeCell is a board row's change figure, or HALT while it is halted.
func sccChangeCell(r evedb.SCCBoardRow) string {
	if r.Halted(time.Now().Unix()) {
		return sccHaltTag()
	}
	return igbSign(r.Change)
}

// ── economic indicators ─────────────────────────────────────────────────────

// sccClimateCell is a climate as the pages print it: the word in the
// direction's colour, the figure beside it.
func sccClimateCell(c float64, size int) string {
	col := sccMuted
	switch {
	case c >= 0.15:
		col = sccUp
	case c <= -0.15:
		col = sccDown
	}
	return "<font size=" + strconv.Itoa(size) + " color=" + col + "><b>" + evedb.SCCClimateWord(c) + "</b></font> <font size=3 color=" +
		sccMuted + ">" + fmt.Sprintf("%+.2f", c) + "</font>"
}

// handleSCCMacro is the Economic Indicators page: each sector's climate, what
// it is read from, and its last three months.
func (s *NewsServer) handleSCCMacro(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	var b strings.Builder
	s.writeSCCHeader(ctx, &b, "macro")
	b.WriteString(igbH("Economic Indicators"))
	b.WriteString(igbNote("The Commission reads each sector's climate from the economy itself: the last seven days of " +
		"activity against the four weeks before them. Investors price a sector's outlook into every stock that files under it. " +
		"Revised once a day."))
	rows, _ := evedb.SCCClimateLatest(ctx, s.db)
	if len(rows) == 0 {
		b.WriteString("<font size=4 color=" + sccMuted + ">The Commission has not yet gathered enough history to publish indicators.</font><br>")
		writeSCCPage(w, &b, 0)
		return
	}
	b.WriteString("<table width=100% bgcolor=" + sccPanelBG + ">\n")
	for i, row := range rows {
		bg := sccPanelBG
		if i%2 == 1 {
			bg = sccPanelAlt
		}
		c := sccDown
		if row.Climate >= 0 {
			c = sccUp
		}
		b.WriteString("<tr><td valign=top bgcolor=" + bg + " width=120><font size=4><b><a href=\"" + sccSectorURL(row.Sector) + "\">" +
			row.Sector + "</a></b></font></td><td valign=top bgcolor=" + bg + " width=200>" + sccClimateCell(row.Climate, 4) +
			"<br><font size=2>" + igbBar(math.Abs(row.Climate), 10, c) + "</font></td><td valign=top bgcolor=" + bg +
			"><font size=3>" + htmlTextEscape(row.Inputs) + "</font></td><td valign=top bgcolor=" + bg + " width=266><img src=\"" +
			sccChartURL("climate", row.Sector, "r", "3m", "w", "260", "h", "60") + "\" width=260 height=60></td></tr>\n")
	}
	b.WriteString("</table>\n")
	b.WriteString(igbNote("Each input reads 7-day average / 28-day average. The chart's dashed line is a steady economy; above it the sector is expanding."))
	writeSCCPage(w, &b, 0)
}
