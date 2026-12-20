package privileged

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"lightningos-light/internal/appmanifest"
)

const (
	defaultAppsRoot           = "/var/lib/lightningos/apps"
	defaultAppsDataRoot       = "/var/lib/lightningos/apps-data"
	defaultPrivilegedAppsRoot = "/var/lib/lightningos-privileged/apps"
	defaultLNDDataRoot        = "/data/lnd"
	dockerPath                = "/usr/bin/docker"
	dockerComposePath         = "/usr/bin/docker-compose"
	ufwPath                   = "/usr/sbin/ufw"
	btcpayPostgresReadyTries  = 30
	btcpayPostgresRetryDelay  = time.Second
	atomicWriteTempPrefix     = ".lightningos-write-"
	atomicWriteTempMaxAge     = time.Minute
)

type ComposeAppManager struct {
	Runner                CommandRunner
	AppsRoot              string
	AppsDataRoot          string
	PrivilegedAppsRoot    string
	LNDDataRoot           string
	LNDConfigPath         string
	TempRoot              string
	ElectrsRPCProbe       electrsRPCProbeFunc
	BitcoinMigrationProbe func(context.Context, string) error
	lnbitsRevocationRPC   lnbitsRevocationRPC
	lndgRevocationRPC     lnbitsRevocationRPC
}

type composeAppSnapshot struct {
	root        string
	composePath string
	envPath     string
}

type roboSatsValidatedFiles struct {
	composeRaw             []byte
	caddyfileRaw           []byte
	certificateRaw         []byte
	privateKeyRaw          []byte
	upstreamCertificateRaw []byte
	upstreamPrivateKeyRaw  []byte
}

type btcpayValidatedFiles struct {
	composeRaw         []byte
	envRaw             []byte
	dbInitRaw          []byte
	certificateRaw     []byte
	macaroonRaw        []byte
	joinBitcoinNetwork bool
	useTorProxy        bool
}

var dockerCPUPercentPattern = regexp.MustCompile(`^([0-9]+(?:[.,][0-9]+)?)[[:space:]]*%$`)

func NewComposeAppManager(runner CommandRunner) *ComposeAppManager {
	return &ComposeAppManager{Runner: runner, AppsRoot: defaultAppsRoot, PrivilegedAppsRoot: defaultPrivilegedAppsRoot}
}

// The broker operation lock serializes this check with App Store lifecycle
// operations. An absent UI installation flag alone is not sufficient authority.
func (manager *ComposeAppManager) requireBitcoinCoreUninstalledForStorageRebind(ctx context.Context) error {
	if manager == nil || manager.Runner == nil {
		return errBitcoinStorageRebindBlocked
	}
	sourceRoot, executionRoot := manager.AppsRoot, manager.PrivilegedAppsRoot
	if sourceRoot == "" {
		sourceRoot = defaultAppsRoot
	}
	if executionRoot == "" {
		executionRoot = defaultPrivilegedAppsRoot
	}
	for _, root := range []string{sourceRoot, executionRoot} {
		path := filepath.Join(root, appmanifest.BitcoinCoreID, appmanifest.BitcoinCoreComposeFile)
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return errBitcoinStorageRebindBlocked
		}
	}
	containers, err := manager.Runner.Run(ctx, dockerPath, "ps", "--all",
		"--filter", "label=com.docker.compose.project="+appmanifest.BitcoinCoreProject,
		"--format", "{{.ID}}")
	if err != nil || strings.TrimSpace(containers) != "" {
		return errBitcoinStorageRebindBlocked
	}
	return nil
}

func (manager *ComposeAppManager) EnsureFirewallAccess(ctx context.Context, appID string, dryRun bool) (AppFirewallState, error) {
	var state AppFirewallState
	if manager == nil || manager.Runner == nil {
		return state, errors.New("compose app manager is unavailable")
	}
	rules := [][2]string{}
	switch appID {
	case appmanifest.FedimintGuardianID:
		rules = [][2]string{
			{strconv.Itoa(appmanifest.FedimintGuardianP2PPort), "tcp"},
			{strconv.Itoa(appmanifest.FedimintGuardianP2PPort), "udp"},
			{strconv.Itoa(appmanifest.FedimintGuardianAPIPort), "udp"},
			{strconv.Itoa(appmanifest.FedimintGuardianUIPort), "tcp"},
		}
	case appmanifest.FedimintGatewayID:
		rules = [][2]string{
			{strconv.Itoa(appmanifest.FedimintGatewayUIPort), "tcp"},
			{strconv.Itoa(appmanifest.FedimintGatewayIrohPort), "udp"},
		}
	default:
		port, err := appmanifest.CatalogExternalTCPPort(appID)
		if err != nil {
			return state, err
		}
		rules = append(rules, [2]string{strconv.Itoa(port), "tcp"})
	}
	if dryRun {
		return AppFirewallState{Status: "validated"}, nil
	}
	statusOut, err := manager.Runner.Run(ctx, ufwPath, "status")
	if err != nil {
		return AppFirewallState{Status: "unavailable"}, nil
	}
	if !strings.Contains(strings.ToLower(statusOut), "status: active") {
		return AppFirewallState{Status: "inactive"}, nil
	}
	for _, rule := range rules {
		if _, err := manager.Runner.Run(ctx, ufwPath, "allow", rule[0]+"/"+rule[1]); err != nil {
			return state, err
		}
	}
	if appID == appmanifest.FedimintGatewayID {
		if err := manager.ensureFedimintGatewayInternalFirewall(ctx); err != nil {
			return state, err
		}
	}
	return AppFirewallState{Status: "active"}, nil
}

func (manager *ComposeAppManager) EnsureDockerRuntime(ctx context.Context, dryRun bool) (DockerRuntimeState, error) {
	var state DockerRuntimeState
	if manager == nil || manager.Runner == nil {
		return state, errors.New("compose app manager is unavailable")
	}
	if dryRun {
		return DockerRuntimeState{Status: "validated"}, nil
	}
	state, err := manager.DockerRuntimeStatus(ctx)
	if err != nil || state.Status == "ready" {
		return state, err
	}
	if state.Status == "failed" {
		return state, errors.New("docker runtime is unavailable")
	}
	if state.Status == "starting" {
		return state, nil
	}
	if _, err := manager.Runner.Run(ctx, systemctlPath, "start", "--no-block", "docker"); err != nil {
		return state, errors.New("docker runtime is unavailable")
	}
	return DockerRuntimeState{Status: "starting"}, nil
}

func (manager *ComposeAppManager) DockerRuntimeStatus(ctx context.Context) (DockerRuntimeState, error) {
	var state DockerRuntimeState
	if manager == nil || manager.Runner == nil {
		return state, errors.New("compose app manager is unavailable")
	}
	if _, err := manager.Runner.Run(ctx, dockerPath, "info"); err == nil {
		if _, _, composeErr := manager.resolveCompose(ctx); composeErr != nil {
			return state, composeErr
		}
		return DockerRuntimeState{Status: "ready"}, nil
	}
	output, err := manager.Runner.Run(ctx, systemctlPath, "is-active", "docker")
	switch strings.TrimSpace(output) {
	case "active", "activating":
		return DockerRuntimeState{Status: "starting"}, nil
	case "inactive":
		return DockerRuntimeState{Status: "stopped"}, nil
	case "failed":
		return DockerRuntimeState{Status: "failed"}, nil
	default:
		if err != nil {
			return DockerRuntimeState{Status: "failed"}, nil
		}
		return state, errors.New("docker runtime state is invalid")
	}
}

func (manager *ComposeAppManager) PrepareImage(ctx context.Context, appID string, variant appmanifest.AppImageVariant, dryRun bool) (AppImageState, error) {
	var state AppImageState
	image, unit, refresh, err := validatedCatalogImage(appID, variant)
	if err != nil {
		return state, err
	}
	if manager == nil || manager.Runner == nil {
		return state, errors.New("compose app manager is unavailable")
	}
	if dryRun {
		return AppImageState{Status: "validated"}, nil
	}
	if appID == appmanifest.BitcoinCoreID {
		return manager.prepareBitcoinCoreImage(ctx, unit)
	}
	if appID == appmanifest.LNDgID && variant == appmanifest.LNDgImageApp {
		return manager.prepareLNDgImage(ctx, unit)
	}
	if appID == appmanifest.ElectrsID {
		return manager.prepareElectrsImage(ctx, unit)
	}
	if refresh {
		state, err = manager.refreshImageStatus(ctx, image, unit)
		if err != nil || state.Status == "preparing" {
			return state, err
		}
		if state.Status == "failed" {
			return state, errors.New("app image preparation previously failed")
		}
		return manager.scheduleImagePull(ctx, image, unit)
	}
	state, err = manager.imageStatus(ctx, image, unit)
	if err != nil || state.Status == "ready" || state.Status == "preparing" {
		return state, err
	}
	if state.Status == "failed" {
		return state, errors.New("app image preparation previously failed")
	}
	return manager.scheduleImagePull(ctx, image, unit)
}

func (manager *ComposeAppManager) scheduleImagePull(ctx context.Context, image string, unit string) (AppImageState, error) {
	args := []string{
		"--quiet",
		"--collect",
		"--unit=" + unit,
		"--property=Type=exec",
		"--property=RuntimeMaxSec=10min",
		dockerPath,
		"pull",
		image,
	}
	if _, err := manager.Runner.Run(ctx, systemdRunPath, args...); err != nil {
		return AppImageState{}, errors.New("app image preparation could not be scheduled")
	}
	return AppImageState{Status: "preparing"}, nil
}

func (manager *ComposeAppManager) ImageStatus(ctx context.Context, appID string, variant appmanifest.AppImageVariant) (AppImageState, error) {
	var state AppImageState
	image, unit, refresh, err := validatedCatalogImage(appID, variant)
	if err != nil {
		return state, err
	}
	if manager == nil || manager.Runner == nil {
		return state, errors.New("compose app manager is unavailable")
	}
	if appID == appmanifest.BitcoinCoreID {
		artifact, artifactErr := appmanifest.BitcoinCoreArtifactForGOARCH(runtime.GOARCH)
		if artifactErr != nil {
			return state, artifactErr
		}
		return manager.bitcoinCoreImageStatus(ctx, artifact, unit)
	}
	if appID == appmanifest.LNDgID && variant == appmanifest.LNDgImageApp {
		return manager.lndgImageStatus(ctx, unit)
	}
	if appID == appmanifest.ElectrsID {
		return manager.electrsImageStatus(ctx, unit)
	}
	if refresh {
		return manager.refreshImageStatus(ctx, image, unit)
	}
	return manager.imageStatus(ctx, image, unit)
}

