package esp

// SCC Exchange charts, drawn with the standard library only. A chart is a finished PNG (the
// in-game browser cannot lay text over an image): price line, fair value, treasury corridor,
// volume bars, event markers and axis labels in the font of sccfont.go.
//
// A listing under three days old, or any "1d" request, is charted hourly from the trade record
// because one daily candle is a dot. Charts are cached per (subject, range, size) for five minutes,
// in a cache of at most sccChartCacheMax pictures: the URL picks the size, so nothing a browser
// asks for can grow it without end (sccChartStore).

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	evedb "gurimoon/db"
)

const (
	sccChartTTL      = 5 * time.Minute
	sccChartCacheMax = 512       // pictures kept; each is a few kilobytes of PNG
	sccHourlyMaxAge  = 3 * 86400 // a listing younger than this charts hourly
	sccHourlyWindow  = 48        // hours an hourly chart covers at most
	sccChartPadLeft  = 44
	sccChartPadRight = 8
	sccChartPadTop   = 8
	sccChartPadBot   = 14
)

// sccChartTheme is a palette for one host page. Price line and wash are Up above the range open
// and Down below it, the end dot follows where the chart closes (Line when flat), and each
// volume bar follows its own period's move.
type sccChartTheme struct {
	BG, Grid, Line, Area, Vol, Band, Ref, Fair, Event, Text color.RGBA
	Up, Down                                                color.RGBA
}

var (
	// sccIGBTheme is the in-game palette: neutral gunmetal with no blue, green above the open and
	// red below, a grey corridor veil, a silver fair-value dash and yellow company news.
	sccIGBTheme = sccChartTheme{
		BG: color.RGBA{26, 27, 29, 255}, Grid: color.RGBA{44, 46, 49, 255},
		Line: color.RGBA{200, 204, 209, 255}, Area: color.RGBA{40, 41, 44, 255},
		Vol: color.RGBA{86, 88, 92, 255}, Band: color.RGBA{92, 94, 98, 255},
		Ref: color.RGBA{128, 131, 136, 255}, Fair: color.RGBA{236, 238, 240, 255},
		Event: color.RGBA{242, 201, 76, 255}, Text: color.RGBA{150, 154, 160, 255},
		Up: color.RGBA{70, 195, 111, 255}, Down: color.RGBA{229, 83, 75, 255},
	}
	// sccAdminTheme is the admin panel palette (slate).
	sccAdminTheme = sccChartTheme{
		BG: color.RGBA{17, 24, 39, 255}, Grid: color.RGBA{40, 50, 66, 255},
		Line: color.RGBA{96, 165, 250, 255}, Area: color.RGBA{30, 48, 78, 255},
		Vol: color.RGBA{75, 85, 99, 255}, Band: color.RGBA{28, 40, 58, 255},
		Ref: color.RGBA{156, 163, 175, 255}, Fair: color.RGBA{229, 231, 235, 255},
		Event: color.RGBA{251, 146, 60, 255}, Text: color.RGBA{156, 163, 175, 255},
		Up: color.RGBA{74, 222, 128, 255}, Down: color.RGBA{248, 113, 113, 255},
	}
)

// sccTrend picks the line colour from where the series closes against where
// it opens; a move under a twentieth of a percent reads as flat.
func sccTrend(vals []float64, th sccChartTheme) color.RGBA {
	first, last := 0.0, 0.0
	for _, v := range vals {
		if v > 0 {
			if first == 0 {
				first = v
			}
			last = v
		}
	}
	switch {
	case first <= 0:
		return th.Line
	case last > first*1.0005:
		return th.Up
	case last < first*0.9995:
		return th.Down
	}
	return th.Line
}

// sccSeries is what a chart draws: one value per point (day or hour), and optionally volume, a
// band (floor..ceiling), a fair value line, event markers and x-axis labels. A zero in
// Lo/Hi/Fair means no value at that point.
type sccSeries struct {
	Values  []float64
	Volume  []int64
	Lo, Hi  []float64
	Fair    []float64
	Events  []int          // point indices with something to mark
	XLabels map[int]string // point index → label
}

