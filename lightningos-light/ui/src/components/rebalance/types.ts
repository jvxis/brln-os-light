export type RebalanceConfig = {
  auto_enabled: boolean
  profile?: string
  scheduler_mode: string
  sovereign_candidate_scope: string
  sovereign_max_jobs_per_cycle: number
  sovereign_min_expected_profit_sat: number
  sovereign_low_success_min_rate: number
  sovereign_low_success_min_profit_cost_ratio: number
  sovereign_budget_efficiency_min_ratio: number
  sovereign_route_dead_source_share: number
  sovereign_risk_score_floor: number
  sovereign_gain_v3_cold_start_pct: number
  fast_path_max_timeout_sec: number
  sovereign_top_bucket_pct: number
  sovereign_attribution_window_hours: number
  sovereign_slow_seller_window_hours: number
  sovereign_target_source_quarantine_hours: number
  sovereign_structural_cooldown_repeat_hours: number
  sovereign_exploration_slot_pct: number
  sovereign_ev_weighted_scoring: boolean
  sovereign_source_opportunity_cost_enabled: boolean
  sovereign_slow_seller_enabled: boolean
  scan_interval_sec: number
  deadband_pct: number
  source_min_local_pct: number
  econ_ratio: number
  econ_ratio_max_ppm: number
  fee_limit_ppm: number
  lost_profit: boolean
  fail_tolerance_ppm: number
  roi_min: number
  daily_budget_pct: number
  daily_budget_min_sat: number
  daily_budget_base_days: number
  sovereign_budget_efficiency_autofee_aligned: boolean
  keepalive_refill_enabled: boolean
  keepalive_refill_after_hours: number
  keepalive_refill_pct: number
  source_routeability_quarantine_hours: number
  stock_gate_enabled: boolean
  realized_price_cap_enabled: boolean
  peer_fee_as_cost_enabled: boolean
  demand_event_mode: 'off' | 'shadow'
  stock_gate_min_stock_pct: number
  stock_gate_cover_days: number
  discovery_steps: number
  discovery_ceiling_pct: number
  discovery_daily_budget_sat: number
  budget_mode: string
  budget_unlimited: boolean
  budget_auto_only: boolean
  manual_reserve_enabled: boolean
  manual_reserve_mode: string
  manual_reserve_value: number
  max_concurrent: number
  min_amount_sat: number
  max_amount_sat: number
  min_split_enabled: boolean
  min_probe_sat: number
  min_execute_sat: number
  mpp_enabled: boolean
  mpp_max_shards: number
  mpp_parallelism: number
  mpp_min_shard_sat: number
  mpp_round_timeout_sec: number
  mpp_auto_only: boolean
  fee_ladder_steps: number
  amount_probe_steps: number
  amount_probe_adaptive: boolean
  attempt_timeout_sec: number
  rebalance_timeout_sec: number
  manual_restart_watch: boolean
  manual_restart_ignore_economic_gates: boolean
  cooldown_probe_enabled: boolean
  mc_half_life_sec: number
  payback_mode_flags: number
  fresh_paid_liquidity_lock_enabled: boolean
  fresh_paid_liquidity_lock_hours: number
  unlock_days: number
  critical_release_pct: number
  critical_min_sources: number
  critical_min_available_sats: number
  critical_cycles: number
  rebalance_cost_floor_ppm: number
  source_min_payback_progress: number
  mission_control_reinforce: boolean
  gain_model_version: number
  velocity_weight: number
  autofee_settling_window_sec: number
  autofee_settling_multiplier: number
  delegated_fast_path_enabled: boolean
  delegated_fast_path_strict_payback: boolean
  auto_target_enabled: boolean
  auto_target_max_pct: number
  auto_target_min_pct: number
  auto_target_step_pct: number
  auto_target_eval_interval_hours: number
  auto_target_max_ups_per_cycle: number
  auto_target_max_local_sat: number
  auto_target_min_drain_rate_sat_per_hr: number
  auto_target_min_revenue_7d_sat: number
  auto_target_up_success_threshold: number
  auto_target_down_success_threshold: number
  auto_target_drain_first_multiplier: number
  auto_target_up_sellthrough_factor: number
  auto_target_down_sellthrough_factor: number
  auto_target_max_downs_per_cycle: number
  auto_target_idle_up_days: number
}

export type RebalanceAutoTargetHistoryItem = {
  id: number
  channel_id: number
  channel_point?: string
  decided_at: string
  prev_target_pct: number
  new_target_pct: number
  direction: string
  applied: boolean
  trigger_signals?: Record<string, unknown>
  measurement_window_hours: number
}