func (manager *ComposeAppManager) ProbeImage(ctx context.Context, appID string, variant appmanifest.AppImageVariant, dryRun bool) (AppImageProbe, error) {
	var probe AppImageProbe
	if appID != appmanifest.HardwalletID && appID != appmanifest.CPUMinerID && appID != appmanifest.TapdID && appID != appmanifest.PublicPoolID && appID != appmanifest.BarkWalletID && appID != appmanifest.BRLNCommunityID && appID != appmanifest.MempoolID && appID != appmanifest.FedimintGuardianID && appID != appmanifest.FedimintGatewayID {
		return probe, errors.New("app image probe is not allowed")
	}
	image, _, _, err := validatedCatalogImage(appID, variant)
	if err != nil {
		return probe, err
	}
	if manager == nil || manager.Runner == nil {
		return probe, errors.New("compose app manager is unavailable")
	}
	if dryRun {
		return probe, nil
	}
	if _, err := manager.Runner.Run(ctx, dockerPath, "image", "inspect", image); err != nil {
		return probe, errors.New("app image is not available locally")
	}
	if appID == appmanifest.TapdID {
		// The v0.8.0 verifier bundled by upstream has a case mismatch in one
		// signer name. Do not weaken its five-signature quorum here. The image
		// is already selected by its immutable official manifest digest; probe
		// both shipped binaries under a closed runtime and require the exact
		// version strings from that release.
		baseArgs := []string{"run", "--rm", "--pull", "never", "--network", "none",
			"--read-only", "--user", "65534:65534", "--cap-drop", "ALL",
			"--security-opt", "no-new-privileges"}
		tapdArgs := append(append([]string{}, baseArgs...), "--entrypoint", "/bin/tapd", image, "--version")
		tapdOutput, tapdErr := manager.Runner.Run(ctx, dockerPath, tapdArgs...)
		tapcliArgs := append(append([]string{}, baseArgs...), "--entrypoint", "/bin/tapcli", image, "--version")
		tapcliOutput, tapcliErr := manager.Runner.Run(ctx, dockerPath, tapcliArgs...)
		probe.Runnable = tapdErr == nil && tapcliErr == nil &&
			strings.TrimSpace(tapdOutput) == appmanifest.TapdDaemonVersionOutput &&
			strings.TrimSpace(tapcliOutput) == appmanifest.TapdCLIVersionOutput
		return probe, nil
	}
	if appID == appmanifest.PublicPoolID {
		baseArgs := []string{"run", "--rm", "--pull", "never", "--network", "none", "--read-only",
			"--user", "65532:65532", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
		switch variant {
		case appmanifest.PublicPoolImageBackend:
			args := append(append([]string{}, baseArgs...), "--entrypoint", "/usr/local/bin/node",
				image, "--version")
			output, runErr := manager.Runner.Run(ctx, dockerPath, args...)
			probe.Runnable = runErr == nil && strings.TrimSpace(output) == appmanifest.PublicPoolBackendVersionOutput
		case appmanifest.PublicPoolImageUI:
			args := append(append([]string{}, baseArgs...), "--tmpfs",
				"/run/lightningos-bin:rw,exec,nosuid,nodev,size=64m,uid=65532,gid=65532,mode=0700",
				"--entrypoint", "/bin/sh", image, "-c",
				"cp /usr/bin/caddy /run/lightningos-bin/caddy && exec /run/lightningos-bin/caddy version")
			output, runErr := manager.Runner.Run(ctx, dockerPath, args...)
			probe.Runnable = runErr == nil && strings.TrimSpace(output) == appmanifest.PublicPoolUIVersionOutput
		}
		return probe, nil
	}
	if appID == appmanifest.BarkWalletID {
		baseArgs := []string{"run", "--rm", "--pull", "never", "--network", "none", "--read-only",
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
		var args []string
		switch variant {
		case appmanifest.BarkWalletImageWeb:
			args = append(append([]string{}, baseArgs...), "--user", "101:101", "--entrypoint", "/usr/sbin/nginx", image, "-v")
		case appmanifest.BarkWalletImageAPI:
			args = append(append([]string{}, baseArgs...), "--user", "65530:65530", "--entrypoint", "/usr/local/bin/node", image, "--version")
		case appmanifest.BarkWalletImageDaemon:
			checksum, checksumErr := barkWalletDaemonChecksum()
			if checksumErr != nil {
				return probe, checksumErr
			}
			checksumArgs := append(append([]string{}, baseArgs...), "--user", "65531:65531", "--entrypoint", "/usr/bin/sha256sum", image, "/usr/local/bin/barkd")
			checksumOutput, checksumRunErr := manager.Runner.Run(ctx, dockerPath, checksumArgs...)
			if checksumRunErr != nil || strings.TrimSpace(checksumOutput) != checksum+"  /usr/local/bin/barkd" {
				return probe, nil
			}
			args = append(append([]string{}, baseArgs...), "--user", "65531:65531", "--entrypoint", "/usr/local/bin/barkd", image, "--version")
		case appmanifest.BarkWalletImageProxy:
			args = append(append([]string{}, baseArgs...), "--user", "65532:65532", "--tmpfs",
				"/run/lightningos-bin:rw,exec,nosuid,nodev,size=64m,uid=65532,gid=65532,mode=0700",
				"--entrypoint", "/bin/sh", image, "-c",
				"cp /usr/bin/caddy /run/lightningos-bin/caddy && exec /run/lightningos-bin/caddy version")
		}
		output, runErr := manager.Runner.Run(ctx, dockerPath, args...)
		probe.Runnable = runErr == nil && strings.TrimSpace(output) != ""
		if variant == appmanifest.BarkWalletImageDaemon {
			probe.Runnable = probe.Runnable && strings.TrimSpace(output) == appmanifest.BarkWalletDaemonVersionOutput
		}
		return probe, nil
	}
	if appID == appmanifest.HardwalletID {
		args := []string{"run", "--rm", "--pull", "never", "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
		if variant == "app" {
			args = append(args, "--user", "65527:65527", image, "-version")
		} else {
			args = append(args, "--user", "65532:65532", "--tmpfs", "/run/lightningos-bin:rw,exec,nosuid,nodev,size=64m,uid=65532,gid=65532,mode=0700", "--entrypoint", "/bin/sh", image, "-c", "cp /usr/bin/caddy /run/lightningos-bin/caddy && exec /run/lightningos-bin/caddy version")
		}
		output, err := manager.Runner.Run(ctx, dockerPath, args...)
		probe.Runnable = err == nil && strings.TrimSpace(output) != ""
		if variant == "app" {
			probe.Runnable = probe.Runnable && strings.TrimSpace(output) == appmanifest.HardwalletVersionOutput
		}
		return probe, nil
	}
	if appID == appmanifest.BRLNCommunityID {
		baseArgs := []string{"run", "--rm", "--pull", "never", "--network", "none", "--read-only",
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
		var args []string
		switch variant {
		case appmanifest.BRLNCommunityImageWeb:
			args = append(append([]string{}, baseArgs...), "--user", "101:101", "--entrypoint", "/usr/sbin/nginx", image, "-v")
		case appmanifest.BRLNCommunityImageSigner:
			args = append(append([]string{}, baseArgs...), "--user", "65529:65529", "--entrypoint", "/brln-signer", image, "-version")
		case appmanifest.BRLNCommunityImageProxy:
			args = append(append([]string{}, baseArgs...), "--user", "65532:65532", "--tmpfs",
				"/run/lightningos-bin:rw,exec,nosuid,nodev,size=64m,uid=65532,gid=65532,mode=0700",
				"--entrypoint", "/bin/sh", image, "-c",
				"cp /usr/bin/caddy /run/lightningos-bin/caddy && exec /run/lightningos-bin/caddy version")
		}
		output, runErr := manager.Runner.Run(ctx, dockerPath, args...)
		probe.Runnable = runErr == nil && strings.TrimSpace(output) != ""
		if variant == appmanifest.BRLNCommunityImageSigner {
			probe.Runnable = probe.Runnable && strings.TrimSpace(output) == appmanifest.BRLNCommunitySignerVersionOutput
		}
		return probe, nil
	}
	if appID == appmanifest.MempoolID {
		baseArgs := []string{"run", "--rm", "--pull", "never", "--network", "none", "--read-only",
			"--user", "1000:1000", "--cap-drop", "ALL", "--security-opt", "no-new-privileges"}
		var args []string
		var expected string
		switch variant {
		case appmanifest.MempoolImageFrontend:
			args = append(append([]string{}, baseArgs...), "--entrypoint", "/usr/sbin/nginx", image, "-v")
			expected = "nginx/1.27.0"
		case appmanifest.MempoolImageBackend:
			args = append(append([]string{}, baseArgs...), "--entrypoint", "/usr/bin/node", image, "--version")
			expected = "v24.13.0"
		case appmanifest.MempoolImageDatabase:
			for index := range baseArgs {
				if baseArgs[index] == "1000:1000" {
					baseArgs[index] = "999:999"
				}
			}
			args = append(append([]string{}, baseArgs...), "--entrypoint", "/usr/sbin/mariadbd", image, "--version")
			expected = "10.11.18-MariaDB"
		}
		output, runErr := manager.Runner.Run(ctx, dockerPath, args...)
		probe.Runnable = runErr == nil && strings.Contains(strings.TrimSpace(output), expected)
		return probe, nil
	}
	if appID == appmanifest.FedimintGuardianID || appID == appmanifest.FedimintGatewayID {
		args := []string{"run", "--rm", "--pull", "never", "--network", "none", "--read-only",
			"--user", strconv.Itoa(appmanifest.FedimintContainerUID) + ":" + strconv.Itoa(appmanifest.FedimintContainerGID),
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--entrypoint"}
		binary := "fedimintd"
		if appID == appmanifest.FedimintGatewayID {
			binary = "gatewayd"
		}
		args = append(args, binary, image, "--version")
		output, runErr := manager.Runner.Run(ctx, dockerPath, args...)
		probe.Runnable = runErr == nil && strings.Contains(strings.TrimSpace(output), appmanifest.FedimintRelease)
		return probe, nil
	}

	args := []string{"run", "--rm", "--pull", "never", "--network", "none", "--read-only",
		"--user", "65534:65534", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		image, "cpuminer", "--algo", "sha256d", "--benchmark", "--time-limit", "2"}
	_, err = manager.Runner.Run(ctx, dockerPath, args...)
	probe.Runnable = err == nil
	return probe, nil
}

func barkWalletDaemonChecksum() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		return appmanifest.BarkWalletDaemonAMD64BinarySHA256, nil
	case "arm64":
		return appmanifest.BarkWalletDaemonARM64BinarySHA256, nil
	default:
		return "", errors.New("Bark Wallet daemon architecture is not allowed")
	}
}

func (manager *ComposeAppManager) imageStatus(ctx context.Context, image string, unit string) (AppImageState, error) {
	if _, err := manager.Runner.Run(ctx, dockerPath, "image", "inspect", image); err == nil {
		return AppImageState{Status: "ready"}, nil
	}
	output, showErr := manager.Runner.Run(ctx, systemctlPath, "show",
		"--property=LoadState", "--property=ActiveState", "--property=SubState", "--property=Result", "--no-pager", unit)
	values := parseSystemdProperties(output)
	if values["LoadState"] == "not-found" || (showErr != nil && values["LoadState"] == "") {
		return AppImageState{Status: "absent"}, nil
	}
	switch values["ActiveState"] {
	case "active", "activating", "reloading":
		return AppImageState{Status: "preparing"}, nil
	case "failed", "inactive", "deactivating":
		return AppImageState{Status: "failed"}, nil
	default:
		return AppImageState{}, errors.New("app image preparation state is invalid")
	}
}

// refreshImageStatus checks the transient pull unit before the local cache.
// Refresh-on-request catalog images must not report ready merely because an
// older local image with the same closed release tag is already present.
func (manager *ComposeAppManager) refreshImageStatus(ctx context.Context, image string, unit string) (AppImageState, error) {
	output, showErr := manager.Runner.Run(ctx, systemctlPath, "show",
		"--property=LoadState", "--property=ActiveState", "--property=SubState", "--property=Result", "--no-pager", unit)
	values := parseSystemdProperties(output)
	switch values["ActiveState"] {
	case "active", "activating", "reloading":
		return AppImageState{Status: "preparing"}, nil
	case "failed":
		return AppImageState{Status: "failed"}, nil
	case "inactive", "deactivating":
		if result := values["Result"]; result != "" && result != "success" {
			return AppImageState{Status: "failed"}, nil
		}
	}
	if showErr != nil && values["LoadState"] != "" && values["LoadState"] != "not-found" {
		return AppImageState{}, errors.New("app image preparation state is invalid")
	}
	if _, err := manager.Runner.Run(ctx, dockerPath, "image", "inspect", image); err == nil {
		return AppImageState{Status: "ready"}, nil
	}
	return AppImageState{Status: "absent"}, nil
}

func validatedCatalogImage(appID string, variant appmanifest.AppImageVariant) (string, string, bool, error) {
	image, err := appmanifest.CatalogImageForVariant(appID, variant)
	if err != nil {
		return "", "", false, err
	}
	refresh, err := appmanifest.CatalogImageRequiresRefresh(appID, variant)
	if err != nil {
		return "", "", false, err
	}
	units := map[string]map[appmanifest.AppImageVariant]string{
		appmanifest.CPUMinerID: {
			appmanifest.CPUMinerImageBaseline:   "lightningos-cpuminer-image-baseline",
			appmanifest.CPUMinerImageFastPinned: "lightningos-cpuminer-image-fast-pinned",
		},
		appmanifest.RoboSatsID: {
			appmanifest.RoboSatsImageClient: "lightningos-robosats-image-client",
			appmanifest.RoboSatsImageTor:    "lightningos-robosats-image-tor",
			appmanifest.RoboSatsImageProxy:  "lightningos-robosats-image-proxy",
		},
		appmanifest.BitcoinCoreID: {
			appmanifest.BitcoinCoreImageNode: "lightningos-bitcoincore-image-node",
		},
		appmanifest.BTCPayID: {
			appmanifest.BTCPayImageServer:    "lightningos-btcpay-image-server",
			appmanifest.BTCPayImageNbxplorer: "lightningos-btcpay-image-nbxplorer",
			appmanifest.BTCPayImagePostgres:  "lightningos-btcpay-image-postgres",
			appmanifest.BTCPayImageTor:       "lightningos-btcpay-image-tor",
		},
		appmanifest.LNDgID: {
			appmanifest.LNDgImageApp:      "lightningos-lndg-image-app",
			appmanifest.LNDgImagePostgres: "lightningos-lndg-image-postgres",
		},
		appmanifest.LNbitsID: {
			appmanifest.LNbitsImageApp: "lightningos-lnbits-image-app",
		},
		appmanifest.ElectrsID: {
			appmanifest.ElectrsImageApp: "lightningos-electrs-image-app",
		},
		appmanifest.MempoolID: {
			appmanifest.MempoolImageFrontend: "lightningos-mempool-image-frontend",
			appmanifest.MempoolImageBackend:  "lightningos-mempool-image-backend",
			appmanifest.MempoolImageDatabase: "lightningos-mempool-image-database",
		},
		appmanifest.FedimintGuardianID: {
			appmanifest.FedimintImageApp: "lightningos-fedimint-guardian-image-app",
		},
		appmanifest.FedimintGatewayID: {
			appmanifest.FedimintImageApp: "lightningos-fedimint-gateway-image-app",
		},
		appmanifest.TapdID: {
			appmanifest.TapdImageApp: "lightningos-tapd-image-app",
		},
		appmanifest.PublicPoolID: {
			appmanifest.PublicPoolImageBackend: "lightningos-publicpool-image-backend",
			appmanifest.PublicPoolImageUI:      "lightningos-publicpool-image-ui",
		},
		appmanifest.BarkWalletID: {
			appmanifest.BarkWalletImageWeb:    "lightningos-bark-image-web",
			appmanifest.BarkWalletImageAPI:    "lightningos-bark-image-api",
			appmanifest.BarkWalletImageDaemon: "lightningos-bark-image-daemon",
			appmanifest.BarkWalletImageProxy:  "lightningos-bark-image-proxy",
		},
		appmanifest.HardwalletID: {"app": "lightningos-hardwallet-image-app", "proxy": "lightningos-hardwallet-image-proxy"},
		appmanifest.BRLNCommunityID: {
			appmanifest.BRLNCommunityImageWeb:    "lightningos-brlncommunity-image-web",
			appmanifest.BRLNCommunityImageSigner: "lightningos-brlncommunity-image-signer",
			appmanifest.BRLNCommunityImageProxy:  "lightningos-brlncommunity-image-proxy",
		},
	}
	appUnits, ok := units[appID]
	if !ok {
		return "", "", false, errors.New("app image manifest is not allowed")
	}
	unit, ok := appUnits[variant]
	if !ok {
		return "", "", false, errors.New("app image variant is not allowed")
	}
	return image, unit, refresh, nil
}

func parseSystemdProperties(output string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && key != "" {
			values[key] = value
		}
	}
	return values
}

// Lifecycle starts only validated current catalog snapshots. Stop uses verified
// runtime identities independent of the installed image version (Bitcoin keeps
// its storage/migration path). No execution path or argument comes from requests.
func (manager *ComposeAppManager) Lifecycle(ctx context.Context, appID string, action AppLifecycleAction, dryRun bool) error {
	if manager == nil || manager.Runner == nil {
		return errors.New("compose app manager is unavailable")
	}
	manifest, err := appmanifest.ComposeManifestForApp(appID)
	if err != nil {
		return errors.New("app manifest is not allowed")
	}
	if action != AppLifecycleStart && action != AppLifecycleStop && action != AppLifecycleRestart {
		return errors.New("app lifecycle action is not allowed")
	}
	if action == AppLifecycleRestart && manifest.ID != appmanifest.BitcoinCoreID {
		return errors.New("app lifecycle action is not allowed")
	}
	if action == AppLifecycleStop {
		// Bitcoin keeps its storage-enrollment safeguards. Other catalog apps
		// stop their verified existing runtime, independent of version/config.
		if manifest.ID != appmanifest.BitcoinCoreID {
			return stopCatalogApp(ctx, manager.Runner, appID, dryRun)
		}
	}

	var snapshot composeAppSnapshot
	var cleanup func()
	var images []string
	var legacyBitcoin *preparedLegacyBitcoinMigration
	var lnbitsRESTEndpoint string
	switch manifest.ID {
	case appmanifest.CPUMinerID:
		composeRaw, envRaw, err := manager.validatedCPUMinerFiles()
		if err != nil {
			return err
		}
		image, err := appmanifest.CPUMinerImage(envRaw)
		if err != nil {
			return errors.New("app image selection is invalid")
		}
		images = []string{image}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createSnapshot(manifest, composeRaw, envRaw)
		if err != nil {
			return err
		}
	case appmanifest.RoboSatsID:
		files, err := manager.validatedRoboSatsFiles()
		if err != nil {
			return err
		}
		images = appmanifest.RoboSatsImages()
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createRoboSatsSnapshot(manifest, files)
		if err != nil {
			return err
		}
	case appmanifest.BitcoinCoreID:
		requireConfig := action == AppLifecycleStart || action == AppLifecycleRestart
		if requireConfig {
			if err := manager.validateBitcoinCoreLifecycleAttestation(); err != nil {
				return err
			}
		}
		snapshot, cleanup, err = manager.createBitcoinCoreExecutionSnapshot(ctx, dryRun, requireConfig)
		if err != nil {
			return err
		}
		if requireConfig {
			if dryRun {
				return nil
			}
			state, err := manager.ImageStatus(ctx, appmanifest.BitcoinCoreID, appmanifest.BitcoinCoreImageNode)
			if err != nil || state.Status != "ready" {
				return errors.New("verified bitcoin core image is not ready")
			}
			legacyBitcoin, err = manager.prepareLegacyBitcoinMigration(ctx)
			if err != nil {
				return err
			}
			if legacyBitcoin != nil {
				defer legacyBitcoin.cleanup()
			}
		}
		if dryRun {
			return nil
		}
	case appmanifest.BTCPayID:
		files, err := manager.validatedBTCPayFiles()
		if err != nil {
			return err
		}
		images = appmanifest.BTCPayImages(files.useTorProxy)
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createBTCPaySnapshot(files)
		if err != nil {
			return err
		}
	case appmanifest.LNDgID:
		files, err := manager.validatedLNDgFiles()
		if err != nil {
			return err
		}
		images = []string{appmanifest.LNDgImage, appmanifest.LNDgPostgresImage}
		if action == AppLifecycleStart && !dryRun {
			state, imageErr := manager.lndgImageStatus(ctx, "lightningos-lndg-image-app")
			if imageErr != nil || state.Status != "ready" {
				return errors.New("verified LNDg image is not ready")
			}
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createLNDgSnapshot(files)
		if err != nil {
			return err
		}
	case appmanifest.LNbitsID:
		files, err := manager.validatedLNbitsFiles()
		if err != nil {
			return err
		}
		images = []string{appmanifest.LNbitsImage}
		lnbitsRESTEndpoint = files.restEndpoint
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createLNbitsSnapshot(files)
		if err != nil {
			return err
		}
	case appmanifest.ElectrsID:
		files, err := manager.validatedElectrsFiles()
		if err != nil {
			return err
		}
		if action == AppLifecycleStart {
			if dryRun {
				return nil
			}
			if err := manager.validateElectrsBitcoin(ctx, files.runtime, files.cookieRaw); err != nil {
				return err
			}
			state, err := manager.electrsImageStatus(ctx, "lightningos-electrs-image-app")
			if err != nil || state.Status != "ready" {
				return errors.New("verified Electrs image is not ready")
			}
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createElectrsSnapshot(files)
		if err != nil {
			return err
		}
	case appmanifest.MempoolID:
		files, err := manager.validatedMempoolFiles()
		if err != nil {
			return err
		}
		images = []string{appmanifest.MempoolFrontendImage, appmanifest.MempoolBackendImage, appmanifest.MempoolDatabaseImage}
		if action == AppLifecycleStart && !dryRun {
			if err := manager.validateMempoolDependencies(ctx, files.runtime); err != nil {
				return err
			}
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createMempoolSnapshot(files)
		if err != nil {
			return err
		}
	case appmanifest.FedimintGuardianID, appmanifest.FedimintGatewayID:
		files, err := manager.validatedFedimintFiles(manifest.ID)
		if err != nil {
			return err
		}
		image, err := appmanifest.FedimintImageForApp(manifest.ID, appmanifest.FedimintImageApp)
		if err != nil {
			return err
		}
		images = []string{image}
		if action == AppLifecycleStart && !dryRun {
			state, imageErr := manager.ImageStatus(ctx, manifest.ID, appmanifest.FedimintImageApp)
			if imageErr != nil || state.Status != "ready" {
				return errors.New("verified Fedimint image is not ready")
			}
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createFedimintSnapshot(manifest.ID, files)
		if err != nil {
			return err
		}
	default:
		return errors.New("app manifest is not allowed")
	}
	defer cleanup()

	if action == AppLifecycleStart {
		for _, image := range images {
			if _, err := manager.Runner.Run(ctx, dockerPath, "image", "inspect", image); err != nil {
				return errors.New("app image is not available locally")
			}
		}
	}

	commandPath, prefix, err := manager.resolveCompose(ctx)
	if err != nil {
		return err
	}
	args := append([]string(nil), prefix...)
	if snapshot.envPath != "" {
		args = append(args, "--env-file", snapshot.envPath)
	}
	args = append(args,
		"--project-name", manifest.Project,
		"--project-directory", snapshot.root,
		"-f", snapshot.composePath,
	)
	executionArgs := append([]string(nil), args...)
	if legacyBitcoin != nil && legacyBitcoin.network.ReplaceNetwork {
		// Docker Compose cannot change IPAM on an existing named network. The
		// preflight has already proved that only the legacy Bitcoin container is
		// attached and captured a rollback image plus the original IPAM. Remove
		// that single-service project before creating the hardened network.
		cutoverArgs := append(legacyBitcoin.rollbackComposeArgs(prefix, manifest),
			"down", "--remove-orphans", "--timeout", strconv.Itoa(manifest.StopTimeoutSeconds),
		)
		if _, err := manager.Runner.Run(ctx, commandPath, cutoverArgs...); err != nil {
			return manager.rollbackLegacyBitcoinMigration(ctx, commandPath, prefix, executionArgs, manifest, legacyBitcoin, errBitcoinLegacyNetworkCutover)
		}
		remaining, err := manager.Runner.Run(ctx, dockerPath,
			"network", "ls", "--filter", "name=^"+appmanifest.BitcoinCoreNetwork+"$", "--format", "{{.Name}}",
		)
		if err != nil || strings.TrimSpace(remaining) != "" {
			return manager.rollbackLegacyBitcoinMigration(ctx, commandPath, prefix, executionArgs, manifest, legacyBitcoin, errBitcoinLegacyNetworkRemoval)
		}
	}
	switch action {
	case AppLifecycleStart:
		if manifest.ID == appmanifest.BTCPayID {
			databaseArgs := append(append([]string(nil), args...), "up", "-d", "btcpay-db")
			if _, err := manager.Runner.Run(ctx, commandPath, databaseArgs...); err != nil {
				return errors.New("app database start command failed")
			}
			if err := manager.ensureBTCPayNbxplorerDatabase(ctx, commandPath, args); err != nil {
				return err
			}
		}
		if manifest.ID == appmanifest.LNDgID {
			appsDataRoot := manager.AppsDataRoot
			if appsDataRoot == "" {
				appsDataRoot = defaultAppsDataRoot
			}
			if err := prepareLNDgWritableData(filepath.Join(appsDataRoot, appmanifest.LNDgID, "data")); err != nil {
				return errors.New("LNDg writable data preparation failed")
			}
			databaseArgs := append(append([]string(nil), args...), "up", "-d", appmanifest.LNDgDatabaseService)
			if _, err := manager.Runner.Run(ctx, commandPath, databaseArgs...); err != nil {
				return errors.New("LNDg database start command failed")
			}
			if err := manager.waitAndSyncLNDgDatabase(ctx, commandPath, args); err != nil {
				return err
			}
			if err := manager.ensureLNDgHostAccess(ctx); err != nil {
				return err
			}
			if err := manager.refreshLNDgSnapshotCertificate(snapshot.root); err != nil {
				return err
			}
		}
		if manifest.ID == appmanifest.LNbitsID {
			appsDataRoot := manager.AppsDataRoot
			if appsDataRoot == "" {
				appsDataRoot = defaultAppsDataRoot
			}
			if err := prepareLNbitsWritableData(filepath.Join(appsDataRoot, appmanifest.LNbitsID, "data")); err != nil {
				return errors.New("LNbits writable data preparation failed")
			}
			if err := manager.migrateLNbitsLegacySettings(ctx, lnbitsRESTEndpoint); err != nil {
				return err
			}
		}
		if manifest.ID == appmanifest.FedimintGuardianID || manifest.ID == appmanifest.FedimintGatewayID {
			if err := manager.migrateLegacyFedimint(ctx, manifest.ID); err != nil {
				return err
			}
			if err := manager.prepareFedimintDataForStart(ctx, manifest.ID); err != nil {
				return err
			}
		}
		if manifest.ID == appmanifest.FedimintGatewayID {
			createArgs := append(append([]string(nil), args...), "create")
			if _, err := manager.Runner.Run(ctx, commandPath, createArgs...); err != nil {
				return errors.New("Fedimint Gateway container preparation failed")
			}
			if err := manager.ensureFedimintGatewayHostAccess(ctx); err != nil {
				return err
			}
			if err := manager.ensureFedimintGatewayInternalFirewall(ctx); err != nil {
				return err
			}
			if err := manager.refreshFedimintGatewaySnapshotCertificate(snapshot.root); err != nil {
				return err
			}
		}
		args = append(args, "up", "-d")
	case AppLifecycleStop:
		args = append(args, "stop", "--timeout", strconv.Itoa(manifest.StopTimeoutSeconds))
	case AppLifecycleRestart:
		if manifest.ID == appmanifest.BitcoinCoreID {
			if err := stopCatalogApp(ctx, manager.Runner, manifest.ID, false); err != nil {
				return err
			}
			// A plain `compose restart` keeps the legacy container image and
			// declaration. Recreate the single service so upgrades actually cut
			// over to the broker-attested Bitcoin Core image and storage guard.
			args = append(args, "up", "-d", "--force-recreate", "--no-deps", manifest.PrimaryService)
		} else {
			args = append(args, "restart", "--timeout", strconv.Itoa(manifest.StopTimeoutSeconds), manifest.PrimaryService)
		}
	}
	if _, err := manager.Runner.Run(ctx, commandPath, args...); err != nil {
		if legacyBitcoin != nil {
			return manager.rollbackLegacyBitcoinMigration(ctx, commandPath, prefix, executionArgs, manifest, legacyBitcoin, errBitcoinLegacyStart)
		}
		return errors.New("app lifecycle command failed")
	}
	if legacyBitcoin != nil {
		containerID, lookupErr := manager.catalogRunningContainerID(ctx, manifest)
		if lookupErr != nil || containerID == "" {
			return manager.rollbackLegacyBitcoinMigration(ctx, commandPath, prefix, executionArgs, manifest, legacyBitcoin, errBitcoinLegacyRuntimeUnavailable)
		}
		currentRuntime, found, inspectErr := manager.inspectBitcoinCoreCatalogRuntime(ctx)
		if inspectErr != nil || !found || currentRuntime.ContainerID != containerID || currentRuntime.ImageRef != appmanifest.BitcoinCoreImage {
			return manager.rollbackLegacyBitcoinMigration(ctx, commandPath, prefix, executionArgs, manifest, legacyBitcoin, errBitcoinLegacyRuntimeIdentity)
		}
		probe := manager.BitcoinMigrationProbe
		if probe == nil {
			probe = manager.probeMigratedBitcoinCore
		}
		if probeErr := probe(ctx, containerID); probeErr != nil {
			return manager.rollbackLegacyBitcoinMigration(ctx, commandPath, prefix, executionArgs, manifest, legacyBitcoin, probeErr)
		}
		_, _ = manager.Runner.Run(ctx, dockerPath, "image", "rm", bitcoinCoreLegacyRollbackImage)
	}
	if manifest.ID == appmanifest.BitcoinCoreID && action != AppLifecycleStop && legacyBitcoin == nil {
		probe := manager.BitcoinMigrationProbe
		if probe == nil {
			probe = manager.probeMigratedBitcoinCore
		}
		containerID, err := manager.catalogRunningContainerID(ctx, manifest)
		if err != nil || containerID == "" {
			return errors.New("Bitcoin Core started but its running container could not be verified; retry Start after checking its status")
		}
		if err := probe(ctx, containerID); err != nil {
			return err
		}
	}
	return nil
}

// Remove validates and snapshots the catalog manifest before executing a
// fixed Compose down action. The manager remains responsible for deleting its
// own unprivileged app files only after this method succeeds.
func (manager *ComposeAppManager) Remove(ctx context.Context, appID string, dryRun bool) error {
	if manager == nil || manager.Runner == nil {
		return errors.New("compose app manager is unavailable")
	}
	var lndgRemoval *lndgCredentialRemoval
	if appID == appmanifest.LNDgID {
		var err error
		lndgRemoval, err = manager.prepareLNDgCredentialRemoval(ctx)
		if err != nil {
			return err
		}
		if _, err := os.Lstat(lndgRemoval.path); os.IsNotExist(err) {
			// Retry after a completed broker removal but interrupted Manager cleanup.
			root := filepath.Join(filepath.Dir(lndgRemoval.receiptPath), appmanifest.LNDgID)
			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				return errors.New("LNDg removal snapshot still exists")
			}
			output, err := manager.Runner.Run(ctx, dockerPath, "ps", "-aq", "--filter", "label=com.docker.compose.project=lndg")
			if err != nil || strings.TrimSpace(output) != "" {
				return errors.New("LNDg removal still has containers")
			}
			return nil
		}
	}
	if appID == appmanifest.ElectrsID {
		root := filepath.Join(defaultPrivilegedAppsRoot, appmanifest.HardwalletID)
		if err := hardwalletAllowsElectrsRemoval(ctx, manager.Runner, root); err != nil {
			return err
		}
	}
	manifest, err := appmanifest.ComposeManifestForApp(appID)
	if err != nil {
		return errors.New("app manifest is not allowed")
	}

	var snapshot composeAppSnapshot
	var cleanup func()
	removePersistentSnapshot := false
	switch appID {
	case appmanifest.CPUMinerID:
		composeRaw, envRaw, err := manager.validatedCPUMinerFiles()
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createSnapshot(manifest, composeRaw, envRaw)
		if err != nil {
			return err
		}
	case appmanifest.RoboSatsID:
		files, err := manager.validatedRoboSatsFiles()
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createRoboSatsSnapshot(manifest, files)
		if err != nil {
			return err
		}
		removePersistentSnapshot = true
	case appmanifest.FedimintGuardianID, appmanifest.FedimintGatewayID:
		files, err := manager.validatedFedimintFiles(appID)
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createFedimintSnapshot(appID, files)
		if err != nil {
			return err
		}
		removePersistentSnapshot = true
	case appmanifest.BitcoinCoreID:
		snapshot, cleanup, err = manager.createBitcoinCoreExecutionSnapshot(ctx, dryRun, false)
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		removePersistentSnapshot = true
	case appmanifest.BTCPayID:
		files, err := manager.validatedBTCPayFiles()
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createBTCPaySnapshot(files)
		if err != nil {
			return err
		}
		removePersistentSnapshot = true
	case appmanifest.LNDgID:
		files, err := manager.validatedLNDgFiles()
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createLNDgSnapshot(files)
		if err != nil {
			return err
		}
		removePersistentSnapshot = true
	case appmanifest.LNbitsID:
		files, err := manager.validatedLNbitsFiles()
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createLNbitsSnapshot(files)
		if err != nil {
			return err
		}
		removePersistentSnapshot = true
	case appmanifest.ElectrsID:
		files, err := manager.validatedElectrsFiles()
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createElectrsSnapshot(files)
		if err != nil {
			return err
		}
		removePersistentSnapshot = true
	case appmanifest.MempoolID:
		files, err := manager.validatedMempoolFiles()
		if err != nil {
			return err
		}
		if dryRun {
			return nil
		}
		snapshot, cleanup, err = manager.createMempoolSnapshot(files)
		if err != nil {
			return err
		}
		removePersistentSnapshot = true
	default:
		return errors.New("app manifest is not allowed")
	}
	defer cleanup()

	commandPath, prefix, err := manager.resolveCompose(ctx)
	if err != nil {
		return err
	}
	args := append([]string(nil), prefix...)
	if snapshot.envPath != "" {
		args = append(args, "--env-file", snapshot.envPath)
	}
	args = append(args,
		"--project-name", manifest.Project,
		"--project-directory", snapshot.root,
		"-f", snapshot.composePath,
		"down", "--remove-orphans", "--timeout", strconv.Itoa(manifest.StopTimeoutSeconds),
	)
	if manifest.RemoveVolumes {
		args = append(args, "--volumes")
	}
	if _, err := manager.Runner.Run(ctx, commandPath, args...); err != nil {
		return errors.New("app remove command failed")
	}
	if lndgRemoval != nil {
		if err := lndgRemoval.revoke(ctx); err != nil {
			return err
		}
	}
	if removePersistentSnapshot && appID == appmanifest.RoboSatsID {
		if err := manager.removeRoboSatsExecutionSnapshot(snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
	} else if removePersistentSnapshot && appID == appmanifest.BitcoinCoreID {
		if err := manager.removeBitcoinCoreExecutionSnapshot(snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
	} else if removePersistentSnapshot && appID == appmanifest.BTCPayID {
		if err := manager.removeBTCPayExecutionSnapshot(snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
	} else if removePersistentSnapshot && appID == appmanifest.LNDgID {
		if err := manager.removeLNDgExecutionSnapshot(snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
		if err := lndgRemoval.discardRevokedFile(); err != nil {
			return err
		}
	} else if removePersistentSnapshot && appID == appmanifest.LNbitsID {
		if err := manager.removeLNbitsExecutionSnapshot(snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
	} else if removePersistentSnapshot && appID == appmanifest.ElectrsID {
		if err := manager.removeElectrsExecutionSnapshot(snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
	} else if removePersistentSnapshot && appID == appmanifest.MempoolID {
		if err := manager.removeMempoolExecutionSnapshot(snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
	} else if removePersistentSnapshot && (appID == appmanifest.FedimintGuardianID || appID == appmanifest.FedimintGatewayID) {
		if err := manager.removeFedimintExecutionSnapshot(appID, snapshot.root); err != nil {
			return errors.New("failed to remove app execution snapshot")
		}
		appsDataRoot := manager.AppsDataRoot
		if appsDataRoot == "" {
			appsDataRoot = defaultAppsDataRoot
		}
		dataRoot := filepath.Join(filepath.Clean(appsDataRoot), appID)
		if validateRegularDirectory(dataRoot) == nil {
			if err := os.RemoveAll(dataRoot); err != nil {
				return errors.New("failed to remove Fedimint data")
			}
		}
	}
	return nil
}

func (manager *ComposeAppManager) removeBTCPayExecutionSnapshot(snapshotRoot string) error {
	privilegedAppsRoot := manager.PrivilegedAppsRoot
	if privilegedAppsRoot == "" {
		privilegedAppsRoot = defaultPrivilegedAppsRoot
	}
	expectedRoot := filepath.Join(filepath.Clean(privilegedAppsRoot), appmanifest.BTCPayID)
	if filepath.Clean(snapshotRoot) != expectedRoot {
		return errors.New("invalid app execution snapshot")
	}
	if err := validateRegularDirectory(expectedRoot); err != nil {
		return errors.New("invalid app execution snapshot")
	}
	return os.RemoveAll(expectedRoot)
}

func (manager *ComposeAppManager) removeRoboSatsExecutionSnapshot(snapshotRoot string) error {
	privilegedAppsRoot := manager.PrivilegedAppsRoot
	if privilegedAppsRoot == "" {
		privilegedAppsRoot = defaultPrivilegedAppsRoot
	}
	expectedRoot := filepath.Join(filepath.Clean(privilegedAppsRoot), appmanifest.RoboSatsID)
	if filepath.Clean(snapshotRoot) != expectedRoot {
		return errors.New("invalid app execution snapshot")
	}
	if err := validateRegularDirectory(expectedRoot); err != nil {
		return errors.New("invalid app execution snapshot")
	}
	return os.RemoveAll(expectedRoot)
}

func (manager *ComposeAppManager) Inspect(ctx context.Context, appID string) (AppInspection, error) {
	var inspection AppInspection
	if manager == nil || manager.Runner == nil {
		return inspection, errors.New("compose app manager is unavailable")
	}
	manifest, err := appmanifest.ComposeManifestForApp(appID)
	if err != nil {
		return inspection, errors.New("app manifest is not allowed")
	}

	// Status is read-only Docker telemetry, not permission to execute an old
	// declaration. Image/catalog drift must not hide Stop in the App Store.
	switch manifest.ID {
	case appmanifest.CPUMinerID:
		return manager.inspectCatalogRuntime(ctx, manifest, true)
	case appmanifest.RoboSatsID, appmanifest.BTCPayID, appmanifest.LNDgID,
		appmanifest.ElectrsID, appmanifest.MempoolID,
		appmanifest.FedimintGuardianID, appmanifest.FedimintGatewayID:
		return manager.inspectCatalogRuntime(ctx, manifest, false)
	case appmanifest.LNbitsID:
		// Retain certificate refresh for a valid current installation, without
		// treating a stale declaration as a runtime status failure.
		if files, err := manager.validatedLNbitsFiles(); err == nil {
			if err := manager.refreshLNbitsSnapshotCertificate(files.certificateRaw); err != nil {
				return inspection, err
			}
		}
		return manager.inspectCatalogRuntime(ctx, manifest, false)
	case appmanifest.BitcoinCoreID:
		runtime, found, runtimeErr := manager.inspectBitcoinCoreCatalogRuntime(ctx)
		if runtimeErr == nil && found && (runtime.ImageRef == appmanifest.BitcoinCoreImage || isPreviousManagedBitcoinCoreImage(runtime.ImageRef)) {
			if err := checkBitcoinStoreRPCBindings(runtime); err != nil {
				status := "stopped"
				if runtime.Running {
					status = "running"
				}
				return AppInspection{Status: status, BitcoinMigrationBlocker: "bitcoin_legacy_ports"}, nil
			}
		}
		if runtimeErr == nil && found && runtime.ImageRef != appmanifest.BitcoinCoreImage {
			status := "stopped"
			if runtime.Running {
				status = "running"
			}
			if isPreviousManagedBitcoinCoreImage(runtime.ImageRef) {
				return AppInspection{Status: status}, nil
			}
			return AppInspection{Status: status, LegacyMigrationRequired: true, BitcoinMigrationBlocker: manager.bitcoinMigrationBlocker(ctx, runtime)}, nil
		}
		snapshot, cleanup, err := manager.createBitcoinCoreInspectionSnapshot(ctx)
		if err != nil {
			if runtimeErr == nil && found && runtime.ImageRef == appmanifest.BitcoinCoreImage {
				status := "stopped"
				if runtime.Running {
					status = "running"
				}
				return AppInspection{Status: status}, nil
			}
			return inspection, err
		}
		defer cleanup()
		return manager.inspectComposeSnapshot(ctx, manifest, snapshot, false)
	default:
		return inspection, errors.New("app manifest is not allowed")
	}
}

func (manager *ComposeAppManager) inspectComposeSnapshot(ctx context.Context, manifest appmanifest.ComposeManifest, snapshot composeAppSnapshot, includeCPU bool) (AppInspection, error) {
	var inspection AppInspection
	commandPath, prefix, err := manager.resolveCompose(ctx)
	if err != nil {
		return inspection, err
	}
	baseArgs := append([]string(nil), prefix...)
	if snapshot.envPath != "" {
		baseArgs = append(baseArgs, "--env-file", snapshot.envPath)
	}
	baseArgs = append(baseArgs,
		"--project-name", manifest.Project,
		"--project-directory", snapshot.root,
		"-f", snapshot.composePath,
	)
	output, err := manager.Runner.Run(ctx, commandPath, append(append([]string(nil), baseArgs...), "ps", "--services", "--filter", "status=running")...)
	if err != nil {
		return inspection, errors.New("app status command failed")
	}
	inspection.Status = "stopped"
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == manifest.PrimaryService {
			inspection.Status = "running"
			break
		}
	}
	if inspection.Status != "running" {
		return inspection, nil
	}
	if !includeCPU {
		return inspection, nil
	}

	output, err = manager.Runner.Run(ctx, commandPath, append(append([]string(nil), baseArgs...), "ps", "-q", manifest.PrimaryService)...)
	if err != nil {
		return inspection, errors.New("app container lookup failed")
	}
	containerID := parseDockerContainerID(output)
	if containerID == "" {
		return inspection, errors.New("app container lookup returned an invalid ID")
	}
	output, err = manager.Runner.Run(ctx, dockerPath, "stats", "--no-stream", "--format", "{{.CPUPerc}}", containerID)
	if err == nil {
		inspection.CPUPercentRaw = parseDockerCPUPercent(output)
	}
	return inspection, nil
}

// inspectCatalogRuntime never reads or executes a manager-owned Compose file.
// It derives both labels from the closed app catalog and uses Docker only for
// read-only telemetry. Start remains restricted to validated catalog snapshots.
func (manager *ComposeAppManager) catalogRunningContainerID(ctx context.Context, manifest appmanifest.ComposeManifest) (string, error) {
	output, err := manager.Runner.Run(ctx, dockerPath,
		"ps",
		"--no-trunc",
		"--filter", "label=com.docker.compose.project="+manifest.Project,
		"--filter", "label=com.docker.compose.service="+manifest.PrimaryService,
		"--format", "{{.ID}}",
	)
	if err != nil {
		return "", errors.New("app status command failed")
	}
	containerID := ""
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parsed := parseDockerContainerID(line)
		if parsed == "" || containerID != "" {
			return "", errors.New("app status returned invalid container IDs")
		}
		containerID = parsed
	}
	return containerID, nil
}

func (manager *ComposeAppManager) inspectCatalogRuntime(ctx context.Context, manifest appmanifest.ComposeManifest, includeCPU bool) (AppInspection, error) {
	containerID, err := manager.catalogRunningContainerID(ctx, manifest)
	if err != nil {
		return AppInspection{}, err
	}
	inspection := AppInspection{Status: "stopped"}
	if containerID != "" {
		inspection.Status = "running"
	}
	if !includeCPU || containerID == "" {
		return inspection, nil
	}
	output, err := manager.Runner.Run(ctx, dockerPath, "stats", "--no-stream", "--format", "{{.CPUPerc}}", containerID)
	if err == nil {
		inspection.CPUPercentRaw = parseDockerCPUPercent(output)
	}
	return inspection, nil
}

type catalogDeclarationFile struct {
	name  string
	max   int64
	modes []os.FileMode
}

// hasSafeCatalogDeclarationShape recognizes an installed manager-owned app
// declaration without trusting or executing its contents. This allows status
// inspection through catalog-fixed Docker labels after an application upgrade
// changes a Compose document, image pin, or static entrypoint. Mutating
// lifecycle operations still require the current closed catalog declaration.
func (manager *ComposeAppManager) hasSafeCatalogDeclarationShape(manifest appmanifest.ComposeManifest, files []catalogDeclarationFile) bool {
	appsRoot := manager.AppsRoot
	if appsRoot == "" {
		appsRoot = defaultAppsRoot
	}
	appRoot := filepath.Join(appsRoot, manifest.ID)
	allowed := make(map[string]bool, len(files))
	for _, file := range files {
		allowed[file.name] = true
	}
	if validateRegularDirectory(appRoot) != nil || validateSnapshotDirectoryEntries(appRoot, allowed) != nil {
		return false
	}
	for _, file := range files {
		info, err := os.Lstat(filepath.Join(appRoot, file.name))
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > file.max {
			return false
		}
		modeReady := false
		for _, mode := range file.modes {
			if legacyManagerFileModeReady(info, mode) {
				modeReady = true
				break
			}
		}
		if !modeReady {
			return false
		}
	}
	return true
}

func (manager *ComposeAppManager) validatedCPUMinerFiles() ([]byte, []byte, error) {
	appsRoot := manager.AppsRoot
	if appsRoot == "" {
		appsRoot = defaultAppsRoot
	}
	appRoot := filepath.Join(appsRoot, appmanifest.CPUMinerID)
	composeRaw, err := readRegularFile(filepath.Join(appRoot, appmanifest.CPUMinerComposeFile), 64*1024)
	if err != nil {
		return nil, nil, errors.New("app compose manifest is unavailable")
	}
	if !bytes.Equal(composeRaw, []byte(appmanifest.CPUMinerCompose())) {
		return nil, nil, catalogMismatchError("app compose manifest does not match the catalog")
	}
	envRaw, err := readRegularFile(filepath.Join(appRoot, appmanifest.CPUMinerEnvFile), 16*1024)
	if err != nil {
		return nil, nil, errors.New("app environment is unavailable")
	}
	if err := appmanifest.ValidateCPUMinerEnv(envRaw); err != nil {
		return nil, nil, catalogMismatchError("app environment does not match the catalog")
	}
	return composeRaw, envRaw, nil
}

// Legacy 0.5.2 CPU miner installs contain exactly the manager-owned Compose
// and environment declarations. Their contents are not trusted for status;
// this check only gates the catalog-fixed, read-only Docker query above.
func (manager *ComposeAppManager) hasLegacyCPUMinerDeclaration(manifest appmanifest.ComposeManifest) bool {
	appsRoot := manager.AppsRoot
	if appsRoot == "" {
		appsRoot = defaultAppsRoot
	}
	appRoot := filepath.Join(appsRoot, manifest.ID)
	allowed := map[string]bool{manifest.ComposeFile: true, manifest.EnvFile: true}
	if validateRegularDirectory(appRoot) != nil || validateSnapshotDirectoryEntries(appRoot, allowed) != nil {
		return false
	}
	checks := []struct {
		name string
		max  int64
		mode os.FileMode
	}{
		{name: manifest.ComposeFile, max: 64 * 1024, mode: 0640},
		{name: manifest.EnvFile, max: 16 * 1024, mode: 0600},
	}
	for _, check := range checks {
		info, err := os.Lstat(filepath.Join(appRoot, check.name))
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > check.max || !legacyManagerFileModeReady(info, check.mode) {
			return false
		}
	}
	composeRaw, err := readRegularFile(filepath.Join(appRoot, manifest.ComposeFile), 64*1024)
	if err != nil || !bytes.Equal(composeRaw, []byte(legacyCPUMinerCompose())) {
		return false
	}
	envRaw, err := readRegularFile(filepath.Join(appRoot, manifest.EnvFile), 16*1024)
	return err == nil && appmanifest.ValidateLegacyCPUMinerEnv(envRaw) == nil
}

func legacyCPUMinerCompose() string {
	return `services:
  cpuminer:
    image: ${CPUMINER_IMAGE}
    restart: unless-stopped
    extra_hosts:
      - "host.docker.internal:host-gateway"
    ports:
      - "127.0.0.1:4048:4048"
    cpus: "${THREADS}"
    cpu_shares: 128
    command:
      - "cpuminer"
      - "--algo"
      - "sha256d"
      - "--url"
      - "stratum+tcp://${STRATUM_HOST}:${STRATUM_PORT}"
      - "--user"
      - "${MINING_ADDRESS}.${WORKER_NAME}"
      - "--pass"
      - "x"
      - "--threads"
      - "${THREADS}"
      - "--api-bind"
      - "0.0.0.0:4048"
`
}

func (manager *ComposeAppManager) validatedRoboSatsFiles() (roboSatsValidatedFiles, error) {
	var files roboSatsValidatedFiles
	appsRoot := manager.AppsRoot
	if appsRoot == "" {
		appsRoot = defaultAppsRoot
	}
	appRoot := filepath.Join(appsRoot, appmanifest.RoboSatsID)
	tlsDir := filepath.Join(appRoot, appmanifest.RoboSatsTLSDir)
	if err := validateRegularDirectory(appRoot); err != nil {
		return files, errors.New("app directory is unavailable")
	}
	fail := func(message string) (roboSatsValidatedFiles, error) {
		return roboSatsValidatedFiles{}, errors.New(message)
	}
	if err := validateRegularDirectory(tlsDir); err != nil {
		return fail("app TLS directory is unavailable")
	}

	composePath := filepath.Join(appRoot, appmanifest.RoboSatsComposeFile)
	caddyfilePath := filepath.Join(appRoot, appmanifest.RoboSatsCaddyfileFile)
	composeRaw, err := readRegularFile(composePath, 64*1024)
	if err != nil {
		return fail("app compose manifest is unavailable")
	}
	expectedCompose := appmanifest.RoboSatsCompose(caddyfilePath, tlsDir)
	if !bytes.Equal(composeRaw, []byte(expectedCompose)) {
		return roboSatsValidatedFiles{}, catalogMismatchError("app compose manifest does not match the catalog")
	}
	caddyfileRaw, err := readRegularFile(caddyfilePath, 16*1024)
	if err != nil {
		return fail("app proxy configuration is unavailable")
	}
	if !bytes.Equal(caddyfileRaw, []byte(appmanifest.RoboSatsCaddyfile())) {
		return roboSatsValidatedFiles{}, catalogMismatchError("app proxy configuration does not match the catalog")
	}
	certificateRaw, err := readRegularFile(filepath.Join(tlsDir, "server.crt"), 64*1024)
	if err != nil {
		return fail("app TLS certificate is unavailable")
	}
	privateKeyRaw, err := readRegularFile(filepath.Join(tlsDir, "server.key"), 64*1024)
	if err != nil {
		return fail("app TLS private key is unavailable")
	}
	if err := validateTLSKeyPair(certificateRaw, privateKeyRaw); err != nil {
		return fail("app TLS key pair is invalid")
	}
	upstreamDir := filepath.Join(tlsDir, appmanifest.RoboSatsUpstreamTLSDir)
	if err := validateRegularDirectory(upstreamDir); err != nil {
		return fail("app upstream TLS directory is unavailable")
	}
	upstreamCert, err := readRegularFile(filepath.Join(upstreamDir, "server.crt"), 64*1024)
	if err != nil {
		return fail("app upstream TLS certificate is unavailable")
	}
	upstreamKey, err := readRegularFile(filepath.Join(upstreamDir, "server.key"), 64*1024)
	if err != nil || validateTLSKeyPair(upstreamCert, upstreamKey) != nil {
		return fail("app upstream TLS key pair is invalid")
	}
	files.composeRaw = composeRaw
	files.caddyfileRaw = caddyfileRaw
	files.certificateRaw = certificateRaw
	files.privateKeyRaw = privateKeyRaw
	files.upstreamCertificateRaw = upstreamCert
	files.upstreamPrivateKeyRaw = upstreamKey
	return files, nil
}

// validatedBTCPayFiles accepts only the manager's closed catalog output and
// proves that the LND material is the dedicated BTCPay credential rather than
// the native node's admin macaroon. Secret bytes are never included in errors.
func (manager *ComposeAppManager) validatedBTCPayFiles() (btcpayValidatedFiles, error) {
	var files btcpayValidatedFiles
	appsRoot := manager.AppsRoot
	if appsRoot == "" {
		appsRoot = defaultAppsRoot
	}
	appsDataRoot := manager.AppsDataRoot
	if appsDataRoot == "" {
		appsDataRoot = defaultAppsDataRoot
	}
	lndDataRoot := manager.LNDDataRoot
	if lndDataRoot == "" {
		lndDataRoot = defaultLNDDataRoot
	}
	appRoot := filepath.Join(appsRoot, appmanifest.BTCPayID)
	dataRoot := filepath.Join(appsDataRoot, appmanifest.BTCPayID)
	lndDir := filepath.Join(dataRoot, appmanifest.BTCPayLNDDir)
	for _, directory := range []string{
		appsRoot,
		appRoot,
		appsDataRoot,
		dataRoot,
		filepath.Join(dataRoot, "data"),
		filepath.Join(dataRoot, "nbxplorer"),
		filepath.Join(dataRoot, "pgdata"),
		lndDir,
		lndDataRoot,
		filepath.Join(lndDataRoot, "data"),
		filepath.Join(lndDataRoot, "data", "chain"),
		filepath.Join(lndDataRoot, "data", "chain", "bitcoin"),
		filepath.Join(lndDataRoot, "data", "chain", "bitcoin", "mainnet"),
	} {
		if err := validateRegularDirectory(directory); err != nil {
			return files, errors.New("BTCPay directory is unavailable")
		}
	}
	fail := func(message string) (btcpayValidatedFiles, error) {
		return btcpayValidatedFiles{}, errors.New(message)
	}

	envPath := filepath.Join(appRoot, appmanifest.BTCPayEnvFile)
	envRaw, err := readRegularFile(envPath, 32*1024)
	if err != nil || validateSecretFileMode(envPath) != nil {
		return fail("BTCPay environment is unavailable")
	}
	joinBitcoinNetwork, useTorProxy, err := validateBTCPayEnv(envRaw)
	if err != nil {
		return btcpayValidatedFiles{}, catalogMismatchError("BTCPay environment does not match the catalog")
	}
	managerPaths := appmanifest.BTCPayComposePaths{
		DataDir:    filepath.Join(dataRoot, "data"),
		NbxDir:     filepath.Join(dataRoot, "nbxplorer"),
		PgDir:      filepath.Join(dataRoot, "pgdata"),
		DbInitPath: filepath.Join(appRoot, appmanifest.BTCPayDBInitFile),
		LndDir:     lndDir,
	}
	composeRaw, err := readRegularFile(filepath.Join(appRoot, appmanifest.BTCPayComposeFile), 96*1024)
	if err != nil {
		return fail("BTCPay compose manifest is unavailable")
	}
	expectedCompose := appmanifest.BTCPayCompose(managerPaths, joinBitcoinNetwork, useTorProxy)
	if !bytes.Equal(composeRaw, []byte(expectedCompose)) {
		return btcpayValidatedFiles{}, catalogMismatchError("BTCPay compose manifest does not match the catalog")
	}
	dbInitRaw, err := readRegularFile(managerPaths.DbInitPath, 8*1024)
	if err != nil {
		return fail("BTCPay database initialization does not match the catalog")
	}
	if !bytes.Equal(dbInitRaw, []byte(appmanifest.BTCPayDBInit())) {
		return btcpayValidatedFiles{}, catalogMismatchError("BTCPay database initialization does not match the catalog")
	}

	certificatePath := filepath.Join(lndDir, appmanifest.BTCPayTLSCertFile)
	certificateRaw, err := readRegularFile(certificatePath, 64*1024)
	if err != nil || validateTLSCertificate(certificateRaw) != nil {
		return fail("BTCPay LND certificate is invalid")
	}
	nativeCertificateRaw, err := readRegularFile(filepath.Join(lndDataRoot, appmanifest.BTCPayTLSCertFile), 64*1024)
	if err != nil || !bytes.Equal(certificateRaw, nativeCertificateRaw) {
		return fail("BTCPay LND certificate does not match the native node")
	}
	macaroonPath := filepath.Join(lndDir, appmanifest.BTCPayMacaroonFile)
	macaroonRaw, err := readRegularFile(macaroonPath, 64*1024)
	if err != nil || validateSecretFileMode(macaroonPath) != nil {
		return fail("BTCPay LND credential is unavailable")
	}
	adminMacaroonPath := filepath.Join(lndDataRoot, "data", "chain", "bitcoin", "mainnet", "admin.macaroon")
	adminMacaroonRaw, err := readRegularFile(adminMacaroonPath, 64*1024)
	if err != nil {
		return fail("native LND admin credential is unavailable")
	}
	if bytes.Equal(macaroonRaw, adminMacaroonRaw) {
		return fail("BTCPay LND credential must not be the admin macaroon")
	}

	files.composeRaw = composeRaw
	files.envRaw = envRaw
	files.dbInitRaw = dbInitRaw
	files.certificateRaw = certificateRaw
	files.macaroonRaw = macaroonRaw
	files.joinBitcoinNetwork = joinBitcoinNetwork
	files.useTorProxy = useTorProxy
	return files, nil
}

// prepareBTCPaySnapshot validates the unprivileged inputs even in dry-run and,
// for execution, persists only a root-owned closed snapshot. The fixed BTCPay
// release requires the dedicated credential to retain its .macaroon suffix.
func (manager *ComposeAppManager) prepareBTCPaySnapshot(dryRun bool) (composeAppSnapshot, func(), error) {
	files, err := manager.validatedBTCPayFiles()
	if err != nil {
		return composeAppSnapshot{}, func() {}, err
	}
	if dryRun {
		return composeAppSnapshot{}, func() {}, nil
	}
	return manager.createBTCPaySnapshot(files)
}

func (manager *ComposeAppManager) Snapshot(ctx context.Context, appID string, dryRun bool) error {
	if manager == nil {
		return errors.New("compose app manager is unavailable")
	}
	if appID != appmanifest.BTCPayID {
		return errors.New("app snapshot manifest is not allowed")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, cleanup, err := manager.prepareBTCPaySnapshot(dryRun)
	cleanup()
	return err
}

func (manager *ComposeAppManager) ensureBTCPayNbxplorerDatabase(ctx context.Context, commandPath string, composeArgs []string) error {
	return manager.ensureBTCPayNbxplorerDatabaseWithPolicy(ctx, commandPath, composeArgs, btcpayPostgresReadyTries, btcpayPostgresRetryDelay)
}

func (manager *ComposeAppManager) ensureBTCPayNbxplorerDatabaseWithPolicy(ctx context.Context, commandPath string, composeArgs []string, attempts int, retryDelay time.Duration) error {
	if attempts < 1 || retryDelay < 0 {
		return errors.New("invalid BTCPay postgres readiness policy")
	}
	if commandPath != dockerPath && commandPath != dockerComposePath {
		return errors.New("invalid BTCPay compose command")
	}
	runDatabaseCommand := func(args ...string) (string, error) {
		commandArgs := append([]string(nil), composeArgs...)
		commandArgs = append(commandArgs, "exec", "-T", "btcpay-db")
		commandArgs = append(commandArgs, args...)
		return manager.Runner.Run(ctx, commandPath, commandArgs...)
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, readyErr := runDatabaseCommand("pg_isready", "-U", "btcpay", "-d", "btcpayserver")
		if readyErr == nil {
			output, queryErr := runDatabaseCommand(
				"psql", "-U", "btcpay", "-d", "btcpayserver", "-tAc",
				"SELECT 1 FROM pg_database WHERE datname = 'nbxplorer'",
			)
			if queryErr == nil && strings.TrimSpace(output) == "1" {
				return nil
			}
			if queryErr == nil {
				if _, createErr := runDatabaseCommand(
					"createdb", "-U", "btcpay", "--owner=btcpay", "--template=template0",
					"--encoding=UTF8", "--lc-collate=C", "--lc-ctype=C", "nbxplorer",
				); createErr == nil {
					return nil
				}
			}
		}
		if attempt == attempts-1 {
			return errors.New("BTCPay postgres did not stabilize")
		}
		timer := time.NewTimer(btcpayPostgresRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return errors.New("BTCPay postgres did not stabilize")
}

func (manager *ComposeAppManager) createBTCPaySnapshot(files btcpayValidatedFiles) (composeAppSnapshot, func(), error) {
	var snapshot composeAppSnapshot
	privilegedAppsRoot := manager.PrivilegedAppsRoot
	if privilegedAppsRoot == "" {
		privilegedAppsRoot = defaultPrivilegedAppsRoot
	}
	appsDataRoot := manager.AppsDataRoot
	if appsDataRoot == "" {
		appsDataRoot = defaultAppsDataRoot
	}
	if err := ensureDirectoryTreeNoSymlink(privilegedAppsRoot, 0700); err != nil {
		return snapshot, func() {}, errors.New("failed to secure privileged app root")
	}
	snapshotRoot := filepath.Join(privilegedAppsRoot, appmanifest.BTCPayID)
	if err := ensureDirectoryTreeNoSymlink(snapshotRoot, 0700); err != nil {
		return snapshot, func() {}, errors.New("failed to secure BTCPay execution snapshot")
	}
	lndSnapshotDir := filepath.Join(snapshotRoot, appmanifest.BTCPayLNDDir)
	if err := ensureDirectoryTreeNoSymlink(lndSnapshotDir, 0700); err != nil {
		return snapshot, func() {}, errors.New("failed to secure BTCPay LND snapshot")
	}
	if err := validateExecutionSnapshotDirectoryEntries(snapshotRoot, map[string]bool{
		appmanifest.BTCPayComposeFile: true,
		appmanifest.BTCPayEnvFile:     true,
		appmanifest.BTCPayDBInitFile:  true,
		appmanifest.BTCPayLNDDir:      false,
	}); err != nil {
		return snapshot, func() {}, errors.New("BTCPay execution snapshot contains unexpected assets")
	}
	if err := validateExecutionSnapshotDirectoryEntries(lndSnapshotDir, map[string]bool{
		appmanifest.BTCPayTLSCertFile:            true,
		appmanifest.BTCPayMacaroonFile:           true,
		appmanifest.BTCPayLegacySnapshotAuthFile: true,
	}); err != nil {
		return snapshot, func() {}, errors.New("BTCPay LND snapshot contains unexpected assets")
	}

	snapshot = composeAppSnapshot{
		root:        snapshotRoot,
		composePath: filepath.Join(snapshotRoot, appmanifest.BTCPayComposeFile),
		envPath:     filepath.Join(snapshotRoot, appmanifest.BTCPayEnvFile),
	}
	dbInitPath := filepath.Join(snapshotRoot, appmanifest.BTCPayDBInitFile)
	certificatePath := filepath.Join(lndSnapshotDir, appmanifest.BTCPayTLSCertFile)
	authPath := filepath.Join(lndSnapshotDir, appmanifest.BTCPayMacaroonFile)
	for _, file := range []struct {
		path    string
		data    []byte
		message string
	}{
		{snapshot.envPath, files.envRaw, "failed to snapshot BTCPay environment"},
		{dbInitPath, files.dbInitRaw, "failed to snapshot BTCPay database initialization"},
		{certificatePath, files.certificateRaw, "failed to snapshot BTCPay LND certificate"},
		{authPath, files.macaroonRaw, "failed to snapshot BTCPay LND credential"},
	} {
		if err := writeAtomicRegularFile(file.path, file.data, 0600); err != nil {
			return composeAppSnapshot{}, func() {}, errors.New(file.message)
		}
	}
	legacyAuthPath := filepath.Join(lndSnapshotDir, appmanifest.BTCPayLegacySnapshotAuthFile)
	if info, err := os.Lstat(legacyAuthPath); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return composeAppSnapshot{}, func() {}, errors.New("legacy BTCPay LND credential is unsafe")
		}
		if err := os.Remove(legacyAuthPath); err != nil {
			return composeAppSnapshot{}, func() {}, errors.New("failed to retire legacy BTCPay LND credential")
		}
	} else if !os.IsNotExist(err) {
		return composeAppSnapshot{}, func() {}, errors.New("legacy BTCPay LND credential is unavailable")
	}
	if err := validateExecutionSnapshotDirectoryEntries(lndSnapshotDir, map[string]bool{
		appmanifest.BTCPayTLSCertFile:  true,
		appmanifest.BTCPayMacaroonFile: true,
	}); err != nil {
		return composeAppSnapshot{}, func() {}, errors.New("BTCPay LND snapshot migration failed")
	}
	dataRoot := filepath.Join(appsDataRoot, appmanifest.BTCPayID)
	executionPaths := appmanifest.BTCPayComposePaths{
		DataDir:    filepath.Join(dataRoot, "data"),
		NbxDir:     filepath.Join(dataRoot, "nbxplorer"),
		PgDir:      filepath.Join(dataRoot, "pgdata"),
		DbInitPath: dbInitPath,
		LndDir:     lndSnapshotDir,
	}
	executionCompose := appmanifest.BTCPayExecutionCompose(
		executionPaths,
		files.joinBitcoinNetwork,
		files.useTorProxy,
	)
	if !strings.Contains(executionCompose, "macaroonfilepath=/etc/lnd/"+appmanifest.BTCPayMacaroonFile) || strings.Contains(executionCompose, "admin.macaroon") {
		return composeAppSnapshot{}, func() {}, errors.New("BTCPay execution manifest exposes a forbidden LND credential")
	}
	if err := writeAtomicRegularFile(snapshot.composePath, []byte(executionCompose), 0600); err != nil {
		return composeAppSnapshot{}, func() {}, errors.New("failed to snapshot BTCPay compose manifest")
	}
	return snapshot, func() {}, nil
}

func (manager *ComposeAppManager) createSnapshot(manifest appmanifest.ComposeManifest, composeRaw []byte, envRaw []byte) (composeAppSnapshot, func(), error) {
	var snapshot composeAppSnapshot
	snapshotRoot, err := os.MkdirTemp(manager.TempRoot, "lightningos-compose-")
	if err != nil {
		return snapshot, func() {}, errors.New("failed to create app execution snapshot")
	}
	cleanup := func() { _ = os.RemoveAll(snapshotRoot) }
	if err := os.Chmod(snapshotRoot, 0700); err != nil {
		cleanup()
		return snapshot, func() {}, errors.New("failed to secure app execution snapshot")
	}
	snapshot = composeAppSnapshot{
		root:        snapshotRoot,
		composePath: filepath.Join(snapshotRoot, manifest.ComposeFile),
	}
	if manifest.EnvFile != "" {
		snapshot.envPath = filepath.Join(snapshotRoot, manifest.EnvFile)
	}
	if err := os.WriteFile(snapshot.composePath, composeRaw, 0600); err != nil {
		cleanup()
		return composeAppSnapshot{}, func() {}, errors.New("failed to snapshot app compose manifest")
	}
	if snapshot.envPath != "" {
		if err := os.WriteFile(snapshot.envPath, envRaw, 0600); err != nil {
			cleanup()
			return composeAppSnapshot{}, func() {}, errors.New("failed to snapshot app environment")
		}
	}
	return snapshot, cleanup, nil
}

func (manager *ComposeAppManager) createRoboSatsSnapshot(manifest appmanifest.ComposeManifest, files roboSatsValidatedFiles) (composeAppSnapshot, func(), error) {
	var snapshot composeAppSnapshot
	privilegedAppsRoot := manager.PrivilegedAppsRoot
	if privilegedAppsRoot == "" {
		privilegedAppsRoot = defaultPrivilegedAppsRoot
	}
	if err := ensureDirectoryTreeNoSymlink(privilegedAppsRoot, 0700); err != nil {
		return snapshot, func() {}, errors.New("failed to secure privileged app root")
	}
	snapshotRoot := filepath.Join(privilegedAppsRoot, manifest.ID)
	if err := ensureDirectoryTreeNoSymlink(snapshotRoot, 0700); err != nil {
		return snapshot, func() {}, errors.New("failed to secure app execution snapshot")
	}
	cleanup := func() {}
	tlsDir := filepath.Join(snapshotRoot, appmanifest.RoboSatsTLSDir)
	upstreamDir := filepath.Join(tlsDir, appmanifest.RoboSatsUpstreamTLSDir)
	if err := ensureDirectoryTreeNoSymlink(upstreamDir, 0700); err != nil {
		return snapshot, func() {}, errors.New("failed to create app TLS snapshot")
	}
	caddyfilePath := filepath.Join(snapshotRoot, appmanifest.RoboSatsCaddyfileFile)
	certificatePath := filepath.Join(tlsDir, "server.crt")
	privateKeyPath := filepath.Join(tlsDir, "server.key")
	for _, file := range []struct {
		path string
		data []byte
		err  string
	}{
		{caddyfilePath, files.caddyfileRaw, "failed to snapshot app proxy configuration"},
		{certificatePath, files.certificateRaw, "failed to snapshot app TLS certificate"},
		{privateKeyPath, files.privateKeyRaw, "failed to snapshot app TLS private key"},
		{filepath.Join(upstreamDir, "server.crt"), files.upstreamCertificateRaw, "failed to snapshot app upstream TLS certificate"},
		{filepath.Join(upstreamDir, "server.key"), files.upstreamPrivateKeyRaw, "failed to snapshot app upstream TLS private key"},
	} {
		if err := writeAtomicRegularFile(file.path, file.data, 0600); err != nil {
			return composeAppSnapshot{}, func() {}, errors.New(file.err)
		}
	}
	executionCompose := []byte(appmanifest.RoboSatsCompose(caddyfilePath, tlsDir))
	snapshot = composeAppSnapshot{
		root:        snapshotRoot,
		composePath: filepath.Join(snapshotRoot, manifest.ComposeFile),
	}
	if err := writeAtomicRegularFile(snapshot.composePath, executionCompose, 0600); err != nil {
		return composeAppSnapshot{}, func() {}, errors.New("failed to snapshot app compose manifest")
	}
	return snapshot, cleanup, nil
}

func validateBTCPayEnv(raw []byte) (bool, bool, error) {
	if len(raw) == 0 || bytes.Contains(raw, []byte{'\r'}) || raw[len(raw)-1] != '\n' {
		return false, false, errors.New("invalid environment encoding")
	}
	allowed := map[string]int{
		"BTCPAY_DB_PASSWORD":        128,
		"NBXPLORER_BTCRPCURL":       2048,
		"NBXPLORER_BTCRPCUSER":      512,
		"NBXPLORER_BTCRPCPASSWORD":  512,
		"NBXPLORER_BTCNODEENDPOINT": 512,
		"NBXPLORER_SOCKSENDPOINT":   64,
	}
	values := make(map[string]string)
	lines := strings.Split(string(raw), "\n")
	for _, line := range lines[:len(lines)-1] {
		key, value, ok := strings.Cut(line, "=")
		maxBytes, allowedKey := allowed[key]
		if !ok || !allowedKey || value == "" || len(value) > maxBytes {
			return false, false, errors.New("invalid environment entry")
		}
		if _, duplicate := values[key]; duplicate || !isSafeBTCPayEnvValue(value) {
			return false, false, errors.New("invalid environment value")
		}
		values[key] = value
	}
	for _, required := range []string{
		"BTCPAY_DB_PASSWORD",
		"NBXPLORER_BTCRPCURL",
		"NBXPLORER_BTCRPCUSER",
		"NBXPLORER_BTCRPCPASSWORD",
		"NBXPLORER_BTCNODEENDPOINT",
	} {
		if values[required] == "" {
			return false, false, errors.New("missing environment entry")
		}
	}
	if !isBase64URLToken(values["BTCPAY_DB_PASSWORD"], 32) {
		return false, false, errors.New("invalid database credential")
	}
	rpcURL, err := url.Parse(values["NBXPLORER_BTCRPCURL"])
	if err != nil || (rpcURL.Scheme != "http" && rpcURL.Scheme != "https") || rpcURL.User != nil || rpcURL.Hostname() == "" || rpcURL.Port() == "" || rpcURL.Path != "/" || rpcURL.RawQuery != "" || rpcURL.Fragment != "" {
		return false, false, errors.New("invalid Bitcoin RPC URL")
	}
	if !validBTCPayHost(rpcURL.Hostname()) {
		return false, false, errors.New("invalid Bitcoin RPC host")
	}
	rpcPort, err := strconv.Atoi(rpcURL.Port())
	if err != nil || rpcPort < 1 || rpcPort > 65535 {
		return false, false, errors.New("invalid Bitcoin RPC port")
	}
	nodeHost, nodePortRaw, err := net.SplitHostPort(values["NBXPLORER_BTCNODEENDPOINT"])
	if err != nil || !validBTCPayHost(nodeHost) {
		return false, false, errors.New("invalid Bitcoin P2P endpoint")
	}
	nodePort, err := strconv.Atoi(nodePortRaw)
	if err != nil || nodePort < 1 || nodePort > 65535 {
		return false, false, errors.New("invalid Bitcoin P2P port")
	}
	rpcHost := strings.ToLower(rpcURL.Hostname())
	nodeHost = strings.ToLower(nodeHost)
	joinBitcoinNetwork := false
	switch rpcHost {
	case "bitcoind":
		if rpcURL.Scheme != "http" || rpcPort != 8332 || nodeHost != "bitcoind" || nodePort != 8333 {
			return false, false, errors.New("invalid App Store Bitcoin wiring")
		}
		joinBitcoinNetwork = true
	case appmanifest.BitcoinConsumerHostGateway:
		if rpcURL.Scheme != "http" || nodeHost != appmanifest.BitcoinConsumerHostGateway || nodePort != 8333 {
			return false, false, errors.New("invalid native Bitcoin wiring")
		}
		joinBitcoinNetwork = true
	default:
		if nodeHost == "bitcoind" || nodeHost == appmanifest.BitcoinConsumerHostGateway {
			return false, false, errors.New("mixed Bitcoin wiring is not allowed")
		}
	}
	useTorProxy := isBTCPayOnionHost(nodeHost)
	socksEndpoint, hasSocksEndpoint := values["NBXPLORER_SOCKSENDPOINT"]
	if useTorProxy {
		if !hasSocksEndpoint || socksEndpoint != "tor:9050" {
			return false, false, errors.New("invalid Tor wiring")
		}
	} else if hasSocksEndpoint {
		return false, false, errors.New("unexpected Tor wiring")
	}
	return joinBitcoinNetwork, useTorProxy, nil
}

func isSafeBTCPayEnvValue(value string) bool {
	for i := 0; i < len(value); i++ {
		char := value[i]
		if char < 0x21 || char > 0x7e {
			return false
		}
		switch char {
		case '$', '\\', '\'', '"', '`', '#':
			return false
		}
	}
	return true
}

func isBase64URLToken(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') && char != '-' && char != '_' {
			return false
		}
	}
	return true
}

func validBTCPayHost(host string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" || len(host) > 253 {
		return false
	}
	if net.ParseIP(host) != nil || isBTCPayOnionHost(host) {
		return true
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return false
			}
		}
	}
	return true
}

func isBTCPayOnionHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	label := strings.TrimSuffix(host, ".onion")
	if label == host || len(label) != 56 {
		return false
	}
	for _, char := range label {
		if (char < 'a' || char > 'z') && (char < '2' || char > '7') {
			return false
		}
	}
	return true
}

func validateTLSCertificate(certificateRaw []byte) error {
	block, rest := pem.Decode(certificateRaw)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return errors.New("invalid certificate PEM")
	}
	_, err := x509.ParseCertificate(block.Bytes)
	return err
}

func validateSnapshotDirectoryEntries(directory string, allowed map[string]bool) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		expectFile, ok := allowed[entry.Name()]
		if !ok {
			return errors.New("unexpected snapshot entry")
		}
		info, err := os.Lstat(filepath.Join(directory, entry.Name()))
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid snapshot entry")
		}
		if expectFile && !info.Mode().IsRegular() {
			return errors.New("snapshot file is invalid")
		}
		if !expectFile && !info.IsDir() {
			return errors.New("snapshot directory is invalid")
		}
	}
	return nil
}

// validateExecutionSnapshotDirectoryEntries keeps the execution snapshot
// allowlist strict while tolerating private temporary files created by
// writeAtomicRegularFile. A broker process can be interrupted between writing
// and renaming one of these files (for example when an HTTP status request is
// cancelled). The unfinished file is never read or executed, so it must not
// make every later status inspection report "unknown". Old leftovers are
// removed opportunistically; a concurrent writer's fresh temporary file is
// left alone.
func validateExecutionSnapshotDirectoryEntries(directory string, allowed map[string]bool) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if isAtomicWriteTempName(entry.Name()) {
			path := filepath.Join(directory, entry.Name())
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				return errors.New("invalid atomic snapshot temporary file")
			}
			if !privilegedPathOwnerIsSafe(info) {
				return errors.New("atomic snapshot temporary file is not root-owned")
			}
			if time.Since(info.ModTime()) >= atomicWriteTempMaxAge {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return errors.New("failed to remove stale atomic snapshot temporary file")
				}
			}
			continue
		}
		expectFile, ok := allowed[entry.Name()]
		if !ok {
			return errors.New("unexpected snapshot entry")
		}
		info, err := os.Lstat(filepath.Join(directory, entry.Name()))
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid snapshot entry")
		}
		if expectFile && !info.Mode().IsRegular() {
			return errors.New("snapshot file is invalid")
		}
		if !expectFile && !info.IsDir() {
			return errors.New("snapshot directory is invalid")
		}
	}
	return nil
}

