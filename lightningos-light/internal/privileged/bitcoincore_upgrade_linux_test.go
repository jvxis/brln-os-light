//go:build linux

package privileged

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"lightningos-light/internal/appmanifest"
)

func TestBitcoinCorePreviousManagedReleaseStaysObservableAndRequiresStop(t *testing.T) {
	for _, previous := range []string{"lightningos/bitcoin-core:31.1", "lightningos/bitcoin-core:31.2"} {
		for _, running := range []bool{true, false} {
			manager, runner, _, dataDir := newTestBitcoinCoreLifecycleManager(t)
			id := strings.Repeat("b", 64)
			baseHook := runner.hook
			runner.hook = func(path string, args []string) (string, error, bool) {
				if path == dockerPath && len(args) > 1 && args[0] == "ps" && args[1] == "-a" {
					return id, nil, true
				}
				if path == dockerPath && reflect.DeepEqual(args, []string{"inspect", id}) {
					raw := strings.ReplaceAll(managedBitcoinInspectJSON(id, lifecycleTestBitcoinCoreImageID, dataDir), appmanifest.BitcoinCoreImage, previous)
					if !running {
						raw = strings.ReplaceAll(raw, `"Running":true`, `"Running":false`)
					}
					return raw, nil, true
				}
				return baseHook(path, args)
			}
			inspection, err := manager.Inspect(context.Background(), appmanifest.BitcoinCoreID)
			want := "stopped"
			if running {
				want = "running"
			}
			if err != nil || inspection.Status != want || inspection.LegacyMigrationRequired {
				t.Fatalf("%s observation requires no legacy migration: %+v/%v", previous, inspection, err)
			}
			runner.commands = nil
			migration, err := manager.prepareLegacyBitcoinMigration(context.Background())
			if running && (err == nil || !strings.Contains(err.Error(), "stop Bitcoin Core")) {
				t.Fatalf("running previous Core must be stopped before recreation: %v", err)
			}
			if !running && (err != nil || migration != nil) {
				t.Fatalf("normal stopped upgrade entered legacy migration: %v", err)
			}
			for _, command := range runner.commands {
				for _, arg := range command.args {
					if arg == "up" || arg == "down" || arg == "commit" || arg == "rm" {
						t.Fatalf("preflight mutated runtime: %v", command)
					}
				}
			}
		}
	}
}

func TestBitcoinCoreStartupHealthFailureIsNotReportedAsSuccess(t *testing.T) {
	manager, _, _, _ := newTestBitcoinCoreLifecycleManager(t)
	failed := errors.New("RPC readiness failed")
	manager.BitcoinMigrationProbe = func(context.Context, string) error { return failed }
	if err := manager.Lifecycle(context.Background(), appmanifest.BitcoinCoreID, AppLifecycleStart, false); !errors.Is(err, failed) {
		t.Fatalf("startup returned success without RPC readiness: %v", err)
	}
}

func TestBitcoinCoreMigrationPreflightChecksBeforeStopping(t *testing.T) {
	for _, test := range []struct {
		name, image, hostIP, blocker string
		wrongID                      bool
	}{
		{name: "historical default", image: "bitcoin/bitcoin:latest", hostIP: "127.0.0.1"},
		{name: "verified digest", image: bitcoinCoreOfficialLegacy312, hostIP: "127.0.0.1"},
		{name: "mismatched image ID", image: bitcoinCoreOfficialLegacy312, hostIP: "127.0.0.1", wrongID: true, blocker: "bitcoin_legacy_image"},
		{name: "unknown digest", image: "bitcoin/bitcoin@sha256:" + strings.Repeat("c", 64), hostIP: "127.0.0.1", blocker: "bitcoin_legacy_image"},
		{name: "LAN on verified digest", image: bitcoinCoreOfficialLegacy312, hostIP: "192.0.2.25", blocker: "bitcoin_legacy_ports"},
		{name: "wildcard RPC", image: "bitcoin/bitcoin:latest", hostIP: "0.0.0.0", blocker: "bitcoin_legacy_ports"},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, runner, _, dataDir := newTestBitcoinCoreLifecycleManager(t)
			id := strings.Repeat("b", 64)
			imageID := "sha256:" + strings.Repeat("c", 64)
			baseHook := runner.hook
			runner.hook = func(path string, args []string) (string, error, bool) {
				if path == dockerPath && len(args) > 1 && args[0] == "ps" && args[1] == "-a" {
					return id, nil, true
				}
				if path == dockerPath && reflect.DeepEqual(args, []string{"inspect", id}) {
					raw := strings.Replace(legacyBitcoinInspectJSON(id, imageID, dataDir), "bitcoin/bitcoin:latest", test.image, 1)
					raw = strings.Replace(raw, `"PortBindings":{}`, `"PortBindings":{"8332/tcp":[{"HostIp":"`+test.hostIP+`","HostPort":"8332"}]}`, 1)
					return raw, nil, true
				}
				if path == dockerPath && reflect.DeepEqual(args, []string{"image", "inspect", "--format", "{{.Id}}", bitcoinCoreOfficialLegacy312}) {
					if test.wrongID {
						return "sha256:" + strings.Repeat("d", 64), nil, true
					}
					return imageID, nil, true
				}
				if isLegacyBitcoinNetworkInspect(args) {
					return legacyBitcoinNetworkInspectOutput(id), nil, true
				}
				return baseHook(path, args)
			}
			got, err := manager.Inspect(context.Background(), appmanifest.BitcoinCoreID)
			if err != nil || got.Status != "running" || !got.LegacyMigrationRequired || got.BitcoinMigrationBlocker != test.blocker {
				t.Fatalf("unexpected read-only preflight: %+v, %v", got, err)
			}
			if test.blocker != "" {
				err := manager.Lifecycle(context.Background(), appmanifest.BitcoinCoreID, AppLifecycleStart, false)
				var blocked *bitcoinLegacyMigrationError
				if !errors.As(err, &blocked) || blocked.Code != test.blocker {
					t.Fatalf("lifecycle did not reject preflight blocker %q: %v", test.blocker, err)
				}
			}
			for _, command := range runner.commands {
				for _, arg := range command.args {
					switch arg {
					case "stop", "up", "down", "rm", "commit", "pull":
						t.Fatalf("blocked/read-only preflight reached a Docker mutation: %v", command)
					}
				}
			}
		})
	}
}

