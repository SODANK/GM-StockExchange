package esp

// sccAdminTmpl is the admin page (ModulePages, scc_mod.go). It must never contain a backtick.
const sccAdminTmpl = `{{define "content"}}
<h2>SCC Exchange</h2>
<p style="margin-bottom:12px;font-size:13px;color:#9ca3af;max-width:960px">
  An open market in player corporations' stock, run by the Secure Commerce Commission. Pilots trade
  from the in-game browser's <b>Exchange</b> page (orders need a brokerage key the SCC mails them);
  bots call the exchange directly. Shares behind an open sell order sit in the SCC Central
  Depository but still earn dividends and vote for the seller. Fees are a sink: nobody is credited.
</p>

{{if .Msg}}<div class="alert alert-success">{{.Msg}}</div>{{end}}
{{if not .Hooks}}
<div class="alert" style="background:#3b2020;color:#fca5a5">Game server hooks are not wired — approving, delisting and filing are unavailable.</div>
{{end}}
{{if not .Rules.Enabled}}
<div class="alert" style="background:#3b2f20;color:#fcd34d">The exchange is closed to new applications (Settings below).</div>
{{end}}

<div class="stats">
  <div class="stat"><div class="label">Listed</div><div class="value">{{.Summary.Listed}}</div></div>
  <div class="stat"><div class="label">Under review</div><div class="value">{{.Summary.Applications}}</div></div>
  <div class="stat"><div class="label">SCC Composite</div><div class="value">{{if .Summary.Composite}}{{printf "%.1f" .Summary.Composite}}{{else}}—{{end}}</div></div>
  <div class="stat"><div class="label">Market cap</div><div class="value">{{formatISK .Summary.TotalCap}}</div></div>
  <div class="stat"><div class="label">Traded 24h</div><div class="value">{{formatISK .Summary.Value24h}}</div></div>
  <div class="stat"><div class="label">Fills 24h</div><div class="value">{{.Summary.Trades24h}}</div></div>
  <div class="stat"><div class="label">Open orders</div><div class="value">{{.Summary.OpenOrders}}</div></div>
  <div class="stat"><div class="label">SCC sink 24h</div><div class="value">{{formatISK .Summary.Sink24h}}</div></div>
</div>

{{with .Detail}}
<div class="card">
  <h3>[{{.Ticker}}] {{.Name}} <span style="font-size:12px;color:#9ca3af">— {{.Listing.StatusName}}, {{.Listing.Sector}}</span>
    <a href="/scc" style="font-size:12px;margin-left:12px">close</a></h3>
  <div style="display:flex;flex-wrap:wrap;gap:20px">
    <div style="min-width:0">
      <img src="/scc/chart?corp={{.CorpID}}&r=3m&w=640&h=220&band=1" width="640" height="220" alt="price chart" style="max-width:100%;border:1px solid #374151">
      <p style="font-size:11px;color:#6b7280;margin-top:4px">Close (line), treasury corridor from book × 0.9 to the offering ceiling (band), daily volume (bars). 3 months.</p>
      <table style="margin-top:8px">
        <tr><td style="color:#9ca3af">Last / reference</td><td style="text-align:right">{{formatISK .Listing.Price}} / {{formatISK .Listing.Reference}}</td></tr>
        <tr><td style="color:#9ca3af">IPO</td><td style="text-align:right">{{formatISK .Listing.IPOPrice}} on {{unixTime .Listing.ListedAt}}</td></tr>
        <tr><td style="color:#9ca3af">Price band today</td><td style="text-align:right">{{formatISK .Band.Lo}} – {{formatISK .Band.Hi}}</td></tr>
        <tr><td style="color:#9ca3af">Listing fee paid to</td><td style="text-align:right">{{unixTime .Listing.LastFeeAt}}</td></tr>
        {{if .Listing.Note}}<tr><td style="color:#9ca3af">Note</td><td>{{.Listing.Note}}</td></tr>{{end}}
        <tr><td style="color:#9ca3af">Event shock</td><td style="text-align:right;color:{{if gt .Shock 0.0}}#86efac{{else if lt .Shock 0.0}}#fca5a5{{else}}#9ca3af{{end}}">{{printf "%+.3f" .Shock}}</td></tr>
        <tr><td style="color:#9ca3af">Trading</td><td style="text-align:right">{{if .Halted}}<span style="color:#fca5a5">HALTED</span> to {{unixTime .Listing.HaltUntil}} — {{.Listing.HaltReason}}{{else}}open{{end}}</td></tr>
      </table>
      {{if eq .Listing.Status 1}}
      <form method="POST" action="/scc" class="inline-form" style="margin-top:8px">
        <input type="hidden" name="corpID" value="{{.CorpID}}">
        {{if .Halted}}<button type="submit" name="action" value="resume">Resume trading</button>
        {{else}}<input type="number" name="minutes" value="15" min="1" style="width:70px"> min
        <input type="text" name="reason" placeholder="Reason (shown on the stock page)" style="width:220px">
        <button type="submit" name="action" value="halt">Halt now</button>{{end}}
      </form>
      {{end}}
    </div>
    <div style="min-width:0">
      <h4 style="margin:0 0 6px">Depth</h4>
      <table>
        <tr><th>Bid qty</th><th>Bid</th><th>Ask</th><th>Ask qty</th></tr>
        {{range .Depth}}
        <tr><td style="text-align:right">{{if .BidQty}}{{.BidQty}}{{end}}</td>
          <td style="text-align:right;color:#86efac">{{if .BidQty}}{{formatISK .Bid}}{{end}}</td>
          <td style="text-align:right;color:#fca5a5">{{if .AskQty}}{{formatISK .Ask}}{{end}}</td>
          <td style="text-align:right">{{if .AskQty}}{{.AskQty}}{{end}}</td></tr>
        {{end}}
      </table>
      {{if not .Depth}}<p style="color:#6b7280">The book is empty.</p>{{end}}
    </div>
  </div>

  {{if .HasFiling}}
  <h4 style="margin:16px 0 6px">Latest filing — day {{.Filing.Day}} <span style="font-size:12px;color:#9ca3af">rating {{.Filing.Grade}} ({{printf "%.0f" .Filing.Score}}/100)</span></h4>
  <table>
    <tr><th>NAV</th><th>Book / share</th><th>EPS / week</th><th>P/E</th><th>P/B</th><th>ROE</th><th>Yield</th><th>Pilots</th><th>Killed / lost 28d</th><th>Wars</th></tr>
    <tr>
      <td style="text-align:right">{{formatISK .Filing.NAV}}</td>
      <td style="text-align:right">{{formatISK .Filing.BookPS}}</td>
      <td style="text-align:right">{{formatISK .Filing.EPSWeek}}</td>
      <td style="text-align:right">{{if .Filing.PE}}{{printf "%.1f" .Filing.PE}}{{else}}—{{end}}</td>
      <td style="text-align:right">{{printf "%.2f" .Filing.PB}}</td>
      <td style="text-align:right">{{printf "%.1f%%" .Filing.ROEPct}}</td>
      <td style="text-align:right">{{printf "%.1f%%" .Filing.YieldPct}}</td>
      <td style="text-align:right">{{.Filing.Members}}</td>
      <td style="text-align:right">{{formatISK .Filing.ISKKilled}} / {{formatISK .Filing.ISKLost}}</td>
      <td style="text-align:right">{{.Filing.Wars}}</td>
    </tr>
  </table>
  {{end}}

  <div style="display:flex;flex-wrap:wrap;gap:20px;margin-top:16px">
    <div style="min-width:0;flex:1">
      <h4 style="margin:0 0 6px">Recent trades</h4>
      {{if .Trades}}
      <table>
        <tr><th>When</th><th>Buyer</th><th>Seller</th><th>Qty</th><th>Price</th></tr>
        {{range .Trades}}<tr><td>{{unixTime .At}}</td><td>{{.Buyer}}</td><td>{{.Seller}}</td>
          <td style="text-align:right">{{.Qty}}</td><td style="text-align:right">{{formatISK .Price}}</td></tr>{{end}}
      </table>
      {{else}}<p style="color:#6b7280">No trades in the last 30 days.</p>{{end}}
    </div>
    <div style="min-width:0;flex:1">
      <h4 style="margin:0 0 6px">Largest owners</h4>
      <table>
        <tr><th>Holder</th><th>Shares</th><th>Of issue</th></tr>
        {{range .Holders}}<tr><td>{{.Name}}</td><td style="text-align:right">{{.Shares}}</td><td style="text-align:right">{{printf "%.1f%%" .Pct}}</td></tr>{{end}}
      </table>
    </div>
  </div>

  <h4 style="margin:16px 0 6px">Material events ({{len .Events}})</h4>
  {{if .Events}}
  <table>
    <tr><th>When</th><th>Kind</th><th>Weight</th><th>Disclosure</th><th>Halt</th></tr>
    {{range .Events}}<tr><td>{{unixTime .At}}</td><td>{{.Kind}}</td>
      <td style="text-align:right;color:{{if gt .Severity 0.0}}#86efac{{else}}#fca5a5{{end}}">{{printf "%+.2f" .Severity}}</td>
      <td>{{.Text}}</td><td>{{if .HaltUntil}}{{unixTime .HaltUntil}}{{end}}</td></tr>{{end}}
  </table>
  {{else}}<p style="color:#6b7280">No events filed.</p>{{end}}

  <h4 style="margin:16px 0 6px">Armed stops ({{len .Stops}})</h4>
  {{if .Stops}}
  <table>
    <tr><th>#</th><th>Owner</th><th>Kind</th><th>Side</th><th>Qty</th><th>Trigger</th><th>Limit</th><th>Expires</th><th></th></tr>
    {{range .Stops}}
    <tr><td>{{.StopID}}</td><td>{{.Owner}}</td><td>{{.Kind}}{{if .TrailPct}} {{printf "%.0f%%" (mulf .TrailPct 100.0)}}{{end}}</td>
      <td>{{if .IsBuy}}<span style="color:#86efac">buy</span>{{else}}<span style="color:#fca5a5">sell</span>{{end}}</td>
      <td style="text-align:right">{{.Qty}}</td><td style="text-align:right">{{formatISK .Trigger}}</td>
      <td style="text-align:right">{{if .Limit}}{{formatISK .Limit}}{{else}}at best{{end}}</td><td>{{unixTime .ExpiresAt}}</td>
      <td><form method="POST" action="/scc" style="display:inline"><input type="hidden" name="action" value="cancelstop">
        <input type="hidden" name="stopID" value="{{.StopID}}"><input type="hidden" name="corpID" value="{{.CorpID}}">
        <button type="submit">Disarm</button></form></td></tr>
    {{end}}
  </table>
  {{else}}<p style="color:#6b7280">No stops armed.</p>{{end}}

  <h4 style="margin:16px 0 6px">Open orders ({{len .Orders}})</h4>
  {{if .Orders}}
  <table>
    <tr><th>#</th><th>Owner</th><th>Side</th><th>Qty open / orig</th><th>Price</th><th>Escrow</th><th>Expires</th><th></th></tr>
    {{range .Orders}}
    <tr><td>{{.OrderID}}</td><td>{{.Owner}}</td>
      <td>{{if .IsBuy}}<span style="color:#86efac">buy</span>{{else}}<span style="color:#fca5a5">sell</span>{{end}}</td>
      <td style="text-align:right">{{.QtyOpen}} / {{.QtyOrig}}</td><td style="text-align:right">{{formatISK .Price}}</td>
      <td style="text-align:right">{{if .IsBuy}}{{formatISK .EscrowISK}}{{else}}{{.QtyOpen}} sh{{end}}</td>
      <td>{{unixTime .ExpiresAt}}</td>
      <td><form method="POST" action="/scc" style="display:inline"><input type="hidden" name="action" value="cancel">
        <input type="hidden" name="orderID" value="{{.OrderID}}"><input type="hidden" name="corpID" value="{{.CorpID}}">
        <button type="submit">Cancel</button></form></td></tr>
    {{end}}
  </table>
  {{else}}<p style="color:#6b7280">No open orders.</p>{{end}}

  {{if eq .Listing.Status 1}}
  <form method="POST" action="/scc" class="inline-form" style="margin-top:14px">
    <input type="hidden" name="action" value="delist"><input type="hidden" name="corpID" value="{{.CorpID}}">
    <input type="text" name="reason" placeholder="Reason (goes in the CEO's letter)" style="width:320px">
    <button type="submit" onclick="return confirm('Delist [{{.Ticker}}]? Every order is cancelled and refunded.')">Delist</button>
  </form>
  {{end}}
</div>
{{end}}

<div class="card">
  <h3>Board ({{len .Listed}})</h3>
  {{if .Listed}}
  <table>
    <tr><th>Ticker</th><th>Corporation</th><th>Sector</th><th>Last</th><th>Δ day</th><th>Market cap</th><th>Rating</th><th>P/B</th><th>Vol 7d</th><th>Orders</th><th>Stops</th><th>Shock</th><th></th></tr>
    {{range .Listed}}
    <tr>
      <td><b>{{.Ticker}}</b></td><td><a href="/corporation/{{.CorpID}}">{{.Name}}</a></td><td>{{.Sector}}</td>
      <td style="text-align:right">{{formatISK .Price}}</td>
      <td style="text-align:right;color:{{if gt .Change 0.0}}#86efac{{else if lt .Change 0.0}}#fca5a5{{else}}#9ca3af{{end}}">{{printf "%+.1f%%" .ChangePct}}</td>
      <td style="text-align:right">{{formatISK .MarketCap}}</td>
      <td>{{if .HasFiling}}{{.Filing.Grade}}{{else}}—{{end}}</td>
      <td style="text-align:right">{{if .HasFiling}}{{printf "%.2f" .Filing.PB}}{{end}}</td>
      <td style="text-align:right">{{.Volume7d}}</td>
      <td style="text-align:right">{{.OpenOrders}}</td>
      <td style="text-align:right">{{if $.StopCounts}}{{index $.StopCounts .CorpID}}{{end}}</td>
      {{$sh := 0.0}}{{if $.Shocks}}{{$sh = index $.Shocks .CorpID}}{{end}}
      <td style="text-align:right;color:{{if gt $sh 0.0}}#86efac{{else if lt $sh 0.0}}#fca5a5{{else}}#6b7280{{end}}">{{printf "%+.2f" $sh}}</td>
      <td><a href="/scc?corp={{.CorpID}}">detail</a>{{if $.HaltedSet}}{{if index $.HaltedSet .CorpID}} <span style="color:#fca5a5">HALT</span>{{end}}{{end}}</td>
    </tr>
    {{end}}
  </table>
  {{else}}
  <p style="color:#6b7280">Nothing is listed yet. Bot CEOs apply on their first think after launch; a corporation can also be listed below.</p>
  {{end}}
</div>

<div class="card">
  <h3>Indices</h3>
  <div style="display:flex;flex-wrap:wrap;gap:16px">
    {{range .Indices}}
    <div style="min-width:0">
      <div style="font-size:12px;color:#9ca3af">{{.Name}}{{if .Members}} · {{.Members}} listed{{end}}</div>
      <div style="font-size:18px">{{if .Value}}{{printf "%.1f" .Value}}{{else}}—{{end}}
        {{with .Change}}<span style="font-size:12px;color:{{if gt . 0.0}}#86efac{{else}}#fca5a5{{end}}">{{printf "%+.2f%%" .}}</span>{{end}}</div>
      {{if .Value}}<img src="/scc/chart?index={{.ID}}&r=3m&w=240&h=70" width="240" height="70" alt="{{.Name}} index">{{end}}
    </div>
    {{end}}
  </div>
</div>

{{if .Climate}}
<div class="card">
  <h3>Sector climate</h3>
  <p style="font-size:12px;color:#6b7280;max-width:900px">From the live economy: each sector's last 7 days of activity against the 28 before,
    −1 contracting to +1 booming. Bots fold it into every valuation; CEOs list into a hot sector. Recomputed once a day.</p>
  <table>
    <tr><th>Sector</th><th>Climate</th><th>Inputs (7d avg / 28d avg)</th></tr>
    {{range .Climate}}<tr><td>{{.Sector}}</td>
      <td style="text-align:right;color:{{if gt .Climate 0.0}}#86efac{{else if lt .Climate 0.0}}#fca5a5{{else}}#9ca3af{{end}}">{{printf "%+.2f" .Climate}} {{.Word}}</td>
      <td style="font-size:12px;color:#9ca3af">{{.Inputs}}</td></tr>{{end}}
  </table>
</div>
{{end}}

{{if .Events}}
<div class="card">
  <h3>Material events</h3>
  <table>
    <tr><th>When</th><th>Stock</th><th>Kind</th><th>Weight</th><th>Disclosure</th><th>Halt</th></tr>
    {{range .Events}}<tr><td>{{unixTime .At}}</td><td><a href="/scc?corp={{.CorpID}}">{{.Ticker}}</a></td><td>{{.KindLabel}}</td>
      <td style="text-align:right;color:{{if gt .Severity 0.0}}#86efac{{else}}#fca5a5{{end}}">{{printf "%+.2f" .Severity}}</td>
      <td>{{.Text}}</td><td>{{if .HaltUntil}}{{unixTime .HaltUntil}}{{end}}</td></tr>{{end}}
  </table>
</div>
{{end}}

<div class="card">
  <h3>Applications under review ({{len .Apps}})</h3>
  <p style="font-size:12px;color:#6b7280;max-width:900px">
    The SCC reviews each application {{printf "%.0f" .Rules.ReviewMinutes}} minute(s) after it is filed and lists it if it still
    meets the thresholds (age ≥ {{printf "%.4g" .Rules.MinAgeDays}} day(s), ≥ {{.Rules.MinMembers}} pilots, NAV ≥ {{formatISK .Rules.MinNAV}},
    average pilot security status above {{printf "%.1f" .Rules.MinAvgSec}}).
    Approve now skips the wait; tick "skip thresholds" to list anyway (the security floor still applies). A rejection refunds the listing fee.
  </p>
  {{if .Apps}}
  <table>
    <tr><th>Corporation</th><th>Sector</th><th>Filed by</th><th>Review at</th><th>NAV</th><th>Pilots</th><th>Age</th><th>Problems</th><th></th></tr>
    {{range .Apps}}
    <tr>
      <td>[{{.Ticker}}] {{.Name}}</td><td>{{.Sector}}</td><td>{{.By}}</td><td>{{unixTime .ReadyAt}}</td>
      <td style="text-align:right">{{formatISK .Fund.NAV}}</td><td style="text-align:right">{{.Fund.Members}}</td>
      <td style="text-align:right">{{printf "%.1f" .Fund.AgeDays}} d</td>
      <td style="font-size:12px;color:{{if .Problems}}#fca5a5{{else}}#86efac{{end}}">{{if .Problems}}{{range .Problems}}{{.}}<br>{{end}}{{else}}meets every threshold{{end}}</td>
      <td>
        <form method="POST" action="/scc" style="display:inline"><input type="hidden" name="corpID" value="{{.CorpID}}">
          <label style="font-size:11px;color:#9ca3af"><input type="checkbox" name="relaxed" value="1"> skip thresholds</label>
          <button type="submit" name="action" value="approve">Approve now</button></form>
        <form method="POST" action="/scc" style="display:inline"><input type="hidden" name="corpID" value="{{.CorpID}}">
          <input type="text" name="reason" placeholder="reason" style="width:140px">
          <button type="submit" name="action" value="reject">Reject</button></form>
      </td>
    </tr>
    {{end}}
  </table>
  {{else}}<p style="color:#6b7280">No applications waiting.</p>{{end}}
</div>

<div class="card">
  <h3>List a corporation</h3>
  <p style="font-size:12px;color:#6b7280;max-width:900px">
    Files an application on the corporation's behalf without the fee and reviews it at once: the IPO is priced,
    the treasury's first offering goes on the book, the CEO gets the SCC's letter and the IPO bulletin runs.
  </p>
  <form method="POST" action="/scc" class="inline-form">
    <input type="hidden" name="action" value="forcelist">
    <select name="corpID" style="width:340px" required>
      <option value="">— player corporation —</option>
      {{range .Corps}}<option value="{{.CorporationID}}">{{.CorporationName}} &lt;{{.TickerName}}&gt;</option>{{end}}
    </select>
    <select name="sector">{{range .Sectors}}<option>{{.}}</option>{{end}}</select>
    <label style="font-size:12px;color:#9ca3af"><input type="checkbox" name="relaxed" value="1" checked> skip thresholds</label>
    <button type="submit">List</button>
  </form>
</div>

{{if .Other}}
<div class="card">
  <h3>Delisted and rejected ({{len .Other}})</h3>
  <table>
    <tr><th>Corporation</th><th>Status</th><th>When</th><th>Why</th></tr>
    {{range .Other}}<tr><td>[{{.Ticker}}] {{.Name}}</td><td>{{.StatusName}}</td>
      <td>{{if .DelistedAt}}{{unixTime .DelistedAt}}{{else}}{{unixTime .AppliedAt}}{{end}}</td><td>{{.Note}}</td></tr>{{end}}
  </table>
</div>
{{end}}

<div class="card">
  <h3>Settings</h3>
  <form method="POST" action="/scc">
    <input type="hidden" name="action" value="settings">
    <table>
      {{range .Settings}}
      <tr><td style="width:200px;color:#9ca3af">{{.Label}}</td>
        <td>{{if .Bool}}<input type="checkbox" name="{{.Key}}" value="1" {{if eq .Value "1"}}checked{{end}}>
            {{else}}<input type="number" name="{{.Key}}" value="{{.Value}}" step="{{.Step}}" style="width:160px;text-align:right"> {{.Unit}}{{end}}</td>
        <td style="font-size:11px;color:#6b7280">{{.Help}}</td></tr>
      {{end}}
    </table>
    <button type="submit" style="margin-top:10px">Save settings</button>
  </form>
  <form method="POST" action="/scc" class="inline-form" style="margin-top:12px">
    <button type="submit" name="action" value="file">Run filings now</button>
    <button type="submit" name="action" value="purge">Purge trades older than 30 days</button>
  </form>
</div>

{{if .BotStats}}
<div class="card">
  <h3>Bot participation</h3>
  <table>{{range .BotStats}}<tr><td style="color:#9ca3af;width:260px">{{.Label}}</td><td>{{.Value}}</td></tr>{{end}}</table>
</div>
{{end}}

<div class="card">
  <h3>Bulletins</h3>
  {{if .Bulletins}}
  <table>
    <tr><th>When</th><th>Kind</th><th>Notice</th></tr>
    {{range .Bulletins}}<tr><td>{{unixTime .At}}</td><td>{{.Kind}}{{if .Ticker}} · ticker{{end}}</td><td>{{.Text}}</td></tr>{{end}}
  </table>
  {{else}}<p style="color:#6b7280">No bulletins yet.</p>{{end}}
</div>

{{end}}

{{template "layout" .}}
`
