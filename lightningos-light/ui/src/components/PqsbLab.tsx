import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { getPqsbVaults, preparePqsbVault, returnPqsbVault, previewOnchainSend, sendOnchain, type PqsbVault } from '../api'

function statusKey(vault: PqsbVault) {
  if (vault.returned) return 'pqsb.returned'
  if (vault.return_seen) return 'pqsb.returnPending'
  if (vault.return_txid) return 'pqsb.signed'
  if (vault.confirmations) return 'pqsb.funded'
  return vault.txid ? 'pqsb.pending' : 'pqsb.prepared'
}

type Coin = { outpoint: string; locked?: boolean; confirmations: number; amount_sat: number }

export default function PqsbLab({ coin, refreshWallet }: { coin?: Coin; refreshWallet: () => void }) {
  const { t, i18n } = useTranslation()
  const [vaults, setVaults] = useState<PqsbVault[] | null>(null)
  const [review, setReview] = useState<{ source: string; address: string; amount: number; fee: number } | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [returning, setReturning] = useState('')
  const [password, setPassword] = useState('')
  const dialog = useRef<HTMLDialogElement>(null)
  const [history, setHistory] = useState(false)
  const [page, setPage] = useState(0)
  const [expanded, setExpanded] = useState('')
  const resetDetails = () => { setExpanded(''); setReturning(''); setPassword('') }
  const refresh = useCallback(async () => setVaults(await getPqsbVaults()), [])
  useEffect(() => {
    refresh().catch(e => { if (e?.status === 409) setError(e.message) })
  }, [refresh])
  useEffect(() => { setReview(null) }, [coin?.outpoint])
  if (!vaults) return error ? <p role="alert">{error}</p> : null
  async function act(fn?: () => Promise<void>) {
    setError('')
    setBusy(true)
    try { if (fn) await fn(); await refresh() }
    catch (e) { setError(e instanceof Error ? e.message : String(e)) }
    finally { setBusy(false) }
  }
  const activeCount = vaults.filter(v => !v.returned).length
  const visible = vaults.filter(v => Boolean(v.returned) === history)
  const pages = Math.max(1, Math.ceil(visible.length / 4))
  const current = Math.min(page, pages - 1)
  const sats = (value: number) => value.toLocaleString(i18n.language) + ' sats'
  const eligible = coin && !coin.locked && coin.confirmations > 0 && coin.amount_sat >= 5000
  const payload = (source: string, address: string) => ({
    address, outpoints: [source], amount_sat: 0, sweep_all: true, sat_per_vbyte: 2
  })
  return <section className="space-y-2 text-sm">
    {coin && <button className="btn-secondary" disabled={!eligible || busy} onClick={() => act(async () => {
      const v = await preparePqsbVault(coin.outpoint)
      if (v.txid) throw new Error(t('pqsb.funded'))
      const p = await previewOnchainSend(payload(v.source, v.address))
      if (!p.enough_funds || p.recipient_amount_sat <= v.return_fee_sat + 546) throw new Error(t('pqsb.insufficient'))
      setReview({ source: v.source, address: v.address, amount: p.recipient_amount_sat, fee: p.fee_sat })
    })}>{t('pqsb.move')}</button>}
    {review && eligible && review.source === coin.outpoint && <div className="rounded-lg border p-3 space-y-2">
      <p>{t('pqsb.deposit', { amount: review.amount, fee: review.fee })}</p>
      <p className="break-all">{review.address}</p>
      <button className="btn-primary" disabled={busy} onClick={() => act(async () => {
        await sendOnchain(payload(review.source, review.address))
        setReview(null)
        refreshWallet()
      })}>{t('pqsb.confirm')}</button>
      <button className="btn-secondary" disabled={busy} onClick={() => setReview(null)}>{t('common.cancel')}</button>
    </div>}
    {vaults.length > 0 && <div>
      <button type="button" className="btn-secondary inline-flex items-center gap-3" aria-haspopup="dialog" onClick={() => {
        setHistory(activeCount === 0); setPage(0); resetDetails(); dialog.current?.showModal(); void act()
      }}>
        <span>{t('pqsb.vaults')}</span>
        <span className="rounded-full bg-ink/60 px-2 text-xs">{t('pqsb.active')} · {activeCount}</span>
        <span aria-hidden="true">↗</span>
      </button>
      <dialog ref={dialog} aria-labelledby="pqsb-title" onClose={resetDetails}
        className="m-auto max-h-[85dvh] w-[min(36rem,94vw)] overflow-y-auto rounded-2xl border border-white/15 bg-slate p-0 text-fog shadow-panel backdrop:bg-black/70">
        <div className="space-y-4 p-4 sm:p-6">
          <header className="flex items-center justify-between gap-3">
            <h2 id="pqsb-title" className="text-xl font-semibold">{t('pqsb.vaults')}</h2>
            <button type="button" className="btn-secondary" onClick={() => dialog.current?.close()}>{t('common.close')}</button>
          </header>
          <div className="flex flex-wrap items-center gap-2">
            {[false, true].map(past => <button key={String(past)} type="button" aria-pressed={history === past}
              className={history === past ? 'btn-primary' : 'btn-secondary'} onClick={() => {
                setHistory(past); setPage(0); resetDetails()
              }}>{t(past ? 'pqsb.history' : 'pqsb.active')} · {past ? vaults.length - activeCount : activeCount}</button>)}
            <button className="btn-secondary ml-auto" disabled={busy} onClick={() => act()}>{t('pqsb.refresh')}</button>
          </div>
          {visible.length === 0 && <p className="py-4 text-sm text-fog/70">{t(history ? 'pqsb.emptyHistory' : 'pqsb.emptyActive')}</p>}
          {visible.slice(current * 4, current * 4 + 4).map(v => <article key={v.source} className="rounded-xl border border-white/10 bg-ink/40">
            <button type="button" aria-expanded={expanded === v.source} className="flex w-full items-center justify-between gap-3 p-3 text-left"
              onClick={() => { resetDetails(); setExpanded(expanded === v.source ? '' : v.source) }}>
              <span><strong className="block">{v.amount_sat ? sats(v.amount_sat) : t('pqsb.prepared')}</strong>
                <span className="font-mono text-xs text-fog/60">{v.address.slice(0, 10)}…{v.address.slice(-8)}</span></span>
              <span className="text-right text-xs">{v.amount_sat ? t(statusKey(v)) : ''} <span aria-hidden="true">{expanded === v.source ? '▴' : '▾'}</span></span>
            </button>
            {expanded === v.source && <div className="space-y-3 border-t border-white/10 p-3">
              <dl className="space-y-2 text-xs">{[
                [t('pqsb.address'), v.address], [t('onchainHub.outpoint'), v.txid && v.txid + ':' + v.vout],
                [t('pqsb.returnTx'), v.return_txid]
              ].filter(([, value]) => value).map(([label, value]) => <div key={label}>
                <dt className="text-fog/60">{label}</dt><dd className="select-all break-all font-mono">{value}</dd>
              </div>)}</dl>
              {!!v.confirmations && !v.returned && !v.return_seen && returning !== v.source &&
                <button className="btn-secondary" disabled={busy} onClick={() => setReturning(v.source)}>{t('pqsb.recover')}</button>}
              {!!v.confirmations && !v.returned && !v.return_seen && returning === v.source && <form className="space-y-2" onSubmit={e => {
                e.preventDefault()
                act(async () => { await returnPqsbVault(v.source, password); setReturning(''); refreshWallet() })
                setPassword('')
              }}>
                <p className="break-all">{t('pqsb.returnTo', { address: v.return_address, fee: v.return_fee_sat })}</p>
                <input className="input-field" aria-label={t('pqsb.password')} placeholder={t('pqsb.password')} type="password" required value={password} onChange={e => setPassword(e.target.value)} />
                <button className="btn-primary" disabled={busy}>{t('pqsb.recover')}</button>
              </form>}
            </div>}
          </article>)}
          {pages > 1 && <nav className="flex items-center justify-between gap-2" aria-label={t('pqsb.vaults')}>
            <button className="btn-secondary" disabled={current === 0} onClick={() => { resetDetails(); setPage(current - 1) }}>{t('pqsb.previous')}</button>
            <span className="text-xs tabular-nums">{current + 1} / {pages}</span>
            <button className="btn-secondary" disabled={current + 1 === pages} onClick={() => { resetDetails(); setPage(current + 1) }}>{t('pqsb.next')}</button>
          </nav>}
          {error && <p role="alert" className="text-ember">{error}</p>}
        </div>
      </dialog>
    </div>}
    {error && <p role="alert" className="text-ember">{error}</p>}
  </section>
}
