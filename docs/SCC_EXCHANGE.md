# The SCC Exchange

An open market in player corporations' stock, credited to the **Secure Commerce
Commission** (NPC corporation `1000132`). The RMR client ships a share register,
share vouchers and share-weighted votes but no market; this is the market.

- **Pilots** trade, and CEOs and Directors list their corporations, at the **Stock Exchange
  desk** in the station lobby, run by the station's owner (see "The station desk"). The in-game
  browser's **Exchange** site (`/scc/`) is read-only: the market's health, and a finder for the
  nearest desk. The Commission is the regulator behind the desk: it rates, values, taxes and halts.
- **Admins** run it from ESP → Market → **SCC Exchange** (`/scc`).
- **Bots** (the rolebots module) call the Go engine directly, but invest only at a desk they
  are docked at (see "Bots at the desk"). See the module's CORPS.md in the module's own
  repository, section "The SCC Exchange".

## Files

Paths are inside this module; `mod-rebuild.ps1` overlays `db/`, `esp/` and `main/` onto the server's
`db`, `esp` and `cmd/gurimoon` packages.

| File | What it holds |
|---|---|
| `db/sccengine.go` | Pure code: price-time matching (`SCCMatch`), the ±30% band, fees, the rating scorecard (`SCCScore`), IPO and treasury-ceiling prices |
| `db/sccexchange.go` | The order book, escrow and settlement: `PlaceShareOrder`, cancel, expiry, `BeneficialShareHolders`, positions, candles, retention |
| `db/scclisting.go` | Applications, review, approval, the weekly fee, delisting, and the dials in `server_settings` |
| `db/sccfilings.go` | Fundamentals, hourly filings, chain-linked indices, bulletins and stake/insider disclosures |
| `db/sccboard.go` | The quote board and summary that both UIs read |
| `db/sccevents.go` | Material events: severity, halts, the subscriber bus, the killmail loss/kill windows |
| `db/sccstops.go` | Stop, stop-limit and trailing stop orders, price alerts, the trigger runner |
| `db/sccmacro.go` | Sector climate: incremental daily totals from the live economy, the daily climate, the weekly macro report |
| `db/sccaccount.go` | The retired brokerage accounts: the table, kept, and `HasSCCAccount` |
| `db/sccdeskfind.go` | The desk finder: a system by name, the nearest desks by stargate jumps (`NearestSCCDesks`) |
| `main/sccexchange.go` | Boot, sweeps, SCC letters, the IPO offering, client pushes |
| `main/sccevents.go` | Server-only event sources (towers, ratings, overdue fees), event/stop/alert letters, the stop sweep |
| `esp/sccevents_igb.go` | Halt banner, material-events panel, stop ticket, alerts page, Economic Indicators page |
| `esp/scc.go`, `esp/scc_tmpl.go` | Admin page (the template is a Go string: `ModulePages`) |
| `db/sccseams.go` | The core seams: `ShareMarketInstalled`, `ShareHolderRetireHook`, the world-event subscriber |
| `esp/scc_mod.go` | Admin route and nav, the Galnet site, tile, panel, Scope strip, corporation line and billboard tape |
| `esp/igbexchange.go` | In-game browser pages (read-only) |
| `esp/sccdesks_igb.go` | The desk finder page, and the page the retired action addresses show |
| `esp/sccchart.go` | PNG charts drawn with the standard library |
| `db/sccpreview.go` | An order ticket worked out (`SCCWorkOutOrder`): value, fee, tax, shortfall. Read by the station desk. `SCCSweep`: what an Immediate order meets on the book, `SCCSweepLimit` clips it at the price |
| `db/sccdesk.go` | Shared board reads: the 10-second board memo, fair value and upside, one chart bar a day (`SCCDailyBars`), the movers, the live tape's trade cursor (`SCCTradesSince`), news de-duplication (`SCCDedupeNews`), the service bit |
| `db/sccmemo.go` | The shared memos behind every polled read: the dials (`SCCRulesCached`, `SCCConfigCached`, `SCCEnabledCached`), the headline numbers (`SCCSummaryCached`), the index series (`SCCIndexSeriesCached`), and the memo type the board memo uses (see "Load and growth") |
| `db/sccoperator.go` | The desk's operator (the station owner) and the pilot's standing-based broker fee (`SCCDeskOperator`) |
| `db/sccwatch.go` | The desk's watchlist (`sccWatch`) |
| `main/sccstation.go` | The station desk's `sccExchange` RPC service |
| `main/sccstation_listing.go` | The desk's Listing tab: `GetListing`, `ApplyListing` |
| `main/sccstation_clientpy.go` | The station desk's client patch (Python 2.3 in a Go raw string) |

## How a trade works

A corporation's stock is a count of fungible shares per holder in `crpcharshares`.
A trade moves a count from one row to another and ISK the other way. The
corporation's own wallet moves only when its **treasury** is a party: that is the
primary market, where the corporation raises money.

- **Matching.** An incoming order fills against the best opposite price first, and
  the oldest order at that price first. Each fill settles at the **resting** order's
  price. A buyer whose limit was higher is refunded the difference immediately, so
  a buy order's escrow is always `qtyOpen × price`. An order never trades with its
  own owner.
- **Escrow.** A buy debits its ISK at placement (refType 42). A sell moves its
  shares to the **SCC Central Depository**, holder `1000132` in `crpcharshares`.
  The register still adds up to `corporation.shares`. Cancel and expiry return
  whatever is still escrowed.
- **One transaction per placement.** The broker fee, the escrow, every fill, the
  trade rows, the day's candle and the order row commit together. A per-corporation
  mutex plus `SELECT … FOR UPDATE` on the listing row serialise each book. The
  listing row is read without a JOIN: a `FOR UPDATE` that joined `corporation`
  would also lock the row that every wallet move of that corporation needs.
