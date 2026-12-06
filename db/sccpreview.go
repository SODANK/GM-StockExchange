package db

// The figures behind an order ticket's preview, worked out once for both front ends: the in-game
// browser's ticket (esp/igbexchange_ticket.go) and the station desk (main/sccstation.go). Each
// front end only words them. The checks mirror PlaceShareOrder's, so the pilot sees a refusal
// before confirming; PlaceShareOrder still decides.

import (
	"context"
	"fmt"
	"math"
	"strconv"
)

// SCCOrderFigures is one order ticket worked out.
type SCCOrderFigures struct {
	IsBuy    bool
	Qty      int64
	Price    float64 // the limit asked for; 0 = at best (immediate-or-cancel)
	EffPrice float64 // the price the order is placed at: Price, or the band edge on its side
	Days     int     // expiry asked for; 0 when Price is 0
	Band     SCCBand
	Value    float64 // Qty x EffPrice
	Fee      float64 // broker fee: paid now and not refunded; for an immediate order, the most it can be
	Tax      float64 // sales tax on Value, taken from a seller as the shares sell
	// FeeOnFill: an immediate order (Days 0) pays the fee only on what fills, after the fills.
	FeeOnFill bool
}

// LeavesWallet is what leaves the wallet when the order is placed: a buy's ISK set aside plus
// its fee, a sell's fee.
func (f SCCOrderFigures) LeavesWallet() float64 {
	if f.IsBuy {
		return f.Value + f.Fee
	}
	return f.Fee
}

// Proceeds is what a seller receives if every share sells at EffPrice.
func (f SCCOrderFigures) Proceeds() float64 {
	if f.IsBuy {
		return 0
	}
	return f.Value - f.Tax
}

// SCCShortfall says why an order would be refused for want of ISK or shares.
type SCCShortfall int

const (
	SCCShortNone   SCCShortfall = iota
	SCCShortWallet              // a buy: the wallet cannot cover the ISK set aside and the fee
	SCCShortShares              // a sell: not enough free shares
	SCCShortFee                 // a sell: the wallet cannot cover the fee
)

// Shortfall checks the order against the owner's wallet and free shares (shares already on sale
// do not count).
func (f SCCOrderFigures) Shortfall(wallet float64, freeShares int64) SCCShortfall {
	switch {
	case f.IsBuy && wallet < f.Value+f.Fee:
		return SCCShortWallet
	case !f.IsBuy && freeShares < f.Qty:
		return SCCShortShares
	case !f.IsBuy && wallet < f.Fee:
		return SCCShortFee
	}
	return SCCShortNone
}

// SCCWorkOutOrder validates an order ticket against today's band and works out its figures.
// price 0 is an order at best: it is placed at the band edge on its own side, immediate-or-cancel,
// so days is ignored. The error is SCCValidateOrder's, worded for the pilot.
func SCCWorkOutOrder(isBuy bool, qty int64, price float64, days int, band SCCBand, cfg SCCConfig) (SCCOrderFigures, error) {
	f := SCCOrderFigures{IsBuy: isBuy, Qty: qty, Price: price, EffPrice: price, Days: days, Band: band}
	if price == 0 {
		f.EffPrice, f.Days = band.MarketPrice(isBuy), 0
	}
	if err := SCCValidateOrder(qty, f.EffPrice, band, f.Days); err != nil {
		return f, err
	}
	f.Value = float64(qty) * f.EffPrice
	f.Fee = SCCBrokerFee(qty, f.EffPrice, cfg.BrokerFee)
	f.Tax = SCCRoundFee(f.Value * cfg.TxTax)
	f.FeeOnFill = f.Days == 0
	return f, nil
}

// SCCSweepFigures is what an order "now" would meet on the book: the opposite side, best first,
// inside today's band, leaving out the pilot's own orders (an order never trades with its owner).
type SCCSweepFigures struct {
	Wanted     int64
	Fillable   int64   // shares on offer now, at most Wanted
	Value      float64 // what those shares cost (a buy) or fetch (a sell) at their resting prices
	LimitPrice float64 // the worst level touched: the limit an immediate-or-cancel order needs
	Levels     int
}

// AvgPrice is the average price of the shares that would trade.
func (s SCCSweepFigures) AvgPrice() float64 {
	if s.Fillable == 0 {
		return 0
	}
	return s.Value / float64(s.Fillable)
}

// SCCSweepLimit narrows today's band to an order's own limit: what the order may trade at.
func SCCSweepLimit(band SCCBand, isBuy bool, price float64) SCCBand {
	if price <= 0 {
		return band
	}
	if isBuy {
		band.Hi = math.Min(band.Hi, price)
	} else {
		band.Lo = math.Max(band.Lo, price)
	}
	return band
}

// SCCSweep reads the book an order "now" would sweep. The read takes no lock: PlaceShareOrder
// decides, and the order is immediate-or-cancel at LimitPrice, so whatever has gone by then is
// refunded at once. Fillable is 0 when nobody is on the other side inside the band.
func SCCSweep(ctx context.Context, db DBTX, corpID, ownerID int64, isBuy bool, qty int64, band SCCBand) (SCCSweepFigures, error) {
	s := SCCSweepFigures{Wanted: qty}
	q := `SELECT price, qtyOpen FROM sccOrders
		WHERE corpID = ? AND isBuy = ? AND state = 0 AND qtyOpen > 0 AND expiresAt > ? AND ownerID <> ?
		  AND price >= ? AND price <= ?`
	if isBuy {
		q += ` ORDER BY price ASC, orderID ASC`
	} else {
		q += ` ORDER BY price DESC, orderID ASC`
	}
	q += ` LIMIT ` + strconv.Itoa(sccMatchBatch)
	rows, err := db.QueryContext(ctx, q, corpID, !isBuy, sccNow(), ownerID, band.Lo, band.Hi)
	if err != nil {
		return s, fmt.Errorf("SCCSweep: %w", err)
	}
	defer rows.Close()
	last := -1.0
	for s.Fillable < qty && rows.Next() {
		var price float64
		var open int64
		if err := rows.Scan(&price, &open); err != nil {
			return s, err
		}
		take := min(open, qty-s.Fillable)
		s.Fillable += take
		s.Value += float64(take) * price
		s.LimitPrice = price
		if price != last {
			s.Levels++
			last = price
		}
	}
	return s, rows.Err()
}
