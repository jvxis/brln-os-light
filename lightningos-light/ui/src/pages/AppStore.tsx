import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { APIError, getAppAdminPassword, getAppOperations, getAppStorageTargets, getAppStorePreferences, getApps, getBarkWalletRevealAuthorization, getBRLNCommunitySignerAuthorization, getBitcoinLocalStatus, getBitcoinSource, getElectrsStatus, getPeerswapElementsSource, installApp, reauthAuth, resetAppAdmin, startApp, stopApp, testPeerswapElementsSource, uninstallApp, updateAppStorePreferences, type AppStoreInfo, type StorageTarget } from '../api'
import lndgIcon from '../assets/apps/lndg.ico'
import bitcoincoreIcon from '../assets/apps/bitcoincore.png'
import elementsIcon from '../assets/apps/elements.png'
import peerswapIcon from '../assets/apps/peerswap.png'
import robosatsIcon from '../assets/apps/robosats.svg'
import lnbitsIcon from '../assets/apps/lnbits.svg'
import fswapIcon from '../assets/apps/fswap.png'
import publicPoolIcon from '../assets/apps/public-pool.svg'
import electrsIcon from '../assets/apps/electrs.svg'
import mempoolIcon from '../assets/apps/mempool.svg'
import fedimintIcon from '../assets/apps/fedimint.svg'
import cpuLotteryIcon from '../assets/apps/cpu-lottery.svg'
import taprootAssetsIcon from '../assets/apps/taproot-assets.svg'
import barkWalletIcon from '../assets/apps/bark-wallet.svg'
import brlnCommunityIcon from '../assets/apps/brln-community.svg'
import hardwalletIcon from '../assets/apps/brln-hardwallet.svg'
import btcpayIcon from '../assets/apps/btcpay.svg'
import loopIcon from '../assets/apps/lightning-loop.svg'
import meshIcon from '../assets/apps/los-mesh.svg'
import loopOutBRLNIcon from '../assets/apps/loopout-brln.png'
import magmaSalesIcon from '../assets/apps/magma-sales.svg'
import opreturnIcon from '../assets/apps/opreturn.svg'
import CpuMinerStats from '../components/CpuMinerStats'
import SensitiveActionModal from '../components/SensitiveActionModal'

type AppInfo = AppStoreInfo

type BitcoinLocalStatus = {
  source?: 'app' | 'external' | 'none'
}

type BitcoinSourceStatus = {
  source?: 'local' | 'remote'
}

type BitcoinMode = 'remote' | 'local_app' | 'local_external' | 'local_none'
type InstallFilter = 'all' | 'installed' | 'not_installed' | 'hidden'

type ElectrsStatus = {
  installed: boolean
  running: boolean
  rpc_port: number
  index_height: number
  tip_height: number
  indexing: boolean
  message?: string
}

type AppAction = 'install' | 'start' | 'stop' | 'uninstall'
type InstallPayload = {
  electrum_source?: 'local' | 'club'
  data_dir?: string
  storage_mount?: string
  elements_mode?: 'local' | 'remote'
  elements_rpc_url?: string
  elements_rpc_user?: string
  elements_rpc_password?: string
  confirm_bitcoin_restart?: boolean
  confirm_legacy_migration?: boolean
  confirm_storage_rebind?: boolean
}

type PendingElevatedInstall = {
  app: AppInfo
  payload?: InstallPayload
}

type CatalogStorageDialog = {
  id: 'electrs' | 'mempool'
  action: 'install' | 'start'
}

const iconMap: Record<string, string> = {
  'los-mesh': meshIcon,
  opreturn: opreturnIcon,
  lndg: lndgIcon,
  bitcoincore: bitcoincoreIcon,
  elements: elementsIcon,
  peerswap: peerswapIcon,
  robosats: robosatsIcon,
  lnbits: lnbitsIcon,
  fswap: fswapIcon,
  publicpool: publicPoolIcon,
  cpuminer: cpuLotteryIcon,
  electrs: electrsIcon,
  mempool: mempoolIcon,
  'fedimint-guardian': fedimintIcon,
  'fedimint-gateway': fedimintIcon,
  tapd: taprootAssetsIcon,
  'bark-wallet': barkWalletIcon,
  'brln-community': brlnCommunityIcon,
  'brln-hardwallet': hardwalletIcon,
  btcpay: btcpayIcon,
  loop: loopIcon,
  'loopout-brln': loopOutBRLNIcon,
  'magma-sales': magmaSalesIcon
}

const internalRoutes: Record<string, string> = {
  'brln-hardwallet': 'hardwallet-open',
  'los-mesh': 'los-mesh',
  opreturn: 'opreturn',
  bitcoincore: 'bitcoin-local',
  elements: 'elements',
  fswap: 'pay-boleto',
  tapd: 'taproot-assets',
  loop: 'lightning-loop',
  'loopout-brln': 'loop-out-brln',
  'magma-sales': 'magma-sales',
  'stablecoin-treasury': 'stablecoin-treasury'
}

const statusStyles: Record<string, string> = {
  running: 'bg-emerald-500/15 text-emerald-200 border border-emerald-400/30',
  stopped: 'bg-amber-500/15 text-amber-200 border border-amber-400/30',
  unknown: 'bg-rose-500/15 text-rose-200 border border-rose-400/30',
  not_installed: 'bg-white/10 text-fog/60 border border-white/10'
}

const publicPoolUIPortFallback = 8081
const publicPoolStratumPort = 3333
const fedimintGuardianP2PPort = 8173
const fedimintGuardianAPIPort = 8174
const fedimintGatewayUIPort = 8176
const fedimintGatewayIrohPort = 8177
const APP_STORE_INSTALL_FILTER_KEY = 'app_store_install_filter'
const bitcoinCoreDefaultDataDir = '/data/bitcoin'
const elementsDefaultDataDir = '/data/elements'
const catalogDefaultDataDirs = { electrs: '/var/lib/lightningos/apps-data/electrs', mempool: '/var/lib/lightningos/apps-data/mempool' } as const
const peerswapDefaultRemoteUrl = 'http://elements.br-ln.com:8086'
const hiddenStoreAppIds = new Set(['depixbuy'])
const elevatedLndAccessNotice = 'elevated_lnd_access'
const limitedLndAccessNotice = 'limited_lnd_access'
const lndDataDirectoryReadNotice = 'lnd_data_directory_read'

const operationStatusStyle = 'bg-cyan-500/15 text-cyan-100 border border-cyan-400/30'

const validatedBarkWalletURL = (rawURL: string) => {
  try {
    const candidate = new URL(rawURL, window.location.href)
    const candidateHost = candidate.hostname.toLowerCase().replace(/^\[|\]$/g, '')
    const currentHost = window.location.hostname.toLowerCase().replace(/^\[|\]$/g, '')
    if (
      candidate.protocol !== 'https:' || candidateHost !== currentHost || candidate.port !== '4004' ||
      candidate.username !== '' || candidate.password !== ''
    ) {
      return ''
    }
    return candidate.href
  } catch {
    return ''
  }
}

const validatedBRLNCommunityURL = (rawURL: string, path = '/') => {
  try {
    const base = new URL(rawURL, window.location.href)
    const baseHost = base.hostname.toLowerCase().replace(/^\[|\]$/g, '')
    const currentHost = window.location.hostname.toLowerCase().replace(/^\[|\]$/g, '')
    if (
      base.protocol !== 'https:' || baseHost !== currentHost || base.port !== '4448' ||
      base.username !== '' || base.password !== ''
    ) {
      return ''
    }
    return new URL(path, base.origin).href
  } catch {
    return ''
  }
}

