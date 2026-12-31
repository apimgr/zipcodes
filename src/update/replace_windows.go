//go:build windows

package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	windowsHelperEnvironment    = "ZIPCODES_INTERNAL_UPDATE_HELPER"
	windowsParentEnvironment    = "ZIPCODES_INTERNAL_UPDATE_PARENT_PID"
	windowsCurrentEnvironment   = "ZIPCODES_INTERNAL_UPDATE_CURRENT"
	windowsStageEnvironment     = "ZIPCODES_INTERNAL_UPDATE_STAGE"
	windowsServerEnvironment    = "ZIPCODES_INTERNAL_UPDATE_SERVER"
	windowsDataDirEnvironment   = "ZIPCODES_INTERNAL_UPDATE_DATA_DIR"
	windowsConfigDirEnvironment = "ZIPCODES_INTERNAL_UPDATE_CONFIG_DIR"
	windowsVersionEnvironment   = "ZIPCODES_INTERNAL_UPDATE_VERSION"
	windowsServiceEnvironment   = "ZIPCODES_INTERNAL_UPDATE_WINDOWS_SERVICE"
	windowsServiceName          = "zipcodes"
)

var (
	windowsReplacementMu sync.Mutex
	windowsReplacement   *windowsReplacementRequest
)

type windowsReplacementRequest struct {
	current string
	stage   string
}

type WindowsUpdateAuditRecorder func(action, previousVersion, attemptedVersion, failureStage, reason string) error

func replaceBinary(current, staged string) error {
	current, err := filepath.Abs(current)
	if err != nil {
		return fmt.Errorf("resolve installed executable: %w", err)
	}
	stagedInfo, err := os.Lstat(staged)
	if err != nil {
		return fmt.Errorf("inspect replacement executable: %w", err)
	}
	if !stagedInfo.Mode().IsRegular() || stagedInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("replacement executable must be a regular non-symlink file")
	}
	currentInfo, err := os.Lstat(current)
	if err != nil {
		return fmt.Errorf("inspect installed executable: %w", err)
	}
	if !currentInfo.Mode().IsRegular() || currentInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("installed executable must be a regular non-symlink file")
	}
	owner, err := windowsOwner(current)
	if err != nil {
		return err
	}
	directory := filepath.Dir(current)
	candidate := current + ".candidate"
	if err := copyWindowsCandidate(staged, candidate, owner, currentInfo.Mode()); err != nil {
		return err
	}
	windowsReplacementMu.Lock()
	defer windowsReplacementMu.Unlock()
	if windowsReplacement != nil {
		_ = os.Remove(candidate)
		return errors.New("another Windows executable replacement is already pending")
	}
	if filepath.Dir(candidate) != directory {
		_ = os.Remove(candidate)
		return errors.New("replacement candidate is outside the install directory")
	}
	windowsReplacement = &windowsReplacementRequest{current: current, stage: candidate}
	return nil
}

func ScheduleWindowsReplacement(current, staged string) error {
	return replaceBinary(current, staged)
}

func setWindowsUpdateFailureContext(dataDir, configDir, version string) error {
	if !validUpdateVersion(version) {
		return errors.New("invalid Windows update failure version")
	}
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return fmt.Errorf("resolve Windows update data directory: %w", err)
	}
	if err := os.Setenv(windowsDataDirEnvironment, absolute); err != nil {
		return err
	}
	configAbsolute, err := filepath.Abs(configDir)
	if err != nil {
		return fmt.Errorf("resolve Windows update config directory: %w", err)
	}
	if err := os.Setenv(windowsConfigDirEnvironment, configAbsolute); err != nil {
		return err
	}
	if err := os.Setenv(windowsVersionEnvironment, version); err != nil {
		return err
	}
	current, err := currentExecutablePath()
	if err != nil {
		return err
	}
	return markWindowsServiceInstall(current)
}

func persistWindowsHelperFailure(cause error) error {
	dataDir := strings.TrimSpace(os.Getenv(windowsDataDirEnvironment))
	version := strings.TrimSpace(os.Getenv(windowsVersionEnvironment))
	if cause == nil || dataDir == "" || !validUpdateVersion(version) {
		return nil
	}
	reason := cause.Error()
	if len(reason) > 2048 {
		reason = reason[:2048]
	}
	return (Installer{DataDir: dataDir}).WriteWindowsHelperFailure(WindowsHelperFailure{
		Version: version, FailureStage: "replacement", Reason: reason,
	})
}