- **Fees are a sink.** The broker fee is charged on order value at placement
  (refType 46). An Immediate order (no duration: a market order, or any order with
  `ExpiryDays` 0) pays it after matching, and only on the value that filled, so one that finds
  nobody pays nothing (`SCCOrderFigures.FeeOnFill`; the preview's `Fee` is the most it can be).
  The rate is `scc.brokerFee` (0.5%) from the browser and the bots, and at the station desk
  that rate times the pilot's standing factor toward the station's owner (see "The station
  desk"). The transaction tax is 0.75% of a seller's proceeds (refType 54). Nobody is credited
  with either. The journal names the SCC as counterparty, or the desk's operator for a desk
  order's broker fee (`SCCPlaceRequest.FeeBy`).
- **Market orders** are limits at the band edge, immediate-or-cancel.
- **The price band** refuses any order more than ±30% from the prior daily close
  (or from the IPO price before the first close).

## Who owns shares on sale

Shares in the depository still belong to the seller:

- `BeneficialShareHolders` (core, `db/corpshares.go`) replaces the depository row with each seller's escrowed
  shares. Every dividend path pays through it: the corp window's Dividends button
  and the module's `corpdividend.go`.
- `ShareVoteWeight` adds a voter's open asks.
- `ReturnSharesToIssuers` (deleting a character, a corporation or a bot) cancels
  the holder's orders first. When the holder is a corporation, it also cancels
  every order on that corporation's book and delists it.

## Listing

1. **Application.** A CEO or Director applies with a sector (Mining, Industry,
   Commerce, Security, Logistics, Research) and pays the listing fee. They
   apply on the **Listing** tab of any station's Stock Exchange desk, where the
   game's own records say who is CEO or Director: nothing is typed in to prove
   it, and the tab shows the Apply row to no one else. A bot CEO applies from its think, filing
   under its corporation's leading tag (research → Research, trade → Commerce,
   hauling → Logistics, …) and falling back to its directive only when no tag
   names a sector. A listed bot corporation whose leading tag moves to another
   sector refiles there (`ReclassifySCCListing`: no fee, no review, and the
   chain-linked indices move by neither side). Sector index IDs are positions in
   `SCCSectors` and are stored, so a new sector is appended, never inserted.
2. **Thresholds.** The corporation must be at least `scc.minAgeDays` old (1), have
   at least `scc.minMembers` pilots (3), and have an assessed NAV of at least
   `scc.minNAV` (1M). The first defaults (50M NAV, 25M fee) listed none of the
   48 live bot corporations, whose median NAV is about 1M. Its pilots' average
   security status (`character_.securityRating` over members with an account,
   the same pilots the member count reads) must be above `scc.minAvgSec` (-5.0):
   at -5.0 or below it cannot list. `SCCListingChecks` is the one list of these
   requirements, which the desk shows row by row.
3. **Review.** The `scc-review` sweep reviews each application after
   `scc.reviewMinutes` (10). The admin page's **Approve now** skips the wait, and
   can also skip the thresholds.
4. **Approval.** The IPO price is `book + ½·(fair − book)`, where fair adds 16
   weeks of earnings to book value. The treasury puts up to 10% of the issue on
   the book at that price for 7 days. The CEO gets the SCC's letter, and an IPO
   bulletin runs in the client's news ticker.
5. **Rejection.** The fee is refunded and the CEO gets a letter listing what was
   missing.
6. **Maintenance.** A listed corporation pays `scc.weeklyFee` (50k) each week. If
   the fee is still unpaid `scc.graceDays` (3) after it fell due, the corporation
   is delisted. So is one whose NAV has been at or below zero for seven
   consecutive filings.
   **The security floor** is checked by the hourly filing pass (`sccSecGrace`).
   The first pass that finds a listed corporation's average at or below
   `scc.minAvgSec` stamps `sccListings.secLowSince` and writes the CEO that it
   has 24 hours (`SCCSecGraceSeconds`). A pass that finds it back above the floor
   clears the stamp. A pass at least 24 hours after the stamp delists it, so the
   delisting lands within the hour after the grace runs out. Like a bar, the
   floor is not waived by the admin's relaxed review.
7. **Delisting** cancels and refunds every order. The register is untouched:
   delisting ends the market, not the ownership.
8. **Barred corporations.** `evedb.SCCBarredHook` names a standing bar. It is
   not a threshold, so it applies at application and at review, including the
   admin's relaxed review. A listed corporation that becomes barred is delisted
   by the next filing pass, and the CEO is told why in a letter. The
   rolebots module installs the hook and bars any corporation whose
   `rolebot_corps.tags` include `outlaw` (piracy) or `cartelindustry`. Tags are
   the corporation's declared business, so a retag lifts the bar or imposes
   it. Human player corporations carry no tags, so nothing bars them. NPC
   corporations, pirate factions included, were never listable.

## Filings, ratings, indices

Every hour (`scc-filings`) the SCC files one row per listed corporation per day in
`sccFilings`. The figures are:

- NAV: wallet plus office stock at 70% of its value, minus unpaid bills.
- Book value and EPS per share.
- 28-day operating earnings, which leave out donations, shares, withdrawals,
  dividends, escrow and SCC fees.
- Dividends, pilots, ISK destroyed and lost, delivered industry jobs, offices,
  outposts, online towers and wars.
- Insider net selling.
- Price, market cap, and the SCC rating (AAA to D).

For managed corporations, the rolebots module supplies NAV and weekly earnings
through `SCCFundamentalsHook`.

The same pass makes yesterday's close the band reference and recomputes the
indices:

- **Composite** (index 0) and one index per sector (1–5). Each starts at 1000.
- Indices are **chain-linked**: today's value is yesterday's value times the cap
  growth of the listings present on both days. A new listing or a delisting never
  moves an index by itself.

**Bulletins** (`sccBulletins`, kept 90 days) are filed for:

- IPOs, applications, dividends, rating moves and delistings.
- Beneficial-ownership reports when a holder crosses 5/10/15/20% of the float, in
  either direction.
- Insider filings for any trade by the CEO or a Director.

They stay on the Exchange pages. They do **not** post news articles by default:
`scc.newsPerDay` (0) is how many of the biggest may also become `eve_news` articles a day,
and it is off because SCC traffic drowned the real news.

## Material events and halts

Without material events a stock would move only on the hourly filing and each
investor's weekly opinion. Nothing that happened in the world reached a price in the
hour it happened. A **material event** is the SCC's disclosure that something
did. Every event carries a **severity** in −1..1, the Commission's assessment
of how much it matters. It is not a price target: the bots turn it into a
decaying shock on their valuations, and the pages draw it.

| Kind | Source | Severity |
|---|---|---|
| `loss` | `RecordKillmail` → `SCCNoteKillmail`, an hour's window | −ISK lost / scale, filed per step crossed (2/5/10/20/40% of scale) |
| `kill` | the same, attacker side, **Security sector only** | +ISK destroyed / scale, capped at +0.25 |
| `war-against` / `war-declared` / `war-ended` | `InsertWar` / `FinishWar` (an alliance party fans out to its listed corps) | −0.25 / −0.10 (Security +0.10) / +0.15 |
| `pos-reinforced` / `pos-destroyed` / `pos-dark` / `pos-online` | `SubscribeStarbaseEvents` | −0.15 / −0.30 / −0.10 / +0.05 |
| `outpost` | `commissionOutpost` | +0.60 |
| `ceo-change` | `SetCorpCEO` | −0.20 |
| `rating` | the filing pass's rating moves | ±0.10 a notch, capped at 0.40 |
| `dividend` | `SCCDividendBulletin` | +0.10 |
| `fee-overdue` / `evicted` | the fee sweep / the office eviction | −0.25 / −0.15 |

**Scale** (`SCCEventScale`) is the largest of NAV, market cap, a typical week of
the same thing (28-day losses or kills ÷ 4), and 10 × `scc.minNAV`. The floor
matters: the median listed corporation is worth about 1M while its members fly
hulls worth tens of millions, and a member losing a frigate is not the end of a
corporation. A combat outfit that loses ships daily has priced that in.

**Halts.** An event of severity at least `scc.haltSeverity` (0.5) halts the
stock for `scc.haltMinutes` × |severity| minutes, clamped to 5–30. During a halt
nothing can be placed (`ErrSCCHalted`), stops do not fire, and **cancels still
go through**, so a resting order on a stale price can be withdrawn before the
reopening. A stock is not halted again by an event inside
`scc.haltCooldownMinutes` (60). Without the cooldown, a pirate killing one
hauler every ten minutes could keep a stock frozen indefinitely. The admin page
can halt and resume by hand (`SetSCCHalt`, which is not an event).

**The seam.** `EmitSCCEvent` is always best effort. It runs after the source's
own commit and off its path (`GoEmitSCCEvent`). It files the `sccEvents` row and
an `event` bulletin; the gravest also reach the news ticker, still capped by
`scc.newsPerDay`. `SubscribeSCCEvents` delivers each event on its own goroutine
behind a recover, the same shape as the starbase lifecycle events. Two
subscribers exist: the server writes every pilot who opened a brokerage account
before they were retired and owns the stock (once per stock per 6 h), and the rolebots module
reacts to it. `SCCEventShock` is Σ severity·e^(−age/3 days) over two weeks: the
number every bot valuation reads.

## Stops and alerts

A **stop** waits off the book until the last trade crosses its trigger, then
becomes an order. There are three kinds:

- **Stop**: at best, meaning the band edge, immediate-or-cancel.
- **Stop-limit**: a one-day limit, pulled inside today's band.
- **Trailing stop**: the trigger follows the price at a fixed distance and never
  moves back. The runner ratchets it in SQL.

**Nothing is escrowed and no fee is charged while a stop is armed**, as a broker
holds one. The broker fee and escrow come when it fires, because firing *is* a
`PlaceShareOrder`. A stop whose shares were sold meanwhile, or whose wallet is
short, closes as failed and says why. Armed stops hold nothing, so every
conservation invariant of the book is untouched.

**The runner** (`sccStopKick`) is single-flight per listing. Every placement
that traded kicks it after its commit, as a goroutine that waits for the book
lock. Run synchronously there, it would deadlock: a fired stop places on the
same book. A kick during a run makes
the run go round again. A pass that fired anything looks again, because its own
sales moved the price; that is how a sell-off cascades. The day's price band is
the floor. A one-minute sweep (`scc-stops`) expires stops and kicks any listing
with something armed, in case a trade's kick was lost.

**Alerts** use the same trigger, with an SCC letter instead of an order. Each is
sent once; there are 10 per pilot. Stops, failed stops and fired alerts all
write to the owner, stops only to the old account holders: bots never had accounts.

**Pilots no longer arm stops or set alerts.** Both were browser pages, retired
with the browser's trading. Pilots' armed stops and alerts run until they fire or
expire, and the desk's Portfolio tab lists the stops. Bots still arm stops.

`ListShareOrders`-style retirements carry the stops with them:
`CancelShareOrdersWhere`, `ReturnSharesToIssuers` and `DelistCorp` all disarm
them.

## Sector climate

Each sector has a **climate** in −1..1, read from the economy the server
actually runs (`db/sccmacro.go`):

| Sector | Inputs |
|---|---|
| Mining | ore traded value; the NPC refineries' ore bid index |
| Industry | manufacturing installs; mineral bid index (inverted: cheap inputs are good news) |
| Commerce | all market turnover |
| Security | ISK destroyed; wars under way |
| Logistics | trade-goods turnover |
| Research | research/copy installs; research agreements; patents won |

**Per input:**

- The component is 1.25 × ln(7-day average ÷ the 28 days before it), clamped
  to ±1. On a log scale a doubling and a halving weigh the same.
- A sector's climate is the mean of the inputs that have history.
- An input without history is left out, so it reads "no history" rather than
  zero.

**No large scan.** `market_transactions` has no date index and the bots make it
big. Every source is therefore read forward by primary key from a stored cursor
(`sccMacroCursor`), at most 4 × 50k rows a pass, and summed into
`sccMacroDaily`. Snapshot inputs (wars, agreements, bid indices) are written as
today's value.

**Timing.**

- Accumulation runs on every filing pass.
- The climate is fixed **once a day**, and only once every source has caught
  up, so a day is never set on half the data.
- The first passes after an upgrade catch up on history, so the first day may
  come late.
- The first month is noisy because the 28-day window still covers the server's
  ramp-up.

**Outputs.** A weekly **SCC Macro Report** bulletin names the strongest and
weakest sector. The bots fold climate into every valuation, and CEOs list into a
hot sector.

## Brokerage keys (retired)

The browser once traded on a mailed brokerage key, because its `eve.charID`
header is forgeable. The browser no longer trades, so there are no keys. The
`sccAccounts` table stays: the server keeps every `scc*` table, and an older
build reads it. Its rows still mark who takes material-event and stop letters.

## The in-game pages

| Route | Content |
|---|---|
| `/scc/` | The floor: composite chart beside the movers, the sector strip, charts for the 4 most active listings, latest disclosures beside the most valuable companies |
| `/scc/listings` | The full board with corp logos; `?sort=cap|chg|yield|pe|vol|upside` and `?view=charts` (the two-across chart grid) |
| `/scc/sector?id=N` | One sector: its index chart and member companies (no id: every sector) |
| `/scc/disclosures` | Every Commission bulletin, paged, filterable by `?t=TICKER` |
| `/scc/stock?t=TICK` | Quote, chart (1w/1m/3m/1y), depth as `|` bars, last trades, the SCC filing with 28-day deltas, owners above 5%, notices |
| `/scc/desks?system=NAME` | The desk finder: the 10 nearest Stock Exchange desks by stargate jumps from a system (default: the pilot's own), with each system's security. Desks whose owners turn the pilot away are left out; a near-miss name lists suggestions |
| `/scc/tape` | The live tape: every listing, stepping one quote along every 2 seconds, with the whole board below it |
| `/scc/macro` | Economic Indicators: each sector's climate, its inputs, a 90-day chart |
| `/scc/account`, `/scc/order`, `/scc/cancel`, `/scc/listing`, `/scc/alert`, `/scc/cancelstop` | Retired: each says trading and listing moved to the station desks, links the finder, and changes nothing |

The stock page opens on a **TRADING HALTED** banner while halted, and carries:

- A line pointing at the desk finder where the Buy and Sell links were.
- A coarse "resting stops" line under the order book: shares behind sell stops
  and the nearest trigger. A real exchange hides this; here it is a readable
  game signal.
- A material events panel with each event's weight bar.
- Event markers on the chart.

Halted listings read HALT on the board and on the tape. Disclosures filter by
kind (`?k=`).

The Exchange is its own site on Galnet: canonical paths are `/scc/...`, and
every old `/ig/scc/...` address is served as an alias, because old letters carry them.
Every page opens with the same **masthead**: the Commission's name, the exchange clock, the SCC
Composite, and a band of the quote tape, then the Exchange menu (Floor · Listings · Sectors ·
Disclosures · Live Tape · Find a Desk). Only the floor and
the live tape auto-refresh. The pages are written for a citizen of New Eden: no
mention of bots, settings or servers, and the price band is called "today's trading limits".

**Fair value** is the Commission's projection for a stock: book value plus sixteen weeks of
earnings, discounted by its rating's risk (the neutral investor's valuation). It appears on the
tape, as columns on the board ("Fair value", "Upside"), and in the stock page's quote strip.

### The quote tape

The in-game browser cannot animate anything. Its renderer has no `<marquee>` and no scripting, an
animated GIF is loaded as its first frame (`photosvc` converts it to a PNG), and there are no
frames. It does honour the `Refresh:` header, with a one-second minimum. So the tape **steps**:

- The masthead band on every page shows six quotes. It starts further along the board on every
  20-second window, and the Exchange Floor reloads every 20 seconds.
- `/scc/tape` reloads every 2 seconds and advances one quote per load, which reads as a crawl.
  The board is memoised for 10 seconds so a room full of watchers costs nothing.

With no CSS, the tape's look comes from what the renderer honours. Each quote is its own cell,
tinted green or red by the day's move, with a direction arrow beside the ticker. The arrow is
an 11×10 PNG from `/scc/arrow?d=up|down|flat&bg=rrggbb`, painted on the background of the
cell it sits in rather than left transparent. Each band opens on a solid gold "bug" reading
SCC TAPE, or SCC LIVE on the live tape.

**Palette.** The pages use CONCORD's register: graphite panels and silver type. The SCC's own
yellow and silver look like a toy when used as fills, so the gold appears in only two places:
the tape's bug and the company-news markers on the charts. Everywhere else, colour means
direction.

- A chart's price line, the tint under it and its end dot are green or red. The colour depends
  on where the range closes against where it opened, and a dotted line marks the open.
- Each volume bar takes the colour of its own period's move.
- The admin theme gets the same `Up`/`Down` fields in its own palette.

The **billboards in space** are the one place the tape truly scrolls. Their ticker is a
2048×16 px texture the client pans, drawn from `/mb/news-headlines.asp` in an 8×13 bitmap font
(about 256 ASCII characters across all headlines). `SCCBillboardCaptions` puts four quotes there
first, ahead of the news, and rotates through the board one minute at a time to match the
billboards' refresh.

**EVE-HTML rules** apply on every page:

- GET forms only.
- No form inside a `<td>`.
- Tooltips use `alt=`.
- Charts are PNGs with no text in them, because the standard library has no fonts;
  every label is in the surrounding HTML.

## The station desk

The RMR client still carries a station service CCP cut: bit **256**,
`const.stationServiceStockExchange`, "Stock Exchange" in `staServices`, with its lobby art at
`icons32` cell 3 (`32_3`). The module puts the button back. The station desk is the pilots' own
front end for the everyday loop: find a stock, buy or sell it, watch how you are doing. The
browser keeps the deep pages, and the panel links to them.

**Where.** Stock data grants the bit to 15 of 51 station operations, 1,607 of 5,042 stations:
Bureau, Factory, Development Studio, Depository, Bureau Offices, Tribunal, Retail Center,
Information Center, Academy, Archives, Accounting, Law School, Vault, Publisher and Treasury.
The module changes no station data. Admins move the service per station in ESP (`/station/<id>`),
and the station's own access rules (`DoStandingCheckForStationService`) apply to the button.

**Who runs it.** The panel is branded "Stock Exchange", not SCC. The station's owner runs the
desk; the Secure Commerce Commission stays the regulator behind it (ratings, fair value, the
sales tax, the depository, halts, letters). `SCCDeskOperator` (`db/sccoperator.go`) reads the
owner and the pilot's standing, and the top of the panel says so, the way reprocessing names
the station's take:

- **NPC owner.** Broker fee = `scc.brokerFee` × `2^(-2 × (0.7 × faction + 0.3 × corp) / 10)`,
  the market's own curve (`BrokerStandingFactor`, the client's `marketsvc.BrokersFee`), from the
  pilot's raw standings toward the owner's faction and the owner. 0 standing pays the base
  (0.5%), +10 a quarter of it (0.125%), −10 four times it (2%).
