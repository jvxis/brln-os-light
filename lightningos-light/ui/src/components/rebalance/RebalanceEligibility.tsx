import { useTranslation } from 'react-i18next'
import { rebalanceEligibility } from './eligibility'
import type { RebalanceChannel, RebalanceConfig } from './types'

export default function RebalanceEligibility({ channel, config, manualBlockedReason }: { channel?: RebalanceChannel; config?: RebalanceConfig | null; manualBlockedReason?: string }) {
  const { t } = useTranslation()
  if (!channel || !config) return <span className="text-xs text-fog/50">{t('rebalanceEligibility.unavailable')}</span>
  const state = rebalanceEligibility(channel, config)
  const badge = 'rounded-full border border-white/15 px-2 py-0.5 text-[11px]'
  const autopilotReasonLabel = (code: string) => t(`rebalanceEligibility.autopilotReasons.${code}`, { defaultValue: code })
  return (
    <details className="group mt-2 max-w-full text-xs text-fog/70" onClick={(event) => event.stopPropagation()}>
      <summary className="flex cursor-pointer list-none items-start gap-1.5 rounded focus-visible:outline focus-visible:outline-2 focus-visible:outline-sky-300 [&::-webkit-details-marker]:hidden" aria-label={t('rebalanceEligibility.details')}>
        <svg aria-hidden="true" viewBox="0 0 20 20" className="mt-1 h-3 w-3 shrink-0 text-fog/50 transition-transform group-open:rotate-90" fill="currentColor"><path d="M7 4.5 13.5 10 7 15.5v-11Z" /></svg>
        <span className="flex min-w-0 flex-wrap items-center gap-1">
          <span className={badge}>{t(`rebalanceEligibility.states.${state.automation}`)}</span>
          {state.costBlocked && <span className={`${badge} border-amber-300/40 text-amber-200`}>{t('rebalanceEligibility.costBlocked')}</span>}
          {state.sourceExcluded && <span className={`${badge} text-rose-200`}>{t('rebalanceEligibility.sourceExcluded')}</span>}
          {!state.costBlocked && channel.economic_blocked_reason && <span className={`${badge} text-amber-200`}>{t('rebalanceEligibility.economicWarning')}</span>}
          {channel.autopilot_reason && (
            <span className={`${badge} ${channel.autopilot_reason === 'selected' ? 'border-emerald-300/40 text-emerald-200' : 'text-fog/80'}`}>
              {t('rebalanceEligibility.autopilotBadge', { reason: autopilotReasonLabel(channel.autopilot_reason) })}
            </span>
          )}
        </span>
      </summary>
      <div className="mt-2 max-w-md space-y-2 rounded-xl border border-white/10 bg-ink/80 p-3 text-xs leading-relaxed">
        {manualBlockedReason && <p className="text-amber-200">{t('rebalanceEligibility.manualBlocked', { reason: manualBlockedReason })}</p>}
        <p>{t(`rebalanceEligibility.hints.${state.automation}`)}</p>
        <p>{t(state.costBlocked ? 'rebalanceEligibility.costHint' : 'rebalanceEligibility.noRoutePromise', { budget: channel.fee_budget_ppm, cost: channel.rebalance_cost_7d_ppm > 0 ? channel.rebalance_cost_7d_ppm : config.rebalance_cost_floor_ppm })}</p>
        {(channel.auto_bypass_cost_gate || state.conviction) && <p>{t(state.conviction ? 'rebalanceEligibility.convictionHint' : 'rebalanceEligibility.bypassHint')}</p>}
        {channel.economic_blocked_reason && <p>{t(`rebalanceEligibility.reasons.${channel.economic_blocked_reason}`, { defaultValue: t('rebalanceEligibility.economicWarningHint') })}</p>}
        {state.sourceExcluded && <p>{t('rebalanceEligibility.sourceHint')}</p>}
        {channel.autopilot_reason && (
          <p>
            {t('rebalanceEligibility.autopilotHint', { reason: autopilotReasonLabel(channel.autopilot_reason) })}
            {channel.autopilot_reason_at ? ` ${t('rebalanceEligibility.autopilotScanAt', { time: new Date(channel.autopilot_reason_at).toLocaleTimeString() })}` : ''}
          </p>
        )}
        {(channel.unmet_demand_24h_htlcs ?? 0) > 0 && (
          <p className="text-amber-200">
            {t('rebalanceEligibility.unmetDemand', { n: channel.unmet_demand_24h_htlcs, fee: (channel.unmet_demand_24h_fee_sat ?? 0).toLocaleString() })}
          </p>
        )}
        <p className="text-fog/50">{t('rebalanceEligibility.snapshot')}</p>
      </div>
    </details>
  )
}
