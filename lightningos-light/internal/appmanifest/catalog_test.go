package appmanifest

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestComposeManifestCatalogIsClosed(t *testing.T) {
	for _, test := range []struct {
		id      string
		project string
		service string
		timeout int
	}{
		{id: CPUMinerID, project: CPUMinerProject, service: CPUMinerID, timeout: 2},
		{id: RoboSatsID, project: RoboSatsProject, service: RoboSatsPrimaryService, timeout: 2},
		{id: BitcoinCoreID, project: BitcoinCoreProject, service: BitcoinCorePrimaryService, timeout: BitcoinCoreStopTimeout},
		{id: BTCPayID, project: BTCPayProject, service: BTCPayPrimaryService, timeout: BTCPayStopTimeout},
		{id: LNDgID, project: LNDgProject, service: LNDgPrimaryService, timeout: LNDgStopTimeout},
		{id: ElectrsID, project: ElectrsProject, service: ElectrsPrimaryService, timeout: ElectrsStopTimeout},
		{id: MempoolID, project: MempoolProject, service: MempoolPrimaryService, timeout: MempoolStopTimeout},
		{id: PublicPoolID, project: PublicPoolProject, service: PublicPoolPrimaryService, timeout: PublicPoolStopTimeout},
	} {
		manifest, err := ComposeManifestForApp(test.id)
		if err != nil || manifest.ID != test.id || manifest.Project != test.project || manifest.PrimaryService != test.service || manifest.StopTimeoutSeconds != test.timeout {
			t.Fatalf("manifest/error=%#v/%v", manifest, err)
		}
	}
	electrs, err := ComposeManifestForApp(ElectrsID)
	if err != nil || !electrs.RemoveVolumes {
		t.Fatalf("Electrs must remove its reproducible index volume: %#v/%v", electrs, err)
	}
	mempool, err := ComposeManifestForApp(MempoolID)
	if err != nil || !mempool.RemoveVolumes {
		t.Fatalf("Mempool must remove its reproducible cache volumes: %#v/%v", mempool, err)
	}
	for _, id := range []string{CPUMinerID, RoboSatsID, BitcoinCoreID, BTCPayID, LNDgID} {
		manifest, err := ComposeManifestForApp(id)
		if err != nil || manifest.RemoveVolumes {
			t.Fatalf("%s unexpectedly removes persistent volumes: %#v/%v", id, manifest, err)
		}
	}
	for _, id := range []string{"", "publicpool;reboot", "robosats;reboot", "../robosats"} {
		if _, err := ComposeManifestForApp(id); err == nil {
			t.Fatalf("expected %q to be rejected", id)
		}
	}
}

func TestRoboSatsImagesReturnsIndependentClosedList(t *testing.T) {
	images := RoboSatsImages()
	if len(images) != 3 || images[0] != RoboSatsImage || images[1] != RoboSatsTorImage || images[2] != RoboSatsProxyImage {
		t.Fatalf("unexpected images: %#v", images)
	}
	images[0] = "evil/root:latest"
	if RoboSatsImages()[0] != RoboSatsImage {
		t.Fatal("caller mutated the catalog image list")
	}
}