export default function AppStore() {
  const { t } = useTranslation()
  const [apps, setApps] = useState<AppInfo[]>([])
  const [loading, setLoading] = useState(true)
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState<Record<string, string>>({})
  const [copying, setCopying] = useState<Record<string, boolean>>({})
  const [hideBitcoinCore, setHideBitcoinCore] = useState(false)
  const [bitcoinMode, setBitcoinMode] = useState<BitcoinMode>('remote')
  const [electrsStatus, setElectrsStatus] = useState<ElectrsStatus | null>(null)
  const [bitcoinCoreInstallOpen, setBitcoinCoreInstallOpen] = useState(false)
  const [bitcoinStorageRebind, setBitcoinStorageRebind] = useState<{ payload: InstallPayload; path: string } | null>(null)
  const [bitcoinCoreUseStorageMount, setBitcoinCoreUseStorageMount] = useState(false)
  const [bitcoinCoreStorageTargets, setBitcoinCoreStorageTargets] = useState<StorageTarget[]>([])
  const [bitcoinCoreSelectedMount, setBitcoinCoreSelectedMount] = useState('')
  const [bitcoinCoreStorageLoading, setBitcoinCoreStorageLoading] = useState(false)
  const [bitcoinCoreStorageError, setBitcoinCoreStorageError] = useState('')
  const [elementsInstallOpen, setElementsInstallOpen] = useState(false)
  const [elementsUseStorageMount, setElementsUseStorageMount] = useState(false)
  const [elementsStorageTargets, setElementsStorageTargets] = useState<StorageTarget[]>([])
  const [elementsSelectedMount, setElementsSelectedMount] = useState('')
  const [elementsStorageLoading, setElementsStorageLoading] = useState(false)
  const [elementsStorageError, setElementsStorageError] = useState('')
  const [peerswapRemoteOpen, setPeerswapRemoteOpen] = useState(false)
  const [peerswapRemoteUrl, setPeerswapRemoteUrl] = useState(peerswapDefaultRemoteUrl)
  const [peerswapRemoteUser, setPeerswapRemoteUser] = useState('')
  const [peerswapRemotePassword, setPeerswapRemotePassword] = useState('')
  const [peerswapRemoteTesting, setPeerswapRemoteTesting] = useState(false)
  const [peerswapRemoteMessage, setPeerswapRemoteMessage] = useState('')
  const [peerswapRemoteTested, setPeerswapRemoteTested] = useState(false)
  const [barkWalletInstallOpen, setBarkWalletInstallOpen] = useState(false)
  const [pendingElectrsAction, setPendingElectrsAction] = useState<{ action: 'install' | 'start', payload?: InstallPayload } | null>(null)
  const [catalogStorageDialog, setCatalogStorageDialog] = useState<CatalogStorageDialog | null>(null)
  const [catalogUseStorageMount, setCatalogUseStorageMount] = useState(true)
  const [catalogStorageTargets, setCatalogStorageTargets] = useState<StorageTarget[]>([])
  const [catalogSelectedMount, setCatalogSelectedMount] = useState('')
  const [catalogStorageLoading, setCatalogStorageLoading] = useState(false)
  const [catalogStorageError, setCatalogStorageError] = useState('')
  const [pendingFedimintGatewayAction, setPendingFedimintGatewayAction] = useState<'install' | 'start' | null>(null)
  const [barkRevealReauthOpen, setBarkRevealReauthOpen] = useState(false)
  const [brlnCommunityInstallOpen, setBrlnCommunityInstallOpen] = useState(false)
  const [hardwalletSource, setHardwalletSource] = useState<'' | 'local' | 'club'>('')
  const [brlnSignerReauthOpen, setBrlnSignerReauthOpen] = useState(false)
  const [brlnSignerPassword, setBrlnSignerPassword] = useState('')
  const [brlnSignerBusy, setBrlnSignerBusy] = useState(false)
  const [brlnSignerError, setBrlnSignerError] = useState('')
  const [brlnSignerURL, setBrlnSignerURL] = useState('')
  const [barkRevealPassword, setBarkRevealPassword] = useState('')
  const [barkRevealBusy, setBarkRevealBusy] = useState(false)
  const [barkRevealError, setBarkRevealError] = useState('')
  const [barkRevealURL, setBarkRevealURL] = useState('')
  const [pendingElevatedInstall, setPendingElevatedInstall] = useState<PendingElevatedInstall | null>(null)
  const [elevatedInstallAcknowledged, setElevatedInstallAcknowledged] = useState(false)
  const [pendingUninstall, setPendingUninstall] = useState<AppInfo | null>(null)
  const [bitcoinLegacyMigrationOpen, setBitcoinLegacyMigrationOpen] = useState(false)
  const [hiddenAppIds, setHiddenAppIds] = useState<string[]>([])
  const [appPreferencesReady, setAppPreferencesReady] = useState(false)
  const [appPreferenceBusy, setAppPreferenceBusy] = useState('')
  const [installFilter, setInstallFilter] = useState<InstallFilter>(() => {
    if (typeof window === 'undefined') return 'all'
    const stored = window.localStorage.getItem(APP_STORE_INSTALL_FILTER_KEY)
    if (stored === 'all' || stored === 'installed' || stored === 'not_installed' || stored === 'hidden') {
      return stored
    }
    return 'all'
  })

  const resolveStatusLabel = (value: string) => {
    switch (value) {
      case 'running':
        return t('common.running')
      case 'stopped':
        return t('common.stopped')
      case 'not_installed':
        return t('common.notInstalled')
      case 'unknown':
        return t('common.unknown')
      default:
        return value ? value.replace('_', ' ') : t('common.unknown')
    }
  }

  const resolveOperationLabel = (action: string) => {
    switch (action) {
      case 'install':
        return t('appStore.operation.installing')
      case 'start':
        return t('appStore.operation.starting')
      case 'stop':
        return t('appStore.operation.stopping')
      case 'uninstall':
        return t('appStore.operation.uninstalling')
      default:
        return t('appStore.operation.working')
    }
  }

  const formatOperationElapsed = (startedAt: string) => {
    const started = Date.parse(startedAt)
    if (!Number.isFinite(started)) return t('appStore.operation.elapsedUnknown')
    const seconds = Math.max(0, Math.floor((Date.now() - started) / 1000))
    if (seconds < 60) return t('appStore.operation.elapsedSeconds', { count: seconds })
    return t('appStore.operation.elapsedMinutes', { count: Math.floor(seconds / 60) })
  }

  const resolveOperationStageLabel = (app: AppInfo, stage?: string) => {
    if (app.id !== 'electrs' || !stage) return ''
    switch (stage) {
      case 'validating':
        return t('appStore.operation.electrs.validating')
      case 'configuring_bitcoin':
        return t('appStore.operation.electrs.configuringBitcoin')
      case 'preparing_image':
        return t('appStore.operation.electrs.preparingImage')
      case 'configuring_runtime':
        return t('appStore.operation.electrs.configuringRuntime')
      case 'starting_service':
        return t('appStore.operation.electrs.startingService')
      default:
        return ''
    }
  }

  const resolveUnavailableMessage = (app: AppInfo) => {
    switch (app.unavailable_reason) {
      case 'requires_local_bitcoin_source':
        return t('appStore.unavailable.requiresLocalBitcoinSource')
      case 'requires_bitcoin_store':
        return t('appStore.unavailable.requiresBitcoinStore')
      case 'requires_bitcoin_rpc':
        return t('appStore.unavailable.requiresBitcoinRpc')
      case 'requires_unpruned_bitcoin':
        return t('appStore.unavailable.requiresUnprunedBitcoin')
      case 'requires_txindex':
        return t('appStore.unavailable.requiresTxIndex')
      case 'requires_htlc_interceptor':
        return t('appStore.unavailable.requiresHtlcInterceptor')
      default:
        return app.unavailable_message || ''
    }
  }

  const appRequestErrorMessage = (err: unknown, fallbackKey: string) => {
    if (err instanceof APIError && err.code === 'app_node_busy') {
      return t('appStore.nodeBusy')
    }
    if (err instanceof APIError && err.code === 'app_catalog_mismatch') {
      return t('appStore.catalogMismatch')
    }
    if (err instanceof APIError && err.code === 'lnbits_credential_enrollment_missing') {
      return t('appStore.lnbitsCredentialNotEnrolled')
    }
    if (err instanceof APIError && err.code === 'lnbits_credential_lnd_unavailable') {
      return t('appStore.lnbitsCredentialLndUnavailable')
    }
    if (err instanceof APIError && err.code === 'bitcoin_storage_target_mismatch') {
      return t('appStore.bitcoinStorageRebindBody')
    }
    if (err instanceof APIError && err.code === 'bitcoin_storage_rebind_blocked') {
      return t('appStore.bitcoinStorageRebindBlocked')
    }
    return err instanceof Error ? err.message : t(fallbackKey)
  }

  const loadApps = () => {
    setLoading(true)
    getApps().then((data: AppInfo[]) => {
      setApps(data || [])
      window.dispatchEvent(new CustomEvent('apps:changed'))
      setLoading(false)
    }).catch((err: unknown) => {
      setMessage(appRequestErrorMessage(err, 'appStore.loadFailed'))
      setLoading(false)
    })
  }

  useEffect(() => {
    loadApps()
    getAppStorePreferences()
      .then((preferences) => setHiddenAppIds(Array.isArray(preferences?.hidden) ? preferences.hidden : []))
      .catch(() => setMessage(t('appStore.preferencesLoadFailed')))
      .finally(() => setAppPreferencesReady(true))
    Promise.all([
      getBitcoinLocalStatus().catch(() => ({ source: 'none' } as BitcoinLocalStatus)),
      getBitcoinSource().catch(() => ({ source: 'remote' } as BitcoinSourceStatus))
    ])
      .then(([localStatus, sourceStatus]) => {
        setHideBitcoinCore(sourceStatus?.source === 'local' && localStatus?.source === 'external')
        if (sourceStatus?.source !== 'local') {
          setBitcoinMode('remote')
          return
        }
        if (localStatus?.source === 'app') {
          setBitcoinMode('local_app')
          return
        }
        if (localStatus?.source === 'external') {
          setBitcoinMode('local_external')
          return
        }
        setBitcoinMode('local_none')
      })
      .catch(() => {
        setHideBitcoinCore(false)
        setBitcoinMode('remote')
      })
  }, [])

  const setAppHidden = async (id: string, hidden: boolean) => {
    if (!appPreferencesReady || appPreferenceBusy) return
    const next = hidden
      ? [...new Set([...hiddenAppIds, id])]
      : hiddenAppIds.filter((candidate) => candidate !== id)
    setMessage('')
    setAppPreferenceBusy(id)
    try {
      const saved = await updateAppStorePreferences({ version: 1, hidden: next })
      setHiddenAppIds(Array.isArray(saved?.hidden) ? saved.hidden : next)
      if (hidden && installFilter === 'hidden') setInstallFilter('all')
    } catch (err) {
      setMessage(err instanceof Error ? err.message : t('appStore.preferencesSaveFailed'))
    } finally {
      setAppPreferenceBusy('')
    }
  }

  const hasTrackedAppOperation = apps.some((app) => Boolean(app.operation))
  const hasLocalAppOperation = Object.values(busy).some((action) => action !== 'reset-admin')
  useEffect(() => {
    if (!hasTrackedAppOperation && !hasLocalAppOperation) return
    const timer = window.setInterval(() => {
      getAppOperations().then((operations) => {
        const operationCount = Object.keys(operations || {}).length
        setApps((current) => current.map((app) => ({ ...app, operation: operations?.[app.id] })))
        if (hasTrackedAppOperation && operationCount === 0) {
          getApps().then((data: AppInfo[]) => {
            setApps(data || [])
            // An operation may finish after its original request (or in another
            // session). Refresh native navigation when the final catalog arrives.
            window.dispatchEvent(new CustomEvent('apps:changed'))
          }).catch(() => undefined)
        }
      }).catch(() => undefined)
    }, 2000)
    return () => window.clearInterval(timer)
  }, [hasTrackedAppOperation, hasLocalAppOperation])

  useEffect(() => {
    if (typeof window === 'undefined') return
    window.localStorage.setItem(APP_STORE_INSTALL_FILTER_KEY, installFilter)
  }, [installFilter])

  const loadBitcoinCoreStorageTargets = () => {
    setBitcoinCoreStorageLoading(true)
    setBitcoinCoreStorageError('')
    getAppStorageTargets('bitcoincore')
      .then((data: { targets?: StorageTarget[] }) => {
        const targets = data?.targets || []
        setBitcoinCoreStorageTargets(targets)
        setBitcoinCoreSelectedMount((current) => {
          if (current && targets.some((target) => target.eligible && target.mount === current)) return current
          return targets.find((target) => target.eligible)?.mount || ''
        })
      })
      .catch((err: unknown) => {
        setBitcoinCoreStorageError(err instanceof Error ? err.message : t('appStore.storageLoadFailed'))
        setBitcoinCoreStorageTargets([])
        setBitcoinCoreSelectedMount('')
      })
      .finally(() => setBitcoinCoreStorageLoading(false))
  }

  const loadElementsStorageTargets = () => {
    setElementsStorageLoading(true)
    setElementsStorageError('')
    getAppStorageTargets('elements')
      .then((data: { targets?: StorageTarget[] }) => {
        const targets = data?.targets || []
        setElementsStorageTargets(targets)
        setElementsSelectedMount((current) => {
          if (current && targets.some((target) => target.eligible && target.mount === current)) return current
          return targets.find((target) => target.eligible)?.mount || ''
        })
      })
      .catch((err: unknown) => {
        setElementsStorageError(err instanceof Error ? err.message : t('appStore.storageLoadFailed'))
        setElementsStorageTargets([])
        setElementsSelectedMount('')
      })
      .finally(() => setElementsStorageLoading(false))
  }

  const loadCatalogStorageTargets = (app: 'electrs' | 'mempool') => {
    setCatalogStorageLoading(true)
    setCatalogStorageError('')
    getAppStorageTargets(app)
      .then((data: { targets?: StorageTarget[] }) => {
        const targets = data?.targets || []
        setCatalogStorageTargets(targets)
        setCatalogSelectedMount(targets.find((target) => target.eligible)?.mount || '')
      })
      .catch((err: unknown) => {
        setCatalogStorageError(err instanceof Error ? err.message : t('appStore.storageLoadFailed'))
        setCatalogStorageTargets([])
        setCatalogSelectedMount('')
      })
      .finally(() => setCatalogStorageLoading(false))
  }

  useEffect(() => {
    if (bitcoinCoreInstallOpen && bitcoinCoreUseStorageMount) {
      loadBitcoinCoreStorageTargets()
    }
  }, [bitcoinCoreInstallOpen, bitcoinCoreUseStorageMount])

  useEffect(() => {
    if (elementsInstallOpen && elementsUseStorageMount) {
      loadElementsStorageTargets()
    }
  }, [elementsInstallOpen, elementsUseStorageMount])

  const openPeerswapRemoteInstall = () => {
    setPeerswapRemoteUrl(peerswapDefaultRemoteUrl)
    setPeerswapRemoteUser('')
    setPeerswapRemotePassword('')
    setPeerswapRemoteMessage('')
    setPeerswapRemoteTested(false)
    setPeerswapRemoteOpen(true)
  }

  const peerswapRemotePayload = () => ({
    mode: 'remote' as const,
    url: peerswapRemoteUrl.trim(),
    user: peerswapRemoteUser.trim(),
    password: peerswapRemotePassword
  })

  const handlePeerswapRemoteTest = async () => {
    const controller = new AbortController()
    const timeout = window.setTimeout(() => controller.abort(), 12_000)
    setPeerswapRemoteTesting(true)
    setPeerswapRemoteMessage('')
    setPeerswapRemoteTested(false)
    try {
      const res = await testPeerswapElementsSource(peerswapRemotePayload(), controller.signal)
      const chain = res?.chain ? ` (${res.chain})` : ''
      setPeerswapRemoteMessage(`${t('appStore.peerswapRemoteTestOk')}${chain}`)
      setPeerswapRemoteTested(true)
    } catch (err) {
      setPeerswapRemoteMessage(controller.signal.aborted
        ? t('appStore.peerswapRemoteTestTimeout')
        : err instanceof Error ? err.message : t('appStore.peerswapRemoteTestFailed'))
    } finally {
      window.clearTimeout(timeout)
      setPeerswapRemoteTesting(false)
    }
  }

  const electrsApp = apps.find((app) => app.id === 'electrs')
  const electrsRunning = Boolean(electrsApp?.installed && electrsApp?.status === 'running')
  useEffect(() => {
    if (!electrsRunning) {
      setElectrsStatus(null)
      return
    }
    let cancelled = false
    const tick = () => {
      getElectrsStatus()
        .then((data: ElectrsStatus) => {
          if (!cancelled) setElectrsStatus(data)
        })
        .catch(() => {
          if (!cancelled) setElectrsStatus(null)
        })
    }
    tick()
    const handle = window.setInterval(tick, 10_000)
    return () => {
      cancelled = true
      window.clearInterval(handle)
    }
  }, [electrsRunning])

  const handleAction = async (
    id: string,
    action: AppAction,
    payload?: InstallPayload,
    options?: { skipSecurityConfirmation?: boolean, storageSelected?: boolean, uninstallConfirmed?: boolean }
  ) => {
    if (id === 'bitcoincore' && action === 'stop') {
      const blocked = apps.find((candidate) => candidate.id === id)?.bitcoin_migration_blocker
      if (!window.confirm(t(blocked ? 'appStore.bitcoinStopWithoutUpdateConfirm' : 'appStore.bitcoinStopConfirm'))) return
    }
    if (action === 'uninstall' && !options?.uninstallConfirmed) {
      const app = apps.find((candidate) => candidate.id === id)
      if (app) setPendingUninstall(app)
      return
    }
    if (id === 'brln-hardwallet' && action === 'install' && !payload) {
      payload = { electrum_source: hardwalletSource || apps.find(a => a.id === id)?.electrum_source || 'local' }
    }
    if (id === 'bark-wallet' && action === 'install' && !payload) {
      setBarkWalletInstallOpen(true)
      return
    }
    if (id === 'brln-community' && action === 'install' && !payload) {
      setBrlnCommunityInstallOpen(true)
      return
    }
    if (id === 'bitcoincore' && action === 'install' && !payload) {
      setBitcoinCoreUseStorageMount(false)
      setBitcoinCoreSelectedMount('')
      setBitcoinCoreStorageError('')
      setBitcoinCoreInstallOpen(true)
      return
    }
    if (id === 'elements' && action === 'install' && !payload) {
      setElementsUseStorageMount(false)
      setElementsSelectedMount('')
      setElementsStorageError('')
      setElementsInstallOpen(true)
      return
    }
    if ((id === 'electrs' || id === 'mempool') && (action === 'install' || action === 'start') && !options?.storageSelected) {
      setCatalogStorageDialog({ id, action })
      setCatalogUseStorageMount(true)
      setCatalogSelectedMount('')
      setCatalogStorageTargets([])
      loadCatalogStorageTargets(id)
      return
    }
    if (id === 'peerswap' && action === 'install' && !payload) {
      const elementsApp = apps.find((app) => app.id === 'elements')
      if (elementsApp?.installed && elementsApp.status === 'running') {
        await handleAction(id, action, { elements_mode: 'local' })
        return
      }
      try {
        const source = await getPeerswapElementsSource()
        if (source?.configured && source?.mode === 'remote') {
          await handleAction(id, action, {})
          return
        }
      } catch {
        // Fall back to collecting remote credentials below.
      }
      openPeerswapRemoteInstall()
      return
    }
    if (
      id === 'electrs' && (action === 'install' || action === 'start') &&
      bitcoinMode === 'local_app' && !payload?.confirm_bitcoin_restart
    ) {
      setPendingElectrsAction({ action, payload })
      return
    }
    if (
      id === 'fedimint-gateway' && (action === 'install' || action === 'start') &&
      bitcoinMode === 'local_app' && !payload?.confirm_bitcoin_restart
    ) {
      setPendingFedimintGatewayAction(action)
      return
    }
    if (action === 'install' && !options?.skipSecurityConfirmation) {
      const app = apps.find((candidate) => candidate.id === id)
      if (app?.security_notices?.some((notice) => notice === elevatedLndAccessNotice || notice === limitedLndAccessNotice)) {
        setPendingElevatedInstall({ app, payload })
        setElevatedInstallAcknowledged(false)
        return
      }
    }
    setMessage('')
    setBusy((prev) => ({ ...prev, [id]: action }))
    try {
      if (action === 'install') await installApp(id, payload)
      if (action === 'start') await startApp(id, payload)
      if (action === 'stop') await stopApp(id)
      if (action === 'uninstall') await uninstallApp(id)
      if ((action === 'install' || action === 'start') && hiddenAppIds.includes(id)) {
        await setAppHidden(id, false)
      }
      if (action === 'uninstall' && installFilter === 'installed') setInstallFilter('all')
      window.dispatchEvent(new CustomEvent('apps:changed', { detail: { id, action } }))
      loadApps()
    } catch (err) {
      const path = payload?.storage_mount ? selectedBitcoinCoreStorageTarget?.suggested_path : payload?.data_dir
      if (id === 'bitcoincore' && action === 'install' && payload && path && !payload.confirm_storage_rebind &&
          err instanceof APIError && err.code === 'bitcoin_storage_target_mismatch') {
        setBitcoinStorageRebind({ payload, path })
      } else {
        setMessage(appRequestErrorMessage(err, 'appStore.actionFailed'))
      }
    } finally {
      setBusy((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
    }
  }

  const handleBitcoinCoreInstallConfirm = async () => {
    const payload = bitcoinCoreUseStorageMount ? { storage_mount: bitcoinCoreSelectedMount } : { data_dir: bitcoinCoreDefaultDataDir }
    setBitcoinCoreInstallOpen(false)
    await handleAction('bitcoincore', 'install', payload)
  }

  const handleBitcoinLegacyMigrationConfirm = async () => {
    setBitcoinLegacyMigrationOpen(false)
    await handleAction('bitcoincore', 'start', { confirm_legacy_migration: true })
  }

  const handleUninstallConfirm = async () => {
    const app = pendingUninstall
    setPendingUninstall(null)
    if (app) await handleAction(app.id, 'uninstall', undefined, { uninstallConfirmed: true })
  }

  const handleElectrsBitcoinRestartConfirm = async () => {
    const pending = pendingElectrsAction
    setPendingElectrsAction(null)
    if (pending) {
      await handleAction('electrs', pending.action, { ...pending.payload, confirm_bitcoin_restart: true }, { storageSelected: true })
    }
  }

  const handleCatalogStorageConfirm = async () => {
    const dialog = catalogStorageDialog
    if (!dialog) return
    const payload = catalogUseStorageMount ? { storage_mount: catalogSelectedMount } : {}
    setCatalogStorageDialog(null)
    await handleAction(dialog.id, dialog.action, payload, { storageSelected: true })
  }

  const handleFedimintGatewayBitcoinRestartConfirm = async () => {
    const action = pendingFedimintGatewayAction
    setPendingFedimintGatewayAction(null)
    if (action) {
      await handleAction('fedimint-gateway', action, { confirm_bitcoin_restart: true })
    }
  }

  const handleElementsInstallConfirm = async () => {
    const payload = elementsUseStorageMount ? { storage_mount: elementsSelectedMount } : { data_dir: elementsDefaultDataDir }
    setElementsInstallOpen(false)
    await handleAction('elements', 'install', payload)
  }

  const handlePeerswapRemoteInstallConfirm = async () => {
    const payload = peerswapRemotePayload()
    setPeerswapRemoteOpen(false)
    await handleAction('peerswap', 'install', {
      elements_mode: 'remote',
      elements_rpc_url: payload.url,
      elements_rpc_user: payload.user,
      elements_rpc_password: payload.password
    })
  }

  const handleBarkWalletInstallConfirm = async () => {
    setBarkWalletInstallOpen(false)
    await handleAction('bark-wallet', 'install', {})
  }

  const openBarkWalletWindow = () => {
    const popup = window.open('about:blank', '_blank')
    if (popup) popup.opener = null
    return popup
  }

  const navigateBarkWalletWindow = (popup: Window | null, url: string) => {
    if (popup) {
      popup.location.replace(url)
      return
    }
    window.location.assign(url)
  }

  const closeBarkRevealReauth = () => {
    if (barkRevealBusy) return
    setBarkRevealReauthOpen(false)
    setBarkRevealPassword('')
    setBarkRevealError('')
    setBarkRevealURL('')
  }

  const handleBarkWalletOpen = (url: string) => {
    const safeURL = validatedBarkWalletURL(url)
    if (!safeURL) {
      setMessage(t('appStore.barkWalletOpenFailed'))
      return
    }
    setMessage('')
    navigateBarkWalletWindow(openBarkWalletWindow(), safeURL)
  }

  const handleBarkWalletBackupOpen = async (url: string) => {
    const safeURL = validatedBarkWalletURL(url)
    if (!safeURL) {
      setMessage(t('appStore.barkWalletOpenFailed'))
      return
    }
    const popup = openBarkWalletWindow()
    setMessage('')
    try {
      await getBarkWalletRevealAuthorization()
      navigateBarkWalletWindow(popup, safeURL)
    } catch (err) {
      popup?.close()
      if (err instanceof APIError && err.code === 'bark_seed_reauth_required') {
        setBarkRevealURL(safeURL)
        setBarkRevealPassword('')
        setBarkRevealError('')
        setBarkRevealReauthOpen(true)
        return
      }
      setMessage(err instanceof Error ? err.message : t('appStore.barkWalletOpenFailed'))
    }
  }

  const handleBarkRevealReauth = async () => {
    if (!barkRevealPassword.trim()) {
      setBarkRevealError(t('appStore.barkWalletReauthPasswordRequired'))
      return
    }
    const popup = openBarkWalletWindow()
    setBarkRevealBusy(true)
    setBarkRevealError('')
    try {
      await reauthAuth({ password: barkRevealPassword, scope: 'bark_seed_reveal' })
      await getBarkWalletRevealAuthorization()
      const url = barkRevealURL
      setBarkRevealReauthOpen(false)
      setBarkRevealPassword('')
      setBarkRevealURL('')
      navigateBarkWalletWindow(popup, url)
    } catch (err) {
      popup?.close()
      setBarkRevealError(err instanceof Error ? err.message : t('appStore.barkWalletOpenFailed'))
    } finally {
      setBarkRevealBusy(false)
    }
  }

  const handleBRLNCommunityInstallConfirm = async () => {
    setBrlnCommunityInstallOpen(false)
    await handleAction('brln-community', 'install', {})
  }

  const closeBRLNSignerReauth = () => {
    if (brlnSignerBusy) return
    setBrlnSignerReauthOpen(false)
    setBrlnSignerPassword('')
    setBrlnSignerError('')
    setBrlnSignerURL('')
  }

  // The signer page is open to read; creating or importing the key, pairing a
  // device and exporting a backup need this authorization, which lasts 3 minutes.
  const handleBRLNSignerOpen = async (url: string) => {
    const safeURL = validatedBRLNCommunityURL(url, '/signer/')
    if (!safeURL) {
      setMessage(t('appStore.brlnCommunityOpenFailed'))
      return
    }
    const popup = openBarkWalletWindow()
    setMessage('')
    try {
      await getBRLNCommunitySignerAuthorization()
      navigateBarkWalletWindow(popup, safeURL)
    } catch (err) {
      popup?.close()
      if (err instanceof APIError && err.code === 'brln_community_signer_reauth_required') {
        setBrlnSignerURL(safeURL)
        setBrlnSignerPassword('')
        setBrlnSignerError('')
        setBrlnSignerReauthOpen(true)
        return
      }
      setMessage(err instanceof Error ? err.message : t('appStore.brlnCommunityOpenFailed'))
    }
  }

  const handleBRLNSignerReauth = async () => {
    if (!brlnSignerPassword.trim()) {
      setBrlnSignerError(t('appStore.barkWalletReauthPasswordRequired'))
      return
    }
    const popup = openBarkWalletWindow()
    setBrlnSignerBusy(true)
    setBrlnSignerError('')
    try {
      await reauthAuth({ password: brlnSignerPassword, scope: 'brln_community_signer' })
      await getBRLNCommunitySignerAuthorization()
      const url = brlnSignerURL
      setBrlnSignerReauthOpen(false)
      setBrlnSignerPassword('')
      setBrlnSignerURL('')
      navigateBarkWalletWindow(popup, url)
    } catch (err) {
      popup?.close()
      setBrlnSignerError(err instanceof Error ? err.message : t('appStore.brlnCommunityOpenFailed'))
    } finally {
      setBrlnSignerBusy(false)
    }
  }

  const closeElevatedInstall = () => {
    setPendingElevatedInstall(null)
    setElevatedInstallAcknowledged(false)
  }

  const handleElevatedInstallConfirm = async () => {
    if (!pendingElevatedInstall || !elevatedInstallAcknowledged) return
    const { app, payload } = pendingElevatedInstall
    closeElevatedInstall()
    await handleAction(app.id, 'install', payload, { skipSecurityConfirmation: true })
  }

  const handleResetAdmin = async (id: string) => {
    setMessage('')
    setBusy((prev) => ({ ...prev, [id]: 'reset-admin' }))
    try {
      await resetAppAdmin(id)
      setMessage(id === 'bark-wallet' ? t('appStore.adminPasswordResetMessage') : t('appStore.resetStoredPasswordMessage'))
      loadApps()
    } catch (err) {
      setMessage(err instanceof Error ? err.message : t('appStore.resetFailed'))
    } finally {
      setBusy((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
    }
  }

  const handleCopyAdminPassword = async (id: string) => {
    setMessage('')
    setCopying((prev) => ({ ...prev, [id]: true }))
    try {
      const res = await getAppAdminPassword(id)
      const password = res?.password || ''
      if (!password) {
        setMessage(t('appStore.adminPasswordUnavailable'))
        return
      }
      await navigator.clipboard.writeText(password)
      setMessage(t('appStore.adminPasswordCopied'))
    } catch (err) {
      setMessage(err instanceof Error ? err.message : t('common.copyFailed'))
    } finally {
      setCopying((prev) => {
        const next = { ...prev }
        delete next[id]
        return next
      })
    }
  }

  const host = window.location.hostname
  const storeApps = apps.filter((app) => !hiddenStoreAppIds.has(app.id))
  const baseVisibleApps = hideBitcoinCore
    ? storeApps.filter((app) => app.id !== 'bitcoincore')
    : storeApps
  const visibleApps = baseVisibleApps.filter((app) => {
    const preferenceHidden = hiddenAppIds.includes(app.id)
    if (installFilter === 'hidden') return preferenceHidden
    if (preferenceHidden && !app.operation && app.status !== 'running') return false
    if (app.operation) return true
    if (installFilter === 'installed') return app.installed
    if (installFilter === 'not_installed') return !app.installed
    return true
  })
  const eligibleBitcoinCoreStorageTargets = bitcoinCoreStorageTargets.filter((target) => target.eligible)
  const selectedBitcoinCoreStorageTarget = eligibleBitcoinCoreStorageTargets.find((target) => target.mount === bitcoinCoreSelectedMount)
  const eligibleElementsStorageTargets = elementsStorageTargets.filter((target) => target.eligible)
  const selectedElementsStorageTarget = eligibleElementsStorageTargets.find((target) => target.mount === elementsSelectedMount)
  const eligibleCatalogStorageTargets = catalogStorageTargets.filter((target) => target.eligible)
  const selectedCatalogStorageTarget = eligibleCatalogStorageTargets.find((target) => target.mount === catalogSelectedMount)
  const formatStorageGB = (value?: number) => {
    if (typeof value !== 'number' || !Number.isFinite(value) || value <= 0) return '-'
    return value >= 100 ? value.toFixed(0) : value.toFixed(1)
  }
  const storageTargetLabel = (target: StorageTarget) => t('appStore.storageTargetOption', {
    mount: target.mount,
    free: formatStorageGB(target.free_gb),
    fstype: target.fstype || target.source || 'fs'
  })

  return (
    <section className="space-y-6">
      <div className="section-card">
        <div className="flex flex-col gap-4 lg:flex-row lg:items-center lg:justify-between">
          <div>
            <h2 className="text-2xl font-semibold">{t('appStore.title')}</h2>
            <p className="text-fog/60">{t('appStore.subtitle')}</p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <button
              className={installFilter === 'all' ? 'btn-primary text-xs px-3 py-2' : 'btn-secondary text-xs px-3 py-2'}
              onClick={() => setInstallFilter('all')}
              aria-pressed={installFilter === 'all'}
              type="button"
            >
              {t('appStore.filters.all')}
            </button>
            <button
              className={installFilter === 'installed' ? 'btn-primary text-xs px-3 py-2' : 'btn-secondary text-xs px-3 py-2'}
              onClick={() => setInstallFilter('installed')}
              aria-pressed={installFilter === 'installed'}
              type="button"
            >
              {t('appStore.filters.installed')}
            </button>
            <button
              className={installFilter === 'not_installed' ? 'btn-primary text-xs px-3 py-2' : 'btn-secondary text-xs px-3 py-2'}
              onClick={() => setInstallFilter('not_installed')}
              aria-pressed={installFilter === 'not_installed'}
              type="button"
            >
              {t('appStore.filters.notInstalled')}
            </button>
            <button
              className={installFilter === 'hidden' ? 'btn-primary text-xs px-3 py-2' : 'btn-secondary text-xs px-3 py-2'}
              onClick={() => setInstallFilter('hidden')}
              aria-pressed={installFilter === 'hidden'}
              type="button"
            >
              {t('appStore.filters.hidden', { count: hiddenAppIds.length })}
            </button>
          </div>
        </div>
        {message && <p className="text-sm text-brass mt-4">{message}</p>}
      </div>

      <div className="grid gap-6 lg:grid-cols-2">
        {visibleApps.map((app) => {
          const busyAction = busy[app.id]
          const operationAction = app.operation?.action || busyAction
          const operationStageLabel = resolveOperationStageLabel(app, app.operation?.stage)
          const isBusy = Boolean(operationAction)
          const isHidden = hiddenAppIds.includes(app.id)
          const canHide = appPreferencesReady && !isBusy && !app.operation && (app.status === 'stopped' || !app.installed)
          const isResetting = operationAction === 'reset-admin'
          const supportsAdminReset = app.id === 'lndg' || app.id === 'bark-wallet'
          const canResetAdmin = supportsAdminReset && app.status === 'running'
          const resetTitle = canResetAdmin ? t('appStore.resetStoredPassword') : t('appStore.startAppToReset')
          const statusStyle = operationAction && !isResetting ? operationStatusStyle : (statusStyles[app.status] || statusStyles.unknown)
          const internalRoute = internalRoutes[app.id]
          const internalRouteLabel = app.id === 'bitcoincore'
            ? t('nav.bitcoinLocal')
            : app.id === 'elements'
              ? t('nav.elements')
              : app.id === 'fswap'
                ? t('nav.payBoleto')
              : app.id === 'tapd'
                ? t('nav.taprootAssets')
              : app.id === 'loop'
                ? t('nav.lightningLoop')
              : app.id === 'loopout-brln'
                ? t('nav.loopOutBrln')
              : app.id === 'magma-sales'
                ? t('nav.magmaSales')
                : app.id === 'stablecoin-treasury'
                  ? t('nav.stablecoinTreasury')
                  : t('appStore.internal')
          const openUrl = app.external_url || (app.port && app.id !== 'brln-hardwallet' ? `${app.scheme || 'http'}://${host}:${app.port}` : '')
          const publicPoolUrl = openUrl || `http://${host}:${publicPoolUIPortFallback}`
          const publicPoolStratumEndpoint = `${host}:${publicPoolStratumPort}`
          const fedimintGatewayApiUrl = `http://${host}:${fedimintGatewayUIPort}/v1`
          const appName = app.id === 'stablecoin-treasury' ? t('nav.stablecoinTreasury') : app.name
          const appDescription = app.id === 'stablecoin-treasury'
            ? t('appStore.stablecoinTreasuryDescription')
            : app.id === 'brln-hardwallet' ? t('appStore.hardwallet.description') : app.description
          const icon = iconMap[app.id]
          const unavailable = app.available === false
          const unavailableMessage = unavailable ? resolveUnavailableMessage(app) : ''
          const canCopyAdminPassword = app.id === 'lndg' || app.id === 'fedimint-gateway' || app.id === 'bark-wallet' || app.id === 'brln-community'
          const accessPasswordSavedAtKey = app.id === 'bark-wallet'
            ? 'appStore.barkWalletAccessPasswordSavedAt'
            : app.id === 'brln-community' ? 'appStore.brlnCommunitySignerPasswordSavedAt' : 'appStore.adminPasswordSavedAt'
          const copyPasswordKey = app.id === 'bark-wallet'
            ? 'appStore.copyBarkWalletAccessPassword'
            : app.id === 'brln-community' ? 'appStore.copyBrlnCommunitySignerPassword' : 'appStore.copyAdminPassword'
          const hasElevatedLndAccess = app.security_notices?.includes(elevatedLndAccessNotice) ?? false
          const hasLimitedLndAccess = app.security_notices?.includes(limitedLndAccessNotice) ?? false
          const hasDirectLndAccess = hasElevatedLndAccess || hasLimitedLndAccess
          const readsLndDataDirectory = app.security_notices?.includes(lndDataDirectoryReadNotice) ?? false
          return (
            <div key={app.id} className="section-card space-y-4">
              <div className="flex items-start justify-between gap-4">
                <div className="flex min-w-0 items-start gap-4">
                  <div className="h-12 w-12 rounded-2xl bg-transparent flex items-center justify-center overflow-hidden shrink-0">
                    {app.id === 'stablecoin-treasury' ? (
                      <span aria-hidden="true" className="flex h-12 w-12 items-center justify-center rounded-2xl border border-brass/25 bg-brass/10 text-2xl font-semibold text-brass">$</span>
                    ) : icon ? (
                      <img
                        src={icon}
                        alt={`${appName} icon`}
                        className={`h-12 w-12 rounded-2xl ${app.id === 'bark-wallet' ? 'bg-white p-2 object-contain' : app.id === 'electrs' || app.id === 'btcpay' || app.id === 'brln-community' ? 'object-contain' : 'object-cover'}`}
                      />
                    ) : (
                      <span className="text-xs text-fog/50">{t('appStore.appBadge')}</span>
                    )}
                  </div>
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <h3 className="text-lg font-semibold">{app.id === 'brln-hardwallet' ? 'BR⚡LN Hardwallet' : appName}</h3>
                      {app.id === 'bark-wallet' && (
                        <>
                          <span className="rounded-full border border-amber-400/30 bg-amber-500/15 px-2 py-0.5 text-[10px] uppercase tracking-wide text-amber-200">{t('appStore.barkWalletBeta')}</span>
                          <span className="rounded-full border border-white/10 bg-white/5 px-2 py-0.5 text-[10px] uppercase tracking-wide text-fog/70">{t('appStore.barkWalletMainnet')}</span>
                          <span className="rounded-full border border-white/10 bg-white/5 px-2 py-0.5 text-[10px] uppercase tracking-wide text-fog/70">{t('appStore.barkWalletSecond')}</span>
                        </>
                      )}
                      {app.id === 'brln-community' && (
                        <>
                          <span className="rounded-full border border-white/10 bg-white/5 px-2 py-0.5 text-[10px] uppercase tracking-wide text-fog/70">Nostr</span>
                        </>
                      )}
                      {hasElevatedLndAccess && (
                        <span className="rounded-full border border-amber-400/40 bg-amber-500/15 px-2 py-0.5 text-[10px] uppercase tracking-wide text-amber-200">
                          {t('appStore.elevatedLndAccessBadge')}
                        </span>
                      )}
                      {hasLimitedLndAccess && (
                        <span className="rounded-full border border-cyan-400/40 bg-cyan-500/15 px-2 py-0.5 text-[10px] uppercase tracking-wide text-cyan-100">
                          {t('appStore.limitedLndAccessBadge')}
                        </span>
                      )}
                    </div>
                    <p className="text-sm text-fog/60">{appDescription}</p>
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-2">
                  {(isHidden || canHide) && (
                    <button
                      type="button"
                      className="rounded-full border border-white/10 p-1.5 text-fog/45 transition hover:border-white/25 hover:text-fog disabled:cursor-not-allowed disabled:opacity-40"
                      disabled={appPreferenceBusy === app.id || (!isHidden && !canHide)}
                      onClick={() => void setAppHidden(app.id, !isHidden)}
                      title={t(isHidden ? 'appStore.unhideApp' : 'appStore.hideApp', { app: appName })}
                      aria-label={t(isHidden ? 'appStore.unhideApp' : 'appStore.hideApp', { app: appName })}
                    >
                      {isHidden ? (
                        <svg viewBox="0 0 24 24" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.7" aria-hidden="true">
                          <path d="M2.5 12s3.5-6 9.5-6 9.5 6 9.5 6-3.5 6-9.5 6-9.5-6-9.5-6Z" />
                          <circle cx="12" cy="12" r="2.5" />
                        </svg>
                      ) : (
                        <svg viewBox="0 0 24 24" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.7" aria-hidden="true">
                          <path d="M3 3l18 18M10.6 6.2A10.7 10.7 0 0 1 12 6c6 0 9.5 6 9.5 6a17 17 0 0 1-2.4 3.1M6.1 6.2C3.8 7.8 2.5 12 2.5 12s3.5 6 9.5 6a9.8 9.8 0 0 0 3.1-.5M9.9 9.9a3 3 0 0 0 4.2 4.2" />
                        </svg>
                      )}
                    </button>
                  )}
                  <span className={`text-xs uppercase tracking-wide px-3 py-1 rounded-full ${statusStyle}`}>
                    {operationAction && !isResetting ? resolveOperationLabel(operationAction) : resolveStatusLabel(app.status)}
                  </span>
                </div>
              </div>

              {app.id === 'brln-hardwallet' && <div className="mt-3 space-y-3 text-sm">
                <p className="text-brass">{t('appStore.hardwallet.experimental')}</p>
                <p>{t('appStore.hardwallet.access')}</p>
                <label className="block">{t('appStore.hardwallet.source')}
                  <select className="input-field mt-2 w-full" disabled={isBusy} value={hardwalletSource || app.electrum_source || 'local'} onChange={event => setHardwalletSource(event.target.value as 'local' | 'club')}>
                    <option value="local">{t('appStore.hardwallet.local')}</option>
                    <option value="club">{t('appStore.hardwallet.club')}</option>
                  </select>
                </label>
                <p className="text-fog/60">{t('appStore.hardwallet.privacy')}</p>
                {app.installed && <button className="btn-secondary" disabled={isBusy} onClick={() => void handleAction(app.id,'install',{electrum_source:hardwalletSource || app.electrum_source || 'local'})}>{t('appStore.hardwallet.apply')}</button>}
              </div>}

              {app.available_version && (
                <div className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-lg border border-white/10 bg-white/[0.03] px-4 py-3 text-xs text-fog/65">
                  {app.installed && (
                    <span>
                      {t('appStore.installedVersion')}: <strong className="font-mono font-medium text-fog/90">{app.installed_version || t('appStore.unknownVersion')}</strong>
                    </span>
                  )}
                  <span>
                    {t('appStore.availableVersion')}: <strong className="font-mono font-medium text-fog/90">{app.available_version}</strong>
                  </span>
                  {app.installed && app.update_available && (
                    <span className="rounded-full border border-amber-400/35 bg-amber-500/15 px-2 py-0.5 font-semibold uppercase tracking-wide text-amber-200">
                      {t('appStore.updateAvailable')}
                    </span>
                  )}
                  {app.installed && app.id === 'bitcoincore' && !app.legacy_migration_required && !app.bitcoin_migration_blocker && (
                    <p className="mt-2 text-xs leading-relaxed text-fog/70">{t('appStore.bitcoinUpdateInstructions', { version: app.available_version || t('appStore.unknownVersion') })}</p>
                  )}
                  {app.installed && app.installed_version && !app.update_available && (
                    <span className="rounded-full border border-emerald-400/30 bg-emerald-500/10 px-2 py-0.5 font-semibold uppercase tracking-wide text-emerald-200">
                      {t('appStore.upToDate')}
                    </span>
                  )}
                </div>
              )}

              {operationAction && !isResetting && (
                <div className="rounded-lg border border-cyan-400/25 bg-cyan-500/10 px-4 py-3" role="status" aria-live="polite">
                  <div className="flex items-center justify-between gap-3 text-sm">
                    <span className="font-semibold text-cyan-100">{operationStageLabel || resolveOperationLabel(operationAction)}</span>
                    <span className="text-xs text-cyan-100/65">
                      {app.operation ? formatOperationElapsed(app.operation.started_at) : t('appStore.operation.elapsedUnknown')}
                    </span>
                  </div>
                  <div className="mt-3 h-2 overflow-hidden rounded-full bg-black/30">
                    <div className="app-operation-progress h-full rounded-full bg-gradient-to-r from-cyan-500/30 via-cyan-200 to-cyan-500/30" />
                  </div>
                  <p className="mt-2 text-[11px] uppercase tracking-wide text-cyan-100/55">{t('appStore.operation.indeterminate')}</p>
                  <p className="mt-2 text-xs leading-relaxed text-cyan-100/70">{t('appStore.operation.continuesInBackground')}</p>
                </div>
              )}

              {app.bitcoin_migration_blocker ? (
                <div role="status" className="rounded-lg border border-amber-400/30 bg-amber-500/10 px-4 py-3 text-sm text-amber-100/85">
                  <p className="font-semibold">{t('appStore.bitcoinMigrationBlockedTitle')}</p>
                  <p className="mt-1 text-xs leading-relaxed">{t('appStore.bitcoinMigrationBlockers.' + app.bitcoin_migration_blocker, { defaultValue: t('appStore.bitcoinMigrationBlockers.unknown') })}</p>
                </div>
              ) : app.legacy_migration_required && (
                <div className="rounded-lg border border-amber-400/30 bg-amber-500/10 px-4 py-3 text-sm text-amber-100/85">
                  <p className="font-semibold">{t('appStore.bitcoinLegacyMigrationTitle')}</p>
                  <p className="mt-1 text-xs leading-relaxed">{t('appStore.bitcoinLegacyMigrationCard')}</p>
                </div>
              )}

              {hasDirectLndAccess && (
                <div className={`rounded-lg px-4 py-3 text-sm ${hasElevatedLndAccess ? 'border border-amber-400/25 bg-amber-500/10' : 'border border-cyan-400/25 bg-cyan-500/10'}`}>
                  <div className="flex items-start gap-3">
                    <svg viewBox="0 0 24 24" className={`mt-0.5 h-5 w-5 shrink-0 ${hasElevatedLndAccess ? 'text-amber-300' : 'text-cyan-300'}`} fill="none" stroke="currentColor" strokeWidth="1.7" aria-hidden="true">
                      <path d="M12 3 4.5 6v5.2c0 4.6 3 8.2 7.5 9.8 4.5-1.6 7.5-5.2 7.5-9.8V6L12 3Z" />
                      <path d="M12 8v5M12 16.5v.1" />
                    </svg>
                    <div className="space-y-1">
                      <p className={`font-semibold ${hasElevatedLndAccess ? 'text-amber-100' : 'text-cyan-100'}`}>
                        {t(hasElevatedLndAccess ? 'appStore.elevatedLndAccessTitle' : 'appStore.limitedLndAccessTitle')}
                      </p>
                      <p className={`text-xs leading-relaxed ${hasElevatedLndAccess ? 'text-amber-100/70' : 'text-cyan-100/70'}`}>
                        {t(hasElevatedLndAccess ? 'appStore.elevatedLndAccessCardBody' : 'appStore.limitedLndAccessCardBody')}
                      </p>
                      {readsLndDataDirectory && (
                        <p className="text-xs leading-relaxed text-amber-100/80">{t('appStore.lndDataDirectoryReadBody')}</p>
                      )}
                      {app.id === 'lnbits' && (
                        <>
                          <p className="text-xs leading-relaxed text-amber-100/80">{t('appStore.lnbitsWalletOnlyNotice')}</p>
                          <p className="text-xs leading-relaxed text-amber-100/80">{t('appStore.lnbitsSecurityDefaultsNotice')}</p>
                        </>
                      )}
                      {app.id === 'lndg' && (
                        <p className="text-xs leading-relaxed text-amber-100/80">{t('appStore.lndgSpendingNotice')}</p>
                      )}
                    </div>
                  </div>
                </div>
              )}

              <div className="text-xs text-fog/50 space-y-1">
                {app.port ? (
                  <p>{t('appStore.defaultPort', { port: app.port })}</p>
                ) : internalRoute ? (
                  <p>{t('appStore.defaultAccess', { access: internalRouteLabel })}</p>
                ) : null}
                {app.admin_password_path && (
                  <div className="flex flex-wrap items-center gap-2">
                    <span>{t(accessPasswordSavedAtKey, { path: app.admin_password_path })}</span>
                    {canCopyAdminPassword && (
                      <button
                        className="text-fog/50 hover:text-fog"
                        onClick={() => handleCopyAdminPassword(app.id)}
                        title={t(copyPasswordKey)}
                        aria-label={t(copyPasswordKey)}
                        disabled={Boolean(copying[app.id])}
                      >
                        <svg viewBox="0 0 24 24" className="h-4 w-4" fill="none" stroke="currentColor" strokeWidth="1.6">
                          <rect x="9" y="9" width="11" height="11" rx="2" />
                          <rect x="4" y="4" width="11" height="11" rx="2" />
                        </svg>
                      </button>
                    )}
                  </div>
                )}
                {unavailable && unavailableMessage && (
                  <p className="text-amber-300/80">{unavailableMessage}</p>
                )}
                {app.id === 'electrs' && app.installed && (
                  <>
                    <p className="font-mono text-[11px] text-fog/70">
                      {t('appStore.electrsTcpEndpoint', { endpoint: `${host}:${electrsStatus?.rpc_port || 50001}` })}
                    </p>
                    {electrsStatus && electrsStatus.running && electrsStatus.index_height > 0 && electrsStatus.tip_height > 0 && (
                      electrsStatus.indexing ? (
                        <p>
                          {t('appStore.electrsIndexing', {
                            index: electrsStatus.index_height.toLocaleString(),
                            tip: electrsStatus.tip_height.toLocaleString(),
                            percent: ((electrsStatus.index_height / electrsStatus.tip_height) * 100).toFixed(2)
                          })}
                        </p>
                      ) : (
                        <p>{t('appStore.electrsSynced', { height: electrsStatus.index_height.toLocaleString() })}</p>
                      )
                    )}
                    {electrsStatus && electrsStatus.running && electrsStatus.index_height === 0 && (
                      <p className="text-amber-300/80">{t('appStore.electrsMetricsUnavailable')}</p>
                    )}
                  </>
                )}
                {app.id === 'publicpool' && (
                  <>
                    <p>{t('appStore.publicPoolUiAccess', { url: publicPoolUrl })}</p>
                    <p>{t('appStore.publicPoolStratumEndpoint', { endpoint: publicPoolStratumEndpoint })}</p>
                    {bitcoinMode === 'local_external' && (
                      <>
                        <p>{t('appStore.publicPoolBitcoinModeLocalExternal')}</p>
                        <p className="font-mono text-[11px] text-fog/70">{t('appStore.publicPoolConfServer')}</p>
                        <p className="font-mono text-[11px] text-fog/70">{t('appStore.publicPoolConfRpcBind')}</p>
                        <p className="font-mono text-[11px] text-fog/70">{t('appStore.publicPoolConfRpcAllow')}</p>
                        {app.ufw_active && app.ufw_command && (
                          <>
                            <p className="text-amber-300/80">{t('appStore.publicPoolUfwActive')}</p>
                            <p className="break-all font-mono text-[11px] text-fog/70">{app.ufw_command}</p>
                          </>
                        )}
                      </>
                    )}
                  </>
                )}
                {app.id === 'fedimint-guardian' && (
                  <>
                    <p>{t('appStore.fedimintGuardianUiAccess', { url: openUrl })}</p>
                    <p>{t('appStore.fedimintGuardianP2P', { port: fedimintGuardianP2PPort })}</p>
                    <p>{t('appStore.fedimintGuardianIrohApi', { port: fedimintGuardianAPIPort })}</p>
                  </>
                )}
                {app.id === 'fedimint-gateway' && (
                  <>
                    <p>{t('appStore.fedimintGatewayUiAccess', { url: openUrl })}</p>
                    <p>{t('appStore.fedimintGatewayApiUrl', { url: fedimintGatewayApiUrl })}</p>
                    <p>{t('appStore.fedimintGatewayIroh', { port: fedimintGatewayIrohPort })}</p>
                    <p>{t('appStore.fedimintGatewayLndMode')}</p>
                  </>
                )}
                {app.id === 'bark-wallet' && (
                  <>
                    <p>{t('appStore.barkWalletExternalOperator')}</p>
                    <p>{t('appStore.barkWalletNoLocalLnd')}</p>
                    <p>{t('appStore.barkWalletDataPreserved')}</p>
                    <p>{t('appStore.barkWalletAccessPasswordScope')}</p>
                    <p>{t('appStore.barkWalletSeedReauth')}</p>
                  </>
                )}
                {app.id === 'brln-community' && (
                  <>
                    <p>{t('appStore.brlnCommunityRelays')}</p>
                    <p>{t('appStore.brlnCommunityIdentityPreserved')}</p>
                    <p>{t('appStore.brlnCommunitySignerReauth')}</p>
                  </>
                )}
              </div>

              {app.id === 'cpuminer' && app.installed && (
                <CpuMinerStats running={app.status === 'running'} />
              )}

              <div className="flex flex-wrap items-center gap-3">
                {!app.installed && (
                  <button className="btn-primary" disabled={isBusy || unavailable} title={unavailable ? unavailableMessage : undefined} onClick={() => app.id === 'los-mesh' ? window.location.hash = 'los-mesh-setup' : handleAction(app.id, 'install')}>
                    {isBusy ? t('appStore.installing') : t('appStore.install')}
                  </button>
                )}
                {app.legacy_migration_required && !app.bitcoin_migration_blocker && (
                  <button className="btn-primary" disabled={isBusy} onClick={() => setBitcoinLegacyMigrationOpen(true)}>
                    {t('appStore.bitcoinLegacyMigrationAction')}
                  </button>
                )}
                {app.bitcoin_migration_blocker && app.status === 'running' && (
                  <button className="btn-secondary" disabled={isBusy} onClick={() => handleAction(app.id, 'stop')}>
                    {t('appStore.bitcoinStopWithoutUpdate')}
                  </button>
                )}
                {app.id === 'los-mesh' && app.installed && app.status !== 'running' && <a className="btn-primary" href="#los-mesh">{t('common.open')}</a>}
                {app.installed && app.status === 'running' && !app.legacy_migration_required && !app.bitcoin_migration_blocker && (
                  <>
                    {internalRoute && (
                      <a className="btn-primary" href={`#${internalRoute}`}>
                        {t('common.open')}
                      </a>
                    )}
                    {!internalRoute && openUrl && app.id === 'bark-wallet' && (
                      <button className="btn-primary" type="button" onClick={() => handleBarkWalletOpen(openUrl)}>
                        {t('common.open')}
                      </button>
                    )}
                    {!internalRoute && openUrl && app.id === 'brln-community' && (
                      <>
                        <a className="btn-primary" href={validatedBRLNCommunityURL(openUrl) || undefined} target="_blank" rel="noreferrer">
                          {t('appStore.brlnCommunityOpenChat')}
                        </a>
                        <button className="btn-secondary" type="button" onClick={() => void handleBRLNSignerOpen(openUrl)}>
                          {t('appStore.brlnCommunityOpenSigner')}
                        </button>
                      </>
                    )}
                    {!internalRoute && openUrl && app.id !== 'bark-wallet' && app.id !== 'brln-community' && (
                      <a className="btn-primary" href={openUrl} target="_blank" rel="noreferrer">
                        {t('common.open')}
                      </a>
                    )}
                    {supportsAdminReset && (
                      <button
                        className="btn-secondary"
                        disabled={isBusy || !canResetAdmin}
                        title={resetTitle}
                        onClick={() => handleResetAdmin(app.id)}
                      >
                        {isResetting ? t('appStore.resetting') : t('appStore.resetAdminPassword')}
                      </button>
                    )}
                    {app.id === 'bark-wallet' && openUrl && (
                      <button className="btn-secondary" type="button" onClick={() => void handleBarkWalletBackupOpen(openUrl)}>
                        {t('appStore.barkWalletAuthorizeBackup')}
                      </button>
                    )}
                    <button className="btn-secondary" disabled={isBusy} onClick={() => handleAction(app.id, 'stop')}>
                      {isBusy ? t('appStore.stopping') : t('common.stop')}
                    </button>
                    <button className="btn-secondary" disabled={isBusy} onClick={() => handleAction(app.id, 'uninstall')}>
                      {t('appStore.uninstall')}
                    </button>
                  </>
                )}
                {app.installed && app.status !== 'running' && !app.legacy_migration_required && !app.bitcoin_migration_blocker && (
                  <>
                    <button className="btn-primary" disabled={isBusy || unavailable} title={unavailable ? unavailableMessage : undefined} onClick={() => handleAction(app.id, 'start')}>
                      {isBusy ? t('appStore.starting') : t('common.start')}
                    </button>
                    {supportsAdminReset && (
                      <button
                        className="btn-secondary"
                        disabled={isBusy || !canResetAdmin}
                        title={resetTitle}
                        onClick={() => handleResetAdmin(app.id)}
                      >
                        {isResetting ? t('appStore.resetting') : t('appStore.resetAdminPassword')}
                      </button>
                    )}
                    <button className="btn-secondary" disabled={isBusy} onClick={() => handleAction(app.id, 'uninstall')}>
                      {t('appStore.uninstall')}
                    </button>
                  </>
                )}
              </div>
            </div>
          )
        })}
      </div>

      {loading && <p className="text-fog/60">{t('appStore.loadingApps')}</p>}
      {!loading && apps.length === 0 && (
        <p className="text-fog/60">{t('appStore.noApps')}</p>
      )}
      {!loading && apps.length > 0 && visibleApps.length === 0 && (
        <p className="text-fog/60">{t('appStore.noAppsForFilter')}</p>
      )}

      {pendingUninstall && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4" role="dialog" aria-modal="true" aria-labelledby="app-uninstall-title">
          <div className="w-full max-w-lg rounded-lg border border-rose-400/25 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <h3 id="app-uninstall-title" className="text-lg font-semibold">
                {t('appStore.uninstallConfirmTitle', { app: pendingUninstall.name })}
              </h3>
              <p className="text-sm text-fog/70">{t('appStore.uninstallConfirmBody', { app: pendingUninstall.name })}</p>
            </div>
            {pendingUninstall.id === 'bitcoincore' && (
              <div className="mt-5 rounded-lg border border-amber-400/20 bg-amber-500/5 p-4 text-sm leading-relaxed text-amber-100/85">
                {t('appStore.uninstallBitcoinCoreGuard')}
              </div>
            )}
            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-primary" type="button" autoFocus onClick={() => setPendingUninstall(null)}>
                {t('common.cancel')}
              </button>
              <button className="btn-secondary text-rose-200" type="button" onClick={() => void handleUninstallConfirm()}>
                {t('appStore.uninstallConfirmAction', { app: pendingUninstall.name })}
              </button>
            </div>
          </div>
        </div>
      )}

      {bitcoinLegacyMigrationOpen && (
        <div className="fixed inset-0 z-[60] flex items-center justify-center bg-black/70 px-4" role="dialog" aria-modal="true" aria-labelledby="bitcoin-legacy-migration-title">
          <div className="w-full max-w-lg rounded-lg border border-amber-400/30 bg-ink p-5 shadow-2xl">
            <h3 id="bitcoin-legacy-migration-title" className="text-lg font-semibold">{t('appStore.bitcoinLegacyMigrationTitle')}</h3>
            <p className="mt-3 text-sm leading-relaxed text-fog/75">{t('appStore.bitcoinLegacyMigrationBody')}</p>
            <div className="mt-4 rounded-lg border border-amber-400/20 bg-amber-500/5 p-4 text-sm leading-relaxed text-amber-100/85">
              {t('appStore.bitcoinLegacyMigrationImpact')}
            </div>
            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={() => setBitcoinLegacyMigrationOpen(false)}>{t('common.cancel')}</button>
              <button className="btn-primary" type="button" onClick={() => void handleBitcoinLegacyMigrationConfirm()}>{t('appStore.bitcoinLegacyMigrationConfirm')}</button>
            </div>
          </div>
        </div>
      )}

      {pendingElevatedInstall && (
        <div className="fixed inset-0 z-[60] flex items-center justify-center overflow-y-auto bg-black/70 px-4 py-4" role="dialog" aria-modal="true" aria-labelledby="elevated-lnd-install-title">
          <div className="max-h-[calc(100vh-2rem)] w-full max-w-lg overflow-y-auto rounded-lg border border-amber-400/30 bg-ink p-5 shadow-2xl">
            <div className="flex items-start gap-4">
              <div className="flex h-11 w-11 shrink-0 items-center justify-center rounded-xl border border-amber-400/30 bg-amber-500/10 text-amber-300">
                <svg viewBox="0 0 24 24" className="h-6 w-6" fill="none" stroke="currentColor" strokeWidth="1.7" aria-hidden="true">
                  <path d="M12 3 4.5 6v5.2c0 4.6 3 8.2 7.5 9.8 4.5-1.6 7.5-5.2 7.5-9.8V6L12 3Z" />
                  <path d="M12 8v5M12 16.5v.1" />
                </svg>
              </div>
              <div className="space-y-1">
                <p className="text-xs uppercase tracking-[0.16em] text-amber-300">
                  {t(pendingElevatedInstall.app.security_notices?.includes(limitedLndAccessNotice) ? 'appStore.limitedLndAccessBadge' : 'appStore.elevatedLndAccessBadge')}
                </p>
                <h3 id="elevated-lnd-install-title" className="text-lg font-semibold">
                  {t(pendingElevatedInstall.app.security_notices?.includes(limitedLndAccessNotice) ? 'appStore.limitedLndAccessInstallTitle' : 'appStore.elevatedLndAccessInstallTitle', { app: pendingElevatedInstall.app.name })}
                </h3>
              </div>
            </div>

            <div className="mt-5 space-y-3 rounded-lg border border-amber-400/20 bg-amber-500/5 p-4 text-sm leading-relaxed text-fog/80">
              <p>{t(pendingElevatedInstall.app.security_notices?.includes(limitedLndAccessNotice) ? 'appStore.limitedLndAccessInstallBody' : 'appStore.elevatedLndAccessInstallBody')}</p>
              {pendingElevatedInstall.app.id === 'lnbits' && <p>{t('appStore.lnbitsWalletOnlyNotice')}</p>}
              {pendingElevatedInstall.app.id === 'lndg' && <p>{t('appStore.lndgSpendingNotice')}</p>}
              {pendingElevatedInstall.app.id === 'lnbits' && <p>{t('appStore.lnbitsSecurityDefaultsNotice')}</p>}
              {pendingElevatedInstall.app.security_notices?.includes(lndDataDirectoryReadNotice) && (
                <p className="text-amber-100/85">{t('appStore.lndDataDirectoryReadInstallBody')}</p>
              )}
              <p>{t('appStore.elevatedLndAccessRecommendation')}</p>
            </div>

            <label className="mt-5 flex cursor-pointer items-start gap-3 rounded-lg border border-white/10 bg-black/20 p-3 text-sm text-fog/80">
              <input
                type="checkbox"
                className="mt-0.5 h-4 w-4 accent-amber-400"
                checked={elevatedInstallAcknowledged}
                onChange={(event) => setElevatedInstallAcknowledged(event.target.checked)}
              />
              <span>{t(pendingElevatedInstall.app.security_notices?.includes(limitedLndAccessNotice) ? 'appStore.limitedLndAccessAcknowledge' : 'appStore.elevatedLndAccessAcknowledge')}</span>
            </label>

            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={closeElevatedInstall}>
                {t('common.cancel')}
              </button>
              <button className="btn-primary" type="button" disabled={!elevatedInstallAcknowledged} onClick={handleElevatedInstallConfirm}>
                {t('appStore.installAnyway')}
              </button>
            </div>
          </div>
        </div>
      )}

      {barkWalletInstallOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4">
          <div className="w-full max-w-lg rounded-lg border border-white/10 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <div className="flex items-center gap-3">
                <img src={barkWalletIcon} alt="" className="h-10 w-10 rounded-xl bg-white p-1.5" />
                <div>
                  <h3 className="text-lg font-semibold">{t('appStore.barkWalletInstallTitle')}</h3>
                  <p className="text-xs uppercase tracking-wide text-amber-200">{t('appStore.barkWalletInstallBadge')}</p>
                </div>
              </div>
              <p className="text-sm text-fog/60">{t('appStore.barkWalletInstallBody')}</p>
            </div>

            <div className="mt-5 space-y-3 rounded-lg border border-white/10 bg-black/20 p-4 text-sm text-fog/80">
              <p>• {t('appStore.barkWalletInstallMainnet')}</p>
              <p>• {t('appStore.barkWalletInstallExternal')}</p>
              <p>• {t('appStore.barkWalletInstallNoLnd')}</p>
              <p>• {t('appStore.barkWalletInstallHotWallet')}</p>
              <p>• {t('appStore.barkWalletInstallBackup')}</p>
            </div>

            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={() => setBarkWalletInstallOpen(false)}>
                {t('common.cancel')}
              </button>
              <button className="btn-primary" type="button" onClick={handleBarkWalletInstallConfirm}>
                {t('appStore.install')}
              </button>
            </div>
          </div>
        </div>
      )}

      {brlnCommunityInstallOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4" role="dialog" aria-modal="true" aria-labelledby="brln-community-install-title">
          <div className="w-full max-w-lg rounded-lg border border-white/10 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <div className="flex items-center gap-3">
                <img src={brlnCommunityIcon} alt="" className="h-10 w-10 rounded-xl" />
                <div>
                  <h3 id="brln-community-install-title" className="text-lg font-semibold">{t('appStore.brlnCommunityInstallTitle')}</h3>
                  <p className="text-xs uppercase tracking-wide text-amber-200">{t('appStore.brlnCommunityInstallBadge')}</p>
                </div>
              </div>
              <p className="text-sm text-fog/60">{t('appStore.brlnCommunityInstallBody')}</p>
            </div>

            <div className="mt-5 space-y-3 rounded-lg border border-white/10 bg-black/20 p-4 text-sm text-fog/80">
              <p>• {t('appStore.brlnCommunityInstallMembers')}</p>
              <p>• {t('appStore.brlnCommunityInstallNotEncrypted')}</p>
              <p>• {t('appStore.brlnCommunityInstallKey')}</p>
              <p>• {t('appStore.brlnCommunityInstallNoLnd')}</p>
              <p>• {t('appStore.brlnCommunityInstallEnglish')}</p>
            </div>

            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={() => setBrlnCommunityInstallOpen(false)}>
                {t('common.cancel')}
              </button>
              <button className="btn-primary" type="button" onClick={handleBRLNCommunityInstallConfirm}>
                {t('appStore.install')}
              </button>
            </div>
          </div>
        </div>
      )}

      {pendingElectrsAction && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4">
          <div className="w-full max-w-lg rounded-lg border border-amber-400/25 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <h3 className="text-lg font-semibold">{t('appStore.electrsBitcoinRestartTitle')}</h3>
              <p className="text-sm text-fog/70">{t('appStore.electrsBitcoinRestartBody')}</p>
            </div>
            <div className="mt-5 rounded-lg border border-amber-400/20 bg-amber-500/5 p-4 text-sm leading-relaxed text-fog/80">
              <p>{t('appStore.electrsBitcoinRestartImpact')}</p>
              <p className="mt-2 text-amber-100/85">{t('appStore.electrsBitcoinRestartLimit')}</p>
            </div>
            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={() => setPendingElectrsAction(null)}>
                {t('common.cancel')}
              </button>
              <button className="btn-primary" type="button" onClick={handleElectrsBitcoinRestartConfirm}>
                {t('appStore.electrsBitcoinRestartConfirm')}
              </button>
            </div>
          </div>
        </div>
      )}

      {pendingFedimintGatewayAction && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4" role="dialog" aria-modal="true" aria-labelledby="fedimint-gateway-bitcoin-restart-title">
          <div className="w-full max-w-lg rounded-lg border border-amber-400/25 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <h3 id="fedimint-gateway-bitcoin-restart-title" className="text-lg font-semibold">{t('appStore.fedimintGatewayBitcoinRestartTitle')}</h3>
              <p className="text-sm text-fog/70">{t('appStore.fedimintGatewayBitcoinRestartBody')}</p>
            </div>
            <div className="mt-5 rounded-lg border border-amber-400/20 bg-amber-500/5 p-4 text-sm leading-relaxed text-fog/80">
              <p>{t('appStore.fedimintGatewayBitcoinRestartImpact')}</p>
              <p className="mt-2 text-amber-100/85">{t('appStore.fedimintGatewayBitcoinRestartLimit')}</p>
            </div>
            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={() => setPendingFedimintGatewayAction(null)}>{t('common.cancel')}</button>
              <button className="btn-primary" type="button" onClick={handleFedimintGatewayBitcoinRestartConfirm}>{t('appStore.fedimintGatewayBitcoinRestartConfirm')}</button>
            </div>
          </div>
        </div>
      )}

      {catalogStorageDialog && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4" role="dialog" aria-modal="true">
          <div className="w-full max-w-lg rounded-lg border border-white/10 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <h3 className="text-lg font-semibold">
                {t('appStore.catalogStorageTitle', { app: catalogStorageDialog.id === 'electrs' ? 'Electrs' : 'Mempool' })}
              </h3>
              <p className="text-sm text-fog/60">{t('appStore.catalogStorageBody')}</p>
            </div>
            <div className="mt-5 space-y-4">
              <label className="flex items-start gap-3 text-sm text-fog/80">
                <input
                  className="mt-1"
                  type="checkbox"
                  checked={catalogUseStorageMount}
                  onChange={(event) => setCatalogUseStorageMount(event.target.checked)}
                />
                <span>{t('appStore.bitcoinCoreUseStorageMount')}</span>
              </label>
              {catalogUseStorageMount ? (
                <div className="space-y-2">
                  <label className="text-xs uppercase tracking-wide text-fog/50" htmlFor="catalog-storage-mount">
                    {t('appStore.storageVolumeLabel')}
                  </label>
                  {catalogStorageLoading ? (
                    <p className="text-sm text-fog/60">{t('appStore.storageLoadingVolumes')}</p>
                  ) : eligibleCatalogStorageTargets.length > 0 ? (
                    <select
                      id="catalog-storage-mount"
                      className="w-full rounded-lg border border-white/10 bg-black/20 px-3 py-2 text-sm text-fog"
                      value={catalogSelectedMount}
                      onChange={(event) => setCatalogSelectedMount(event.target.value)}
                    >
                      {eligibleCatalogStorageTargets.map((target) => (
                        <option key={target.mount} value={target.mount}>{storageTargetLabel(target)}</option>
                      ))}
                    </select>
                  ) : (
                    <p className="text-xs text-amber-300/80">{t('appStore.storageNoEligibleVolumes')}</p>
                  )}
                  {selectedCatalogStorageTarget && (
                    <p className="break-all text-xs text-fog/60">
                      {t('appStore.storageSelectedPath', { path: selectedCatalogStorageTarget.suggested_path })}
                    </p>
                  )}
                  {catalogStorageError && <p className="text-xs text-amber-300/80">{catalogStorageError}</p>}
                </div>
              ) : (
                <p className="break-all rounded-md border border-white/10 bg-black/20 px-3 py-2 font-mono text-xs text-fog/70">
                  {t('appStore.storageDefaultPath', { path: catalogDefaultDataDirs[catalogStorageDialog.id] })}
                </p>
              )}
              <p className="text-xs text-amber-200/80">{t('appStore.catalogStorageSpaceGuard')}</p>
            </div>
            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={() => setCatalogStorageDialog(null)}>{t('common.cancel')}</button>
              <button
                className="btn-primary"
                type="button"
                disabled={catalogUseStorageMount && !catalogSelectedMount}
                onClick={handleCatalogStorageConfirm}
              >
                {catalogStorageDialog.action === 'install' ? t('appStore.install') : t('common.start')}
              </button>
            </div>
          </div>
        </div>
      )}

      {bitcoinCoreInstallOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4">
          <div className="w-full max-w-lg rounded-lg border border-white/10 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <h3 className="text-lg font-semibold">{t('appStore.bitcoinCoreInstallTitle')}</h3>
              <p className="text-sm text-fog/60">{t('appStore.bitcoinCoreInstallBody')}</p>
            </div>

            <div className="mt-5 space-y-4">
              <label className="flex items-start gap-3 text-sm text-fog/80">
                <input
                  className="mt-1"
                  type="checkbox"
                  checked={bitcoinCoreUseStorageMount}
                  onChange={(event) => {
                    setBitcoinCoreUseStorageMount(event.target.checked)
                    if (!event.target.checked) setBitcoinCoreSelectedMount('')
                  }}
                />
                <span>{t('appStore.bitcoinCoreUseStorageMount')}</span>
              </label>

              {bitcoinCoreUseStorageMount ? (
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-3">
                    <label className="text-xs uppercase tracking-wide text-fog/50" htmlFor="bitcoin-core-storage-mount">
                      {t('appStore.storageVolumeLabel')}
                    </label>
                    <button className="text-xs text-fog/60 hover:text-fog" type="button" onClick={loadBitcoinCoreStorageTargets}>
                      {t('common.refresh')}
                    </button>
                  </div>
                  {bitcoinCoreStorageLoading ? (
                    <p className="text-sm text-fog/60">{t('appStore.storageLoadingVolumes')}</p>
                  ) : (
                    <select
                      id="bitcoin-core-storage-mount"
                      className="w-full rounded-lg border border-white/10 bg-black/20 px-3 py-2 text-sm text-fog outline-none focus:border-brass disabled:opacity-60"
                      value={bitcoinCoreSelectedMount}
                      disabled={eligibleBitcoinCoreStorageTargets.length === 0}
                      onChange={(event) => setBitcoinCoreSelectedMount(event.target.value)}
                    >
                      {eligibleBitcoinCoreStorageTargets.map((target) => (
                        <option key={target.mount} value={target.mount}>
                          {storageTargetLabel(target)}
                        </option>
                      ))}
                    </select>
                  )}
                  {bitcoinCoreStorageError && <p className="text-xs text-rose-300">{bitcoinCoreStorageError}</p>}
                  {!bitcoinCoreStorageLoading && !bitcoinCoreStorageError && eligibleBitcoinCoreStorageTargets.length === 0 && (
                    <p className="text-xs text-amber-300/80">{t('appStore.storageNoEligibleVolumes')}</p>
                  )}
                  {selectedBitcoinCoreStorageTarget && (
                    <p className="break-all rounded-md border border-white/10 bg-black/20 px-3 py-2 font-mono text-xs text-fog/70">
                      {t('appStore.storageSelectedPath', { path: selectedBitcoinCoreStorageTarget.suggested_path })}
                    </p>
                  )}
                  <p className="text-xs text-fog/50">{t('appStore.bitcoinCoreDataDirHint')}</p>
                </div>
              ) : (
                <p className="break-all rounded-md border border-white/10 bg-black/20 px-3 py-2 font-mono text-xs text-fog/70">
                  {t('appStore.storageDefaultPath', { path: bitcoinCoreDefaultDataDir })}
                </p>
              )}
            </div>

            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button
                className="btn-secondary"
                type="button"
                onClick={() => setBitcoinCoreInstallOpen(false)}
              >
                {t('common.cancel')}
              </button>
              <button
                className="btn-primary"
                type="button"
                disabled={bitcoinCoreUseStorageMount && !bitcoinCoreSelectedMount}
                onClick={handleBitcoinCoreInstallConfirm}
              >
                {t('appStore.install')}
              </button>
            </div>
          </div>
        </div>
      )}

      {bitcoinStorageRebind && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4">
          <div role="dialog" aria-modal="true" aria-labelledby="bitcoin-storage-rebind" className="w-full max-w-lg space-y-4 rounded-lg border border-white/10 bg-ink p-5 shadow-xl">
            <h3 id="bitcoin-storage-rebind" className="text-lg font-semibold">{t('appStore.bitcoinStorageRebindTitle')}</h3>
            <p className="text-sm text-fog/70">{t('appStore.bitcoinStorageRebindBody')}</p>
            <p className="break-all rounded-md border border-white/10 bg-black/20 px-3 py-2 font-mono text-xs text-fog/80">
              {t('appStore.bitcoinStorageRebindPath', { path: bitcoinStorageRebind.path })}
            </p>
            <p className="text-sm text-amber-200">{t('appStore.bitcoinStorageRebindWarning')}</p>
            <div className="flex flex-wrap justify-end gap-3">
              <button className="btn-secondary" type="button" onClick={() => {
                setBitcoinStorageRebind(null)
                setBitcoinCoreInstallOpen(true)
              }}>{t('common.cancel')}</button>
              <button className="btn-primary" type="button" onClick={() => {
                setBitcoinStorageRebind(null)
                void handleAction('bitcoincore', 'install', { ...bitcoinStorageRebind.payload, confirm_storage_rebind: true })
              }}>{t('appStore.bitcoinStorageRebindConfirm')}</button>
            </div>
          </div>
        </div>
      )}

      {elementsInstallOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4">
          <div className="w-full max-w-lg rounded-lg border border-white/10 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <h3 className="text-lg font-semibold">{t('appStore.elementsInstallTitle')}</h3>
              <p className="text-sm text-fog/60">{t('appStore.elementsInstallBody')}</p>
            </div>

            <div className="mt-5 space-y-4">
              <label className="flex items-start gap-3 text-sm text-fog/80">
                <input
                  className="mt-1"
                  type="checkbox"
                  checked={elementsUseStorageMount}
                  onChange={(event) => {
                    setElementsUseStorageMount(event.target.checked)
                    if (!event.target.checked) setElementsSelectedMount('')
                  }}
                />
                <span>{t('appStore.elementsUseStorageMount')}</span>
              </label>

              {elementsUseStorageMount ? (
                <div className="space-y-2">
                  <div className="flex items-center justify-between gap-3">
                    <label className="text-xs uppercase tracking-wide text-fog/50" htmlFor="elements-storage-mount">
                      {t('appStore.storageVolumeLabel')}
                    </label>
                    <button className="text-xs text-fog/60 hover:text-fog" type="button" onClick={loadElementsStorageTargets}>
                      {t('common.refresh')}
                    </button>
                  </div>
                  {elementsStorageLoading ? (
                    <p className="text-sm text-fog/60">{t('appStore.storageLoadingVolumes')}</p>
                  ) : (
                    <select
                      id="elements-storage-mount"
                      className="w-full rounded-lg border border-white/10 bg-black/20 px-3 py-2 text-sm text-fog outline-none focus:border-brass disabled:opacity-60"
                      value={elementsSelectedMount}
                      disabled={eligibleElementsStorageTargets.length === 0}
                      onChange={(event) => setElementsSelectedMount(event.target.value)}
                    >
                      {eligibleElementsStorageTargets.map((target) => (
                        <option key={target.mount} value={target.mount}>
                          {storageTargetLabel(target)}
                        </option>
                      ))}
                    </select>
                  )}
                  {elementsStorageError && <p className="text-xs text-rose-300">{elementsStorageError}</p>}
                  {!elementsStorageLoading && !elementsStorageError && eligibleElementsStorageTargets.length === 0 && (
                    <p className="text-xs text-amber-300/80">{t('appStore.storageNoEligibleVolumes')}</p>
                  )}
                  {selectedElementsStorageTarget && (
                    <p className="break-all rounded-md border border-white/10 bg-black/20 px-3 py-2 font-mono text-xs text-fog/70">
                      {t('appStore.storageSelectedPath', { path: selectedElementsStorageTarget.suggested_path })}
                    </p>
                  )}
                  <p className="text-xs text-fog/50">{t('appStore.elementsDataDirHint')}</p>
                </div>
              ) : (
                <p className="break-all rounded-md border border-white/10 bg-black/20 px-3 py-2 font-mono text-xs text-fog/70">
                  {t('appStore.storageDefaultPath', { path: elementsDefaultDataDir })}
                </p>
              )}
            </div>

            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button
                className="btn-secondary"
                type="button"
                onClick={() => setElementsInstallOpen(false)}
              >
                {t('common.cancel')}
              </button>
              <button
                className="btn-primary"
                type="button"
                disabled={elementsUseStorageMount && !elementsSelectedMount}
                onClick={handleElementsInstallConfirm}
              >
                {t('appStore.install')}
              </button>
            </div>
          </div>
        </div>
      )}

      {peerswapRemoteOpen && (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 px-4">
          <div className="w-full max-w-lg rounded-lg border border-white/10 bg-ink p-5 shadow-xl">
            <div className="space-y-2">
              <h3 className="text-lg font-semibold">{t('appStore.peerswapRemoteTitle')}</h3>
              <p className="text-sm text-fog/60">{t('appStore.peerswapRemoteBody')}</p>
            </div>

            <div className="mt-5 grid gap-4">
              <label className="grid gap-2 text-sm">
                <span className="text-xs uppercase tracking-wide text-fog/50">{t('appStore.peerswapRemoteUrl')}</span>
                <input
                  className="w-full rounded-lg border border-white/10 bg-black/20 px-3 py-2 text-sm text-fog outline-none focus:border-brass"
                  value={peerswapRemoteUrl}
                  onChange={(event) => {
                    setPeerswapRemoteUrl(event.target.value)
                    setPeerswapRemoteTested(false)
                  }}
                />
              </label>
              <div className="grid gap-4 sm:grid-cols-2">
                <label className="grid gap-2 text-sm">
                  <span className="text-xs uppercase tracking-wide text-fog/50">{t('appStore.peerswapRemoteUser')}</span>
                  <input
                    className="w-full rounded-lg border border-white/10 bg-black/20 px-3 py-2 text-sm text-fog outline-none focus:border-brass"
                    value={peerswapRemoteUser}
                    onChange={(event) => {
                      setPeerswapRemoteUser(event.target.value)
                      setPeerswapRemoteTested(false)
                    }}
                  />
                </label>
                <label className="grid gap-2 text-sm">
                  <span className="text-xs uppercase tracking-wide text-fog/50">{t('appStore.peerswapRemotePassword')}</span>
                  <input
                    className="w-full rounded-lg border border-white/10 bg-black/20 px-3 py-2 text-sm text-fog outline-none focus:border-brass"
                    type="password"
                    value={peerswapRemotePassword}
                    onChange={(event) => {
                      setPeerswapRemotePassword(event.target.value)
                      setPeerswapRemoteTested(false)
                    }}
                  />
                </label>
              </div>
              <p className="text-xs text-fog/50">{t('appStore.peerswapRemoteSecurity')}</p>
              {peerswapRemoteMessage && <p className="text-sm text-brass">{peerswapRemoteMessage}</p>}
            </div>

            <div className="mt-6 flex flex-wrap justify-end gap-3">
              <button
                className="btn-secondary"
                type="button"
                onClick={() => setPeerswapRemoteOpen(false)}
              >
                {t('common.cancel')}
              </button>
              <button
                className="btn-secondary"
                type="button"
                disabled={peerswapRemoteTesting || !peerswapRemoteUrl.trim() || !peerswapRemoteUser.trim() || !peerswapRemotePassword}
                onClick={handlePeerswapRemoteTest}
              >
                {peerswapRemoteTesting ? t('appStore.peerswapRemoteTesting') : t('appStore.peerswapRemoteTest')}
              </button>
              <button
                className="btn-primary"
                type="button"
                disabled={!peerswapRemoteUrl.trim() || !peerswapRemoteUser.trim() || !peerswapRemotePassword || peerswapRemoteTesting || !peerswapRemoteTested}
                onClick={handlePeerswapRemoteInstallConfirm}
              >
                {t('appStore.install')}
              </button>
            </div>
          </div>
        </div>
      )}

      <SensitiveActionModal
        open={barkRevealReauthOpen}
        title={t('appStore.barkWalletReauthTitle')}
        description={t('appStore.barkWalletReauthBody')}
        password={barkRevealPassword}
        busy={barkRevealBusy}
        error={barkRevealError}
        confirmLabel={t('appStore.barkWalletReauthConfirm')}
        onPasswordChange={setBarkRevealPassword}
        onConfirm={handleBarkRevealReauth}
        onClose={closeBarkRevealReauth}
      />

      <SensitiveActionModal
        open={brlnSignerReauthOpen}
        title={t('appStore.brlnCommunitySignerReauthTitle')}
        description={t('appStore.brlnCommunitySignerReauthBody')}
        password={brlnSignerPassword}
        busy={brlnSignerBusy}
        error={brlnSignerError}
        confirmLabel={t('appStore.barkWalletReauthConfirm')}
        onPasswordChange={setBrlnSignerPassword}
        onConfirm={handleBRLNSignerReauth}
        onClose={closeBRLNSignerReauth}
      />
    </section>
  )
}
