package db

// The SCC Exchange, pure half: order matching, the price band, fees and the rating scorecard,
// all arithmetic with no database. sccexchange.go persists what these decide, and the rolebots
// investors and simulation harness call them directly so a bot's book fills as the exchange's
// does. Prices are whole ISK per share (a one-ISK tick).
// See docs/SCC_EXCHANGE.md#how-a-trade-works.

import (
	"errors"
	"math"
	"sort"
)

// SCCCorpID is the Secure Commerce Commission (NPC corporation): the counterparty every exchange
// fee names and, as a share holder, the Central Depository for shares behind open sell orders.
const SCCCorpID = DepositoryHolderID

// Defaults for the server_settings the exchange reads (sccexchange.go).
const (
	SCCBandPctDefault     = 0.30   // an order more than ±30% off the reference is refused
	SCCBrokerFeeDefault   = 0.005  // 0.5% of order value, at placement
	SCCTxTaxDefault       = 0.0075 // 0.75% of the seller's proceeds, per fill
	SCCMinPrice           = 1.0    // one ISK: the tick and the floor
	SCCMaxPrice           = 1e12   // a sanity bound, not an economic one
	SCCMaxQty             = 1e9
	sccFeeRound           = 100.0 // fees are kept to the cent
	sccBookMatchBatchSize = 32
	sccStabilityWeeks     = 8.0
	// SCCTreasuryPremiumMax caps what a listed treasury asks over the market.
	SCCTreasuryPremiumMax = 0.10
)

// SCCOrderExpiryDays is the menu the order ticket offers.
var SCCOrderExpiryDays = []int{1, 3, 7, 30}

// SCCOrder is one order on a book, as plain values. PlacedSeq breaks ties at one price: lower is
// older and fills first.
type SCCOrder struct {
	OrderID   int64
	CorpID    int64
	OwnerID   int64
	IsBuy     bool
	Price     float64 // limit, whole ISK per share
	Qty       int64   // still open
	PlacedSeq int64
}

// SCCFill is one match between an incoming order and a resting one.
type SCCFill struct {
	RestingOrderID int64
	BuyerID        int64
	SellerID       int64
	Qty            int64
	Price          float64 // the resting order's price
	Gross          float64 // Qty × Price: what leaves the buyer's escrow for the seller
	Tax            float64 // transaction tax, out of the seller's proceeds
	Improvement    float64 // refunded to an INCOMING buyer: (limit − Price) × Qty
	RestingLeft    int64   // the resting order's open quantity after this fill
}

// Net is what the seller is paid for the fill.
func (f SCCFill) Net() float64 { return f.Gross - f.Tax }

// SCCMatchResult is what one incoming order did to a book.
type SCCMatchResult struct {
	Fills []SCCFill
	Left  int64 // incoming quantity still open after matching
	// Skipped are resting orders passed over because they belong to the
	// incoming order's own owner (no wash trades). They stay on the book.
	Skipped int
}

// FilledQty is the total quantity matched.
func (r SCCMatchResult) FilledQty() int64 {
	var n int64
	for _, f := range r.Fills {
		n += f.Qty
	}
	return n
}

// SCCCrosses reports whether an incoming order at price would trade against a
// resting opposite order at restPrice.
func SCCCrosses(incomingIsBuy bool, price, restPrice float64) bool {
	if incomingIsBuy {
		return restPrice <= price
	}
	return restPrice >= price
}

// SCCSortBook orders resting orders best-first for an incoming order on the other side: asks
// cheapest first, bids dearest first, oldest first at a price. It mirrors the ORDER BY the
// database reads the book with.
func SCCSortBook(resting []SCCOrder) {
	sort.SliceStable(resting, func(i, j int) bool {
		a, b := resting[i], resting[j]
		if a.Price != b.Price {
			if a.IsBuy {
				return a.Price > b.Price
			}
			return a.Price < b.Price
		}
		return a.PlacedSeq < b.PlacedSeq
	})
}

