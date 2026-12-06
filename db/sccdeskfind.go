package db

// The desk finder: the in-game browser's answer to "where can I trade?". Trading and listing
// happen only at a station's Stock Exchange desk, so the browser pages point a pilot at the
// nearest desks by stargate jumps from a system they name.

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// SCCSystemRef is a solar system as the finder names it.
type SCCSystemRef struct {
	SystemID int64
	Name     string
	Security float64
}

// SCCSystemByName finds a system by name, ignoring case. ok is true on an exact match; else
// suggestions holds up to eight systems whose names start with what was typed.
func SCCSystemByName(ctx context.Context, db DBTX, name string) (SCCSystemRef, bool, []SCCSystemRef, error) {
	var ref SCCSystemRef
	name = strings.TrimSpace(name)
	if name == "" {
		return ref, false, nil, nil
	}
	err := db.QueryRowContext(ctx, `SELECT solarSystemID, solarSystemName, COALESCE(security, 0) FROM mapSolarSystems
		WHERE LOWER(solarSystemName) = LOWER(?) LIMIT 1`, name).Scan(&ref.SystemID, &ref.Name, &ref.Security)
	if err == nil {
		return ref, true, nil, nil
	}
	if err != sql.ErrNoRows {
		return ref, false, nil, fmt.Errorf("SCCSystemByName: %w", err)
	}
	esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(name))
	rows, err := db.QueryContext(ctx, `SELECT solarSystemID, solarSystemName, COALESCE(security, 0) FROM mapSolarSystems
		WHERE LOWER(solarSystemName) LIKE ? ORDER BY solarSystemName LIMIT 8`, esc+"%")
	if err != nil {
		return ref, false, nil, fmt.Errorf("SCCSystemByName: %w", err)
	}
	defer rows.Close()
	var out []SCCSystemRef
	for rows.Next() {
		var s SCCSystemRef
		if rows.Scan(&s.SystemID, &s.Name, &s.Security) == nil {
			out = append(out, s)
		}
	}
	return ref, false, out, rows.Err()
}

// SCCDeskHit is one desk the finder found, and how far it is.
type SCCDeskHit struct {
	StationID   int64
	StationName string
	SCCSystemRef
	Jumps int
}

// sccJumpGraph is the stargate network and the desk stations, memoised: map data changes only
// when an admin adds a stargate, so an hour's staleness is fine.
type sccJumpGraph struct {
	next  map[int64][]int64 // solarSystemID → neighbours
	desks map[int64][]int64 // solarSystemID → its desk stations
}

const sccJumpGraphTTL = time.Hour

var (
	sccGraphMu sync.Mutex
	sccGraph   *sccJumpGraph
	sccGraphAt time.Time
)

func sccLoadJumpGraph(ctx context.Context, db DBTX) (*sccJumpGraph, error) {
	sccGraphMu.Lock()
	defer sccGraphMu.Unlock()
	if sccGraph != nil && time.Since(sccGraphAt) < sccJumpGraphTTL {
		return sccGraph, nil
	}
	g := &sccJumpGraph{next: map[int64][]int64{}, desks: map[int64][]int64{}}
	rows, err := db.QueryContext(ctx, `SELECT fromSolarSystemID, toSolarSystemID FROM mapSolarSystemJumps`)
	if err != nil {
		return nil, fmt.Errorf("sccLoadJumpGraph: %w", err)
	}
	for rows.Next() {
		var a, b int64
		if rows.Scan(&a, &b) == nil {
			g.next[a] = append(g.next[a], b)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sccLoadJumpGraph: %w", err)
	}
	stations, err := SCCDeskStations(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("sccLoadJumpGraph: %w", err)
	}
	for st, sys := range stations {
		g.desks[sys] = append(g.desks[sys], st)
	}
	for _, sts := range g.desks {
		sort.Slice(sts, func(i, j int) bool { return sts[i] < sts[j] })
	}
	sccGraph, sccGraphAt = g, time.Now()
	return g, nil
}

// sccNearestDeskStations walks the jump graph breadth first from origin and returns desk
// stations in order of jumps, with each one's distance, stopping once it has at least limit and
// has finished that distance. Pure.
func sccNearestDeskStations(next, desks map[int64][]int64, origin int64, limit int) (stations []int64, jumps []int) {
	seen := map[int64]bool{origin: true}
	frontier := []int64{origin}
	for depth := 0; len(frontier) > 0; depth++ {
		sort.Slice(frontier, func(i, j int) bool { return frontier[i] < frontier[j] })
		for _, sys := range frontier {
			for _, st := range desks[sys] {
				stations = append(stations, st)
				jumps = append(jumps, depth)
			}
		}
		if len(stations) >= limit {
			return stations, jumps
		}
		var nxt []int64
		for _, sys := range frontier {
			for _, n := range next[sys] {
				if !seen[n] {
					seen[n] = true
					nxt = append(nxt, n)
				}
			}
		}
		frontier = nxt
	}
	return stations, jumps
}

// NearestSCCDesks is up to limit desks nearest fromSystemID by stargate jumps, nearest first.
// Desks in systems the gates do not reach are left out. keep, when set, drops the desks it
// refuses (the station's access rules) before the limit is applied.
func NearestSCCDesks(ctx context.Context, db DBTX, fromSystemID int64, limit int,
	keep func(stationID int64) bool) ([]SCCDeskHit, error) {
	g, err := sccLoadJumpGraph(ctx, db)
	if err != nil {
		return nil, err
	}
	// Ask the walk for spares, so stations keep refuses still leave a full list.
	stations, jumps := sccNearestDeskStations(g.next, g.desks, fromSystemID, limit*3)
	var out []SCCDeskHit
	for i, st := range stations {
		if len(out) >= limit {
			break
		}
		if keep != nil && !keep(st) {
			continue
		}
		h := SCCDeskHit{StationID: st, Jumps: jumps[i]}
		if err := db.QueryRowContext(ctx, `SELECT s.stationName, s.solarSystemID, m.solarSystemName, COALESCE(m.security, 0)
			FROM staStations s JOIN mapSolarSystems m ON m.solarSystemID = s.solarSystemID WHERE s.stationID = ?`, st).
			Scan(&h.StationName, &h.SystemID, &h.Name, &h.Security); err != nil {
			continue
		}
		out = append(out, h)
	}
	return out, nil
}