// renderSCCChart draws the series. Pure.
func renderSCCChart(s sccSeries, w, h int, th sccChartTheme) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill(img, img.Bounds(), th.BG)
	n := len(s.Values)
	hasVol := false
	if len(s.Volume) == n {
		for _, v := range s.Volume {
			hasVol = hasVol || v > 0
		}
	}
	padL := sccChartPadLeft
	if w < 200 { // a sparkline has no axis
		padL = 4
	}
	left, right := padL, w-sccChartPadRight
	top := sccChartPadTop
	bottom := h - sccChartPadBot
	if h < 80 {
		bottom, top = h-3, 3
	}
	volH := 0
	if hasVol && h >= 80 {
		volH = (bottom - top) / 5
	}
	plotBottom := bottom - volH
	if volH > 0 {
		plotBottom -= 4
	}
	if n == 0 || right <= left || plotBottom <= top {
		return encodePNG(img)
	}

	// Value range over everything drawn.
	lo, hi := math.Inf(1), math.Inf(-1)
	widen := func(v float64) {
		if v > 0 {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	for i, v := range s.Values {
		widen(v)
		if len(s.Lo) == n {
			widen(s.Lo[i])
		}
		if len(s.Hi) == n {
			widen(s.Hi[i])
		}
		if len(s.Fair) == n {
			widen(s.Fair[i])
		}
	}
	if math.IsInf(lo, 1) {
		return encodePNG(img)
	}
	if hi <= lo {
		hi, lo = hi*1.05+1, lo*0.95
	}
	span := hi - lo
	lo, hi = math.Max(0, lo-span*0.08), hi+span*0.08

	x := func(i int) int {
		if n == 1 {
			return (left + right) / 2
		}
		return left + (right-left)*i/(n-1)
	}
	y := func(v float64) int { return top + int(float64(plotBottom-top)*(hi-v)/(hi-lo)) }

	// Grid and the price axis.
	step := sccNiceStep((hi - lo) / 4)
	for v := math.Ceil(lo/step) * step; v <= hi; v += step {
		yy := y(v)
		hline(img, left, right, yy, th.Grid)
		if padL > 10 {
			lab := sccAxisLabel(v, step)
			sccDrawText(img, left-4-sccTextWidth(lab), yy-3, lab, th.Text)
		}
	}

	interp := func(series []float64, xx int) (float64, bool) {
		for i := 0; i < n-1; i++ {
			if xx >= x(i) && xx <= x(i+1) {
				a, b := series[i], series[i+1]
				if a <= 0 || b <= 0 {
					return 0, false
				}
				t := 0.0
				if x(i+1) > x(i) {
					t = float64(xx-x(i)) / float64(x(i+1)-x(i))
				}
				return a + (b-a)*t, true
			}
		}
		return 0, false
	}

	trend := sccTrend(s.Values, th)
	// The baseline is where the range opened. The wash between price and baseline is green above
	// it and red below, deepest at the line.
	base := 0.0
	for _, v := range s.Values {
		if v > 0 {
			base = v
			break
		}
	}
	yb := y(base)
	side := func(yy int) color.RGBA {
		switch {
		case yy < yb:
			return th.Up
		case yy > yb:
			return th.Down
		}
		return trend
	}
	if n > 1 {
		for xx := left; xx <= right; xx++ {
			v, ok := interp(s.Values, xx)
			if !ok {
				continue
			}
			yv := y(v)
			lo, hi := min(yv, yb), max(yv, yb)
			for yy := lo; yy <= hi; yy++ {
				d := float64(abs(yy-yv)) / float64(max(1, hi-lo))
				img.SetRGBA(xx, yy, blend(side(yv), th.BG, 0.50+0.38*d))
			}
		}
	}
	// The corridor is a veil over the wash, not a fill, so the colour under it shows.
	if len(s.Lo) == n && len(s.Hi) == n && n > 1 {
		for xx := left; xx <= right; xx++ {
			l, ok1 := interp(s.Lo, xx)
			u, ok2 := interp(s.Hi, xx)
			if ok1 && ok2 {
				y0, y1 := y(u), y(l)
				for yy := max(y0, top); yy <= min(y1, plotBottom); yy++ {
					img.SetRGBA(xx, yy, blend(img.RGBAAt(xx, yy), th.Band, 0.30))
				}
				img.SetRGBA(xx, y0, blend(th.Band, th.BG, 0.2))
				img.SetRGBA(xx, y1, blend(th.Band, th.BG, 0.2))
			}
		}
	}
	// Event markers run the full height, volume strip included.
	for _, e := range s.Events {
		if e >= 0 && e < n {
			for yy := top; yy <= bottom; yy++ {
				img.SetRGBA(x(e), yy, th.Event)
				img.SetRGBA(x(e)+1, yy, th.Event)
			}
		}
	}
	// Fair value, dashed.
	if len(s.Fair) == n && n > 1 {
		for xx := left; xx <= right; xx++ {
			if (xx/4)%2 == 0 {
				if v, ok := interp(s.Fair, xx); ok {
					img.SetRGBA(xx, y(v), th.Fair)
				}
			}
		}
	}
	// The open, dotted, so the move has something to be measured against.
	if base > 0 {
		for xx := left; xx <= right; xx += 3 {
			img.SetRGBA(xx, yb, th.Ref)
		}
	}
	// The price, 2px, green above the open and red below it.
	for i := 0; i < n-1; i++ {
		thickLineFunc(img, x(i), y(s.Values[i]), x(i+1), y(s.Values[i+1]), side)
	}
	ex, ey := x(n-1), y(s.Values[n-1])
	for dy := -3; dy <= 3; dy++ {
		for dx := -3; dx <= 3; dx++ {
			switch d := dx*dx + dy*dy; {
			case d <= 5:
				img.SetRGBA(ex+dx, ey+dy, trend)
			case d <= 10:
				img.SetRGBA(ex+dx, ey+dy, th.BG)
			}
		}
	}
	// Volume.
	if volH > 0 {
		var vmax int64 = 1
		for _, v := range s.Volume {
			vmax = max(vmax, v)
		}
		bw := min(6, max(1, (right-left)/max(n, 1)-1))
		for i, v := range s.Volume {
			bh := int(float64(volH) * float64(v) / float64(vmax))
			if bh <= 0 {
				continue
			}
			// A bar takes the colour of its own period's move.
			vc := th.Vol
			if i > 0 && s.Values[i] > 0 && s.Values[i-1] > 0 {
				switch {
				case s.Values[i] > s.Values[i-1]:
					vc = blend(th.Up, th.BG, 0.2)
				case s.Values[i] < s.Values[i-1]:
					vc = blend(th.Down, th.BG, 0.2)
				}
			}
			cx := x(i)
			for xx := cx - bw/2; xx <= cx+bw/2-boolInt(bw%2 == 0); xx++ {
				vline(img, xx, bottom-bh, bottom, vc)
			}
		}
	}
	// Time axis.
	if h >= 80 {
		lastEnd := -100
		for i := 0; i < n; i++ {
			lab, ok := s.XLabels[i]
			if !ok {
				continue
			}
			tw := sccTextWidth(lab)
			xx := min(max(x(i)-tw/2, left), right-tw)
			if xx <= lastEnd+6 {
				continue
			}
			sccDrawText(img, xx, h-sccChartPadBot+4, lab, th.Text)
			lastEnd = xx + tw
		}
	}
	return encodePNG(img)
}

// sccNiceStep rounds a raw tick step to 1/2/5 × 10^n.
func sccNiceStep(raw float64) float64 {
	if raw <= 0 {
		return 1
	}
	m := math.Pow(10, math.Floor(math.Log10(raw)))
	f := raw / m
	switch {
	case f < 1.5:
		return m
	case f < 3:
		return 2 * m
	case f < 7:
		return 5 * m
	}
	return 10 * m
}

// sccAxisLabel prints a tick value compactly: 41,500 → "41.5k".
func sccAxisLabel(v, step float64) string {
	unit, div := "", 1.0
	switch a := math.Abs(v); {
	case a >= 1e9:
		unit, div = "B", 1e9
	case a >= 1e6:
		unit, div = "M", 1e6
	case a >= 1e4:
		unit, div = "k", 1e3
	}
	dec := 0
	if s := step / div; s < 1 {
		dec = int(math.Ceil(-math.Log10(s)))
	}
	return strconv.FormatFloat(v/div, 'f', min(dec, 2), 64) + unit
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func fill(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	for yy := r.Min.Y; yy < r.Max.Y; yy++ {
		for xx := r.Min.X; xx < r.Max.X; xx++ {
			img.SetRGBA(xx, yy, c)
		}
	}
}

func hline(img *image.RGBA, x0, x1, y int, c color.RGBA) {
	for x := x0; x <= x1; x++ {
		img.SetRGBA(x, y, c)
	}
}

func vline(img *image.RGBA, x, y0, y1 int, c color.RGBA) {
	if y0 > y1 {
		y0, y1 = y1, y0
	}
	for y := y0; y <= y1; y++ {
		img.SetRGBA(x, y, c)
	}
}

func blend(a, b color.RGBA, t float64) color.RGBA {
	mix := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t) }
	return color.RGBA{mix(a.R, b.R), mix(a.G, b.G), mix(a.B, b.B), 255}
}