func TestBitcoinCoreManagedImageDoesNotBypassPortGuard(t *testing.T) {
	for _, image := range []string{appmanifest.BitcoinCoreImage, "lightningos/bitcoin-core:31.2"} {
		for _, test := range []struct {
			name, binding string
			blocked       bool
		}{
			{name: "standard", binding: `{"HostIp":"127.0.0.1","HostPort":"8332"}`},
			{name: "LAN", binding: `{"HostIp":"127.0.0.1","HostPort":"8332"},{"HostIp":"192.0.2.25","HostPort":"8332"}`, blocked: true},
			{name: "remapped loopback", binding: `{"HostIp":"127.0.0.1","HostPort":"18332"}`, blocked: true},
		} {
			t.Run(image+"/"+test.name, func(t *testing.T) {
				manager, runner, _, dataDir := newTestBitcoinCoreLifecycleManager(t)
				id := strings.Repeat("b", 64)
				base := runner.hook
				raw := managedBitcoinInspectJSON(id, lifecycleTestBitcoinCoreImageID, dataDir)
				raw = strings.ReplaceAll(raw, appmanifest.BitcoinCoreImage, image)
				raw = strings.Replace(raw, `"Running":true`, `"Running":false`, 1)
				raw = strings.Replace(raw, `"PortBindings":{}`, `"PortBindings":{"8332/tcp":[`+test.binding+`]}`, 1)
				runner.hook = func(path string, args []string) (string, error, bool) {
					if path == dockerPath && len(args) > 1 && args[0] == "ps" && args[1] == "-a" {
						return id, nil, true
					}
					if path == dockerPath && reflect.DeepEqual(args, []string{"inspect", id}) {
						return raw, nil, true
					}
					return base(path, args)
				}
				ctx := context.Background()
				if !test.blocked {
					migration, err := manager.prepareLegacyBitcoinMigration(ctx)
					if err != nil || migration != nil {
						t.Fatalf("standard app must keep its ordinary path: %v", err)
					}
					return
				}
				got, err := manager.Inspect(ctx, appmanifest.BitcoinCoreID)
				if err != nil || got.Status != "stopped" || got.LegacyMigrationRequired || got.BitcoinMigrationBlocker != "bitcoin_legacy_ports" {
					t.Fatalf("managed image hid incompatible bindings: %+v, %v", got, err)
				}
				for _, action := range []AppLifecycleAction{AppLifecycleStart, AppLifecycleRestart} {
					err := manager.Lifecycle(ctx, appmanifest.BitcoinCoreID, action, false)
					var blocker *bitcoinLegacyMigrationError
					if !errors.As(err, &blocker) || blocker.Code != "bitcoin_legacy_ports" {
						t.Fatalf("%s did not refuse replacement: %v", action, err)
					}
				}
				for _, command := range runner.commands {
					for _, arg := range command.args {
						switch arg {
						case "stop", "up", "down", "rm", "commit", "pull":
							t.Fatalf("blocked operation reached a Docker mutation: %v", command)
						}
					}
				}
			})
		}
	}
}

func TestBitcoinCoreStopSucceedsWithoutRunningContainerOrStartupProbe(t *testing.T) {
	manager, runner, _, _ := newTestBitcoinCoreLifecycleManager(t)
	runner.containerID = ""
	manager.BitcoinMigrationProbe = func(context.Context, string) error {
		t.Fatal("Stop must not run startup health checks")
		return nil
	}
	if err := manager.Lifecycle(context.Background(), appmanifest.BitcoinCoreID, AppLifecycleStop, false); err != nil {
		t.Fatalf("successful shutdown treated as failed startup: %v", err)
	}
}

func TestBitcoinCoreStartupRejectsWrongChainOrVersion(t *testing.T) {
	for _, version := range []string{"310100", "310200"} {
		for _, chain := range []string{"main", "regtest"} {
			manager := &ComposeAppManager{Runner: &composeRecordingRunner{hook: func(_ string, args []string) (string, error, bool) {
				if args[len(args)-1] == "getblockchaininfo" {
					return `{"chain":"` + chain + `"}`, nil, true
				}
				if args[len(args)-1] == "getnetworkinfo" {
					return `{"version":` + version + `}`, nil, true
				}
				return "", nil, false
			}}}
			if err := manager.probeMigratedBitcoinCore(context.Background(), strings.Repeat("a", 64)); err == nil {
				t.Fatalf("accepted chain=%s with old version %s", chain, version)
			}
		}
	}
}
