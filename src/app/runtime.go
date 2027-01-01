package app

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/apimgr/zipcodes/src/backup"
	"github.com/apimgr/zipcodes/src/cache"
	"github.com/apimgr/zipcodes/src/common/specversion"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/database"
	"github.com/apimgr/zipcodes/src/geoip"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/apimgr/zipcodes/src/mode"
	"github.com/apimgr/zipcodes/src/notification"
	"github.com/apimgr/zipcodes/src/overlay"
	"github.com/apimgr/zipcodes/src/paths"
	"github.com/apimgr/zipcodes/src/scheduler"
	projectsecurity "github.com/apimgr/zipcodes/src/security"
	"github.com/apimgr/zipcodes/src/server"
	processsignal "github.com/apimgr/zipcodes/src/signal"
	sslmanager "github.com/apimgr/zipcodes/src/ssl"
	"github.com/apimgr/zipcodes/src/svcmgr"
	updatepkg "github.com/apimgr/zipcodes/src/update"
)

type startupFailure struct{ err error }

func absoluteBackupDirectory(path string, absolute func(string) (string, error)) (string, error) {
	resolved, err := absolute(path)
	if err != nil {
		return path, err
	}
	return resolved, nil
}

func runtimeFatalExit(code int, format string, args ...any) {
	panic(startupFailure{err: StartupError{Code: code, Err: fmt.Errorf(format, args...)}})
}

