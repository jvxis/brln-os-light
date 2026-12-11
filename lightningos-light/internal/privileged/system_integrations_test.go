package privileged

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func requestWithParams(t *testing.T, operation Operation, params any, dryRun bool) Request {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return Request{Version: ProtocolVersion, RequestID: "system_integrations", Operation: operation, Params: raw, DryRun: dryRun}
}

type recordingSystemIntegrations struct {
	operation string
	params    SystemIntegrationAssetInstallParams
	dryRun    bool
	asset     SystemIntegrationAssetState
	state     SystemIntegrationsState
	err       error
}

func (manager *recordingSystemIntegrations) InstallAsset(_ context.Context, params SystemIntegrationAssetInstallParams, dryRun bool) (SystemIntegrationAssetState, error) {
	manager.operation, manager.params, manager.dryRun = "install", params, dryRun
	return manager.asset, manager.err
}

func (manager *recordingSystemIntegrations) Status(context.Context) (SystemIntegrationsState, error) {
	manager.operation = "status"
	return manager.state, manager.err
}

func (manager *recordingSystemIntegrations) Apply(_ context.Context, dryRun bool) (SystemIntegrationsState, error) {
	manager.operation, manager.dryRun = "apply", dryRun
	return manager.state, manager.err
}

func (manager *recordingSystemIntegrations) Finalize(_ context.Context, dryRun bool) (SystemIntegrationsState, error) {
	manager.operation, manager.dryRun = "finalize", dryRun
	return manager.state, manager.err
}

func TestSystemIntegrationProtocolRejectsCallerSelectedAssetsAndFields(t *testing.T) {
	valid := requestWithParams(t, OperationSystemIntegrationAssetInstall, SystemIntegrationAssetInstallParams{
		Asset: SystemIntegrationAssetTerminal, Content: "fixed",
	}, true)
	if err := ValidateRequest(valid); err != nil {
		t.Fatalf("valid asset request rejected: %v", err)
	}
	for _, raw := range []string{
		`{"asset":"attacker","content":"fixed"}`,
		`{"asset":"terminal","content":""}`,
		`{"asset":"terminal","content":"fixed","path":"/tmp/owned"}`,
	} {
		request := valid
		request.Params = []byte(raw)
		if err := ValidateRequest(request); err == nil {
			t.Fatalf("unsafe asset request accepted: %s", raw)
		}
	}
	for _, operation := range []Operation{OperationSystemIntegrationsApply, OperationSystemIntegrationsFinalize} {
		if err := ValidateRequest(emptyParamsRequest(t, operation, true)); err != nil {
			t.Fatalf("fixed %s request rejected: %v", operation, err)
		}
		request := emptyParamsRequest(t, operation, true)
		request.Params = []byte(`{"command":"/bin/sh"}`)
		if err := ValidateRequest(request); err == nil {
			t.Fatalf("caller-selected command accepted by %s", operation)
		}
	}
	if err := ValidateRequest(emptyParamsRequest(t, OperationSystemIntegrationsStatus, false)); err != nil {
		t.Fatalf("fixed status request rejected: %v", err)
	}
	if err := ValidateRequest(emptyParamsRequest(t, OperationSystemIntegrationsStatus, true)); err == nil {
		t.Fatal("system integrations status accepted dry_run")
	}
}

func TestSystemIntegrationBrokerDispatchesTypedMutations(t *testing.T) {
	locker := &recordingLocker{}
	audit := &recordingAudit{}
	manager := &recordingSystemIntegrations{asset: SystemIntegrationAssetState{Status: "ready", Changed: true}}
	broker := &Broker{Runner: &recordingRunner{}, Locker: locker, Audit: audit, SystemIntegrations: manager, Caller: "test"}
	request := requestWithParams(t, OperationSystemIntegrationAssetInstall, SystemIntegrationAssetInstallParams{
		Asset: SystemIntegrationAssetTerminal, Content: "fixed",
	}, false)
	response := broker.Handle(context.Background(), request)
	if !response.OK || manager.operation != "install" || manager.params.Asset != SystemIntegrationAssetTerminal || manager.params.Content != "fixed" || manager.dryRun {
		t.Fatalf("unexpected asset dispatch: response=%+v manager=%+v", response, manager)
	}
	if locker.locks != 1 || locker.unlocks != 1 || len(audit.events) != 2 {
		t.Fatalf("asset mutation was not locked and audited: locker=%+v audit=%+v", locker, audit.events)
	}

	manager.state = SystemIntegrationsState{Status: "validated"}
	response = broker.Handle(context.Background(), emptyParamsRequest(t, OperationSystemIntegrationsApply, true))
	if !response.OK || manager.operation != "apply" || !manager.dryRun || locker.locks != 1 {
		t.Fatalf("unexpected apply dry-run dispatch: response=%+v manager=%+v locker=%+v", response, manager, locker)
	}
}