func RestartWindowsReplacement(args, environment []string) error {
	return restartSelfWithEnvironment(args, environment)
}

func copyWindowsCandidate(source, destination, owner string, mode os.FileMode) error {
	if _, err := os.Lstat(destination); err == nil {
		return errors.New("a Windows replacement candidate already exists")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect Windows replacement candidate: %w", err)
	}
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open replacement executable: %w", err)
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return fmt.Errorf("create protected replacement candidate: %w", err)
	}
	removeCandidate := true
	defer func() {
		_ = output.Close()
		if removeCandidate {
			_ = os.Remove(destination)
		}
	}()
	if _, err := io.Copy(output, input); err != nil {
		return fmt.Errorf("copy replacement executable: %w", err)
	}
	if err := output.Sync(); err != nil {
		return fmt.Errorf("sync replacement executable: %w", err)
	}
	if err := output.Close(); err != nil {
		return fmt.Errorf("close replacement executable: %w", err)
	}
	if err := os.Chmod(destination, mode.Perm()); err != nil {
		return fmt.Errorf("preserve replacement executable mode: %w", err)
	}
	if err := setFileOwner(destination, owner); err != nil {
		return fmt.Errorf("preserve replacement executable owner: %w", err)
	}
	removeCandidate = false
	return nil
}

func RestartSelf() error {
	return restartSelfWithArgs(os.Args[1:])
}

func RestartSelfWithUpdateAttempt(version string) error {
	if !validUpdateVersion(version) {
		return fmt.Errorf("invalid update attempt version %q", version)
	}
	return restartSelfWithEnvironment(os.Args[1:], restartEnvironment(version, false))
}

func RestartSelfWithoutUpdateAttempt() error {
	return restartSelfWithEnvironment(os.Args[1:], restartEnvironment("", true))
}

func restartSelfWithArgs(args []string) error {
	return restartSelfWithEnvironment(args, os.Environ())
}

