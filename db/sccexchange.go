package db

// The SCC Exchange, transactional half: the book, escrow and settlement. One placement is
// one database transaction (fee, escrow, fills, trade rows, candle, order row).
// A buy escrows qtyOpen * price, since fills settle at the resting price. A sell moves its
// shares to the depository, holder SCCCorpID in crpcharshares.
// The book takes a per-corporation mutex, then the listing row FOR UPDATE read without a
// JOIN (a joined corporation row would be locked too). Fees are a sink.
// See docs/SCC_EXCHANGE.md#how-a-trade-works.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"
)

// Journal refTypes the exchange writes (all shipped in market_reftypes).
const (
	RefShares         = 22
	RefBrokerFee      = 46
	RefTransactionTax = 54
)

// Order states.
const (
	SCCOrderOpen      = 0
	SCCOrderFilled    = 1
	SCCOrderCancelled = 2
	SCCOrderExpired   = 3
)

// Order sources: who placed it. Only stored for the admin page and stats.
const (
	SCCSourceHuman    = 0
	SCCSourceBot      = 1
	SCCSourceTreasury = 2
	SCCSourceMaker    = 3
)

// Listing states.
const (
	SCCListingApplied  = 0
	SCCListingListed   = 1
	SCCListingDelisted = 2
	SCCListingRejected = 3
)

// server_settings keys for the exchange's money levers.
const (
	SettingSCCBandPct   = "scc.bandPct"
	SettingSCCBrokerFee = "scc.brokerFee"
	SettingSCCTxTax     = "scc.txTax"
)

// sccMatchBatch is how many crossing resting orders one read takes.
const sccMatchBatch = 200

// SCCResultObserver is set by cmd/gurimoon. It is called on its own goroutine after the
// book lock is released, for every committed exchange operation (placement, cancel,
// expiry, delisting refund), so wallets and holdings are pushed whoever traded.
var SCCResultObserver func(ctx context.Context, r *SCCResult)

const (
	// sccObserveSlots is how many observers run at once. An expiry sweep or a delisting can
	// close hundreds of orders in one go: the rest wait their turn instead of all reaching the
	// database together.
	sccObserveSlots = 16
	// sccObserveBudget is the most one observer may take, so a stalled database cannot pile
	// observers up for good.
	sccObserveBudget = 30 * time.Second
)

var sccObserveSem = make(chan struct{}, sccObserveSlots)

func sccObserve(rs ...*SCCResult) {
	if SCCResultObserver == nil {
		return
	}
	for _, r := range rs {
		if r != nil {
			go func(r *SCCResult) {
				sccObserveSem <- struct{}{}
				defer func() { <-sccObserveSem }()
				ctx, cancel := context.WithTimeout(context.Background(), sccObserveBudget)
				defer cancel()
				SCCResultObserver(ctx, r)
			}(r)
		}
	}
}

// sccNow is the exchange's clock, a variable so tests can pin it.
var sccNow = func() int64 { return time.Now().Unix() }

// SCCDay is the candle day an instant falls in (UTC days since the epoch).
func SCCDay(unix int64) int { return int(unix / 86400) }

// sccTableDDL is every exchange table. No foreign keys, as with the killboard:
// children are deleted explicitly.
var sccTableDDL = []string{
	`sccListings (
		corpID      BIGINT NOT NULL PRIMARY KEY,
		status      TINYINT NOT NULL DEFAULT 0,
		sector      VARCHAR(16) NOT NULL DEFAULT '',
		appliedAt   BIGINT NOT NULL DEFAULT 0,
		appliedBy   BIGINT NOT NULL DEFAULT 0,
		listedAt    BIGINT NOT NULL DEFAULT 0,
		delistedAt  BIGINT NOT NULL DEFAULT 0,
		ipoPrice    DOUBLE NOT NULL DEFAULT 0,
		refPrice    DOUBLE NOT NULL DEFAULT 0,
		lastPrice   DOUBLE NOT NULL DEFAULT 0,
		lastTradeAt BIGINT NOT NULL DEFAULT 0,
		lastFeeAt   BIGINT NOT NULL DEFAULT 0,
		note        VARCHAR(255) NOT NULL DEFAULT '',
		haltUntil   BIGINT NOT NULL DEFAULT 0,
		haltReason  VARCHAR(128) NOT NULL DEFAULT '',
		lastHaltAt  BIGINT NOT NULL DEFAULT 0,
		secLowSince BIGINT NOT NULL DEFAULT 0,
		KEY idx_scc_listing_status (status)
	) ENGINE=InnoDB`,
	`sccOrders (
		orderID   BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
		corpID    BIGINT NOT NULL,
		ownerID   BIGINT NOT NULL,
		isBuy     TINYINT NOT NULL,
		price     DOUBLE NOT NULL,
		qtyOpen   BIGINT NOT NULL,
		qtyOrig   BIGINT NOT NULL,
		escrowISK DOUBLE NOT NULL DEFAULT 0,
		placedAt  BIGINT NOT NULL,
		expiresAt BIGINT NOT NULL,
		state     TINYINT NOT NULL DEFAULT 0,
		closedAt  BIGINT NOT NULL DEFAULT 0,
		source    TINYINT NOT NULL DEFAULT 0,
		KEY idx_scc_book (corpID, isBuy, state, price, orderID),
		KEY idx_scc_owner (ownerID, state),
		KEY idx_scc_expiry (state, expiresAt),
		KEY idx_scc_orders_closed (closedAt)
	) ENGINE=InnoDB`,
	`sccTrades (
		tradeID     BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
		corpID      BIGINT NOT NULL,
		buyerID     BIGINT NOT NULL,
		sellerID    BIGINT NOT NULL,
		buyOrderID  BIGINT NOT NULL,
		sellOrderID BIGINT NOT NULL,
		qty         BIGINT NOT NULL,
		price       DOUBLE NOT NULL,
		tax         DOUBLE NOT NULL DEFAULT 0,
		at          BIGINT NOT NULL,
		isTreasury  TINYINT NOT NULL DEFAULT 0,
		KEY idx_scc_trades_corp (corpID, at),
		KEY idx_scc_trades_buyer (buyerID, at),
		KEY idx_scc_trades_seller (sellerID, at),
		KEY idx_scc_trades_at (at)
	) ENGINE=InnoDB`,
	`sccCandles (
		corpID BIGINT NOT NULL,
		day    INT NOT NULL,
		open   DOUBLE NOT NULL,
		high   DOUBLE NOT NULL,
		low    DOUBLE NOT NULL,
		close  DOUBLE NOT NULL,
		volume BIGINT NOT NULL DEFAULT 0,
		value  DOUBLE NOT NULL DEFAULT 0,
		trades INT NOT NULL DEFAULT 0,
		PRIMARY KEY (corpID, day),
		KEY idx_scc_candles_day (day, corpID)
	) ENGINE=InnoDB`,
	`sccPositions (
		holderID BIGINT NOT NULL,
		corpID   BIGINT NOT NULL,
		shares   BIGINT NOT NULL DEFAULT 0,
		cost     DOUBLE NOT NULL DEFAULT 0,
		realized DOUBLE NOT NULL DEFAULT 0,
		PRIMARY KEY (holderID, corpID),
		KEY idx_scc_positions_corp (corpID)
	) ENGINE=InnoDB`,
}

