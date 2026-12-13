package server

import (
	"context"
	"strings"
	"time"
)

// Unmet demand: a forward that reached the node and failed because the
// outgoing channel did not have the balance to carry it. LND reports it as a
// link failure with the INSUFFICIENT_BALANCE detail; the HTLC manager already
// receives that stream.
//
// The autopilot only scans on its timer, so today the reaction to such a
// failure waits for the next scan. demand_event_mode decides what the
// rebalance service does with the event:
//
//	off     nothing is recorded.
//	shadow  the event is recorded and, at the next scan, stored together with
//	        what that scan decided for the channel and how long the channel
//	        waited. No job is created and no scan is brought forward.
//
// Shadow exists to measure, on the node's own traffic, how often the wait is
// the scan timer and how often it is one of the existing gates, before any
// mode that acts on the event is added.
const (
	rebalanceDemandEventModeOff    = "off"
	rebalanceDemandEventModeShadow = "shadow"
)

func normalizeRebalanceDemandEventMode(raw string) string {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case rebalanceDemandEventModeShadow:
		return rebalanceDemandEventModeShadow
	default:
		return rebalanceDemandEventModeOff
	}
}

// rebalanceDemandEpisode groups the failures of one channel between two
// scans. A single payment shows up as several failures (retries, MPP parts),
// so the episode keeps both the sum and the largest single HTLC: the largest
// one is the conservative reading of what one payment was worth.
type rebalanceDemandEpisode struct {
	ChannelID           uint64
	FirstAt             time.Time
	LastAt              time.Time
	HTLCs               int
	MaxAmountMsat       uint64
	PotentialFeeMsat    int64
	MaxPotentialFeeMsat int64
}

// RebalanceDemandEvent is one resolved episode: the unmet demand seen on a
// channel and what the first scan after it decided for that channel.
type RebalanceDemandEvent struct {
	ID                 int64   `json:"id"`
	ChannelID          uint64  `json:"channel_id"`
	ChannelPoint       string  `json:"channel_point,omitempty"`
	PeerAlias          string  `json:"peer_alias,omitempty"`
	Mode               string  `json:"mode"`
	FirstAt            string  `json:"first_at"`
	LastAt             string  `json:"last_at"`
	HTLCs              int     `json:"htlcs"`
	MaxAmountSat       int64   `json:"max_amount_sat"`
	PotentialFeeSat    int64   `json:"potential_fee_sat"`
	MaxPotentialFeeSat int64   `json:"max_potential_fee_sat"`
	ScanAt             string  `json:"scan_at"`
	WaitSec            int64   `json:"wait_sec"`
	ScanStatus         string  `json:"scan_status,omitempty"`
	ScanReason         string  `json:"scan_reason,omitempty"`
	LocalPct           float64 `json:"local_pct"`
	TargetOutboundPct  float64 `json:"target_outbound_pct"`
}

type rebalanceDemandSummary struct {
	HTLCs           int
	PotentialFeeSat int64
}

func (s *RebalanceService) ensureDemandEventSchema(ctx context.Context) error {
	if s.db == nil {
		return nil
	}
	_, err := s.db.Exec(ctx, `
create table if not exists rebalance_demand_events (
  id bigserial primary key,
  channel_id bigint not null,
  channel_point text not null default '',
  peer_alias text not null default '',
  mode text not null default 'shadow',
  first_at timestamptz not null,
  last_at timestamptz not null,
  htlcs integer not null default 0,
  max_amount_sat bigint not null default 0,
  potential_fee_sat bigint not null default 0,
  max_potential_fee_sat bigint not null default 0,
  scan_at timestamptz not null,
  wait_sec bigint not null default 0,
  scan_status text not null default '',
  scan_reason text not null default '',
  local_pct double precision not null default 0,
  target_outbound_pct double precision not null default 0
);
create index if not exists rebalance_demand_events_scan_idx on rebalance_demand_events (scan_at desc);
create index if not exists rebalance_demand_events_channel_idx on rebalance_demand_events (channel_id, last_at desc);
`)
	return err
}