func isAtomicWriteTempName(name string) bool {
	suffix := strings.TrimPrefix(name, atomicWriteTempPrefix)
	if suffix == name || suffix == "" {
		return false
	}
	for _, char := range suffix {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func validateRegularDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid directory")
	}
	return nil
}

func ensureDirectoryTreeNoSymlink(path string, mode os.FileMode) error {
	cleanPath := filepath.Clean(path)
	if isManagerSharedStorageRoot(cleanPath) {
		return errors.New("refusing to root-own a manager shared storage root")
	}
	if err := os.MkdirAll(cleanPath, mode); err != nil {
		return err
	}
	for current := cleanPath; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("directory tree contains an invalid component")
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
	}
	if err := securePrivilegedPathOwner(cleanPath); err != nil {
		return err
	}
	return os.Chmod(cleanPath, mode)
}

func isManagerSharedStorageRoot(path string) bool {
	cleanPath := filepath.Clean(path)
	for _, sharedRoot := range []string{"/var/lib/lightningos", defaultAppsRoot, defaultAppsDataRoot} {
		if cleanPath == filepath.Clean(sharedRoot) {
			return true
		}
	}
	return false
}

func writeAtomicRegularFile(path string, data []byte, mode os.FileMode) error {
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, atomicWriteTempPrefix)
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	cleanup := func() {
		_ = temporary.Close()
		_ = os.Remove(temporaryPath)
	}
	if err := temporary.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if err := securePrivilegedPathOwner(temporaryPath); err != nil {
		cleanup()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := temporary.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := temporary.Close(); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		_ = os.Remove(temporaryPath)
		return err
	}
	return nil
}