// SCCMatch fills incoming against resting, which must all be on the opposite side. resting is
// sorted here and not modified; each fill reports what it left on its resting order. A resting
// order of the same owner is passed over and stays on the book (no wash trades).
func SCCMatch(incoming SCCOrder, resting []SCCOrder, taxRate float64) SCCMatchResult {
	res := SCCMatchResult{Left: incoming.Qty}
	if incoming.Qty <= 0 || len(resting) == 0 {
		return res
	}
	book := append([]SCCOrder(nil), resting...)
	SCCSortBook(book)
	for _, r := range book {
		if res.Left == 0 {
			break
		}
		if r.IsBuy == incoming.IsBuy || r.Qty <= 0 {
			continue
		}
		if !SCCCrosses(incoming.IsBuy, incoming.Price, r.Price) {
			break // sorted: nothing further can cross
		}
		if r.OwnerID == incoming.OwnerID {
			res.Skipped++
			continue
		}
		q := min(res.Left, r.Qty)
		f := SCCFill{
			RestingOrderID: r.OrderID,
			Qty:            q,
			Price:          r.Price,
			Gross:          float64(q) * r.Price,
			RestingLeft:    r.Qty - q,
		}
		f.Tax = SCCRoundFee(f.Gross * taxRate)
		if incoming.IsBuy {
			f.BuyerID, f.SellerID = incoming.OwnerID, r.OwnerID
			f.Improvement = float64(q) * (incoming.Price - r.Price)
		} else {
			f.BuyerID, f.SellerID = r.OwnerID, incoming.OwnerID
		}
		res.Fills = append(res.Fills, f)
		res.Left -= q
	}
	return res
}

// SCCRoundFee keeps a fee to the cent, never negative.
func SCCRoundFee(x float64) float64 {
	if x <= 0 {
		return 0
	}
	return math.Round(x*sccFeeRound) / sccFeeRound
}

// SCCBrokerFee is what placing an order costs, on its full value.
func SCCBrokerFee(qty int64, price, rate float64) float64 {
	return SCCRoundFee(float64(qty) * price * rate)
}

// SCCBand is the price protection band around a reference price. A zero reference (no trade and
// no IPO price) is no band.
type SCCBand struct {
	Ref, Lo, Hi float64
}

// SCCPriceBand returns the band pct either side of ref, widened to whole ISK
// so the band never excludes the reference's own neighbours on a cheap stock.
func SCCPriceBand(ref, pct float64) SCCBand {
	if ref <= 0 || pct <= 0 {
		return SCCBand{Ref: ref, Lo: SCCMinPrice, Hi: SCCMaxPrice}
	}
	lo := math.Max(SCCMinPrice, math.Floor(ref*(1-pct)))
	hi := math.Min(SCCMaxPrice, math.Ceil(ref*(1+pct)))
	return SCCBand{Ref: ref, Lo: lo, Hi: hi}
}

// Contains reports whether price may be placed.
func (b SCCBand) Contains(price float64) bool { return price >= b.Lo && price <= b.Hi }

// MarketPrice is the limit a market order is placed at: the band edge on its own side,
// immediate-or-cancel.
func (b SCCBand) MarketPrice(isBuy bool) float64 {
	if isBuy {
		return b.Hi
	}
	return b.Lo
}

// Order validation errors, each worded for the pilot who placed the order.
var (
	ErrSCCBadQty     = errors.New("the quantity must be a whole number of shares above zero")
	ErrSCCBadPrice   = errors.New("the price must be a whole number of ISK, at least 1")
	ErrSCCOutOfBand  = errors.New("the price is outside today's trading limits")
	ErrSCCBadExpiry  = errors.New("orders run for 1, 3, 7 or 30 days")
	ErrSCCNotListed  = errors.New("that corporation is not listed on the SCC exchange")
	ErrSCCSelfIssuer = errors.New("a corporation trades its own stock through its treasury orders")
	// ErrSCCTooManyOrders refuses an order that would wait while its owner already has
	// scc.maxOrdersPerOwner orders waiting.
	ErrSCCTooManyOrders = errors.New("you already have as many orders waiting as the exchange allows: cancel one first")
)

// SCCMaxOrdersPerOwnerDefault is scc.maxOrdersPerOwner's default. It is far above what a pilot
// or a bot investor keeps waiting; it stops one owner from filling the book without end as the
// exchange grows. Market makers and treasuries are not counted against it.
const SCCMaxOrdersPerOwnerDefault = 200