func secretStringEqual(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

func sameSecretLokiMetrics(left, right config.SecretRootLokiMetrics) bool {
	return secretStringEqual(left.Token.Push, right.Token.Push) &&
		secretStringEqual(left.Token.Pull, right.Token.Pull) &&
		secretStringEqual(left.Username, right.Username) &&
		secretStringEqual(left.Password, right.Password)
}

func sameSecretLokiLogging(left, right config.SecretLoggingConfig) bool {
	leftAuth := left.Remote.Loki.Auth
	rightAuth := right.Remote.Loki.Auth
	return secretStringEqual(leftAuth.BearerToken, rightAuth.BearerToken) &&
		secretStringEqual(leftAuth.Username, rightAuth.Username) &&
		secretStringEqual(leftAuth.Password, rightAuth.Password)
}

func sslManagerReloadRequired(previous, next *config.ServerConfig) bool {
	return !reflect.DeepEqual(previous.Server.SSL.LetsEncrypt, next.Server.SSL.LetsEncrypt) ||
		!secretStringEqual(previous.Secrets.Server.Security.EncryptionKey, next.Secrets.Server.Security.EncryptionKey)
}

func sslManagerConfigForReload(previous, next *config.ServerConfig, configDir string, db *database.DB) sslmanager.Config {
	managerConfig := toSSLManagerConfig(previous, configDir, db)
	managerConfig.LetsEncrypt = toSSLManagerConfig(next, configDir, db).LetsEncrypt
	return managerConfig
}

func sslRenewalReloadRequired(previous, next *config.ServerConfig) bool {
	return previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone ||
		previous.Server.Scheduler.CatchUpWindow != next.Server.Scheduler.CatchUpWindow ||
		!reflect.DeepEqual(previous.Server.SSL.LetsEncrypt.Domains, next.Server.SSL.LetsEncrypt.Domains) ||
		previous.Server.Scheduler.Tasks["ssl_renewal"] != next.Server.Scheduler.Tasks["ssl_renewal"]
}

func schedulerTaskReloadRequired(previous, next *config.ServerConfig, taskName string) bool {
	return previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone ||
		previous.Server.Scheduler.Tasks[taskName] != next.Server.Scheduler.Tasks[taskName]
}

func logSchedulerStartup(s *scheduler.Scheduler) {
	taskNames := make([]string, 0)
	for _, task := range s.GetTasks() {
		taskNames = append(taskNames, task.Name)
	}
	log.Printf("INFO Scheduler: registered tasks: %s", strings.Join(taskNames, ", "))
}

func processStartupUpdate(startedElevated bool, applyStaged func() (bool, error), restart func() error, emitInstalled func() error) (bool, error, error) {
	var applyErr error
	if startedElevated {
		applied, err := applyStaged()
		applyErr = err
		if applied {
			return true, applyErr, restart()
		}
	}
	return false, applyErr, emitInstalled()
}

func prepareRuntimeTLS(cfg *config.ServerConfig, configDir string, db *database.DB, domains []string, httpsRequested bool) (*sslmanager.Manager, *tls.Config, bool) {
	managerConfig := ToSSLManagerConfig(cfg, configDir, db)
	managerConfig.Enabled = httpsRequested
	manager := sslmanager.NewManager(managerConfig)
	if !httpsRequested {
		return manager, nil, false
	}
	if len(domains) == 0 {
		log.Printf("ERROR HTTPS listener disabled because no certificate hostname could be resolved")
		cfg.Server.SSL.Enabled = false
		cfg.Server.SSL.LetsEncrypt.Enabled = false
		return manager, nil, true
	}
	if err := manager.ValidateDNSProvider(); err != nil {
		log.Printf("WARN Let's Encrypt is disabled for this run because its DNS provider is unavailable: %v", err)
		cfg.Server.SSL.LetsEncrypt.Enabled = false
		managerConfig = ToSSLManagerConfig(cfg, configDir, db)
		managerConfig.Enabled = true
		manager = sslmanager.NewManager(managerConfig)
	}
	if err := manager.ReloadCertificates(domains); err != nil {
		if !cfg.Server.SSL.LetsEncrypt.Enabled {
			log.Printf("ERROR HTTPS listener disabled; no valid certificate was found in the configured lookup order: %v", err)
			cfg.Server.SSL.Enabled = false
			return manager, nil, true
		}
		log.Printf("WARN SSL certificate lookup failed; retaining available certificates: %v", err)
	}
	tlsConfig, err := manager.GetTLSConfig(domains)
	if err != nil {
		log.Printf("ERROR HTTPS listener disabled because TLS could not be configured; checked certificate paths in the lookup order: %v", err)
		cfg.Server.SSL.Enabled = false
		cfg.Server.SSL.LetsEncrypt.Enabled = false
		return manager, nil, true
	}
	return manager, tlsConfig, false
}

func tlsListenerConfigured(cfg *config.ServerConfig, ports string, index int) bool {
	if cfg == nil {
		return false
	}
	portValues := strings.Split(strings.TrimSpace(ports), ",")
	if len(portValues) > 1 {
		return index == 1
	}
	return strings.TrimSpace(ports) == "443" || cfg.Server.SSL.Enabled
}

func httpsOnlyPortPair(ports string, index int) bool {
	portValues := strings.Split(strings.TrimSpace(ports), ",")
	return len(portValues) == 2 && index == 0 && strings.TrimSpace(portValues[0]) == "0"
}

func tlsListenerUsable(isTLS bool, tlsConfig *tls.Config) bool {
	return !isTLS || tlsConfig != nil
}

func resolveRuntimeDatabaseDriver(configured, databaseURL string) string {
	defaultDriver := config.DefaultConfig().Server.Database.Driver
	driver := config.NormalizeDatabaseDriver(configured)
	if driver != "sqlite" && driver != "libsql" && driver != "postgres" {
		log.Printf("Warning: invalid db.driver; using default %q", defaultDriver)
		driver = defaultDriver
	}
	if inferred := config.DatabaseDriverFromURL(databaseURL); inferred != "" && inferred != driver {
		log.Printf("Warning: database URL scheme selects %s; ignoring configured driver %q", inferred, driver)
		driver = inferred
	}
	return driver
}

func runRuntime(ctx context.Context, runConfig RunConfig) (runErr error) {
	paths.LockSystemMode()
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(startupFailure); ok {
				runErr = failure.err
			} else {
				panic(recovered)
			}
		}
	}()
	configDir, dataDir, logsDir := &runConfig.ConfigDir, &runConfig.DataDir, &runConfig.LogsDir
	cacheDir, backupDir := &runConfig.CacheDir, &runConfig.BackupDir
	port, address, pidFile := &runConfig.PortOverride, &runConfig.AddressOverride, &runConfig.PIDFile
	startedElevated := runConfig.Elevated
	if runConfig.SchedulerTask != "" {
		startedElevated = false
	}
	cfg := runConfig.ApplicationConfig
	var setupToken string
	var err error
	var importedDNSCredentialKeys []string
	SetBuildMetadata(runConfig.Version, runConfig.BuildEpoch)
	BeginUpdateNotificationQueue()

	// Determine directories
	appName := "zipcodes"
	if *configDir == "" {
		*configDir = os.Getenv("CONFIG_DIR")
		if *configDir == "" {
			*configDir = paths.GetConfigDir(appName)
		}
	}
	if *dataDir == "" {
		*dataDir = os.Getenv("DATA_DIR")
		if *dataDir == "" {
			*dataDir = paths.GetDataDir(appName)
		}
	}
	*configDir, err = resolveRuntimeAppPath(*configDir)
	if err != nil {
		runtimeFatalExit(78, "configuration directory %s cannot be resolved; fix its path: %v", runConfig.ConfigDir, err)
	}
	*dataDir, err = resolveRuntimeAppPath(*dataDir)
	if err != nil {
		runtimeFatalExit(70, "data directory %s cannot be resolved; fix its path: %v", runConfig.DataDir, err)
	}
	configPath := runConfig.ConfigPath
	if configPath == "" {
		configPath = filepath.Join(*configDir, "server.yml")
	}
	originalConfigPath := configPath
	configPath, err = paths.ResolveAppFileTarget(configPath)
	if err != nil {
		runtimeFatalExit(78, "configuration file path %s cannot be resolved: %v", originalConfigPath, err)
	}
	if filepath.Clean(originalConfigPath) != filepath.Clean(configPath) {
		log.Printf("INFO: resolved app path %s -> %s", originalConfigPath, configPath)
	}
	instanceLock, lockErr := paths.AcquireInstanceLock(*configDir)
	if errors.Is(lockErr, paths.ErrAlreadyRunning) {
		return paths.ErrAlreadyRunning
	}
	if lockErr != nil {
		return fmt.Errorf("acquire application instance lock: %w", lockErr)
	}
	defer func() {
		if err := instanceLock.Close(); err != nil {
			log.Printf("WARN could not release application instance lock: %v", err)
		}
	}()
	secretsPath, err := resolveRuntimeAppPath(filepath.Join(filepath.Dir(configPath), "secrets.yml"))
	if err != nil {
		runtimeFatalExit(78, "secrets file path %s cannot be resolved: %v", filepath.Join(filepath.Dir(configPath), "secrets.yml"), err)
	}
	if !paths.IsContainer() {
		pidPath := ResolvePIDFilePath(*pidFile, os.Getenv("PID_FILE"), paths.DefaultPIDFile(appName, *dataDir, startedElevated))
		running, runningPID, pidErr := paths.ExistingServerPIDReadOnly(pidPath)
		if pidErr != nil {
			return fmt.Errorf("check existing server process before startup changes: %w", pidErr)
		}
		if running {
			return fmt.Errorf("%w (pid %d)", paths.ErrAlreadyRunning, runningPID)
		}
	}
	pgpSecurityDir, err := resolveProjectPGPSecurityDir(*configDir)
	if err != nil {
		runtimeFatalExit(78, "private PGP security path %s cannot be resolved: %v", filepath.Join(*configDir, "security"), err)
	}
	dataSecurityDir, err := resolveRuntimeAppDirectory(filepath.Join(*dataDir, "security"))
	if err != nil {
		runtimeFatalExit(70, "data security directory %s cannot be resolved: %v", filepath.Join(*dataDir, "security"), err)
	}
	dataGeoIPDir, geoIPPathErr := resolveRuntimeAppDirectory(filepath.Join(dataSecurityDir, "geoip"))
	if geoIPPathErr != nil {
		log.Printf("WARN optional GeoIP database directory %s is unavailable: %v", filepath.Join(dataSecurityDir, "geoip"), geoIPPathErr)
		dataGeoIPDir = ""
	}
	dataBlocklistsDir, blocklistsPathErr := resolveRuntimeAppDirectory(filepath.Join(dataSecurityDir, "blocklists"))
	if blocklistsPathErr != nil {
		log.Printf("WARN optional blocklist directory %s is unavailable: %v", filepath.Join(dataSecurityDir, "blocklists"), blocklistsPathErr)
		dataBlocklistsDir = ""
	}
	createdDirectories := make([]string, 0, 5)
	if err := secureStartupPaths(*configDir, *dataDir); err != nil {
		runtimeFatalExit(78, "private path enforcement failed; repair configuration and private-path permissions: %v", err)
	}
	var resetErr error
	firstRunSpecVersion := false
	if runConfig.SchedulerTask == "" {
		resetResult, preflightErr := runStartupAppResetWithLock(ctx, configPath, *configDir, *dataDir, *logsDir, *cacheDir, *backupDir, *pidFile, startedElevated, instanceLock)
		firstRunSpecVersion = resetResult.FirstRun
		if preflightErr != nil {
			if resetResult.Config == nil {
				return fmt.Errorf("application reset preflight failed: %w", preflightErr)
			}
			cfg = resetResult.Config
			resetErr = preflightErr
			log.Printf("WARN application reset is waiting for a successful preflight; serving maintenance until the next server start: %v", preflightErr)
		} else if resetResult.AlreadyRunning {
			return paths.ErrAlreadyRunning
		} else if resetResult.Completed && resetResult.Started {
			cfg = nil
		}
	}
	configCreated, err := paths.EnsureDirWithCreated(*configDir)
	if err != nil {
		runtimeFatalExit(78, "configuration directory %s cannot be read or created; fix its path and permissions: %v", *configDir, err)
	}
	if configCreated {
		createdDirectories = append(createdDirectories, *configDir)
	}
	dataCreated, err := paths.EnsureDirWithCreated(*dataDir)
	if err != nil {
		runtimeFatalExit(70, "Failed to create directory %s: %v", *dataDir, err)
	}
	if dataCreated {
		createdDirectories = append(createdDirectories, *dataDir)
	}
	assetsDir, assetsPathErr := resolveRuntimeAppPath(filepath.Join(*dataDir, "assets"))
	if assetsPathErr != nil {
		log.Printf("WARN branding assets are unavailable because path %s cannot be resolved: %v", filepath.Join(*dataDir, "assets"), assetsPathErr)
		assetsDir = ""
	} else if info, statErr := os.Stat(assetsDir); statErr != nil || !info.IsDir() {
		log.Printf("WARN branding assets are unavailable because path %s is not a directory", filepath.Join(*dataDir, "assets"))
		assetsDir = ""
	}
	earlyStartup := config.LoadStartupSettings(configPath)
	var startupDNSCredentials map[string]string
	if tsigPath := strings.TrimSpace(earlyStartup.DNSCredentialFile); tsigPath != "" {
		startupDNSCredentials, err = sslmanager.ImportRFC2136TSIGFile(map[string]string{"DNSUPDATE_TSIG_FILE": tsigPath}, filepath.Join(*configDir, "ssl"))
		if err != nil {
			log.Printf("ERROR DNSUPDATE_TSIG_FILE %s could not be imported: %v", tsigPath, err)
			startupDNSCredentials = nil
		}
	}
	if *logsDir == "" {
		configuredLogDir := earlyStartup.LogDir
		if cfg != nil {
			configuredLogDir = cfg.Server.Logs.Dir
		}
		*logsDir = ResolveDirectoryPath("", os.Getenv("LOG_DIR"), configuredLogDir, paths.GetLogsDir(appName))
	}
	if *cacheDir == "" {
		*cacheDir = paths.GetCacheDir(appName)
	}
	if !runConfig.BackupDirExplicit {
		if configured := strings.TrimSpace(os.Getenv("BACKUP_DIR")); configured != "" {
			*backupDir = configured
			runConfig.BackupDirExplicit = true
		} else if strings.TrimSpace(earlyStartup.BackupDir) != "" {
			*backupDir = strings.TrimSpace(earlyStartup.BackupDir)
			runConfig.BackupDirExplicit = true
		} else {
			*backupDir = ResolveBackupDir(*dataDir)
			if saved, stateErr := backup.ResolvePrimaryDirectory(*dataDir, *backupDir, false); stateErr == nil {
				*backupDir = saved
			} else {
				log.Printf("WARN could not read backup directory state; using the platform default: %v", stateErr)
			}
		}
	} else if *backupDir == "" {
		*backupDir = ResolveBackupDir(*dataDir)
	}
	logsDirectoryReady := false
	if resolvedLogDir, resolveErr := resolveRuntimeAppDirectory(*logsDir); resolveErr == nil {
		*logsDir = resolvedLogDir
		logsDirectoryReady = ensureOptionalRuntimeDirectory(*logsDir, "log", &createdDirectories, nil)
	}
	cacheDirectoryReady := false
	if resolvedCacheDir, resolveErr := resolveRuntimeAppDirectory(*cacheDir); resolveErr == nil {
		*cacheDir = resolvedCacheDir
		cacheDirectoryReady = ensureOptionalRuntimeDirectory(*cacheDir, "cache", &createdDirectories, log.Printf)
	} else {
		log.Printf("WARN optional cache directory %q is unavailable for this run: %v", *cacheDir, resolveErr)
	}
	if resolvedBackupDir, resolveErr := resolveRuntimeAppPath(*backupDir); resolveErr == nil {
		*backupDir = resolvedBackupDir
	} else {
		log.Printf("WARN could not resolve backup directory %q; retaining it for this run: %v", *backupDir, resolveErr)
	}
	var startupUpdateError error
	installer := updatepkg.Installer{DataDir: *dataDir, ConfigDir: *configDir, CurrentVersion: runConfig.Version, BuildEpoch: runtimeBuildEpoch(), StartedElevated: startedElevated}
	if resolvedInstaller, resolveErr := installer.ResolvePaths(); resolveErr == nil {
		installer = resolvedInstaller
	} else {
		log.Printf("WARN update paths could not be resolved; update operations will remain unavailable: %v", resolveErr)
	}
	attemptVersion := os.Getenv(updatepkg.UpdateAttemptEnvironment)
	consumedAttempt := false
	pendingState, pendingStateErr := installer.PendingStateExists()
	if pendingStateErr != nil {
		runtimeFatalExit(70, "inspect pending update state: %v", pendingStateErr)
	}
	if pendingState {
		auditFilename := earlyStartup.AuditFile
		if cfg != nil {
			configured := strings.TrimSpace(cfg.Server.Logs.Audit.Filename)
			if configured != "" && filepath.Base(configured) == configured && !strings.ContainsAny(configured, "\\/\x00") {
				auditFilename = configured
			}
		}
		if err := verifyAuditAppendTarget(filepath.Join(*logsDir, auditFilename)); err != nil {
			runtimeFatalExit(70, "pending update recovery requires an existing audit log that can be safely opened for append: %v", err)
		}
	}
	if pendingState && attemptVersion == "" {
		consumed, consumeErr := installer.ConsumePendingAttempt()
		if consumeErr != nil {
			runtimeFatalExit(70, "consume update attempt: %v", consumeErr)
		}
		if consumed {
			attemptVersion = runConfig.Version
			consumedAttempt = true
		}
	}
	var pendingUpdate updatepkg.PendingUpdateResult
	if pendingState || attemptVersion != "" {
		pendingUpdate, err = installer.RecoverPendingUpdate(attemptVersion)
		if err != nil {
			runtimeFatalExit(70, "recover pending update: %v", err)
		}
		if pendingUpdate.RollbackRestart {
			if err := updatepkg.RestartSelfWithoutUpdateAttempt(); err != nil {
				runtimeFatalExit(70, "restart restored server: %v", err)
			}
			return
		}
	}
	var candidateWatchdog *time.Timer
	if pendingUpdate.CandidateActive {
		candidateWatchdog = time.AfterFunc(updateReadinessTimeout, func() {
			log.Printf("ERROR update candidate did not reach local readiness before the 60-second deadline")
			os.Exit(1)
		})
		defer candidateWatchdog.Stop()
	}
	var applied bool
	var applyErr, postUpdateErr error
	if !pendingUpdate.CandidateActive {
		restartUpdated := func() error {
			version, err := installer.PendingAttemptVersion()
			if err != nil {
				return err
			}
			return updatepkg.RestartSelfWithUpdateAttempt(version)
		}
		applied, applyErr, postUpdateErr = processStartupUpdate(startedElevated, installer.ApplyStaged, restartUpdated, func() error { return nil })
	}
	if applyErr != nil {
		startupUpdateError = applyErr
		log.Printf("update.failed: %v", applyErr)
		updatepkg.EmitEvent(updatepkg.Event{Name: "update_failed", Version: installer.FailedVersion(), Reason: redactNotificationError(applyErr.Error(), cfg)})
	}
	if applied {
		if postUpdateErr != nil {
			runtimeFatalExit(70, "restart updated server: %v", postUpdateErr)
		}
		return
	}
	if postUpdateErr != nil {
		log.Printf("WARN update.installed notification marker could not be read")
	}
	if runConfig.SchedulerTask == "" {
		if err := updatepkg.CleanupOldBinary(); err != nil {
			log.Printf("update cleanup: %v", err)
		}
	}

	config.SetConfigFilePath(configPath)
	if startedElevated && runtime.GOOS != "windows" {
		if err := svcmgr.PrepareServiceAccount(); err != nil {
			return fmt.Errorf("prepare service account: %w", err)
		}
	}
	// Ensure directories exist
	databaseDir := paths.GetDatabaseDir(*dataDir)
	ensureDirectory := func(path string) error {
		created, err := paths.EnsureDirWithCreated(path)
		if err != nil {
			return err
		}
		if created {
			createdDirectories = append(createdDirectories, path)
		}
		return nil
	}
	databaseDirectoryReady := false
	resolvedDatabaseDir, databaseDirErr := resolveRuntimeAppPath(databaseDir)
	if databaseDirErr == nil {
		databaseDir = resolvedDatabaseDir
		if !pathWithin(databaseDir, *dataDir) {
			if err := ensureDirectory(databaseDir); err != nil {
				log.Printf("WARN database directory %s is not ready; database initialization will retry it in maintenance: %v", databaseDir, err)
			} else {
				databaseDirectoryReady = true
			}
		} else {
			info, statErr := os.Stat(databaseDir)
			databaseDirectoryReady = statErr == nil && info.IsDir()
		}
	} else {
		absoluteDatabaseDir, absErr := filepath.Abs(databaseDir)
		if absErr == nil {
			databaseDir = absoluteDatabaseDir
		}
		log.Printf("WARN database directory %s cannot be resolved yet; database initialization will retry it in maintenance: %v", databaseDir, databaseDirErr)
	}
	backupDirectoryReady := ensureDirectory(*backupDir) == nil
	if startedElevated && runtime.GOOS != "windows" {
		createPrivateStartupDirectories([]string{
			assetsDir, filepath.Join(*configDir, "ssl"), filepath.Join(*configDir, "tor"), filepath.Join(*configDir, "i2p"),
			filepath.Join(*dataDir, "security"), filepath.Join(*dataDir, "tor", "site"), filepath.Join(*dataDir, "i2p", "site"),
		}, os.MkdirAll, log.Printf)
	}
	if startedElevated && runtime.GOOS != "windows" {
		if err := svcmgr.RefreshInstalledService(svcmgr.SystemdInstallPaths{
			ConfigDir:   *configDir,
			DataDir:     *dataDir,
			DatabaseDir: databaseDir,
			BackupDir:   *backupDir,
		}); err != nil {
			log.Printf("WARN could not refresh installed service definition: %v", err)
		}
	}
	var prebound []net.Listener
	if runtime.GOOS != "windows" {
		uid, gid := os.Getuid(), os.Getgid()
		if startedElevated {
			account, lookupErr := user.Lookup("zipcodes")
			if lookupErr != nil {
				return fmt.Errorf("look up service account: %w", lookupErr)
			}
			var uidErr, gidErr error
			uid, uidErr = strconv.Atoi(account.Uid)
			gid, gidErr = strconv.Atoi(account.Gid)
			if uidErr != nil || gidErr != nil {
				return fmt.Errorf("invalid service account IDs")
			}
		}
		managedPaths := []startupRepairPath{{path: *configDir}, {path: *dataDir}, {path: dataSecurityDir, private: true}}
		if dataGeoIPDir != "" {
			managedPaths = append(managedPaths, startupRepairPath{path: dataGeoIPDir, private: true})
		}
		if dataBlocklistsDir != "" {
			managedPaths = append(managedPaths, startupRepairPath{path: dataBlocklistsDir, private: true})
		}
		managedPaths = append(managedPaths, startupRepairPath{path: pgpSecurityDir, private: true})
		if databaseDirectoryReady {
			managedPaths = append(managedPaths, startupRepairPath{path: databaseDir})
		}
		if assetsDir != "" {
			managedPaths = append(managedPaths, startupRepairPath{path: assetsDir, private: true})
		}
		if cacheDirectoryReady {
			managedPaths = append(managedPaths, startupRepairPath{path: *cacheDir})
		}
		if logsDirectoryReady {
			managedPaths = append(managedPaths, startupRepairPath{path: *logsDir, rootModeOnly: startedElevated})
		}
		if backupDirectoryReady {
			managedPaths = append(managedPaths, startupRepairPath{path: *backupDir, backupOnly: true})
		}
		privateTargets := []string{
			paths.ResolveConfigDropInDir(*configDir),
			filepath.Join(*configDir, "ssl"), filepath.Join(*configDir, "tor"), filepath.Join(*configDir, "i2p"),
			filepath.Join(dataSecurityDir, "cve"), filepath.Join(dataSecurityDir, "trivy"),
			filepath.Join(*dataDir, "tor"), filepath.Join(*dataDir, "i2p"),
		}
		if dataGeoIPDir != "" {
			privateTargets = append(privateTargets, filepath.Join(dataSecurityDir, "geoip"))
		}
		managedPaths, err = appendResolvedPrivateTargets(managedPaths, privateTargets)
		if err != nil {
			return fmt.Errorf("resolve private startup path targets: %w", err)
		}
		if err := repairStartupPaths(managedPaths, uid, gid, startedElevated); err != nil {
			return fmt.Errorf("repair startup paths: %w", err)
		}
	}
	startup := config.LoadStartupSettings(configPath)
	*pidFile = ResolvePIDFilePath(*pidFile, os.Getenv("PID_FILE"), "")
	if cfg != nil {
		startup.Port, startup.Address = cfg.Server.Port, cfg.Server.Address
		startup.PIDFile = cfg.Server.PIDFile
	}
	if runConfig.SchedulerTask != "" {
		startup.PIDFile = false
	}
	if startedElevated && runtime.GOOS != "windows" && !paths.IsContainer() && startup.PIDFile {
		resolvedPIDFile := ResolvePIDFilePath(*pidFile, "", paths.DefaultPIDFile(appName, *dataDir, true))
		account, lookupErr := user.Lookup("zipcodes")
		if lookupErr != nil {
			return fmt.Errorf("look up service account for PID directory: %w", lookupErr)
		}
		uid, uidErr := strconv.Atoi(account.Uid)
		gid, gidErr := strconv.Atoi(account.Gid)
		if uidErr != nil || gidErr != nil {
			return fmt.Errorf("invalid service account IDs for PID directory")
		}
		if err := prepareSystemPIDDirectory(filepath.Dir(resolvedPIDFile), uid, gid); err != nil {
			return fmt.Errorf("prepare system PID directory: %w", err)
		}
	}
	portSource := "cli"
	if *port == "" {
		portSource = ""
		if environmentPort := os.Getenv("PORT"); environmentPort != "" {
			*port, portSource = environmentPort, "environment"
		} else if startup.Port != "" {
			*port, portSource = startup.Port, "config"
		}
	}
	portWasInvalid := false
	*port = strings.TrimSpace(*port)
	if *port != "" {
		parsedPorts, parseErr := config.ParsePortSpec(*port)
		if parseErr != nil {
			portWasInvalid = true
			if portSource != "config" || cfg != nil {
				log.Printf("WARN invalid server.port from %s; selecting a random port in 64000-64999", portSource)
			}
			*port = ""
			if cfg != nil {
				cfg.Server.Port = ""
			}
		} else {
			canonical := make([]string, len(parsedPorts))
			for index, value := range parsedPorts {
				canonical[index] = strconv.Itoa(value)
			}
			*port = strings.Join(canonical, ",")
		}
	}
	if *address == "" {
		*address = os.Getenv("LISTEN")
		if *address == "" {
			*address = startup.Address
		}
		if *address == "" {
			*address = "[::]"
		}
	}
	if strings.HasPrefix(*address, "[") && strings.HasSuffix(*address, "]") {
		*address = strings.TrimSuffix(strings.TrimPrefix(*address, "["), "]")
	}
	if *port == "" {
		if !portWasInvalid && paths.IsContainer() {
			*port = "80"
		} else if runConfig.SchedulerTask != "" {
			*port = strconv.Itoa(64000 + rand.Intn(1000))
		} else {
			selectedPort, selectErr := selectAvailableServerPort(*address, runConfig.Listen)
			if selectErr != nil {
				return fmt.Errorf("select server port: %w", selectErr)
			}
			*port = selectedPort
		}
	}
	if runConfig.SchedulerTask == "" && !paths.IsContainer() && !paths.IsServiceManagerContext() && (runConfig.Daemonize || startup.Daemonize) {
		started, daemonErr := StartDaemon(resolveServerCommandLanguage(runConfig.Lang, runConfig.ConfigDir))
		if daemonErr != nil {
			return fmt.Errorf("daemonization failed: %w", daemonErr)
		}
		if started {
			return nil
		}
	}
	if startedElevated && runtime.GOOS != "windows" {
		for index, portValue := range strings.Split(*port, ",") {
			portValue = strings.TrimSpace(portValue)
			if httpsOnlyPortPair(*port, index) {
				prebound = append(prebound, nil)
				continue
			}
			parsedPort, parseErr := strconv.Atoi(portValue)
			if parseErr != nil || parsedPort < 1 || parsedPort > 65535 {
				return fmt.Errorf("invalid server port %q", portValue)
			}
			if parsedPort >= 1024 {
				prebound = append(prebound, nil)
				continue
			}
			listen := runConfig.Listen
			if listen == nil {
				listen = net.Listen
			}
			listener, boundAddress, bindErr := listenWithIPv4Fallback(listen, *address, portValue)
			if bindErr != nil {
				return fmt.Errorf("bind privileged server listener %s:%s: %w", *address, portValue, bindErr)
			}
			*address = boundAddress
			prebound = append(prebound, listener)
		}
		if err := os.Setenv("HOME", *dataDir); err != nil {
			return fmt.Errorf("set service account HOME: %w", err)
		}
		if err := dropServicePrivileges(); err != nil {
			for _, listener := range prebound {
				if listener != nil {
					_ = listener.Close()
				}
			}
			return fmt.Errorf("drop service privileges: %w", err)
		}
		if probe, probeErr := os.CreateTemp(*backupDir, ".zipcodes-write-probe-"); probeErr != nil {
			info, _ := os.Stat(*backupDir)
			owner := "unknown"
			permissions := os.FileMode(0)
			if info != nil {
				permissions = info.Mode().Perm()
				stat := reflect.ValueOf(info.Sys())
				if stat.IsValid() && stat.Kind() == reflect.Pointer && !stat.IsNil() {
					stat = stat.Elem()
					uidField, gidField := stat.FieldByName("Uid"), stat.FieldByName("Gid")
					if uidField.IsValid() && gidField.IsValid() {
						owner = strconv.FormatUint(uidField.Uint(), 10) + ":" + strconv.FormatUint(gidField.Uint(), 10)
					}
				}
			}
			log.Printf("ERROR backup directory %s is not writable by zipcodes (owner %s mode %04o): %v", *backupDir, owner, permissions, probeErr)
		} else {
			cleanupBackupWriteProbe(probe.Name(), probe.Close, os.Remove, log.Printf)
		}
	} else {
		if probe, probeErr := os.CreateTemp(*backupDir, ".zipcodes-write-probe-"); probeErr != nil {
			info, _ := os.Stat(*backupDir)
			permissions := os.FileMode(0)
			if info != nil {
				permissions = info.Mode().Perm()
			}
			log.Printf("ERROR backup directory %s is not writable by the current service user (mode %04o): %v", *backupDir, permissions, probeErr)
		} else {
			name := probe.Name()
			if closeErr := probe.Close(); closeErr != nil {
				log.Printf("WARN could not close backup write probe in %s: %v", *backupDir, closeErr)
			}
			if removeErr := os.Remove(name); removeErr != nil {
				log.Printf("WARN could not remove backup write probe %s: %v", name, removeErr)
			}
		}
	}
	logManager, loggingErr := configureEarlyLogging(*logsDir)
	persistentLoggingAvailable := loggingErr == nil
	if loggingErr != nil {
		logManager = logging.ConfigureConsole(logging.Config{Level: "info"})
		log.Printf("WARN persistent logging is unavailable; continuing with console logging: %v", loggingErr)
	}
	logCreatedDirectories(createdDirectories, log.Printf)
	defer func() {
		if closeErr := logManager.Close(); closeErr != nil {
			log.Printf("ERROR closing log files: %v", closeErr)
		}
	}()
	log.Printf("Starting Zipcodes API v%s", runConfig.Version)
	if !paths.IsContainer() && startup.PIDFile {
		resolvedPIDFile := ResolvePIDFilePath(*pidFile, "", paths.DefaultPIDFile(appName, *dataDir, startedElevated))
		acquiredPIDFile, pidErr := writePIDFileOrWarn(resolvedPIDFile, startedElevated, paths.WritePIDFile, log.Printf)
		if errors.Is(pidErr, paths.ErrAlreadyRunning) {
			runtimeFatalExit(1, "%v", pidErr)
		}
		if acquiredPIDFile {
			defer func() {
				if err := paths.RemovePIDFile(resolvedPIDFile); err != nil {
					log.Printf("WARN failed to remove server PID file: %v", err)
				}
			}()
		}
	}
	log.Printf("Config directory: %s", *configDir)
	log.Printf("Data directory: %s", *dataDir)
	log.Printf("Logs directory: %s", *logsDir)

	if cfg == nil {
		cfg, err = config.LoadFileAtResolvedPaths(configPath, secretsPath)
		if err != nil {
			return fmt.Errorf("load application configuration: %w", err)
		}
		if cfg.Runtime.FirstRun {
			log.Printf("First-run server configuration created: %s", configPath)
		}
	}
	if len(startupDNSCredentials) > 0 {
		importedDNSCredentialKeys, err = config.ImportStartupDNSCredentials(cfg, configPath, startupDNSCredentials)
		if err != nil {
			log.Printf("ERROR DNSUPDATE_TSIG_FILE import was not persisted; existing DNS credentials remain active: %v", err)
			importedDNSCredentialKeys = nil
		}
	}
	if err := applyBaseURLOverride(cfg, runConfig.BaseURLOverride, runConfig.BaseURLProvided); err != nil {
		return err
	}
	if portWasInvalid {
		cfg.Server.Port = ""
	}
	if err := mode.Initialize(runConfig.ModeOverride, cfg.Server.Mode); err != nil {
		log.Printf("Warning: invalid mode: %v", err)
	}
	if runConfig.DebugFlagProvided {
		mode.SetDebugEnabled(runConfig.DebugFlagValue)
	}
	if !persistentLoggingAvailable {
		earlyConsole := logManager
		logManager = logging.ConfigureConsole(logging.Config{Level: configuredLogLevel(cfg, runConfig)})
		if err := earlyConsole.Close(); err != nil {
			log.Printf("WARN could not replace early console log configuration: %v", err)
		}
	}
	if persistentLoggingAvailable {
		configuredLogs, configureErr := configureLogging(*logsDir, cfg, runConfig, *configDir)
		if configureErr != nil {
			log.Printf("WARN could not apply server.logs configuration: %v", configureErr)
		} else {
			initialLogs := logManager
			logManager = configuredLogs
			if err := initialLogs.Close(); err != nil {
				log.Printf("WARN could not close early log configuration: %v", err)
			}
		}
	}
	if strings.EqualFold(configuredLogLevel(cfg, runConfig), "debug") {
		for _, override := range cfg.Runtime.ConfigOverrides {
			log.Printf("DEBUG config_override %s", override)
		}
	}
	if ResolveContactEmail(cfg, "admin") == "" {
		log.Printf("INFO email notifications have no admin recipient because the public FQDN or admin address is unavailable")
	}
	if target, fallbackUsed, selectErr := backup.SelectBackupDirectory(ctx, *dataDir, *backupDir, paths.ProjectName); selectErr != nil {
		log.Printf("ERROR backup directories %s and %s are unavailable: %v", *backupDir, filepath.Join(*dataDir, "backup"), selectErr)
	} else if fallbackUsed {
		log.Printf("WARN backup directory %s is unavailable; backups will use fallback %s", *backupDir, target)
	} else if _, syncErr := syncFallbackBackups(ctx, *dataDir, *backupDir); syncErr != nil {
		log.Printf("WARN could not sync fallback backups from %s to %s; local copies were retained: %v", filepath.Join(*dataDir, "backup"), *backupDir, syncErr)
	}
	setupToken = config.TakeFirstStartToken()
	if cfg.Secrets.Backup.Encryption.Password == "" {
		log.Print(backup.BackupEncryptionWarning())
	}
	notificationManager := notification.New(BuildNotificationConfig(cfg, *configDir), NotificationLogAdapter{})
	maintenanceNotificationInitialized := false
	priorMaintenanceMarker, markerErr := readMaintenanceRecoveryMarker(*dataDir)
	if markerErr != nil {
		log.Printf("WARN could not read maintenance recovery marker: %v", markerErr)
	}
	notifyStartupMaintenance := func(template string, values map[string]string) {
		if !maintenanceNotificationInitialized {
			ReloadNotifications(notificationManager, cfg, *configDir)
			maintenanceNotificationInitialized = true
		}
		SendOperatorNotification(notificationManager, cfg, template, values, 5*time.Second)
	}
	sendMaintenanceRecoveredEmail := func(values map[string]string) {
		if notificationManager == nil {
			return
		}
		recipient := ResolveContactEmail(cfg, "admin")
		if recipient == "" {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := notificationManager.Notify(ctx, "maintenance_recovered", recipient, values); err != nil {
			log.Printf("WARN email notification failed template=maintenance_recovered")
		}
	}

	// Initialize the configured local SQLite or remote database.
	databaseURL := cfg.Server.Database.URL
	databaseDriver := resolveRuntimeDatabaseDriver(cfg.Server.Database.Driver, databaseURL)
	if databaseURL == "" && databaseDriver == "sqlite" {
		databaseURL = filepath.Join(databaseDir, "server.db")
	}
	dbPath := databaseURL
	if databaseDriver == "libsql" {
		dbPath = filepath.Join(databaseDir, "server.db")
	}
	maxLifetime, lifetimeErr := time.ParseDuration(cfg.Server.Database.Pool.MaxLifetime)
	if lifetimeErr != nil {
		maxLifetime = 5 * time.Minute
	}
	maxIdleTime, idleTimeErr := time.ParseDuration(cfg.Server.Database.Pool.MaxIdleTime)
	if idleTimeErr != nil {
		maxIdleTime = time.Minute
	}
	var db *database.DB
	var startupDispatchers []*ConnectionDispatcher
	var initializeDatabase func() (*database.DB, error)
	auditedGeneratedSecrets := make(map[string]struct{}, len(cfg.Secrets.GeneratedKeys))
	auditGeneratedSecrets := func(opened *database.DB) error {
		return recordGeneratedSecretAudits(cfg.Secrets.GeneratedKeys, auditedGeneratedSecrets, func(key string) error {
			return opened.RecordAuditEvent("config", "config.secret_generated", "", "config_secret", key, map[string]any{"key": key}, true)
		})
	}
	switch databaseDriver {
	case "sqlite":
		log.Printf("Database path: %s", databaseURL)
		initializeDatabase = func() (*database.DB, error) {
			resolvedURL, resolvedPath, resolveErr := resolveRuntimeSQLiteURL(databaseURL)
			if resolveErr != nil {
				return nil, resolveErr
			}
			databaseURL = resolvedURL
			dbPath = resolvedPath
			if databaseURL != ":memory:" {
				if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
					return nil, err
				}
			}
			opened, err := database.InitializeWithPool(databaseURL, cfg.Server.Database.Pool.MaxOpen, cfg.Server.Database.Pool.MaxIdle, maxLifetime, maxIdleTime, specversion.ResetEnabled())
			if err != nil {
				return nil, err
			}
			if err := finishStartupDatabase(opened, runConfig.ZipcodeData, auditGeneratedSecrets, configPath, firstRunSpecVersion); err != nil {
				_ = opened.Close()
				return nil, err
			}
			return opened, nil
		}
	case "libsql":
		log.Print("Database driver: remote libSQL")
		initializeDatabase = func() (*database.DB, error) {
			opened, err := initializeRemoteDatabaseWithMirror(databaseURL, cfg, *dataDir, maxLifetime, maxIdleTime, specversion.ResetEnabled())
			if err != nil {
				return nil, err
			}
			if err := finishStartupDatabase(opened, runConfig.ZipcodeData, auditGeneratedSecrets, configPath, firstRunSpecVersion); err != nil {
				_ = opened.Close()
				return nil, err
			}
			return opened, nil
		}
	case "postgres":
		log.Print("Database driver: remote PostgreSQL")
		initializeDatabase = func() (*database.DB, error) {
			opened, err := initializePostgresDatabaseWithMirror(databaseURL, cfg, *dataDir, maxLifetime, maxIdleTime, specversion.ResetEnabled())
			if err != nil {
				return nil, err
			}
			if err := finishStartupDatabase(opened, runConfig.ZipcodeData, auditGeneratedSecrets, configPath, firstRunSpecVersion); err != nil {
				_ = opened.Close()
				return nil, err
			}
			return opened, nil
		}
	default:
		initializeDatabase = func() (*database.DB, error) {
			return nil, fmt.Errorf("unsupported database driver %q", databaseDriver)
		}
	}
	if resetErr != nil {
		resetFailure := resetErr
		initializeDatabase = func() (*database.DB, error) {
			return nil, resetFailure
		}
	}
	log.Println("Loading zipcode data from embedded JSON...")
	db, err = initializeDatabase()
	if err == nil && db != nil {
		db.SetMirrorDegradedNotifier(func(degradation database.MirrorDegradation) {
			cause := "remote database is unreachable"
			if degradation.Cause != nil {
				cause = RedactNotificationError(degradation.Cause.Error(), cfg)
			}
			message := fmt.Sprintf("Database degraded: the remote database is unreachable (%s); running from the local SQLite mirror. Fix the remote database now: writes are kept locally and synced when it returns.", cause)
			report := func() {
				log.Printf("ERROR %s", message)
				_, _ = fmt.Fprintln(os.Stderr, "ERROR "+message)
			}
			report()
			SendOperatorNotification(notificationManager, cfg, "database_error", map[string]string{
				"since": degradation.Since.UTC().Format(time.RFC3339),
				"error": cause,
			}, 5*time.Second)
			go func() {
				ticker := time.NewTicker(15 * time.Minute)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						if !db.IsDegraded() {
							return
						}
						report()
					}
				}
			}()
		})
		db.SetMirrorRecoveredNotifier(func(recovery database.MirrorRecovery) {
			SendOperatorNotification(notificationManager, cfg, "database_recovered", map[string]string{
				"since":     recovery.Since.UTC().Format(time.RFC3339),
				"duration":  recovery.Duration.Round(time.Second).String(),
				"replayed":  strconv.FormatInt(recovery.Replayed, 10),
				"conflicts": strconv.FormatInt(recovery.Conflicts, 10),
			}, 5*time.Second)
		})
	}
	if priorMaintenanceMarker != nil && priorMaintenanceMarker.Phase != "open" {
		if cleanupErr := removeMaintenanceRecoveryMarker(*dataDir); cleanupErr != nil {
			log.Printf("WARN could not clear completed maintenance recovery state: %v", cleanupErr)
		} else {
			priorMaintenanceMarker = nil
		}
	}
	if resetErr != nil && err == nil {
		err = resetErr
	}
	operatorRestartRecovery := priorMaintenanceMarker != nil && priorMaintenanceMarker.Phase == "open"
	finishMaintenanceRecovery := func(cause string) error {
		marker, readErr := readMaintenanceRecoveryMarker(*dataDir)
		if readErr != nil {
			return readErr
		}
		notificationReady := func() bool {
			return maintenanceRecoveredEmailReady(cfg, ReloadNotifications(notificationManager, cfg, *configDir).Enabled, ResolveContactEmail(cfg, "admin") != "")
		}
		return completeMaintenanceRecovery(*dataDir, marker, cause, time.Now().UTC(), notificationReady, sendMaintenanceRecoveredEmail)
	}
	if operatorRestartRecovery && err == nil {
		if recoveryErr := finishMaintenanceRecovery("operator_restart"); recoveryErr != nil {
			if db != nil {
				_ = db.Close()
				db = nil
			}
			err = recoveryErr
		} else {
			priorMaintenanceMarker = nil
		}
	}
	enteredMaintenance := err != nil
	if err != nil {
		ensureRecoveryState := func() error {
			return ensureMaintenanceRecoveryEpisode(*dataDir, &priorMaintenanceMarker, time.Now().UTC())
		}
		finishRecovery := func() error {
			cause := "self_healing"
			if operatorRestartRecovery {
				cause = "operator_restart"
			}
			return finishMaintenanceRecovery(cause)
		}
		listen := runConfig.Listen
		if listen == nil {
			listen = net.Listen
		}
		maintenancePorts := *port
		if runConfig.SchedulerTask != "" {
			maintenancePorts = ""
		}
		maintenanceTLS, tlsErr := startupMaintenanceTLS(cfg, *configDir, *port)
		if tlsErr != nil {
			log.Printf("ERROR HTTPS maintenance listener disabled; certificate lookup or TLS setup failed: %v", tlsErr)
		}
		db, startupDispatchers, err = waitForDatabaseWithRecovery(ctx, cfg, *address, maintenancePorts, prebound, listen, err, initializeDatabase, nil, runConfig.Version, runConfig.BuildDate, runConfig.CommitID, maintenanceTLS, notifyStartupMaintenance, ensureRecoveryState, finishRecovery)
		if err != nil {
			for _, dispatcher := range startupDispatchers {
				if dispatcher != nil {
					_ = dispatcher.Close()
				}
			}
			return err
		}
		defer func() {
			for _, dispatcher := range startupDispatchers {
				if dispatcher != nil {
					_ = dispatcher.Close()
				}
			}
		}()
	}
	if markerErr != nil && !enteredMaintenance {
		if cleanupErr := removeMaintenanceRecoveryMarker(*dataDir); cleanupErr != nil {
			log.Printf("WARN could not clear invalid maintenance recovery state: %v", cleanupErr)
		}
	}
	if len(importedDNSCredentialKeys) > 0 && db != nil {
		if err := db.RecordAuditEventFromSource("config", "config.updated", "system", "", "config", "server.yml", map[string]any{"changed_keys": importedDNSCredentialKeys}, true); err != nil {
			log.Printf("WARN could not record DNS key-file configuration audit event: %v", err)
		}
	}
	startAuditOutboxFlusher(ctx, db)
	schedulerOwner := schedulerOwnerID(runConfig.SchedulerTask != "")
	interruptedTasks, recoveryErr := db.RecoverInterruptedScheduledTasks(time.Now(), schedulerOwner, func(name string) time.Duration {
		return schedulerTaskLease(cfg, name)
	}, schedulerProcessAlive)
	if recoveryErr != nil {
		logSchedulerf("WARN could not recover interrupted scheduler tasks: %v", recoveryErr)
	} else if len(interruptedTasks) > 0 {
		logSchedulerf("DEBUG recovered %d interrupted scheduler task(s)", len(interruptedTasks))
	}
	if db.IsRemote() {
		if cachePath := db.CachePath(); cachePath != "" {
			dbPath = cachePath
		}
	}
	securitySecretsDegraded := false
	markSecuritySecretsDegraded := func(message string, err error) {
		securitySecretsDegraded = true
		log.Printf("ERROR %s; affected security features remain unavailable: %v", message, err)
	}
	pgpReady := true
	unlockPGP := func() {}
	var projectSecrets map[string][]byte
	var previousInstallationSecret []byte
	if release, lockErr := projectsecurity.LockProjectPGP(pgpSecurityDir); lockErr != nil {
		pgpReady = false
		markSecuritySecretsDegraded("could not lock project PGP state", lockErr)
	} else {
		unlockPGP = release
	}
	if pgpReady {
		var secretErr error
		_, previousInstallationSecret, secretErr = initializeAndRecoverRuntimeSecrets(context.Background(), cfg, db, pgpSecurityDir, secretsPath, time.Now().UTC())
		if secretErr != nil {
			pgpReady = false
			markSecuritySecretsDegraded("could not initialize or recover project secrets", secretErr)
		}
	} else {
		_, err = db.InitializeProjectSecrets()
		if err != nil {
			markSecuritySecretsDegraded("could not initialize project HMAC secrets", err)
		} else if err := recoverAtRestEncryptionKeyRotation(context.Background(), cfg, db, secretsPath, time.Now().UTC()); err != nil {
			markSecuritySecretsDegraded("could not recover at-rest encryption key", err)
		}
	}
	var previousInstallationSecretUntil time.Time
	if pgpReady && len(previousInstallationSecret) > 0 {
		if until, found, untilErr := db.GetAppSecret("installation_secret_previous_until"); untilErr != nil {
			pgpReady = false
			markSecuritySecretsDegraded("could not read previous installation-secret expiry", untilErr)
		} else if found {
			var expiryErr error
			previousInstallationSecretUntil, expiryErr = time.Parse(time.RFC3339Nano, until)
			if expiryErr != nil {
				pgpReady = false
				markSecuritySecretsDegraded("previous installation-secret expiry is invalid", expiryErr)
			}
		}
	}
	forceCSRFSecretRotation := false
	for _, generatedKey := range cfg.Secrets.GeneratedKeys {
		if generatedKey == "server.operator_token" {
			forceCSRFSecretRotation = true
			break
		}
	}
	rotationErr := rotateDueHMACSecrets(context.Background(), db, time.Now().UTC(), forceCSRFSecretRotation)
	projectSecrets, err = db.InitializeProjectSecrets()
	if err != nil {
		projectSecrets = make(map[string][]byte)
		pgpReady = false
		markSecuritySecretsDegraded("could not load project HMAC secrets", err)
	}
	if projectSecrets == nil {
		projectSecrets = make(map[string][]byte)
	}
	csrfErr := refreshRuntimeCSRFSecretKeys(db, time.Now().UTC())
	if rotationErr != nil {
		markSecuritySecretsDegraded("could not rotate due project HMAC secrets", rotationErr)
	}
	if csrfErr != nil {
		markSecuritySecretsDegraded("could not configure CSRF secrets", csrfErr)
	}
	if pgpReady {
		if err := RecoverProjectPGPRotation(context.Background(), cfg, pgpSecurityDir, db, projectSecrets["installation_secret"]); err != nil {
			pgpReady = false
			markSecuritySecretsDegraded("could not recover project PGP state", err)
		}
	}
	if !pgpReady {
		projectSecrets["installation_secret"] = nil
		previousInstallationSecret = nil
		previousInstallationSecretUntil = time.Time{}
	}
	unlockPGP()
	if startupUpdateError != nil {
		recordUpdateAudit(db, "update.failed", "", map[string]any{"reason": redactNotificationError(startupUpdateError.Error(), cfg)}, false)
	}
	defer func() {
		if err := db.Close(); err != nil {
			log.Printf("close database: %v", err)
		}
	}()

	log.Println("Database initialized successfully")
	if !maintenanceNotificationInitialized {
		ReloadNotifications(notificationManager, cfg, *configDir)
	}
	ConfigureUpdateNotifications(notificationManager, cfg, *dataDir)
	if err := deliverPendingWindowsRollbackNotices(installer, cfg); err != nil {
		log.Printf("WARN pending Windows update rollback notification remains pending")
	}
	if err := deliverPendingWindowsUpdateFailure(context.Background(), db, installer, cfg); err != nil {
		log.Printf("WARN pending Windows update failure remains pending")
	}
	if err := deliverPendingInstalledUpdate(context.Background(), db, installer); err != nil {
		log.Printf("WARN pending update installed event remains pending: %v", err)
	}
	if rollbackEvent, found, rollbackEventErr := installer.PendingRollbackEvent(); rollbackEventErr != nil {
		log.Printf("WARN pending update rollback event could not be read")
	} else if found {
		details := map[string]any{
			"previous_version":  rollbackEvent.PreviousVersion,
			"attempted_version": rollbackEvent.AttemptedVersion,
			"stage":             rollbackEvent.FailureStage,
			"reason":            rollbackEvent.Reason,
		}
		if err := db.RecordAuditEvent("update", "update.rollback_started", "", "release", rollbackEvent.AttemptedVersion, details, true); err != nil {
			log.Printf("WARN update rollback audit remains pending")
		} else if err := db.RecordAuditEvent("update", "update.rolled_back", "", "release", rollbackEvent.AttemptedVersion, details, true); err != nil {
			log.Printf("WARN update rollback audit remains pending")
		} else {
			updatepkg.EmitEvent(updatepkg.Event{
				Name: "update_failed", Version: rollbackEvent.AttemptedVersion,
				PreviousVersion: rollbackEvent.PreviousVersion, FailureStage: rollbackEvent.FailureStage,
				Reason: rollbackEvent.Reason,
			})
			if err := installer.AcknowledgeRollbackEvent(); err != nil {
				log.Printf("WARN update rollback event marker could not be acknowledged")
			}
		}
	}

	// Get stats
	stats, err := db.GetStats()
	if err != nil {
		log.Printf("Warning: Failed to get stats: %v", err)
	} else {
		log.Printf("Loaded %d zipcodes from %d states", stats["total_zipcodes"], stats["total_states"])
	}

	// GeoIP is always active; unavailable datasets degrade enrichment only.
	initializeGeoIP := runConfig.InitializeGeoIP
	if initializeGeoIP == nil {
		initializeGeoIP = InitializeGeoIPInDir
	}
	var initializeGeoIPErr error
	if dataGeoIPDir == "" {
		initializeGeoIPErr = errors.New("resolved GeoIP database directory is unavailable")
	} else {
		initializeGeoIPErr = initializeGeoIP(dataGeoIPDir)
	}
	if initializeGeoIPErr != nil {
		log.Printf("Warning: GeoIP initialization is degraded: %v", initializeGeoIPErr)
		if geoip.GetInstance() == nil {
			log.Println("GeoIP features will be unavailable")
		} else {
			log.Println("Using available GeoIP databases; health reports degraded datasets")
		}
	} else {
		log.Println("GeoIP databases initialized successfully")
	}

	// Determine server configuration
	if runConfig.ApplicationConfig != nil && *port == "" {
		*port = cfg.Server.Port
	}
	if strings.TrimSpace(cfg.Server.Port) == "" {
		persistPortBestEffort(*port, config.PersistServerPort, func(err error) {
			log.Printf("WARN could not persist selected server port; the selected port remains active for this run: %v", err)
		})
		cfg.Server.Port = *port
	}
	if *address == "" {
		*address = cfg.Server.Address
	}

	sslDomains := resolvedSSLDomains(cfg.Server.SSL.LetsEncrypt.Domains)
	tlsPorts := make([]bool, len(strings.Split(*port, ",")))
	httpsRequested := false
	for index := range tlsPorts {
		tlsPorts[index] = tlsListenerConfigured(cfg, *port, index)
		httpsRequested = httpsRequested || tlsPorts[index]
	}
	sslManager, tlsConfig, _ := prepareRuntimeTLS(cfg, *configDir, db, sslDomains, httpsRequested)

	// Create HTTP server
	srv := server.NewWithPaths(db, cfg, *address, *port, runConfig.Version, runConfig.BuildDate, runConfig.CommitID, runConfig.ZipcodeData, *dataDir, *configDir, assetsDir)
	srv.SetWellKnownChallengeHandler(sslManager.GetHTTPHandler(http.NotFoundHandler()))
	maintenanceRecoveryNotificationReady := func() bool {
		return maintenanceRecoveredEmailReady(cfg, ReloadNotifications(notificationManager, cfg, *configDir).Enabled, ResolveContactEmail(cfg, "admin") != "")
	}
	startRuntimeDatabaseRecovery(ctx, cfg, db, srv, *dataDir, notifyStartupMaintenance, maintenanceRecoveryNotificationReady, sendMaintenanceRecoveredEmail)
	srv.SetAbuseAlertHandler(func(address, details string) {
		current := config.Get()
		if strings.HasPrefix(details, "IP blocked:") {
			SendOperatorNotification(notificationManager, current, "security_alert", map[string]string{"event": "Abuse Detection", "ip": address, "details": strings.TrimSpace(strings.TrimPrefix(details, "IP blocked:"))}, 5*time.Second)
			return
		}
		SendOperatorNotification(notificationManager, current, "security_alert", map[string]string{"event": "Abuse Detection", "ip": address, "details": details}, 5*time.Second)
	})
	srv.SetIPBlockAlertHandler(func(address, reason string) {
		SendOperatorNotification(notificationManager, config.Get(), "security_alert", map[string]string{"event": "IP blocked", "ip": address, "details": reason}, 5*time.Second)
	})
	srv.SetDebug(mode.IsDebugEnabled())
	srv.SetDataDir(*dataDir)
	srv.SetConfigDir(*configDir)
	srv.SetSecurityDir(pgpSecurityDir)
	encryptionKey, encryptionKeyErr := decodeAtRestEncryptionKey(cfg.Secrets.Server.Security.EncryptionKey)
	if encryptionKeyErr != nil {
		encryptionKey = nil
		markSecuritySecretsDegraded("could not load the at-rest encryption key", encryptionKeyErr)
	}
	srv.SetSecuritySecretsDegraded(securitySecretsDegraded)
	simpleCaptcha, captchaIssuer := server.NewSimpleContactCaptcha(db)
	captchaProvider := strings.ToLower(strings.TrimSpace(cfg.Server.Pages.Contact.Captcha))
	if captchaProvider == "" {
		captchaProvider = "simple"
	}
	if (captchaProvider == "recaptcha" || captchaProvider == "hcaptcha") && (strings.TrimSpace(cfg.Server.Pages.Contact.CaptchaSiteKey) == "" || strings.TrimSpace(cfg.Secrets.Server.Pages.Contact.CaptchaSecretKey) == "") {
		missing := "captcha_site_key"
		if strings.TrimSpace(cfg.Server.Pages.Contact.CaptchaSiteKey) != "" {
			missing = "captcha_secret_key"
		}
		log.Printf("WARN captcha provider disabled key=server.pages.contact.%s provider=%s", missing, captchaProvider)
		captchaProvider = "simple"
	}
	if captchaProvider != "simple" && captchaProvider != "recaptcha" && captchaProvider != "hcaptcha" {
		log.Printf("WARN invalid captcha provider; using simple key=server.pages.contact.captcha")
		captchaProvider = "simple"
	}
	cfg.Server.Pages.Contact.Captcha = captchaProvider
	captchaVerifier := server.NewConfiguredContactCaptcha(simpleCaptcha, captchaProvider, cfg.Secrets.Server.Pages.Contact.CaptchaSecretKey)
	contactWindow, contactWindowErr := time.ParseDuration(cfg.Server.Pages.Contact.Antispam.Window)
	if contactWindowErr != nil || contactWindow <= 0 {
		contactWindow = time.Hour
	}
	contactWorkflow := &server.ContactWorkflow{
		DB: db, PCIDSS: cfg.Server.Compliance.PCIDSS, InstallationSecret: projectSecrets["installation_secret"], PreviousInstallationSecret: previousInstallationSecret, PreviousInstallationSecretUntil: previousInstallationSecretUntil, EncryptionKey: encryptionKey,
		PGPPublicKey: func() []byte {
			if !pgpReady {
				return nil
			}
			return readResolvedProjectPGPPublicKey(pgpSecurityDir)
		},
		PGPLock: func() (func(), error) {
			return lockResolvedProjectPGP(pgpSecurityDir)
		},
		FQDN: staticFQDN(), AppName: cfg.Server.Branding.Title, AppVersion: runConfig.Version, Commit: runConfig.CommitID,
		PublicAbuseEmail: PublicAbuseEmail(cfg), Captcha: captchaVerifier, IssueCaptcha: captchaIssuer,
		Delivery:        NewNotificationContactDelivery(notificationManager),
		CaptchaProvider: captchaProvider,
		CaptchaSiteKey:  cfg.Server.Pages.Contact.CaptchaSiteKey,
		EmailEnabled: func() bool {
			return notificationManager != nil && notificationManager.Status().Enabled || len(ContactWebhooks(config.Get(), "abuse")) > 0 || len(ContactWebhooks(config.Get(), "privacy")) > 0
		},
		SecurityDelivery: NewNotificationSecurityReportDelivery(notificationManager, config.Get, func() string { return ResolveContactEmail(config.Get(), "security") }),
		ResolveRecipient: func(role string) string { return ResolveContactEmail(config.Get(), role) },
		MinFill:          time.Duration(cfg.Server.Pages.Contact.Antispam.MinFillSeconds) * time.Second,
		MaxAge:           time.Duration(cfg.Server.Pages.Contact.Antispam.MaxAgeSeconds) * time.Second,
		ReviewMin:        time.Duration(cfg.Server.Pages.Contact.Antispam.ReviewMinSeconds) * time.Second,
		ReviewMax:        time.Duration(cfg.Server.Pages.Contact.Antispam.ReviewMaxSeconds) * time.Second,
		PerIP:            cfg.Server.Pages.Contact.Antispam.PerIP,
		PerEmail:         cfg.Server.Pages.Contact.Antispam.PerEmail,
		Global:           cfg.Server.Pages.Contact.Antispam.Global,
		Window:           contactWindow,
		MaxLinks:         cfg.Server.Pages.Contact.Antispam.MaxLinks,
		RejectMarkup:     cfg.Server.Pages.Contact.Antispam.RejectMarkup,
		BlockedWords:     cfg.Server.Pages.Contact.Antispam.BlockedWords,
		BlockedDomains:   cfg.Server.Pages.Contact.Antispam.BlockedEmailDomains,
		StrikeLimit:      cfg.Server.Pages.Contact.Antispam.Strikes,
		BanDuration:      time.Duration(cfg.Server.Pages.Contact.Antispam.BanHours) * time.Hour,
		DuplicateWindow:  time.Duration(cfg.Server.Pages.Contact.Antispam.DuplicateWindowHours) * time.Hour,
	}
	srv.SetContactWorkflow(contactWorkflow)
	srv.StartHealthStatsPersistence()
	defer srv.StopHealthStatsPersistence()

	var geoipScheduler *scheduler.Scheduler
	var geoipStateMu sync.Mutex
	schedulerNotifications := &schedulerNotificationState{}
	geoipScheduler = scheduler.New()
	geoipScheduler.SetRunStartHandlerContext(func(ctx context.Context, name string, started time.Time) error {
		acquired, err := db.BeginScheduledTaskRunContext(ctx, name, schedulerOwner, started, schedulerTaskLease(cfg, name))
		if err != nil {
			return fmt.Errorf("persist %s running state: %w", name, err)
		}
		if !acquired {
			return fmt.Errorf("scheduled task %q is locked by another run", name)
		}
		return nil
	})
	geoipScheduler.SetSkippedRunHandlerContext(func(ctx context.Context, name string, scheduled time.Time) error {
		return db.RecordSkippedScheduledTaskOccurrenceContext(ctx, name, scheduled)
	})
	geoipScheduler.SetRunFinishHandler(func(name string, started, finished time.Time, runErr error) {
		if err := db.CompleteScheduledTaskRun(name, schedulerOwner, started, finished, runErr); err != nil {
			logSchedulerf("WARN could not finalize %s run state: %v", name, err)
		}
		if runErr == nil {
			schedulerNotifications.taskRecovered(name)
		}
	})
	geoipScheduler.SetShutdownTimeoutHandler(func(names []string) error {
		if len(names) == 0 {
			return nil
		}
		return db.InterruptScheduledTaskRuns(schedulerOwner, names, time.Now())
	})
	geoipScheduler.SetErrorHandlerContext(func(taskCtx context.Context, taskName string, taskErr error) {
		current := config.Get()
		if taskErr == nil {
			return
		}
		notification := schedulerFailureNotification(taskName, current)
		if notification == "" || !schedulerNotifications.taskFailureNotificationDue(taskName, time.Now()) {
			return
		}
		nextRun := "unknown"
		for _, task := range geoipScheduler.GetTasks() {
			if task.Name == taskName {
				nextRun = task.NextRun.UTC().Format(time.RFC3339)
				break
			}
		}
		errorText := RedactNotificationError(taskErr.Error(), current)
		notificationCtx := schedulerFailureNotificationContext(taskCtx)
		if notification == "backup_failed" {
			SendOperatorNotificationContext(notificationCtx, notificationManager, current, "backup_failed", map[string]string{"filename": "unknown", "error": errorText}, 5*time.Second)
			return
		}
		if notification == "ssl_renewal_failed" {
			expiresIn, expiryDate, certificateDomain := "unknown", "unknown", server.GetFQDN(paths.ProjectName)
			if certificate, ok := sslManager.Status(); ok && !certificate.NotAfter.IsZero() {
				expiresIn = strconv.Itoa(int(time.Until(certificate.NotAfter).Hours() / 24))
				expiryDate = certificate.NotAfter.UTC().Format(time.RFC3339)
				if certificate.Domain != "" {
					certificateDomain = certificate.Domain
				}
			}
			SendOperatorNotificationContext(notificationCtx, notificationManager, current, "ssl_renewal_failed", map[string]string{"error": errorText, "expires_in": expiresIn, "expiry_date": expiryDate, "next_retry": nextRun, "certificate_domain": certificateDomain}, 5*time.Second)
			return
		}
		SendOperatorNotificationContext(notificationCtx, notificationManager, current, "scheduler_error", map[string]string{"task_name": taskName, "error": errorText, "next_run": nextRun}, 5*time.Second)
	})
	runtimeCache, cacheErr := cache.New(cfg.Server.Cache, cfg.Secrets.Server.Cache.URL, *configDir)
	if cacheErr != nil {
		log.Printf("WARN optional cache is unavailable for this run: %v", cacheErr)
	}
	srv.SetOwnerTokenCache(runtimeCache)
	if runtimeCache != nil {
		defer func() {
			if err := runtimeCache.Close(); err != nil {
				log.Printf("WARN could not close optional cache: %v", err)
			}
		}()
	}
	refreshGeoIPCache := func(cacheCtx context.Context) error {
		return warmGeoIPCache(cacheCtx, runtimeCache)
	}
	RegisterGeoIPUpdateTaskInDir(geoipScheduler, db, cfg, dataGeoIPDir, &geoipStateMu, refreshGeoIPCache)
	var httpServers []*http.Server
	var serverTLS []bool
	displayIPTaskEnabled := cfg.Server.Scheduler.Tasks["public_ip_refresh"].Enabled
	var displayHostMu sync.RWMutex
	displayHost := resolveStartupFQDN(displayIPTaskEnabled)
	refreshDisplayHost := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current := config.Get()
		if current == nil {
			current = cfg
		}
		next := resolveStartupFQDN(current.Server.Scheduler.Tasks["public_ip_refresh"].Enabled)
		if err := ctx.Err(); err != nil {
			return err
		}
		displayHostMu.Lock()
		previous := displayHost
		displayHost = next
		displayHostMu.Unlock()
		if next != previous {
			urls := startupURLs(next, current.Server.BaseURL, httpServers, serverTLS)
			if len(urls) == 0 {
				logSchedulerf("WARN public server URL display has no resolved public hostname")
			} else {
				logSchedulerf("DEBUG public server URLs refreshed: %s", strings.Join(urls, ", "))
			}
		}
		return nil
	}
	RegisterPublicIPRefreshTask(geoipScheduler, db, cfg, refreshDisplayHost)
	RegisterBackupTasksWithSecurity(geoipScheduler, db, cfg, *configDir, pgpSecurityDir, *dataDir, *backupDir, dbPath, notificationManager)
	RegisterLogRotationTask(geoipScheduler, db, cfg, logManager)
	RegisterTokenCleanupTask(geoipScheduler, db, cfg)
	RegisterIPBlockCleanupTask(geoipScheduler, db, cfg)
	RegisterDatabaseCheckTask(geoipScheduler, db, cfg, notificationManager, schedulerNotifications)
	RegisterDiskCheckTask(geoipScheduler, db, cfg, notificationManager, *dataDir, *logsDir, *backupDir, schedulerNotifications)
	RegisterHealthcheckSelfTask(geoipScheduler, db, cfg, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current := config.Get()
		if current == nil {
			current = cfg
		}
		err := selfHealthCheck(ctx, httpServers, serverTLS, current.Server.BaseURL, current.Server.APIVersion)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	})
	RegisterSecurityCleanupTask(geoipScheduler, db, cfg, pgpSecurityDir)
	RegisterCookieKeyRotationTask(geoipScheduler, db, cfg)
	RegisterPGPKeyserverRetryTask(geoipScheduler, db, cfg, pgpSecurityDir)
	blocklists := RegisterSecurityDataTasksWithPaths(geoipScheduler, db, cfg, dataSecurityDir, dataBlocklistsDir, srv, runtimeCache)
	warmCtx, cancelWarm := context.WithTimeout(context.Background(), 5*time.Second)
	if err := warmDatasetCaches(warmCtx, runtimeCache, blocklists); err != nil {
		log.Printf("WARN optional dataset cache warming failed: %v", err)
	}
	cancelWarm()
	srv.SetScheduler(geoipScheduler)
	RegisterHealthProbeTask(geoipScheduler, db, cfg, func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		srv.RefreshHealth()
		return ctx.Err()
	})
	RegisterSSLRenewalTask(geoipScheduler, sslManager, sslDomains, cfg, db, notificationManager)
	updateRestart := make(chan struct{}, 1)
	RegisterUpdateTaskWithInstaller(geoipScheduler, cfg, *dataDir, startedElevated, db, updateRestart, installer)
	if _, err := backup.CleanupIncomplete(context.Background(), *backupDir, time.Now()); err != nil {
		log.Printf("Warning: startup incomplete backup cleanup failed: %v", err)
	}
	for name, scheduled := range interruptedTasks {
		geoipScheduler.QueueInterruptedTask(name, scheduled)
	}
	// Setup graceful shutdown
	serverReload := make(chan struct{}, 1)
	httpServeCtx, cancelHTTPServe := context.WithCancel(ctx)
	defer cancelHTTPServe()
	makeHTTPServer := func(address net.Addr, isTLS bool, current *config.ServerConfig) *http.Server {
		var handler http.Handler = srv.Router()
		if current.Server.SSL.Enabled {
			handler = sslManager.GetHTTPHandler(handler)
		}
		server := &http.Server{
			Addr: address.String(), Handler: handler,
			ReadTimeout:  ParseConfigDuration(current.Server.Limits.ReadTimeout, 30*time.Second),
			WriteTimeout: ParseConfigDuration(current.Server.Limits.WriteTimeout, 30*time.Second),
			IdleTimeout:  ParseConfigDuration(current.Server.Limits.IdleTimeout, 120*time.Second),
		}
		if isTLS {
			server.TLSConfig = tlsConfig
		}
		return server
	}
	dispatchers := append([]*ConnectionDispatcher(nil), startupDispatchers...)
	servingDispatchers := make([]*ConnectionDispatcher, 0)
	serverLeases := make([]*DispatchListener, 0)
	httpServers = make([]*http.Server, 0)
	serverTLS = make([]bool, 0)
	hasHTTPListener, hasTLSListener := false, false
	if runConfig.SchedulerTask == "" {
		var firstBindErr error
		portValues := strings.Split(*port, ",")
		for index, portValue := range portValues {
			portValue = strings.TrimSpace(portValue)
			if httpsOnlyPortPair(*port, index) {
				for len(dispatchers) <= index {
					dispatchers = append(dispatchers, nil)
				}
				continue
			}
			if portValue == "" {
				runtimeFatalExit(70, "empty server port in %q", *port)
			}
			isTLS := index < len(tlsPorts) && tlsPorts[index]
			if !tlsListenerUsable(isTLS, tlsConfig) {
				if index < len(dispatchers) && dispatchers[index] != nil {
					_ = dispatchers[index].Close()
					dispatchers[index] = nil
				}
				if index < len(prebound) && prebound[index] != nil {
					_ = prebound[index].Close()
					prebound[index] = nil
				}
				for len(dispatchers) <= index {
					dispatchers = append(dispatchers, nil)
				}
				continue
			}
			var dispatcher *ConnectionDispatcher
			var listener net.Listener
			if index < len(dispatchers) && dispatchers[index] != nil {
				dispatcher = dispatchers[index]
				listener = dispatcher.listener
				if tcpAddress, ok := dispatcher.listener.Addr().(*net.TCPAddr); ok {
					*address = tcpAddress.IP.String()
				}
			} else {
				listen := runConfig.Listen
				if listen == nil {
					listen = net.Listen
				}
				boundAddress := *address
				var listenErr error
				if startedElevated && index < len(prebound) && prebound[index] != nil {
					listener = prebound[index]
				} else {
					listener, boundAddress, listenErr = listenWithIPv4Fallback(listen, *address, portValue)
				}
				if listenErr != nil {
					if firstBindErr == nil {
						firstBindErr = fmt.Errorf("%s:%s: %w", *address, portValue, listenErr)
					}
					log.Printf("WARN server listener %s:%s is unavailable: %v", *address, portValue, listenErr)
					if index < len(dispatchers) {
						dispatchers[index] = nil
					} else {
						for len(dispatchers) < index {
							dispatchers = append(dispatchers, nil)
						}
						dispatchers = append(dispatchers, nil)
					}
					continue
				}
				*address = boundAddress
				dispatcher = NewConnectionDispatcher(listener)
				if index < len(dispatchers) {
					dispatchers[index] = dispatcher
				} else {
					for len(dispatchers) < index {
						dispatchers = append(dispatchers, nil)
					}
					dispatchers = append(dispatchers, dispatcher)
				}
			}
			serverTLS = append(serverTLS, isTLS)
			if isTLS {
				hasTLSListener = true
			} else {
				hasHTTPListener = true
			}
			lease := dispatcher.Replace()
			servingDispatchers = append(servingDispatchers, dispatcher)
			serverLeases = append(serverLeases, lease)
			httpServers = append(httpServers, makeHTTPServer(listener.Addr(), isTLS, cfg))
		}
		if len(httpServers) == 0 {
			runtimeFatalExit(70, "no server listener could be bound for address %s and ports %s: %v; check the listener address, port availability and bind permissions", *address, *port, firstBindErr)
		}
	}
	defer func() {
		for _, dispatcher := range dispatchers {
			if dispatcher != nil {
				_ = dispatcher.Close()
			}
		}
	}()
	if runConfig.SchedulerTask == "" && cfg.Server.SSL.Enabled && cfg.Server.SSL.LetsEncrypt.Enabled {
		challengeType := sslmanager.ParseChallenge(cfg.Server.SSL.LetsEncrypt.Challenge)
		if challengeType == "tls-alpn-01" && !hasTLSListener {
			log.Printf("WARN Let's Encrypt TLS-ALPN-01 is disabled for this run because no HTTPS listener is configured")
			cfg.Server.SSL.LetsEncrypt.Enabled = false
		}
		if challengeType == "http-01" && !hasHTTPListener {
			log.Printf("WARN Let's Encrypt HTTP-01 is disabled for this run because no HTTP listener is configured")
			cfg.Server.SSL.LetsEncrypt.Enabled = false
		}
	}
	startServer := func(httpServer *http.Server, listener net.Listener, isTLS bool) {
		portValues := strings.Split(strings.TrimSpace(*port), ",")
		if len(portValues) == 2 && len(serverTLS) == 2 && !isTLS && serverTLS[1] {
			httpServer.Handler = srv.HTTPRedirectMiddleware(httpServer.Handler, strings.TrimSpace(portValues[1]), server.GetFQDN(paths.ProjectName), sslDomains)
		}
		log.Printf("Server listening on %s", listener.Addr())
		go func() {
			serveListener := listener
			if isTLS {
				serveListener = tls.NewListener(listener, tlsConfig)
			}
			if err := RunListener(httpServeCtx, ListenerConfig{Server: httpServer, Listener: serveListener}); err != nil {
				log.Printf("Server error on %s: %v", listener.Addr(), err)
			}
		}()
	}
	defer geoipScheduler.Stop()
	i2pCtx, cancelI2P := context.WithCancel(ctx)
	defer cancelI2P()
	torCtx, cancelTor := context.WithCancel(ctx)
	defer cancelTor()
	var i2pService *overlay.I2PService
	var i2pMu sync.Mutex
	var i2pAddressLogged sync.Once
	var torService *overlay.TorService
	var torHTTPServer *http.Server
	var torMu sync.Mutex
	var torAddressLogged sync.Once
	torManagerStarted := false
	torReload := make(chan struct{}, 1)
	torDone := make(chan struct{})
	i2pReload := make(chan struct{}, 1)
	i2pDone := make(chan struct{})
	i2pManagerStarted := false
	disableOverlayHealthTask := func(name string, current *config.ServerConfig) {
		geoipScheduler.RemoveTask(name)
		task := current.Server.Scheduler.Tasks[name]
		schedule := strings.TrimSpace(task.Schedule)
		if schedule == "" {
			schedule = "@every 10m"
		}
		interval := scheduledInterval(schedule)
		if interval <= 0 {
			interval = 10 * time.Minute
		}
		location := schedulerLocation(current.Server.Scheduler.Timezone)
		next := schedulerNext(schedule, time.Now(), location, interval)
		if err := db.SaveScheduledTaskWithSchedule(name, schedule, next, false); err != nil {
			log.Printf("WARN could not persist disabled %s task: %v", name, err)
		}
	}
	torHealthCheck := func(healthCtx context.Context) error {
		torMu.Lock()
		active := torService
		torMu.Unlock()
		if active == nil {
			return errors.New("managed Tor service is not running")
		}
		if err := active.CheckControl(healthCtx); err != nil {
			select {
			case torReload <- struct{}{}:
			default:
			}
			return err
		}
		return nil
	}
	i2pHealthCheck := func(healthCtx context.Context) error {
		select {
		case <-healthCtx.Done():
			return healthCtx.Err()
		default:
		}
		i2pMu.Lock()
		active := i2pService
		i2pMu.Unlock()
		if active == nil {
			select {
			case i2pReload <- struct{}{}:
			default:
			}
			return errors.New("managed I2P service is not running")
		}
		if status := active.Status(); status != "running" {
			select {
			case i2pReload <- struct{}{}:
			default:
			}
			return fmt.Errorf("managed I2P service status is %s", status)
		}
		return nil
	}
	torBinaryAvailable := false
	if cfg.Tor.Enabled {
		_, torErr := overlay.ResolveTorBinary(cfg.Tor.Binary)
		torBinaryAvailable = torErr == nil
	}
	startTorManager := runConfig.SchedulerTask == "" || runConfig.SchedulerTask == "tor_health" && cfg.Tor.Enabled && torBinaryAvailable
	if startTorManager {
		torManagerStarted = true
		if cfg.Tor.Enabled && torBinaryAvailable {
			RegisterOverlayHealthTask(geoipScheduler, db, cfg, "tor_health", "@every 10m", torHealthCheck)
		} else {
			disableOverlayHealthTask("tor_health", cfg)
		}
		srv.SetTorState(false, "disabled", "")
		go func() {
			defer close(torDone)
			var service *overlay.TorService
			var backendHTTPServer *http.Server
			var vanityManager *overlay.VanityManager
			stopService := func() {
				if backendHTTPServer != nil {
					shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = backendHTTPServer.Shutdown(shutdownCtx)
					shutdownCancel()
					backendHTTPServer = nil
				}
				if service != nil {
					_ = service.Close()
					service = nil
				}
				torMu.Lock()
				torService = nil
				torHTTPServer = nil
				torMu.Unlock()
				srv.SetTorService(nil)
			}
			waitForChange := func(delay time.Duration) bool {
				timer := time.NewTimer(delay)
				defer timer.Stop()
				select {
				case <-torCtx.Done():
					return false
				case <-torReload:
					return true
				case <-timer.C:
					return true
				}
			}
			for {
				current := config.Get()
				if current == nil {
					current = cfg
				}
				if !current.Tor.Enabled {
					stopService()
					if vanityManager != nil {
						srv.SetTorVanityManager(nil)
						vanityManager = nil
					}
					srv.SetTorState(false, "disabled", "")
					if !waitForChange(time.Hour) {
						return
					}
					continue
				}
				if vanityManager == nil {
					created, vanityErr := overlay.NewVanityManager(*dataDir)
					if vanityErr != nil {
						log.Printf("Tor vanity search unavailable: %v", vanityErr)
					} else {
						vanityManager = created
						srv.SetTorVanityManager(created)
					}
				}
				srv.SetTorState(true, "starting", "")
				started, startErr := overlay.StartTor(torCtx, TorConfigFromConfig(current.Tor), overlay.Paths{Config: *configDir, Data: *dataDir, Logs: *logsDir})
				if startErr != nil {
					logging.Record("protocol.tor.error", []byte("Tor service startup failed: "+startErr.Error()))
					if errors.Is(startErr, overlay.ErrTorUnavailable) {
						log.Printf("INFO: Tor binary not found, hidden service disabled")
						srv.SetTorState(false, "disabled", "")
					} else {
						log.Printf("WARN: Tor hidden service unavailable: %v", startErr)
						srv.SetTorState(true, "unavailable", "")
					}
					retryDelay := time.Minute
					if errors.Is(startErr, overlay.ErrI2PStartupRetriesExhausted) {
						retryDelay = 10 * time.Minute
					}
					if !waitForChange(retryDelay) {
						return
					}
					continue
				}
				service = started
				torMu.Lock()
				torService = service
				torMu.Unlock()
				srv.SetTorService(service)
				backendHTTPServer = &http.Server{
					Addr: service.BackendListener().Addr().String(), Handler: server.TorBackendHandler(srv.Router()),
					ReadTimeout:  ParseConfigDuration(current.Server.Limits.ReadTimeout, 30*time.Second),
					WriteTimeout: ParseConfigDuration(current.Server.Limits.WriteTimeout, 30*time.Second),
					IdleTimeout:  ParseConfigDuration(current.Server.Limits.IdleTimeout, 120*time.Second),
				}
				torMu.Lock()
				torHTTPServer = backendHTTPServer
				torMu.Unlock()
				go func(server *http.Server, active *overlay.TorService) {
					if err := server.Serve(active.BackendListener()); err != nil && err != http.ErrServerClosed && !errors.Is(err, net.ErrClosed) {
						logging.Record("protocol.tor.error", []byte("Tor HTTP backend failed: "+err.Error()))
						log.Printf("Tor backend server error: %v", err)
						srv.SetTorState(true, "unavailable", "")
					}
				}(backendHTTPServer, service)
				address := service.OnionAddress()
				srv.SetTorState(true, "healthy", address)
				if address != "" {
					torAddressLogged.Do(func() { log.Printf("INFO: Tor hidden service address available: %s", address) })
				}
				healthTicker := time.NewTicker(30 * time.Second)
				select {
				case <-torCtx.Done():
					healthTicker.Stop()
					stopService()
					srv.SetTorState(false, "disabled", "")
					return
				case <-torReload:
					healthTicker.Stop()
					stopService()
					continue
				case <-service.Done():
					healthTicker.Stop()
					exitErr := service.ExitError()
					stopService()
					srv.SetTorState(true, "unavailable", "")
					if exitErr != nil {
						log.Printf("WARN: Tor process exited (%v); restarting the hidden service", exitErr)
					} else {
						log.Printf("WARN: Tor process exited cleanly; restarting the hidden service")
					}
				case <-healthTicker.C:
					healthTicker.Stop()
					healthCtx, healthCancel := context.WithTimeout(torCtx, 5*time.Second)
					healthErr := service.CheckControl(healthCtx)
					healthCancel()
					if healthErr != nil {
						log.Printf("WARN: Tor control health check failed; restarting the hidden service: %v", healthErr)
						stopService()
					}
				}
				healthTicker.Stop()
				if !waitForChange(time.Second) {
					srv.SetTorState(false, "disabled", "")
					return
				}
			}
		}()
	}
	if cfg.I2P.Enabled && (runConfig.SchedulerTask == "" || runConfig.SchedulerTask == "i2p_health") {
		RegisterOverlayHealthTask(geoipScheduler, db, cfg, "i2p_health", "@every 10m", i2pHealthCheck)
	} else if runConfig.SchedulerTask == "" {
		disableOverlayHealthTask("i2p_health", cfg)
	}
	startI2PManager := runConfig.SchedulerTask == "" || runConfig.SchedulerTask == "i2p_health" && cfg.I2P.Enabled
	if startI2PManager {
		i2pManagerStarted = true
		srv.SetI2PState(false, "none", "disabled", "")
		go func() {
			defer close(i2pDone)
			var service *overlay.I2PService
			var backendHTTPServer *http.Server
			stopService := func() {
				if backendHTTPServer != nil {
					shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = backendHTTPServer.Shutdown(shutdownCtx)
					shutdownCancel()
					backendHTTPServer = nil
				}
				if service != nil {
					_ = service.Close()
					service = nil
				}
				i2pMu.Lock()
				i2pService = nil
				i2pMu.Unlock()
			}
			waitForChange := func(delay time.Duration) bool {
				timer := time.NewTimer(delay)
				defer timer.Stop()
				select {
				case <-i2pCtx.Done():
					return false
				case <-i2pReload:
					return true
				case <-timer.C:
					return true
				}
			}
			for {
				current := config.Get()
				if current == nil {
					current = cfg
				}
				if !current.I2P.Enabled {
					stopService()
					srv.SetI2PState(false, "none", "disabled", "")
					if !waitForChange(time.Hour) {
						return
					}
					continue
				}
				srv.SetI2PState(true, "none", "starting", "")
				started, startErr := overlay.StartI2P(i2pCtx, overlay.I2PConfig{
					Enabled: true, Binary: current.I2P.Binary, SAMAddress: current.I2P.SAMAddress,
					VirtualPort: 80, InboundLength: 3, OutboundLength: 3, InboundQuantity: 5,
					OutboundQuantity: 5, SignatureType: 7, BootstrapTimeout: 300,
				}, overlay.Paths{Config: *configDir, Data: *dataDir, Logs: *logsDir})
				if startErr != nil {
					logging.Record("protocol.i2p.error", []byte("I2P service startup failed: "+startErr.Error()))
					state := "error"
					if errors.Is(startErr, overlay.ErrNoProvider) {
						state = "no_provider"
					} else if errors.Is(startErr, overlay.ErrI2PReseedCertificatesUnavailable) {
						state = "unavailable"
					}
					log.Printf("WARN: I2P not started: %v", startErr)
					srv.SetI2PState(state != "no_provider", "none", state, "")
					if !waitForChange(time.Minute) {
						return
					}
					continue
				}
				service = started
				i2pMu.Lock()
				i2pService = service
				i2pMu.Unlock()
				backend := service.BackendListener()
				backendHTTPServer = &http.Server{
					Addr: backend.Addr().String(), Handler: server.I2PBackendHandler(srv.Router()),
					ReadTimeout:  ParseConfigDuration(current.Server.Limits.ReadTimeout, 30*time.Second),
					WriteTimeout: ParseConfigDuration(current.Server.Limits.WriteTimeout, 30*time.Second),
					IdleTimeout:  ParseConfigDuration(current.Server.Limits.IdleTimeout, 120*time.Second),
				}
				go func(httpServer *http.Server, active *overlay.I2PService) {
					if err := httpServer.Serve(active.BackendListener()); err != nil && err != http.ErrServerClosed && !errors.Is(err, net.ErrClosed) {
						logging.Record("protocol.i2p.error", []byte("I2P HTTP backend failed: "+err.Error()))
						log.Printf("I2P backend server error: %v", err)
						srv.SetI2PState(true, string(active.Provider()), "error", "")
					}
				}(backendHTTPServer, service)
				if err := service.StartForward(); err != nil {
					logging.Record("protocol.i2p.error", []byte("I2P forwarding failed: "+err.Error()))
					log.Printf("WARN: I2P forwarding unavailable: %v", err)
					srv.SetI2PState(true, string(service.Provider()), "error", "")
					stopService()
					if !waitForChange(time.Minute) {
						return
					}
					continue
				}
				address := service.Address()
				if address != "" {
					i2pAddressLogged.Do(func() { log.Printf("INFO: I2P destination address available: %s", address) })
				}
				srv.SetI2PState(true, string(service.Provider()), service.Status(), address)
				ticker := time.NewTicker(time.Second)
				select {
				case <-i2pCtx.Done():
					ticker.Stop()
					stopService()
					srv.SetI2PState(false, "none", "disabled", "")
					return
				case <-i2pReload:
					ticker.Stop()
					stopService()
					continue
				case <-ticker.C:
					state := service.Status()
					address := ""
					if state == "running" {
						address = service.Address()
					}
					if address != "" {
						i2pAddressLogged.Do(func() { log.Printf("INFO: I2P destination address available: %s", address) })
					}
					srv.SetI2PState(true, string(service.Provider()), state, address)
				}
				ticker.Stop()
				if !waitForChange(time.Second) {
					srv.SetI2PState(false, "none", "disabled", "")
					return
				}
			}
		}()
	}
	if runConfig.SchedulerTask == "" {
		logSchedulerStartup(geoipScheduler)
		geoipScheduler.Start()
		srv.RefreshHealth()
	}
	runtimeStartedAt := time.Now().UTC()
	for index, httpServer := range httpServers {
		startServer(httpServer, serverLeases[index], serverTLS[index])
	}
	if pendingUpdate.CandidateActive {
		serverName := ""
		if len(sslDomains) > 0 {
			serverName = sslDomains[0]
		}
		readinessListeners := make([]net.Listener, len(serverLeases))
		for index, listener := range serverLeases {
			readinessListeners[index] = listener
		}
		if err := waitForUpdateReadiness(ctx, readinessListeners, serverTLS, serverName); err != nil {
			runtimeFatalExit(70, "%v", err)
		}
		var markReadyErr error
		if consumedAttempt {
			markReadyErr = installer.MarkUpdateReadyFromConsumedAttempt(runConfig.Version)
		} else {
			markReadyErr = installer.MarkUpdateReady(runConfig.Version)
		}
		if markReadyErr != nil {
			runtimeFatalExit(70, "persist update readiness: %v", markReadyErr)
		}
		candidateWatchdog.Stop()
		log.Printf("INFO update candidate reached local readiness")
		if consumedAttempt && updatepkg.WindowsServiceProcess() {
			waitForWindowsUpdateFinalization(installer, db)
		}
	}
	processSignals := make(chan os.Signal, 32)
	stopProcessSignals := processsignal.Notify(processSignals)
	defer stopProcessSignals()
	reloadManager := config.NewConfigReloadManagerWithResolvedPaths(configPath, secretsPath, assetsDir, cfg, func(previous, next *config.ServerConfig, changedKeys []string) {
		if len(changedKeys) > 0 {
			if err := db.RecordAuditEvent("config", "config.updated", "", "config", "server.yml", map[string]any{"changed_keys": changedKeys}, true); err != nil {
				log.Printf("WARN could not record configuration audit event: %v", err)
			}
		}
		if !secretStringEqual(previous.Secrets.Server.Notifications.Email.SMTP.Password, next.Secrets.Server.Notifications.Email.SMTP.Password) {
			if err := db.RecordAuditEvent("config", "config.smtp_updated", "", "config", "server.smtp", nil, true); err != nil {
				log.Printf("WARN could not record SMTP configuration audit event: %v", err)
			}
		}
		if !reflect.DeepEqual(previous.Server.Branding, next.Server.Branding) {
			if err := db.RecordAuditEvent("config", "config.branding_updated", "", "config", "server.branding", nil, true); err != nil {
				log.Printf("WARN could not record branding configuration audit event: %v", err)
			}
		}
		if persistentLoggingAvailable && (!reflect.DeepEqual(previous.Server.Logs, next.Server.Logs) || !sameSecretLokiMetrics(previous.Secrets.Metrics.Loki, next.Secrets.Metrics.Loki) || !sameSecretLokiLogging(previous.Secrets.Server.Logs, next.Secrets.Server.Logs)) {
			updatedLogs, err := configureLogging(*logsDir, next, runConfig, *configDir)
			if err != nil {
				log.Printf("WARN could not apply logging configuration: %v", err)
			} else {
				previousLogs := logManager
				logManager = updatedLogs
				if err := previousLogs.Close(); err != nil {
					log.Printf("WARN could not close previous log configuration: %v", err)
				}
			}
		}
		if previous.Server.Scheduler.Tasks["log_rotation"] != next.Server.Scheduler.Tasks["log_rotation"] || !reflect.DeepEqual(previous.Server.Logs, next.Server.Logs) {
			RegisterLogRotationTask(geoipScheduler, db, next, logManager)
		}
		if previous.Server.Scheduler.Tasks["token_cleanup"] != next.Server.Scheduler.Tasks["token_cleanup"] || previous.Server.Tokens.IdlePurgeDays != next.Server.Tokens.IdlePurgeDays || previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone {
			RegisterTokenCleanupTask(geoipScheduler, db, next)
		}
		if !reflect.DeepEqual(previous.Server.Scheduler, next.Server.Scheduler) || !reflect.DeepEqual(previous.Server.Notifications.DatabaseError, next.Server.Notifications.DatabaseError) {
			RegisterDatabaseCheckTask(geoipScheduler, db, next, notificationManager, schedulerNotifications)
		}
		if !reflect.DeepEqual(previous.Server.Scheduler, next.Server.Scheduler) || !reflect.DeepEqual(previous.Server.Notifications.DiskLow, next.Server.Notifications.DiskLow) {
			RegisterDiskCheckTask(geoipScheduler, db, next, notificationManager, *dataDir, *logsDir, *backupDir, schedulerNotifications)
		}
		if !reflect.DeepEqual(previous.Server.Scheduler, next.Server.Scheduler) {
			timezoneChanged := previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone
			RegisterHealthcheckSelfTask(geoipScheduler, db, next, func(ctx context.Context) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				current := config.Get()
				if current == nil {
					current = next
				}
				err := selfHealthCheck(ctx, httpServers, serverTLS, current.Server.BaseURL, current.Server.APIVersion)
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}, timezoneChanged)
			RegisterIPBlockCleanupTask(geoipScheduler, db, next, timezoneChanged)
			RegisterHealthProbeTask(geoipScheduler, db, next, func(ctx context.Context) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				srv.RefreshHealth()
				return ctx.Err()
			}, timezoneChanged)
		}
		if torManagerStarted && (!reflect.DeepEqual(previous.Tor, next.Tor) || schedulerTaskReloadRequired(previous, next, "tor_health")) {
			select {
			case torReload <- struct{}{}:
			default:
			}
			if next.Tor.Enabled {
				RegisterOverlayHealthTask(geoipScheduler, db, next, "tor_health", "@every 10m", torHealthCheck, previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone)
			} else {
				disableOverlayHealthTask("tor_health", next)
			}
		}
		if i2pManagerStarted && (!reflect.DeepEqual(previous.I2P, next.I2P) || schedulerTaskReloadRequired(previous, next, "i2p_health")) {
			select {
			case i2pReload <- struct{}{}:
			default:
			}
			if next.I2P.Enabled {
				RegisterOverlayHealthTask(geoipScheduler, db, next, "i2p_health", "@every 10m", i2pHealthCheck, previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone)
			} else {
				disableOverlayHealthTask("i2p_health", next)
			}
		}
		if !reflect.DeepEqual(previous.Server.Notifications, next.Server.Notifications) || !secretStringEqual(previous.Secrets.Server.Notifications.Email.SMTP.Password, next.Secrets.Server.Notifications.Email.SMTP.Password) || !reflect.DeepEqual(previous.Server.Contact, next.Server.Contact) {
			ReloadNotifications(notificationManager, next, *configDir)
		}
		ConfigureUpdateNotifications(notificationManager, next, *dataDir)
		if !reflect.DeepEqual(previous.Server.Scheduler, next.Server.Scheduler) || !secretStringEqual(previous.Secrets.Backup.Encryption.Password, next.Secrets.Backup.Encryption.Password) || previous.Server.Compliance != next.Server.Compliance {
			backupScheduleMu.Lock()
			RegisterBackupTasksWithSecurity(geoipScheduler, db, next, *configDir, pgpSecurityDir, *dataDir, *backupDir, dbPath, notificationManager)
			backupScheduleMu.Unlock()
		}
		if previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone || previous.Server.Security.Reports.RetentionDays != next.Server.Security.Reports.RetentionDays || previous.Server.Scheduler.Tasks["security_cleanup"] != next.Server.Scheduler.Tasks["security_cleanup"] {
			RegisterSecurityCleanupTask(geoipScheduler, db, next, pgpSecurityDir)
		}
		if schedulerTaskReloadRequired(previous, next, "cookie_key_rotation") {
			RegisterCookieKeyRotationTask(geoipScheduler, db, next)
		}
		if strings.Join(previous.Web.Security.Keyservers, "\x00") != strings.Join(next.Web.Security.Keyservers, "\x00") || schedulerTaskReloadRequired(previous, next, "keyserver_retry") {
			RegisterPGPKeyserverRetryTask(geoipScheduler, db, next, pgpSecurityDir)
		}
		if !reflect.DeepEqual(previous.Server.Update, next.Server.Update) || schedulerTaskReloadRequired(previous, next, "update_check") {
			RegisterUpdateTaskWithInstaller(geoipScheduler, next, *dataDir, startedElevated, db, updateRestart, installer)
		}
		if !reflect.DeepEqual(previous.Server.Security.Blocklists, next.Server.Security.Blocklists) || !reflect.DeepEqual(previous.Server.Scheduler.Tasks["blocklist_update"], next.Server.Scheduler.Tasks["blocklist_update"]) || !reflect.DeepEqual(previous.Server.Scheduler.Tasks["cve_update"], next.Server.Scheduler.Tasks["cve_update"]) || previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone || !reflect.DeepEqual(previous.Data, next.Data) || !reflect.DeepEqual(previous.Server.TrustedProxies, next.Server.TrustedProxies) {
			RegisterSecurityDataTasksWithPaths(geoipScheduler, db, next, dataSecurityDir, dataBlocklistsDir, srv, runtimeCache)
		}
		geoIPTaskChanged := !reflect.DeepEqual(previous.Server.Scheduler.Tasks["geoip_update"], next.Server.Scheduler.Tasks["geoip_update"])
		geoIPTimezoneChanged := previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone
		if geoIPTaskChanged || geoIPTimezoneChanged {
			RegisterGeoIPUpdateTaskInDir(geoipScheduler, db, next, dataGeoIPDir, &geoipStateMu, refreshGeoIPCache, geoIPTimezoneChanged)
		}
		if schedulerTaskReloadRequired(previous, next, "public_ip_refresh") {
			RegisterPublicIPRefreshTask(geoipScheduler, db, next, refreshDisplayHost)
			if err := refreshDisplayHost(context.Background()); err != nil {
				log.Printf("WARN public server URL display refresh failed: %v", err)
			}
		}
		if sslManagerReloadRequired(previous, next) {
			sslDomains = resolvedSSLDomains(next.Server.SSL.LetsEncrypt.Domains)
			sslManager.UpdateConfig(sslManagerConfigForReload(previous, next, *configDir, db))
		}
		if sslRenewalReloadRequired(previous, next) {
			resetNextRun := previous.Server.Scheduler.Timezone != next.Server.Scheduler.Timezone
			registerSSLRenewalTaskWithReset(geoipScheduler, sslManager, sslDomains, next, db, resetNextRun, notificationManager)
		}
		srv.ApplyConfig(next)
		if previous.Server.BaseURL != next.Server.BaseURL || previous.Server.Limits.ReadTimeout != next.Server.Limits.ReadTimeout || previous.Server.Limits.WriteTimeout != next.Server.Limits.WriteTimeout || previous.Server.Limits.IdleTimeout != next.Server.Limits.IdleTimeout {
			select {
			case serverReload <- struct{}{}:
			default:
			}
		}
		if !reflect.DeepEqual(TorConfigFromConfig(previous.Tor), TorConfigFromConfig(next.Tor)) {
			select {
			case torReload <- struct{}{}:
			default:
			}
		}
	})
	srv.SetConfigReloadManager(reloadManager)
	reloadManager.Start()
	defer reloadManager.Stop()
	if runConfig.SchedulerTask != "" {
		taskErr := geoipScheduler.RunNow(runConfig.SchedulerTask)
		auditErr := db.RecordAuditEventFromSource("scheduler", "scheduler.task_manual_run", "cli", "", "task", runConfig.SchedulerTask, map[string]any{"source": "cli"}, taskErr == nil)
		if auditErr != nil {
			return errors.Join(taskErr, fmt.Errorf("record manual scheduler run audit event: %w", auditErr))
		}
		return taskErr
	}

	torAddress := func() string {
		torMu.Lock()
		active := torService
		torMu.Unlock()
		if active == nil {
			return ""
		}
		return active.OnionAddress()
	}
	i2pAddress := func() string {
		i2pMu.Lock()
		active := i2pService
		i2pMu.Unlock()
		if active == nil {
			return ""
		}
		return active.Address()
	}
	displayHostMu.RLock()
	startupDisplayHost := displayHost
	displayHostMu.RUnlock()
	printStartupBanner(ctx, cfg, runConfig, *dataDir, httpServers, serverTLS, torManagerStarted && cfg.Tor.Enabled && torBinaryAvailable, torAddress, i2pAddress, setupToken, startupDisplayHost, notificationManager.Status())
	if err := db.RecordAuditEvent("server", "server.started", "", "server", runConfig.Version, map[string]any{"version": runConfig.Version, "mode": mode.GetAppModeString()}, true); err != nil {
		log.Printf("WARN could not record server start audit event: %v", err)
	}
	SendOperatorNotification(notificationManager, cfg, "startup", map[string]string{"version": runConfig.Version, "mode": mode.GetAppModeString(), "hostname": notificationHostname(os.Hostname)}, 5*time.Second)
	restartForUpdate, runErr := RunProcess(ctx, ProcessConfig{
		Restart: updateRestart,
		Reload:  serverReload,
		signals: processSignals,
		OnReopenLogs: func() {
			if err := logManager.Reopen(); err != nil {
				log.Printf("ERROR could not reopen log files: %v", err)
				return
			}
			log.Print("Log files reopened")
		},
		OnStatus: func() {
			stats, statsErr := db.GetStats()
			if statsErr != nil {
				log.Printf("Status: version=%s mode=%s uptime=%s database=error", runConfig.Version, mode.GetAppModeString(), time.Since(runtimeStartedAt).Round(time.Second))
				return
			}
			log.Printf("Status: version=%s mode=%s uptime=%s zipcodes=%v states=%v", runConfig.Version, mode.GetAppModeString(), time.Since(runtimeStartedAt).Round(time.Second), stats["total_zipcodes"], stats["total_states"])
		},
		OnReload: func() {
			current := config.Get()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			for index, oldServer := range httpServers {
				lease := servingDispatchers[index].Replace()
				if err := oldServer.Shutdown(ctx); err != nil {
					log.Printf("Server timeout reload forced shutdown: %v", err)
				}
				newServer := makeHTTPServer(servingDispatchers[index].listener.Addr(), serverTLS[index], current)
				httpServers[index] = newServer
				startServer(newServer, lease, serverTLS[index])
			}
			cancel()
		},
		Shutdown: func(_ context.Context, restart bool) error {
			log.Println("Shutting down server...")
			geoipScheduler.Stop()
			srv.BeginShutdown()
			cancelHTTPServe()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			for _, httpServer := range httpServers {
				if err := httpServer.Shutdown(ctx); err != nil {
					log.Printf("Server forced to shutdown: %v", err)
				}
			}
			cancelI2P()
			if i2pManagerStarted {
				select {
				case <-i2pDone:
				case <-ctx.Done():
					log.Printf("I2P startup or shutdown exceeded its deadline")
				}
			}
			cancelTor()
			select {
			case <-torDone:
			case <-ctx.Done():
				log.Printf("Tor startup or shutdown exceeded its deadline")
			}
			torMu.Lock()
			torBackendHTTPServer := torHTTPServer
			activeTorService := torService
			torMu.Unlock()
			if torBackendHTTPServer != nil {
				if err := torBackendHTTPServer.Shutdown(ctx); err != nil {
					log.Printf("Tor backend forced to shutdown: %v", err)
				}
			}
			if activeTorService != nil {
				if err := activeTorService.Close(); err != nil {
					log.Printf("Tor provider shutdown failed: %v", err)
				}
				srv.SetTorService(nil)
			}
			for _, dispatcher := range dispatchers {
				if dispatcher == nil {
					continue
				}
				if err := dispatcher.Close(); err != nil {
					log.Printf("Server listener close failed: %v", err)
				}
			}
			reason := "signal"
			if restart {
				reason = "update restart"
			}
			SendOperatorNotification(notificationManager, cfg, "shutdown", map[string]string{"version": runConfig.Version, "mode": mode.GetAppModeString(), "hostname": notificationHostname(os.Hostname), "reason": reason}, 5*time.Second)
			log.Println("Server stopped")
			if err := db.RecordAuditEvent("server", "server.stopped", "", "server", runConfig.Version, map[string]any{"reason": reason, "uptime_seconds": int64(time.Since(runtimeStartedAt).Seconds())}, true); err != nil {
				log.Printf("WARN could not record server stop audit event: %v", err)
			}
			return nil
		},
	})
	if runErr != nil {
		log.Printf("server shutdown: %v", runErr)
	}
	if restartForUpdate {
		return ErrRestartRequired
	}
	return runErr
}

