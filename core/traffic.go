package core

import (
	"net"
	"slices"
	"sync"
	"time"
)

// ConnectionRecord is one proxied connection the traffic page shows.
type ConnectionRecord struct {
	Process, ProcessPath, Inbound, DNSMode string
	UID                                    int
	ID                                     string
	Start                                  time.Time
	End                                    time.Time
	Upload                                 int64
	Download                               int64
	UploadRate                             int64
	DownloadRate                           int64
	Chains                                 []string
	Rule                                   string
	RulePayload                            string
	Network                                string
	Source                                 string
	Destination                            string
	Host                                   string
	Address                                string
	Closed                                 bool
}

// TrafficStats is the snapshot the traffic page renders every second.
type TrafficStats struct {
	Active        []ConnectionRecord
	History       []ConnectionRecord
	UploadRate    int64
	DownloadRate  int64
	UploadTotal   int64
	DownloadTotal int64
}

// trafficCapacity is the fixed ceiling: at most 500 active connections and
// 500 history entries are kept in memory.
const trafficCapacity = 500

// TrafficStore accumulates connection samples pulled from the core. Active
// connections are merged in place by their id; a connection that disappears
// from the core snapshot moves to the history ring.
type TrafficStore struct {
	mu          sync.Mutex
	enabled     bool
	seen        bool
	active      map[string]*activeConnection
	order       []string
	history     []ConnectionRecord
	historyNext int
}

type activeConnection struct {
	ConnectionRecord
	present bool
	keep    bool
}

// NewTrafficStore builds an enabled store.
func NewTrafficStore() *TrafficStore {
	return &TrafficStore{enabled: true, active: map[string]*activeConnection{}}
}

// SetEnabled switches recording on and off from the settings page. Turning it
// off also drops everything recorded so far, so the switch never lies about
// what is kept.
func (s *TrafficStore) SetEnabled(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = on
	if !on {
		s.active = map[string]*activeConnection{}
		s.order = nil
		s.history = nil
		s.historyNext = 0
		s.seen = false
	}
}

// Enabled reports the current switch state.
func (s *TrafficStore) Enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enabled
}

// Update merges one core snapshot. The first snapshot after a restart only
// registers the connections without recording start times, so a connection
// that was already open does not look brand new.
func (s *TrafficStore) Update(now time.Time, conns []Connection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return
	}
	// Retain the last window of the snapshot. Distinguish a connection that
	// dropped out of the window from one that actually closed.
	first := max(0, len(conns)-trafficCapacity)
	for i := range conns {
		if record := s.active[conns[i].ID]; record != nil {
			record.present = true
			record.keep = i >= first
		}
	}
	kept := s.order[:0]
	for _, id := range s.order {
		record := s.active[id]
		switch {
		case !record.present:
			s.closeLocked(id, now)
		case !record.keep:
			delete(s.active, id)
		default:
			record.present = false
			kept = append(kept, id)
		}
	}
	clear(s.order[len(kept):])
	s.order = kept
	for _, conn := range conns[first:] {
		record := s.active[conn.ID]
		if record == nil {
			record = &activeConnection{ConnectionRecord: ConnectionRecord{ID: conn.ID}}
			if !conn.Start.IsZero() {
				record.Start = conn.Start.Local()
			} else if s.seen {
				record.Start = now
			}
			s.active[conn.ID] = record
			s.order = append(s.order, conn.ID)
		}
		// Rates come from consecutive snapshots of this connection, not from
		// the core-wide totals. A restarted counter must not look like a spike.
		elapsed := now.Sub(record.End)
		if !record.End.IsZero() && elapsed > 0 {
			if delta := conn.Upload - record.Upload; delta >= 0 {
				record.UploadRate = int64(float64(delta) / elapsed.Seconds())
			}
			if delta := conn.Download - record.Download; delta >= 0 {
				record.DownloadRate = int64(float64(delta) / elapsed.Seconds())
			}
		}
		record.End = now
		record.Upload = conn.Upload
		record.Download = conn.Download
		// Published snapshots share immutable chain slices.
		if !slices.Equal(record.Chains, conn.Chains) {
			record.Chains = slices.Clone(conn.Chains)
		}
		record.Rule = conn.Rule
		record.RulePayload = conn.RulePayload
		record.Network = conn.Meta.Network
		record.Process, record.ProcessPath, record.UID = conn.Meta.Process, conn.Meta.ProcessPath, conn.Meta.UID
		record.Inbound, record.DNSMode = conn.Meta.InboundName, conn.Meta.DNSMode
		record.Source = net.JoinHostPort(conn.Meta.SourceIP, conn.Meta.SourcePort)
		if conn.Meta.DestinationIP != "" {
			record.Destination = net.JoinHostPort(conn.Meta.DestinationIP, conn.Meta.DestinationPort)
		}
		record.Host = conn.Meta.hostname()
		record.Address = conn.Meta.Address()
	}
	s.seen = true
}

// closeLocked moves one active connection into the history ring.
func (s *TrafficStore) closeLocked(id string, now time.Time) {
	record, ok := s.active[id]
	if !ok {
		return
	}
	delete(s.active, id)
	record.Closed = true
	record.UploadRate = 0
	record.DownloadRate = 0
	if record.End.IsZero() {
		record.End = now
	}
	if len(s.history) < trafficCapacity {
		s.history = append(s.history, record.ConnectionRecord)
	} else {
		s.history[s.historyNext] = record.ConnectionRecord
	}
	s.historyNext = (s.historyNext + 1) % trafficCapacity
}

// Snapshot copies the current view: active connections newest first, then the
// history with the newest close first, plus the live rates and totals.
func (s *TrafficStore) Snapshot(stats CoreStats, upRate, downRate int64) TrafficStats {
	out, _ := s.snapshotInto(nil, stats, upRate, downRate)
	return out
}

func (s *TrafficStore) snapshotInto(dst []ConnectionRecord, stats CoreStats, upRate, downRate int64) (TrafficStats, []ConnectionRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	active := len(s.order)
	total := active + len(s.history)
	if total == 0 || cap(dst) < total {
		dst = make([]ConnectionRecord, total)
	} else {
		if len(dst) > total {
			clear(dst[total:])
		}
		dst = dst[:total]
	}
	// Limit each view so appending to one cannot overwrite the other.
	out := TrafficStats{
		Active:        dst[:active:active],
		History:       dst[active:total:total],
		UploadRate:    upRate,
		DownloadRate:  downRate,
		UploadTotal:   stats.UploadTotal,
		DownloadTotal: stats.DownloadTotal,
	}
	for i := range s.order {
		out.Active[i] = s.active[s.order[active-1-i]].ConnectionRecord
	}
	for i := range s.history {
		index := (s.historyNext - 1 - i + len(s.history)) % len(s.history)
		out.History[i] = s.history[index]
	}
	return out, dst
}

// ClearHistory drops the history ring but keeps the live connections.
func (s *TrafficStore) ClearHistory() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = nil
	s.historyNext = 0
}