// thickLine is Bresenham with a 2px pen.
func thickLine(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	thickLineFunc(img, x0, y0, x1, y1, func(int) color.RGBA { return c })
}

// thickLineFunc is thickLine with the colour chosen per pixel row, so a baseline chart's line
// changes colour where it crosses the open.
func thickLineFunc(img *image.RGBA, x0, y0, x1, y1 int, col func(y int) color.RGBA) {
	dx, dy := abs(x1-x0), -abs(y1-y0)
	sx, sy := 1, 1
	if x0 > x1 {
		sx = -1
	}
	if y0 > y1 {
		sy = -1
	}
	err := dx + dy
	for {
		c := col(y0)
		img.SetRGBA(x0, y0, c)
		img.SetRGBA(x0, y0+1, c)
		img.SetRGBA(x0+1, y0, c)
		if x0 == x1 && y0 == y1 {
			return
		}
		e2 := 2 * err
		if e2 >= dy {
			err += dy
			x0 += sx
		}
		if e2 <= dx {
			err += dx
			y0 += sy
		}
	}
}

// sccPNG favours speed over the last few percent of size: charts are redrawn every five minutes.
var sccPNG = png.Encoder{CompressionLevel: png.BestSpeed}

func encodePNG(img image.Image) []byte {
	var b bytes.Buffer
	_ = sccPNG.Encode(&b, img)
	return b.Bytes()
}