func configureEarlyLogging(directory string) (*logging.Manager, error) {
	return logging.Configure(directory, logging.Config{Level: "info", SystemMode: paths.IsSystemMode(), Defaults: logging.FileConfig{Rotate: "weekly,50MB", Keep: "none"}, Files: map[string]logging.FileConfig{
		"server": {Filename: "server.log", Format: "text", Rotate: "weekly,50MB", Keep: "none", Enabled: true},
	}})
}

func logCreatedDirectories(directories []string, logf func(string, ...any)) {
	for _, directory := range directories {
		logf("INFO created directory: %s", directory)
	}
}

func configureLogging(directory string, cfg *config.ServerConfig, runConfig RunConfig, configDir string) (*logging.Manager, error) {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	serverLogs := cfg.Server.Logs
	defaultRotate := serverLogs.Defaults.Rotate
	defaultKeep := serverLogs.Defaults.Keep
	if defaultRotate == "" {
		defaultRotate = "weekly,50MB"
	}
	if defaultKeep == "" {
		defaultKeep = "none"
	}
	defaultFile := func(file config.LogFileConfig, defaultFormat string, enabled bool, auditCompressionOverride bool) logging.FileConfig {
		format := file.Format
		if format == "" {
			format = defaultFormat
		}
		rotate := file.Rotate
		if rotate == "" {
			rotate = defaultRotate
		}
		keep := file.Keep
		if keep == "" {
			keep = defaultKeep
		}
		compress := serverLogs.Compress
		if auditCompressionOverride {
			compress = config.EffectiveLogCompression(serverLogs, file)
		}
		return logging.FileConfig{
			Filename: file.Filename, Format: format, Rotate: rotate, Keep: keep,
			Enabled: enabled, Compress: compress, Custom: serverLogs.Defaults.Custom,
			Events: file.Events, IncludeUserAgent: file.IncludeUserAgent, Group: file.Group,
		}
	}
	level := configuredLogLevel(cfg, runConfig)
	files := map[string]logging.FileConfig{
		"access":   defaultFile(serverLogs.Access, "apache", true, false),
		"server":   defaultFile(serverLogs.Server, "text", true, false),
		"error":    defaultFile(serverLogs.Error, "text", true, false),
		"audit":    defaultFile(serverLogs.Audit, "json", serverLogs.Audit.Enabled, true),
		"security": defaultFile(serverLogs.Security, "fail2ban", true, false),
		"debug":    defaultFile(serverLogs.Debug, "text", serverLogs.Debug.Enabled, false),
	}
	for service, streams := range serverLogs.Protocol {
		for stream, file := range streams {
			kind := "protocol." + service + "." + stream
			files[kind] = defaultFile(file, "text", true, false)
		}
	}
	return logging.Configure(directory, logging.Config{Level: level, SystemMode: paths.IsSystemMode(), Defaults: logging.FileConfig{Rotate: defaultRotate, Keep: defaultKeep, Custom: serverLogs.Defaults.Custom}, Files: files, Remote: remoteLoggingConfig(cfg, configDir)})
}

func configuredLogLevel(cfg *config.ServerConfig, runConfig RunConfig) string {
	if cfg == nil {
		cfg = config.DefaultConfig()
	}
	level := strings.ToLower(cfg.Server.Logs.Level)
	if level == "" {
		modeName := runConfig.ModeOverride
		if modeName == "" {
			modeName = os.Getenv("MODE")
		}
		if modeName == "" {
			modeName = cfg.Server.Mode
		}
		modeName = strings.ToLower(strings.TrimSpace(modeName))
		debugEnabled := modeName == "debug"
		if debugValue, set := os.LookupEnv("DEBUG"); set && strings.TrimSpace(debugValue) != "" {
			debugEnabled = config.ParseBoolOrDefault("DEBUG", debugValue, debugEnabled)
		}
		if runConfig.DebugFlagProvided {
			debugEnabled = runConfig.DebugFlagValue
		}
		if modeName == "development" || modeName == "debug" || debugEnabled {
			level = "debug"
		} else {
			level = "info"
		}
	}
	return level
}
