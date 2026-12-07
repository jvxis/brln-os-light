import { useCallback, useEffect, useState } from 'react'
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
  const { t } = useTranslation()
  const [vaults, setVaults] = useState<PqsbVault[] | null>(null)
  const [review, setReview] = useState<{ source: string; address: string; amount: number; fee: number } | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [returning, setReturning] = useState('')
  const [password, setPassword] = useState('')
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
    {vaults.length > 0 && <details><summary>{t('pqsb.vaults')} ({vaults.length})</summary>
      <button className="btn-secondary" disabled={busy} onClick={() => act()}>{t('pqsb.refresh')}</button>
      {vaults.map(v => <div key={v.source} className="space-y-1 border-b py-2">
        <p className="break-all">{v.address}</p>
        <p>{t(statusKey(v))} {v.amount_sat ? ' · ' + v.amount_sat + ' sats' : ''}</p>
        {v.txid && <p className="break-all text-xs">{v.txid}:{v.vout}</p>}
        {v.return_txid && <p className="break-all text-xs">{v.return_txid}</p>}
        {!!v.confirmations && !v.returned && <button className="btn-secondary" disabled={busy} onClick={() => { setReturning(v.source); setPassword('') }}>{t('pqsb.recover')}</button>}
        {returning === v.source && <form className="space-y-1" onSubmit={e => {
          e.preventDefault()
          act(async () => {
            await returnPqsbVault(v.source, password)
            setReturning('')
            refreshWallet()
          })
          setPassword('')
        }}>
          <p className="break-all">{t('pqsb.returnTo', { address: v.return_address, fee: v.return_fee_sat })}</p>
          <input className="input-field" aria-label={t('pqsb.password')} placeholder={t('pqsb.password')} type="password" required value={password} onChange={e => setPassword(e.target.value)} />
          <button className="btn-primary" disabled={busy}>{t('pqsb.recover')}</button>
        </form>}
      </div>)}
    </details>}
    {error && <p role="alert" className="text-ember">{error}</p>}
  </section>
}
