package esp

// The SCC module's place in the admin panel and on Galnet: the admin page, the Exchange site,
// the front-door tile and panel, the corporation fact line and the billboard tape. Core
// declares the seams (esp.go, igbmodule.go, galnet.go); this file fills them.

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"

	evedb "gurimoon/db"
)

func init() {
	ModulePages["scc.html"] = sccAdminTmpl
	ModuleNav = append(ModuleNav, ModuleNavSection{Title: "Exchange",
		Links: []ModuleNavLink{{Label: "SCC Exchange", Path: "/scc", Page: "scc"}}})
	moduleServerRoutes = append(moduleServerRoutes, func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("/scc", s.authMiddleware(s.handleSCC))
		mux.HandleFunc("/scc/chart", s.authMiddleware(s.handleSCCChart))
	})
	moduleNewsRoutes = append(moduleNewsRoutes, sccNewsRoutes)
	moduleGalnetTiles = append(moduleGalnetTiles, func(s *NewsServer, ctx context.Context) galnetTile {
		return galnetTile{Name: "SCC Exchange", Purpose: "Shares in capsuleer corporations, regulated by the Commission",
			Path: "/scc/", Emblem: siteEmblem(siteSCC, 48), Snippet: s.galnetMarketLine(ctx)}
	})
	moduleGalnetPanels = append(moduleGalnetPanels, func(s *NewsServer, ctx context.Context) igbBandPanel {
		return s.galnetMarketPanel(ctx)
	})
	moduleScopeStrips = append(moduleScopeStrips, func(s *NewsServer, ctx context.Context) (string, string) {
		return "MARKETS", s.galnetMarketLine(ctx)
	})
	moduleCorpFacts = append(moduleCorpFacts, sccCorpFact)
	moduleBillboardCaptions = append(moduleBillboardCaptions, SCCBillboardCaptions)
}

// sccNewsRoutes serves the Exchange site, which is read-only: trading and listing are the station
// desk's. Every old /ig/scc address is an alias, because old letters carry them. The retired
// action addresses answer with the page that points at the desks (sccdesks_igb.go).
func sccNewsRoutes(s *NewsServer, mux *http.ServeMux) {
	mux.HandleFunc("/scc/", s.siteRoot("/scc/", s.handleIGBSCC))
	mux.HandleFunc("/ig/scc", s.handleIGBSCC)
	for _, p := range []struct {
		sub string
		h   http.HandlerFunc
	}{
		{"stock", s.handleIGBSCCStock}, {"chart", s.handleIGBSCCChart},
		{"tape", s.handleIGBSCCTape}, {"arrow", s.handleIGBSCCArrow}, {"macro", s.handleSCCMacro},
		{"listings", s.handleSCCListings}, {"sector", s.handleSCCSector}, {"disclosures", s.handleSCCDisclosures},
		{"desks", s.handleSCCDesks},
		{"account", s.handleSCCMoved}, {"order", s.handleSCCMoved}, {"cancel", s.handleSCCMoved},
		{"listing", s.handleSCCMoved}, {"alert", s.handleSCCMoved}, {"cancelstop", s.handleSCCMoved},
	} {
		mux.HandleFunc("/scc/"+p.sub, p.h)
		mux.HandleFunc("/ig/scc/"+p.sub, p.h)
	}
}

// sccCorpFact is a listed corporation's line: its quote on the front door, a link to its
// quote and filings on its portal page.
func sccCorpFact(ctx context.Context, s *NewsServer, corpID int64, ticker string, brief bool) (string, string, bool) {
	l, ok, _ := evedb.GetSCCListing(ctx, s.db, corpID)
	if !ok || l.Status != evedb.SCCListingListed || ticker == "" {
		return "", "", false
	}
	if !brief {
		return "SCC EXCHANGE", `<a href="` + igbSCCURL("/scc/stock", "t", ticker) + `">` + igbText(ticker) +
			` &middot; quote and filings</a>`, true
	}
	chg := 0.0
	if ref := l.Reference(); ref > 0 {
		chg = l.Price()/ref - 1
	}
	return "SCC", igbSCCStockLink(ticker) + " " + igbWhole(l.Price()) + " " + igbSign(chg), true
}

// The SCC's palette is the Exchange's own, defined beside it (igbexchange.go).
var siteSCC = igbSite{
	Key: "scc", Name: "SCC EXCHANGE", Tagline: "Secure Commerce Commission &middot; Exchange", Home: "/scc/",
	EmblemCorpID: 1000132,
	Pal: igbPalette{
		Page: sccPageBG, Panel: sccPanelBG, RowA: sccPanelBG, RowB: sccPanelAlt,
		Text: sccText, Link: sccLink, Accent: sccAccent, Dim: sccMuted,
		Header: sccBandBG, Up: sccUp, Down: sccDown, Title: sccFigure,
	},
	Nav: []igbNavItem{
		{"floor", "Floor", "/scc/"},
		{"listings", "Listings", "/scc/listings"},
		{"sectors", "Sectors", "/scc/sector"},
		{"macro", "Indicators", "/scc/macro"},
		{"disclosures", "Disclosures", "/scc/disclosures"},
		{"tape", "Live Tape", "/scc/tape"},
		{"desks", "Find a Desk", "/scc/desks"},
	},
}

// galnetMarketLine is the SCC composite and its move, linked to the floor.
func (s *NewsServer) galnetMarketLine(ctx context.Context) string {
	if !evedb.SCCEnabledCached(ctx, s.db) {
		return "The exchange is closed by the Commission."
	}
	sum := evedb.SCCSummaryCached(ctx, s.db)
	if sum.Composite <= 0 {
		return `No corporation is listed yet. <a href="` + newsHost + `/scc/">The floor</a>`
	}
	chg := 0.0
	if sum.CompositePrev > 0 {
		chg = sum.Composite/sum.CompositePrev - 1
	}
	return `<a href="` + newsHost + `/scc/">SCC Composite</a> <b>` + fmt.Sprintf("%.1f", sum.Composite) + `</b> ` +
		igbSign(chg) + " &middot; " + strconv.Itoa(sum.Listed) + " listed"
}

func (s *NewsServer) galnetMarketPanel(ctx context.Context) igbBandPanel {
	pn := igbBandPanel{Title: galnetTitle("SCC Exchange", "/scc/"), Note: "today's biggest moves",
		Align: []string{"", "right", "right"}, Empty: "No listing has traded."}
	if !evedb.SCCEnabledCached(ctx, s.db) {
		pn.Empty = "The exchange is closed by the Commission."
		return pn
	}
	rows := append([]evedb.SCCBoardRow(nil), sccTapeBoard(ctx, s.db)...)
	sort.SliceStable(rows, func(i, j int) bool { return math.Abs(rows[i].Change) > math.Abs(rows[j].Change) })
	if len(rows) > galnetPanelRows {
		rows = rows[:galnetPanelRows]
	}
	for _, r := range rows {
		pn.Rows = append(pn.Rows, []string{
			"<font size=3><b>" + igbSCCStockLink(r.Ticker) + "</b></font><br><font size=2 color=" + siteGalnet.Pal.Dim + ">" +
				igbText(igbTrim(r.Name, 28)) + "</font>",
			"<font size=3>" + igbWhole(r.Price) + "</font>",
			"<font size=3>" + igbSign(r.Change) + "</font>",
		})
	}
	return pn
}