// SCCTableDefinitions returns every exchange table's definition (the part
// after CREATE TABLE), for tests that shadow them with TEMPORARY tables.
func SCCTableDefinitions() []string { return append([]string(nil), sccTableDDL...) }

// EnsureSCCTables creates the exchange's tables. Called at boot.
func EnsureSCCTables(ctx context.Context, db *sql.DB) error {
	for _, ddl := range sccTableDDL {
		if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+ddl); err != nil {
			return fmt.Errorf("EnsureSCCTables: %w", err)
		}
	}
	for _, alter := range sccAlterDDL {
		if _, err := db.ExecContext(ctx, alter); err != nil {
			return fmt.Errorf("EnsureSCCTables: %w", err)
		}
	}
	return nil
}

// sccAlterDDL brings tables created by an older build up to the current
// definition. Every statement is idempotent (MariaDB's IF NOT EXISTS).
var sccAlterDDL = []string{
	`ALTER TABLE sccListings ADD COLUMN IF NOT EXISTS haltUntil BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE sccListings ADD COLUMN IF NOT EXISTS haltReason VARCHAR(128) NOT NULL DEFAULT ''`,
	`ALTER TABLE sccListings ADD COLUMN IF NOT EXISTS lastHaltAt BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE sccListings ADD COLUMN IF NOT EXISTS secLowSince BIGINT NOT NULL DEFAULT 0`,
	// The indexes behind the board, the charts, the sweeps and the purges: without them each
	// of those reads the whole table, and the tables only grow.
	`ALTER TABLE sccOrders ADD INDEX IF NOT EXISTS idx_scc_orders_closed (closedAt)`,
	`ALTER TABLE sccCandles ADD INDEX IF NOT EXISTS idx_scc_candles_day (day, corpID)`,
	`ALTER TABLE sccFilings ADD INDEX IF NOT EXISTS idx_scc_filings_day (day, corpID)`,
	`ALTER TABLE sccBulletins ADD INDEX IF NOT EXISTS idx_scc_bulletins_kind (kind, id)`,
	`ALTER TABLE sccStops ADD INDEX IF NOT EXISTS idx_scc_stops_expiry (state, expiresAt)`,
	`ALTER TABLE sccStops ADD INDEX IF NOT EXISTS idx_scc_stops_closed (triggeredAt)`,
	`ALTER TABLE sccAlerts ADD INDEX IF NOT EXISTS idx_scc_alerts_fired (firedAt)`,
}

// SCCConfig is the exchange's money levers.
type SCCConfig struct {
	BandPct   float64
	BrokerFee float64
	TxTax     float64
}

// DefaultSCCConfig is the shipped schedule.
func DefaultSCCConfig() SCCConfig {
	return SCCConfig{BandPct: SCCBandPctDefault, BrokerFee: SCCBrokerFeeDefault, TxTax: SCCTxTaxDefault}
}

// LoadSCCConfig reads the levers from server_settings, falling back to the
// defaults for anything missing or out of range.
func LoadSCCConfig(ctx context.Context, db *sql.DB) SCCConfig {
	c := DefaultSCCConfig()
	read := func(key string, dst *float64, lo, hi float64) {
		if v, ok, err := GetServerSetting(ctx, db, key); err == nil && ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f >= lo && f <= hi {
				*dst = f
			}
		}
	}
	read(SettingSCCBandPct, &c.BandPct, 0.01, 1)
	read(SettingSCCBrokerFee, &c.BrokerFee, 0, 0.2)
	read(SettingSCCTxTax, &c.TxTax, 0, 0.2)
	return c
}

// ─── results ────────────────────────────────────────────────────────────────

// SCCResult is everything one exchange operation changed, for the caller's
// pushes: final wallet balances and every share holding that moved.
type SCCResult struct {
	OrderID   int64 // the placed order; 0 when nothing was placed
	Rested    bool  // still open on the book
	Left      int64 // unfilled quantity (rested, or refunded when IOC)
	Price     float64
	BrokerFee float64
	Fills     []SCCFill
	// Wallets is each touched wallet's balance after the operation.
	Wallets map[int64]float64
	// Shares is each touched holder's holding of CorpID, before and after
	// (the depository included).
	Shares map[int64]ShareDelta
	CorpID int64
}

