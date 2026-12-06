package db

// The station desk's operator: the corporation that owns the station runs the Stock Exchange desk
// there, and its broker fee follows the pilot's standing toward it, the market's own curve
// (BrokerStandingFactor, the client's marketsvc.BrokersFee). The Secure Commerce Commission stays
// the regulator: it rates, values, taxes, holds the depository and halts. The in-game browser and
// the bots have no station, so they pay the flat scc.brokerFee. See docs/SCC_EXCHANGE.md, "The
// station desk".

import (
	"context"
	"database/sql"
	"math"
)

// SCCOperator is who runs the desk at one station and what that means for one pilot's fee.
type SCCOperator struct {
	StationID       int64
	CorpID          int64 // the station's owner; 0 when unknown
	Name            string
	FactionID       int64 // the NPC owner's faction; 0 for a player owner
	FactionName     string
	FactionStanding float64 // raw, toward the pilot (NPC owner)
	CorpStanding    float64 // raw toward the pilot (NPC owner), or the owner's declared standing (player owner)
	PlayerOwned     bool
	Factor          float64 // the standing multiplier on the base rate
	BaseRate        float64 // scc.brokerFee
	Rate            float64 // BaseRate x Factor, what the pilot pays at this desk
}

// sccFeeRateMax caps the desk rate, as LoadSCCConfig caps scc.brokerFee.
const sccFeeRateMax = 0.2

// SCCStandingFactor is the market's standings multiplier on a broker fee:
// 2^(-2 x (0.7 x faction + 0.3 x corp) / 10). 0 standing pays the base rate, +10 a quarter of it
// and -10 four times it.
func SCCStandingFactor(faction, corp float64) float64 {
	return math.Pow(2.0, -2.0*(0.7*faction+0.3*corp)/10.0)
}

// SCCOwnerStandingFactor is the multiplier at a player-owned station, where the owner's declared
// standing is both the faction and the corporation term.
func SCCOwnerStandingFactor(standing float64) float64 { return SCCStandingFactor(standing, standing) }

// SCCDeskRate is base x factor, rounded to a hundredth of a basis point and kept inside [0, 0.2].
func SCCDeskRate(base, factor float64) float64 {
	r := math.Round(base*factor*1e6) / 1e6
	return math.Max(0, math.Min(sccFeeRateMax, r))
}

// RateAt is the rate the pilot would pay with a different weighted standing step: how much one
// more point of standing toward the operator (and its faction) is worth.
func (o SCCOperator) RateAt(step float64) float64 {
	if o.PlayerOwned {
		return SCCDeskRate(o.BaseRate, SCCOwnerStandingFactor(math.Min(10, o.CorpStanding+step)))
	}
	if o.CorpID == 0 {
		return o.Rate
	}
	return SCCDeskRate(o.BaseRate, SCCStandingFactor(math.Min(10, o.FactionStanding+step), math.Min(10, o.CorpStanding+step)))
}

// SCCDeskOperator reads who runs the desk at stationID and works out charID's broker fee there.
// base is scc.brokerFee. An unknown owner pays the base rate.
func SCCDeskOperator(ctx context.Context, db *sql.DB, charID, stationID int64, base float64) SCCOperator {
	op := SCCOperator{StationID: stationID, BaseRate: base, Factor: 1, Rate: SCCDeskRate(base, 1)}
	op.CorpID = StationOwnerCorp(ctx, db, stationID)
	if op.CorpID == 0 {
		return op
	}
	op.Name = GetCorporationName(ctx, db, op.CorpID)
	if npc, err := IsNPCCorp(ctx, db, op.CorpID); err == nil && !npc {
		op.PlayerOwned = true
		_, corpID, allianceID, _ := GetCharSovContext(ctx, db, charID)
		if corpID == op.CorpID {
			op.CorpStanding = 10
		} else {
			op.CorpStanding = OwnerStandingToward(ctx, db, op.CorpID, charID, corpID, allianceID)
		}
		op.Factor = SCCOwnerStandingFactor(op.CorpStanding)
		op.Rate = SCCDeskRate(base, op.Factor)
		return op
	}
	op.FactionID, _ = GetAgentCorpFactionID(ctx, db, op.CorpID)
	if op.FactionID != 0 {
		op.FactionName = GetFactionName(ctx, db, op.FactionID)
		op.FactionStanding = GetNPCStandingToChar(ctx, db, charID, op.FactionID)
	}
	op.CorpStanding = GetNPCStandingToChar(ctx, db, charID, op.CorpID)
	op.Factor = SCCStandingFactor(op.FactionStanding, op.CorpStanding)
	op.Rate = SCCDeskRate(base, op.Factor)
	return op
}

// Config is cfg with the operator's broker fee, for SCCWorkOutOrder at the desk.
func (o SCCOperator) Config(cfg SCCConfig) SCCConfig {
	cfg.BrokerFee = o.Rate
	return cfg
}