// ---- data and cache ----

type sccChartEntry struct {
	png []byte
	at  time.Time
}

// sccChartStore is the chart cache: bounded, and one build per picture at a time. Every floor
// viewer asks for the same eleven charts the moment their window rolls over; the first builds
// each, the rest wait for it rather than drawing it again.
var sccChartStore = struct {
	mu       sync.Mutex
	m        map[string]sccChartEntry
	building map[string]chan struct{}
}{m: map[string]sccChartEntry{}, building: map[string]chan struct{}{}}

// sccChartGet is the cached picture for key, building it with build when it is missing or old.
// An empty series is drawn but not kept: a chart that failed to load is tried again next time.
func sccChartGet(ctx context.Context, key string, build func() (sccSeries, bool), draw func(sccSeries) []byte) []byte {
	st := &sccChartStore
	for {
		st.mu.Lock()
		if e, ok := st.m[key]; ok && time.Since(e.at) < sccChartTTL {
			st.mu.Unlock()
			return e.png
		}
		wait, busy := st.building[key]
		if !busy {
			done := make(chan struct{})
			st.building[key] = done
			st.mu.Unlock()
			s, keep := build()
			body := draw(s)
			st.mu.Lock()
			delete(st.building, key)
			close(done)
			if keep && len(s.Values) > 0 {
				sccChartKeep(key, body)
			}
			st.mu.Unlock()
			return body
		}
		st.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return draw(sccSeries{})
		}
	}
}

