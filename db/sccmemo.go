package db

// Shared memos for the Exchange's hot reads. Every open station desk polls every few seconds and
// every in-game page carries the masthead, so what they read is computed once and shared: the
// cost of the exchange stays flat however many pilots are watching. See
// docs/SCC_EXCHANGE.md#seams-and-cache-keys.

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

// sccMemoLoadBudget is the most one refresh may take. A refresh runs off its caller's context, so
// a caller that gives up (a browser reloading the tape) does not fail it for everyone.
const sccMemoLoadBudget = 15 * time.Second

// sccMemo is one memoised value. A fresh value is returned as is. A stale one is returned at once
// while a single goroutine refreshes it, so no caller waits on the database behind another. Only
// a memo that has never loaded makes its callers wait, for the one refresh. A failed refresh is
// not retried for failTTL, and the last good value stays.
type sccMemo[T any] struct {
	ttl, failTTL time.Duration

	mu      sync.Mutex
	val     T
	have    bool
	at      time.Time
	failAt  time.Time
	running bool
	done    chan struct{}
}

func newSCCMemo[T any](ttl time.Duration) *sccMemo[T] {
	return &sccMemo[T]{ttl: ttl, failTTL: 2 * time.Second}
}

// get returns the memo's value, starting a refresh with load when it is stale.
func (m *sccMemo[T]) get(ctx context.Context, load func(context.Context) (T, error)) T {
	m.mu.Lock()
	if m.have && time.Since(m.at) < m.ttl {
		v := m.val
		m.mu.Unlock()
		return v
	}
	if !m.running && time.Since(m.failAt) >= m.failTTL {
		m.running = true
		m.done = make(chan struct{})
		go m.refresh(context.WithoutCancel(ctx), load)
	}
	if m.have || !m.running {
		v := m.val
		m.mu.Unlock()
		return v
	}
	done := m.done
	m.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	m.mu.Lock()
	v := m.val
	m.mu.Unlock()
	return v
}

func (m *sccMemo[T]) refresh(ctx context.Context, load func(context.Context) (T, error)) {
	ctx, cancel := context.WithTimeout(ctx, sccMemoLoadBudget)
	defer cancel()
	var v T
	err := context.Canceled
	defer func() {
		recover() // a panicking load counts as a failed one: the memo must not stay "running"
		m.mu.Lock()
		if err == nil {
			m.val, m.have, m.at = v, true, time.Now()
		} else {
			m.failAt = time.Now()
		}
		m.running = false
		close(m.done)
		m.mu.Unlock()
	}()
	v, err = load(ctx)
	if err == nil {
		err = ctx.Err()
	}
}

// forget drops the value, so the next read loads it again.
func (m *sccMemo[T]) forget() {
	m.mu.Lock()
	var zero T
	m.val, m.have, m.at, m.failAt = zero, false, time.Time{}, time.Time{}
	m.mu.Unlock()
}

// sccMemoSet is a memo per key, for a small fixed set of keys (an index and a range). Keys must
// come from code, never from a request, or the set grows with whatever is asked for.
type sccMemoSet[K comparable, T any] struct {
	ttl time.Duration
	max int

	mu    sync.Mutex
	memos map[K]*sccMemo[T]
}

func newSCCMemoSet[K comparable, T any](ttl time.Duration, max int) *sccMemoSet[K, T] {
	return &sccMemoSet[K, T]{ttl: ttl, max: max, memos: map[K]*sccMemo[T]{}}
}

func (s *sccMemoSet[K, T]) get(ctx context.Context, key K, load func(context.Context) (T, error)) T {
	s.mu.Lock()
	m, ok := s.memos[key]
	if !ok {
		if len(s.memos) >= s.max {
			s.memos = map[K]*sccMemo[T]{} // a backstop: the set is sized for every key the code asks for
		}
		m = newSCCMemo[T](s.ttl)
		s.memos[key] = m
	}
	s.mu.Unlock()
	return m.get(ctx, load)
}

func (s *sccMemoSet[K, T]) forget() {
	s.mu.Lock()
	s.memos = map[K]*sccMemo[T]{}
	s.mu.Unlock()
}

// ─── the exchange's settings ────────────────────────────────────────────────