func TestCatalogImageVariantsAreClosedByApp(t *testing.T) {
	for _, test := range []struct {
		appID   string
		variant AppImageVariant
		image   string
	}{
		{appID: CPUMinerID, variant: CPUMinerImageBaseline, image: CPUMinerBaselineImage},
		{appID: RoboSatsID, variant: RoboSatsImageClient, image: RoboSatsImage},
		{appID: RoboSatsID, variant: RoboSatsImageTor, image: RoboSatsTorImage},
		{appID: RoboSatsID, variant: RoboSatsImageProxy, image: RoboSatsProxyImage},
		{appID: BitcoinCoreID, variant: BitcoinCoreImageNode, image: BitcoinCoreImage},
		{appID: BTCPayID, variant: BTCPayImageServer, image: BTCPayServerImage},
		{appID: BTCPayID, variant: BTCPayImageNbxplorer, image: BTCPayNbxplorerImage},
		{appID: BTCPayID, variant: BTCPayImagePostgres, image: BTCPayPostgresImage},
		{appID: BTCPayID, variant: BTCPayImageTor, image: BTCPayTorImage},
		{appID: LNDgID, variant: LNDgImageApp, image: LNDgImage},
		{appID: LNDgID, variant: LNDgImagePostgres, image: LNDgPostgresImage},
		{appID: LNbitsID, variant: LNbitsImageApp, image: LNbitsImage},
		{appID: ElectrsID, variant: ElectrsImageApp, image: ElectrsImage},
		{appID: MempoolID, variant: MempoolImageFrontend, image: MempoolFrontendImage},
		{appID: MempoolID, variant: MempoolImageBackend, image: MempoolBackendImage},
		{appID: MempoolID, variant: MempoolImageDatabase, image: MempoolDatabaseImage},
		{appID: PublicPoolID, variant: PublicPoolImageBackend, image: PublicPoolBackendImage},
		{appID: PublicPoolID, variant: PublicPoolImageUI, image: PublicPoolUIImage},
	} {
		image, err := CatalogImageForVariant(test.appID, test.variant)
		if err != nil || image != test.image {
			t.Fatalf("image/error for %s/%s = %q/%v", test.appID, test.variant, image, err)
		}
	}
	for _, test := range []struct {
		appID   string
		variant AppImageVariant
	}{
		{appID: RoboSatsID, variant: CPUMinerImageBaseline},
		{appID: CPUMinerID, variant: RoboSatsImageClient},
		{appID: RoboSatsID, variant: "latest;reboot"},
		{appID: "mempool", variant: "client"},
		{appID: BitcoinCoreID, variant: "latest"},
		{appID: BTCPayID, variant: "latest;reboot"},
		{appID: LNbitsID, variant: "latest"},
		{appID: ElectrsID, variant: "latest"},
		{appID: PublicPoolID, variant: "latest"},
	} {
		if _, err := CatalogImageForVariant(test.appID, test.variant); err == nil {
			t.Fatalf("expected %s/%s to be rejected", test.appID, test.variant)
		}
	}
	variants := RoboSatsImageVariants()
	variants[0] = "evil"
	if RoboSatsImageVariants()[0] != RoboSatsImageClient {
		t.Fatal("caller mutated the RoboSats image variant list")
	}
	btcpayVariants := BTCPayImageVariants(true)
	if len(btcpayVariants) != 4 || btcpayVariants[0] != BTCPayImageServer || btcpayVariants[3] != BTCPayImageTor {
		t.Fatalf("unexpected BTCPay variants: %#v", btcpayVariants)
	}
	btcpayVariants[0] = "evil"
	if BTCPayImageVariants(false)[0] != BTCPayImageServer || len(BTCPayImageVariants(false)) != 3 {
		t.Fatal("caller mutated the BTCPay image variants or Tor was not optional")
	}
}

func TestLNbitsCatalogPinsOfficialStableManifest(t *testing.T) {
	if LNbitsRelease != "1.7.1" {
		t.Fatalf("unexpected LNbits release: %q", LNbitsRelease)
	}
	if LNbitsManifestSHA256 != "378fbe27aa5614f6fa05e7dcb541014654d1e3933fb9638e3955c146e0a28fa0" {
		t.Fatalf("unexpected LNbits manifest digest: %q", LNbitsManifestSHA256)
	}
	if LNbitsImage != "lnbits/lnbits:v1.7.1@sha256:"+LNbitsManifestSHA256 {
		t.Fatalf("LNbits image is not pinned to the catalog digest: %q", LNbitsImage)
	}
	if len(LNbitsManifestSHA256) != 64 || strings.Contains(LNbitsImage, ":latest") {
		t.Fatalf("LNbits image has an invalid or mutable selector: %q", LNbitsImage)
	}
}

// 2.4.2 established the security floor for the LND macaroon disclosure fixed
// upstream on 2026-08-07. The catalog now follows the official 2.5.0 release and
// its NBXplorer 2.6.25 companion. Keep this exact guard current when advancing
// the catalog so either component cannot regress silently.
func TestBTCPayCatalogSecurityFloor(t *testing.T) {
	if BTCPayRelease != "2.5.0" || BTCPayServerImage != "btcpayserver/btcpayserver:2.5.0" {
		t.Fatalf("BTCPay catalog must match the reviewed 2.5.0 security release: %q", BTCPayServerImage)
	}
	if BTCPayNbxplorerRelease != "2.6.25" || BTCPayNbxplorerImage != "nicolasdorier/nbxplorer:2.6.25" {
		t.Fatalf("unexpected NBXplorer security companion: %q", BTCPayNbxplorerImage)
	}
}

