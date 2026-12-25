package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"lightningos-light/internal/config"
	"lightningos-light/internal/electrs"
	"lightningos-light/internal/lndclient"
	"lightningos-light/internal/reports"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"
)

type Server struct {
	meshMu                      sync.Mutex
	mesh                        *meshService
	opreturnMu                  sync.Mutex
	opreturnSchema              bool
	opreturnPublishMu           sync.Mutex
	opreturnWalletClient        opreturnWallet
	cfg                         *config.Config
	logger                      *log.Logger
	shutdownCtx                 context.Context
	shutdownCancel              context.CancelFunc
	lnd                         *lndclient.Client
	lndConfigOps                *lndConfigOperations
	lndConfigRevisionOnce       sync.Once
	lndConfigRevisionKey        [32]byte
	lndConfigRevisionErr        error
	financialIntentOnce         sync.Once
	financialIntents            *financialIntentStore
	financialIntentErr          error
	financialIntentDir          string
	financialNativeOps          *financialNativeOperations
	networkMapMu                sync.Mutex
	networkMapGeoCache          map[string]networkMapGeoCacheEntry
	db                          *pgxpool.Pool
	startup                     automationStartup
	dbMaintenanceMu             sync.Mutex
	lndMaintenanceMu            sync.Mutex
	lndMaintenanceSchemaMu      sync.Mutex
	lndMaintenanceSchemaReady   bool
	graphHistoryCompact         dbGraphHistoryCompactJob
	notifier                    *Notifier
	notifierErr                 string
	chat                        *ChatService
	amboss                      *AmbossHealthChecker
	chanHealer                  *ChanStatusHealer
	reports                     *reports.Service
	reportsErr                  string
	reportsMu                   sync.Mutex
	reportsInitAt               time.Time
	reportsWarmupStarted        bool
	reportsReconcileMu          sync.Mutex
	reportsReconcileJob         reportsReconciliationJob
	auth                        *AuthService
	auditLogInitAt              time.Time
	auditLogMu                  sync.Mutex
	auditLog                    *AuditService
	auditLogErr                 string
	auditRetentionOnce          sync.Once
	spendingGuardInitAt         time.Time
	lnurlInvoiceMu              sync.Mutex
	lnurlInvoices               map[string]cachedLNURLInvoice
	lnurlInvoiceResolutions     singleflight.Group
	lnurlWithdrawMu             sync.Mutex
	lnurlWithdrawals            map[string]*lnurlWithdrawal
	spendingGuardMu             sync.Mutex
	spendingGuard               *SpendingGuardService
	spendingGuardErr            string
	spendingGuardAlertMu        sync.Mutex
	spendingGuardAlerts         map[string]spendingGuardAlertState
	rebalance                   *RebalanceService
	automationIntents           *AutomationIntentService
	htlcManagerInitAt           time.Time
	htlcManagerMu               sync.Mutex
	htlcManager                 *HtlcManager
	htlcManagerErr              string
	failedPaymentsCleanerInitAt time.Time
	failedPaymentsCleanerMu     sync.Mutex
	failedPaymentsCleaner       *FailedPaymentsCleaner
	failedPaymentsCleanerErr    string
	torPeerCheckerInitAt        time.Time
	torPeerCheckerMu            sync.Mutex
	torPeerChecker              *TorPeerChecker
	torPeerCheckerErr           string
	depixInitAt                 time.Time
	depixMu                     sync.Mutex
	depix                       *DepixService
	depixErr                    string
	treasuryQuoteMu             sync.Mutex
	treasurySchemaMu            sync.Mutex
	treasurySchemaReady         bool
	loopOutBRLNInitAt           time.Time
	loopOutBRLNMu               sync.Mutex
	loopOutBRLN                 *LoopOutBRLNService
	loopOutBRLNErr              string
	loopPermissionsMu           sync.Mutex
	loopPermissionsReady        bool
	magmaInitAt                 time.Time
	magmaMu                     sync.Mutex
	magma                       *MagmaService
	magmaErr                    string
	autofee                     *AutofeeService
	shortcutsInitAt             time.Time
	shortcutsMu                 sync.Mutex
	shortcuts                   *ShortcutsService
	shortcutsErr                string
	uiPreferencesInitAt         time.Time
	uiPreferencesMu             sync.Mutex
	uiPreferences               *UIPreferencesService
	uiPreferencesErr            string
	appVersionsInitAt           time.Time
	appVersionsMu               sync.Mutex
	appVersions                 appVersionRepository
	appVersionsErr              string
	channelRankingInitAt        time.Time
	channelRankingMu            sync.Mutex
	channelRanking              *ChannelRankingService
	channelRankingErr           string
	channelOpenCandidatesInitAt time.Time
	channelOpenCandidatesMu     sync.Mutex
	channelOpenCandidates       *ChannelOpenCandidatesService
	channelOpenCandidatesErr    string
	insightsInitAt              time.Time
	insightsMu                  sync.Mutex
	insights                    *InsightsService
	insightsErr                 string
	insightsLoopStarted         bool
	forwardHistoryAliasMu       sync.Mutex
	forwardHistoryAliasAt       time.Time
	forwardHistoryAliases       map[uint64]forwardChannelIdentity
	insightsCacheMu             sync.Mutex
	insightsCache               *insightsPayload
	graphExplorerInitAt         time.Time
	graphExplorerMu             sync.Mutex
	graphExplorer               *GraphExplorerService
	graphExplorerErr            string
	graphExplorerRuntimeActive  bool
	balancedOpenInitAt          time.Time
	balancedOpenMu              sync.Mutex
	balancedOpen                *BalancedOpenService
	balancedOpenErr             string
	closeManagerInitAt          time.Time
	closeManagerMu              sync.Mutex
	closeManager                *CloseManagerService
	closeManagerErr             string
	utxoManagerInitAt           time.Time
	utxoManagerMu               sync.Mutex
	utxoManager                 *UtxoManagerService
	utxoManagerErr              string
	utxoLeaseCacheMu            sync.Mutex
	utxoLeaseCacheAt            time.Time
	utxoLeaseCache              map[string]lndclient.LeaseInfo
	utxoPruneMu                 sync.Mutex
	utxoPruneLive               []string
	utxoPruneSeen               bool
	utxoMaintenanceOnce         sync.Once
	provenanceInitAt            time.Time
	provenanceMu                sync.Mutex
	provenance                  *ProvenanceService
	provenanceErr               string
	provenanceChain             *electrs.ChainedSource
	provenanceBitcoind          *BitcoinCoreSource
	provenanceMetrics           *ProvenanceMetrics
	nodeRetirementInitAt        time.Time
	nodeRetirementMu            sync.Mutex
	nodeRetirement              *NodeRetirementService
	nodeRetirementErr           string
	successionInitAt            time.Time
	successionMu                sync.Mutex
	succession                  *SuccessionService
	successionErr               string
	scbRestoreMu                sync.Mutex
	lndRestartMu                sync.RWMutex
	lastLNDRestart              time.Time
	walletActivityMu            sync.Mutex
	bitcoinStatusMu             sync.Mutex
	bitcoinStatusGroup          singleflight.Group
	bitcoinActiveCache          map[string]cachedBitcoinStatus
	bitcoinLocalCache           cachedBitcoinLocalStatus
	bitcoinMarketMu             sync.Mutex
	bitcoinMarketCache          cachedBitcoinMarketStatus
	appOperationsMu             sync.Mutex
	appOperations               map[string]appOperationState
	appOperationSequence        uint64
	appListMu                   sync.Mutex
	appListGroup                singleflight.Group
	appListCache                cachedAppList
	lndGraphProgressMu          sync.Mutex
	lndGraphProgressCache       lndGraphProgressCache
	lndGraphProgressRefreshing  bool
}