func restartSelfWithEnvironment(args, environment []string) error {
	windowsReplacementMu.Lock()
	request := windowsReplacement
	windowsReplacement = nil
	windowsReplacementMu.Unlock()
	if request != nil {
		return launchWindowsReplacementHelper(request, args, environment)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	cmd.Env = environment
	return cmd.Start()
}

func launchWindowsReplacementHelper(request *windowsReplacementRequest, args, environment []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if filepath.Clean(exe) != filepath.Clean(request.current) {
		return errors.New("Windows replacement does not target the running executable")
	}
	parent := strconv.Itoa(os.Getpid())
	helperEnvironment := removeEnvironmentKeys(environment, windowsHelperEnvironment, windowsParentEnvironment, windowsCurrentEnvironment, windowsStageEnvironment)
	helperEnvironment = append(helperEnvironment,
		windowsHelperEnvironment+"=1",
		windowsParentEnvironment+"="+parent,
		windowsCurrentEnvironment+"="+request.current,
		windowsStageEnvironment+"="+request.stage,
	)
	cmd := exec.Command(exe, args...)
	cmd.Env = helperEnvironment
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Start()
}

func removeEnvironmentKeys(environment []string, keys ...string) []string {
	filtered := make([]string, 0, len(environment)+len(keys))
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		remove := false
		for _, candidate := range keys {
			if strings.EqualFold(key, candidate) {
				remove = true
				break
			}
		}
		if !remove {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func RunWindowsReplacementHelper() (bool, error) {
	return RunWindowsReplacementHelperWithAudit(nil)
}

func RunWindowsReplacementHelperWithAudit(recordAudit WindowsUpdateAuditRecorder) (bool, error) {
	if os.Getenv(windowsHelperEnvironment) != "1" {
		return false, nil
	}
	fail := func(cause error) (bool, error) {
		if persistErr := persistWindowsHelperFailure(cause); persistErr != nil {
			cause = errors.Join(cause, fmt.Errorf("persist update failure for next startup: %w", persistErr))
		}
		return true, cause
	}
	current, err := filepath.Abs(os.Getenv(windowsCurrentEnvironment))
	if err != nil || current == "." {
		return fail(errors.New("Windows replacement request has an invalid executable path"))
	}
	executable, err := os.Executable()
	if err != nil || filepath.Clean(executable) != filepath.Clean(current) {
		return fail(errors.New("Windows replacement request does not match this executable"))
	}
	candidate := current + ".candidate"
	if filepath.Clean(os.Getenv(windowsStageEnvironment)) != filepath.Clean(candidate) {
		return fail(errors.New("Windows replacement request has an invalid candidate path"))
	}
	if _, _, err := inspectWindowsReplacementPaths(current, candidate); err != nil {
		return fail(err)
	}
	parentID, err := strconv.ParseUint(os.Getenv(windowsParentEnvironment), 10, 32)
	if err != nil || parentID == 0 || parentID == uint64(os.Getpid()) {
		return fail(errors.New("Windows replacement request has an invalid parent process"))
	}
	service, serviceWasRunning, err := stopWindowsServiceForReplacement(os.Getenv(windowsServiceEnvironment) == "1")
	if err != nil {
		return fail(err)
	}
	if service != nil {
		defer service.Close()
	}
	if err := waitForWindowsParent(uint32(parentID)); err != nil {
		return failAndRestart(service, serviceWasRunning, err)
	}
	if err := replaceWindowsUnlocked(current, candidate); err != nil {
		return failAndRestart(service, serviceWasRunning, err)
	}
	attempt := restartAttemptFromEnvironment(os.Environ())
	if service != nil {
		if attempt != "" {
			dataDir := strings.TrimSpace(os.Getenv(windowsDataDirEnvironment))
			configDir := strings.TrimSpace(os.Getenv(windowsConfigDirEnvironment))
			if dataDir == "" || configDir == "" {
				return fail(errors.New("Windows update attempt context is incomplete"))
			}
			installer := Installer{DataDir: dataDir, ConfigDir: configDir, CurrentVersion: attempt, StartedElevated: true}
			if err := installer.SetWindowsPendingAttempt(attempt); err != nil {
				return fail(fmt.Errorf("persist Windows update attempt marker: %w", err))
			}
		}
		if attempt == "" {
			if err := service.Start(); err != nil {
				return fail(fmt.Errorf("start updated Windows service: %w", err))
			}
			return true, nil
		}
		installer := Installer{DataDir: strings.TrimSpace(os.Getenv(windowsDataDirEnvironment)), ConfigDir: strings.TrimSpace(os.Getenv(windowsConfigDirEnvironment)), CurrentVersion: attempt, StartedElevated: true}
		if err := service.Start(); err != nil {
			return true, rollbackWindowsServiceUpdate(installer, service, recordAudit, "service_start", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		readyErr := installer.WaitForUpdateReady(ctx, attempt, 250*time.Millisecond)
		cancel()
		if readyErr != nil {
			return true, rollbackWindowsServiceUpdate(installer, service, recordAudit, "readiness_timeout", readyErr)
		}
		previousVersion, pendingAttempt, found, err := installer.PendingVersions()
		if err != nil || !found || pendingAttempt != attempt {
			if err == nil {
				err = errors.New("pending update metadata does not match the ready candidate")
			}
			return fail(err)
		}
		if recordAudit == nil {
			return fail(errors.New("required Windows update audit recorder is unavailable"))
		}
		if err := recordAudit("update.installed", previousVersion, attempt, "", ""); err != nil {
			return fail(fmt.Errorf("record installed update audit event: %w", err))
		}
		result, err := installer.RecoverPendingUpdate("")
		if err != nil || !result.Finalized {
			if err == nil {
				err = errors.New("ready Windows update was not finalized")
			}
			return fail(err)
		}
		return true, nil
	}
	environment := removeEnvironmentKeys(os.Environ(), windowsHelperEnvironment, windowsParentEnvironment, windowsCurrentEnvironment, windowsStageEnvironment, windowsServerEnvironment, windowsServiceEnvironment, windowsDataDirEnvironment, windowsConfigDirEnvironment, windowsVersionEnvironment)
	if attempt != "" {
		environment = restartEnvironment(attempt, false)
	} else {
		environment = restartEnvironment("", true)
	}
	environment = removeEnvironmentKeys(environment, windowsHelperEnvironment, windowsParentEnvironment, windowsCurrentEnvironment, windowsStageEnvironment, windowsServerEnvironment, windowsServiceEnvironment, windowsDataDirEnvironment, windowsConfigDirEnvironment, windowsVersionEnvironment)
	cmd := exec.Command(current, os.Args[1:]...)
	cmd.Env = environment
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	return true, nil
}

func failAndRestart(service windowsServiceStarter, wasRunning bool, cause error) (bool, error) {
	if persistErr := persistWindowsHelperFailure(cause); persistErr != nil {
		cause = errors.Join(cause, fmt.Errorf("persist update failure for next startup: %w", persistErr))
	}
	return true, restartWindowsServiceAfterFailure(service, wasRunning, cause)
}

func rollbackWindowsServiceUpdate(installer Installer, service windowsServiceStarter, recordAudit WindowsUpdateAuditRecorder, failureStage string, cause error) error {
	if service == nil || recordAudit == nil {
		return errors.Join(cause, errors.New("Windows update rollback dependencies are unavailable"))
	}
	stopService, _, err := stopWindowsServiceForReplacement(true)
	if err != nil {
		return errors.Join(cause, fmt.Errorf("stop failed Windows update candidate: %w", err))
	}
	if stopService != nil {
		defer stopService.Close()
	}
	previousVersion, attemptedVersion, found, err := installer.PendingVersions()
	if err != nil || !found || attemptedVersion != installer.CurrentVersion {
		if err == nil {
			err = errors.New("pending Windows update metadata is unavailable for rollback")
		}
		return errors.Join(cause, err)
	}
	reason := "updated Windows service did not reach readiness"
	if failureStage == "service_start" {
		reason = "updated Windows service did not start"
	}
	if err := recordAudit("update.rollback_started", previousVersion, attemptedVersion, failureStage, reason); err != nil {
		return errors.Join(cause, fmt.Errorf("record Windows update rollback start: %w", err))
	}
	if err := restoreWindowsPendingSnapshot(installer); err != nil {
		rollbackReason := "previous executable could not be restored"
		if auditErr := recordAudit("update.rollback_failed", previousVersion, attemptedVersion, "rollback_restore", rollbackReason); auditErr != nil {
			err = errors.Join(err, fmt.Errorf("record Windows rollback failure: %w", auditErr))
		}
		if persistErr := persistWindowsHelperFailure(errors.New(rollbackReason)); persistErr != nil {
			err = errors.Join(err, fmt.Errorf("persist Windows rollback failure: %w", persistErr))
		}
		return errors.Join(cause, fmt.Errorf("restore previous Windows executable: %w", err))
	}
	if err := recordAudit("update.rolled_back", previousVersion, attemptedVersion, failureStage, reason); err != nil {
		return errors.Join(cause, fmt.Errorf("record completed Windows rollback: %w", err))
	}
	if err := installer.WriteWindowsRollbackNotice(WindowsRollbackNotice{
		PreviousVersion: previousVersion, AttemptedVersion: attemptedVersion,
		FailureStage: failureStage, Reason: reason,
	}); err != nil {
		return errors.Join(cause, fmt.Errorf("persist Windows rollback notification: %w", err))
	}
	current, files, _, err := installer.pendingPaths()
	if err != nil {
		return errors.Join(cause, err)
	}
	if err := installer.clearPendingUpdate(files, attemptedVersion, false); err != nil {
		return errors.Join(cause, fmt.Errorf("clear completed Windows rollback state for %s: %w", filepath.Base(current), err))
	}
	if err := service.Start(); err != nil {
		return errors.Join(cause, fmt.Errorf("start restored Windows service: %w", err))
	}
	return cause
}

func restoreWindowsPendingSnapshot(installer Installer) error {
	current, files, target, err := installer.pendingPaths()
	if err != nil {
		return err
	}
	metadata, err := readRollbackMetadata(files, target)
	if err != nil {
		return err
	}
	staged, err := copyBesideExecutable(current, files.binary)
	if err != nil {
		return fmt.Errorf("copy verified previous executable: %w", err)
	}
	defer func() { _ = os.Remove(staged) }()
	candidate := current + ".candidate"
	if _, err := os.Lstat(candidate); err == nil {
		return errors.New("Windows rollback candidate already exists")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect Windows rollback candidate: %w", err)
	}
	if err := os.Rename(staged, candidate); err != nil {
		return fmt.Errorf("stage verified previous executable: %w", err)
	}
	if err := setFileOwner(candidate, metadata.Owner); err != nil {
		_ = os.Remove(candidate)
		return fmt.Errorf("restore previous executable owner: %w", err)
	}
	if err := os.Chmod(candidate, os.FileMode(metadata.Mode)); err != nil {
		_ = os.Remove(candidate)
		return fmt.Errorf("restore previous executable mode: %w", err)
	}
	if err := replaceWindowsUnlocked(current, candidate); err != nil {
		return err
	}
	if err := os.Remove(current + ".old"); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove failed Windows candidate: %w", err)
	}
	return nil
}

type windowsServiceStarter interface {
	Start(args ...string) error
}

func windowsServiceDoesNotExist(err error) bool {
	return errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST)
}

func restartWindowsServiceAfterFailure(service windowsServiceStarter, wasRunning bool, cause error) error {
	if !wasRunning || service == nil {
		return cause
	}
	if err := service.Start(); err != nil {
		return errors.Join(cause, fmt.Errorf("restart Windows service after failed replacement: %w", err))
	}
	return cause
}

func restartAttemptFromEnvironment(environment []string) string {
	for _, entry := range environment {
		key, value, found := strings.Cut(entry, "=")
		if found && key == UpdateAttemptEnvironment {
			return value
		}
	}
	return ""
}

func markWindowsServiceInstall(current string) error {
	manager, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("inspect Windows service update target: %w", err)
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(windowsServiceName)
	if err != nil {
		if windowsServiceDoesNotExist(err) {
			return os.Unsetenv(windowsServiceEnvironment)
		}
		return fmt.Errorf("inspect Windows service update target: %w", err)
	}
	defer service.Close()
	configuration, err := service.Config()
	if err != nil {
		return fmt.Errorf("read Windows service executable path: %w", err)
	}
	servicePath, err := windowsServiceExecutablePath(configuration.BinaryPathName)
	if err != nil {
		return err
	}
	if !strings.EqualFold(filepath.Clean(servicePath), filepath.Clean(current)) {
		return os.Unsetenv(windowsServiceEnvironment)
	}
	return os.Setenv(windowsServiceEnvironment, "1")
}

func windowsServiceExecutablePath(command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", errors.New("Windows service executable path is empty")
	}
	path := command
	if command[0] == '"' {
		closingQuote := strings.IndexByte(command[1:], '"')
		if closingQuote < 0 {
			return "", errors.New("Windows service executable path has unmatched quotes")
		}
		path = command[1 : closingQuote+1]
	} else if _, err := os.Stat(command); err != nil {
		if separator := strings.IndexAny(command, " \t"); separator >= 0 {
			path = command[:separator]
		}
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve Windows service executable path: %w", err)
	}
	return absolute, nil
}

func waitForWindowsParent(pid uint32) error {
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return fmt.Errorf("open updater process: %w", err)
	}
	defer func() { _ = windows.CloseHandle(process) }()
	result, err := windows.WaitForSingleObject(process, uint32((2 * time.Minute).Milliseconds()))
	if err != nil {
		return fmt.Errorf("wait for updater process: %w", err)
	}
	if result != uint32(windows.WAIT_OBJECT_0) {
		return errors.New("updater process did not stop before the replacement deadline")
	}
	return nil
}

func stopWindowsServiceForReplacement(isServerProcess bool) (*mgr.Service, bool, error) {
	if !isServerProcess {
		return nil, false, nil
	}
	manager, err := mgr.Connect()
	if err != nil {
		return nil, false, fmt.Errorf("connect to Windows service manager: %w", err)
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(windowsServiceName)
	if err != nil {
		if windowsServiceDoesNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("open Windows service for replacement: %w", err)
	}
	status, err := service.Query()
	if err != nil {
		_ = service.Close()
		return nil, false, fmt.Errorf("query Windows service before update: %w", err)
	}
	if status.State == svc.Stopped {
		return service, false, nil
	}
	if windowsServiceNeedsStop(status.State) {
		if _, err := service.Control(svc.Stop); err != nil {
			_ = service.Close()
			return nil, false, fmt.Errorf("stop Windows service before replacement: %w", err)
		}
	}
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		status, err = service.Query()
		if err != nil {
			_ = service.Close()
			return nil, false, fmt.Errorf("wait for Windows service to stop: %w", err)
		}
		if status.State == svc.Stopped {
			return service, true, nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	_ = service.Close()
	return nil, false, errors.New("Windows service did not stop before the replacement deadline")
}

func windowsServiceNeedsStop(state svc.State) bool {
	return state != svc.Stopped && state != svc.StopPending
}

// MarkWindowsServerProcess marks the server process for the replacement helper.
func MarkWindowsServerProcess() error {
	return os.Setenv(windowsServerEnvironment, "1")
}

// MarkWindowsServiceProcess marks a process confirmed by the Service Control Manager.
func MarkWindowsServiceProcess() error {
	return os.Setenv(windowsServiceEnvironment, "1")
}

func WindowsServiceProcess() bool {
	return os.Getenv(windowsServiceEnvironment) == "1"
}

func replaceWindowsUnlocked(current, candidate string) error {
	currentOwner, currentMode, err := inspectWindowsReplacementPaths(current, candidate)
	if err != nil {
		return err
	}
	old := current + ".old"
	if _, err := os.Lstat(old); err == nil {
		if err := os.Remove(old); err != nil {
			return fmt.Errorf("remove prior Windows executable backup: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect prior Windows executable backup: %w", err)
	}
	if err := os.Rename(current, old); err != nil {
		return fmt.Errorf("unlock installed executable: %w", err)
	}
	if err := os.Rename(candidate, current); err != nil {
		if rollbackErr := os.Rename(old, current); rollbackErr != nil {
			return errors.Join(fmt.Errorf("install replacement executable: %w", err), fmt.Errorf("restore original executable: %w", rollbackErr))
		}
		return fmt.Errorf("install replacement executable: %w", err)
	}
	if err := setFileOwner(current, currentOwner); err != nil {
		return rollbackWindowsReplacement(current, candidate, old, fmt.Errorf("restore installed executable owner: %w", err))
	}
	if err := os.Chmod(current, currentMode.Perm()); err != nil {
		return rollbackWindowsReplacement(current, candidate, old, fmt.Errorf("restore installed executable mode: %w", err))
	}
	installedInfo, err := os.Lstat(current)
	if err != nil || !installedInfo.Mode().IsRegular() || !sameWindowsMode(installedInfo.Mode(), currentMode) {
		if err == nil {
			err = fmt.Errorf("replacement executable mode changed from %v to %v", currentMode.Perm(), installedInfo.Mode().Perm())
		}
		return rollbackWindowsReplacement(current, candidate, old, fmt.Errorf("verify installed executable mode: %w", err))
	}
	installedOwner, err := windowsOwner(current)
	if err != nil || installedOwner != currentOwner {
		if err == nil {
			err = errors.New("replacement executable owner changed")
		}
		return rollbackWindowsReplacement(current, candidate, old, fmt.Errorf("verify installed executable owner: %w", err))
	}
	return nil
}

func rollbackWindowsReplacement(current, candidate, old string, cause error) error {
	candidateErr := os.Rename(current, candidate)
	rollbackErr := os.Rename(old, current)
	return errors.Join(cause, candidateErr, rollbackErr)
}

func inspectWindowsReplacementPaths(current, candidate string) (string, os.FileMode, error) {
	if filepath.Dir(current) != filepath.Dir(candidate) || candidate != current+".candidate" {
		return "", 0, errors.New("replacement candidate must be beside the installed executable")
	}
	var currentMode os.FileMode
	for _, path := range []string{current, candidate} {
		info, err := os.Lstat(path)
		if err != nil {
			return "", 0, fmt.Errorf("inspect Windows replacement path: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return "", 0, errors.New("Windows replacement paths must be regular non-symlink files")
		}
		if path == current {
			currentMode = info.Mode()
		} else if !sameWindowsMode(info.Mode(), currentMode) {
			return "", 0, errors.New("replacement candidate mode does not match the installed executable")
		}
	}
	currentOwner, err := windowsOwner(current)
	if err != nil {
		return "", 0, err
	}
	candidateOwner, err := windowsOwner(candidate)
	if err != nil || candidateOwner != currentOwner {
		return "", 0, errors.New("replacement candidate has an unexpected owner")
	}
	return currentOwner, currentMode, nil
}

func sameWindowsMode(left, right os.FileMode) bool {
	return left.Perm()&0o200 == right.Perm()&0o200
}

func ApplyWindowsServiceArguments(args []string) error {
	if err := os.Unsetenv(UpdateAttemptEnvironment); err != nil {
		return err
	}
	if len(args) != 0 {
		return errors.New("unexpected Windows service arguments")
	}
	return nil
}

func CleanupOldBinary() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	for _, path := range []string{exe + ".old", exe + ".candidate"} {
		err = os.Remove(path)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