export type RebalanceSovereignDecision = {
  channel_id: number
  channel_point: string
  peer_alias: string
  selected: boolean
  reason: string
  score: number
  amount_sat: number
  expected_gain_sat: number
  estimated_cost_sat: number
  expected_profit_sat: number
  expected_roi: number
  expected_roi_valid: boolean
  budget_cost_sat?: number
  historical_attempts?: number
  historical_successes?: number
  historical_success_rate?: number
  recent_structural_failures?: number
  recent_rebalance_sent_sat?: number
  recent_rebalance_target_sat?: number
  target_class?: string
  attribution_window_hours?: number
  slow_seller_window_hours?: number
  recent_forward_24h_sat?: number
  recent_forward_fee_24h_sat?: number
  recent_realized_net_24h_sat?: number
  recent_forwarded_after_sat?: number
  recent_forward_fee_after_sat?: number
  recent_forward_slow_sat?: number
  recent_forward_fee_slow_sat?: number
  recent_realized_net_slow_sat?: number
  recent_realized_sent_sat?: number
  recent_realized_forward_sat?: number
  recent_realized_fee_sat?: number
  recent_realized_net_sat?: number
  success_multiplier?: number
  roi_multiplier?: number
  budget_efficiency_multiplier?: number
  unsold_liquidity_multiplier?: number
  unsold_paid_sat?: number
  unsold_oldest_at?: string
  unsold_last_paid_at?: string
  inventory_probe?: boolean
  keepalive_refill?: boolean
  stock_unsold_sat?: number
  stock_allowed_sat?: number
  stock_demand_sat?: number
  stock_sibling_local_sat?: number
  discovery?: boolean
  discovery_step?: number
  discovery_fee_cap_ppm?: number
  realized_economics_multiplier?: number
	intent_kind?: string
	intent_reason?: string
	intent_confidence?: number
	intent_applied?: boolean
	intent_shadow?: boolean
	intent_score_before?: number
	intent_score_after?: number
}

export type RebalanceSovereignHistory = {
  id?: number
  scan_at: string
  mode: string
  status: string
  candidates: number
  selected: number
  expected_profit_sat: number
  budget_remaining_sat: number
  skip_reasons?: Record<string, number>
  selected_decisions?: RebalanceSovereignDecision[]
  decisions?: RebalanceSovereignDecision[]
  detail?: string
}