type integrationCommandRunner struct {
	certificatePath string
	commands        []recordedCommand
}

func (runner *integrationCommandRunner) Run(_ context.Context, path string, args ...string) (string, error) {
	runner.commands = append(runner.commands, recordedCommand{path: path, args: append([]string(nil), args...)})
	joined := strings.Join(args, " ")
	switch {
	case path == systemctlPath && strings.Contains(joined, "--property=LoadState"):
		return "loaded\n", nil
	case path == systemctlPath && strings.Contains(joined, "--property=Group"):
		return "lightningos\n", nil
	case path == envExecutablePath:
		if err := os.WriteFile(runner.certificatePath, []byte("new certificate"), 0644); err != nil {
			return "", err
		}
		return "TLS ready", nil
	default:
		return "", nil
	}
}

func TestNativeSystemIntegrationsUsePinnedAssetsAndFinalizeLast(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("root ownership assertions require root on Linux")
	}
	root := t.TempDir()
	paths := SystemIntegrationPaths{
		TerminalHelper:        filepath.Join(root, "sbin", "lightningos-terminal"),
		TerminalService:       filepath.Join(root, "systemd", "lightningos-terminal.service"),
		ManagerFirewallHelper: filepath.Join(root, "sbin", "lightningos-manager-firewall"),
		ManagerTLSMDNSHelper:  filepath.Join(root, "sbin", "lightningos-setup-manager-tls-mdns"),
		KernelTCPHelper:       filepath.Join(root, "sbin", "lightningos-kernel-tcp"),
		LNDDropIn:             filepath.Join(root, "systemd", "lnd.service.d", "20-lightningos-restart.conf"),
		ReportsService:        filepath.Join(root, "systemd", "lightningos-reports.service"),
		ReportsTimer:          filepath.Join(root, "systemd", "lightningos-reports.timer"),
		ManagerTLSCertificate: filepath.Join(root, "tls", "server.crt"),
		Marker:                filepath.Join(root, "state", "system-integrations-v5"),
		LNDOnionHelper:        filepath.Join(root, "libexec", "lightningos-lnd-onion"),
		LNDOnionDropIn:        filepath.Join(root, "systemd", "lnd.service.d", "50-lightningos-onion.conf"),
		SystemdUnitDirectory:  filepath.Join(root, "systemd"),
	}
	if err := os.MkdirAll(filepath.Dir(paths.ManagerTLSCertificate), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ManagerTLSCertificate, []byte("old certificate"), 0644); err != nil {
		t.Fatal(err)
	}
	content := "#!/bin/sh\nexit 0\n"
	digest := sha256.Sum256([]byte(content))
	digestHex := hex.EncodeToString(digest[:])
	digests := map[SystemIntegrationAsset]string{}
	for _, asset := range []SystemIntegrationAsset{
		SystemIntegrationAssetTerminal,
		SystemIntegrationAssetManagerFirewall,
		SystemIntegrationAssetManagerTLSMDNS,
		SystemIntegrationAssetKernelTCP,
	} {
		digests[asset] = digestHex
	}
	runner := &integrationCommandRunner{certificatePath: paths.ManagerTLSCertificate}
	manager := &NativeSystemIntegrationsManager{Runner: runner, Paths: paths, Digests: digests}

	bad := SystemIntegrationAssetInstallParams{Asset: SystemIntegrationAssetTerminal, Content: content + "# changed\n"}
	if _, err := manager.InstallAsset(context.Background(), bad, true); err == nil {
		t.Fatal("digest-mismatched embedded asset accepted")
	}
	if _, err := os.Stat(paths.TerminalHelper); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rejected asset changed the destination: %v", err)
	}

	for _, asset := range []SystemIntegrationAsset{
		SystemIntegrationAssetTerminal,
		SystemIntegrationAssetManagerFirewall,
		SystemIntegrationAssetManagerTLSMDNS,
		SystemIntegrationAssetKernelTCP,
	} {
		state, err := manager.InstallAsset(context.Background(), SystemIntegrationAssetInstallParams{Asset: asset, Content: content}, false)
		if err != nil || state.Status != "ready" || !state.Changed {
			t.Fatalf("install %s: state=%+v err=%v", asset, state, err)
		}
	}
	state, err := manager.InstallAsset(context.Background(), SystemIntegrationAssetInstallParams{Asset: SystemIntegrationAssetTerminal, Content: content}, false)
	if err != nil || state.Changed {
		t.Fatalf("idempotent asset install changed state: state=%+v err=%v", state, err)
	}

	applied, err := manager.Apply(context.Background(), false)
	if err != nil || applied.Status != "ready" || !applied.CertificateChanged || !applied.LNDPolicyChanged || !applied.LNDOnionPolicyChanged || !applied.ReportsPolicyChanged || !applied.TerminalPolicyChanged {
		t.Fatalf("apply integrations: state=%+v err=%v", applied, err)
	}
	if raw, err := os.ReadFile(paths.LNDDropIn); err != nil || string(raw) != lndIntegrationDropIn {
		t.Fatalf("unexpected LND policy: %q err=%v", raw, err)
	}
	for _, want := range []struct {
		path    string
		content string
		mode    os.FileMode
	}{
		{paths.LNDOnionHelper, lndOnionHelper, 0o755},
		{paths.LNDOnionDropIn, lndOnionDropInContent, 0o644},
		{filepath.Join(paths.SystemdUnitDirectory, "tor@default.service.d", torOnionDropInName), torOnionDropInContent, 0o644},
	} {
		if raw, err := os.ReadFile(want.path); err != nil || string(raw) != want.content {
			t.Fatalf("unexpected onion recovery file %s err=%v", want.path, err)
		}
		if err := validateSystemIntegrationFile(want.path, want.mode); err != nil {
			t.Fatalf("onion recovery file %s is unsafe: %v", want.path, err)
		}
	}
	reload, recovery := -1, -1
	for index, command := range runner.commands {
		if command.path == systemctlPath && len(command.args) == 1 && command.args[0] == "daemon-reload" {
			reload = index
		}
		if command.path == systemdRunPath && argsContain(command.args, paths.LNDOnionHelper) && command.args[len(command.args)-1] == "recover" {
			recovery = index
		}
	}
	if reload < 0 || recovery < reload {
		t.Fatalf("onion recovery must run once after daemon-reload: %+v", runner.commands)
	}
	if raw, err := os.ReadFile(paths.ReportsService); err != nil || string(raw) != reportsServiceUnit {
		t.Fatalf("unexpected reports service: %q err=%v", raw, err)
	}
	if raw, err := os.ReadFile(paths.ReportsTimer); err != nil || string(raw) != reportsTimerUnit {
		t.Fatalf("unexpected reports timer: %q err=%v", raw, err)
	}
	if raw, err := os.ReadFile(paths.TerminalService); err != nil || string(raw) != terminalServiceUnitContent {
		t.Fatalf("unexpected terminal service: %q err=%v", raw, err)
	}
	if !containsRecordedCommand(runner.commands, recordedCommand{path: systemctlPath, args: []string{"enable", "--now", "lightningos-reports.timer"}}) {
		t.Fatalf("reports timer was not activated: %+v", runner.commands)
	}
	if _, err := os.Stat(paths.Marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("apply wrote final marker before external enrollment: %v", err)
	}
	if status, err := manager.Status(context.Background()); err != nil || status.Status != "absent" {
		t.Fatalf("integrations unexpectedly ready before finalization: state=%+v err=%v", status, err)
	}
	wantTLSCommand := recordedCommand{path: envExecutablePath, args: []string{
		"LIGHTNINGOS_MANAGER_GROUP=lightningos", "LIGHTNINGOS_MANAGER_PORT=8443", paths.ManagerTLSMDNSHelper,
	}}
	if !containsRecordedCommand(runner.commands, wantTLSCommand) || !containsRecordedCommand(runner.commands, recordedCommand{path: paths.ManagerFirewallHelper}) {
		t.Fatalf("fixed helpers were not invoked as catalogued: %+v", runner.commands)
	}

	final, err := manager.Finalize(context.Background(), false)
	if err != nil || final.Status != "ready" {
		t.Fatalf("finalize integrations: state=%+v err=%v", final, err)
	}
	if raw, err := os.ReadFile(paths.Marker); err != nil || string(raw) != systemIntegrationsMarkerContent {
		t.Fatalf("unexpected final marker: %q err=%v", raw, err)
	}
	if status, err := manager.Status(context.Background()); err != nil || status.Status != "ready" {
		t.Fatalf("integrations not ready after finalization: state=%+v err=%v", status, err)
	}
	commandsBeforeTamper := len(runner.commands)
	if err := os.WriteFile(paths.KernelTCPHelper, []byte("tampered helper\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Apply(context.Background(), false); err == nil || len(runner.commands) != commandsBeforeTamper {
		t.Fatal("tampered kernel mitigation helper reached privileged execution")
	}
	if err := os.WriteFile(paths.KernelTCPHelper, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ReportsTimer, []byte("tampered\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if status, err := manager.Status(context.Background()); err != nil || status.Status != "absent" {
		t.Fatalf("tampered reports timer was not detected: state=%+v err=%v", status, err)
	}
}

func TestSystemIntegrationsMarkerIsOutsideManagerSharedState(t *testing.T) {
	markerDir := filepath.Dir(defaultSystemIntegrationsMarker)
	if markerDir != filepath.Clean("/var/lib/lightningos-privileged") {
		t.Fatalf("system integrations marker is not in the broker-owned state root: %s", markerDir)
	}
	if isManagerSharedStorageRoot(markerDir) {
		t.Fatalf("system integrations marker would mutate a manager shared storage root: %s", markerDir)
	}
}

func TestReportsSystemdTemplatesMatchBrokerPolicy(t *testing.T) {
	for _, test := range []struct {
		name     string
		path     string
		expected string
	}{
		{name: "service", path: filepath.Join("..", "..", "templates", "systemd", "lightningos-reports.service"), expected: reportsServiceUnit},
		{name: "timer", path: filepath.Join("..", "..", "templates", "systemd", "lightningos-reports.timer"), expected: reportsTimerUnit},
	} {
		raw, err := os.ReadFile(test.path)
		if err != nil {
			t.Fatalf("read reports %s template: %v", test.name, err)
		}
		if strings.ReplaceAll(string(raw), "\r\n", "\n") != test.expected {
			t.Fatalf("reports %s template drifted from broker policy", test.name)
		}
	}
}

func TestReportsUnitSupportsExistingNodesWithoutLNDGroup(t *testing.T) {
	if strings.Contains(reportsServiceUnit, "SupplementaryGroups=lnd") {
		t.Fatal("reports service requires a conventional lnd group that existing nodes may not have")
	}
	if !strings.Contains(reportsServiceUnit, "SupplementaryGroups=systemd-journal") {
		t.Fatal("reports service lost its explicit journal access")
	}
}

func TestTerminalSystemdTemplateMatchesBrokerPolicy(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "templates", "systemd", "lightningos-terminal.service"))
	if err != nil {
		t.Fatalf("read terminal service template: %v", err)
	}
	if strings.ReplaceAll(string(raw), "\r\n", "\n") != terminalServiceUnitContent {
		t.Fatal("terminal service template drifted from broker policy")
	}
}

