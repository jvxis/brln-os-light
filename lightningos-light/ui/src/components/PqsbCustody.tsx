import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { getCustodySetup, activateCustody, getCustodyVaults, prepareCustodyVault, verifyCustodyBackup, returnCustodyVault, sendOnchain, type CustodyInventory } from '../api'

function FieldHelp({ label, hint }: { label: string; hint: string }) {
  const id = useId()
  const [visible, setVisible] = useState(false)
  return <div className="mb-1 text-sm">
    <span className="font-semibold">{label}</span>
    <button type="button" className="ml-1 inline-flex h-7 w-7 items-center justify-center rounded-full text-glow focus-visible:outline"
      aria-label={label + ' (?)'} aria-expanded={visible} aria-describedby={visible ? id : undefined}
      onMouseEnter={() => setVisible(true)} onMouseLeave={() => setVisible(false)}
      onFocus={() => setVisible(true)} onBlur={() => setVisible(false)} onClick={() => setVisible(true)}
      onKeyDown={event => { if (visible && event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); setVisible(false) } }}>
      <span aria-hidden="true" className="inline-flex h-4 w-4 items-center justify-center rounded-full border border-current text-xs">?</span>
    </button>
    {visible && <p id={id} role="tooltip" className="mb-2 rounded-lg bg-ink/70 px-3 py-2 text-fog/90">{hint}</p>}
  </div>
}