func newSCCResult(corpID int64) *SCCResult {
	return &SCCResult{CorpID: corpID, Wallets: map[int64]float64{}, Shares: map[int64]ShareDelta{}}
}

func (r *SCCResult) noteShares(from, to int64, m ShareMove) {
	note := func(h, old, nw int64) {
		d, ok := r.Shares[h]
		if !ok {
			d = ShareDelta{HolderID: h, Old: old}
		}
		d.New = nw
		r.Shares[h] = d
	}
	note(from, m.FromOld, m.FromNew)
	note(to, m.ToOld, m.ToNew)
}

// FilledQty is the total quantity the operation matched.
func (r *SCCResult) FilledQty() int64 {
	var n int64
	for _, f := range r.Fills {
		n += f.Qty
	}
	return n
}

// ─── wallets ────────────────────────────────────────────────────────────────

// sccWalletTx moves delta ISK in or out of ownerID's wallet with a journal
// row. A debit that would take the wallet below zero is refused with
// ErrInsufficientFunds and nothing is written.
func sccWalletTx(ctx context.Context, tx DBTX, res *SCCResult, ownerID int64, delta float64,
	refType int, owner1, owner2, corpID int64, reason string) error {
	if delta == 0 {
		return nil
	}
	table, key, ok, err := walletTable(ctx, tx, ownerID)
	if err != nil {
		return fmt.Errorf("SCC wallet %d: %w", ownerID, err)
	}
	if !ok {
		return fmt.Errorf("SCC: no wallet for owner %d", ownerID)
	}
	if delta < 0 {
		r, err := tx.ExecContext(ctx,
			`UPDATE `+table+` SET balance = balance + ? WHERE `+key+` = ? AND balance >= ?`, delta, ownerID, -delta)
		if err != nil {
			return fmt.Errorf("SCC debit %d: %w", ownerID, err)
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return ErrInsufficientFunds
		}
	} else if _, err := tx.ExecContext(ctx,
		`UPDATE `+table+` SET balance = balance + ? WHERE `+key+` = ?`, delta, ownerID); err != nil {
		return fmt.Errorf("SCC credit %d: %w", ownerID, err)
	}
	var bal float64
	if err := tx.QueryRowContext(ctx, `SELECT balance FROM `+table+` WHERE `+key+` = ?`, ownerID).Scan(&bal); err != nil {
		return fmt.Errorf("SCC balance %d: %w", ownerID, err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO market_journal
		   (characterID, transDate, refTypeID, ownerID1, ownerID2, argID1,
		    accountID, amount, balance, reason, accountKey)
		 VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?, 1000)`,
		ownerID, win32TimeNow(), refType, owner1, owner2, strconv.FormatInt(corpID, 10),
		delta, bal, JournalReason(reason)); err != nil {
		return fmt.Errorf("SCC journal %d: %w", ownerID, err)
	}
	if res != nil {
		res.Wallets[ownerID] = bal
	}
	return nil
}

// ─── the book ───────────────────────────────────────────────────────────────

var sccBookLocks sync.Map // corpID → *sync.Mutex

func sccBookLock(corpID int64) *sync.Mutex {
	m, _ := sccBookLocks.LoadOrStore(corpID, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// SCCListing is one listing row, as plain values.
type SCCListing struct {
	CorpID      int64
	Status      int
	Sector      string
	AppliedAt   int64
	AppliedBy   int64
	ListedAt    int64
	DelistedAt  int64
	IPOPrice    float64
	RefPrice    float64
	LastPrice   float64
	LastTradeAt int64
	LastFeeAt   int64
	Note        string
	HaltUntil   int64 // trading suspended until this instant (sccevents.go)
	HaltReason  string
	LastHaltAt  int64
	// SecLowSince is when the members' average security status first fell to the floor
	// (SCCSecBreach); 0 while it is above. The filing pass delists after SCCSecGraceSeconds.
	SecLowSince int64
}

// Reference is the band's centre: the prior close, or the IPO price before
// there is one.
func (l SCCListing) Reference() float64 {
	if l.RefPrice > 0 {
		return l.RefPrice
	}
	return l.IPOPrice
}

const sccListingCols = `corpID, status, sector, appliedAt, appliedBy, listedAt, delistedAt,
	ipoPrice, refPrice, lastPrice, lastTradeAt, lastFeeAt, note, haltUntil, haltReason, lastHaltAt, secLowSince`

func scanSCCListing(row interface{ Scan(...any) error }) (SCCListing, error) {
	var l SCCListing
	err := row.Scan(&l.CorpID, &l.Status, &l.Sector, &l.AppliedAt, &l.AppliedBy, &l.ListedAt,
		&l.DelistedAt, &l.IPOPrice, &l.RefPrice, &l.LastPrice, &l.LastTradeAt, &l.LastFeeAt, &l.Note,
		&l.HaltUntil, &l.HaltReason, &l.LastHaltAt, &l.SecLowSince)
	return l, err
}

// GetSCCListing reads one listing; ok is false when the corporation has never
// applied.
func GetSCCListing(ctx context.Context, db DBTX, corpID int64) (SCCListing, bool, error) {
	l, err := scanSCCListing(db.QueryRowContext(ctx,
		`SELECT `+sccListingCols+` FROM sccListings WHERE corpID = ?`, corpID))
	if errors.Is(err, sql.ErrNoRows) {
		return l, false, nil
	}
	return l, err == nil, err
}

// SCCPlaceRequest is an order ticket.
type SCCPlaceRequest struct {
	CorpID     int64
	OwnerID    int64 // a pilot, a corporation, or CorpID itself for treasury orders
	IsBuy      bool
	Qty        int64
	Price      float64 // limit; 0 = at best (the band edge, immediate-or-cancel)
	ExpiryDays int     // 1, 3, 7 or 30; 0 = immediate-or-cancel
	Source     int
	// FeeBy is the station desk's operator (SCCDeskOperator): when set, the broker fee is FeeRate
	// rather than cfg.BrokerFee, and the journal names FeeBy as the counterparty. Still a sink.
	FeeBy   int64
	FeeRate float64
}

// SCCOrderRow is one order, as plain values.
type SCCOrderRow struct {
	OrderID   int64
	CorpID    int64
	OwnerID   int64
	IsBuy     bool
	Price     float64
	QtyOpen   int64
	QtyOrig   int64
	EscrowISK float64
	PlacedAt  int64
	ExpiresAt int64
	State     int
	ClosedAt  int64
	Source    int
}

const sccOrderCols = `orderID, corpID, ownerID, isBuy, price, qtyOpen, qtyOrig, escrowISK,
	placedAt, expiresAt, state, closedAt, source`

func scanSCCOrder(row interface{ Scan(...any) error }) (SCCOrderRow, error) {
	var o SCCOrderRow
	err := row.Scan(&o.OrderID, &o.CorpID, &o.OwnerID, &o.IsBuy, &o.Price, &o.QtyOpen, &o.QtyOrig,
		&o.EscrowISK, &o.PlacedAt, &o.ExpiresAt, &o.State, &o.ClosedAt, &o.Source)
	return o, err
}

// PlaceShareOrder validates, charges the broker fee, escrows, matches, settles every fill
// and rests or refunds the rest. Bots call it directly, with no brokerage key. Refusals
// move nothing: ErrSCCNotListed, SCCValidateOrder errors, ErrInsufficientFunds,
// ErrNotEnoughShares, ErrSCCSelfIssuer.
func PlaceShareOrder(ctx context.Context, db *sql.DB, cfg SCCConfig, req SCCPlaceRequest) (*SCCResult, error) {
	if req.OwnerID == req.CorpID && req.Source != SCCSourceTreasury {
		return nil, ErrSCCSelfIssuer
	}
	if req.OwnerID == SCCCorpID {
		return nil, fmt.Errorf("the SCC does not trade")
	}
	// A module may cap one holder's stake (SCCBuyCapHook); the cap is enforced on the buy.
	if req.IsBuy && req.OwnerID != req.CorpID && SCCBuyCapHook != nil {
		if room, ok := SCCBuyCapHook(ctx, req.CorpID, req.OwnerID); ok && req.Qty > room {
			return nil, &SCCHolderCapError{Room: max(room, 0)}
		}
	}
	if err := sccOrderRoom(ctx, db, req); err != nil {
		return nil, err
	}
	mu := sccBookLock(req.CorpID)
	mu.Lock()
	defer mu.Unlock()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("PlaceShareOrder begin: %w", err)
	}
	defer tx.Rollback()
	res, err := placeShareOrderTx(ctx, tx, cfg, req, sccNow())
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("PlaceShareOrder commit: %w", err)
	}
	// A trade moved the last price: any stop or alert it crossed fires now
	// (sccstops.go), on its own goroutine once this book lock is released.
	if len(res.Fills) > 0 {
		sccStopKick(db, cfg, req.CorpID)
	}
	sccObserve(res)
	return res, nil
}

// sccOrderRoom refuses an order that would wait on the book while its owner already has
// scc.maxOrdersPerOwner orders waiting. An immediate order never waits, and market makers and
// treasuries quote by design, so none of them is counted. The count reads the owner index and
// runs outside the book lock; two orders at the same instant can pass one over the cap.
func sccOrderRoom(ctx context.Context, db *sql.DB, req SCCPlaceRequest) error {
	if req.ExpiryDays <= 0 || req.Price == 0 || req.Source == SCCSourceMaker || req.Source == SCCSourceTreasury {
		return nil
	}
	limit := SCCRulesCached(ctx, db).MaxOrdersPerOwner
	if limit <= 0 {
		return nil
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sccOrders WHERE ownerID = ? AND state = ?`,
		req.OwnerID, SCCOrderOpen).Scan(&n); err != nil {
		return fmt.Errorf("PlaceShareOrder open orders: %w", err)
	}
	if n >= limit {
		return ErrSCCTooManyOrders
	}
	return nil
}