// SCCValidateOrder checks an order ticket before anything is escrowed.
func SCCValidateOrder(qty int64, price float64, band SCCBand, expiryDays int) error {
	if qty <= 0 || qty > SCCMaxQty {
		return ErrSCCBadQty
	}
	if price < SCCMinPrice || price > SCCMaxPrice || price != math.Trunc(price) {
		return ErrSCCBadPrice
	}
	if !band.Contains(price) {
		return ErrSCCOutOfBand
	}
	if expiryDays != 0 { // 0 = immediate-or-cancel
		ok := false
		for _, d := range SCCOrderExpiryDays {
			if d == expiryDays {
				ok = true
			}
		}
		if !ok {
			return ErrSCCBadExpiry
		}
	}
	return nil
}

// ─── the SCC rating ─────────────────────────────────────────────────────────

// SCCRatingInput is everything the scorecard reads, as plain values, so the hourly filing and
// the simulation harness score a corporation the same way.
type SCCRatingInput struct {
	NAV            float64
	Wallet         float64
	Obligations    float64   // unpaid bills plus anything else already promised
	WeeklyEarnings []float64 // most recent last; the 8-week stability window
	AgeDays        float64
	Members        int
	ActiveWars     int
	ISKKilled      float64 // 28d
	ISKLost        float64 // 28d
	// InsiderNetSellFrac is what the CEO and directors sold net over 28 days,
	// as a fraction of what they held at its start (0 = none or buyers).
	InsiderNetSellFrac float64
	CEOChanges         int // in 28 days
}

// SCCRating is a scored corporation.
type SCCRating struct {
	Score                   float64 // 0..100
	Grade                   string
	Risk                    float64 // the discount an investor applies to value
	Solvency, Profit        float64
	Stability, Seniority    float64
	Scale, Exposure, Govern float64
}

// sccGrades are the grade floors and their risk discounts, best first.
var sccGrades = []struct {
	Floor float64
	Grade string
	Risk  float64
}{
	{85, "AAA", 0},
	{75, "AA", 0.02},
	{65, "A", 0.05},
	{55, "BBB", 0.08},
	{45, "BB", 0.12},
	{35, "B", 0.18},
	{25, "CCC", 0.28},
	{math.Inf(-1), "D", 0.45},
}

// SCCGrade turns a 0..100 score into a grade and its risk discount.
func SCCGrade(score float64) (string, float64) {
	for _, g := range sccGrades {
		if score >= g.Floor {
			return g.Grade, g.Risk
		}
	}
	return "D", 0.45
}

// SCCRiskForGrade is the risk discount of a stored grade; an unknown grade is
// read as D, the cautious end.
func SCCRiskForGrade(grade string) float64 {
	for _, g := range sccGrades {
		if g.Grade == grade {
			return g.Risk
		}
	}
	return 0.45
}

// SCCWeeklyROE annualises weekly earnings against NAV.
func SCCWeeklyROE(nav, weeklyEarnings float64) float64 {
	if nav <= 0 {
		return 0
	}
	return weeklyEarnings * 52 / nav
}