func validateTLSKeyPair(certificateRaw []byte, privateKeyRaw []byte) error {
	certificateBlock, certificateRest := pem.Decode(certificateRaw)
	if certificateBlock == nil || certificateBlock.Type != "CERTIFICATE" || len(bytes.TrimSpace(certificateRest)) != 0 {
		return errors.New("invalid certificate PEM")
	}
	certificate, err := x509.ParseCertificate(certificateBlock.Bytes)
	if err != nil {
		return err
	}
	certificateKey, ok := certificate.PublicKey.(*rsa.PublicKey)
	if !ok {
		return errors.New("certificate key is not RSA")
	}

	privateKeyBlock, privateKeyRest := pem.Decode(privateKeyRaw)
	if privateKeyBlock == nil || len(bytes.TrimSpace(privateKeyRest)) != 0 {
		return errors.New("invalid private key PEM")
	}
	var privateKey *rsa.PrivateKey
	switch privateKeyBlock.Type {
	case "RSA PRIVATE KEY":
		privateKey, err = x509.ParsePKCS1PrivateKey(privateKeyBlock.Bytes)
	case "PRIVATE KEY":
		var parsed any
		parsed, err = x509.ParsePKCS8PrivateKey(privateKeyBlock.Bytes)
		if err == nil {
			var ok bool
			privateKey, ok = parsed.(*rsa.PrivateKey)
			if !ok {
				return errors.New("private key is not RSA")
			}
		}
	default:
		return errors.New("unsupported private key PEM")
	}
	if err != nil {
		return err
	}
	if err := privateKey.Validate(); err != nil {
		return err
	}
	if certificateKey.E != privateKey.PublicKey.E || certificateKey.N.Cmp(privateKey.PublicKey.N) != 0 {
		return errors.New("certificate and private key do not match")
	}
	return nil
}

