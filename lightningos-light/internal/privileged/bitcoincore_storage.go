package privileged

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"lightningos-light/internal/appmanifest"
)

const (
	bitcoinCoreStorageDataDirFile = "storage-data-dir"
	bitcoinCoreStorageIDFile      = "storage-id"
	bitcoinCoreStorageMinFreeKiB  = uint64(10 * 1024 * 1024)
	// Reusing the same enrolled volume does not allocate a second blockchain.
	// Keep an operational reserve; Core also checks its own write requirements.
	bitcoinCoreStorageExistingMinFreeKiB = uint64(1024 * 1024)
	defaultLegacyBitcoinStorageID        = "/var/lib/lightningos/apps-data/bitcoincore/storage_id"
)

var errBitcoinStorageSpaceLow = errors.New("bitcoin storage has insufficient free space")
var errBitcoinStorageTargetMismatch = errors.New("the selected Bitcoin Core directory differs from the registered directory")
var errBitcoinStorageRebindBlocked = errors.New("uninstall Bitcoin Core and remove any remaining App Store containers before changing its storage")

const ErrorCodeBitcoinStorageTargetMismatch = "bitcoin_storage_target_mismatch"
const ErrorCodeBitcoinStorageRebindBlocked = "bitcoin_storage_rebind_blocked"

type bitcoinCoreEnrollment struct {
	dataDir string
	id      string
	rebound bool
}

type BitcoinCoreStorageManager struct {
	PrivilegedAppsRoot  string
	LegacyStorageIDPath string
	MinFreeKiB          uint64
}

func NewBitcoinCoreStorageManager() *BitcoinCoreStorageManager {
	return &BitcoinCoreStorageManager{}
}

func (manager *BitcoinCoreStorageManager) Ensure(ctx context.Context, dataDir string, dryRun bool) (BitcoinCoreStorageState, error) {
	return manager.ensure(ctx, dataDir, dryRun, nil)
}

func (manager *BitcoinCoreStorageManager) ensure(ctx context.Context, dataDir string, dryRun bool, authorizeRebind func(context.Context) error) (BitcoinCoreStorageState, error) {
	normalized, _, err := manager.validateTarget(dataDir)
	if err != nil {
		return BitcoinCoreStorageState{}, err
	}
	if dryRun {
		return BitcoinCoreStorageState{Status: "validated"}, nil
	}
	root := manager.storageRoot()
	if err := ensureDirectoryTreeNoSymlink(root, 0700); err != nil {
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage metadata root is unsafe")
	}
	if err := validateRootOwnedDirectory(root, 0700); err != nil {
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage metadata root is not root-only")
	}

	dataDirPath := filepath.Join(root, bitcoinCoreStorageDataDirFile)
	storageIDPath := filepath.Join(root, bitcoinCoreStorageIDFile)
	enrollment, enrollErr := readBitcoinCoreEnrollment(root)
	existing := enrollErr == nil
	if enrollErr != nil && !os.IsNotExist(enrollErr) {
		return BitcoinCoreStorageState{}, enrollErr
	}
	rebind := existing && enrollment.dataDir != normalized
	if existing && enrollment.rebound && !rebind {
		// Do not bless a different disk that later appears at the same mount
		// path. Once switched, only the already marked volume may be reused.
		if err := validateBitcoinCoreStorageMarker(normalized, enrollment.id, true); err != nil {
			return BitcoinCoreStorageState{}, err
		}
		return BitcoinCoreStorageState{Status: "ready"}, nil
	}
	if rebind {
		oldDir, err := appmanifest.NormalizeBitcoinCoreDataDir(enrollment.dataDir)
		if err != nil || oldDir != enrollment.dataDir {
			return BitcoinCoreStorageState{}, errors.New("registered bitcoin storage path is invalid")
		}
		if authorizeRebind == nil {
			return BitcoinCoreStorageState{}, errBitcoinStorageTargetMismatch
		}
		if err := authorizeRebind(ctx); err != nil {
			return BitcoinCoreStorageState{}, err
		}
		oldInfo, oldErr := os.Stat(enrollment.dataDir)
		newInfo, newErr := os.Stat(normalized)
		if oldErr == nil && newErr == nil && os.SameFile(oldInfo, newInfo) {
			return BitcoinCoreStorageState{}, errBitcoinStorageRebindBlocked
		}
	}

	if err := os.MkdirAll(normalized, 0750); err != nil {
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage directory creation failed")
	}
	if err := ensureDirectoryTreeNoSymlink(normalized, 0750); err != nil {
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage path became unsafe")
	}
	if rebind {
		if _, _, err := manager.validateTarget(normalized); err != nil {
			return BitcoinCoreStorageState{}, err
		}
	}
	if err := os.Chown(normalized, 101, 101); err != nil {
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage ownership update failed")
	}
	if err := manager.validateFreeSpace(normalized); err != nil {
		return BitcoinCoreStorageState{}, err
	}

	storageID := enrollment.id
	if rebind {
		return manager.commitRebind(root, normalized)
	}
	if existing {
		// Keep the expected ID and the volume marker aligned for a legacy
		// container that may still be running until the confirmed cutover.
		if err := syncLegacyBitcoinCoreStorageID(manager.legacyStorageIDPath(), storageID); err != nil {
			return BitcoinCoreStorageState{}, err
		}
		if err := writeBitcoinCoreStorageMarker(normalized, storageID); err != nil {
			return BitcoinCoreStorageState{}, err
		}
		return BitcoinCoreStorageState{Status: "ready"}, nil
	}

	legacyID, legacyExists, legacyErr := readLegacyBitcoinCoreStorageID(manager.legacyStorageIDPath(), normalized)
	if legacyErr != nil {
		return BitcoinCoreStorageState{}, legacyErr
	}
	if legacyExists {
		if validStorageID(legacyID) {
			storageID = legacyID
		} else {
			// Releases through 0.5.2 generated a 24-byte RawURL Base64 token.
			// Convert that enrolled identity once instead of weakening the
			// broker's managed 48-character hexadecimal format.
			storageID, err = newBitcoinCoreStorageID()
			if err != nil {
				return BitcoinCoreStorageState{}, errors.New("bitcoin storage identity migration failed")
			}
		}
	} else {
		storageID, err = newBitcoinCoreStorageID()
		if err != nil {
			return BitcoinCoreStorageState{}, errors.New("bitcoin storage identity generation failed")
		}
	}
	if err := writeAtomicRegularFile(dataDirPath, []byte(normalized+"\n"), 0600); err != nil {
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage target persistence failed")
	}
	if err := writeAtomicRegularFile(storageIDPath, []byte(storageID+"\n"), 0600); err != nil {
		if removeErr := os.Remove(dataDirPath); removeErr != nil && !os.IsNotExist(removeErr) {
			return BitcoinCoreStorageState{}, errors.New("bitcoin storage metadata rollback failed")
		}
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage identity persistence failed")
	}
	if err := syncLegacyBitcoinCoreStorageID(manager.legacyStorageIDPath(), storageID); err != nil {
		return BitcoinCoreStorageState{}, err
	}
	if err := writeBitcoinCoreStorageMarker(normalized, storageID); err != nil {
		return BitcoinCoreStorageState{}, err
	}
	return BitcoinCoreStorageState{Status: "ready"}, nil
}

