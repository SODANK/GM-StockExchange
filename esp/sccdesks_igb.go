package esp

// The Exchange site is read-only: trading and listing happen at a station's Stock Exchange desk.
// This file is the desk finder, which lists the nearest desks by stargate jumps from a system the
// pilot names, and the page that the retired action addresses (order ticket, brokerage, listing,
// alerts) now show.

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	evedb "gurimoon/db"
)

// sccDesksShown is how many desks the finder lists.
const sccDesksShown = 10

// handleSCCDesks is the desk finder. The system defaults to the one the pilot is in.
func (s *NewsServer) handleSCCDesks(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if s.sccClosed(w, ctx) {
		return
	}
	who := igbIdentity(r)
	name := strings.TrimSpace(r.URL.Query().Get("system"))
	if name == "" {
		name = who.SolarSystem
	}
	var b strings.Builder
	s.writeSCCHeader(ctx, &b, "desks")
	b.WriteString(igbH("Find a Stock Exchange desk"))
	b.WriteString("<font size=3>Shares are bought, sold and listed at a station's Stock Exchange desk. " +
		"Name a solar system to see the nearest desks by stargate jumps.</font><br><br>\n")
	b.WriteString(`<form action="` + newsHost + `/scc/desks" method="get"><font size=3>Solar system: </font>` +
		`<input type="text" name="system" value="` + htmlAttrEscape(name) + `" size="20"> <input type="submit" value="Find desks"></form>` + "\n")
	if name == "" {
		writeSCCPage(w, &b, 0)
		return
	}
	sys, ok, similar, err := evedb.SCCSystemByName(ctx, s.db, name)
	if err != nil {
		log.Printf("igb: SCCSystemByName: %v", err)
		b.WriteString(igbMsg("The Commission's map is not available just now.", true))
		writeSCCPage(w, &b, 0)
		return
	}
	if !ok {
		if len(similar) == 0 {
			b.WriteString("<font size=4>No solar system is called &quot;" + igbText(name) + "&quot;.</font><br>")
		} else {
			b.WriteString("<font size=4>No solar system is called &quot;" + igbText(name) + "&quot;. Did you mean:</font><br><font size=3>")
			for i, m := range similar {
				if i > 0 {
					b.WriteString(" &middot; ")
				}
				b.WriteString(`<a href="` + igbSCCURL("/scc/desks", "system", m.Name) + `">` + igbText(m.Name) + `</a>`)
			}
			b.WriteString("</font><br>")
		}
		writeSCCPage(w, &b, 0)
		return
	}
	// A desk whose owners turn this pilot away is no use to them.
	keep := func(stationID int64) bool {
		if who.ID == 0 {
			return true
		}
		why, err := evedb.SCCDeskRefusal(ctx, s.db, who.ID, stationID)
		return err == nil && why == ""
	}
	hits, err := evedb.NearestSCCDesks(ctx, s.db, sys.SystemID, sccDesksShown, keep)
	if err != nil {
		log.Printf("igb: NearestSCCDesks: %v", err)
		b.WriteString(igbMsg("The Commission's map is not available just now.", true))
		writeSCCPage(w, &b, 0)
		return
	}
	b.WriteString("<br><font size=4>Nearest desks to <b>" + igbText(sys.Name) + "</b> (" + sccSecText(sys.Security) + ")</font><br>\n")
	if len(hits) == 0 {
		b.WriteString("<font size=4>No desk can be reached by stargate from there.</font><br>")
		writeSCCPage(w, &b, 0)
		return
	}
	b.WriteString("<table width=100% cellpadding=2>\n<tr>" + igbTD(sccLabel("Station"), false) + igbTD(sccLabel("System"), false) +
		igbTD(sccLabel("Security"), true) + igbTD(sccLabel("Jumps"), true) + "</tr>\n")
	for _, h := range hits {
		jumps := fmt.Sprintf("%d", h.Jumps)
		if h.Jumps == 0 {
			jumps = "here"
		}
		b.WriteString("<tr>" + igbTD(igbText(h.StationName), false) + igbTD(igbText(h.Name), false) +
			igbTD(sccSecText(h.Security), true) + igbTD(jumps, true) + "</tr>\n")
	}
	b.WriteString("</table>\n")
	b.WriteString(igbNote("Jumps are the shortest stargate route, whatever the security on the way. Desks whose owners do not serve you are left out."))
	writeSCCPage(w, &b, 0)
}

// sccSecText is a system's security status, one decimal, coloured high, low or null.
func sccSecText(sec float64) string {
	c := sccUp
	switch {
	case sec < 0.05:
		c = sccDown
	case sec < 0.45:
		c = sccAccent
	}
	return "<font color=" + c + ">" + fmt.Sprintf("%.1f", sec) + "</font>"
}

// handleSCCMoved answers the addresses of the retired browser actions: the order ticket, order
// and stop cancels, My Brokerage, price alerts and the listing application.
func (s *NewsServer) handleSCCMoved(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	s.writeSCCMovedPage(ctx, w)
}

func (s *NewsServer) writeSCCMovedPage(ctx context.Context, w http.ResponseWriter) {
	var b strings.Builder
	s.writeSCCHeader(ctx, &b, "")
	b.WriteString(igbH("Trading has moved to the station desks"))
	b.WriteString("<font size=4>Shares are bought and sold, and corporations listed, at a station's " +
		"<b>Stock Exchange</b> desk. Dock at a station that offers the service and open it from the station's services.</font><br><br>\n")
	b.WriteString(`<font size=4><a href="` + igbSCCURL("/scc/desks") + `">Find the nearest Stock Exchange desk</a></font><br>` + "\n")
	b.WriteString("<br><font size=3>These pages remain the market's public record: prices, listings, " +
		"disclosures, indicators and the live tape.</font><br>\n")
	writeSCCPage(w, &b, 0)
}