func parseDockerContainerID(output string) string {
	containerID := ""
	for _, line := range strings.Split(output, "\n") {
		candidate := strings.TrimSpace(line)
		if candidate == "" {
			continue
		}
		if containerID != "" {
			return ""
		}
		if len(candidate) < 12 || len(candidate) > 64 {
			return ""
		}
		valid := true
		for _, char := range candidate {
			if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
				valid = false
				break
			}
		}
		if !valid {
			return ""
		}
		containerID = candidate
	}
	return containerID
}

func parseDockerCPUPercent(output string) float64 {
	match := dockerCPUPercentPattern.FindStringSubmatch(strings.TrimSpace(output))
	if len(match) != 2 {
		return 0
	}
	value, err := strconv.ParseFloat(strings.ReplaceAll(match[1], ",", "."), 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}

func (manager *ComposeAppManager) resolveCompose(ctx context.Context) (string, []string, error) {
	if _, err := manager.Runner.Run(ctx, dockerPath, "compose", "version"); err == nil {
		return dockerPath, []string{"compose"}, nil
	}
	if _, err := manager.Runner.Run(ctx, dockerComposePath, "version"); err == nil {
		return dockerComposePath, nil, nil
	}
	return "", nil, errors.New("docker compose is unavailable")
}

func readRegularFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() < 1 || info.Size() > maxBytes {
		return nil, fmt.Errorf("invalid regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) {
		return nil, errors.New("file changed before reading")
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(file, data); err != nil {
		return nil, err
	}
	finalInfo, err := file.Stat()
	if err != nil || !os.SameFile(openedInfo, finalInfo) || finalInfo.Size() != info.Size() {
		return nil, errors.New("file changed while reading")
	}
	return data, nil
}