- **Player owner** (an outpost): the same curve with the owner's declared standing toward the
  pilot (`OwnerStandingToward`) as both terms; +10 for the owner's own members.
- **Unknown owner:** the base rate. The rate is capped at 20%.
- The strip also says what one more point of standing would make the fee.
- The fee is still a sink. Its journal row names the operator as counterparty.
- The browser has no station, so it pays the flat `scc.brokerFee`. Bots pay the desk's fee when
  they trade at one, and the flat fee on the paths they run from anywhere ("Bots at the desk").

**The panel**, a lobby service panel like the Paintshop's:

- **Operator strip:** who runs the desk, the pilot's fee (green below the base, red above),
  the sales tax, and why.
- **The live tape:** a dark band under the strip where every trade scrolls past, right to
  left, as `TICKER qty @ price move` (`GetLive`, `SCCTradesSince`). Between trades it cycles the
  board's quotes, so it never stands still. A row whose stock just traded shows its price
  brightened for a few seconds.
- **Movers cards:** Top gainers, Top losers and Most active, three tinted cards of three stocks
  each with the corporation's logo, one click to the stock (`SCCBoardMovers`).
- **The tree** on the left, each stock with its corporation's logo (`listentry` `Corporation`):
  a search box, then **Watchlist**, **My shares** and each sector,
  each a group the pilot opens and closes (the open state lives in the panel; `listentry.Group`
  would keep it in settings). Sectors list their stocks by today's move. Right-click for Buy,
  Sell, the watchlist, the stock page and the corporation's own menu.
