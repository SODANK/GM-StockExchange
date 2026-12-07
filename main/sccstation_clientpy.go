package main

// sccStationPy is the client half of the station desk: a client patch registered with
// character.RegisterModuleClientPatch (sccstation.go) and pushed at the character list like the
// embedded server/character/clientpatches/*.py. It is a Go raw string because an overlay maps
// only .go files, so the Python must never contain a backtick. Python 2.3 (Stackless): no
// decorators, generator expressions, `with`, conditional expressions, set(), sorted(),
// reversed(), key= sorts or try/except/finally in one statement. Spaces, not tabs; no hex
// literal above 0x7fffffff (2.3 makes it negative). _gm_sccexchange() ends in `return 1`.
//
// It leaves nothing behind: the code lives in the client's memory for the session only, it
// writes no settings (no tab group id, no scroll id, no settings.user keys), and the sound alias
// is made in the in-memory message table. A client without the push is the stock client.
const sccStationPy = `
# ============================================================================
#  GuriMoon module patch: the SCC Exchange station desk (GM-SCCExchange-mod)
#
#  Restores the station service CCP cut: bit 256, const.stationServiceStockExchange,
#  "Stock Exchange", its lobby art icons32 cell 3 (32_3).
#
#  1) Station lobby: svc.station.GetStationServiceInfo lists a Stock Exchange
#     button; the lobby's own service-mask test shows it only at stations
#     whose operation has the bit.  SetupService draws the usual header and
#     hands _LoadSvc an SCCDeskPanel.  The lobby plays LoadSvc_<name>In/Out,
#     which the message table lacks for this service, so the market's rows
#     stand in (in memory only).
#  2) SCCDeskPanel, branded as the station owner's Stock Exchange (the SCC is
#     the regulator, not the brand): a strip naming the operator and the
#     pilot's standing-based broker fee, today's movers, a tree on the left
#     (search, Watchlist, My shares, then each sector), and on the right a
#     stock card with Buy / Sell / Watch over four tabs: Overview, Chart
#     (drawn by ChartDirector, the library behind the market's own Price
#     History), Trade (now from whoever is there, or at my price and wait,
#     previewed live) and Portfolio (a scoreboard over the lists).  Group
#     open state lives in the panel, not in listentry.Group, which keeps it
#     in settings.  Deeper pages open in the in-game browser.
#  3) It polls the live tape every 3 s and the board every 12 s while the
#     panel is open and docked (the server can slow both: livePollMs and
#     boardPollMs in GetBoard), and reloads the pilot's own figures on
#     OnAccountChange / OnShareChange.  The tape moves one strip, labels are
#     set only when their text changes, and the tree reloads for trades at
#     most every few seconds: the panel costs little while it sits open.
#
#  Every figure and every rule comes from the server (sm.RemoteSvc
#  'sccExchange'); this file only draws.
# ============================================================================

def _gm_sccexchange():
    # The patch body.  A failure to apply goes to the server log too: the
    # runner's own report reaches only a running logserver.exe.
    def _sxApply():
        svc = Import('svc')
        _sxStation = svc.station
        if getattr(_sxStation, '_gmSccDesk', 0):
            return 0  # an earlier push in this client process

        _sxOrigInfo = _sxStation.GetStationServiceInfo.im_func
        _sxOrigSetup = _sxStation.SetupService.im_func
        # A client module's globals.  Any one method may have been replaced by
        # another patch (the Paintshop wraps ShowActiveShip, core uisfx wraps
        # _LoadSvc), and a replaced method carries its patch's globals, so take
        # the first of the class's functions whose globals hold every name.
        def _SXGlobals(cls, names):
            for v in cls.__dict__.values():
                g = getattr(getattr(v, 'im_func', v), 'func_globals', None)
                if g is None:
                    continue
                ok = 1
                for n in names:
                    if not g.has_key(n):
                        ok = 0
                        break
                if ok:
                    return g
            raise RuntimeError('GuriMoon SCC desk: no globals with %s in %s' % (names, cls))

        _sxG = _SXGlobals(_sxStation, ('uix', 'xtriui', 'blue', 'trinity', 'uthread', 'log'))
        _sxM = _SXGlobals(svc.medical, ('util', 'listentry'))
        uix = _sxG['uix']
        xtriui = _sxG['xtriui']
        blue = _sxG['blue']
        trinity = _sxG['trinity']
        uthread = _sxG['uthread']
        log = _sxG['log']
        util = _sxM['util']
        listentry = _sxM['listentry']
        form = Import('form')
        import sys
        import traceback

        _sxBit = getattr(const, 'stationServiceStockExchange', 256)
        _sxIcon = '32_3'
        _sxCorpType = getattr(const, 'typeCorporation', 2)

        # ChartDirector, as the market's Price History module imported it.
        _sxCD = None
        try:
            _sxCD = xtriui.PriceHistory.GetChart.im_func.func_globals
        except:
            _sxCD = None
        _sxBase = None
        _sxDraw = None
        if _sxCD is not None:
            _sxBase = _sxCD.get('base', None)
            _sxDraw = _sxCD.get('draw', None)
        if _sxBase is None:
            _sxBase = Import('base')

        def _SXSend(text):
            try:
                eve.RemoteSvc('sccExchange').ClientError(text)
            except:
                pass

        # When each kind of error last went to the server: one report a minute per kind, so a
        # failure that repeats every tick cannot flood the server log.
        _sxSent = {}
        # The desk panel that is open now.  A new one stops the old, so a lobby that reopens
        # the service without a Reset never runs two tapes and two polls.
        _sxLive = [None]

        def _SXLogErr(what):
            # The client log only reaches a running logserver.exe, so the
            # traceback also goes to the server log (sccExchange.ClientError).
            info = sys.exc_info()
            now = blue.os.GetTime() / 10000000.0
            if now - _sxSent.get(what, -1000.0) >= 60.0:
                _sxSent[what] = now
                try:
                    text = 'GuriMoon SCC desk: ' + what + '\n' + ''.join(traceback.format_exception(info[0], info[1], info[2]))
                    uthread.new(_SXSend, text[-4000:])
                except:
                    pass
            log.LogException(extraText='GuriMoon SCC desk: ' + what, toAlertSvc=0, toMsgWindow=0)

        def _SXCall(method, *args):
            # None when the server cannot be reached or has no desk (module
            # removed): the panel then says the desk is closed.  No ClientError:
            # the service it would go to may be the thing that is missing.
            try:
                return apply(getattr(eve.RemoteSvc('sccExchange'), method), args)
            except:
                log.LogException(extraText='GuriMoon SCC desk: ' + method, toAlertSvc=0, toMsgWindow=0)
                sys.exc_clear()
                return None

        def _SXInfo(text):
            try:
                eve.Message('CustomInfo', {'info': text})
            except:
                pass

        def _SXBrowse(url):
            if url:
                try:
                    eve.LocalSvc('cmd').OpenBrowser(url=url)
                except:
                    _SXLogErr('opening the browser')

        # ------------------------------------------------------------------
        #  Words and numbers.
        # ------------------------------------------------------------------
        def _SXInt(n):
            n = long(round(n))
            neg = n < 0
            s = str(abs(n))
            if s[-1:] == 'L':
                s = s[:-1]
            out = ''
            while len(s) > 3:
                out = ',' + s[-3:] + out
                s = s[:-3]
            out = s + out
            if neg:
                out = '-' + out
            return out

        def _SXISK(v):
            return _SXInt(v) + ' ISK'

        _sxUp = '<color=0xff5fc35f>'
        _sxDown = '<color=0xffe0605a>'
        _sxGold = '<color=0xffe0b84a>'
        # This client has no closing colour tag (ulabel ignores it): back to the
        # default text colour (1, 1, 1, .75) instead.
        _sxEnd = '<color=0xbfffffff>'

        def _SXPct(frac, places):
            fmt = '%+.' + str(places) + 'f%%'
            t = fmt % (frac * 100.0)
            if frac > 0.00005:
                return _sxUp + t + _sxEnd
            if frac < -0.00005:
                return _sxDown + t + _sxEnd
            return t

        def _SXSide(isBuy):
            if isBuy:
                return 'Buy'
            return 'Sell'

        # ------------------------------------------------------------------
        #  The chart: ChartDirector to a PNG in memory, onto a sprite (the
        #  market's own PriceHistory.Render pattern).
        # ------------------------------------------------------------------
        def _SXColour(alpha, rgb):
            # ChartDirector colours are 0xAARRGGBB with AA = transparency,
            # passed as a signed 32-bit int. The market wraps them with the
            # client's builtin LtoI, which no module's globals hold.
            v = long(alpha) * 16777216L + long(rgb)
            if v >= 2147483648L:
                v = v - 4294967296L
            return int(v)

        def _SXChartOut(c, w, h):
            # As the market does: a MultiChart with no palette, so the PNG keeps
            # its alpha channel when it lands on the surface.
            cd = _sxCD
            m = cd['MultiChart'](w, h, cd['Transparent'])
            m.setColors(cd['whiteOnBlackPalette'])
            m.setBackground(cd['Transparent'])
            m.getDrawArea().setPaletteMode(cd['NoPalette'])
            m.addChart(0, 0, c)
            return m.makeChart2(cd['PNG'])

        def _SXChartPNG(data, w, h):
            cd = _sxCD
            cd['setLicenseCode']('DIST-0000-05de-f7ec-ffbe')
            bars = data['bars']
            c = cd['XYChart'](w, h, cd['Transparent'])
            c.setColors(cd['whiteOnBlackPalette'])
            c.setBackground(cd['Transparent'])
            if not bars:
                c.addText(20, h / 3, 'No trades yet', '', 14)
                return _SXChartOut(c, w, h)
            stamps = []
            opens = []
            highs = []
            lows = []
            closes = []
            volUp = []
            volDown = []
            for (ymd, o, hi, lo, cl, vol) in bars:
                stamps.append(cd['chartTime'](ymd[0], ymd[1], ymd[2]))
                opens.append(o)
                highs.append(hi)
                lows.append(lo)
                closes.append(cl)
                if cl >= o:
                    volUp.append(vol)
                    volDown.append(0)
                else:
                    volUp.append(0)
                    volDown.append(vol)
            n = len(bars)
            AM = cd['ArrayMath']
            days = data['days']
            if days <= 7:
                labels = stamps
                fmt = '{value|d mmm}'
            elif days <= 30:
                labels = AM(stamps).selectStartOfWeek().result()
                fmt = '{value|d mmm}'
            else:
                labels = AM(stamps).selectStartOfMonth().result()
                fmt = '{value|mmm yy}'
            y = c.yAxis()
            y.setLabelFormat('{value|0,.}')
            y.setLabelStyle('', 7)
            y.setAutoScale(0.1, 0.1, 0.3)
            y.setTickDensity(40, -1)
            y2 = c.yAxis2()
            y2.setLabelFormat('{value|,}')
            y2.setLabelStyle('', 7)
            y2.setAutoScale(0.8, 0.0, 1.0)
            y2.setColors(16777215, cd['Transparent'])
            c.xAxis().setLabels2(labels, fmt)
            c.xAxis().setLabelStyle('', 7)
            c.xAxis().setTickDensity(100, 25)
            c.setXAxisOnTop()
            c.setPlotArea(70, 20, w - 130, h - 40, _SXColour(0x9c, 0x000000), -1, cd['LineColor'], 7829367, cd['Transparent'])
            c.addLegend(75, 18, 0, 'arial.ttf', 7.5).setBackground(cd['Transparent'])
            # Today's trading limits: a faint band behind everything.
            if data['hi'] > data['lo'] > 0:
                y.addZone(data['lo'], data['hi'], _SXColour(0xd8, 0x6a7a96))
            # Volume underneath, on the right axis, coloured by each day's move.
            up = c.addBarLayer(volUp, _SXColour(0x90, 0x5fc35f))
            up.setBorderColor(cd['Transparent'])
            up.getDataSet(0).setUseYAxis2(1)
            dn = c.addBarLayer(volDown, _SXColour(0x90, 0xe0605a))
            dn.setBorderColor(cd['Transparent'])
            dn.getDataSet(0).setUseYAxis2(1)
            if n <= 31:
                up.setBarWidth(5)
                dn.setBarWidth(5)
            # The candles: green when the day closed up, red when it closed down.
            c.addCandleStickLayer(highs, lows, opens, closes, 6275935, 14704730, cd['LineColor'])
            if n >= 5:
                c.addLineLayer(AM(closes).movAvg(5).result(), 16711680, 'Moving avg. (5 d)')
            if n >= 20:
                c.addLineLayer(AM(closes).movAvg(20).result(), 6750054, 'Moving avg. (20 d)')
            if data['fair'] > 0:
                fair = []
                for i in range(n):
                    fair.append(data['fair'])
                c.addLineLayer(fair, c.dashLineColor(15775826, cd['DashLine']), 'Fair value')
            # Company news: a gold mark on the day.
            for i in data['marks']:
                m = c.xAxis().addMark(i, c.dashLineColor(14727242, cd['DashLine']))
                m.setLineWidth(1)
            return _SXChartOut(c, w, h)

        # ------------------------------------------------------------------
        #  The desk.
        # ------------------------------------------------------------------
        def _SXFill(where, rgba):
            # A background: the last child draws behind the others.  Not the
            # cached instance (getInstance=1): one sprite cannot sit in two places.
            try:
                eve.LocalSvc('draw').Fill(where, align=uix.UI_ALCLIENT, color=rgba, getInstance=0)
            except:
                sys.exc_clear()

        def _SXFrame(where, rgba):
            try:
                eve.LocalSvc('draw').Frame(where, color=rgba, state=uix.UI_DISABLED)
            except:
                sys.exc_clear()

        def _SXRate(r):
            return '%.2f%%' % (r * 100.0)

        def _SXByChange(a, b):
            return cmp(b[4], a[4])

        def _SXNow():
            return blue.os.GetTime() / 10000000.0

        def _SXSev(sev):
            if sev > 0.00001:
                return _sxUp
            if sev < -0.00001:
                return _sxDown
            return _sxGold

        _sxDurations = [['Immediate', 0], ['Day', 1], ['3 Days', 3], ['Week', 7], ['Month', 30]]
        _sxLabelW = 110
        # The tape's speed in pixels a second (the old one pixel every 30 ms), and how often it
        # moves.  It steps by the time that passed, so a slow frame does not slow the crawl.
        _sxTapeSpeed = 33.0
        _sxTapeTick = 50
        # The tape strip moves left forever; past this it is pulled back with its items.
        _sxTapeRebase = -16000
        # A trade's price stays bright in the tree this long, in seconds.
        _sxFlashFor = 10.0
        # The tree reloads for the tape's trades at most this often, in seconds.  A click,
        # a search or a group opened still reloads it at once.
        _sxTreeEvery = 6.0
        # The quotes the tape scrolls between trades are asked for this often, in seconds.
        _sxQuotesEvery = 12.0

        class SCCDeskPanel:
            __notifyevents__ = ['OnAccountChange', 'OnShareChange']

            def __init__(self):
                self.par = None
                self.sr = util.KeyVal()
                self.corpID = 0
                self.stock = None
                self.urls = {}
                self.days = 90
                self.tab = 'overview'
                self.timer = None
                self.closed = 0
                self.registered = 0
                self.previewed = None
                self.preview = None
                self.chartFor = None
                self.mineBusy = 0
                self.stationID = eve.session.stationid
                self.rows = []
                self.sectors = []
                self.watch = []
                self.held = []
                self.open = {'watch': 1, 'held': 1}
                self.search = ''
                self.watchKey = None
                self.ticketSeq = 0
                self.operator = None
                self.side = 1
                self.newsMode = 'company'
                self.cursor = 0
                self.ticks = 0
                self.flash = {}
                self.tapeQueue = []
                self.quotes = []
                self.quoteAt = 0
                self.tapeItems = []
                self.tapeRunning = 0
                self.logoFor = None
                self.orderLogoFor = None
                self.placeKey = None
                self.busy = 0
                self.lst = None
                self.lstPending = None
                self.wraps = []
                self.fitW = 0
                self.stacked = 0
                self.fitOK = 1
                self.jobs = {}
                self.lanes = {}
                self.treeSig = None
                self.cardSig = None
                self.treeStale = 0
                self.touched = 0.0
                self.tickBusy = 0
                self.fails = 0
                self.sigs = {}
                self.texts = {}
                self.livePx = {}
                self.treeAt = 0.0
                self.quoteStale = 0
                self.quotesAt = 0.0
                self.missed = 0
                self.skip = 0
                self.liveMs = 3000
                self.boardEvery = 4
                self.tapeW = 0
                self.stripX = 0.0
                self.fitAt = 0.0
                self.fitN = 0
                self.fitDirty = 1

            # -- the station service contract: Initialize(panel) / Reset() ------
            def Initialize(self, panel):
                try:
                    self.Open(panel)
                except:
                    _SXLogErr('opening the desk')
                    try:
                        uix.Flush(self.par)
                        uix.GetText('The Stock Exchange desk could not open; the error went to the server log.', self.par, left=0, top=4, width=420, autoHeight=1)
                    except:
                        pass

            def Reset(self):
                self.Stop()
                try:
                    if self.par is not None and not self.par.destroyed:
                        uix.Flush(self.par)
                except:
                    pass
                self.par = None
                self.sr = util.KeyVal()
                self.wraps = []
                self.fitW = 0
                self.sigs = {}
                self.texts = {}
                self.tapeItems = []

            # A label is laid out again every time its text is set, so the panel sets
            # one only when what it says has changed.  Every refreshed label goes
            # through here; the memo is keyed by the label and cleared with the panel.
            def SetText(self, t, s):
                if t is None or getattr(t, 'destroyed', 0):
                    return
                key = id(t)
                if self.texts.get(key, None) == s:
                    return
                self.texts[key] = s
                t.text = s

            def Stop(self):
                self.closed = 1
                if self.timer is not None:
                    try:
                        self.timer.KillTimer()
                    except:
                        pass
                self.timer = None
                if self.registered:
                    try:
                        sm.UnregisterNotify(self)
                    except:
                        pass
                    self.registered = 0

            def Gone(self):
                return self.closed or self.par is None or getattr(self.par, 'destroyed', 0) or eve.session.stationid != self.stationID

            # -- one worker per lane -------------------------------------------------
            #  A scroll's Load can yield, and two Loads into one scroll at once can
            #  leave it empty for good.  So every reload goes through a lane: one
            #  tasklet per lane runs its jobs one after another, and a job asked for
            #  again while it waits runs once, with the newest arguments.  A burst of
            #  clicks then costs one server call, not one per click.
            #    board: the tree and the movers cards
            #    stock: the selected stock, its news and its chart
            #    mine:  the Portfolio tab
            def Want(self, lane, job, fn, *args):
                if self.Gone():
                    return
                if not self.jobs.has_key(lane):
                    self.jobs[lane] = {}
                self.jobs[lane][job] = (fn, args)
                if self.lanes.get(lane, 0):
                    return
                self.lanes[lane] = 1
                uthread.new(self.RunLane, lane)

            def RunLane(self, lane):
                try:
                    while not self.Gone():
                        q = self.jobs.get(lane, {})
                        if not q:
                            break
                        job = q.keys()[0]
                        (fn, args) = q[job]
                        del q[job]
                        try:
                            apply(fn, args)
                        except:
                            _SXLogErr(job)
                finally:
                    self.lanes[lane] = 0

            def QueueTree(self):
                self.Want('board', 'tree', self.LoadTree)

            def QueueSelect(self, corpID, markTree=1):
                self.Want('stock', 'select', self.Select, corpID, markTree)

            def QueueMine(self):
                self.Want('mine', 'mine', self.RefreshMine)

            def QueueChart(self, onlyIfResized):
                self.Want('stock', 'chart', self.DrawChart, onlyIfResized)

            def QueueRefresh(self):
                # The open stock again, whichever it is when the job runs: a job of its
                # own, so a poll never replaces the select a click is waiting on.
                self.Want('stock', 'refresh', self.RefreshStock)

            def RefreshStock(self):
                if self.corpID:
                    self.Select(self.corpID, 0)

            def SelectAnd(self, corpID, then, *args):
                self.Select(corpID)
                st = self.stock
                if st is not None and st['corpID'] == corpID:
                    apply(then, args)

            def TreeIfQuiet(self):
                # The tape's changes wait for the pilot to stop clicking, and come at most
                # once every _sxTreeEvery seconds however busy the market is.
                now = _SXNow()
                if self.treeStale and now - self.touched >= 3.0 and now - self.treeAt >= _sxTreeEvery:
                    self.QueueTree()

            def LoadList(self, sc, rows, headers, scrolltotop=0, empty=None, fixed=0):
                # rows: (listentry kind, data) pairs.  A Load rebuilds every entry, so
                # a click on one mid-rebuild is lost and the scroll forgets its sort:
                # load only when what the list shows has changed.  The signature is the
                # rows' data less their handlers.
                sig = [tuple(headers)]
                for (kind, d) in rows:
                    items = []
                    for (k, v) in d.items():
                        if not callable(v):
                            items.append((k, v))
                    items.sort()
                    sig.append((kind, items))
                key = id(sc)
                if self.sigs.get(key, None) == sig:
                    return 0
                out = []
                for (kind, d) in rows:
                    out.append(listentry.Get(kind, d))
                if fixed:
                    sc.Load(contentList=out, headers=headers, scrolltotop=scrolltotop, fixedEntryHeight=fixed)
                else:
                    sc.Load(contentList=out, headers=headers, scrolltotop=scrolltotop)
                if empty is not None:
                    if out:
                        sc.ShowHint('')
                    else:
                        sc.ShowHint(empty)
                self.sigs[key] = sig
                return 1

            def Touch(self):
                # The pilot is clicking: a reload now would pull the entry (and its
                # info icon) out from under the mouse, so the tape's reloads wait.
                self.touched = _SXNow()

            def Closed(self, text):
                uix.Flush(self.par)
                uix.GetText(text, self.par, left=0, top=4, width=480, autoHeight=1)

            def Open(self, panel):
                old = _sxLive[0]
                if old is not None and old is not self:
                    try:
                        old.Stop()
                    except:
                        sys.exc_clear()
                _sxLive[0] = self
                self.par = uix.GetContainer('sccdesk', align=uix.UI_ALCLIENT, where=panel, left=8, top=4)
                # The lobby waits on Initialize, so it answers at once and the server is
                # asked from a tasklet: the button no longer hangs on two round trips.
                uix.GetText('Opening the Stock Exchange desk...', self.par, left=0, top=4, width=480, autoHeight=1)
                uthread.new(self.SafeOpenBoard)

            def SafeOpenBoard(self):
                try:
                    self.OpenBoard()
                except:
                    _SXLogErr('opening the desk')
                    try:
                        if not self.Gone():
                            self.Closed('The Stock Exchange desk could not open; the error went to the server log.')
                    except:
                        sys.exc_clear()

            def OpenBoard(self):
                b = _SXCall('GetBoard')
                if self.Gone():
                    return
                if b is None:
                    self.Closed('The Stock Exchange desk is closed.')
                    return
                if not b['ok']:
                    self.Closed(b['reason'])
                    return
                uix.Flush(self.par)
                self.Build()
                self.LoadBoard(b)
                self.QueueMine()
                if b['rows']:
                    first = b['rows'][0][0]
                    if self.watch:
                        first = self.watch[0]
                    self.QueueSelect(first)
                self.LiveTick()
                if self.Gone():
                    return  # closed while the server answered: nothing to start
                sm.RegisterNotify(self)
                self.registered = 1
                self.timer = _sxBase.AutoTimer(self.liveMs, self.Tick)
                uthread.new(self.TapeLoop)

            # -- layout -----------------------------------------------------------
            #  Nothing here has a fixed text width.  A paragraph is a label aligned
            #  to the top of its box (Wrap): the client lays it out at the box's
            #  width and lays it out again when the box changes.  The columns
            #  themselves are sized to the panel by Fit, so the desk reads the same
            #  at 1280 wide as at 1920.
            def Wrap(self, where, fontsize, top=0, text=''):
                t = uix.GetText(text, where, align=uix.UI_ALTOP, top=top, autoHeight=1, fontsize=fontsize)
                self.wraps.append(t)
                return t

            def Client(self, name, where, left=0, top=0):
                # A container filling what is left, with a left and top margin only
                # (GetContainer mirrors them on the right and bottom).
                c = uix.GetContainer(name, align=uix.UI_ALCLIENT, where=where, left=left, top=top)
                c.width = 0
                c.height = 0
                return c

            def Build(self):
                par = self.par
                foot = uix.GetContainer('sccfoot', align=uix.UI_ALBOTTOM, height=26, where=par)
                self.sr.foot = foot
                self.sr.footBtns = []
                for (caption, key) in (('Exchange floor', 'floor'), ('All listings', 'listings'), ('Disclosures', 'disclosures'), ('Economic indicators', 'macro'), ('Live tape', 'tape')):
                    self.sr.footBtns.append(uix.GetButton(foot, caption, left=0, top=4, func=self.OpenLink, args=(key,)))
                self.sr.footText = uix.GetText('Pages open in the in-game browser.', foot, left=0, top=8, autoWidth=1, autoHeight=1, fontsize=10)

                # Who runs the desk, and what the pilot's standing does to the fee.
                op = uix.GetContainer('sccoperator', align=uix.UI_ALTOP, height=50, where=par)
                self.sr.op = op
                self.sr.opWho = self.Wrap(op, 11, 2)
                self.sr.opFee = self.Wrap(op, 11, 2)
                self.sr.opWhy = self.Wrap(op, 10, 2)

                # The live tape: every trade as it happens, scrolling right to left.
                tape = uix.GetContainer('scctape', align=uix.UI_ALTOP, height=22, where=par)
                self.sr.tape = uix.GetContainer('scctapeclip', align=uix.UI_ALCLIENT, where=tape, isClipper=1)
                # The items sit on one strip and only the strip moves: one position a tick,
                # not one per item.
                self.sr.tapeStrip = uix.GetContainer('scctapestrip', align=uix.UI_ALNONE, width=32000, height=22, left=0, top=0, where=self.sr.tape)
                self.stripX = 0.0
                self.tapeItems = []
                _SXFill(tape, (0.0, 0.0, 0.0, 0.65))
                uix.GetContainer('push', align=uix.UI_ALTOP, height=6, where=par)

                left = uix.GetContainer('sccleft', align=uix.UI_ALLEFT, width=372, where=par)
                self.sr.left = left
                uix.GetContainer('push', align=uix.UI_ALLEFT, width=12, where=par)
                right = uix.GetContainer('sccright', align=uix.UI_ALCLIENT, where=par)

                # The movers: three leaderboards of at most three (sccDeskMovers), tall
                # enough for the header and all three rows of 24, so no scroll bar.
                cards = uix.GetContainer('scccards', align=uix.UI_ALTOP, height=110, where=left)
                self.sr.cards = []
                self.sr.cardBoxes = []
                for (key, tint) in (('up', (0.2, 0.8, 0.3, 0.10)), ('down', (0.9, 0.3, 0.3, 0.10)), ('active', (0.9, 0.75, 0.3, 0.10))):
                    box = uix.GetContainer('card' + key, align=uix.UI_ALLEFT, width=122, where=cards)
                    inner = uix.GetContainer('in', align=uix.UI_ALCLIENT, where=box, left=2, top=2)
                    sc = xtriui.Scroll(inner)
                    sc.Startup()
                    sc.multiSelect = 0
                    _SXFill(box, tint)
                    self.sr.cards.append((key, sc))
                    self.sr.cardBoxes.append(box)
                uix.GetContainer('push', align=uix.UI_ALTOP, height=6, where=left)

                find = uix.GetContainer('sccfind', align=uix.UI_ALTOP, height=24, where=left)
                self.sr.find = uix.GetEdit('sccfind', find, None, left=0, top=2, width=240, callback=self.SearchChanged)
                self.sr.findClear = uix.GetButton(find, 'Clear', left=246, top=2, func=self.ClearSearch, args=(None,))
                top = uix.GetContainer('scccomposite', align=uix.UI_ALTOP, height=20, where=left)
                self.sr.composite = self.Wrap(top, 11, 3)
                self.sr.board = xtriui.Scroll(uix.GetContainer('sccboard', align=uix.UI_ALCLIENT, where=left))
                self.sr.board.Startup()
                self.sr.board.multiSelect = 0

                # The stock card.
                card = uix.GetContainer('scccard', align=uix.UI_ALTOP, height=96, where=right)
                self.sr.logo = uix.GetContainer('scclogo', align=uix.UI_ALNONE, width=64, height=64, left=0, top=2, where=card)
                btns = uix.GetContainer('sccbtns', align=uix.UI_ALBOTTOM, height=24, where=card)
                b1 = uix.GetButton(btns, '   BUY   ', left=74, top=0, func=self.GoTrade, args=(1,))
                b2 = uix.GetButton(btns, '   SELL   ', left=80 + b1.width, top=0, func=self.GoTrade, args=(0,))
                x = 96 + b1.width + b2.width
                self.sr.watchBox = uix.GetContainer('sccwatchbtn', align=uix.UI_ALNONE, width=110, height=24, left=x, top=0, where=btns)
                uix.GetButton(btns, 'Open the stock page', left=x + 116, top=0, func=self.OpenStock, args=(None,))
                ct = self.Client('scccardtext', card, 74, 0)
                self.sr.head = self.Wrap(ct, 14)
                self.sr.price = self.Wrap(ct, 20, 2)
                self.sr.fair = self.Wrap(ct, 11, 2)
                uix.GetContainer('push', align=uix.UI_ALTOP, height=6, where=right)

                tabs = form.TabGroup(uix.GetContainer('scctabs', align=uix.UI_ALTOP, height=18, where=right))
                qp = uix.GetContainer('sccquote', where=right)
                cp = uix.GetContainer('sccchart', where=right)
                tp = uix.GetContainer('sccorder', where=right)
                lp = uix.GetContainer('scclisting', where=right)
                pp = uix.GetContainer('sccmine', where=right)
                self.BuildQuote(qp)
                self.BuildChart(cp)
                self.BuildOrder(tp)
                self.BuildListing(lp)
                self.BuildMine(pp)
                # No group id: the tab group then keeps nothing in settings.
                self.sr.tabs = tabs.Startup([['Overview', qp, self, 'overview'], ['Chart', cp, self, 'chart'], ['Order', tp, self, 'order'], ['Listing', lp, self, 'listing'], ['Portfolio', pp, self, 'mine']], None)

            def Scroll(self, where, name, align, height, caption):
                box = uix.GetContainer(name, align=align, height=height, where=where)
                if caption:
                    uix.GetText(caption, uix.GetContainer('cap', align=uix.UI_ALTOP, height=16, where=box), left=0, top=2, autoWidth=1, autoHeight=1, fontsize=10, hspace=1, uppercase=1)
                s = xtriui.Scroll(uix.GetContainer('scroll', align=uix.UI_ALCLIENT, where=box))
                s.Startup()
                s.multiSelect = 0
                return s

            def BuildQuote(self, qp):
                lft = uix.GetContainer('qleft', align=uix.UI_ALLEFT, width=540, where=qp)
                self.sr.qleft = lft
                uix.GetContainer('push', align=uix.UI_ALLEFT, width=12, where=qp)
                news = uix.GetContainer('qnews', align=uix.UI_ALCLIENT, where=qp)

                facts = uix.GetContainer('facts', align=uix.UI_ALTOP, height=54, where=lft)
                self.sr.factsBox = facts
                self.sr.facts = self.Wrap(facts, 11, 4)
                books = uix.GetContainer('books', align=uix.UI_ALTOP, height=170, where=lft)
                sl = uix.GetContainer('sellers', align=uix.UI_ALLEFT, width=265, where=books)
                self.sr.sellers = sl
                uix.GetContainer('push', align=uix.UI_ALLEFT, width=10, where=books)
                bl = uix.GetContainer('buyers', align=uix.UI_ALCLIENT, where=books)
                self.sr.asks = self.Scroll(sl, 'asks', uix.UI_ALCLIENT, 0, 'Selling (cheapest first)')
                self.sr.bids = self.Scroll(bl, 'bids', uix.UI_ALCLIENT, 0, 'Buying (highest first)')
                uix.GetContainer('push', align=uix.UI_ALTOP, height=8, where=lft)
                self.sr.trades = self.Scroll(lft, 'lasttrades', uix.UI_ALCLIENT, 0, 'Last trades')

                # The news box: its own framed panel, the company's news or the whole wire.
                inner = uix.GetContainer('newsin', align=uix.UI_ALCLIENT, where=news, left=6, top=6)
                head = uix.GetContainer('newshead', align=uix.UI_ALTOP, height=24, where=inner)
                uix.GetText('NEWS', head, left=0, top=5, autoWidth=1, autoHeight=1, fontsize=12, hspace=2)
                b = uix.GetButton(head, 'This company', left=60, top=1, func=self.NewsMode, args=('company',))
                uix.GetButton(head, 'Exchange wire', left=66 + b.width, top=1, func=self.NewsMode, args=('wire',))
                self.sr.newsWhat = self.Wrap(inner, 10, 2)
                uix.GetContainer('push', align=uix.UI_ALTOP, height=4, where=inner)
                self.sr.news = xtriui.Scroll(uix.GetContainer('newsscroll', align=uix.UI_ALCLIENT, where=inner))
                self.sr.news.Startup()
                self.sr.news.multiSelect = 0
                _SXFrame(news, (1.0, 1.0, 1.0, 0.25))
                _SXFill(news, (0.0, 0.0, 0.0, 0.35))

            def BuildChart(self, cp):
                opts = uix.GetContainer('opts', align=uix.UI_ALBOTTOM, height=38, where=cp)
                ranges = [['Week', 7], ['Month', 30], ['3 Months', 90], ['Year', 365]]
                uix.GetCombo('Range', opts, ranges, 'sccrange', self.days, self.ChangeRange, top=16, left=0)
                self.sr.chartNote = self.Wrap(self.Client('note', opts, 110, 0), 10, 14)
                self.sr.chart = uix.GetContainer('chart', align=uix.UI_ALCLIENT, where=cp)

            # -- the order form, the market dialog's pipeline: price, shares, duration --
            def FormRow(self, par, label, height=22):
                row = uix.GetContainer('row', align=uix.UI_ALTOP, height=height, where=par)
                if label:
                    uix.GetText(label, row, align=uix.UI_ALNONE, width=_sxLabelW, height=12, left=0, top=7, fontsize=9, hspace=2, uppercase=1)
                return row

            def FormValue(self, row, fontsize, text='-'):
                # A figure right of the label column, as wide as the form allows (Fit).
                t = uix.GetText(text, row, align=uix.UI_ALNONE, left=_sxLabelW, top=4, width=380, autoHeight=1, fontsize=fontsize)
                self.sr.formTexts.append((t, _sxLabelW + 8))
                return t

            def BuildOrder(self, tp):
                self.sr.formTexts = []
                frm = uix.GetContainer('orderform', align=uix.UI_ALLEFT, width=500, where=tp)
                self.sr.frm = frm
                self.sr.frmPush = uix.GetContainer('push', align=uix.UI_ALLEFT, width=16, where=tp)
                what = uix.GetContainer('orderwhat', align=uix.UI_ALCLIENT, where=tp)
                uix.GetContainer('push', align=uix.UI_ALTOP, height=6, where=frm)

                title = self.FormRow(frm, None, 40)
                self.sr.orderLogo = uix.GetContainer('orderlogo', align=uix.UI_ALNONE, width=32, height=32, left=0, top=2, where=title)
                self.sr.orderTitle = uix.GetText('', title, align=uix.UI_ALNONE, left=42, top=8, width=440, autoHeight=1, fontsize=16)
                self.sr.formTexts.append((self.sr.orderTitle, 42))

                row = self.FormRow(frm, 'Side')
                b = uix.GetButton(row, '  Buy  ', left=_sxLabelW, top=1, func=self.SetSide, args=(1,))
                uix.GetButton(row, '  Sell  ', left=_sxLabelW + b.width + 4, top=1, func=self.SetSide, args=(0,))

                row = self.FormRow(frm, 'Price per share')
                self.sr.limitPrice = uix.GetEdit('sccprice', row, None, left=_sxLabelW, top=2, width=110, ints=(1, 2000000000), callback=self.TicketChanged, align=uix.UI_ALNONE)
                uix.GetText('ISK', row, align=uix.UI_ALNONE, left=_sxLabelW + 116, top=5, autoWidth=1, autoHeight=1, fontsize=11)
                x = _sxLabelW + 146
                for (caption, how) in (('Best', 0), ('-1%', -1), ('+1%', 1)):
                    b = uix.GetButton(row, caption, left=x, top=1, func=self.NudgePrice, args=(how,))
                    x = x + b.width + 2

                self.sr.bestAsk = self.FormValue(self.FormRow(frm, 'Best seller', 18), 11, '')
                self.sr.bestBid = self.FormValue(self.FormRow(frm, 'Best buyer', 18), 11, '')

                row = self.FormRow(frm, 'Shares')
                self.sr.qty = uix.GetEdit('sccqty', row, None, left=_sxLabelW, top=2, width=110, ints=(1, 1000000000), callback=self.TicketChanged, align=uix.UI_ALNONE)
                x = _sxLabelW + 116
                for (caption, add) in (('+1', 1), ('+10', 10), ('+100', 100), ('Max', -1)):
                    b = uix.GetButton(row, caption, left=x, top=1, func=self.AddShares, args=(add,))
                    x = x + b.width + 2

                row = self.FormRow(frm, 'Duration')
                self.sr.dur = xtriui.Combo(uix.GetContainer('sccdur', where=row, height=16, width=110, left=_sxLabelW, top=3, align=uix.UI_ALNONE, pickable=1))
                self.sr.dur.Startup(_sxDurations)
                self.sr.dur.SelectItemByValue(0)
                self.sr.dur.OnChange = self.TicketChanged

                self.FormRow(frm, None, 8)
                self.sr.feeT = self.FormValue(self.FormRow(frm, "Broker's fee", 18), 11)
                self.sr.taxT = self.FormValue(self.FormRow(frm, 'Sales tax', 18), 11)
                self.sr.totalT = self.FormValue(self.FormRow(frm, 'Total', 30), 18)
                self.FormRow(frm, None, 6)
                self.sr.placeRow = self.FormRow(frm, None, 26)

                inner = uix.GetContainer('whatin', align=uix.UI_ALCLIENT, where=what, left=8, top=8)
                self.Wrap(inner, 12, 0, 'WHAT HAPPENS')
                self.sr.what = self.Wrap(inner, 12, 8, 'Pick a price, how many shares and how long the order waits.')
                _SXFrame(what, (1.0, 1.0, 1.0, 0.25))
                _SXFill(what, (0.0, 0.0, 0.0, 0.35))
                self.FillPlaceButton()

            def BuildMine(self, pp):
                self.sr.scoreBox = uix.GetContainer('score', align=uix.UI_ALTOP, height=44, where=pp)
                self.sr.score = self.Wrap(self.sr.scoreBox, 14, 2)
                self.sr.summaryBox = uix.GetContainer('summary', align=uix.UI_ALTOP, height=34, where=pp)
                self.sr.summary = self.Wrap(self.sr.summaryBox, 11, 2)
                self.sr.holdings = self.Scroll(pp, 'holdings', uix.UI_ALTOP, 120, 'Your shares')
                box = uix.GetContainer('ordersbox', align=uix.UI_ALTOP, height=120, where=pp)
                ob = uix.GetContainer('btns', align=uix.UI_ALBOTTOM, height=24, where=box)
                uix.GetButton(ob, 'Cancel the selected order', left=0, top=2, func=self.CancelSelected, args=(None,))
                self.sr.orders = self.Scroll(box, 'orders', uix.UI_ALCLIENT, 0, 'Waiting to be filled')
                self.sr.stops = self.Scroll(pp, 'stops', uix.UI_ALTOP, 70, 'Automatic orders (they run until they fire or expire)')
                self.sr.mytrades = self.Scroll(pp, 'mytrades', uix.UI_ALCLIENT, 0, 'Your recent trades')

            # -- the Listing tab: the pilot's corporation and the Commission ----------
            #  Who may apply is the server's to say (the CEO or a Director, from the
            #  game's own records); the tab shows the Apply row only when it says so.
            def BuildListing(self, lp):
                self.sr.lstStatusBox = uix.GetContainer('lststatus', align=uix.UI_ALTOP, height=40, where=lp)
                self.sr.lstStatus = self.Wrap(self.sr.lstStatusBox, 13, 2, 'Asking the Commission...')
                self.sr.lstWarnBox = uix.GetContainer('lstwarn', align=uix.UI_ALTOP, height=6, where=lp)
                self.sr.lstWarn = self.Wrap(self.sr.lstWarnBox, 11, 2)
                apply = uix.GetContainer('lstapply', align=uix.UI_ALBOTTOM, height=40, where=lp)
                self.sr.lstApply = apply
                self.sr.lstRow = uix.GetContainer('lstrow', align=uix.UI_ALTOP, height=0, where=apply)
                self.sr.lstNote = self.Wrap(apply, 10, 4)
                self.sr.lstSector = None
                self.sr.lstChecks = self.Scroll(lp, 'lstchecks', uix.UI_ALCLIENT, 0, 'What the Commission requires')

            def QueueListing(self):
                self.Want('listing', 'listing', self.RefreshListing)

            def RefreshListing(self):
                if self.Gone():
                    return
                sr = self.sr
                r = _SXCall('GetListing')
                if r is None:
                    self.SetText(self.sr.lstStatus, 'The Stock Exchange desk did not answer.')
                    return
                if not r['ok']:
                    self.SetText(self.sr.lstStatus, r['reason'])
                    return
                self.lst = r
                self.lstPending = None
                if not r['playerCorp']:
                    self.SetText(self.sr.lstStatus, r['status'])
                    self.SetText(self.sr.lstWarn, '')
                    self.SetText(self.sr.lstNote, '')
                    self.FillListingApply()
                    self.LoadList(sr.lstChecks, [], ['Requirement', 'Needs', 'Has', 'Status'])
                    return
                self.SetText(self.sr.lstStatus, '<b>%s [%s]</b><br>%s' % (r['name'], r['ticker'], r['status']))
                warn = r['warning']
                if warn:
                    warn = _sxDown + warn + _sxEnd
                self.SetText(self.sr.lstWarn, warn)
                self.SetText(self.sr.lstNote, r['note'])
                rows = []
                for (label, need, have, ok) in r['checks']:
                    mark = _sxUp + 'Met' + _sxEnd
                    if not ok:
                        mark = _sxDown + 'Not met' + _sxEnd
                    rows.append(('Generic', {'label': '%s<t>%s<t>%s<t>%s' % (label, need, have, mark)}))
                self.LoadList(sr.lstChecks, rows, ['Requirement', 'Needs', 'Has', 'Status'])
                self.FillListingApply()

            def FillListingApply(self):
                # The Apply row: a sector and a button, then Confirm or Back.
                r = self.lst
                row = self.sr.lstRow
                uix.Flush(row)
                self.sr.lstSector = None
                if r is None or not r.get('canApply', 0):
                    row.height = 0
                    return
                row.height = 26
                if self.lstPending is not None:
                    t = uix.GetText('List in %s and pay %s?' % (self.lstPending, _SXISK(r['fee'])), row, align=uix.UI_ALNONE, left=0, top=6, autoWidth=1, autoHeight=1, fontsize=11)
                    b = uix.GetButton(row, 'Confirm', left=t.width + 10, top=1, func=self.ConfirmListing, args=(None,))
                    uix.GetButton(row, 'Back', left=t.width + 14 + b.width, top=1, func=self.CancelListing, args=(None,))
                    return
                uix.GetText('Sector', row, align=uix.UI_ALNONE, width=_sxLabelW, height=12, left=0, top=7, fontsize=9, hspace=2, uppercase=1)
                opts = []
                for s in r['sectors']:
                    opts.append([s, s])
                c = xtriui.Combo(uix.GetContainer('lstsector', where=row, height=16, width=130, left=_sxLabelW, top=4, align=uix.UI_ALNONE, pickable=1))
                c.Startup(opts)
                if r['sector'] in r['sectors']:
                    c.SelectItemByValue(r['sector'])
                elif opts:
                    c.SelectItemByValue(opts[0][1])
                self.sr.lstSector = c
                uix.GetButton(row, 'Apply and pay %s' % _SXISK(r['fee']), left=_sxLabelW + 140, top=1, func=self.ApplyListing, args=(None,))

            def ApplyListing(self, *args):
                c = self.sr.lstSector
                if c is None:
                    return
                self.lstPending = c.GetValue()
                self.FillListingApply()

            def CancelListing(self, *args):
                self.lstPending = None
                self.FillListingApply()

            def ConfirmListing(self, *args):
                sector = self.lstPending
                if sector is None or self.busy:
                    return
                self.busy = 1
                uthread.new(self.DoApplyListing, sector)

            def DoApplyListing(self, sector):
                try:
                    try:
                        r = _SXCall('ApplyListing', sector)
                        if r is None:
                            _SXInfo('The Stock Exchange desk did not answer.')
                        elif not r['ok']:
                            _SXInfo(r['reason'])
                        else:
                            _SXInfo(r['message'])
                        self.lstPending = None
                        self.QueueListing()
                    except:
                        _SXLogErr('applying for a listing')
                finally:
                    self.busy = 0

            # -- fitting the panel to the screen ------------------------------------
            def Fit(self):
                # Run every half second by the tape's thread: cheap when nothing moved.
                par = self.par
                if par is None or getattr(par, 'destroyed', 0):
                    return
                w = par.absoluteRight - par.absoluteLeft
                if w <= 0:
                    return
                clip = self.sr.tape
                if clip is not None and not getattr(clip, 'destroyed', 0):
                    self.tapeW = clip.absoluteRight - clip.absoluteLeft
                if w != self.fitW:
                    self.fitW = w
                    self.FitColumns(w)
                    self.fitDirty = 1
                # The paragraphs are laid out again only when their boxes may have changed:
                # the panel's width moved or a tab was shown.  Every fifth second a pass
                # runs anyway, for any box that changed some other way.
                self.fitN = self.fitN + 1
                if self.fitDirty or self.fitN % 10 == 0:
                    self.fitDirty = 0
                    for t in self.wraps:
                        if not getattr(t, 'destroyed', 0):
                            t.DoResize()
                self.FitHeights()

            def FitColumns(self, w):
                sr = self.sr
                # The list column: 372 holds three movers cards of 122; narrower screens get 300.
                lw = 372
                if w < 1060:
                    lw = 300
                sr.left.width = lw
                for box in sr.cardBoxes:
                    box.width = (lw - 6) / 3
                sr.find.width = lw - 64
                sr.findClear.left = lw - 58
                r = w - lw - 12  # the stock's side
                # Overview: the books on the left, at most 540; the news box keeps 40% (260 at least).
                q = min(540, max(280, r - 12 - max(260, int(r * 0.4))))
                sr.qleft.width = q
                sr.sellers.width = (q - 10) / 2
                # Order: the form beside its explanation, or above it when they do not both fit.
                if r >= 696:
                    fw = max(400, min(500, r - 316))
                    self.stacked = 0
                    sr.frm.align = uix.UI_ALLEFT
                    sr.frm.width = fw
                    sr.frmPush.align = uix.UI_ALLEFT
                    sr.frmPush.width = 16
                else:
                    fw = r
                    self.stacked = 1
                    sr.frm.align = uix.UI_ALTOP
                    sr.frmPush.align = uix.UI_ALTOP
                    sr.frmPush.height = 8
                for (t, off) in sr.formTexts:
                    tw = max(120, fw - off - 8)
                    if t.width != tw:
                        t.width = tw
                        t.text = t.text  # lay it out at the new width
                # The footer's links wrap onto a second row rather than run off the panel.
                x = 0
                y = 0
                for b in sr.footBtns:
                    if x > 0 and x + b.width > w:
                        x = 0
                        y = y + 26
                    b.left = x
                    b.top = y + 4
                    x = x + b.width + 4
                t = sr.footText
                if x + 8 + t.width > w:
                    x = 0
                    y = y + 26
                else:
                    x = x + 8
                t.left = x
                t.top = y + 8
                sr.foot.height = y + 26

            def FitBox(self, box, labels, least):
                h = 4
                for t in labels:
                    h = h + t.top + t.height
                h = max(least, h)
                if box.height != h:
                    box.height = h

            def FitHeights(self):
                sr = self.sr
                self.FitBox(sr.op, (sr.opWho, sr.opFee, sr.opWhy), 20)
                self.FitBox(sr.factsBox, (sr.facts,), 20)
                self.FitBox(sr.scoreBox, (sr.score,), 20)
                self.FitBox(sr.summaryBox, (sr.summary,), 16)
                self.FitBox(sr.lstStatusBox, (sr.lstStatus,), 20)
                self.FitBox(sr.lstWarnBox, (sr.lstWarn,), 6)
                h = sr.lstRow.height + 8 + sr.lstNote.top + sr.lstNote.height
                if sr.lstApply.height != h:
                    sr.lstApply.height = h
                if self.stacked:
                    h = 0
                    for c in sr.frm.children:
                        if c.align in (uix.UI_ALTOP, uix.UI_ALBOTTOM):
                            h = h + c.top + c.height
                    if sr.frm.height != h:
                        sr.frm.height = h

            # -- tabs (form.TabGroup calls Load with the tab's key) ----------------
            def Load(self, key):
                self.tab = key
                self.fitDirty = 1  # its paragraphs are laid out at their box on the next Fit
                uthread.new(self.ShowTab, key)

            def ShowTab(self, key):
                if self.Gone():
                    return
                try:
                    if key == 'overview':
                        if self.quoteStale:
                            self.Want('stock', 'overview', self.FillOverviewNow)
                    elif key == 'chart':
                        self.QueueChart(1)  # drawn already unless the stock or the size changed
                    elif key == 'mine':
                        self.QueueMine()
                    elif key == 'order':
                        self.TicketChanged()
                    elif key == 'listing':
                        self.QueueListing()
                except:
                    _SXLogErr('tab ' + key)

            # -- logos --------------------------------------------------------------
            def PutLogo(self, where, corpID):
                uix.Flush(where)
                try:
                    logo = uix.GetCorpLogo(corpID, 0, align=uix.UI_ALCLIENT)
                    if logo is not None:
                        where.children.append(logo)
                except:
                    sys.exc_clear()

            # -- the operator strip ---------------------------------------------------
            def FillOperator(self, op):
                self.operator = op
                rate = op['rate']
                base = op['base']
                rateT = '<b>' + _SXRate(rate) + '</b>'
                if rate < base - 0.0000005:
                    rateT = _sxUp + rateT + _sxEnd
                elif rate > base + 0.0000005:
                    rateT = _sxDown + rateT + _sxEnd
                self.SetText(self.sr.opWho, op['who'])
                self.SetText(self.sr.opFee, 'Your broker fee here: %s of an order (base %s); Immediate orders pay it only on what trades.    Sales tax: %s of what you sell, to the Commission.' % (rateT, _SXRate(base), _SXRate(op['tax'])))
                self.SetText(self.sr.opWhy, op['why'])

            # -- the movers cards -------------------------------------------------------
            def FillCards(self, mv):
                for (key, sc) in self.sr.cards:
                    title = {'up': 'TOP GAINERS', 'down': 'TOP LOSERS', 'active': 'MOST ACTIVE'}[key]
                    out = []
                    for m in mv[key]:
                        (corpID, ticker, change, vol, name, price) = m
                        if key == 'active':
                            what = _sxGold + _SXInt(vol) + _sxEnd
                        else:
                            what = _SXPct(change, 1)
                        out.append(('Corporation', {
                            'corporationID': corpID, 'corpID': corpID, 'label': '<t><b>%s</b><t>%s' % (ticker, what),
                            'hint': '%s: %s ISK' % (name, _SXInt(price)), 'OnClick': self.BoardClick}))
                    self.LoadList(sc, out, ['', title, ''], 1, 'Quiet so far today', 24)

            # -- the live tape ------------------------------------------------------------
            def TapeLoop(self):
                if self.tapeRunning:
                    return
                self.tapeRunning = 1
                try:
                    fails = 0
                    last = _SXNow()
                    while not self.Gone():
                        blue.pyos.synchro.Sleep(_sxTapeTick)
                        now = _SXNow()
                        dt = min(0.5, max(0.0, now - last))
                        last = now
                        if self.fitOK and now - self.fitAt >= 0.5:
                            self.fitAt = now
                            try:
                                self.Fit()
                            except:
                                self.fitOK = 0  # one report, then the layout stays as it is
                                _SXLogErr('fitting the desk to the screen')
                        try:
                            self.TapeStep(dt)
                            fails = 0
                        except:
                            fails = fails + 1
                            if fails == 1:
                                _SXLogErr('the tape')  # one report per run of failures
                            if fails >= 60:
                                return  # three seconds of nothing but failures: the tape stops
                finally:
                    self.tapeRunning = 0

            def TapeStep(self, dt):
                # The strip moves by the time that passed; the items keep their places on
                # it.  Fit measures the clip's width, so a tick reads no layout.
                strip = self.sr.tapeStrip
                if strip is None or getattr(strip, 'destroyed', 0):
                    return
                w = self.tapeW
                if w <= 0:
                    return
                self.stripX = self.stripX - dt * _sxTapeSpeed
                x = int(self.stripX)
                if x != strip.left:
                    strip.left = x
                keep = []
                end = 0
                for t in self.tapeItems:
                    right = x + t.left + t.width
                    if right < 0:
                        try:
                            strip.children.remove(t)
                        except:
                            sys.exc_clear()
                        continue
                    keep.append(t)
                    end = max(end, right)
                self.tapeItems = keep
                if end < w:
                    text = self.NextTapeText()
                    if text:
                        t = uix.GetText(text, strip, align=uix.UI_ALNONE, left=max(w, end + 28) - x, top=4, autoWidth=1, autoHeight=1, fontsize=11, singleLine=1)
                        self.tapeItems.append(t)
                if x < _sxTapeRebase:
                    # Pull the strip back to 0 with its items, so it never runs off its width.
                    for t in self.tapeItems:
                        t.left = t.left + x
                    self.stripX = self.stripX - x
                    strip.left = 0

            def NextTapeText(self):
                if self.tapeQueue:
                    return self.tapeQueue.pop(0)
                if not self.quotes:
                    return ''
                if self.quoteAt >= len(self.quotes):
                    self.quoteAt = 0
                (corpID, ticker, price, change) = self.quotes[self.quoteAt]
                self.quoteAt = self.quoteAt + 1
                return '%s%s%s %s %s' % (_sxGold, ticker, _sxEnd, _SXInt(price), _SXPct(change, 1))

            def LiveTick(self):
                # 1 when the server answered, 0 when it did not (Tick backs off).  The
                # quotes the tape scrolls between trades are asked for only when the last
                # ones are old: most polls carry just the new trades.
                now = _SXNow()
                wantQuotes = now - self.quotesAt >= _sxQuotesEvery
                r = _SXCall('GetLive', self.cursor, wantQuotes)
                if r is None or not r['ok']:
                    return 0
                if self.Gone():
                    return 1
                first = self.cursor == 0
                self.cursor = r['cursor']
                if r['quotes']:
                    self.quotes = list(r['quotes'])
                    self.quotesAt = now
                if first:
                    return 1  # the backlog is old news: the tape starts from now
                changed = 0
                byID = {}
                for i in range(len(self.rows)):
                    byID[self.rows[i][0]] = i
                for (tradeID, corpID, ticker, qty, price, change) in r['trades']:
                    self.tapeQueue.append('<b>%s%s%s %s @ %s %s</b>' % (_sxGold, ticker, _sxEnd, _SXInt(qty), _SXInt(price), _SXPct(change, 1)))
                    self.flash[corpID] = now + _sxFlashFor
                    # The tape is fresher than the board memo: LoadBoard keeps this price.
                    self.livePx[corpID] = (price, change, now)
                    if byID.has_key(corpID):
                        row = list(self.rows[byID[corpID]])
                        row[3] = price
                        row[4] = change
                        self.rows[byID[corpID]] = tuple(row)
                        changed = 1
                if len(self.tapeQueue) > 60:
                    self.tapeQueue = self.tapeQueue[-60:]
                if changed:
                    self.treeStale = 1
                    self.TreeIfQuiet()
                return 1

            # -- the tree -------------------------------------------------------------------
            def LoadBoard(self, b):
                self.urls = b['urls']
                # The board comes from a memo up to ten seconds old: a price the tape set
                # since then stays, so the tree does not step back and forth.
                now = _SXNow()
                for (corpID, v) in self.livePx.items():
                    if now - v[2] >= 20.0:
                        del self.livePx[corpID]
                faded = 0
                for (corpID, until) in self.flash.items():
                    if until <= now:
                        del self.flash[corpID]
                        faded = 1
                rows = list(b['rows'])
                for i in range(len(rows)):
                    lp = self.livePx.get(rows[i][0], None)
                    if lp is not None:
                        row = list(rows[i])
                        row[3] = lp[0]
                        row[4] = lp[1]
                        rows[i] = tuple(row)
                if faded or rows != self.rows or self.treeAt == 0.0:
                    self.treeStale = 1
                self.rows = rows
                self.sectors = b['sectors']
                watch = list(b['watch'])
                if watch != self.watch:
                    self.treeStale = 1
                self.watch = watch
                comp = b['composite']
                prev = b['compositePrev']
                line = 'COMPOSITE  <b>%.1f</b>' % comp
                if prev > 0:
                    line = line + '  ' + _SXPct(comp / prev - 1.0, 2)
                line = line + '   ' + str(len(b['rows'])) + ' listed'
                self.SetText(self.sr.composite, line)
                self.FillOperator(b['operator'])
                self.Want('board', 'cards', self.FillCards, b['movers'])
                self.TreeIfQuiet()
                if not b['rows']:
                    self.SetText(self.sr.head, 'No corporation is listed on the exchange today.')
                self.FillWatchButton()
                self.SetPolls(b)

            def SetPolls(self, b):
                # How often to poll is the server's to say (scc.deskLiveMs, scc.deskBoardMs),
                # so a busy server can slow every open desk without a new patch.
                try:
                    live = int(b.get('livePollMs', 3000) or 3000)
                    board = int(b.get('boardPollMs', 12000) or 12000)
                except:
                    sys.exc_clear()
                    return
                live = max(1000, live)
                self.boardEvery = max(1, int(round(float(max(live, board)) / live)))
                if live == self.liveMs:
                    return
                self.liveMs = live
                if self.timer is not None and not self.closed:
                    try:
                        self.timer.KillTimer()
                    except:
                        sys.exc_clear()
                    self.timer = _sxBase.AutoTimer(live, self.Tick)

            def Row(self, r, gi, now):
                (corpID, ticker, name, price, change, vol, cap, fair, up, hasFair, halted, sector) = r
                if halted:
                    chg = _sxDown + 'HALT' + _sxEnd
                else:
                    chg = _SXPct(change, 1)
                star = ''
                if corpID in self.watch:
                    star = ' ' + _sxGold + '*' + _sxEnd
                priceT = _SXInt(price)
                if self.flash.get(corpID, 0) > now:
                    priceT = '<color=0xffffffff><b>' + priceT + '</b>' + _sxEnd
                label = '<t>%s%s<t>%s<t>%s' % (ticker, star, priceT, chg)
                return ('Corporation', {
                    'corporationID': corpID, 'corpID': corpID,
                    'label': label, 'hint': '%s (%s): %s' % (name, ticker, sector),
                    'selected': corpID == self.corpID,
                    'OnClick': self.TreeClick, 'OnDblClick': self.TreeDblClick, 'OnGetMenu': self.BoardMenu,
                    'sort_Stock': (gi, 1, ticker), 'sort_Last': (gi, 1, price), 'sort_Change': (gi, 1, change)})

            def GroupRow(self, key, caption, count, gi):
                sign = '+'
                if self.open.get(key, 0) or key == 'find':
                    sign = '-'
                label = '<t><b>[%s] %s</b><t><t>%s' % (sign, caption, count)
                return ('Generic', {
                    'label': label, 'groupKey': key, 'OnClick': self.GroupClick, 'OnDblClick': self.GroupClick,
                    'sort_Stock': (gi, 0, ''), 'sort_Last': (gi, 0, 0), 'sort_Change': (gi, 0, 0)})

            def LoadTree(self):
                self.treeStale = 0
                self.treeAt = _SXNow()
                rows = self.rows
                byID = {}
                for r in rows:
                    byID[r[0]] = r
                groups = []
                q = self.search.strip().lower()
                if q:
                    found = []
                    for r in rows:
                        if r[1].lower().find(q) >= 0 or r[2].lower().find(q) >= 0:
                            found.append(r)
                    groups.append(('find', 'Matches for "' + self.search.strip() + '"', found, 1))
                else:
                    w = []
                    for corpID in self.watch:
                        if byID.has_key(corpID):
                            w.append(byID[corpID])
                    groups.append(('watch', 'Watchlist', w, self.open.get('watch', 0)))
                    h = []
                    for corpID in self.held:
                        if byID.has_key(corpID):
                            h.append(byID[corpID])
                    groups.append(('held', 'My shares', h, self.open.get('held', 0)))
                    for name in self.sectors:
                        s = []
                        for r in rows:
                            if r[11] == name:
                                s.append(r)
                        s.sort(_SXByChange)
                        groups.append(('sector:' + name, name, s, self.open.get('sector:' + name, 0)))
                now = _SXNow()
                out = []
                gi = 0
                for (key, caption, members, isOpen) in groups:
                    gi = gi + 1
                    out.append(self.GroupRow(key, caption, len(members), gi))
                    if isOpen:
                        if not members and key == 'watch':
                            out.append(('Generic', {'label': '<t>   Star a stock to keep it here.', 'sort_Stock': (gi, 1, ''), 'sort_Last': (gi, 1, 0), 'sort_Change': (gi, 1, 0)}))
                        for r in members:
                            out.append(self.Row(r, gi, now))
                self.LoadList(self.sr.board, out, ['', 'Stock', 'Last', 'Change'], 0, None, 24)

            def GroupClick(self, entry, *args):
                self.Touch()
                key = entry.sr.node.groupKey
                if key == 'find':
                    return
                self.open[key] = not self.open.get(key, 0)
                self.QueueTree()

            def SearchChanged(self, *args):
                try:
                    self.search = self.sr.find.GetValue() or ''
                    self.QueueTree()
                except:
                    _SXLogErr('search')

            def ClearSearch(self, *args):
                self.sr.find.SetValue('')
                self.search = ''
                self.QueueTree()

            def EntryCorp(self, entry):
                node = entry.sr.node
                return getattr(node, 'corpID', 0) or getattr(node, 'corporationID', 0)

            # A click only asks for the stock (QueueSelect): the worker fetches it
            # once for a burst of clicks.  A row of the tree is marked by the scroll
            # itself, so a tree click reloads no tree under the mouse; a click
            # anywhere else (a movers card, the wire, a holding) moves the mark.
            def BoardClick(self, entry, *args):
                self.Touch()
                corpID = self.EntryCorp(entry)
                if corpID:
                    self.QueueSelect(corpID)

            def BoardDblClick(self, entry, *args):
                self.Touch()
                corpID = self.EntryCorp(entry)
                if corpID:
                    self.QueueSelect(corpID)
                    self.sr.tabs.ShowPanelByName('Chart')

            def TreeClick(self, entry, *args):
                self.Touch()
                corpID = self.EntryCorp(entry)
                if corpID:
                    self.QueueSelect(corpID, 0)

            def TreeDblClick(self, entry, *args):
                self.Touch()
                corpID = self.EntryCorp(entry)
                if corpID:
                    self.QueueSelect(corpID, 0)
                    self.sr.tabs.ShowPanelByName('Chart')

            def BoardMenu(self, entry, *args):
                self.Touch()
                corpID = self.EntryCorp(entry)
                if not corpID:
                    return []
                star = ('Add to watchlist', self.MenuWatch, (corpID, 1))
                if corpID in self.watch:
                    star = ('Remove from watchlist', self.MenuWatch, (corpID, 0))
                m = [('Buy...', self.MenuTrade, (corpID, 1)), ('Sell...', self.MenuTrade, (corpID, 0)), star, ('Open the stock page', self.OpenStock, (corpID,)), None]
                try:
                    m = m + eve.LocalSvc('menu').GetMenuFormItemIDTypeID(corpID, _sxCorpType)
                except:
                    sys.exc_clear()
                    m.append(('Show Info', self.ShowCorp, (corpID,)))
                return m

            def ShowCorp(self, corpID):
                eve.LocalSvc('info').ShowInfo(_sxCorpType, corpID)

            def MenuTrade(self, corpID, isBuy):
                self.Want('stock', 'select', self.SelectAnd, corpID, self.GoTrade, isBuy)

            # -- the watchlist --------------------------------------------------------
            def FillWatchButton(self):
                key = (self.corpID, self.corpID in self.watch)
                if key == self.watchKey:
                    return
                self.watchKey = key
                par = self.sr.watchBox
                uix.Flush(par)
                if not self.corpID:
                    return
                if self.corpID in self.watch:
                    uix.GetButton(par, '* Watching', left=0, top=0, func=self.ToggleWatch, args=(None,))
                else:
                    uix.GetButton(par, 'Watch', left=0, top=0, func=self.ToggleWatch, args=(None,))

            def ToggleWatch(self, *args):
                if self.corpID:
                    uthread.new(self.SetWatch, self.corpID, not (self.corpID in self.watch))

            def MenuWatch(self, corpID, on):
                uthread.new(self.SetWatch, corpID, on)

            def SetWatch(self, corpID, on):
                try:
                    r = _SXCall('Watch', corpID, on)
                    if r is None:
                        _SXInfo('The Stock Exchange desk did not answer.')
                        return
                    if not r['ok']:
                        _SXInfo(r['reason'])
                        return
                    self.watch = list(r['watch'])
                    if on:
                        self.open['watch'] = 1
                    self.QueueTree()
                    self.FillWatchButton()
                except:
                    _SXLogErr('the watchlist')

            # -- one stock ----------------------------------------------------------
            def Select(self, corpID, markTree=1):
                # Only from the stock lane (QueueSelect, QueueRefresh): never two at once.
                if self.Gone():
                    return
                changed = corpID != self.corpID
                self.corpID = corpID
                st = _SXCall('GetStock', corpID)
                if st is None:
                    self.SetText(self.sr.head, 'The Stock Exchange desk did not answer.')
                    return
                if not st['ok']:
                    self.SetText(self.sr.head, st['reason'])
                    return
                self.stock = st
                self.FillCard(st)
                # The Overview's books, trades and news are filled only while it shows;
                # otherwise they wait for the tab to open.
                if self.tab == 'overview':
                    self.FillOverview(st)
                else:
                    self.quoteStale = 1
                self.FillWatchButton()
                self.FillOrderStock(st, changed)
                if changed:
                    self.chartFor = None
                    if self.tab == 'chart':
                        self.DrawChart(0)
                    if markTree:
                        self.QueueTree()  # the selection mark follows

            def FillCard(self, st):
                # The stock card above the tabs: always on screen.
                if self.logoFor != st['corpID']:
                    self.PutLogo(self.sr.logo, st['corpID'])
                    self.logoFor = st['corpID']
                rating = ''
                if st['grade']:
                    rating = '      Commission rating <b>' + st['grade'] + '</b>'
                self.SetText(self.sr.head, '<b>%s</b>  %s%s' % (st['ticker'], st['name'], rating))
                arrow = ''
                if st['change'] > 0.00005:
                    arrow = _sxUp + '  up ' + _sxEnd
                elif st['change'] < -0.00005:
                    arrow = _sxDown + '  down ' + _sxEnd
                price = '<b>%s</b> ISK  %s%s' % (_SXInt(st['price']), arrow, _SXPct(st['change'], 1))
                if st['halt']:
                    price = price + '    ' + _sxDown + '<b>HALTED</b>' + _sxEnd
                self.SetText(self.sr.price, price)
                if st['fair'] > 0 and st['hasFair']:
                    up = st['upside']
                    n = int(min(20, abs(up) * 40.0 + 0.5))
                    bar = '|' * n
                    if up >= 0:
                        bar = _sxUp + bar + _sxEnd
                        word = 'upside'
                    else:
                        bar = _sxDown + bar + _sxEnd
                        word = 'over'
                    self.SetText(self.sr.fair, 'Fair value (Commission) %s ISK   %s %s   %s' % (_sxGold + _SXInt(st['fair']) + _sxEnd, _SXPct(up, 0), word, bar))
                else:
                    self.SetText(self.sr.fair, 'Fair value: awaiting the Commission\'s first filing.')

            def FillOverviewNow(self):
                if self.stock is not None and not self.Gone():
                    self.FillOverview(self.stock)

            def FillOverview(self, st):
                # The Overview tab: the facts, both books, the last trades and the company's news.
                self.quoteStale = 0
                lines = []
                if st['halt']:
                    lines.append(_sxDown + '<b>TRADING HALTED.</b> ' + st['halt'] + _sxEnd)
                ask = 'nobody is selling'
                if st['bestAsk'] > 0:
                    ask = '<b>' + _SXInt(st['bestAsk']) + '</b> ISK'
                bid = 'nobody is buying'
                if st['bestBid'] > 0:
                    bid = '<b>' + _SXInt(st['bestBid']) + '</b> ISK'
                lines.append('Buy from %s    Sell for %s' % (ask, bid))
                lines.append("Today's limits %s to %s ISK (last close %s).    Traded today %s.    Market value %s." % (_SXInt(st['lo']), _SXInt(st['hi']), _SXInt(st['ref']), _SXInt(st['vol1d']), _SXISK(st['cap'])))
                lines.append('You own <b>%s</b> shares free to sell.    Wallet %s.' % (_SXInt(st['free']), _SXISK(st['wallet'])))
                self.SetText(self.sr.facts, '<br>'.join(lines))

                def levels(ls):
                    out = []
                    for (p, q, n) in ls:
                        out.append(('Generic', {'label': '%s<t>%s<t>%s' % (_SXInt(p), _SXInt(q), n), 'sort_Price': p, 'sort_Shares': q}))
                    return out
                self.LoadList(self.sr.asks, levels(st['asks']), ['Price', 'Shares', 'Orders'])
                self.LoadList(self.sr.bids, levels(st['bids']), ['Price', 'Shares', 'Orders'])
                tr = []
                for (at, when, q, p) in st['trades']:
                    tr.append(('Generic', {'label': '%s<t>%s<t>%s' % (when, _SXInt(q), _SXInt(p)), 'sort_When': at}))
                self.LoadList(self.sr.trades, tr, ['When', 'Shares', 'Price'])
                if self.newsMode == 'company':
                    self.FillCompanyNews(st)

            # -- the news box -----------------------------------------------------------
            def NewsMode(self, mode, *args):
                self.newsMode = mode
                self.Want('stock', 'news', self.SafeNews)

            def SafeNews(self):
                try:
                    if self.newsMode == 'wire':
                        self.FillWire()
                    elif self.stock is not None:
                        self.FillCompanyNews(self.stock)
                except:
                    _SXLogErr('the news')

            def FillCompanyNews(self, st):
                self.SetText(self.sr.newsWhat, st['ticker'] + ', last 30 days')
                out = []
                for (day, kind, sev, text, count) in st['events']:
                    more = ''
                    if count > 1:
                        more = '  ' + _sxGold + 'x' + str(count) + _sxEnd
                    out.append(('Generic', {'label': '%s<t>%s%s%s<t>%s%s' % (day, _SXSev(sev), kind, _sxEnd, text, more), 'hint': text}))
                self.LoadList(self.sr.news, out, ['When', 'What', 'News'], 1, 'No company news in the last 30 days.')

            def FillWire(self):
                r = _SXCall('GetWire')
                if r is None or not r['ok'] or self.Gone():
                    return
                self.SetText(self.sr.newsWhat, 'every listing, newest first')
                out = []
                for (when, corpID, ticker, kind, text, count) in r['wire']:
                    more = ''
                    if count > 1:
                        more = '  ' + _sxGold + 'x' + str(count) + _sxEnd
                    out.append(('Generic', {'label': '%s<t>%s%s%s<t>%s<t>%s%s' % (when, _sxGold, ticker, _sxEnd, kind, text, more),
                                            'hint': text, 'corpID': corpID, 'OnClick': self.BoardClick}))
                self.LoadList(self.sr.news, out, ['When', 'Stock', 'What', 'News'], 1, 'The wire is quiet.')

            # -- the chart --------------------------------------------------------
            def ChangeRange(self, combo, header, value, *args):
                self.days = value
                self.chartFor = None
                self.QueueChart(0)

            def ChartSize(self):
                ch = self.sr.chart
                w = ch.absoluteRight - ch.absoluteLeft
                h = ch.absoluteBottom - ch.absoluteTop
                if not w or not h:
                    uix.Update(ch, 'SCCDesk::ChartSize')
                    w = ch.absoluteRight - ch.absoluteLeft
                    h = ch.absoluteBottom - ch.absoluteTop
                return (w, h)

            def DrawChart(self, onlyIfResized):
                if self.Gone() or not self.corpID:
                    return
                (w, h) = self.ChartSize()
                if w < 200 or h < 120:
                    return
                want = (self.corpID, self.days, w, h)
                if onlyIfResized and self.chartFor == want:
                    return
                if _sxCD is None or _sxDraw is None:
                    uix.Flush(self.sr.chart)
                    uix.GetText('This client has no chart library: open the stock page for the chart.', self.sr.chart, left=8, top=8, width=480, autoHeight=1)
                    return
                data = _SXCall('GetChart', self.corpID, self.days)
                if data is None or not data['ok']:
                    return
                buf = _SXChartPNG(data, w, h)
                if self.Gone():
                    return
                uix.Flush(self.sr.chart)
                surface = eve.triapp.tridev.CreateOffscreenPlainSurface(w, h, trinity.TRIFMT_A8R8G8B8, trinity.TRIPOOL_SYSTEMMEM)
                surface.LoadSurfaceFromFileInMemory(buf)
                sprite = _sxDraw.Sprite(parent=self.sr.chart, align=uix.UI_ALCLIENT)
                sprite.texture.AttachSurface(surface)
                sprite.Invalidate()
                self.chartFor = want
                note = 'Candles: the day\'s open, high, low and close.  Shaded: today\'s trading limits.'
                if data['fair'] > 0:
                    note = note + '  Dashed: fair value.'
                if data['marks']:
                    note = note + '  ' + _sxGold + 'Gold' + _sxEnd + ': company news.'
                self.SetText(self.sr.chartNote, note)

            # -- the order form ---------------------------------------------------------
            def GoTrade(self, isBuy, *args):
                try:
                    self.SetSide(isBuy)
                    self.sr.tabs.ShowPanelByName('Order')
                except:
                    _SXLogErr('opening the order form')

            def SetSide(self, isBuy, *args):
                self.side = isBuy
                self.PutPrice()
                self.FillOrderTitle()
                self.FillPlaceButton()
                self.TicketChanged()

            def FillOrderTitle(self):
                st = self.stock
                if st is None:
                    self.SetText(self.sr.orderTitle, 'Pick a company on the left.')
                    return
                if self.side:
                    side = _sxUp + '<b>BUY</b>' + _sxEnd
                else:
                    side = _sxDown + '<b>SELL</b>' + _sxEnd
                self.SetText(self.sr.orderTitle, '%s  <b>%s</b>  %s' % (side, st['ticker'], st['name']))

            def FillPlaceButton(self):
                key = self.side
                if key == self.placeKey:
                    return
                self.placeKey = key
                par = self.sr.placeRow
                uix.Flush(par)
                caption = '     Place sell order     '
                if self.side:
                    caption = '     Place buy order     '
                uix.GetButton(par, caption, left=_sxLabelW, top=1, func=self.Confirm, args=(None,))

            def FillOrderStock(self, st, changed):
                if self.orderLogoFor != st['corpID']:
                    self.PutLogo(self.sr.orderLogo, st['corpID'])
                    self.orderLogoFor = st['corpID']
                self.FillOrderTitle()
                (ask, bid) = self.BookTops(st)
                self.SetText(self.sr.bestAsk, ask)
                self.SetText(self.sr.bestBid, bid)
                if changed:
                    self.previewed = None
                    self.PutPrice()
                    self.TicketChanged()

            def BookTops(self, st):
                ask = 'nobody is selling'
                if st['asks']:
                    (p, q, n) = st['asks'][0]
                    ask = '<b>%s</b> ISK   (%s on offer)' % (_SXInt(p), _SXInt(q))
                bid = 'nobody is buying'
                if st['bids']:
                    (p, q, n) = st['bids'][0]
                    bid = '<b>%s</b> ISK   (%s wanted)' % (_SXInt(p), _SXInt(q))
                return (ask, bid)

            def PutPrice(self):
                # The market's default: a buy at the cheapest seller, a sell at the highest buyer.
                st = self.stock
                if st is None:
                    return
                if self.side:
                    p = st['bestAsk']
                else:
                    p = st['bestBid']
                if p <= 0:
                    p = st['price']
                if p > 0:
                    self.sr.limitPrice.SetValue(str(int(p)))

            def NudgePrice(self, how, *args):
                try:
                    if how == 0:
                        self.PutPrice()
                    else:
                        p = self.EditInt(self.sr.limitPrice)
                        if p > 0:
                            self.sr.limitPrice.SetValue(str(max(1, int(round(p * (1.0 + 0.01 * how))))))
                    self.TicketChanged()
                except:
                    _SXLogErr('the price')

            def EditInt(self, edit):
                try:
                    return int(edit.GetValue())
                except:
                    sys.exc_clear()
                    return 0

            def AddShares(self, add, *args):
                try:
                    if add > 0:
                        self.sr.qty.SetValue(str(self.EditInt(self.sr.qty) + add))
                    else:
                        self.sr.qty.SetValue(str(self.MaxShares()))
                    self.TicketChanged()
                except:
                    _SXLogErr('share count')

            def MaxShares(self):
                # As many as the wallet buys at the price (fee included), or every free share.
                st = self.stock
                if st is None:
                    return 0
                if not self.side:
                    return int(st['free'])
                p = self.EditInt(self.sr.limitPrice)
                if p <= 0:
                    return 0
                return int(st['wallet'] / (p * (1.0 + st['brokerFee'])))

            def Ticket(self):
                return (self.corpID, self.side, self.EditInt(self.sr.qty), self.EditInt(self.sr.limitPrice), int(self.sr.dur.GetValue()))

            def TicketChanged(self, *args):
                # A live preview, once the pilot stops changing the ticket for a moment.
                if self.previewed is not None and self.Ticket() != self.previewed:
                    self.previewed = None
                self.ticketSeq = self.ticketSeq + 1
                uthread.new(self.LivePreview, self.ticketSeq)

            def LivePreview(self, seq):
                blue.pyos.synchro.Sleep(350)
                if seq != self.ticketSeq or self.Gone():
                    return
                self.DoPreview()

            def ClearFigures(self, what):
                self.SetText(self.sr.feeT, '-')
                self.SetText(self.sr.taxT, '-')
                self.SetText(self.sr.totalT, '-')
                self.SetText(self.sr.what, what)

            def DoPreview(self):
                try:
                    t = self.Ticket()
                    if not t[0]:
                        self.ClearFigures('Pick a company on the left first.')
                        return 0
                    if t[2] <= 0:
                        self.ClearFigures('How many shares?')
                        return 0
                    if t[3] <= 0:
                        self.ClearFigures('What price per share?')
                        return 0
                    p = apply(_SXCall, ('Preview',) + t)
                    if p is None:
                        self.ClearFigures('The Stock Exchange desk did not answer.')
                        return 0
                    if self.Ticket() != t:
                        return 0  # changed while asking; the next preview is on its way
                    if not p['ok']:
                        self.previewed = None
                        self.ClearFigures(_sxDown + p['reason'] + _sxEnd)
                        return 0
                    fee = _SXISK(p['fee']) + '   (' + _SXRate(p['feeRate'])
                    if p['feeOnFill']:
                        fee = fee + ', only on what trades now)'
                    else:
                        fee = fee + ', paid now)'
                    self.SetText(self.sr.feeT, fee)
                    if t[1]:
                        self.SetText(self.sr.taxT, '-   (sellers pay it)')
                    else:
                        self.SetText(self.sr.taxT, _SXISK(p['tax']))
                    tot = p['total']
                    if tot < 0:
                        self.SetText(self.sr.totalT, _sxDown + '<b>' + _SXISK(tot) + '</b>' + _sxEnd)
                    else:
                        self.SetText(self.sr.totalT, _sxUp + '<b>+' + _SXISK(tot) + '</b>' + _sxEnd)
                    lines = ['<b>' + p['head'] + '</b>', '']
                    if p['warn']:
                        lines.append(_sxDown + '<b>' + p['warn'] + '</b>' + _sxEnd)
                        lines.append('')
                    lines.append(p['next'])
                    lines.append('')
                    for (label, v) in p['lines']:
                        lines.append(label + ':  <b>' + v + '</b>')
                    lines.append('')
                    lines.append(p['note'])
                    self.SetText(self.sr.what, '<br>'.join(lines))
                    if p['canPlace']:
                        self.previewed = t
                        return 1
                    self.previewed = None
                    return 0
                except:
                    _SXLogErr('preview')
                    return 0

            def Confirm(self, *args):
                uthread.new(self.DoConfirm)

            def DoConfirm(self):
                if self.busy:
                    return
                self.busy = 1
                try:
                    try:
                        t = self.Ticket()
                        if self.previewed is None or t != self.previewed:
                            if not self.DoPreview():
                                return
                            t = self.Ticket()
                            if t != self.previewed:
                                return
                        self.previewed = None
                        r = apply(_SXCall, ('Place',) + t)
                        if r is None:
                            self.SetText(self.sr.what, 'The Stock Exchange desk did not answer; check your Portfolio before trying again.')
                            return
                        if not r['ok']:
                            self.SetText(self.sr.what, _sxDown + r['reason'] + _sxEnd)
                            return
                        self.SetText(self.sr.what, '<b>' + r['message'] + '</b>')
                        _SXInfo(r['message'])
                        self.QueueRefresh()
                    except:
                        _SXLogErr('placing an order')
                finally:
                    self.busy = 0

            # -- the pilot's own ----------------------------------------------------
            def RefreshMine(self):
                if self.Gone():
                    return
                p = _SXCall('GetPortfolio')
                if p is None:
                    self.SetText(self.sr.summary, 'The Stock Exchange desk did not answer.')
                    return
                if not p['ok']:
                    self.SetText(self.sr.summary, p['reason'])
                    return
                total = p['unrealised'] + p['realised']
                score = 'Worth <b>%s</b>    Today %s    All-time %s' % (_SXISK(p['worth']), self.Signed(p['daySwing']), self.Signed(total))
                extra = []
                best = p['best']
                worst = p['worst']
                if best is not None and best[2] > 0.00005:
                    extra.append('Best: <b>%s</b> %s' % (best[1], _SXPct(best[2], 0)))
                if worst is not None and worst[2] < -0.00005:
                    extra.append('Worst: <b>%s</b> %s' % (worst[1], _SXPct(worst[2], 0)))
                extra.append('Trades this week: <b>%s</b>' % p['tradesWeek'])
                self.SetText(self.sr.score, score + '<br>' + '    '.join(extra))
                self.SetText(self.sr.summary, ('Wallet <b>%s</b>    Set aside for waiting buys <b>%s</b>    '
                                               'On shares you hold %s    Taken so far %s') % (
                    _SXISK(p['wallet']), _SXISK(p['setAside']), self.Signed(p['unrealised']), self.Signed(p['realised'])))
                hs = []
                held = []
                for (corpID, ticker, free, onSale, last, worth, avg, gain, hasCost, listed) in p['holdings']:
                    held.append(corpID)
                    avgT = '-'
                    gainT = '-'
                    if hasCost:
                        avgT = _SXInt(avg)
                        gainT = self.Signed(gain)
                    hs.append(('Generic', {'label': '%s<t>%s<t>%s<t>%s<t>%s<t>%s<t>%s' % (ticker, _SXInt(free), _SXInt(onSale), _SXInt(last), _SXInt(worth), avgT, gainT),
                                                        'corpID': corpID, 'OnClick': self.BoardClick, 'OnDblClick': self.BoardDblClick, 'OnGetMenu': self.BoardMenu,
                                                        'sort_Worth': worth, 'sort_Gainorloss': gain}))
                self.LoadList(self.sr.holdings, hs, ['Ticker', 'Free', 'On sale', 'Last', 'Worth', 'Avg cost', 'Gain or loss'])
                if held != self.held:
                    self.held = held
                    self.QueueTree()
                ords = []
                for (orderID, ticker, isBuy, waiting, orig, price, escrow, expires) in p['orders']:
                    ords.append(('Generic', {'label': '%s<t>%s<t>%s<t>%s<t>%s<t>%s<t>%s' % (ticker, _SXSide(isBuy), _SXInt(waiting), _SXInt(orig), _SXInt(price), _SXInt(escrow), expires),
                                                        'orderID': orderID, 'OnGetMenu': self.OrderMenu}))
                self.LoadList(self.sr.orders, ords, ['Ticker', 'Side', 'Waiting', 'Of', 'Price', 'Set aside', 'Expires'])
                ss = []
                for (stopID, ticker, isBuy, qty, kind, trig, limit, trail) in p['stops']:
                    how = 'at %s' % _SXInt(trig)
                    if trail > 0:
                        how = '%.0f%% behind the best price, now %s' % (trail * 100.0, _SXInt(trig))
                    elif limit > 0:
                        how = 'at %s, limit %s' % (_SXInt(trig), _SXInt(limit))
                    ss.append(('Generic', {'label': '%s<t>%s<t>%s<t>%s<t>%s' % (ticker, _SXSide(isBuy), _SXInt(qty), kind, how)}))
                self.LoadList(self.sr.stops, ss, ['Ticker', 'Side', 'Shares', 'Kind', 'Fires'])
                ts = []
                for (when, ticker, bought, qty, price) in p['trades']:
                    side = 'Sold'
                    if bought:
                        side = 'Bought'
                    ts.append(('Generic', {'label': '%s<t>%s<t>%s<t>%s<t>%s' % (when, ticker, side, _SXInt(qty), _SXInt(price))}))
                self.LoadList(self.sr.mytrades, ts, ['When', 'Ticker', 'Side', 'Shares', 'Price'])

            def Signed(self, v):
                t = _SXISK(v)
                if v > 0.5:
                    return _sxUp + '+' + t + _sxEnd
                if v < -0.5:
                    return _sxDown + t + _sxEnd
                return t

            def OrderMenu(self, entry, *args):
                return [('Cancel this order', self.CancelOrder, (entry.sr.node.orderID,))]

            def CancelSelected(self, *args):
                sel = self.sr.orders.GetSelected()
                if not sel:
                    _SXInfo('Pick a waiting order in the list first.')
                    return
                uthread.new(self.CancelOrder, sel[0].orderID)

            def CancelOrder(self, orderID):
                try:
                    r = _SXCall('Cancel', orderID)
                    if r is None:
                        _SXInfo('The Stock Exchange desk did not answer.')
                        return
                    if not r['ok']:
                        _SXInfo(r['reason'])
                    else:
                        _SXInfo(r['message'])
                    self.QueueMine()
                except:
                    _SXLogErr('cancelling an order')

            # -- refresh ------------------------------------------------------------
            def Tick(self):
                # Every liveMs (3 s unless the server says otherwise): the live tape.  Every
                # boardEvery ticks (12 s): the board, and the open stock.  One poll at a
                # time.  A poll that raised is logged and the next one tries again; five in
                # a row and the desk polls no more.  A server that does not answer is asked
                # less often, up to once a minute, until it does.
                if self.Gone():
                    self.Stop()  # undocked, panel closed or a new station: poll no more
                    return
                if self.tickBusy:
                    return  # the last poll is still waiting on the server
                if self.skip > 0:
                    self.skip = self.skip - 1
                    return
                self.tickBusy = 1
                try:
                    try:
                        self.ticks = self.ticks + 1
                        if self.LiveTick():
                            self.missed = 0
                        else:
                            self.missed = self.missed + 1
                            if self.missed >= 3:
                                self.skip = min(20, self.missed)
                            return
                        self.TreeIfQuiet()
                        if self.ticks % self.boardEvery == 0:
                            b = _SXCall('GetBoard')
                            if b is not None and b['ok'] and not self.Gone():
                                self.LoadBoard(b)
                                if self.corpID and self.tab in ('overview', 'order'):
                                    self.QueueRefresh()
                                elif self.tab == 'chart':
                                    self.QueueChart(1)
                                if self.newsMode == 'wire' and self.tab == 'overview':
                                    self.Want('stock', 'news', self.SafeNews)
                        self.fails = 0
                    except:
                        self.fails = self.fails + 1
                        _SXLogErr('refresh')
                        if self.fails >= 5:
                            self.Stop()
                finally:
                    self.tickBusy = 0

            def MineChanged(self):
                # One refresh for a burst of pushes (a fill moves cash and shares).
                if self.mineBusy or self.Gone():
                    return
                self.mineBusy = 1
                try:
                    blue.pyos.synchro.Sleep(500)
                    if self.Gone():
                        return
                    self.QueueMine()
                    self.QueueRefresh()
                finally:
                    self.mineBusy = 0

            def OnAccountChange(self, *args):
                uthread.new(self.SafeMineChanged)

            def OnShareChange(self, *args):
                uthread.new(self.SafeMineChanged)

            def SafeMineChanged(self):
                try:
                    self.MineChanged()
                except:
                    _SXLogErr('refreshing your figures')

            # -- links ----------------------------------------------------------------
            def OpenLink(self, key, *args):
                _SXBrowse(self.urls.get(key, ''))

            def OpenStock(self, corpID, *args):
                if corpID and corpID != self.corpID:
                    self.Want('stock', 'select', self.SelectAnd, corpID, self.BrowseStock)
                else:
                    self.BrowseStock()

            def BrowseStock(self, *args):
                if self.stock is not None:
                    _SXBrowse(self.stock['url'])

        # ------------------------------------------------------------------
        #  The lobby.
        # ------------------------------------------------------------------
        def _SXAliasSounds():
            # The lobby plays LoadSvc_<service>In/Out; the message table has
            # no rows for this service, and a missing key opens an error box.
            # Borrow the market's, in the in-memory table only.
            try:
                m = cfg.evemessages
                for io in ('In', 'Out'):
                    k = 'LoadSvc_stockexchange' + io
                    if not m.has_key(k) and m.has_key('LoadSvc_market' + io):
                        m[k] = m['LoadSvc_market' + io]
            except:
                _SXLogErr('sound alias')

        def _SXGetStationServiceInfo(self, _orig=_sxOrigInfo, _bit=_sxBit):
            services = list(_orig(self))
            for s in services:
                if s[0] == 'stockexchange':
                    return services
            services.append(('stockexchange', _sxIcon, (_bit,), 1))
            return services

        def _SXSetupService(self, wnd, servicename, _orig=_sxOrigSetup, _panel=SCCDeskPanel):
            if servicename != 'stockexchange':
                return _orig(self, wnd, servicename)
            _SXAliasSounds()
            _orig(self, wnd, servicename)  # the header, icon and close X
            try:
                wnd.sr.caption.text = 'Stock Exchange'
            except:
                pass
            # The header falls back to icon 09_14, a blank cell: point its two
            # copies (the icon and the faint big one behind it) at the button art.
            try:
                sprites = list(wnd.sr.svcparent.children)
                iconpar = uix.GetChild(wnd.sr.svcparent, 'iconpar')
                if iconpar is not None:
                    sprites = sprites + list(iconpar.children)
                for sp in sprites:
                    tex = getattr(sp, 'texture', None)
                    if tex is not None and str(getattr(tex, 'pixels', '')).lower().endswith('icons09.dds'):
                        uix.MapSprite(_sxIcon, sp, scaling=0.5)
            except:
                _SXLogErr('header icon')
            return (_panel(), 'service')

        _sxStation.GetStationServiceInfo = _SXGetStationServiceInfo
        _sxStation.SetupService = _SXSetupService
        _sxStation._gmSccDesk = 1
        return 1

    try:
        if not _sxApply():
            return 0  # an earlier push in this client process
    except:
        import sys
        import traceback
        info = sys.exc_info()
        try:
            text = 'GuriMoon SCC desk: the patch failed to apply\n' + ''.join(traceback.format_exception(info[0], info[1], info[2]))
            eve.RemoteSvc('sccExchange').ClientError(text[-4000:])
        except:
            pass
        raise
    return 1
`