// sccSettingsTTL is how long a read of the exchange's dials is shared. The admin page forgets
// them when it saves (SCCSettingsForget), so a change there applies at once.
const sccSettingsTTL = 15 * time.Second

// sccFlag is a memoised switch; ok tells a read from the zero value of a memo never loaded.
type sccFlag struct{ on, ok bool }

var (
	sccRulesMemo   = newSCCMemo[SCCRules](sccSettingsTTL)
	sccConfigMemo  = newSCCMemo[SCCConfig](sccSettingsTTL)
	sccEnabledMemo = newSCCMemo[sccFlag](sccSettingsTTL)
)

// SCCRulesCached is LoadSCCRules shared for a few seconds: for the paths that run on every
// order, poll or page. Code that must see a change the instant it is written reads LoadSCCRules.
func SCCRulesCached(ctx context.Context, db *sql.DB) SCCRules {
	r := sccRulesMemo.get(ctx, func(ctx context.Context) (SCCRules, error) {
		r := LoadSCCRules(ctx, db)
		return r, ctx.Err()
	})
	if r.SCCConfig == (SCCConfig{}) {
		return LoadSCCRules(ctx, db) // never loaded and the wait was cut short
	}
	return r
}

// SCCConfigCached is LoadSCCConfig shared for a few seconds (see SCCRulesCached).
func SCCConfigCached(ctx context.Context, db *sql.DB) SCCConfig {
	c := sccConfigMemo.get(ctx, func(ctx context.Context) (SCCConfig, error) {
		c := LoadSCCConfig(ctx, db)
		return c, ctx.Err()
	})
	if c == (SCCConfig{}) {
		return LoadSCCConfig(ctx, db)
	}
	return c
}

// SCCEnabledCached is SCCEnabled shared for a few seconds (see SCCRulesCached).
func SCCEnabledCached(ctx context.Context, db *sql.DB) bool {
	f := sccEnabledMemo.get(ctx, func(ctx context.Context) (sccFlag, error) {
		return sccFlag{on: SCCEnabled(ctx, db), ok: true}, ctx.Err()
	})
	if !f.ok {
		return SCCEnabled(ctx, db)
	}
	return f.on
}

// SCCSettingsForget drops the shared settings, so the next read sees what was just written.
func SCCSettingsForget() {
	sccRulesMemo.forget()
	sccConfigMemo.forget()
	sccEnabledMemo.forget()
}

// ─── the headline numbers ───────────────────────────────────────────────────

// sccSummaryTTL is how long the headline numbers are shared. They include a day's turnover from
// the core journal, which has no index the exchange can lean on, so they are read twice a minute.
const sccSummaryTTL = 30 * time.Second

var sccSummaryMemo = newSCCMemo[SCCSummary](sccSummaryTTL)

// SCCSummaryCached is LoadSCCSummary shared by every masthead, the Galnet panel and the station
// desk. A read cut short is not kept, so a cancelled request never leaves zeros behind.
func SCCSummaryCached(ctx context.Context, db DBTX) SCCSummary {
	return sccSummaryMemo.get(ctx, func(ctx context.Context) (SCCSummary, error) {
		s := LoadSCCSummary(ctx, db)
		return s, ctx.Err()
	})
}

// ─── index series ───────────────────────────────────────────────────────────

type sccIndexKey struct{ id, days int }

// sccIndexMemo is every index's short series: the masthead, the floor's sector strip and the
// admin page all ask for the last two days of each.
var sccIndexMemo = newSCCMemoSet[sccIndexKey, []SCCIndexPoint](10*time.Second, 64)

// SCCIndexSeriesCached is SCCIndexSeries shared for ten seconds. indexID and days must come from
// code (an index the exchange has, a fixed range), not from a request. Callers must not modify
// the points.
func SCCIndexSeriesCached(ctx context.Context, db DBTX, indexID, days int) []SCCIndexPoint {
	return sccIndexMemo.get(ctx, sccIndexKey{indexID, days}, func(ctx context.Context) ([]SCCIndexPoint, error) {
		return SCCIndexSeries(ctx, db, indexID, days)
	})
}

// SCCMemosForget drops every shared read (tests, and the admin's "run filings now").
func SCCMemosForget() {
	SCCSettingsForget()
	sccSummaryMemo.forget()
	sccIndexMemo.forget()
	SCCBoardForget()
}