func (manager *BitcoinCoreStorageManager) commitRebind(root, dataDir string) (BitcoinCoreStorageState, error) {
	id, err := newBitcoinCoreStorageID()
	if err != nil {
		return BitcoinCoreStorageState{}, err
	}
	if err := writeBitcoinCoreStorageMarker(dataDir, id); err != nil {
		return BitcoinCoreStorageState{}, err
	}
	// Publish the new path and identity together, only after preparing its
	// marker. The previous disk and the old two-file record are untouched.
	// If interrupted here the old enrollment still works and the user can retry.
	path := filepath.Join(root, appmanifest.BitcoinCoreStorageEnrollmentFile)
	if err := writeAtomicRegularFile(path, []byte(dataDir+"\n"+id+"\n"), 0600); err != nil {
		return BitcoinCoreStorageState{}, errors.New("bitcoin storage replacement persistence failed")
	}
	return BitcoinCoreStorageState{Status: "ready"}, nil
}

func readBitcoinCoreEnrollment(root string) (bitcoinCoreEnrollment, error) {
	path := filepath.Join(root, appmanifest.BitcoinCoreStorageEnrollmentFile)
	var entry bitcoinCoreEnrollment
	if err := validateRootOwnedRegularFile(path, 0600); err == nil {
		raw, err := readRegularFile(path, 4096)
		dir, id, split := strings.Cut(strings.TrimSuffix(string(raw), "\n"), "\n")
		if err != nil || !split {
			return entry, errors.New("bitcoin storage enrollment is invalid")
		}
		entry = bitcoinCoreEnrollment{dataDir: dir, id: id, rebound: true}
	} else if !os.IsNotExist(err) {
		return entry, errors.New("bitcoin storage enrollment is unsafe")
	} else {
		dir, dirErr := readStorageMetadata(filepath.Join(root, bitcoinCoreStorageDataDirFile))
		id, idErr := readStorageMetadata(filepath.Join(root, bitcoinCoreStorageIDFile))
		if os.IsNotExist(dirErr) && os.IsNotExist(idErr) {
			return entry, os.ErrNotExist
		}
		if dirErr != nil || idErr != nil {
			return entry, errors.New("bitcoin storage metadata is incomplete or unsafe")
		}
		entry = bitcoinCoreEnrollment{dataDir: dir, id: id}
	}
	if !validStorageID(entry.id) {
		return bitcoinCoreEnrollment{}, errors.New("bitcoin storage enrollment is invalid")
	}
	if entry.rebound {
		normalized, err := appmanifest.NormalizeBitcoinCoreDataDir(entry.dataDir)
		if err != nil || normalized != entry.dataDir {
			return bitcoinCoreEnrollment{}, errors.New("bitcoin storage enrollment is invalid")
		}
	}
	return entry, nil
}