// sccChartKeep stores a picture, making room first: expired pictures go, then, if the cache is
// still full, the oldest quarter. Called with sccChartStore.mu held.
func sccChartKeep(key string, body []byte) {
	st := &sccChartStore
	if len(st.m) >= sccChartCacheMax {
		var oldest []time.Time
		for k, e := range st.m {
			if time.Since(e.at) >= sccChartTTL {
				delete(st.m, k)
			} else {
				oldest = append(oldest, e.at)
			}
		}
		if len(st.m) >= sccChartCacheMax {
			sort.Slice(oldest, func(i, j int) bool { return oldest[i].Before(oldest[j]) })
			cut := oldest[len(oldest)/4]
			for k, e := range st.m {
				if !e.at.After(cut) {
					delete(st.m, k)
				}
			}
		}
	}
	st.m[key] = sccChartEntry{png: body, at: time.Now()}
}

// sccChartStyle changes whenever the drawing changes; sccChartURL carries it.
const sccChartStyle = "2"

// sccChartURL is the address of an in-game chart. Its v parameter rolls with the server chart
// cache TTL and sccChartStyle, so the client refetches each chart once per window.
// See docs/galnet-igb.md#caching-and-refresh.
func sccChartURL(kv ...string) string {
	v := sccChartStyle + "." + strconv.FormatInt(time.Now().Unix()/int64(sccChartTTL/time.Second), 36)
	return igbSCCURL("/scc/chart", append(kv, "v", v)...)
}

// sccChartRanges maps the range parameter to days; "1d" is hourly.
var sccChartRanges = map[string]int{"1d": 1, "1w": 7, "1m": 30, "3m": 90, "1y": 365}

func sccChartDays(r string) int {
	if d, ok := sccChartRanges[r]; ok {
		return d
	}
	return 30
}

// sccFilingWalk hands out the filing in force on each day of a chart, oldest day first: the
// filings are read once for the whole range (evedb.SCCFilingsFrom), not once a day.
type sccFilingWalk struct {
	fs []evedb.SCCFiling
	i  int
}

// on is the latest filing on or before day; days must not go backwards.
func (w *sccFilingWalk) on(day int) *evedb.SCCFiling {
	for w.i+1 < len(w.fs) && w.fs[w.i+1].Day <= day {
		w.i++
	}
	if w.i < len(w.fs) && w.fs[w.i].Day <= day {
		return &w.fs[w.i]
	}
	return nil
}

// sccStockSeries builds a listing's chart: hourly from trades while the
// listing is young (or for a 1-day request), daily from candles otherwise.
// band adds the treasury corridor; the fair value line is always drawn.
func sccStockSeries(ctx context.Context, db evedb.DBTX, corpID int64, days int, band bool) sccSeries {
	l, ok, _ := evedb.GetSCCListing(ctx, db, corpID)
	if !ok {
		return sccSeries{}
	}
	now := time.Now().Unix()
	var s sccSeries
	var stamps []int64 // each point's unix instant, for filings and events
	if days <= 1 || (l.ListedAt > 0 && now-l.ListedAt < sccHourlyMaxAge) {
		s, stamps = sccHourlySeries(ctx, db, l, now)
	} else {
		s, stamps = sccDailySeries(ctx, db, corpID, days, now)
	}
	n := len(s.Values)
	if n == 0 {
		return s
	}
	s.Fair = make([]float64, n)
	if band {
		s.Lo, s.Hi = make([]float64, n), make([]float64, n)
	}
	filings, _ := evedb.SCCFilingsFrom(ctx, db, corpID, evedb.SCCDay(stamps[0]))
	fc := &sccFilingWalk{fs: filings}
	for i, at := range stamps {
		f := fc.on(evedb.SCCDay(at))
		if f == nil {
			continue
		}
		s.Fair[i] = math.Floor(evedb.SCCFairValue(f.BookPS, f.EPSWeek, sccFairHorizonWks, f.Risk))
		if band {
			s.Lo[i] = math.Floor(f.BookPS * 0.9)
			s.Hi[i] = evedb.SCCTreasuryCeiling(f.BookPS, 0, 0, s.Values[i])
		}
	}
	// Events: the corporation's own notices that move a price.
	if bs, err := evedb.RecentSCCBulletins(ctx, db, corpID, 40); err == nil {
		for _, b := range bs {
			switch b.Kind {
			case evedb.SCCBulletinDividend, evedb.SCCBulletinRating, evedb.SCCBulletinDelist, evedb.SCCBulletinInsider,
				evedb.SCCBulletinEvent:
			default:
				continue
			}
			if b.At < stamps[0] || b.At > stamps[n-1]+3600 {
				continue
			}
			best := 0
			for i, at := range stamps {
				if at <= b.At {
					best = i
				}
			}
			s.Events = append(s.Events, best)
		}
	}
	return s
}