func TestBTCPayExecutionCatalogUsesDedicatedMacaroon(t *testing.T) {
	paths := BTCPayComposePaths{
		DataDir:    "/data/btcpay",
		NbxDir:     "/data/nbxplorer",
		PgDir:      "/data/postgres",
		DbInitPath: "/manager/init-nbxplorer.sql",
		LndDir:     "/manager/lnd",
	}
	managerCompose := BTCPayCompose(paths, false, false)
	executionCompose := BTCPayExecutionCompose(paths, false, false)
	if !strings.Contains(managerCompose, "macaroonfilepath=/etc/lnd/"+BTCPayMacaroonFile) {
		t.Fatal("manager catalog lost the dedicated BTCPay macaroon")
	}
	if !strings.Contains(executionCompose, "macaroonfilepath=/etc/lnd/"+BTCPayMacaroonFile) {
		t.Fatal("execution catalog lost the dedicated BTCPay macaroon")
	}
	if strings.Contains(executionCompose, "admin.macaroon") || strings.Contains(executionCompose, BTCPayLegacySnapshotAuthFile) {
		t.Fatal("execution catalog exposes the wrong LND credential")
	}
}

func TestBTCPayCatalogTrustsOnlyTheDedicatedLNDCertificate(t *testing.T) {
	paths := BTCPayComposePaths{DataDir: "/data/btcpay", NbxDir: "/data/nbxplorer", PgDir: "/data/postgres", DbInitPath: "/broker/init.sql", LndDir: "/broker/lnd"}
	for _, rendered := range []string{BTCPayCompose(paths, true, false), BTCPayExecutionCompose(paths, false, true)} {
		var cfg struct {
			Services map[string]struct {
				Environment map[string]string `yaml:"environment"`
				Volumes     []string          `yaml:"volumes"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal([]byte(rendered), &cfg); err != nil {
			t.Fatal(err)
		}
		for name, service := range cfg.Services {
			trust := service.Environment["SSL_CERT_DIR"]
			if name != "btcpayserver" {
				if trust != "" {
					t.Fatalf("unexpected LND trust in service %s", name)
				}
				continue
			}
			if trust != "/etc/ssl/certs:/etc/btcpay-lnd-trust" || service.Environment["SSL_CERT_FILE"] != "" {
				t.Fatal("BTCPay must retain system CAs and add only the dedicated trust directory")
			}
			certMounts := 0
			for _, mount := range service.Volumes {
				if strings.Contains(mount, ":/etc/btcpay-lnd-trust") {
					if mount != "/broker/lnd/tls.cert:/etc/btcpay-lnd-trust/lnd.crt:ro" {
						t.Fatal("BTCPay trust must bind only the native LND certificate read-only")
					}
					certMounts++
				}
			}
			if certMounts != 1 || !strings.Contains(service.Environment["BTCPAY_BTCLIGHTNING"], "server=https://host.docker.internal:8080/") || strings.Contains(rendered, "allowinsecure") {
				t.Fatal("BTCPay must use authenticated HTTPS with exactly one additional certificate")
			}
		}
	}
}

func TestCatalogImageRefreshPolicyIsClosed(t *testing.T) {
	refresh, err := CatalogImageRequiresRefresh(BTCPayID, BTCPayImageServer)
	if err != nil || !refresh {
		t.Fatalf("BTCPay server release must refresh: refresh=%v err=%v", refresh, err)
	}
	for _, test := range []struct {
		appID   string
		variant AppImageVariant
	}{
		{BTCPayID, BTCPayImageNbxplorer},
		{BTCPayID, BTCPayImagePostgres},
		{RoboSatsID, RoboSatsImageClient},
		{BitcoinCoreID, BitcoinCoreImageNode},
		{BarkWalletID, BarkWalletImageWeb},
		{BRLNCommunityID, BRLNCommunityImageSigner},
	} {
		refresh, err = CatalogImageRequiresRefresh(test.appID, test.variant)
		if err != nil || refresh {
			t.Fatalf("unexpected refresh policy for %s/%s: %v/%v", test.appID, test.variant, refresh, err)
		}
	}
	if _, err := CatalogImageRequiresRefresh(BTCPayID, "server;reboot"); err == nil {
		t.Fatal("untrusted refresh variant was accepted")
	}
}

func TestCatalogExternalTCPPortIsClosedByApp(t *testing.T) {
	for _, test := range []struct {
		appID string
		port  int
	}{{BitcoinCoreID, BitcoinCoreP2PPort}, {BTCPayID, BTCPayPort}, {RoboSatsID, RoboSatsPort}, {LNDgID, LNDgPort}, {BarkWalletID, BarkWalletPort}, {BRLNCommunityID, BRLNCommunityPort}, {MempoolID, MempoolPort}} {
		port, err := CatalogExternalTCPPort(test.appID)
		if err != nil || port != test.port {
			t.Fatalf("port/error for %s = %d/%v", test.appID, port, err)
		}
	}
	for _, appID := range []string{"", CPUMinerID, "robosats;reboot"} {
		if _, err := CatalogExternalTCPPort(appID); err == nil {
			t.Fatalf("expected %q to be rejected", appID)
		}
	}
}