func placeShareOrderTx(ctx context.Context, tx *sql.Tx, cfg SCCConfig, req SCCPlaceRequest, now int64) (*SCCResult, error) {
	l, err := scanSCCListing(tx.QueryRowContext(ctx,
		`SELECT `+sccListingCols+` FROM sccListings WHERE corpID = ? FOR UPDATE`, req.CorpID))
	if errors.Is(err, sql.ErrNoRows) || (err == nil && l.Status != SCCListingListed) {
		return nil, ErrSCCNotListed
	}
	if err != nil {
		return nil, fmt.Errorf("PlaceShareOrder listing: %w", err)
	}
	if l.Halted(now) {
		return nil, ErrSCCHalted
	}
	band := SCCPriceBand(l.Reference(), cfg.BandPct)
	price, days := req.Price, req.ExpiryDays
	if price == 0 {
		price, days = band.MarketPrice(req.IsBuy), 0
	}
	if err := SCCValidateOrder(req.Qty, price, band, days); err != nil {
		return nil, err
	}
	ticker := sccTicker(ctx, tx, req.CorpID)
	side := "sell"
	if req.IsBuy {
		side = "buy"
	}
	what := fmt.Sprintf("%s %d %s @ %s", side, req.Qty, ticker, strconv.FormatFloat(price, 'f', 0, 64))

	res := newSCCResult(req.CorpID)
	res.Price = price

	// The fee, then the escrow. An order that waits pays on its whole value now; an immediate
	// order (days 0) pays only on what fills, once the fills are known.
	feeRate, feeTo, feeWhy := cfg.BrokerFee, int64(SCCCorpID), "SCC broker fee: "
	if req.FeeBy != 0 {
		feeRate, feeTo, feeWhy = math.Max(0, math.Min(sccFeeRateMax, req.FeeRate)), req.FeeBy, "Broker fee: "
	}
	if days > 0 {
		res.BrokerFee = SCCBrokerFee(req.Qty, price, feeRate)
		if err := sccWalletTx(ctx, tx, res, req.OwnerID, -res.BrokerFee, RefBrokerFee,
			req.OwnerID, feeTo, req.CorpID, feeWhy+what); err != nil {
			return nil, err
		}
	}
	escrow := 0.0
	if req.IsBuy {
		escrow = float64(req.Qty) * price
		if err := sccWalletTx(ctx, tx, res, req.OwnerID, -escrow, RefMarketEscrow,
			req.OwnerID, SCCCorpID, req.CorpID, "SCC escrow: "+what); err != nil {
			return nil, err
		}
	} else {
		m, err := moveSharesTx(ctx, tx, req.CorpID, req.OwnerID, SCCCorpID, req.Qty)
		if err != nil {
			return nil, err
		}
		res.noteShares(req.OwnerID, SCCCorpID, m)
	}
	expires := now + int64(days)*86400
	r, err := tx.ExecContext(ctx, `INSERT INTO sccOrders
		(corpID, ownerID, isBuy, price, qtyOpen, qtyOrig, escrowISK, placedAt, expiresAt, state, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		req.CorpID, req.OwnerID, req.IsBuy, price, req.Qty, req.Qty, escrow, now, expires, req.Source)
	if err != nil {
		return nil, fmt.Errorf("PlaceShareOrder insert: %w", err)
	}
	res.OrderID, _ = r.LastInsertId()

	incoming := SCCOrder{OrderID: res.OrderID, CorpID: req.CorpID, OwnerID: req.OwnerID,
		IsBuy: req.IsBuy, Price: price, Qty: req.Qty, PlacedSeq: res.OrderID}
	left := req.Qty
	var improvement float64
	for left > 0 {
		resting, err := sccCrossingOrders(ctx, tx, incoming, now)
		if err != nil {
			return nil, err
		}
		if len(resting) == 0 {
			break
		}
		incoming.Qty = left
		m := SCCMatch(incoming, resting, cfg.TxTax)
		if len(m.Fills) == 0 {
			break
		}
		for _, f := range m.Fills {
			if err := sccSettleFill(ctx, tx, res, req, f, now, ticker); err != nil {
				return nil, err
			}
			improvement += f.Improvement
		}
		res.Fills = append(res.Fills, m.Fills...)
		left = m.Left
		if len(resting) < sccMatchBatch {
			break
		}
	}
	if improvement > 0 {
		if err := sccWalletTx(ctx, tx, res, req.OwnerID, improvement, RefMarketEscrow,
			SCCCorpID, req.OwnerID, req.CorpID, "SCC price improvement: "+what); err != nil {
			return nil, err
		}
	}
	res.Left = left

	// What is left rests, or comes back.
	o := SCCOrderRow{OrderID: res.OrderID, CorpID: req.CorpID, OwnerID: req.OwnerID, IsBuy: req.IsBuy,
		Price: price, QtyOpen: left, EscrowISK: float64(left) * price}
	if !req.IsBuy {
		o.EscrowISK = 0
	}
	switch {
	case left == 0:
		_, err = tx.ExecContext(ctx, `UPDATE sccOrders SET qtyOpen = 0, escrowISK = 0, state = ?, closedAt = ?
			WHERE orderID = ?`, SCCOrderFilled, now, res.OrderID)
	case days > 0:
		res.Rested = true
		_, err = tx.ExecContext(ctx, `UPDATE sccOrders SET qtyOpen = ?, escrowISK = ? WHERE orderID = ?`,
			left, o.EscrowISK, res.OrderID)
	default:
		err = sccCloseOrderTx(ctx, tx, res, o, SCCOrderCancelled, now, ticker)
	}
	if err != nil {
		return nil, fmt.Errorf("PlaceShareOrder close: %w", err)
	}
	if n := len(res.Fills); n > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE sccListings SET lastPrice = ?, lastTradeAt = ? WHERE corpID = ?`,
			res.Fills[n-1].Price, now, req.CorpID); err != nil {
			return nil, fmt.Errorf("PlaceShareOrder last price: %w", err)
		}
	}
	if days == 0 {
		var filled float64
		for _, f := range res.Fills {
			filled += float64(f.Qty) * f.Price
		}
		res.BrokerFee = SCCRoundFee(filled * feeRate)
		if err := sccWalletTx(ctx, tx, res, req.OwnerID, -res.BrokerFee, RefBrokerFee,
			req.OwnerID, feeTo, req.CorpID, feeWhy+what); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// sccCrossingOrders reads the resting orders an incoming order can trade
// with, best first, locked. Its own owner's orders are left out (no wash
// trades) and so are orders past expiry the sweep has not reached yet.
func sccCrossingOrders(ctx context.Context, tx *sql.Tx, in SCCOrder, now int64) ([]SCCOrder, error) {
	q := `SELECT orderID, ownerID, price, qtyOpen FROM sccOrders
		WHERE corpID = ? AND isBuy = ? AND state = 0 AND qtyOpen > 0 AND expiresAt > ? AND ownerID <> ?`
	if in.IsBuy {
		q += ` AND price <= ? ORDER BY price ASC, orderID ASC`
	} else {
		q += ` AND price >= ? ORDER BY price DESC, orderID ASC`
	}
	q += ` LIMIT ` + strconv.Itoa(sccMatchBatch) + ` FOR UPDATE`
	rows, err := tx.QueryContext(ctx, q, in.CorpID, !in.IsBuy, now, in.OwnerID, in.Price)
	if err != nil {
		return nil, fmt.Errorf("SCC book read: %w", err)
	}
	defer rows.Close()
	var out []SCCOrder
	for rows.Next() {
		o := SCCOrder{CorpID: in.CorpID, IsBuy: !in.IsBuy}
		if err := rows.Scan(&o.OrderID, &o.OwnerID, &o.Price, &o.Qty); err != nil {
			return nil, err
		}
		o.PlacedSeq = o.OrderID
		out = append(out, o)
	}
	return out, rows.Err()
}

// sccSettleFill moves one fill's shares and ISK and writes its records.
func sccSettleFill(ctx context.Context, tx *sql.Tx, res *SCCResult, req SCCPlaceRequest, f SCCFill, now int64, ticker string) error {
	corpID := req.CorpID
	buyOrder, sellOrder := res.OrderID, f.RestingOrderID
	if !req.IsBuy {
		buyOrder, sellOrder = f.RestingOrderID, res.OrderID
	}
	// The resting order gives up the fill.
	if req.IsBuy {
		_, err := tx.ExecContext(ctx, `UPDATE sccOrders SET qtyOpen = ?,
			state = IF(? = 0, ?, state), closedAt = IF(? = 0, ?, closedAt) WHERE orderID = ?`,
			f.RestingLeft, f.RestingLeft, SCCOrderFilled, f.RestingLeft, now, f.RestingOrderID)
		if err != nil {
			return fmt.Errorf("SCC fill ask: %w", err)
		}
	} else {
		_, err := tx.ExecContext(ctx, `UPDATE sccOrders SET qtyOpen = ?, escrowISK = escrowISK - ?,
			state = IF(? = 0, ?, state), closedAt = IF(? = 0, ?, closedAt) WHERE orderID = ?`,
			f.RestingLeft, f.Gross, f.RestingLeft, SCCOrderFilled, f.RestingLeft, now, f.RestingOrderID)
		if err != nil {
			return fmt.Errorf("SCC fill bid: %w", err)
		}
	}
	// Shares: depository → buyer.
	m, err := moveSharesTx(ctx, tx, corpID, SCCCorpID, f.BuyerID, f.Qty)
	if err != nil {
		return fmt.Errorf("SCC fill shares: %w", err)
	}
	res.noteShares(SCCCorpID, f.BuyerID, m)
	// ISK: the buyer's escrow pays the seller, the SCC taxes the seller.
	what := fmt.Sprintf("%d %s @ %s", f.Qty, ticker, strconv.FormatFloat(f.Price, 'f', 0, 64))
	if err := sccWalletTx(ctx, tx, res, f.SellerID, f.Gross, RefShares,
		f.BuyerID, f.SellerID, corpID, "SCC sale: "+what); err != nil {
		return err
	}
	if err := sccWalletTx(ctx, tx, res, f.SellerID, -f.Tax, RefTransactionTax,
		f.SellerID, SCCCorpID, corpID, "SCC transaction tax: "+what); err != nil {
		return err
	}
	isTreasury := f.BuyerID == corpID || f.SellerID == corpID
	if _, err := tx.ExecContext(ctx, `INSERT INTO sccTrades
		(corpID, buyerID, sellerID, buyOrderID, sellOrderID, qty, price, tax, at, isTreasury)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		corpID, f.BuyerID, f.SellerID, buyOrder, sellOrder, f.Qty, f.Price, f.Tax, now, isTreasury); err != nil {
		return fmt.Errorf("SCC trade row: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sccCandles
		(corpID, day, open, high, low, close, volume, value, trades) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1)
		ON DUPLICATE KEY UPDATE high = GREATEST(high, VALUES(high)), low = LEAST(low, VALUES(low)),
			close = VALUES(close), volume = volume + VALUES(volume), value = value + VALUES(value),
			trades = trades + 1`,
		corpID, SCCDay(now), f.Price, f.Price, f.Price, f.Price, f.Qty, f.Gross); err != nil {
		return fmt.Errorf("SCC candle: %w", err)
	}
	return sccPositionsTx(ctx, tx, corpID, f)
}

// sccPositionsTx keeps the exchange cost basis behind the P/L column: the
// buyer's position grows by the fill at cost, the seller's shrinks at its
// average cost and books the difference as realised. A corporation's own
// treasury has no position.
func sccPositionsTx(ctx context.Context, tx *sql.Tx, corpID int64, f SCCFill) error {
	if f.BuyerID != corpID {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sccPositions (holderID, corpID, shares, cost)
			VALUES (?, ?, ?, ?) ON DUPLICATE KEY UPDATE shares = shares + VALUES(shares), cost = cost + VALUES(cost)`,
			f.BuyerID, corpID, f.Qty, f.Gross); err != nil {
			return fmt.Errorf("SCC position buy: %w", err)
		}
	}
	if f.SellerID == corpID {
		return nil
	}
	var shares int64
	var cost float64
	err := tx.QueryRowContext(ctx, `SELECT shares, cost FROM sccPositions WHERE holderID = ? AND corpID = ? FOR UPDATE`,
		f.SellerID, corpID).Scan(&shares, &cost)
	if errors.Is(err, sql.ErrNoRows) {
		// Shares that never came through the exchange (a founding stake, a
		// gift) have no basis: all of the sale is realised.
		_, err = tx.ExecContext(ctx, `INSERT INTO sccPositions (holderID, corpID, shares, cost, realized)
			VALUES (?, ?, 0, 0, ?)`, f.SellerID, corpID, f.Net())
		return err
	}
	if err != nil {
		return fmt.Errorf("SCC position sell: %w", err)
	}
	q := min(shares, f.Qty)
	basis := 0.0
	if shares > 0 {
		basis = cost * float64(q) / float64(shares)
	}
	_, err = tx.ExecContext(ctx, `UPDATE sccPositions SET shares = ?, cost = ?, realized = realized + ?
		WHERE holderID = ? AND corpID = ?`, shares-q, math.Max(0, cost-basis), f.Net()-basis, f.SellerID, corpID)
	return err
}

// sccCloseOrderTx gives back what an order still escrows and closes it.
func sccCloseOrderTx(ctx context.Context, tx DBTX, res *SCCResult, o SCCOrderRow, state int, now int64, ticker string) error {
	what := fmt.Sprintf("%d %s @ %s", o.QtyOpen, ticker, strconv.FormatFloat(o.Price, 'f', 0, 64))
	if o.IsBuy {
		if o.EscrowISK > 0 {
			if err := sccWalletTx(ctx, tx, res, o.OwnerID, o.EscrowISK, RefMarketEscrow,
				SCCCorpID, o.OwnerID, o.CorpID, "SCC escrow refund: "+what); err != nil {
				return err
			}
		}
	} else if o.QtyOpen > 0 {
		m, err := moveSharesTx(ctx, tx, o.CorpID, SCCCorpID, o.OwnerID, o.QtyOpen)
		if err != nil {
			return fmt.Errorf("SCC return shares: %w", err)
		}
		if res != nil {
			res.noteShares(SCCCorpID, o.OwnerID, m)
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE sccOrders SET escrowISK = 0, state = ?, closedAt = ? WHERE orderID = ?`,
		state, now, o.OrderID)
	return err
}

func sccTicker(ctx context.Context, db DBTX, corpID int64) string {
	var t sql.NullString
	_ = db.QueryRowContext(ctx, `SELECT tickerName FROM corporation WHERE corporationID = ?`, corpID).Scan(&t)
	if t.Valid && t.String != "" {
		return t.String
	}
	return "#" + strconv.FormatInt(corpID, 10)
}

// SCCHolderCapError refuses a buy that would take one holder past the
// corporation's ownership cap.
type SCCHolderCapError struct{ Room int64 }

func (e *SCCHolderCapError) Error() string {
	if e.Room == 0 {
		return "you already hold as much of this corporation as one owner may"
	}
	return fmt.Sprintf("one owner may hold only %d more shares of this corporation", e.Room)
}

// ErrSCCNoSuchOrder is a cancel of an order that is not open, or not the
// caller's.
var ErrSCCNoSuchOrder = errors.New("no such open order")

// CancelShareOrder cancels one open order and returns its escrow. byOwner 0
// is the system (admin, delisting); otherwise it must be the order's owner.
func CancelShareOrder(ctx context.Context, db *sql.DB, orderID, byOwner int64) (*SCCResult, error) {
	return sccCloseByID(ctx, db, orderID, byOwner, SCCOrderCancelled)
}

func sccCloseByID(ctx context.Context, db *sql.DB, orderID, byOwner int64, state int) (*SCCResult, error) {
	var corpID int64
	if err := db.QueryRowContext(ctx, `SELECT corpID FROM sccOrders WHERE orderID = ?`, orderID).Scan(&corpID); err != nil {
		return nil, ErrSCCNoSuchOrder
	}
	mu := sccBookLock(corpID)
	mu.Lock()
	defer mu.Unlock()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	o, err := scanSCCOrder(tx.QueryRowContext(ctx,
		`SELECT `+sccOrderCols+` FROM sccOrders WHERE orderID = ? FOR UPDATE`, orderID))
	if err != nil || o.State != SCCOrderOpen || (byOwner != 0 && o.OwnerID != byOwner) {
		return nil, ErrSCCNoSuchOrder
	}
	res := newSCCResult(o.CorpID)
	res.OrderID = o.OrderID
	if err := sccCloseOrderTx(ctx, tx, res, o, state, sccNow(), sccTicker(ctx, tx, o.CorpID)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	sccObserve(res)
	return res, nil
}

// ExpireShareOrders closes up to limit orders past their expiry, each in its
// own transaction, and returns what each gave back (for pushes).
func ExpireShareOrders(ctx context.Context, db *sql.DB, limit int) ([]*SCCResult, error) {
	rows, err := db.QueryContext(ctx, `SELECT orderID FROM sccOrders WHERE state = 0 AND expiresAt <= ?
		ORDER BY expiresAt LIMIT ?`, sccNow(), limit)
	if err != nil {
		return nil, fmt.Errorf("ExpireShareOrders: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	var out []*SCCResult
	for _, id := range ids {
		r, err := sccCloseByID(ctx, db, id, 0, SCCOrderExpired)
		if errors.Is(err, ErrSCCNoSuchOrder) {
			continue // filled or cancelled since the read
		}
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

// CancelShareOrdersWhere closes every open order matching one owner or one
// book (ownerID or corpID non-zero). It runs on whatever DBTX it is handed so
// a deletion can do it inside its own transaction; it takes no book lock, so
// it is for paths that are retiring the owner or the listing.
func CancelShareOrdersWhere(ctx context.Context, db DBTX, ownerID, corpID int64) ([]*SCCResult, error) {
	q := `SELECT ` + sccOrderCols + ` FROM sccOrders WHERE state = 0 AND `
	arg := ownerID
	if ownerID != 0 {
		q += `ownerID = ?`
	} else {
		q += `corpID = ?`
		arg = corpID
	}
	rows, err := db.QueryContext(ctx, q, arg)
	if err != nil {
		if sccTableMissing(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("CancelShareOrdersWhere: %w", err)
	}
	var os []SCCOrderRow
	for rows.Next() {
		o, err := scanSCCOrder(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		os = append(os, o)
	}
	rows.Close()
	now := sccNow()
	var out []*SCCResult
	for _, o := range os {
		res := newSCCResult(o.CorpID)
		res.OrderID = o.OrderID
		if err := sccCloseOrderTx(ctx, db, res, o, SCCOrderCancelled, now, sccTicker(ctx, db, o.CorpID)); err != nil {
			return out, fmt.Errorf("CancelShareOrdersWhere %d: %w", o.OrderID, err)
		}
		out = append(out, res)
	}
	// Armed stops go with the orders: a retired owner or listing has
	// nothing left for them to fire into.
	if err := cancelShareStopsWhere(ctx, db, ownerID, corpID); err != nil {
		return out, fmt.Errorf("CancelShareOrdersWhere stops: %w", err)
	}
	return out, nil
}

// sccTableMissing reports a 1146 "table doesn't exist": a database the exchange has
// never booted against, where there is nothing to cancel.

// ListShareOrders lists open orders on one book (ownerID 0) or one owner's
// open orders everywhere (corpID 0).
func ListShareOrders(ctx context.Context, db DBTX, corpID, ownerID int64) ([]SCCOrderRow, error) {
	return ListShareOrdersN(ctx, db, corpID, ownerID, 0)
}

// ListShareOrdersN is ListShareOrders with at most limit rows (0 = all), for a page that shows a
// book rather than works on it.
func ListShareOrdersN(ctx context.Context, db DBTX, corpID, ownerID int64, limit int) ([]SCCOrderRow, error) {
	q := `SELECT ` + sccOrderCols + ` FROM sccOrders WHERE state = 0`
	var args []any
	if corpID != 0 {
		q += ` AND corpID = ?`
		args = append(args, corpID)
	}
	if ownerID != 0 {
		q += ` AND ownerID = ?`
		args = append(args, ownerID)
	}
	q += ` ORDER BY corpID, isBuy, price, orderID`
	if limit > 0 {
		q += ` LIMIT ` + strconv.Itoa(limit)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("ListShareOrders: %w", err)
	}
	defer rows.Close()
	var out []SCCOrderRow
	for rows.Next() {
		o, err := scanSCCOrder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func sccTableMissing(err error) bool { return tableMissing(err) }

// ─── retention ─────────────────────────────────────────────────────────────

// SCCTradeRetentionDays is how long raw trades and closed orders are kept.
// Candles are kept forever: one row per listing per day.
const SCCTradeRetentionDays = 30

// SCCDelistedRetentionDays is how long a delisted corporation's history (filings, candles, cost
// basis, reported stakes) is kept after delisting. A listed corporation's history is kept for
// good: its charts and indices read it.
const SCCDelistedRetentionDays = 90

// PurgeSCCDelisted trims what would otherwise grow for ever: the history of corporations
// delisted more than SCCDelistedRetentionDays ago, stake rows that report no stake, cost-basis
// rows that hold nothing and never realised anything, and price alerts that can never fire
// because their stock is no longer listed. A listing that comes back starts its history anew.
func PurgeSCCDelisted(ctx context.Context, db *sql.DB) error {
	cut := sccNow() - SCCDelistedRetentionDays*86400
	gone := `SELECT corpID FROM sccListings WHERE status = ` + strconv.Itoa(SCCListingDelisted) +
		` AND delistedAt > 0 AND delistedAt < ?`
	for _, q := range []string{
		`DELETE FROM sccFilings WHERE corpID IN (` + gone + `)`,
		`DELETE FROM sccCandles WHERE corpID IN (` + gone + `)`,
		`DELETE FROM sccPositions WHERE corpID IN (` + gone + `)`,
		`DELETE FROM sccStakes WHERE corpID IN (` + gone + `)`,
	} {
		if _, err := db.ExecContext(ctx, q, cut); err != nil && !sccTableMissing(err) {
			return fmt.Errorf("PurgeSCCDelisted: %w", err)
		}
	}
	for _, q := range []string{
		// The filing pass reads a missing row as band 0, so a band-0 row says nothing.
		`DELETE FROM sccStakes WHERE band = 0`,
		`DELETE FROM sccPositions WHERE shares = 0 AND cost = 0 AND realized = 0`,
		`DELETE FROM sccAlerts WHERE firedAt = 0 AND corpID NOT IN (SELECT corpID FROM sccListings WHERE status = ` +
			strconv.Itoa(SCCListingListed) + `)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil && !sccTableMissing(err) {
			return fmt.Errorf("PurgeSCCDelisted: %w", err)
		}
	}
	return nil
}

// PurgeSCCHistory drops trades and closed orders past retention.
func PurgeSCCHistory(ctx context.Context, db *sql.DB) (trades, orders int64, err error) {
	cut := sccNow() - SCCTradeRetentionDays*86400
	r, err := db.ExecContext(ctx, `DELETE FROM sccTrades WHERE at < ?`, cut)
	if err != nil {
		return 0, 0, fmt.Errorf("PurgeSCCHistory trades: %w", err)
	}
	trades, _ = r.RowsAffected()
	r, err = db.ExecContext(ctx, `DELETE FROM sccOrders WHERE state <> 0 AND closedAt < ?`, cut)
	if err != nil {
		return trades, 0, fmt.Errorf("PurgeSCCHistory orders: %w", err)
	}
	orders, _ = r.RowsAffected()
	return trades, orders, nil
}