// sccHourlySeries charts a young listing hour by hour from its trades,
// starting at the listing price.
func sccHourlySeries(ctx context.Context, db evedb.DBTX, l evedb.SCCListing, now int64) (sccSeries, []int64) {
	start := now - sccHourlyWindow*3600
	if l.ListedAt > start {
		start = l.ListedAt
	}
	start -= start % 3600
	price := l.Reference()
	if l.ListedAt < start {
		// The last trade before the window opens.
		var p float64
		if db.QueryRowContext(ctx, `SELECT price FROM sccTrades WHERE corpID = ? AND at < ? ORDER BY at DESC, tradeID DESC LIMIT 1`,
			l.CorpID, start).Scan(&p) == nil && p > 0 {
			price = p
		}
	}
	type bucket struct {
		close float64
		vol   int64
	}
	byHour := map[int64]*bucket{}
	if rows, err := db.QueryContext(ctx, `SELECT at, price, qty FROM sccTrades WHERE corpID = ? AND at >= ? ORDER BY tradeID`,
		l.CorpID, start); err == nil {
		for rows.Next() {
			var at, qty int64
			var p float64
			if rows.Scan(&at, &p, &qty) != nil {
				continue
			}
			hr := at - at%3600
			b := byHour[hr]
			if b == nil {
				b = &bucket{}
				byHour[hr] = b
			}
			b.close = p
			b.vol += qty
		}
		rows.Close()
	}
	var s sccSeries
	var stamps []int64
	s.XLabels = map[int]string{}
	for hr := start; hr <= now; hr += 3600 {
		if b := byHour[hr]; b != nil {
			price = b.close
			s.Volume = append(s.Volume, b.vol)
		} else {
			s.Volume = append(s.Volume, 0)
		}
		s.Values = append(s.Values, price)
		i := len(stamps)
		stamps = append(stamps, hr)
		if t := time.Unix(hr, 0).UTC(); t.Hour()%6 == 0 {
			s.XLabels[i] = fmt.Sprintf("%02dh", t.Hour())
		}
	}
	return s, stamps
}

// sccDailySeries charts a listing day by day from its candles. Days without
// a trade carry the last close forward, so the line is a calendar and a
// quiet week reads as flat rather than as missing.
func sccDailySeries(ctx context.Context, db evedb.DBTX, corpID int64, days int, now int64) (sccSeries, []int64) {
	var s sccSeries
	candles, _ := evedb.SCCCandles(ctx, db, corpID, days)
	if len(candles) == 0 {
		return s, nil
	}
	byDay := map[int]evedb.SCCCandle{}
	for _, c := range candles {
		byDay[c.Day] = c
	}
	first, last := candles[0].Day, evedb.SCCDay(now)
	prev := candles[0].Open
	var stamps []int64
	s.XLabels = map[int]string{}
	every := max(1, (last-first+1)/5)
	for d := first; d <= last; d++ {
		if c, ok := byDay[d]; ok {
			prev = c.Close
			s.Volume = append(s.Volume, c.Volume)
		} else {
			s.Volume = append(s.Volume, 0)
		}
		s.Values = append(s.Values, prev)
		i := len(stamps)
		stamps = append(stamps, int64(d)*86400+43200)
		if (d-first)%every == 0 {
			s.XLabels[i] = time.Unix(int64(d)*86400, 0).UTC().Format("01.02")
		}
	}
	return s, stamps
}