export default function PqsbCustody({ coin, refreshWallet }: {
  coin?: { outpoint: string; locked?: boolean; confirmations: number }
  refreshWallet: () => void
}) {
  const { t, i18n } = useTranslation()
  const [state, setState] = useState<CustodyInventory>({vaults:[],preparing:'',failed:''})
  const [setup, setSetup] = useState<Awaited<ReturnType<typeof getCustodySetup>> | null>(null)
  const [recoveryPassword, setRecoveryPassword] = useState('')
  const [repeatPassword, setRepeatPassword] = useState('')
  const [file, setFile] = useState<File | null>(null)
  const [source, setSource] = useState('')
  const [rate, setRate] = useState('2')
  const [returnRate, setReturnRate] = useState('2')
  const [password, setPassword] = useState('')
  const [proof, setProof] = useState('')
  const [error, setError] = useState('')
  const [statusError, setStatusError] = useState(false)
  const [opened, setOpened] = useState(false)
  const [busy, setBusy] = useState(false)
  const dialog = useRef<HTMLDialogElement>(null)
  const refresh = useCallback(async () => {
    const config = await getCustodySetup()
    setSetup(config)
    if (config.active || config.legacy) setState(await getCustodyVaults())
    else setState({vaults:[],preparing:'',failed:''})
    setStatusError(false)
  }, [])
  const v = state.vaults.find(row => row.source === source)
  const waiting = Boolean(state.preparing || (v?.funded && !v.returned && (v.confirmations === 0 || v.return_pending)))
  useEffect(() => { refresh().catch(() => setStatusError(true)) }, [refresh])
  useEffect(() => {
    if (!opened || (!waiting && !statusError)) return
    let active = true
    let timer: number
    async function poll() {
      try { await refresh() } catch { if (active) setStatusError(true) }
      if (active) timer = window.setTimeout(poll, 4000)
    }
    timer = window.setTimeout(poll, 4000)
    return () => { active = false; window.clearTimeout(timer) }
  }, [opened, waiting, statusError, refresh])
  if (!setup) return statusError ? <button className="btn-secondary" onClick={() => refresh().catch(() => setStatusError(true))}>{t('custody.retryStatus')}</button> : null
  async function act(fn: () => Promise<unknown>) {
    setBusy(true); setError(''); setPassword('')
    try { await fn(); await refresh().catch(() => setStatusError(true)); refreshWallet() }
    catch (e) { setError(e instanceof Error ? e.message : String(e)) }
    finally { setBusy(false) }
  }
  const open = (src: string) => {
    setFile(null); setRecoveryPassword(''); setRepeatPassword(''); setOpened(true); setSource(src || state.preparing || state.vaults.find(row => !row.returned)?.source || state.vaults[0]?.source || ''); setProof(''); setPassword(''); setError(''); dialog.current?.showModal()
    refresh().catch(() => setStatusError(true))
  }
  const nums = (n: number) => n.toLocaleString(i18n.language) + ' sats'
  const stage = !source ? 'choose' : !v ? (state.preparing === source ? 'signing' : 'prepare') :
    v.returned ? 'done' : v.return_pending ? 'returning' : v.funded ? (v.confirmations > 0 ? 'funded' : 'pending') :
    v.verified ? 'deposit' : 'backup'
  const help = (label: string, hint: string) => <FieldHelp label={t(label)} hint={t(hint)} />
  return <section className="space-y-2 text-sm">
    <button className="btn-secondary" onClick={() => open(coin?.outpoint ?? '')}>{t('custody.title')}</button>
    <dialog ref={dialog} onClose={() => { setOpened(false); setFile(null); setRecoveryPassword(''); setRepeatPassword(''); setPassword(''); setProof('') }} aria-label={t('custody.title')}
      className="m-auto max-h-[85dvh] w-[min(40rem,94vw)] overflow-y-auto rounded-2xl border border-white/15 bg-slate p-5 text-fog backdrop:bg-black/70">
      <header className="flex items-center justify-between"><h2 className="text-xl font-semibold">{t('custody.title')}</h2>
        <button className="btn-secondary" onClick={() => dialog.current?.close()}>{t('common.close')}</button></header>
      <p className="my-3 text-sm text-fog/70">{t('custody.risk')}</p>
      {!setup.active && setup.supported && <fieldset className="my-4 space-y-2" disabled={busy}>
        <legend>{t('custody.activate')}</legend>
        <p>{t('custody.setupHint')}</p>
        {help('custody.pass','custody.passTip')}
        <input className="input-field" type="password" autoComplete="new-password" aria-label={t('custody.pass')} placeholder={t('custody.pass')} value={recoveryPassword} onChange={e => setRecoveryPassword(e.target.value)} />
        <input className="input-field" type="password" autoComplete="new-password" aria-label={t('custody.repeat')} placeholder={t('custody.repeat')} value={repeatPassword} onChange={e => setRepeatPassword(e.target.value)} />
        {help('pqsb.password','custody.loginTip')}
        <input className="input-field" type="password" autoComplete="current-password"  aria-label={t('pqsb.password')} placeholder={t('pqsb.password')} value={password} onChange={e => setPassword(e.target.value)} />
        <button className="btn-primary" disabled={!password || password===recoveryPassword || recoveryPassword.length<12 || recoveryPassword!==repeatPassword} onClick={() => act(async () => {
          const {recoverySetup} = await import('../utils/pqsbBackup')
          const key = await recoverySetup(recoveryPassword)
          await activateCustody(key.recipient,key.identity,password)
          setRecoveryPassword(''); setRepeatPassword('')
        })}>{t('custody.activate')}</button>
      </fieldset>}
      {!setup.active && !setup.legacy && !setup.supported && <p>{t('custody.unsupported')}</p>}
      {(setup.active || setup.legacy) && <div>{help('custody.coin', 'custody.coinHelp')}
        <select aria-label={t('custody.coin')} className="input-field" value={source} onChange={e => { setFile(null); setRecoveryPassword(''); setSource(e.target.value); setProof(''); setPassword('') }}>
          <option value="">{t('custody.choose')}</option>
          {state.preparing && state.preparing !== coin?.outpoint && !state.vaults.some(row => row.source === state.preparing) && <option value={state.preparing}>{state.preparing}</option>}
          {coin && !state.vaults.some(r => r.source === coin.outpoint) && <option value={coin.outpoint}>{coin.outpoint}</option>}
          {state.vaults.map(r => <option key={r.source} value={r.source}>{r.source.slice(0, 12)}…{r.source.slice(-5)} · {nums(r.amount_sat)}</option>)}
        </select></div>}
      <div className="mt-3 space-y-3">
        {(setup.active || setup.legacy) && <div role="status" className="rounded-xl border border-glow/30 bg-glow/5 p-4">
          <h3 className="text-base font-semibold">{t('custody.stages.' + stage)}</h3>
          <p className="mt-1 text-sm text-fog/80">{t('custody.steps.' + stage)}</p>
        </div>}
        {statusError && <p role="status">{t('custody.statusUnavailable')}</p>}
        {state.preparing && state.preparing !== source && !v && <p>{t('custody.otherBusy')}</p>}
        {source && state.failed === source && <p role="alert">{t('custody.failed')}</p>}
        {(setup.active || setup.legacy) && source && !v && !state.preparing && <>
          <div>{help('custody.depositRate','custody.depositTip')}<input aria-label={t('custody.depositRate')} className="input-field" type="number" min="1" max="1000" value={rate} onChange={e => setRate(e.target.value)} /></div>
          <div>{help('custody.returnRate','custody.returnTip')}<input aria-label={t('custody.returnRate')} className="input-field" type="number" min="1" max="1000" value={returnRate} onChange={e => setReturnRate(e.target.value)} /></div>
          {help('pqsb.password','custody.loginTip')}
          <input className="input-field" autoComplete="current-password" type="password" aria-label={t('pqsb.password')} placeholder={t('pqsb.password')} value={password} onChange={e => setPassword(e.target.value)} />
          <button className="btn-primary" disabled={busy || !password || coin?.outpoint !== source || coin.locked || !coin.confirmations} onClick={() => act(() => prepareCustodyVault(source, Number(rate), Number(returnRate), password))}>{t('custody.prepare')}</button>
        </>}
        {v && <>
          <div className="flex flex-wrap items-baseline justify-between gap-2 border-b border-white/10 pb-2"><span>{t('custody.amount')}</span><strong className="text-lg tabular-nums">{nums(v.amount_sat)}</strong></div>
          <details className="rounded-lg border border-white/10 px-3 py-2" open={stage==='deposit' || undefined} key={source + stage}>
            <summary className="cursor-pointer">{t('custody.details')}</summary>
            <p className="mt-2">{t('custody.fees', { fund: nums(v.funding_fee_sat), refund: nums(v.return_fee_sat) })}</p>
            {help('custody.destination','custody.addressTip')}<code className="block break-all text-xs">{v.return_address}</code>
          </details>
          {!v.verified && <div>{help('custody.backupFile','custody.backupTip')}<a className="btn-primary inline-flex" href={'/api/onchain/pqsb-custody/' + encodeURIComponent(source) + '/backup'} download>{t('custody.download')}</a></div>}
          {!v.verified && v.backup_format==='los-pqsb-1' && <fieldset className="space-y-2" disabled={busy}>
            <label className="block">{t('custody.selectFile')}<input className="input-field" type="file" accept=".json" onChange={e=>setFile(e.target.files?.[0]??null)} /></label>
            {help('custody.pass','custody.passTip')}
            <input className="input-field" autoComplete="off" type="password" aria-label={t('custody.pass')} placeholder={t('custody.pass')} value={recoveryPassword} onChange={e=>setRecoveryPassword(e.target.value)} />
            <button className="btn-secondary" disabled={!file || !recoveryPassword} onClick={()=>act(async()=>{
              const {openRecovery}=await import('../utils/pqsbBackup')
              let receipt
              try {receipt=await openRecovery(file!,recoveryPassword)} catch {throw new Error(t('custody.unlockFailed'))}
              if(receipt.source!==source || receipt.funding_txid!==v.funding_txid || receipt.return_address!==v.return_address) throw new Error(t('custody.wrongVault'))
              await verifyCustodyBackup(source,receipt.proof)
              setRecoveryPassword(''); setFile(null)
            })}>{t('custody.verify')}</button>
          </fieldset>}
          {!v.verified && v.backup_format!=='los-pqsb-1' && <><p>{t('custody.proofHint')}</p>
            <code className="block break-all rounded bg-ink/60 p-2 text-xs select-all">python3 /opt/lightningos-pqsb/vault.py inspect --archive pqsb-{v.funding_txid}.age --identity pqsb-identity.txt</code>
            <input className="input-field" aria-label={t('custody.proof')} placeholder={t('custody.proof')} value={proof} onChange={e => setProof(e.target.value.trim())} />
            <button className="btn-secondary" disabled={busy || proof.length !== 48} onClick={() => act(() => verifyCustodyBackup(source, proof))}>{t('custody.verify')}</button></>}
          {v.verified && !v.funded && <button className="btn-primary" disabled={busy} onClick={() => { dialog.current?.close(); void act(() => sendOnchain({
            address:v.address, sweep_all:true, amount_sat:0, sat_per_vbyte:v.sat_per_vbyte, outpoints:[source], label:'pqsb-v1:'+source
          })).finally(() => { setOpened(true); dialog.current?.showModal() }) }}>{t('pqsb.confirm')}</button>}

          {v.confirmations > 0 && !v.returned && !v.return_pending && <>
            {help('pqsb.password','custody.loginTip')}
          <input className="input-field" autoComplete="current-password" type="password" aria-label={t('pqsb.password')} placeholder={t('pqsb.password')} value={password} onChange={e => setPassword(e.target.value)} />
            <button className="btn-primary" disabled={busy || !password} onClick={() => act(() => returnCustodyVault(source, password))}>{t('pqsb.recover')}</button>
          </>}
          <details className="rounded-lg border border-white/10 px-3 py-2" key={'recovery-' + source}>
            <summary className="cursor-pointer">{t('custody.files')}</summary>
            <div className="mt-2 space-y-2">
              {v.verified && <><p>{t('custody.backupTip')}</p><a className="btn-secondary inline-flex" href={'/api/onchain/pqsb-custody/' + encodeURIComponent(source) + '/backup'} download>{t('custody.download')}</a></>}
              {v.backup_format==='los-pqsb-1' && <>{help('custody.offlineTool','custody.toolTip')}<a href="/pqsb-recovery.html" download className="btn-secondary inline-flex">{t('custody.offlineTool')}</a></>}
              {!v.verified && v.backup_format!=='los-pqsb-1' && <p>{t('custody.backupTip')}</p>}
            </div>
          </details>
        </>}
        <button className="btn-secondary" disabled={busy} onClick={async () => {
          setBusy(true); setError('')
          try { await refresh() } catch { setStatusError(true) }
          finally { setBusy(false) }
        }}>{t('pqsb.refresh')}</button>
        {error && <p role="alert" className="text-ember">{error === 'vault network does not match synced LND' ? t('custody.checkNetwork') : error}</p>}
      </div>
    </dialog>
  </section>
}
