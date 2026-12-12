import { useTranslation } from 'react-i18next'
import { rebalanceEligibility } from './eligibility'
import RebalanceEligibility from './RebalanceEligibility'
import type { RebalanceChannel, RebalanceConfig } from './types'

type Props = {
  channel: RebalanceChannel
  config: RebalanceConfig | null
  bypass: boolean
  manualBlockedReason?: string
  onAuto: (enabled: boolean) => void
  onRestart: (enabled: boolean) => void
  onBypass: (enabled: boolean) => void
  onGuaranteed: (enabled: boolean) => void
  onExclude: (enabled: boolean) => void
  onAutoTarget: (enabled: boolean) => void
}

export default function ChannelRebalanceControls({ channel, config, bypass, manualBlockedReason, onAuto, onRestart, onBypass, onGuaranteed, onExclude, onAutoTarget }: Props) {
  const { t } = useTranslation()
  const parked = channel.automation_mode === 'parked'
  const conviction = config ? rebalanceEligibility(channel, config).conviction : false
  const label = 'flex items-start gap-2 text-xs text-fog/75'
  return (
    <div className="mt-3 min-w-0 space-y-2">
      <RebalanceEligibility channel={{ ...channel, auto_bypass_cost_gate: bypass }} config={config} manualBlockedReason={manualBlockedReason} />
      <details className="group w-80 max-w-full rounded-xl border border-white/10 p-2">
        <summary className="flex cursor-pointer list-none items-start gap-1.5 rounded focus-visible:outline focus-visible:outline-2 focus-visible:outline-sky-300 [&::-webkit-details-marker]:hidden text-xs text-fog/80"><svg aria-hidden="true" viewBox="0 0 20 20" className="mt-0.5 h-3 w-3 shrink-0 text-fog/50 transition-transform group-open:rotate-90" fill="currentColor"><path d="M7 4.5 13.5 10 7 15.5v-11Z" /></svg><span>{t('rebalanceEligibility.controls')}</span></summary>
        <div className="mt-3 space-y-3">
          <fieldset className="space-y-2" disabled={parked}>
            <legend className="mb-2 text-xs font-semibold text-fog">{t('rebalanceEligibility.targetControls')}</legend>
            <label className={label}><input type="checkbox" checked={channel.auto_enabled} onChange={(event) => onAuto(event.target.checked)} />{t('rebalanceCenter.channels.auto')}</label>
            <label className={label}><input type="checkbox" checked={channel.manual_restart_enabled} onChange={(event) => onRestart(event.target.checked)} />{t('rebalanceEligibility.manualRestart')}</label>
            <p className="text-[11px] text-fog/55">{t('rebalanceEligibility.modeHint')}</p>
            <div className="space-y-2 border-l border-white/15 pl-3">
              <label className={label}><input type="checkbox" checked={bypass} disabled={conviction} onChange={(event) => onBypass(event.target.checked)} />{t('rebalanceCenter.channels.autoBypassCostGate')}</label>
              <p className="text-[11px] text-fog/55">{t(conviction ? 'rebalanceEligibility.convictionHint' : 'rebalanceEligibility.bypassHint')}</p>
            </div>
            <label className={label}><input type="checkbox" checked={Boolean(channel.guaranteed_rebalance_enabled)} onChange={(event) => onGuaranteed(event.target.checked)} />{t('rebalanceCenter.channels.guaranteedRebalance')}</label>
            <p className="text-[11px] text-fog/55">{t('rebalanceCenter.channelsHints.guaranteedRebalance')}</p>
            {config?.auto_target_enabled && <label className={label}><input type="checkbox" checked={channel.auto_target_managed ?? true} onChange={(event) => onAutoTarget(event.target.checked)} />{t('rebalanceCenter.autoTarget.managed')}</label>}
          </fieldset>
          <fieldset className="border-t border-white/10 pt-2" disabled={parked}>
            <legend className="text-xs font-semibold text-fog">{t('rebalanceEligibility.sourceControls')}</legend>
            <label className={label}><input type="checkbox" checked={channel.excluded_as_source} onChange={(event) => onExclude(event.target.checked)} />{t('rebalanceCenter.channels.excludeSource')}</label>
            <p className="mt-1 text-[11px] text-fog/55">{t('rebalanceEligibility.sourceHint')}</p>
          </fieldset>
        </div>
      </details>
    </div>
  )
}