// sccIndexChartSeries charts an index. With days of history it is the stored
// daily value; while the exchange is young it is built hourly from its
// members' prices × shares outstanding and scaled so its last point is the
// index's own current value.
func sccIndexChartSeries(ctx context.Context, db evedb.DBTX, indexID, days int) sccSeries {
	pts, _ := evedb.SCCIndexSeries(ctx, db, indexID, days)
	if len(pts) >= 3 {
		var s sccSeries
		s.XLabels = map[int]string{}
		every := max(1, len(pts)/5)
		for i, p := range pts {
			s.Values = append(s.Values, p.Value)
			if i%every == 0 {
				s.XLabels[i] = time.Unix(int64(p.Day)*86400, 0).UTC().Format("01.02")
			}
		}
		return s
	}
	board := evedb.SCCBoardCached(ctx, db)
	now := time.Now().Unix()
	var total []float64
	var labels map[int]string
	for _, r := range board {
		if indexID != 0 && evedb.SCCSectorIndex(r.Sector) != indexID {
			continue
		}
		if !r.HasFiling || r.Filing.Outstanding <= 0 {
			continue
		}
		ser, stamps := sccHourlySeries(ctx, db, r.SCCListing, now)
		_ = stamps
		// Align on the newest point: series of different ages end together.
		if len(total) < len(ser.Values) {
			grown := make([]float64, len(ser.Values))
			copy(grown[len(ser.Values)-len(total):], total)
			total = grown
			labels = ser.XLabels
		}
		off := len(total) - len(ser.Values)
		for i, v := range ser.Values {
			total[off+i] += v * float64(r.Filing.Outstanding)
		}
	}
	if len(total) == 0 || total[len(total)-1] <= 0 {
		return sccSeries{}
	}
	scale := 1000.0
	if len(pts) > 0 {
		scale = pts[len(pts)-1].Value
	}
	scale /= total[len(total)-1]
	s := sccSeries{XLabels: labels}
	for _, v := range total {
		if v <= 0 {
			s.Values = append(s.Values, 0)
			continue
		}
		s.Values = append(s.Values, v*scale)
	}
	// A member listed mid-window has no history before it: the sum steps up
	// when it joins. Start the line where every member is present.
	first := 0
	for i := len(s.Values) - 1; i > 0; i-- {
		if s.Values[i-1] <= 0 || math.Abs(s.Values[i-1]-s.Values[i])/s.Values[i] > 0.5 {
			first = i
			break
		}
	}
	s.Values = s.Values[first:]
	if s.XLabels != nil {
		shifted := map[int]string{}
		for i, l := range s.XLabels {
			if i >= first {
				shifted[i-first] = l
			}
		}
		s.XLabels = shifted
	}
	return s
}

// serveSCCChart answers a chart request: ?t=TICKER (or ?corp=ID) for a
// listing, ?index=N for an index (0 composite, 1..len(SCCSectors) sectors);
// r=1d|1w|1m|3m|1y; w/h in pixels (bounded).
func serveSCCChart(w http.ResponseWriter, r *http.Request, db evedb.DBTX, th sccChartTheme, themeKey string) {
	q := r.URL.Query()
	width := clampInt(atoiDefault(q.Get("w"), 480), 120, 900)
	height := clampInt(atoiDefault(q.Get("h"), 180), 24, 500)
	days := sccChartDays(q.Get("r"))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	var key string
	var build func() sccSeries
	switch {
	case q.Get("climate") != "":
		sector := q.Get("climate")
		if evedb.SCCSectorIndex(sector) == 0 {
			http.NotFound(w, r)
			return
		}
		key = "cl" + sector
		build = func() sccSeries { return sccClimateChartSeries(ctx, db, sector, days) }
	case q.Get("index") != "":
		idx := clampInt(atoiDefault(q.Get("index"), 0), 0, len(evedb.SCCSectors))
		key = "i" + strconv.Itoa(idx)
		build = func() sccSeries { return sccIndexChartSeries(ctx, db, idx, days) }
	default:
		corpID := sccChartCorp(ctx, db, q.Get("corp"), q.Get("t"))
		if corpID == 0 {
			// Not a listing: answered without drawing or keeping anything, so a made-up
			// corporation ID costs one lookup and no memory.
			http.NotFound(w, r)
			return
		}
		band := q.Get("band") == "1"
		key = "c" + strconv.FormatInt(corpID, 10) + strconv.FormatBool(band)
		build = func() sccSeries { return sccStockSeries(ctx, db, corpID, days, band) }
	}
	key += "|" + themeKey + "|" + strconv.Itoa(days) + "|" + strconv.Itoa(width) + "x" + strconv.Itoa(height)
	body := sccChartGet(ctx, key,
		func() (sccSeries, bool) { s := build(); return s, ctx.Err() == nil },
		func(s sccSeries) []byte { return renderSCCChart(s, width, height, th) })
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=300")
	w.Write(body)
}