func New(cfg *config.Config, logger *log.Logger) *Server {
	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	srv := &Server{
		cfg:                 cfg,
		logger:              logger,
		shutdownCtx:         shutdownCtx,
		shutdownCancel:      shutdownCancel,
		lnd:                 lndclient.New(cfg, logger),
		networkMapGeoCache:  make(map[string]networkMapGeoCacheEntry),
		bitcoinActiveCache:  make(map[string]cachedBitcoinStatus),
		appOperations:       make(map[string]appOperationState),
		spendingGuardAlerts: make(map[string]spendingGuardAlertState),
		provenanceMetrics:   NewProvenanceMetrics(),
	}
	srv.auth = NewAuthService(cfg, logger)
	srv.auth.SetAuditRecorder(srv.recordAuditEventAsync)
	srv.chat = NewChatService(srv.lnd, logger)
	srv.amboss = NewAmbossHealthChecker(srv.lnd, logger)
	srv.chanHealer = NewChanStatusHealer(srv.lnd, logger)
	return srv
}

func (s *Server) Run() error {
	if s.shutdownCancel != nil {
		defer s.shutdownCancel()
	}
	runCtx, stopSignals := signal.NotifyContext(s.shutdownContext(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	s.reconcileLNDBootstrapPeers()
	s.startSystemIntegrationReconciler()
	s.startLNDRuntimeMonitor()
	s.startLNDGraphProgressWarmup()
	s.startLegacyPrivilegeTransitionReconciler()
	s.startLNbitsCredentialReconciler()
	s.startAppUpgradeChecker()
	s.initNotifications()
	if s.notifier != nil {
		s.startup.notifications.launch(runCtx, s.logger, "notifications", s.notifier.start)
	}
	s.initAppVersions()
	s.initAuditLog()
	s.startKernelTCPAuditMonitor()
	s.initSpendingGuard()
	s.startSpendingGuardReconciler()
	s.initReports()
	s.startTelegramNotifications()
	s.initRebalance()
	s.initHTLCManager()
	s.initFailedPaymentsCleaner()
	s.initTorPeerChecker()
	s.initDepix()
	s.initLoopOutBRLN()
	s.initMagma()
	_, _ = s.meshService()
	s.initAutofee()
	s.initShortcuts()
	s.initUIPreferences()
	s.initChannelRanking()
	s.initChannelOpenCandidates()
	s.initInsights()
	s.initGraphExplorer()
	s.initBalancedOpen()
	s.initCloseManager()
	s.initUtxoManager()
	s.startUtxoManagerMaintenance()
	s.initProvenance()
	s.initNodeRetirement()
	s.initSuccession()
	if s.chat != nil {
		s.chat.Start()
	}
	if s.amboss != nil {
		s.amboss.Start()
	}
	if s.chanHealer != nil {
		if s.chanHealer.recovery != nil && s.notifier != nil {
			s.chanHealer.recovery.notify = func(evt chanRecoveryEvent) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_, err := s.notifier.upsertNotification(ctx, fmt.Sprintf("channel:recovery:%s:%s:%d", evt.Pubkey, evt.State, evt.At.UnixNano()), Notification{
					OccurredAt: evt.At, Type: "channel", Action: "recovery", Direction: "neutral", Status: strings.ToUpper(evt.State), PeerPubkey: evt.Pubkey, PeerAlias: evt.Alias, Memo: evt.Detail,
				})
				if err != nil {
					s.logger.Printf("chan-heal: recovery notification failed: %v", err)
				}
				if evt.Telegram {
					go s.sendChanRecoveryTelegram(evt)
				}
			}
		}
		s.chanHealer.Start()
	}
	if s.rebalance != nil {
		s.startup.rebalance.launch(runCtx, s.logger, "rebalance", s.rebalance.start)
	}
	if s.htlcManager != nil {
		s.htlcManager.Start()
	}
	if s.failedPaymentsCleaner != nil {
		s.failedPaymentsCleaner.Start()
	}
	if s.torPeerChecker != nil {
		s.torPeerChecker.Start()
	}
	if s.autofee != nil {
		s.startup.autofee.launch(runCtx, s.logger, "autofee", s.startAutofee)
	}
	startLate(s, runCtx, &s.startup.loopOutBRLN, "loop out brln", s.loopOutBRLNService, func(svc *LoopOutBRLNService) { svc.Start(runCtx) })
	go s.treasuryMonitor(runCtx)
	if s.magma != nil {
		s.magma.Start(runCtx)
	}
	startLate(s, runCtx, &s.startup.channelRanking, "channel ranking", s.channelRankingService, (*ChannelRankingService).Start)
	startLate(s, runCtx, &s.startup.channelOpenCandidates, "channel open candidates", s.channelOpenCandidatesService, (*ChannelOpenCandidatesService).Start)
	s.enableGraphExplorerRuntime()
	if s.cfg.Features.BalancedOpenEnabled() {
		startLate(s, runCtx, &s.startup.balancedOpen, "balanced open", s.balancedOpenService, (*BalancedOpenService).Start)
	}
	startLate(s, runCtx, &s.startup.closeManager, "close manager", s.closeManagerService, (*CloseManagerService).Start)
	startLate(s, runCtx, &s.startup.nodeRetirement, "node retirement", s.nodeRetirementService, (*NodeRetirementService).Start)
	startLate(s, runCtx, &s.startup.succession, "succession", s.successionService, (*SuccessionService).Start)

	addr := fmt.Sprintf("%s:%d", s.cfg.Server.Host, s.cfg.Server.Port)

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
	}

	httpServer := &http.Server{
		Addr:              addr,
		Handler:           s.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       requestBodyReadTimeout,
		IdleTimeout:       90 * time.Second,
		TLSConfig:         tlsCfg,
	}

	s.logger.Printf("listening on https://%s", addr)
	errCh := make(chan error, 1)
	go func() {
		errCh <- httpServer.ListenAndServeTLS(s.cfg.Server.TLSCert, s.cfg.Server.TLSKey)
	}()
	s.scheduleLNDPermissionsFix("manager startup")

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		if s.shutdownCancel != nil {
			s.shutdownCancel()
		}
		return err
	case <-runCtx.Done():
		if s.shutdownCancel != nil {
			s.shutdownCancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			return err
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func (s *Server) shutdownContext() context.Context {
	if s != nil && s.shutdownCtx != nil {
		return s.shutdownCtx
	}
	return context.Background()
}

func (s *Server) initNotifications() {
	dsn, err := ResolveNotificationsDSN(s.logger)
	// A failed probe during a PostgreSQL restart need not prevent pool
	// construction. pgx will connect on demand using the configured DSN.
	if errors.Is(err, errPostgresUnavailable) {
		if configured := strings.TrimSpace(os.Getenv("NOTIFICATIONS_PG_DSN")); configured != "" && !isPlaceholderDSN(configured) {
			dsn, err = configured, nil
		}
	}
	if err != nil {
		s.notifierErr = fmt.Sprintf("notifications unavailable: %v", err)
		s.logger.Printf("%s", s.notifierErr)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		s.notifierErr = fmt.Sprintf("notifications unavailable: failed to connect to postgres: %v", err)
		s.logger.Printf("%s", s.notifierErr)
		return
	}

	s.db = pool
	if err := s.ensureChannelDowntimeSchema(ctx); err != nil {
		s.logger.Printf("channel downtime persistence disabled: failed to init schema: %v", err)
	}
	if err := s.ensureChannelNotesSchema(ctx); err != nil {
		s.logger.Printf("channel notes disabled: failed to init schema: %v", err)
	}
	if err := s.ensurePeerNotesSchema(ctx); err != nil {
		s.logger.Printf("peer notes disabled: failed to init schema: %v", err)
	}
	if s.chat != nil {
		chatCtx, chatCancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := s.chat.AttachDB(chatCtx, pool); err != nil {
			s.logger.Printf("chat database initialization warning: %v", err)
		}
		chatCancel()
	}
	s.notifier = NewNotifier(pool, s.lnd, s.logger)
	s.notifierErr = ""
	s.notifier.startedAt = time.Now().UTC()
	if s.chat != nil {
		s.chat.AttachNotifier(s.notifier)
	}
}