func containsRecordedCommand(commands []recordedCommand, expected recordedCommand) bool {
	for _, command := range commands {
		if command.path == expected.path && reflect.DeepEqual(command.args, expected.args) {
			return true
		}
	}
	return false
}

func argsContain(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type torUnitRunner struct {
	loaded map[string]bool
}

func (runner *torUnitRunner) Run(_ context.Context, path string, args ...string) (string, error) {
	if path == systemctlPath && len(args) == 4 && args[1] == "--property=LoadState" && runner.loaded[args[3]] {
		return "loaded\n", nil
	}
	return "not-found\n", nil
}

func TestTorOnionHookTargetsTheUnitThatRunsTheDaemon(t *testing.T) {
	for _, test := range []struct {
		name   string
		loaded map[string]bool
		want   string
	}{
		{"debian instance", map[string]bool{"tor@default.service": true, "tor.service": true}, "tor@default.service"},
		{"single unit", map[string]bool{"tor.service": true}, "tor.service"},
		{"no tor", map[string]bool{}, ""},
	} {
		manager := &NativeSystemIntegrationsManager{Runner: &torUnitRunner{loaded: test.loaded}}
		if got := manager.torDaemonUnit(context.Background()); got != test.want {
			t.Fatalf("%s: got %q want %q", test.name, got, test.want)
		}
	}
}

func TestOnionRecoveryUnitsUseTheInstalledHelper(t *testing.T) {
	for _, content := range []string{lndOnionDropInContent, torOnionDropInContent} {
		if !strings.Contains(content, "-+"+lndOnionHelperPath+" ") {
			t.Fatalf("hook does not call the fixed helper without failing its unit: %q", content)
		}
	}
	if !strings.HasSuffix(torOnionDropInContent, " recover\n") || !strings.HasPrefix(torOnionDropInContent, "[Service]\nExecStartPost=") {
		t.Fatalf("Tor hook must recover after Tor starts: %q", torOnionDropInContent)
	}
	if len(lndOnionHelper) == 0 || len(lndOnionHelper) > lndOnionHelperMaxSize {
		t.Fatalf("embedded onion helper size %d", len(lndOnionHelper))
	}
}