// sccChartCorp is the corporation a chart request names, by ?corp= or ?t=, if it has ever had a
// listing; 0 otherwise. The board memo answers for listed stocks without a query.
func sccChartCorp(ctx context.Context, db evedb.DBTX, corp, ticker string) int64 {
	id, _ := strconv.ParseInt(corp, 10, 64)
	for _, r := range evedb.SCCBoardCached(ctx, db) {
		if (id != 0 && r.CorpID == id) || (id == 0 && ticker != "" && strings.EqualFold(r.Ticker, ticker)) {
			return r.CorpID
		}
	}
	if id == 0 {
		if ticker == "" {
			return 0
		}
		var ok bool
		if id, ok = evedb.SCCListingByTicker(ctx, db, ticker); !ok {
			return 0
		}
	}
	// Delisted and pending listings still chart (the admin page draws them).
	if _, ok, _ := evedb.GetSCCListing(ctx, db, id); !ok {
		return 0
	}
	return id
}

func atoiDefault(s string, d int) int {
	if v, err := strconv.Atoi(s); err == nil {
		return v
	}
	return d
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// ── tape arrows ─────────────────────────────────────────────────────────────

// sccArrowPNG is the tape's direction marker: a solid triangle, up or down, or a short bar for a
// flat day. The cell background is painted in, because the browser's texture loader may not
// honour an alpha channel.
func sccArrowPNG(dir string, fg, bg color.RGBA) []byte {
	const w, h = 11, 10
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill(img, img.Bounds(), bg)
	switch dir {
	case "up", "down":
		for row := 0; row < 6; row++ {
			yy := 2 + row
			if dir == "down" {
				yy = 7 - row
			}
			for xx := 5 - row; xx <= 5+row; xx++ {
				img.SetRGBA(xx, yy, fg)
			}
		}
	default:
		fill(img, image.Rect(2, 4, 9, 6), fg)
	}
	return encodePNG(img)
}

// sccHex reads "#rrggbb" or "rrggbb"; anything else is black.
func sccHex(s string) color.RGBA {
	s = strings.TrimPrefix(s, "#")
	v, err := strconv.ParseUint(s, 16, 32)
	if len(s) != 6 || err != nil {
		return color.RGBA{0, 0, 0, 255}
	}
	return color.RGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255}
}

// sccArrowImg is the <img> for a direction on its own tape-cell tint, or on
// bg when one is given.
func sccArrowImg(dir string, bg ...string) string {
	d := sccDir(0)
	switch dir {
	case "up":
		d = sccDir(1)
	case "down":
		d = sccDir(-1)
	}
	back := d.bg
	if len(bg) > 0 {
		back = bg[0]
	}
	return `<img src="` + igbSCCURL("/scc/arrow", "d", d.key, "bg", strings.TrimPrefix(back, "#")) + `" width=11 height=10>`
}

func (s *NewsServer) handleIGBSCCArrow(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	d := sccDir(0)
	switch q.Get("d") {
	case "up":
		d = sccDir(1)
	case "down":
		d = sccDir(-1)
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(sccArrowPNG(d.key, sccHex(d.fg), sccHex(q.Get("bg"))))
}

// sccClimateChartSeries draws a sector's climate. The renderer wants positive
// values, so climate c is drawn as 100 + 100c, with "steady" (100) as the
// dashed reference line; the page labels it in words.
func sccClimateChartSeries(ctx context.Context, db evedb.DBTX, sector string, days int) sccSeries {
	pts, _ := evedb.SCCClimateSeries(ctx, db, sector, days)
	var s sccSeries
	s.XLabels = map[int]string{}
	every := max(1, len(pts)/5)
	for i, p := range pts {
		s.Values = append(s.Values, 100+100*p.Climate)
		s.Fair = append(s.Fair, 100)
		if i%every == 0 {
			s.XLabels[i] = time.Unix(int64(p.Day)*86400, 0).UTC().Format("01.02")
		}
	}
	return s
}