func (manager *BitcoinCoreStorageManager) legacyStorageIDPath() string {
	if strings.TrimSpace(manager.LegacyStorageIDPath) != "" {
		return manager.LegacyStorageIDPath
	}
	return defaultLegacyBitcoinStorageID
}

func (manager *BitcoinCoreStorageManager) validateTarget(dataDir string) (string, string, error) {
	normalized, err := appmanifest.NormalizeBitcoinCoreDataDir(dataDir)
	if err != nil || normalized != dataDir {
		return "", "", errors.New("bitcoin storage target is not canonical")
	}
	nearest, err := nearestExistingDirectory(normalized)
	if err != nil {
		return "", "", errors.New("bitcoin storage parent is unavailable")
	}
	if err := validateExistingDirectoryTree(nearest); err != nil {
		return "", "", errors.New("bitcoin storage path contains an unsafe component")
	}
	if normalized != appmanifest.BitcoinCoreDefaultDataDir {
		rootDevice, err := storageDeviceID("/")
		if err != nil {
			return "", "", errors.New("root storage identity is unavailable")
		}
		targetDevice, err := storageDeviceID(nearest)
		if err != nil || targetDevice == rootDevice {
			return "", "", errors.New("custom bitcoin storage must be on a mounted non-root filesystem")
		}
	}
	if err := manager.validateFreeSpace(nearest); err != nil {
		return "", "", err
	}
	return normalized, nearest, nil
}

func (manager *BitcoinCoreStorageManager) validateFreeSpace(path string) error {
	minimum := manager.MinFreeKiB
	if minimum == 0 {
		minimum = bitcoinCoreStorageMinFreeKiB
	}
	available, err := storageAvailableKiB(path)
	if err != nil {
		return errors.New("bitcoin storage free space is unavailable")
	}
	if available >= minimum {
		return nil
	}
	if available >= bitcoinCoreStorageExistingMinFreeKiB && manager.hasMatchingEnrolledVolume(path) {
		return nil
	}
	return errBitcoinStorageSpaceLow
}

func (manager *BitcoinCoreStorageManager) hasMatchingEnrolledVolume(dataDir string) bool {
	root := manager.storageRoot()
	if validateExistingDirectoryTree(dataDir) != nil || validateExistingDirectoryTree(root) != nil ||
		validateRootOwnedDirectory(root, 0700) != nil {
		return false
	}
	entry, err := readBitcoinCoreEnrollment(root)
	if err != nil || entry.dataDir != dataDir {
		return false
	}
	// Reuse the strict ownership/mode/content checks, without creating or
	// repairing a marker. Missing, swapped or partial enrollment stays subject
	// to the initial-install reserve and cannot opt into the restart policy.
	return validateBitcoinCoreStorageMarker(dataDir, entry.id, true) == nil
}

func (manager *BitcoinCoreStorageManager) storageRoot() string {
	root := manager.PrivilegedAppsRoot
	if root == "" {
		root = defaultPrivilegedAppsRoot
	}
	return filepath.Join(root, appmanifest.BitcoinCoreID)
}

func nearestExistingDirectory(path string) (string, error) {
	current := filepath.Clean(path)
	for {
		info, err := os.Lstat(current)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return "", errors.New("nearest storage parent is not a regular directory")
			}
			return current, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", errors.New("no existing storage parent")
		}
		current = parent
	}
}

func validateExistingDirectoryTree(path string) error {
	clean := filepath.Clean(path)
	for current := clean; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("invalid storage directory tree")
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
	}
}

func readStorageMetadata(path string) (string, error) {
	if err := validateRootOwnedRegularFile(path, 0600); err != nil {
		return "", err
	}
	raw, err := readRegularFile(path, 4096)
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(raw))
	if value == "" || strings.ContainsAny(value, "\r\n") {
		return "", errors.New("invalid bitcoin storage metadata")
	}
	return value, nil
}

func newBitcoinCoreStorageID() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func validStorageID(value string) bool {
	if len(value) != 48 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validLegacyStorageID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' && char != '_' {
			return false
		}
	}
	return true
}

func writeBitcoinCoreStorageMarker(dataDir string, storageID string) error {
	if !validStorageID(storageID) {
		return errors.New("bitcoin storage identity is invalid")
	}
	marker := filepath.Join(dataDir, appmanifest.BitcoinCoreStorageMarker)
	if err := writeAtomicRegularFile(marker, []byte(storageID+"\n"), 0640); err != nil {
		return errors.New("bitcoin storage marker write failed")
	}
	if err := os.Chown(marker, 0, 101); err != nil {
		return errors.New("bitcoin storage marker ownership update failed")
	}
	if err := os.Chmod(marker, 0640); err != nil {
		return errors.New("bitcoin storage marker mode update failed")
	}
	return nil
}
