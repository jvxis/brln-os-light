import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { getCustodyVaults, prepareCustodyVault, verifyCustodyBackup, returnCustodyVault, sendOnchain, type CustodyInventory } from '../api'

export default function PqsbCustody({ coin, refreshWallet }: {
  coin?: { outpoint: string; locked?: boolean; confirmations: number }
  refreshWallet: () => void
}) {
  const { t, i18n } = useTranslation()
  const [state, setState] = useState<CustodyInventory | null>(null)
  const [source, setSource] = useState('')
  const [rate, setRate] = useState('2')
  const [returnRate, setReturnRate] = useState('2')
  const [password, setPassword] = useState('')
  const [proof, setProof] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const dialog = useRef<HTMLDialogElement>(null)
  const refresh = useCallback(async () => setState(await getCustodyVaults()), [])
  useEffect(() => { refresh().catch(e => { if (e.status !== 404) setError(e.message) }) }, [refresh])
  useEffect(() => {
    if (!state?.preparing) return
    const timer = window.setInterval(() => refresh().catch(e => setError(e.message)), 4000)
    return () => window.clearInterval(timer)
  }, [state?.preparing, refresh])
  if (!state) return error ? <p role="alert">{error}</p> : null
  async function act(fn: () => Promise<unknown>) {
    setBusy(true); setError('')
    try { await fn(); await refresh(); refreshWallet() }
    catch (e) { setError(e instanceof Error ? e.message : String(e)) }
    finally { setBusy(false); setPassword('') }
  }
  const v = state.vaults.find(row => row.source === source)
  const open = (src: string) => {
    setSource(src); setProof(''); setPassword(''); setError(''); dialog.current?.showModal()
    refresh().catch(e => setError(e.message))
  }
  const nums = (n: number) => n.toLocaleString(i18n.language) + ' sats'
  return <section className="space-y-2 text-sm">
    <button className="btn-secondary" onClick={() => open(coin?.outpoint ?? '')}>{t('custody.title')}</button>
    <dialog ref={dialog} onClose={() => { setPassword(''); setProof('') }} aria-label={t('custody.title')}
      className="m-auto max-h-[85dvh] w-[min(38rem,94vw)] overflow-y-auto rounded-2xl border border-white/15 bg-slate p-5 text-fog backdrop:bg-black/70">
      <header className="flex items-center justify-between"><h2 className="text-xl font-semibold">{t('custody.title')}</h2>
        <button className="btn-secondary" onClick={() => dialog.current?.close()}>{t('common.close')}</button></header>
      <p className="my-3 text-sm text-fog/70">{t('custody.risk')}</p>
      <label className="block">{t('onchainHub.outpoint')}
        <select className="input-field" value={source} onChange={e => { setSource(e.target.value); setProof(''); setPassword('') }}>
          <option value="">{t('custody.choose')}</option>
          {coin && !state.vaults.some(r => r.source === coin.outpoint) && <option value={coin.outpoint}>{coin.outpoint}</option>}
          {state.vaults.map(r => <option key={r.source} value={r.source}>{r.source.slice(0, 12)}…{r.source.slice(-5)} · {nums(r.amount_sat)}</option>)}
        </select></label>
      <div className="mt-3 space-y-3">
        {state.preparing && <p role="status">{t('custody.working')}</p>}
        {source && state.failed === source && <p role="alert">{t('custody.failed')}</p>}
        {source && !v && !state.preparing && <>
          <label className="block">{t('custody.depositRate')}<input className="input-field" type="number" min="1" max="1000" value={rate} onChange={e => setRate(e.target.value)} /></label>
          <label className="block">{t('custody.returnRate')}<input className="input-field" type="number" min="1" max="1000" value={returnRate} onChange={e => setReturnRate(e.target.value)} /></label>
          <input className="input-field" type="password" aria-label={t('pqsb.password')} placeholder={t('pqsb.password')} value={password} onChange={e => setPassword(e.target.value)} />
          <button className="btn-primary" disabled={busy || !password || coin?.outpoint !== source || coin.locked || !coin.confirmations} onClick={() => act(() => prepareCustodyVault(source, Number(rate), Number(returnRate), password))}>{t('custody.prepare')}</button>
        </>}
        {v && <>
          <p>{t('custody.amount')} <strong>{nums(v.amount_sat)}</strong></p>
          <p>{t('custody.fees', { fund: nums(v.funding_fee_sat), refund: nums(v.return_fee_sat) })}</p>
          <p className="break-all">{t('custody.destination')} <code>{v.return_address}</code></p>
          <a className="btn-secondary inline-flex" href={'/api/onchain/pqsb-custody/' + encodeURIComponent(source) + '/backup'} download>{t('custody.download')}</a>
          {!v.verified && <><p>{t('custody.proofHint')}</p>
            <code className="block break-all rounded bg-ink/60 p-2 text-xs select-all">python3 /opt/lightningos-pqsb/vault.py inspect --archive pqsb-{v.funding_txid}.age --identity pqsb-identity.txt</code>
            <input className="input-field" aria-label={t('custody.proof')} placeholder={t('custody.proof')} value={proof} onChange={e => setProof(e.target.value.trim())} />
            <button className="btn-secondary" disabled={busy || proof.length !== 48} onClick={() => act(() => verifyCustodyBackup(source, proof))}>{t('custody.verify')}</button></>}
          {v.verified && !v.funded && <button className="btn-primary" disabled={busy} onClick={() => { dialog.current?.close(); void act(() => sendOnchain({
            address:v.address, sweep_all:true, amount_sat:0, sat_per_vbyte:v.sat_per_vbyte, outpoints:[source], label:'pqsb-v1:'+source
          })).finally(() => dialog.current?.showModal()) }}>{t('pqsb.confirm')}</button>}
          {v.funded && <p>{t(v.returned ? 'pqsb.returned' : v.return_pending ? 'pqsb.returnPending' : v.confirmations > 0 ? 'pqsb.funded' : 'pqsb.pending')}</p>}
          {v.confirmations > 0 && !v.returned && !v.return_pending && <>
            <input className="input-field" type="password" aria-label={t('pqsb.password')} placeholder={t('pqsb.password')} value={password} onChange={e => setPassword(e.target.value)} />
            <button className="btn-primary" disabled={busy || !password} onClick={() => act(() => returnCustodyVault(source, password))}>{t('pqsb.recover')}</button>
          </>}
        </>}
        <button className="btn-secondary" disabled={busy} onClick={() => act(refresh)}>{t('pqsb.refresh')}</button>
        {error && <p role="alert" className="text-ember">{error}</p>}
      </div>
    </dialog>
  </section>
}