export type RebalanceOverview = {
  auto_enabled: boolean
  profile?: string
  scheduler_mode?: string
  sovereign_last_decision_at?: string
  sovereign_last_mode?: string
  sovereign_candidates?: number
  sovereign_selected?: number
  sovereign_expected_profit_sat?: number
  sovereign_budget_remaining_sat?: number
  sovereign_decisions?: RebalanceSovereignDecision[]
  sovereign_history_24h?: RebalanceSovereignHistory[]
  last_scan_at?: string
  last_scan_status?: string
  last_scan_detail?: string
  last_scan_candidates?: number
  last_scan_remaining_budget_sat?: number
  last_scan_reasons?: Record<string, number>
  last_scan_top_score_sat?: number
  last_scan_profit_skipped?: number
  last_scan_queued?: number
  last_scan_skipped?: RebalanceScanSkip[]
  last_manual_restart_at?: string
  last_manual_restart_queued?: number
  last_manual_restart_reasons?: Record<string, number>
  last_mc_reset_at?: string
  last_mc_reset_reason?: string
  mc_reset_count?: number
  mc_reset_cooldown_sec?: number
  mc_reset_cooldown_remaining_sec?: number
  eligible_sources?: number
  targets_needing?: number
  daily_budget_sat: number
  daily_budget_base_sat?: number
  daily_budget_short_term_sat?: number
  daily_spent_sat: number
  daily_spent_auto_sat: number
  daily_spent_manual_sat: number
  remaining_total_sat?: number
  remaining_for_auto_sat?: number
  budget_unlimited?: boolean
  budget_auto_only?: boolean
  manual_reserve_enabled?: boolean
  manual_reserve_mode?: string
  manual_reserve_value?: number
  manual_reserve_sat?: number
  manual_reserve_remaining_sat?: number
  live_cost_sat: number
  effectiveness_7d: number
  effectiveness_execution_7d?: number
  effectiveness_30d?: number
  fast_path_hit_rate_30d?: number
  payback_progress_rebalanced_30d?: number
  health_signals_30d_ready?: boolean
  jobs_without_attempt_7d?: number
  jobs_without_attempt_rate_7d?: number
  roi_7d: number
  sovereign_rebalance_amount_7d_sat?: number
  sovereign_rebalance_cost_7d_sat?: number
  sovereign_rebalance_cost_7d_ppm?: number
  sovereign_forward_amount_7d_sat?: number
  sovereign_forward_fee_7d_sat?: number
  sovereign_forward_fee_7d_ppm?: number
  sovereign_realized_net_7d_sat?: number
  sovereign_sellthrough_7d?: number
  sovereign_forward_amount_slow_7d_sat?: number
  sovereign_forward_fee_slow_7d_sat?: number
  sovereign_realized_net_slow_7d_sat?: number
  sovereign_sellthrough_slow_7d?: number
  sovereign_sellthrough_window_hours?: number
  sovereign_sellthrough_slow_window_hours?: number
  sovereign_sellthrough_mature_7d?: number
  sovereign_sellthrough_mature_jobs_7d?: number
  sovereign_sellthrough_to_date_7d?: number
  sovereign_jobs_7d?: number
  sovereign_exploration_jobs_7d?: number
  sovereign_exploration_share_7d?: number
  sovereign_exploration_rebalance_amount_7d_sat?: number
  sovereign_exploration_rebalance_cost_7d_sat?: number
  sovereign_exploration_forward_amount_7d_sat?: number
  sovereign_exploration_forward_fee_7d_sat?: number
  sovereign_exploration_realized_net_7d_sat?: number
  sovereign_exploration_sellthrough_7d?: number
  sovereign_exploration_realized_net_slow_7d_sat?: number
  sovereign_exploration_sellthrough_slow_7d?: number
  jobs_24h?: number
  success_jobs_24h?: number
  job_success_rate_24h?: number
  attempts_24h?: number
  failed_attempts_24h?: number
  attempt_success_rate_24h?: number
  attempts_per_success_attempt_24h?: number
  success_sats_per_attempt_24h?: number
  success_attempts_24h?: number
  success_amount_24h_sat?: number
  success_avg_amount_24h_sat?: number
  success_below_min_attempts_24h?: number
  success_below_min_amount_24h_sat?: number
  success_below_min_rate_24h?: number
  fast_path_attempts_24h?: number
  fast_path_successes_24h?: number
  fast_path_hit_rate_24h?: number
  fast_path_failures_24h?: number
  fast_path_fallthroughs_24h?: number
  fast_path_duration_p50_ms?: number
  fast_path_duration_p95_ms?: number
  fast_path_fail_reasons_24h?: Array<{ category: string; count: number }>
  payback_revenue_sat: number
  payback_revenue_rebalanced_sat: number
  payback_cost_sat: number
  payback_progress: number
  payback_progress_rebalanced: number
  mpp_shadow_jobs_24h?: number
  mpp_shadow_plan_ready_24h?: number
  mpp_shadow_planned_sat_24h?: number
  mpp_shadow_actual_sent_sat_24h?: number
  mpp_shadow_in_progress_jobs_24h?: number
  mpp_shadow_success_jobs_24h?: number
  mpp_shadow_failed_jobs_24h?: number
  mpp_shadow_partial_jobs_24h?: number
  mpp_shadow_floor_blocked_sources_24h?: number
  mpp_shadow_avg_planned_shards_24h?: number
  mpp_shadow_avg_actual_attempts_24h?: number
  mpp_structural_abort_jobs_24h?: number
  top_failure_reasons_30m?: RebalanceReasonStat[]
  route_dead_targets_30m?: RebalanceTargetStat[]
  node_calibration?: RebalanceNodeCalibration
}

export type RebalanceNodeCalibration = {
  node_class: string // small | medium | large | xl | unknown
  liquidity_class: string // drained | balanced | full
  channel_count: number
  total_channel_count: number
  total_capacity_sat: number
  local_capacity_sat: number
  inbound_capacity_sat: number
  avg_capacity_sat: number
  local_ratio: number
}

export type RebalanceConfigSnapshot = {
  id: number
  name: string
  kind: string // manual | auto
  profile: string
  created_at: string
}

export type RebalanceReasonStat = {
  reason: string
  count: number
}

export type RebalanceTargetStat = {
  channel_id: number
  peer_alias?: string
  failed_sources: number
  failure_attempts: number
  last_failure_at?: string
  reason?: string
}