// SCCScore runs the scorecard (pure). Weights out of 100:
//
//	Solvency      25  NAV > 0 (15), wallet covers obligations (10, pro rata)
//	Profitability 20  ROE, banded: >0 5, 20% 10, 50% 15, 100% 20
//	Stability     20  1 - (stdev / mean) of weekly earnings, scaled by window history
//	Seniority     10  age, log-scaled, full at 180 days
//	Scale         10  NAV and members, log-scaled
//	Exposure      10  minus wars, minus a losses-over-kills skew
//	Governance     5  minus insider net selling and CEO churn
func SCCScore(in SCCRatingInput) SCCRating {
	var r SCCRating
	if in.NAV > 0 {
		r.Solvency = 15
	}
	switch {
	case in.Obligations <= 0:
		if in.Wallet >= 0 {
			r.Solvency += 10
		}
	case in.Wallet > 0:
		r.Solvency += 10 * clamp01(in.Wallet/in.Obligations)
	}

	var latest float64
	if n := len(in.WeeklyEarnings); n > 0 {
		var sum float64
		for _, e := range in.WeeklyEarnings {
			sum += e
		}
		latest = sum / float64(n)
	}
	roe := SCCWeeklyROE(in.NAV, latest)
	switch {
	case roe >= 1.0:
		r.Profit = 20
	case roe >= 0.5:
		r.Profit = 15
	case roe >= 0.2:
		r.Profit = 10
	case roe > 0:
		r.Profit = 5
	}

	r.Stability = 20 * sccStability(in.WeeklyEarnings)

	r.Seniority = 10 * clamp01(math.Log1p(math.Max(0, in.AgeDays))/math.Log1p(180))

	// Scale: 1M ISK of NAV scores nothing and 100B everything; 1 pilot nothing and 200 everything.
	// Half each.
	if in.NAV > 1e6 {
		r.Scale += 5 * clamp01(math.Log10(in.NAV/1e6)/5)
	}
	if in.Members > 0 {
		r.Scale += 5 * clamp01(math.Log1p(float64(in.Members))/math.Log1p(200))
	}

	r.Exposure = 10 - 3*float64(in.ActiveWars)
	if tot := in.ISKKilled + in.ISKLost; in.ISKLost > in.ISKKilled && tot > 0 {
		r.Exposure -= 4 * (in.ISKLost - in.ISKKilled) / tot
	}
	r.Exposure = math.Max(0, r.Exposure)

	r.Govern = math.Max(0, 5-5*clamp01(in.InsiderNetSellFrac)-1.5*float64(in.CEOChanges))

	r.Score = r.Solvency + r.Profit + r.Stability + r.Seniority + r.Scale + r.Exposure + r.Govern
	r.Score = math.Max(0, math.Min(100, r.Score))
	r.Grade, r.Risk = SCCGrade(r.Score)
	return r
}

// sccStability is 1 - coefficient of variation, 0..1, scaled by how much of the 8-week window
// has history. A corporation losing money on average scores 0; a single week of history gets
// half that week's credit.
func sccStability(weeks []float64) float64 {
	if len(weeks) == 0 {
		return 0
	}
	var sum float64
	for _, w := range weeks {
		sum += w
	}
	mean := sum / float64(len(weeks))
	if mean <= 0 {
		return 0
	}
	history := clamp01(float64(len(weeks)) / sccStabilityWeeks)
	if len(weeks) == 1 {
		return 0.5 * history
	}
	var ss float64
	for _, w := range weeks {
		ss += (w - mean) * (w - mean)
	}
	sd := math.Sqrt(ss / float64(len(weeks)))
	return clamp01(1-sd/mean) * history
}

func clamp01(x float64) float64 {
	if x < 0 || math.IsNaN(x) {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

// ─── listing prices ─────────────────────────────────────────────────────────

// SCCLossHorizonWeeks caps how many weeks a valuation projects losses; profits use the
// investor's whole horizon. See docs/SCC_EXCHANGE.md#valuation-and-treasury-pricing.
const SCCLossHorizonWeeks = 4.0

// SCCFairValue is what a share is worth to an investor: book value plus projected earnings,
// discounted by the rating's risk, never negative. The tape's fair value uses a 16 week horizon.
func SCCFairValue(bookPS, epsWeek, horizonWeeks, risk float64) float64 {
	h := horizonWeeks
	if epsWeek < 0 {
		h = math.Min(h, SCCLossHorizonWeeks)
	}
	return math.Max(0, (bookPS+epsWeek*h)*(1-risk))
}

// SCCIPOPrice is a new listing's first treasury offering: book value plus half of the goodwill
// the corporation's valuation puts over it, never below book or one ISK.
func SCCIPOPrice(book, fair float64) float64 {
	p := book + 0.5*math.Max(0, fair-book)
	return math.Max(SCCMinPrice, math.Ceil(p))
}

// SCCTreasuryCeiling is where a listed corporation offers new stock once it has a market: the
// 7-day VWAP plus the CEO's premium (capped at SCCTreasuryPremiumMax), never below book x 1.05.
// A stock that has not traded falls back to the IPO price.
// See docs/SCC_EXCHANGE.md#valuation-and-treasury-pricing.
func SCCTreasuryCeiling(book, vwap7, premium, ipo float64) float64 {
	floor := book * 1.05
	anchor := ipo
	if vwap7 > 0 {
		anchor = vwap7 * (1 + math.Max(0, math.Min(SCCTreasuryPremiumMax, premium)))
	}
	return math.Max(SCCMinPrice, math.Ceil(math.Max(floor, anchor)))
}