- **The stock card:** the corporation's logo, ticker, name and Commission rating, the price and
  today's move, the fair value and its upside, and **Buy**, **Sell** and **Watch**. Buy and Sell
  open the Order tab on that side.
- Four tabs:
  - **Overview:** on the left, who is selling and buying and at what, today's limits, the
    pilot's free shares and wallet, sellers and buyers seven levels deep, and the last trades.
    On the right, a framed **news box** with two toggles: **This company** (its last 30 days of
    disclosures, coloured by severity) and **Exchange wire** (every listing's bulletins, newest
    first; click one for the stock). Repeats of one line on one day show once with a count
    (`SCCDedupeNews`).
  - **Chart:** drawn in the client by ChartDirector, the library behind the market's own
    Price History (`ui/shared/market/pricehistorychart.py`, `bin/chartdir.dll`). It shows
    candles, 5- and 20-day averages, volume coloured by the day's move, a dashed fair-value line,
    today's trading limits as a shaded band, and gold marks on company-news days. Ranges are a
    week, a month, three months and a year.
  - **Order:** the market's own pipeline, not a copy of its window: **Side**, **Price per
    share** (filled in at the best seller for a buy or the best buyer for a sell, with Best,
    −1% and +1%), the best seller and buyer, **Shares** (+1, +10, +100, Max) and **Duration**
    (Immediate, Day, 3 Days, Week, Month). Below them the broker's fee, the sales tax and the
    **Total** that leaves or reaches the wallet, in red or green. A **What happens** box beside
    the form says how many shares fill now and at what average (`SCCSweep` clipped at the price
    by `SCCSweepLimit`, best first, leaving out the pilot's own orders), what waits and for how
    long, and what standing saved or cost. The preview runs by itself a moment after the ticket
    changes (`SCCWorkOutOrder` at the operator's rate: the same figures and checks), and **Place**
    sends only the ticket it previewed, through `PlaceShareOrder`. Immediate pays its fee only
    on what fills. Stop and trailing orders link to the browser ticket.
  - **Portfolio:** a scoreboard (what the shares are worth, today's swing against the prior
    close, all-time gain or loss, the best and worst holding, trades this week), then the
    pilot's figures (the same arithmetic as My Brokerage), shares held, orders waiting to be
    filled (cancel here), automatic orders (read-only), and recent trades.
- The footer opens the floor, listings, disclosures, economic indicators, live tape, price alerts
  and the listing page in the browser.

**Fitting the screen.** No text in the panel has a fixed width. A paragraph is a label aligned to
the top of its box, which the client lays out at the box's width and again when the box changes
(the info window does the same). Every half second the panel measures itself (`Fit`): the list
column is 372 pixels wide, or 300 below 1,060; the Overview's books take at most 540 and leave
the news box 40% (260 at least); the Order form sits beside its explanation, or above it when
the two do not fit side by side; the footer's links wrap onto a second row; and the operator
strip, the facts and the scoreboard grow to the lines they wrap to.

**Identity.** The RPC session is the pilot's identity, which is stronger proof than the
browser's forgeable `eve.charID` header, so the desk asks for nothing. It is the only place to
trade or list: the browser is read-only. The footer's browser links open only the read-only pages
(floor, listings, disclosures, indicators, tape), and the stock card's "Open the stock page" opens
the company's page.

**Listing tab** (`main/sccstation_listing.go`). Shows the pilot's corporation: its listing status
(with the security-floor deadline when its clock is running), each requirement from
`SCCListingChecks` with what it needs and what the corporation has, and a note. The CEO or a
Director (`SCCCanManageListing`, from the game's records) of an eligible, unlisted corporation
gets a sector combo and **Apply and pay**, then **Confirm** or **Back**. Anyone else sees only the
status and the requirements. `ApplyListing` checks the role again and files through
`ApplyForListing`.

**RPC** (`main/sccstation.go`, service `sccExchange`): `GetBoard`, `GetStock`, `GetChart`,
`GetPortfolio`, `Preview`, `Place`, `Cancel`, `Watch`, `GetLive`, `GetWire`, `GetListing`,
`ApplyListing` and `ClientError`.
`Preview` and `Place` take `(corpID, isBuy, qty, price, days)`; days 0 is Immediate. `GetLive`
takes the last trade id the panel has seen and `wantQuotes`, and answers the newer trades and a
cursor, plus the board's quotes when asked for (the panel asks every 12 seconds). The first call
(id 0) answers only the cursor and the quotes: the tape starts from now. A panel from an older
patch sends no `wantQuotes` and gets the quotes on the old rule. `GetBoard` also carries
`livePollMs` and `boardPollMs`, the poll rates the panel uses. `GetWire` is the exchange-wide news. Every answer is a dict with `ok` and `reason`, so a refusal reads as a line in the panel.
Each call checks that:

- the exchange is up and `scc.enabled`;
- the pilot is docked at a station with bit 256;
- the station's access rules allow the pilot.

**Watchlist.** Up to `SCCWatchMax` (50) stars per pilot, in `sccWatch`. A deleted pilot's stars,
and a closed corporation in anyone's list, go with `sccRetireHolder`.

**Refresh.** The live tape polls `GetLive` every 3 seconds; the board, the operator strip, the
movers, the open stock's quote and the wire reload every 12 seconds while the panel is open and
the pilot is docked at the same station. Both rates are the server's (`scc.deskLiveMs`,
`scc.deskBoardMs`, sent in `GetBoard`), so an admin can slow every open desk at once. They read the
10-second board memo the live tape shares (`SCCBoardCached`). The pilot's own figures reload on
the `OnAccountChange` and `OnShareChange` pushes the exchange already sends. The poll stops itself
on undock, when the panel closes, or at another station. A server that does not answer is asked
less often, up to once a minute, until it does.

**Keeping the panel light.** The panel sits open for long stretches, so its steady cost is kept
small:

- The tape's items sit on one strip, and only the strip moves, 20 times a second by the time that
  passed (33 pixels a second). A slow frame does not slow the crawl.
- A label's text is set only when it changes (`SetText`): setting it lays the label out again.
- The tree reloads for the tape's trades at most every 6 seconds, and only when a row it shows
  changed. A click, a search or a group opened still reloads it at once. A price the tape set is
  kept over the board memo's older one.
- `Fit` lays the paragraphs out again only when the panel's width moved or a tab was shown, with a
  pass every five seconds as a backstop.
- The Overview's books, trades and news are filled only while the Overview shows.
- The lobby button answers at once; the panel asks the server for the board from a tasklet.
- A new panel stops any older one still running, and a repeated error reaches the server log
  once a minute, not once a tick.

**The lobby sound.** `_LoadSvc` plays `LoadSvc_<service>In/Out`, and `eveMessages` has no row for
this service, so a missing key would open an error box. The patch copies the market's two rows
into the client's in-memory message table.

### Installing and removing the station desk

The desk is part of the module. It registers through nil-by-default seams (`moduleServices`,
`character.RegisterModuleClientPatch`) and leaves nothing behind:

- **On the client** it is code in memory for the session, pushed at the character list. It writes
  no settings: the tab group has no group id, the lists have no scroll id, the tree keeps its
  open groups in the panel, and nothing goes in `settings.user`. The sound alias lives only in
  the in-memory message table. A client restart against a server without the module is the
  stock client.
- **On the server** it adds one table, `sccWatch` (the watchlist), and no `server_settings` key,
  no `eveMessages` row and no station data.
- **Desk off, exchange on:** `server_settings` `clientPatches.sccexchange = 0`, the core's
  per-patch switch. The browser exchange keeps working.
- **Module out** (`.disabled` or the folder deleted): no button, and no `sccExchange` service. A
  client still running the patch from before reads "The Stock Exchange desk is closed."

### Bots at the desk

The rolebots module keeps its investors to the same gate as a pilot. `SCCDeskRefusal`
(`db/sccdesk.go`) is the station half of `sccDeskOpen`: `ErrSCCNoDesk` without bit 256, else the
station's access-rule text, else nothing. `SCCDeskStations` lists every station with the service,
for the bots' route planning. With them:

- **Portfolio reviews** run only while the bot is docked at a desk that lets it in. Every order
  passes `FeeBy`/`FeeRate` from `SCCDeskOperator` for that pilot and station. Any bot docked at a
  desk reviews there when a review is due. A trader whose review is late flies to the nearest
  desk as a trade errand.
- **Corporations as investors.** A trade-tagged bot corporation invests corporate ISK in other
  listings. Its orders are placed with `OwnerID` = the corporation and `Source = SCCSourceBot` by
  a trader member who flies to the corporation's office at a desk. The fee is set by that pilot's
  standing and paid from the corporation's wallet.
- **Treasury orders** (`SCCSourceTreasury`) are placed only while the issuer holds an office at a
  desk station. Bot CEOs rent one for it.
- **Flat fee, from anywhere:** makers, news reactions, a member's buy of its own corporation, and
  a broke pilot's sale.

These are bot behaviour, not exchange rules. The engine and the player front ends do not check
offices.

## Admin page (`/scc`)

- Summary, the board, and the indices.
- The application queue, with **Approve now** (optionally skipping the thresholds)
  and **Reject**.
- **List a corporation**: files an application without the fee and reviews it
  immediately.
- A per-listing drill-down: chart with the treasury corridor, depth, trades,
  filing, largest owners, and open orders with **Cancel**. Also **Delist**.
- Every dial, run filings now, purge old trades.
- Bot participation, from the module's stats hook.
- Bulletins.

## Settings (`server_settings`)

| Key | Default | Meaning |
|---|---|---|
| `scc.enabled` | 1 | Closed: no new applications or reviews, and the in-game pages say so |
| `scc.botsEnabled` | 1 | Turns the rolebots investors, makers and listing CEOs off |
| `scc.botMakers` | 40 | Market-maker cap |
| `scc.brokerFee` | 0.005 | Fraction of order value; the base the station desk scales by standing |
| `scc.txTax` | 0.0075 | Fraction of a seller's proceeds |
| `scc.bandPct` | 0.30 | Price protection band |
| `scc.listingFee` / `scc.weeklyFee` | 250k / 50k | ISK |
| `scc.graceDays` | 3 | Days before an unpaid weekly fee delists |
| `scc.reviewMinutes` | 10 | Review period |
| `scc.minAgeDays` / `scc.minMembers` / `scc.minNAV` | 1 / 3 / 1M | Listing thresholds |
| `scc.minAvgSec` | -5 | Security floor: pilots averaging this or lower cannot list, and a listed corporation there for 24 h is delisted |
| `scc.newsPerDay` | 0 | Bulletins that may also run in the news ticker each day |
| `scc.eventsEnabled` | 1 | Material events are filed |
| `scc.eventMinSeverity` | 0.05 | Lighter events are not filed |
| `scc.haltSeverity` | 0.5 | Events at least this heavy halt (above 1 = never) |
| `scc.haltMinutes` | 20 | Halt length at severity 1 (scaled; 5–30 min) |
| `scc.haltCooldownMinutes` | 60 | No second event halt inside this |
| `scc.stopsEnabled` | 1 | New stops accepted (armed ones keep firing) |
| `scc.maxStopsPerOwner` | 20 | Armed stops per owner |
| `scc.maxOrdersPerOwner` | 200 | Orders one owner may have waiting at once; Immediate, market-maker and treasury orders are not counted (0 = no cap) |
| `scc.deskLiveMs` | 3000 | How often every open station desk polls the live tape (1000–60000) |
| `scc.deskBoardMs` | 12000 | How often every open station desk reloads the board and the open stock (3000–600000) |
| `scc.bootstrapped` | (set once) | Written when the module first sees the exchange |

## Tables

All `scc*` tables are InnoDB with no foreign keys; child rows are deleted
explicitly.

| Table | Contents |
|---|---|
| `sccListings` | One row per corporation that has ever applied |
| `sccOrders` | Open orders; closed ones are kept 30 days |
| `sccTrades` | Fills, kept 30 days |
| `sccCandles` | One row per listing per day, kept while listed and 90 days after delisting |
| `sccPositions` | Exchange cost basis for the profit/loss column; rows that hold and realised nothing are dropped, and a delisting's go 90 days after it |
| `sccFilings` | One row per listing per day, kept while listed and 90 days after delisting |
| `sccIndex` | One row per index per day |
| `sccBulletins` | Notices, kept 90 days |
| `sccStakes` | The last reported ownership band per holder; band 0 is not kept (no row reads as 0) |
| `sccAccounts` | The retired brokerage accounts: kept, and still marks who takes event and stop letters |
| `sccEvents` | Material events, kept 90 days |
| `sccStops` | Stops; closed ones kept 30 days |
| `sccAlerts` | Price alerts; fired ones kept 30 days, unfired ones go with their stock's listing or their owner |
| `sccMacroCursor` | Each macro source's read position |
| `sccMacroDaily` | Daily totals and snapshots per metric |
| `sccClimate` | One row per sector per day |
| `sccWatch` | The station desk's watchlist: one row per pilot per starred stock |

`sccListings` gained `haltUntil`, `haltReason` and `lastHaltAt`. `sccAlterDDL`
adds them to an existing table at boot, and with them the indexes the board, the charts, the
sweeps and the purges read by (`day` on candles and filings, `closedAt` on orders, expiry and
trigger times on stops, `firedAt` on alerts, `kind` on bulletins). A new install creates them
with the tables. The hourly purge (`sccFees`) runs `PurgeSCCDelisted` after the other retention
passes (`SCCDelistedRetentionDays`).

## Not built (growth paths)

These are listed in order of value per unit of overhead (events, stops and
climate are built):

- Results days: weekly earnings reports against an SCC consensus.
- Ex-dividend dates.
- An opening auction and IPO book-building.
- Corporate bonds rated by the SCC.
- An index fund.
- Share lending and short selling (high overhead: these bring new failure modes).
- CONCORD insider enforcement.
- Takeovers: the SCC never enacts a `voteCEO` case, by decision.

## Valuation and treasury pricing

Code: `db/sccengine.go`.

- **Fair value** is `(book per share + weekly EPS x horizon) x (1 - risk)`, never negative. Profits
  project over the investor's whole horizon. Losses project over at most `SCCLossHorizonWeeks`
  (4): losses already come out of book value as they happen, and projecting a full horizon of a
  bot corporation's weekly losses prices nearly every stock at a fraction of book, so only loyal
  members would buy. The tape's own fair value is the neutral investor's 16 week horizon.
- **Treasury ceiling** (`SCCTreasuryCeiling`) is the 7-day VWAP plus the CEO's premium, never
  below book x 1.05. The premium is capped at `SCCTreasuryPremiumMax` (10%). The desk's premium
  climbs every week the stock sells, which suits a desk that sets the price. On an exchange the
  VWAP already carries the market's view, and an uncapped premium compounding on it ratchets
  every listing onto its own ceiling, 20-40% over consensus in the simulation harness.

## Load and growth

The exchange is built so that its cost stays flat as pilots arrive and its tables stop growing
where nothing reads them:

- **Shared reads.** Every polled path (the station desk, every in-game page's masthead, the live
  tape page, the Galnet panel) reads the board, the headline numbers, the index series and the
  dials through one memo each (`db/sccmemo.go`), not a query per pilot. A stale memo is served
  while one goroutine refreshes it, off any caller's context, so no request waits behind another
  and a reload that gives up does not fail it for everyone. A failed refresh keeps the last value
  and is not retried for two seconds. The admin page's Save forgets the dials, so a change applies
  at once. The rule for new code: a polled path queries only the asking pilot's own data.
- **Per-pilot memos.** The desk's gate (20 s, only when it lets the pilot in) and the operator and
  fee (60 s) are remembered per pilot and station, at most 4096 of each.
- **Bounded caches.** The chart cache keeps at most `sccChartCacheMax` pictures, builds each one
  once however many browsers ask at the same moment, keeps no empty picture, and answers a chart
  for a corporation with no listing with a 404 without drawing. Per-corporation memos (shocks,
  combat windows) sweep their expired entries once they pass 256.
- **Background work.** Exchange results reach the observer through at most 16 goroutines at a
  time, each with a 30-second budget, so an expiry sweep of 500 orders queues rather than fans
  out. A filing pass never overlaps another: an approval asks for one (`sccFileSoon`) that runs
  when the current one finishes, and several approvals share it.
- **Caps.** `scc.maxOrdersPerOwner` bounds what one owner keeps on the book, beside the
  watchlist (50), stops (20 per owner) and alerts (10 per pilot).
- **Retention.** Every table either has a retention or a reason to keep its rows (see "Tables").

## Seams and cache keys

Code: `db/sccexchange.go`, `main/sccexchange.go`, `esp/igbexchange*.go`.

- `evedb.SCCResultObserver` is the single seam for pushes and disclosures. Every placement, cancel,
  expiry and delisting reaches it on its own goroutine after the book lock is released, so the
  station desk, the bots and the sweeps all push the same way.
- Nothing in the in-game browser moves ISK or shares. Roles for listing come from
  `chrCorporationRoles` and `corporation.ceoID`, never from a client.
- Bots re-place an order only when its price moves by more than 1% (`sccShouldReplace`). Each
  re-placement pays the broker fee again.
- In-game charts are fetched through `sccChartURL`, whose ignored `v=` value rolls with the 5-minute
  chart TTL and with `sccChartStyle`. Bump `sccChartStyle` when the drawing changes, or the browser's
  30-day image cache keeps the old picture (`docs/galnet-igb.md#caching-and-refresh`).

## Without this module

The server builds and runs without the exchange (`docs/module-seams.md#share-market` in the server
repository). Corporation shares, the treasury desk, dividends and votes are core. At the first boot
without the module, `db.ReleaseShareEscrow` closes every open order: a buy's escrow goes back to its
owner's wallet and a sell's shares come back from the depository. Every other table is left alone,
so switching the module back on resumes from the same listings, history and filings, with empty
books that the bots' makers and the treasury desks fill again. `sccPositions` (cost basis for the
profit and loss column) does not follow desk trades made meanwhile. The station lobby shows no
Stock Exchange button: the stock client lists no such service.