export type RebalanceScanSkip = {
  channel_id: number
  channel_point: string
  peer_alias: string
  target_outbound_pct: number
  target_amount_sat: number
  expected_gain_sat: number
  estimated_cost_sat: number
  expected_roi: number
  expected_roi_valid: boolean
  reason: string
}

export type RebalancePairStat = {
  source_channel_id: number
  source_channel_point?: string
  source_peer_alias?: string
  target_channel_id: number
  target_channel_point?: string
  target_peer_alias?: string
  last_success_at?: string
  last_fail_at?: string
  last_fail_reason?: string
  fail_count: number
  permanent_fail_score: number
  success_amount_sat: number
  success_fee_ppm: number
  last_success_route_hops?: string[]
}

export type RebalanceChannel = {
  channel_id: number
  channel_id_str: string
  channel_point: string
  peer_alias: string
  remote_pubkey: string
  active: boolean
  private: boolean
  capacity_sat: number
  local_balance_sat: number
  remote_balance_sat: number
  local_pct: number
  remote_pct: number
  outgoing_fee_ppm: number
  outgoing_base_msat: number
  peer_fee_rate_ppm: number
  peer_base_msat: number
  spread_ppm: number
  initiator: boolean
  peer_policy_known: boolean
  effective_econ_ratio: number
  fee_budget_ppm: number
  economic_fee_floor_ppm: number
  economic_required_cost_ppm: number
  economic_reference_amount_sat: number
  economic_floor_reason?: string
  economic_blocked_reason?: string
  target_outbound_pct: number
  target_amount_sat: number
  auto_enabled: boolean
  manual_restart_enabled: boolean
  guaranteed_rebalance_enabled: boolean
  auto_target_managed?: boolean
  automation_mode?: 'normal' | 'parked' | 'close_candidate'
  fixed_fee_ppm?: number
  review_at?: string
  automation_note?: string
  parked_at?: string
  use_default_econ_ratio: boolean
  econ_ratio_override?: number
  auto_bypass_cost_gate?: boolean
  eligible_as_target: boolean
  eligible_as_manual_target: boolean
  autopilot_reason?: string
  autopilot_reason_at?: string
  unmet_demand_24h_htlcs?: number
  unmet_demand_24h_fee_sat?: number
  eligible_as_source: boolean
  protected_liquidity_sat: number
  effective_protected_sat: number
  payback_progress: number
  time_to_payback_hours?: number
  time_to_payback_valid?: boolean
  max_source_sat: number
  revenue_7d_sat: number
  drain_rate_sat_per_hour?: number
  rebalance_cost_7d_sat: number
  rebalance_cost_7d_ppm: number
  rebalance_amount_7d_sat: number
  roi_estimate: number
  roi_estimate_valid?: boolean
  excluded_as_source: boolean
  source_quarantined?: boolean
  source_quarantine_until?: string
  source_opportunity_cost_sat?: number
}

export type RebalanceJob = {
  id: number
  created_at: string
  completed_at?: string
  source: string
  status: string
  trigger_reason?: string
  reason?: string
  target_channel_id: number
  target_channel_point: string
  target_peer_alias?: string
  target_outbound_pct: number
  target_amount_sat: number
  sovereign_expected_gain_sat?: number
  sovereign_estimated_cost_sat?: number
  sovereign_expected_profit_sat?: number
  sovereign_budget_cost_sat?: number
  sovereign_score?: number
  exploration_slot?: boolean
  actual_sent_sat?: number
  actual_rebalance_fee_sat?: number
  forward_1h_count?: number
  forward_1h_amount_sat?: number
  forward_1h_fee_sat?: number
  attributed_forward_1h_amount_sat?: number
  attributed_forward_1h_fee_sat?: number
  realized_net_1h_sat?: number
  forward_6h_count?: number
  forward_6h_amount_sat?: number
  forward_6h_fee_sat?: number
  attributed_forward_6h_amount_sat?: number
  attributed_forward_6h_fee_sat?: number
  realized_net_6h_sat?: number
  forward_24h_count?: number
  forward_24h_amount_sat?: number
  forward_24h_fee_sat?: number
  attributed_forward_24h_amount_sat?: number
  attributed_forward_24h_fee_sat?: number
  realized_net_24h_sat?: number
}

export type RebalanceAttempt = {
  id: number
  job_id: number
  attempt_index: number
  source_channel_id: number
  source_peer_alias?: string
  amount_sat: number
  fee_limit_ppm: number
  fee_paid_sat: number
  status: string
  payment_hash?: string
  fail_reason?: string
  started_at?: string
  finished_at?: string
}