// NoteUnmetDemand records one forward that failed for lack of balance on the
// outgoing channel. It is called from the HTLC event stream, so it only
// touches memory: the episode is written at the next scan.
func (s *RebalanceService) NoteUnmetDemand(channelID uint64, amountMsat uint64, potentialFeeMsat int64, at time.Time) {
	if s == nil || channelID == 0 {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	if potentialFeeMsat < 0 {
		potentialFeeMsat = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Before the config is loaded the mode is unknown; the first scan loads it.
	if !s.cfgLoaded || normalizeRebalanceDemandEventMode(s.cfg.DemandEventMode) == rebalanceDemandEventModeOff {
		return
	}
	if s.demandEpisodes == nil {
		s.demandEpisodes = map[uint64]*rebalanceDemandEpisode{}
	}
	ep := s.demandEpisodes[channelID]
	if ep == nil {
		ep = &rebalanceDemandEpisode{ChannelID: channelID, FirstAt: at}
		s.demandEpisodes[channelID] = ep
	}
	if at.Before(ep.FirstAt) {
		ep.FirstAt = at
	}
	if at.After(ep.LastAt) {
		ep.LastAt = at
	}
	ep.HTLCs++
	if amountMsat > ep.MaxAmountMsat {
		ep.MaxAmountMsat = amountMsat
	}
	ep.PotentialFeeMsat += potentialFeeMsat
	if potentialFeeMsat > ep.MaxPotentialFeeMsat {
		ep.MaxPotentialFeeMsat = potentialFeeMsat
	}
}

// takeDemandEpisodes removes and returns the episodes that started before
// the scan. An episode that started after it belongs to the next scan.
func (s *RebalanceService) takeDemandEpisodes(scanAt time.Time) []rebalanceDemandEpisode {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []rebalanceDemandEpisode{}
	for channelID, ep := range s.demandEpisodes {
		if ep == nil || !ep.FirstAt.Before(scanAt) {
			continue
		}
		out = append(out, *ep)
		delete(s.demandEpisodes, channelID)
	}
	return out
}

// dropDemandEpisodes forgets what was collected, for when the mode is turned
// off: nothing collected under shadow should surface later.
func (s *RebalanceService) dropDemandEpisodes() {
	s.mu.Lock()
	s.demandEpisodes = nil
	s.mu.Unlock()
}

// resolveDemandEpisodes stores each pending episode with the answer the scan
// that just ran gave for its channel. The answer is the same autopilot reason
// the channel list shows, so the record and the UI never disagree.
func (s *RebalanceService) resolveDemandEpisodes(mode string, scanAt time.Time, scanStatus string) {
	mode = normalizeRebalanceDemandEventMode(mode)
	if mode == rebalanceDemandEventModeOff {
		s.dropDemandEpisodes()
		return
	}
	episodes := s.takeDemandEpisodes(scanAt)
	if len(episodes) == 0 || s.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	byID := map[uint64]RebalanceChannel{}
	if channels, err := s.Channels(ctx); err == nil {
		for _, ch := range channels {
			byID[ch.ChannelID] = ch
		}
	} else if s.logger != nil {
		s.logger.Printf("rebalance demand events: channel snapshot failed: %v", err)
	}
	for _, ep := range episodes {
		ch, known := byID[ep.ChannelID]
		event := demandEventFromEpisode(ep, mode, scanAt, scanStatus, ch, known)
		if _, err := s.db.Exec(ctx, `
insert into rebalance_demand_events (
  channel_id, channel_point, peer_alias, mode, first_at, last_at, htlcs,
  max_amount_sat, potential_fee_sat, max_potential_fee_sat,
  scan_at, wait_sec, scan_status, scan_reason, local_pct, target_outbound_pct
) values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			int64(event.ChannelID), event.ChannelPoint, event.PeerAlias, event.Mode, ep.FirstAt.UTC(), ep.LastAt.UTC(), event.HTLCs,
			event.MaxAmountSat, event.PotentialFeeSat, event.MaxPotentialFeeSat,
			scanAt.UTC(), event.WaitSec, event.ScanStatus, event.ScanReason, event.LocalPct, event.TargetOutboundPct,
		); err != nil && s.logger != nil {
			s.logger.Printf("rebalance demand events: persist failed: %v", err)
			continue
		}
		if s.logger != nil {
			s.logger.Printf("rebalance demand event (%s): channel=%d htlcs=%d max_amount=%d potential_fee=%d wait_sec=%d scan=%s reason=%s",
				event.Mode, event.ChannelID, event.HTLCs, event.MaxAmountSat, event.PotentialFeeSat, event.WaitSec, event.ScanStatus, event.ScanReason)
		}
	}
}

// demandEventFromEpisode builds the stored record. A channel that is no
// longer in the list (closed between the failure and the scan) keeps the
// episode with the reason "channel_gone".
func demandEventFromEpisode(ep rebalanceDemandEpisode, mode string, scanAt time.Time, scanStatus string, ch RebalanceChannel, known bool) RebalanceDemandEvent {
	wait := int64(scanAt.Sub(ep.FirstAt) / time.Second)
	if wait < 0 {
		wait = 0
	}
	event := RebalanceDemandEvent{
		ChannelID:          ep.ChannelID,
		Mode:               mode,
		FirstAt:            ep.FirstAt.UTC().Format(time.RFC3339),
		LastAt:             ep.LastAt.UTC().Format(time.RFC3339),
		HTLCs:              ep.HTLCs,
		MaxAmountSat:       int64(ep.MaxAmountMsat / 1000),
		PotentialFeeSat:    ep.PotentialFeeMsat / 1000,
		MaxPotentialFeeSat: ep.MaxPotentialFeeMsat / 1000,
		ScanAt:             scanAt.UTC().Format(time.RFC3339),
		WaitSec:            wait,
		ScanStatus:         scanStatus,
		ScanReason:         "channel_gone",
	}
	if known {
		event.ChannelPoint = ch.ChannelPoint
		event.PeerAlias = ch.PeerAlias
		event.ScanReason = ch.AutopilotReason
		event.LocalPct = ch.LocalPct
		event.TargetOutboundPct = ch.TargetOutboundPct
	}
	return event
}

// DemandEvents returns the most recent resolved episodes, newest first.
func (s *RebalanceService) DemandEvents(ctx context.Context, limit int) ([]RebalanceDemandEvent, error) {
	out := []RebalanceDemandEvent{}
	if s.db == nil {
		return out, nil
	}
	if limit <= 0 || limit > 2000 {
		limit = 200
	}
	rows, err := s.db.Query(ctx, `
select id, channel_id, channel_point, peer_alias, mode, first_at, last_at, htlcs,
  max_amount_sat, potential_fee_sat, max_potential_fee_sat,
  scan_at, wait_sec, scan_status, scan_reason, local_pct, target_outbound_pct
from rebalance_demand_events
order by scan_at desc, id desc
limit $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e RebalanceDemandEvent
		var channelID int64
		var firstAt, lastAt, scanAt time.Time
		if err := rows.Scan(&e.ID, &channelID, &e.ChannelPoint, &e.PeerAlias, &e.Mode, &firstAt, &lastAt, &e.HTLCs,
			&e.MaxAmountSat, &e.PotentialFeeSat, &e.MaxPotentialFeeSat,
			&scanAt, &e.WaitSec, &e.ScanStatus, &e.ScanReason, &e.LocalPct, &e.TargetOutboundPct); err != nil {
			return nil, err
		}
		e.ChannelID = uint64(channelID)
		e.FirstAt = firstAt.UTC().Format(time.RFC3339)
		e.LastAt = lastAt.UTC().Format(time.RFC3339)
		e.ScanAt = scanAt.UTC().Format(time.RFC3339)
		out = append(out, e)
	}
	return out, rows.Err()
}

// fetchDemandSummary24h returns, per channel, the unmet demand recorded in
// the last 24 hours. It is empty while the mode is off.
func (s *RebalanceService) fetchDemandSummary24h(ctx context.Context) map[uint64]rebalanceDemandSummary {
	out := map[uint64]rebalanceDemandSummary{}
	if s.db == nil {
		return out
	}
	rows, err := s.db.Query(ctx, `
select channel_id, coalesce(sum(htlcs), 0), coalesce(sum(potential_fee_sat), 0)
from rebalance_demand_events
where last_at >= now() - interval '24 hours'
group by channel_id`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var channelID int64
		var sum rebalanceDemandSummary
		if err := rows.Scan(&channelID, &sum.HTLCs, &sum.PotentialFeeSat); err != nil {
			return out
		}
		out[uint64(channelID)] = sum
	}
	return out
}
