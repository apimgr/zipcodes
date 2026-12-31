package svcmgr

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	appPaths "github.com/apimgr/zipcodes/src/paths"
)

const (
	appName   = "zipcodes"
	orgName   = "apimgr"
	plistName = "io.github.apimgr.zipcodes"
)

var (
	installRoot               = string(filepath.Separator)
	detectServiceManager      = DetectServiceManager
	serviceGOOS               = runtime.GOOS
	serviceEUID               = os.Geteuid
	servicePathExists         = pathExists
	serviceCommandAvailable   = commandAvailable
	serviceCommandRun         = func(name string, args ...string) error { return exec.Command(name, args...).Run() }
	sysVStopTimeout           = 10 * time.Second
	sysVStopPollInterval      = 100 * time.Millisecond
	serviceAccountCommand     = func(name string, args ...string) error { return exec.Command(name, args...).Run() }
	serviceAccountShell       = lookupServiceAccountShell
	serviceRunitScanDirectory = runitScanDirectory
	serviceS6ScanDirectory    = s6ScanDirectory
	serviceLegacyAccount      = func() (*user.User, error) { return user.Lookup("_" + appName) }
	serviceLegacyOwnerUID     = fileOwnerUID
	serviceLegacyChown        = os.Chown
)

var reservedServiceIDs = map[int]struct{}{
	65534: {},
	999:   {}, 998: {}, 997: {}, 996: {}, 995: {}, 994: {}, 993: {}, 992: {}, 991: {}, 990: {},
	989: {}, 988: {}, 987: {}, 986: {}, 985: {}, 984: {}, 983: {}, 982: {}, 981: {}, 980: {},
	101: {}, 102: {}, 103: {}, 104: {}, 105: {}, 106: {}, 107: {}, 108: {}, 109: {}, 110: {},
	170: {}, 171: {}, 172: {}, 173: {}, 174: {}, 175: {}, 176: {}, 177: {}, 178: {}, 179: {},
}

func runCommandBestEffort(name string, args ...string) {
	if err := exec.Command(name, args...).Run(); err != nil {
		log.Printf("best-effort command %s %v failed: %v", name, args, err)
	}
}

func rootedPath(path string) string {
	clean := filepath.Clean(path)
	if filepath.IsAbs(clean) {
		clean = strings.TrimLeft(clean, string(filepath.Separator))
	}
	return filepath.Join(installRoot, clean)
}

// ServiceType represents the type of service manager
type ServiceType int

const (
	ServiceUnknown ServiceType = iota
	ServiceSystemd
	ServiceRunit
	ServiceLaunchd
	ServiceWindows
	ServiceBSDRC
	ServiceOpenRC
	ServiceS6
	ServiceSysV
)

// DetectServiceManager detects the system's service manager
func DetectServiceManager() ServiceType {
	switch serviceGOOS {
	case "linux":
		if servicePathExists("/run/systemd/system") {
			return ServiceSystemd
		}
		if servicePathExists("/sbin/openrc-run") && servicePathExists("/run/openrc") {
			return ServiceOpenRC
		}
		if servicePathExists("/etc/runit") || serviceCommandAvailable("sv") {
			return ServiceRunit
		}
		if serviceCommandAvailable("s6-svc") && serviceS6ScanDirectory() != "" {
			return ServiceS6
		}
		if servicePathExists("/etc/init.d/") && (serviceCommandAvailable("update-rc.d") || serviceCommandAvailable("chkconfig")) {
			return ServiceSysV
		}
		return ServiceUnknown

	case "darwin":
		return ServiceLaunchd

	case "windows":
		return ServiceWindows

	case "freebsd", "openbsd", "netbsd":
		return ServiceBSDRC

	default:
		return ServiceUnknown
	}
}

func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func commandAvailable(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func runitScanDirectory() string {
	directory := runitScanDirectoryAt("/proc", func(path string) bool {
		return servicePathExists(rootedPath(path))
	})
	if directory == "" {
		return ""
	}
	return rootedPath(directory)
}

func runitScanDirectoryAt(procRoot string, exists func(string) bool) string {
	fallback := func() string {
		for _, directory := range []string{"/var/service", "/etc/service", "/service"} {
			if exists(directory) {
				return directory
			}
		}
		return ""
	}

	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return fallback()
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		processDir := filepath.Join(procRoot, entry.Name())
		data, err := os.ReadFile(filepath.Join(processDir, "cmdline"))
		if err != nil {
			continue
		}
		arguments := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
		if len(arguments) == 0 || filepath.Base(arguments[0]) != "runsvdir" {
			continue
		}
		for _, argument := range arguments[1:] {
			if argument == "" || strings.HasPrefix(argument, "-") {
				continue
			}
			if filepath.IsAbs(argument) {
				return filepath.Clean(argument)
			}
			workingDirectory, err := os.Readlink(filepath.Join(processDir, "cwd"))
			if err != nil {
				return fallback()
			}
			return filepath.Clean(filepath.Join(workingDirectory, argument))
		}
		return fallback()
	}
	return fallback()
}

// s6ScanDirectory returns the scan directory supplied to the running
// s6-svscan process. The documented /run/service fallback is used when the
// process command line is unavailable or does not include a directory.
func s6ScanDirectory() string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		if pathExists("/run/service") {
			return "/run/service"
		}
		return ""
	}
	processCommandUnavailable := false
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil {
			processCommandUnavailable = true
			continue
		}
		args := strings.Split(strings.TrimRight(string(data), "\x00"), "\x00")
		if len(args) == 0 || filepath.Base(args[0]) != "s6-svscan" {
			continue
		}
		if len(args) > 1 && args[1] != "" {
			return args[1]
		}
		if pathExists("/run/service") {
			return "/run/service"
		}
	}
	if processCommandUnavailable && pathExists("/run/service") {
		return "/run/service"
	}
	return ""
}

// Install installs the service for the detected service manager
func Install(languages ...string) error {
	return InstallWithSystemdPaths(SystemdInstallPaths{}, languages...)
}

// SystemdInstallPaths captures the effective service paths resolved by the
// application before installing a system service.
type SystemdInstallPaths struct {
	ConfigDir      string
	DataDir        string
	DatabaseDir    string
	BackupDir      string
	DatabaseDirEnv string
}

// InstallWithSystemdPaths installs the detected manager using resolved paths
// for systemd's writable-path sandbox.
func InstallWithSystemdPaths(paths SystemdInstallPaths, languages ...string) error {
	language := serviceLanguage(languages)
	serviceType := detectServiceManager()
	if serviceEUID() != 0 && (serviceType == ServiceSystemd || serviceType == ServiceLaunchd) {
		return installUserService(serviceType)
	}
	if serviceType == ServiceUnknown {
		return fmt.Errorf("unsupported service manager on %s", serviceGOOS)
	}
	if (serviceGOOS == "linux" || serviceGOOS == "darwin" || serviceGOOS == "freebsd") && serviceEUID() == 0 && installRoot == string(filepath.Separator) {
		if err := PrepareServiceAccount(); err != nil {
			return fmt.Errorf("prepare service account: %w", err)
		}
	}

	switch serviceType {
	case ServiceSystemd:
		return installSystemd(paths, language)
	case ServiceOpenRC:
		return installOpenRC(paths.DataDir)
	case ServiceSysV:
		return installSysV()
	case ServiceRunit:
		return installRunit(language)
	case ServiceS6:
		return installS6()
	case ServiceLaunchd:
		return installLaunchd(language)
	case ServiceWindows:
		return installWindows(language)
	case ServiceBSDRC:
		return installBSDRC(language)
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

func serviceLanguage(languages []string) string {
	preferred := ""
	if len(languages) > 0 {
		preferred = languages[0]
	}
	return i18n.ResolveCLI(preferred, "")
}

// SuggestedStartCommand returns a printable service start command without
// invoking the service manager.
func SuggestedStartCommand() (string, bool) {
	manager := detectServiceManager()
	if manager == ServiceUnknown {
		return "", false
	}
	if userServiceManager() {
		if manager == ServiceSystemd {
			return "systemctl --user start " + appName, true
		}
		path, err := userServicePath(manager)
		if err != nil {
			return "", false
		}
		target := "gui/" + strconv.Itoa(os.Getuid())
		return "launchctl enable " + target + "/" + plistName + " && launchctl bootstrap " + target + " " + quoteCommandArgument(path), true
	}
	prefix := ""
	if serviceEUID() != 0 {
		prefix = "sudo "
	}
	switch manager {
	case ServiceSystemd:
		return prefix + "systemctl start " + appName, true
	case ServiceOpenRC:
		return prefix + "rc-service " + appName + " start", true
	case ServiceSysV, ServiceBSDRC:
		return prefix + "service " + appName + " start", true
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return "", false
		}
		return prefix + "sv start " + quoteCommandArgument(path), true
	case ServiceS6:
		directory := serviceS6ScanDirectory()
		if directory == "" {
			return "", false
		}
		return prefix + "s6-svc -u " + quoteCommandArgument(filepath.Join(directory, appName)), true
	case ServiceLaunchd:
		path := rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist"))
		return prefix + "launchctl load -w " + quoteCommandArgument(path), true
	case ServiceWindows:
		return "sc.exe start " + appName, true
	default:
		return "", false
	}
}

func serviceMessage(language, key string, values map[string]any) string {
	return i18n.T(language, "cli."+key, values)
}

func quoteCommandArgument(value string) string {
	if value == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func printServiceMessage(language, key string, values map[string]any) {
	fmt.Println(serviceMessage(language, key, values))
}

func userServicePath(manager ServiceType) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home directory: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("resolve user home directory: home is empty")
	}
	return userServicePathForHome(manager, home)
}

func userServicePathForHome(manager ServiceType, home string) (string, error) {
	switch manager {
	case ServiceSystemd:
		return filepath.Join(home, ".config", "systemd", "user", appName+".service"), nil
	case ServiceLaunchd:
		return filepath.Join(home, "Library", "LaunchAgents", plistName+".plist"), nil
	default:
		return "", fmt.Errorf("user service is unsupported for manager %d", manager)
	}
}

func userBinaryPath(manager ServiceType, home string) (string, error) {
	switch manager {
	case ServiceSystemd:
		return filepath.Join(home, ".local", "bin", appName), nil
	case ServiceLaunchd:
		return filepath.Join(home, "bin", appName), nil
	default:
		return "", fmt.Errorf("user binary is unsupported for manager %d", manager)
	}
}

func launchdUserTarget() string {
	return "gui/" + strconv.Itoa(os.Getuid()) + "/" + plistName
}

func installUserService(manager ServiceType) error {
	servicePath, err := userServicePath(manager)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(servicePath), 0o700); err != nil {
		return fmt.Errorf("create user service directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("resolve user home directory: %w", err)
	}
	binaryPath, err := userBinaryPath(manager, home)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve running binary: %w", err)
	}
	if exe != binaryPath {
		if err := copyBinary(exe, binaryPath); err != nil {
			return fmt.Errorf("install user binary: %w", err)
		}
	}
	var content string
	label := plistName
	if manager == ServiceSystemd {
		content = fmt.Sprintf("[Unit]\nDescription=%s user service\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=%s\nRestart=on-failure\nRestartSec=5\n\n[Install]\nWantedBy=default.target\n", appName, binaryPath)
	} else {
		content = fmt.Sprintf("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>%s</string><key>ProgramArguments</key><array><string>%s</string></array><key>RunAtLoad</key><true/><key>KeepAlive</key><true/></dict></plist>\n", label, binaryPath)
	}
	if err := writeServiceFile(servicePath, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write user service file: %w", err)
	}
	if manager == ServiceSystemd {
		for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", "enable", appName}, {"--user", "start", appName}} {
			if err := exec.Command("systemctl", args...).Run(); err != nil {
				return fmt.Errorf("systemd user service command %v: %w", args, err)
			}
		}
	} else {
		target := "gui/" + strconv.Itoa(os.Getuid())
		if err := exec.Command("launchctl", "enable", target+"/"+label).Run(); err != nil {
			return fmt.Errorf("enable user LaunchAgent: %w", err)
		}
		if err := exec.Command("launchctl", "bootstrap", target, servicePath).Run(); err != nil {
			return fmt.Errorf("load user LaunchAgent: %w", err)
		}
	}
	return nil
}

func userServiceManager() bool {
	if serviceEUID() == 0 {
		return false
	}
	manager := detectServiceManager()
	return manager == ServiceSystemd || manager == ServiceLaunchd
}

// UserServiceActive reports whether the current user's supported service is active.
func UserServiceActive() bool {
	if !userServiceManager() {
		return false
	}
	switch detectServiceManager() {
	case ServiceSystemd:
		return serviceCommandRun("systemctl", "--user", "is-active", "--quiet", appName) == nil
	case ServiceLaunchd:
		return serviceCommandRun("launchctl", "list", plistName) == nil
	default:
		return false
	}
}

// PrepareServiceAccount creates or verifies the platform service account and
// prepares its standard configuration, data, cache, log, and runtime paths.
// It is intended for the root startup phase before privileged listener binding.
func PrepareServiceAccount() error {
	if installRoot != string(filepath.Separator) {
		return fmt.Errorf("service account preparation cannot use an alternate install root")
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("service account preparation requires root privileges")
	}
	switch serviceGOOS {
	case "linux":
		return prepareLinuxServiceAccount()
	case "darwin":
		return prepareUnixServiceAccount("darwin")
	case "freebsd":
		return prepareUnixServiceAccount("freebsd")
	default:
		return fmt.Errorf("service account preparation is unsupported on %s", serviceGOOS)
	}
}

func prepareUnixServiceAccount(platform string) error {
	account, accountErr := user.Lookup(appName)
	group, groupErr := user.LookupGroup(appName)
	if accountErr == nil {
		uid, uidErr := strconv.Atoi(account.Uid)
		gid, gidErr := strconv.Atoi(account.Gid)
		if uidErr != nil || gidErr != nil {
			return fmt.Errorf("existing service account %q has invalid UID/GID", appName)
		}
		shell, err := serviceAccountShell(platform, appName)
		if err != nil {
			return fmt.Errorf("inspect existing service account %q: %w", appName, err)
		}
		if err := validateExistingServiceAccount(uid, gid, shell); err != nil {
			return fmt.Errorf("existing account %q conflicts with the service identity: %w", appName, err)
		}
		if groupErr == nil {
			groupID, err := strconv.Atoi(group.Gid)
			if err != nil || groupID != gid {
				return fmt.Errorf("existing service group %q does not match the primary GID of account %q", appName, appName)
			}
		} else {
			return fmt.Errorf("existing service account %q has no matching primary group %q", appName, appName)
		}
		if err := prepareServiceDirectories(platform, uid, gid); err != nil {
			return err
		}
		if platform != "darwin" {
			return nil
		}
		return migrateLegacyMacOSServiceAccount(uid, gid)
	}

	var id int
	if groupErr == nil {
		groupID, parseErr := strconv.Atoi(group.Gid)
		minID, maxID := serviceIDRange(platform)
		if parseErr != nil || groupID < minID || groupID > maxID {
			return fmt.Errorf("existing service group %q has an ID outside the safe range %d-%d", appName, minID, maxID)
		}
		if _, reserved := reservedServiceIDs[groupID]; reserved {
			return fmt.Errorf("existing service group %q uses reserved ID %d", appName, groupID)
		}
		if _, lookupErr := user.LookupId(strconv.Itoa(groupID)); lookupErr == nil {
			return fmt.Errorf("existing service group ID %d is already assigned to another user", groupID)
		}
		id = groupID
	} else {
		var err error
		id, err = availablePlatformServiceID(platform)
		if err != nil {
			return fmt.Errorf("determine service UID/GID: %w", err)
		}
		if err := createPlatformServiceGroup(platform, appName, id); err != nil {
			return fmt.Errorf("create service group: %w", err)
		}
	}
	home := serviceAccountHomeDirectory(platform)
	if err := createPlatformServiceUser(platform, appName, id, home); err != nil {
		return fmt.Errorf("create service user: %w", err)
	}
	account, err := user.Lookup(appName)
	if err != nil {
		return fmt.Errorf("look up created service user: %w", err)
	}
	createdUID, uidErr := strconv.Atoi(account.Uid)
	createdGID, gidErr := strconv.Atoi(account.Gid)
	if uidErr != nil || gidErr != nil || createdUID != id || createdGID != id {
		return fmt.Errorf("created service user %q does not use the selected matching UID/GID", appName)
	}
	if err := markServiceAccountCreated(account); err != nil {
		return err
	}
	if err := prepareServiceDirectories(platform, id, id); err != nil {
		return err
	}
	if platform != "darwin" {
		return nil
	}
	return migrateLegacyMacOSServiceAccount(id, id)
}

func migrateLegacyMacOSServiceAccount(uid, gid int) error {
	legacyAccount, err := serviceLegacyAccount()
	if err != nil {
		var unknownUser user.UnknownUserError
		if errors.As(err, &unknownUser) {
			return nil
		}
		return fmt.Errorf("inspect legacy macOS service account: %w", err)
	}
	legacyUID, err := strconv.Atoi(legacyAccount.Uid)
	if err != nil {
		return fmt.Errorf("parse legacy macOS service UID: %w", err)
	}
	paths := []string{
		"/Library/Application Support/" + orgName + "/" + appName,
		"/Library/Caches/" + orgName + "/" + appName,
		"/Library/Logs/" + orgName + "/" + appName,
	}
	for _, path := range paths {
		root := rootedPath(path)
		if _, err := os.Lstat(root); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("inspect legacy-owned directory %s: %w", path, err)
		}
		err := filepath.WalkDir(root, func(current string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return nil
			}
			ownerUID, ok := serviceLegacyOwnerUID(info)
			if !ok || ownerUID != legacyUID {
				return nil
			}
			if err := serviceLegacyChown(current, uid, gid); err != nil {
				return fmt.Errorf("reassign legacy-owned path %s: %w", current, err)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("reassign legacy macOS service data: %w", err)
		}
	}
	log.Printf("WARNING legacy macOS service account %q remains; its application directories were reassigned to %q; remove the legacy account manually when it is no longer needed", legacyAccount.Username, appName)
	return nil
}

func fileOwnerUID(info os.FileInfo) (int, bool) {
	value := reflect.ValueOf(info.Sys())
	if !value.IsValid() {
		return 0, false
	}
	if value.Kind() == reflect.Pointer {
		value = value.Elem()
	}
	if !value.IsValid() {
		return 0, false
	}
	field := value.FieldByName("Uid")
	if !field.IsValid() || !field.CanUint() {
		return 0, false
	}
	return int(field.Uint()), true
}

func serviceAccountHomeDirectory(platform string) string {
	switch platform {
	case "darwin":
		return "/Library/Application Support/" + orgName + "/" + appName + "/data"
	case "freebsd":
		return "/var/db/" + orgName + "/" + appName
	default:
		return "/var/lib/" + orgName + "/" + appName
	}
}

func serviceIDRange(platform string) (int, int) {
	if platform == "darwin" {
		return 200, 399
	}
	return 200, 899
}

func availablePlatformServiceID(platform string) (int, error) {
	minID, maxID := serviceIDRange(platform)
	for id := maxID; id >= minID; id-- {
		if _, reserved := reservedServiceIDs[id]; reserved {
			continue
		}
		if _, err := user.LookupId(strconv.Itoa(id)); err == nil {
			continue
		}
		if _, err := user.LookupGroupId(strconv.Itoa(id)); err == nil {
			continue
		}
		return id, nil
	}
	return 0, fmt.Errorf("no available service UID/GID in safe range %d-%d", minID, maxID)
}

func validateExistingServiceAccount(uid, gid int, shell string) error {
	if uid < 1 || uid > 999 || gid < 1 || gid > 999 {
		return fmt.Errorf("UID and primary GID must both be in the system range 1-999 and never 0")
	}
	shellName := filepath.Base(strings.TrimSpace(shell))
	if shellName != "nologin" && shellName != "false" {
		return fmt.Errorf("login shell %q is not permitted", shell)
	}
	return nil
}

func lookupServiceAccountShell(platform, name string) (string, error) {
	if platform == "darwin" {
		output, err := exec.Command("dscl", ".", "-read", "/Users/"+name, "UserShell").Output()
		if err != nil {
			return "", err
		}
		for _, line := range strings.Split(string(output), "\n") {
			if value, found := strings.CutPrefix(strings.TrimSpace(line), "UserShell:"); found {
				return strings.TrimSpace(value), nil
			}
		}
		return "", fmt.Errorf("directory service returned no UserShell")
	}
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) >= 7 && fields[0] == name {
			return fields[6], nil
		}
	}
	return "", fmt.Errorf("account is not present in /etc/passwd")
}

func createPlatformServiceGroup(platform, name string, id int) error {
	if platform == "linux" {
		if _, err := exec.LookPath("groupadd"); err == nil {
			return serviceAccountCommand("groupadd", "--system", "--gid", strconv.Itoa(id), name)
		}
		if _, err := exec.LookPath("addgroup"); err == nil {
			return serviceAccountCommand("addgroup", "-S", "-g", strconv.Itoa(id), name)
		}
		return fmt.Errorf("no supported group creation command is available")
	}
	if platform == "darwin" {
		for _, args := range [][]string{{".", "-create", "/Groups/" + name}, {".", "-create", "/Groups/" + name, "PrimaryGroupID", strconv.Itoa(id)}, {".", "-create", "/Groups/" + name, "Password", "*"}} {
			if err := serviceAccountCommand("dscl", args...); err != nil {
				return err
			}
		}
		return nil
	}
	return serviceAccountCommand("pw", "groupadd", "-n", name, "-g", strconv.Itoa(id))
}

func createPlatformServiceUser(platform, name string, id int, home string) error {
	if platform == "linux" {
		if _, err := exec.LookPath("useradd"); err == nil {
			return serviceAccountCommand("useradd", "--system", "--uid", strconv.Itoa(id), "--gid", strconv.Itoa(id), "--home-dir", home, "--no-create-home", "--shell", "/sbin/nologin", "--comment", name+" service account", name)
		}
		if _, err := exec.LookPath("adduser"); err == nil {
			return serviceAccountCommand("adduser", "-S", "-D", "-H", "-u", strconv.Itoa(id), "-G", name, "-h", home, "-s", "/sbin/nologin", "-g", name+" service account", name)
		}
		return fmt.Errorf("no supported user creation command is available")
	}
	if platform == "freebsd" {
		return serviceAccountCommand("pw", "useradd", "-n", name, "-u", strconv.Itoa(id), "-g", strconv.Itoa(id), "-d", home, "-s", "/usr/sbin/nologin", "-c", name+" service account")
	}
	commands := [][]string{{".", "-create", "/Users/" + name}, {".", "-create", "/Users/" + name, "UniqueID", strconv.Itoa(id)}, {".", "-create", "/Users/" + name, "PrimaryGroupID", strconv.Itoa(id)}, {".", "-create", "/Users/" + name, "UserShell", "/usr/bin/false"}, {".", "-create", "/Users/" + name, "RealName", name + " service account"}, {".", "-create", "/Users/" + name, "NFSHomeDirectory", home}, {".", "-create", "/Users/" + name, "Password", "*"}, {".", "-create", "/Users/" + name, "IsHidden", "1"}}
	for _, args := range commands {
		if err := serviceAccountCommand("dscl", args...); err != nil {
			return err
		}
	}
	return nil
}

func prepareServiceDirectories(platform string, uid, gid int) error {
	directories := []string{"/etc/" + orgName + "/" + appName, "/var/lib/" + orgName + "/" + appName, "/var/cache/" + orgName + "/" + appName, "/var/log/" + orgName + "/" + appName, "/var/run/" + orgName + "/" + appName}
	switch platform {
	case "darwin":
		directories = []string{"/Library/Application Support/" + orgName + "/" + appName, "/Library/Application Support/" + orgName + "/" + appName + "/data", "/Library/Caches/" + orgName + "/" + appName, "/Library/Logs/" + orgName + "/" + appName, "/var/run/" + orgName + "/" + appName}
	case "freebsd":
		directories = []string{"/usr/local/etc/" + orgName + "/" + appName, "/var/db/" + orgName + "/" + appName, "/var/cache/" + orgName + "/" + appName, "/var/log/" + orgName + "/" + appName, "/var/run/" + orgName + "/" + appName}
	}
	for _, directory := range directories {
		path := rootedPath(directory)
		if err := os.MkdirAll(path, 0o755); err != nil {
			return fmt.Errorf("create service directory %s: %w", directory, err)
		}
		mode := os.FileMode(0o755)
		if strings.Contains(directory, "/etc/") || strings.Contains(directory, "Application Support") {
			mode = 0o700
		}
		if err := os.Chmod(path, mode); err != nil {
			return fmt.Errorf("secure service directory %s: %w", directory, err)
		}
		if err := os.Chown(path, uid, gid); err != nil {
			return fmt.Errorf("own service directory %s: %w", directory, err)
		}
	}
	return nil
}

func prepareLinuxServiceAccount() error {
	return prepareUnixServiceAccount("linux")
}

// Uninstall removes the service
func Uninstall(languages ...string) error {
	return UninstallWithPaths(DefaultUninstallPaths(), languages...)
}

func uninstallServiceManager(languages ...string) error {
	language := serviceLanguage(languages)
	serviceType := detectServiceManager()
	if userServiceManager() {
		path, err := userServicePath(serviceType)
		if err != nil {
			return err
		}
		if serviceType == ServiceSystemd {
			if err := stopSystemdService("--user"); err != nil {
				return err
			}
			if err := serviceCommandRun("systemctl", "--user", "disable", appName); err != nil {
				return fmt.Errorf("disable user systemd service: %w", err)
			}
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove user service file: %w", err)
			}
			if err := serviceCommandRun("systemctl", "--user", "daemon-reload"); err != nil {
				return fmt.Errorf("reload user systemd configuration: %w", err)
			}
			return nil
		}
		if err := serviceCommandRun("launchctl", "bootout", launchdUserTarget()); err != nil {
			return fmt.Errorf("stop user LaunchAgent: %w", err)
		}
		if err := serviceCommandRun("launchctl", "disable", launchdUserTarget()); err != nil {
			return fmt.Errorf("disable user LaunchAgent: %w", err)
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove user LaunchAgent: %w", err)
		}
		return nil
	}

	switch serviceType {
	case ServiceSystemd:
		return uninstallSystemd(language)
	case ServiceOpenRC:
		return uninstallOpenRC()
	case ServiceSysV:
		return uninstallSysV()
	case ServiceRunit:
		return uninstallRunit(language)
	case ServiceS6:
		return uninstallS6()
	case ServiceLaunchd:
		return uninstallLaunchd(language)
	case ServiceWindows:
		return uninstallWindows(language)
	case ServiceBSDRC:
		return uninstallBSDRC(language)
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

// GetBinaryPath returns the path where the binary should be installed
func GetBinaryPath() string {
	switch serviceGOOS {
	case "windows":
		return rootedPath(fmt.Sprintf(`C:\Program Files\%s\%s\%s.exe`, orgName, appName, appName))
	default:
		return rootedPath(fmt.Sprintf("/usr/local/bin/%s", appName))
	}
}

// installSystemd creates systemd service file
func installSystemd(paths SystemdInstallPaths, languages ...string) error {
	language := serviceLanguage(languages)
	serviceContent, err := systemdServiceContent(paths)
	if err != nil {
		return err
	}

	servicePath := rootedPath(fmt.Sprintf("/etc/systemd/system/%s.service", appName))

	// Create directories
	dirs := []string{
		rootedPath(fmt.Sprintf("/var/lib/%s/%s", orgName, appName)),
		rootedPath(fmt.Sprintf("/var/log/%s/%s", orgName, appName)),
		rootedPath(fmt.Sprintf("/etc/%s/%s", orgName, appName)),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	// Write service file
	if err := writeServiceFile(servicePath, []byte(serviceContent), 0o644); err != nil {
		return fmt.Errorf("failed to write service file: %w", err)
	}

	// Copy binary if not already in place
	if exePath, err := os.Executable(); err == nil && exePath != GetBinaryPath() {
		if err := copyBinary(exePath, GetBinaryPath()); err != nil {
			return fmt.Errorf("failed to copy binary: %w", err)
		}
	}

	if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
		return fmt.Errorf("failed to reload systemd: %w", err)
	}

	// Enable service
	if err := exec.Command("systemctl", "enable", appName).Run(); err != nil {
		return fmt.Errorf("failed to enable service: %w", err)
	}
	if err := exec.Command("systemctl", "start", appName).Run(); err != nil {
		return fmt.Errorf("failed to start service: %w", err)
	}

	printServiceMessage(language, "service_systemd_install_success", map[string]any{"service_path": servicePath, "binary_path": GetBinaryPath(), "name": appName})

	return nil
}

func systemdServiceContent(paths SystemdInstallPaths) (string, error) {
	binaryPath := GetBinaryPath()
	serviceContent := fmt.Sprintf(`[Unit]
Description=%s service
Documentation=https://%s.github.io/%s
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s
# No User/Group: the binary starts as root, binds privileged ports, then drops privileges.
Environment=CONFIG_DIR=/etc/%s/%s
Environment=DATA_DIR=/var/lib/%s/%s
Environment=LOG_DIR=/var/log/%s/%s
Environment=HOME=/var/lib/%s/%s
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
RestartSec=5
StandardOutput=journal
StandardError=journal
LimitNOFILE=65535

# Security hardening
ProtectSystem=true
ProtectHome=yes
PrivateTmp=true
ExecStartPre=+/usr/bin/install -d -o %s -g %s -m 0700 /etc/%s/%s
ExecStartPre=+/usr/bin/install -d -o %s -g %s -m 0755 /var/lib/%s/%s /var/cache/%s/%s /var/log/%s/%s /var/run/%s/%s
ReadWritePaths=-/etc/%s/%s
ReadWritePaths=-/var/lib/%s/%s
ReadWritePaths=-/var/cache/%s/%s
ReadWritePaths=-/var/log/%s/%s
ReadWritePaths=-/var/run/%s/%s
ReadWritePaths=-/mnt/Backups/%s/%s
ReadWritePaths=-/usr/local/bin

[Install]
WantedBy=multi-user.target
	`, appName, orgName, appName, binaryPath, orgName, appName, orgName, appName, orgName, appName, orgName, appName,
		appName, appName, orgName, appName,
		appName, appName, orgName, appName, orgName, appName, orgName, appName, orgName, appName,
		orgName, appName, orgName, appName, orgName, appName, orgName, appName, orgName, appName, orgName, appName)
	serviceContent, err := applySystemdInstallPaths(serviceContent, paths)
	if err != nil {
		return "", fmt.Errorf("resolve systemd writable paths: %w", err)
	}
	return serviceContent, nil
}

// RefreshInstalledService refreshes a generated service definition when it is
// already installed. It never installs, enables, starts, or restarts a service.
func RefreshInstalledService(paths SystemdInstallPaths) error {
	if serviceEUID() != 0 {
		return nil
	}
	switch detectServiceManager() {
	case ServiceSystemd:
		return refreshInstalledSystemd(paths)
	case ServiceOpenRC:
		return refreshInstalledScript(rootedPath(fmt.Sprintf("/etc/init.d/%s", appName)), openRCServiceContent(paths.DataDir), 0o755, "OpenRC")
	case ServiceSysV:
		return refreshInstalledScript(rootedPath(fmt.Sprintf("/etc/init.d/%s", appName)), sysVServiceContent(), 0o755, "SysV")
	case ServiceRunit:
		return refreshInstalledRunit()
	case ServiceS6:
		return refreshInstalledS6()
	case ServiceLaunchd:
		return refreshInstalledScript(rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist")), launchdServiceContent(), 0o644, "launchd")
	case ServiceBSDRC:
		return refreshInstalledScript(rootedPath(fmt.Sprintf("/usr/local/etc/rc.d/%s", appName)), bsdRCServiceContent(), 0o755, "BSD rc.d")
	default:
		return nil
	}
}

func refreshInstalledSystemd(paths SystemdInstallPaths) error {
	servicePath := rootedPath(fmt.Sprintf("/etc/systemd/system/%s.service", appName))
	serviceInfo, err := os.Lstat(servicePath)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect installed systemd service: %w", err)
	}
	if serviceInfo.Mode()&os.ModeSymlink != 0 || !serviceInfo.Mode().IsRegular() {
		return nil
	}
	content, err := systemdServiceContent(paths)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(servicePath)
	if err != nil {
		return fmt.Errorf("read installed systemd service: %w", err)
	}
	if string(current) == content {
		if serviceInfo.Mode().Perm() != 0o644 {
			if err := os.Chmod(servicePath, 0o644); err != nil {
				return fmt.Errorf("set installed systemd service mode: %w", err)
			}
		}
		return nil
	}
	if err := os.WriteFile(servicePath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("refresh installed systemd service: %w", err)
	}
	if err := os.Chmod(servicePath, 0o644); err != nil {
		return fmt.Errorf("set installed systemd service mode: %w", err)
	}
	if err := serviceCommandRun("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("reload systemd configuration: %w", err)
	}
	return nil
}

func applySystemdInstallPaths(content string, paths SystemdInstallPaths) (string, error) {
	for _, value := range []struct {
		key  string
		path string
	}{
		{key: "CONFIG_DIR", path: paths.ConfigDir},
		{key: "DATA_DIR", path: paths.DataDir},
		{key: "HOME", path: paths.DataDir},
	} {
		if value.path == "" {
			continue
		}
		line, err := systemdEnvironmentLine(value.key, value.path)
		if err != nil {
			return "", err
		}
		prefix := "Environment=" + value.key + "="
		start := strings.Index(content, prefix)
		if start < 0 {
			return "", fmt.Errorf("systemd unit lacks %s", value.key)
		}
		end := strings.IndexByte(content[start:], '\n')
		if end < 0 {
			return "", fmt.Errorf("systemd unit has unterminated %s line", value.key)
		}
		end += start
		content = content[:start] + line + content[end:]
	}

	var extraLines strings.Builder
	for _, value := range []struct {
		key  string
		path string
	}{
		{key: "DATABASE_DIR", path: paths.DatabaseDirEnv},
		{key: "BACKUP_DIR", path: paths.BackupDir},
	} {
		if value.path == "" {
			continue
		}
		line, err := systemdEnvironmentLine(value.key, value.path)
		if err != nil {
			return "", err
		}
		extraLines.WriteString(line)
		extraLines.WriteByte('\n')
	}
	if extraLines.Len() > 0 {
		marker := "ExecReload=/bin/kill -HUP $MAINPID\n"
		if !strings.Contains(content, marker) {
			return "", errors.New("systemd unit lacks environment insertion point")
		}
		content = strings.Replace(content, marker, marker+extraLines.String(), 1)
	}

	pathsToAllow, err := systemdWritablePathExtras(paths)
	if err != nil {
		return "", err
	}
	if len(pathsToAllow) == 0 {
		return content, nil
	}
	var pathLines strings.Builder
	for _, path := range pathsToAllow {
		argument, err := systemdQuoteWord(path)
		if err != nil {
			return "", err
		}
		readWritePath, err := systemdQuoteWord("-" + path)
		if err != nil {
			return "", err
		}
		pathLines.WriteString("ExecStartPre=+/usr/bin/install -d -m 0755 ")
		pathLines.WriteString(argument)
		pathLines.WriteByte('\n')
		pathLines.WriteString("ReadWritePaths=")
		pathLines.WriteString(readWritePath)
		pathLines.WriteByte('\n')
	}
	marker := "ReadWritePaths=-/usr/local/bin\n"
	if !strings.Contains(content, marker) {
		return "", errors.New("systemd unit lacks writable-path insertion point")
	}
	return strings.Replace(content, marker, pathLines.String()+marker, 1), nil
}

func systemdEnvironmentLine(name, value string) (string, error) {
	word, err := systemdQuoteWord(name + "=" + value)
	if err != nil {
		return "", err
	}
	return "Environment=" + word, nil
}

func systemdQuoteWord(value string) (string, error) {
	var quoted strings.Builder
	quoted.WriteByte('"')
	for _, character := range value {
		switch character {
		case '\n', '\r', '\x00':
			return "", errors.New("systemd value contains a line break or NUL")
		case '\\', '"':
			quoted.WriteByte('\\')
			quoted.WriteRune(character)
		case '%':
			quoted.WriteString("%%")
		default:
			quoted.WriteRune(character)
		}
	}
	quoted.WriteByte('"')
	return quoted.String(), nil
}

func systemdWritablePathExtras(paths SystemdInstallPaths) ([]string, error) {
	allowedRoots := []string{
		"/etc/apimgr/zipcodes", "/var/lib/apimgr/zipcodes", "/var/cache/apimgr/zipcodes",
		"/var/log/apimgr/zipcodes", "/var/run/apimgr/zipcodes", "/mnt/Backups/apimgr/zipcodes", "/usr/local/bin",
	}
	protectedHomes := []string{"/home", "/root", "/run/user"}
	seen := make(map[string]struct{})
	var extras []string
	for _, path := range []string{paths.ConfigDir, paths.DataDir, paths.DatabaseDir, paths.BackupDir} {
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("path %q is not absolute", path)
		}
		path = filepath.Clean(path)
		if path == string(filepath.Separator) {
			return nil, errors.New("refusing to make the filesystem root writable")
		}
		if filepath.Dir(path) == string(filepath.Separator) {
			return nil, fmt.Errorf("path %q is too broad for a systemd writable exception", path)
		}
		for _, protected := range protectedHomes {
			if systemdPathWithin(path, protected) {
				return nil, fmt.Errorf("path %q is hidden by ProtectHome=yes", path)
			}
		}
		alreadyAllowed := false
		for _, root := range allowedRoots {
			if systemdPathWithin(path, root) {
				alreadyAllowed = true
				break
			}
			if systemdPathWithin(root, path) {
				return nil, fmt.Errorf("path %q is too broad because it contains an existing writable root", path)
			}
		}
		if alreadyAllowed {
			continue
		}
		covered := false
		for existing := range seen {
			if systemdPathWithin(path, existing) {
				covered = true
				break
			}
		}
		if covered {
			continue
		}
		for existing := range seen {
			if systemdPathWithin(existing, path) {
				delete(seen, existing)
				for index, extra := range extras {
					if extra == existing {
						extras = append(extras[:index], extras[index+1:]...)
						break
					}
				}
			}
		}
		seen[path] = struct{}{}
		extras = append(extras, path)
	}
	return extras, nil
}

func systemdPathWithin(path, parent string) bool {
	relative, err := filepath.Rel(parent, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func installOpenRC(dataDir string) error {
	servicePath := rootedPath(fmt.Sprintf("/etc/init.d/%s", appName))
	content := openRCServiceContent(dataDir)
	if err := writeServiceFile(servicePath, []byte(content), 0o755); err != nil {
		return fmt.Errorf("write OpenRC service: %w", err)
	}
	if err := copyInstalledBinary(GetBinaryPath()); err != nil {
		return err
	}
	if err := exec.Command("rc-update", "add", appName, "default").Run(); err != nil {
		return fmt.Errorf("enable OpenRC service: %w", err)
	}
	if err := exec.Command("rc-service", appName, "start").Run(); err != nil {
		return fmt.Errorf("start OpenRC service: %w", err)
	}
	return nil
}

func openRCServiceContent(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = appPaths.GetDataDir(appName)
	}
	binaryPath := GetBinaryPath()
	return fmt.Sprintf(`#!/sbin/openrc-run
name="%s"
description="%s"
command="%s"
command_args=""
export HOME=%s
pidfile="/var/run/%s-%s.pid"
retry="TERM/30/KILL/5"
command_background=true
output_log="/var/log/%s/%s/server.log"
error_log="/var/log/%s/%s/error.log"

depend() {
    need net
    after firewall
    use dns logger
}

start_pre() {
    checkpath -d -m 0755 /var/run/%s
    checkpath -d -m 0755 /var/log/%s
    checkpath -d -m 0755 -o %s:%s /var/run/%s/%s
    checkpath -d -m 0755 -o %s:%s /var/log/%s/%s
}
	`, appName, appName, binaryPath, shellQuote(dataDir),
		orgName, appName, orgName, appName, orgName, appName,
		orgName, orgName, appName, appName, orgName, appName, appName, appName, orgName, appName)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func uninstallOpenRC() error {
	active, err := openRCServiceActive()
	if err != nil {
		return fmt.Errorf("check OpenRC service state: %w", err)
	}
	if active {
		if err := serviceCommandRun("rc-service", appName, "stop"); err != nil {
			return fmt.Errorf("stop OpenRC service: %w", err)
		}
		deadline := time.Now().Add(sysVStopTimeout)
		for time.Now().Before(deadline) {
			active, err = openRCServiceActive()
			if err != nil {
				return fmt.Errorf("verify OpenRC service stopped: %w", err)
			}
			if !active {
				break
			}
			time.Sleep(sysVStopPollInterval)
		}
		if active {
			return fmt.Errorf("OpenRC service %s remained active after stop", appName)
		}
	}
	if err := serviceCommandRun("rc-update", "del", appName, "default"); err != nil {
		return fmt.Errorf("disable OpenRC service: %w", err)
	}
	if err := os.Remove(rootedPath(fmt.Sprintf("/etc/init.d/%s", appName))); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove OpenRC service: %w", err)
	}
	return nil
}

func openRCServiceActive() (bool, error) {
	output, err := exec.Command("rc-service", appName, "status").CombinedOutput()
	if openRCStatusIsActive(output) {
		return true, nil
	}
	if strings.Contains(strings.ToLower(string(output)), "status: stopped") {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return false, fmt.Errorf("unrecognized status response %q", output)
}

func openRCStatusIsActive(output []byte) bool {
	return strings.Contains(strings.ToLower(string(output)), "status: started")
}

func installSysV() error {
	servicePath := rootedPath(fmt.Sprintf("/etc/init.d/%s", appName))
	content := sysVServiceContent()
	if err := writeServiceFile(servicePath, []byte(content), 0o755); err != nil {
		return fmt.Errorf("write SysV service: %w", err)
	}
	if err := copyInstalledBinary(GetBinaryPath()); err != nil {
		return err
	}
	if serviceCommandAvailable("update-rc.d") {
		if err := exec.Command("update-rc.d", appName, "defaults").Run(); err != nil {
			return fmt.Errorf("enable SysV service: %w", err)
		}
	} else if serviceCommandAvailable("chkconfig") {
		if err := exec.Command("chkconfig", "--add", appName).Run(); err != nil {
			return fmt.Errorf("register SysV service: %w", err)
		}
		if err := exec.Command("chkconfig", appName, "on").Run(); err != nil {
			return fmt.Errorf("enable SysV service: %w", err)
		}
	}
	if err := exec.Command("service", appName, "start").Run(); err != nil {
		return fmt.Errorf("start SysV service: %w", err)
	}
	return nil
}

func sysVServiceContent() string {
	binaryPath := GetBinaryPath()
	return fmt.Sprintf(`#!/bin/sh
### BEGIN INIT INFO
# Provides:          %s
# Required-Start:    $network $remote_fs $syslog
# Required-Stop:     $network $remote_fs $syslog
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: %s
### END INIT INFO

NAME=%s
DAEMON=%s
PIDFILE=/var/run/%s-%s.pid
LOGFILE=/var/log/%s/%s/server.log

case "$1" in
    start)
        mkdir -p /var/run/%s/%s "$(dirname "$LOGFILE")"
        chown -R %s:%s /var/run/%s/%s "$(dirname "$LOGFILE")"
        start-stop-daemon --start --quiet --background --make-pidfile --pidfile "$PIDFILE" --exec "$DAEMON" --no-close >> "$LOGFILE" 2>&1
        ;;
    stop)
        start-stop-daemon --stop --quiet --pidfile "$PIDFILE" --retry 30
        rm -f "$PIDFILE"
        ;;
    restart)
        "$0" stop && sleep 1 && "$0" start
        ;;
    status)
        if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
            echo "%s is running (pid $(cat "$PIDFILE"))"
        else
            echo "%s is stopped"
            exit 3
        fi
        ;;
    *) echo "Usage: $0 {start|stop|restart|status}" >&2; exit 2 ;;
esac
	`, appName, appName, appName, binaryPath, orgName, appName, orgName, appName,
		orgName, appName, appName, appName, orgName, appName, appName, appName)
}

func uninstallSysV() error {
	active, err := sysVServiceActive()
	if err != nil {
		return fmt.Errorf("check SysV service state: %w", err)
	}
	if active {
		if err := serviceCommandRun("service", appName, "stop"); err != nil {
			return fmt.Errorf("stop SysV service: %w", err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			active, err = sysVServiceActive()
			if err != nil {
				return fmt.Errorf("verify SysV service stopped: %w", err)
			}
			if !active {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if active {
			return fmt.Errorf("SysV service %s remained active after stop", appName)
		}
	}
	if serviceCommandAvailable("update-rc.d") {
		if err := serviceCommandRun("update-rc.d", "-f", appName, "remove"); err != nil {
			return fmt.Errorf("disable SysV service with update-rc.d: %w", err)
		}
	} else if serviceCommandAvailable("chkconfig") {
		if err := serviceCommandRun("chkconfig", "--del", appName); err != nil {
			return fmt.Errorf("disable SysV service with chkconfig: %w", err)
		}
	} else {
		return fmt.Errorf("no supported SysV service disable command is available")
	}
	if err := os.Remove(rootedPath(fmt.Sprintf("/etc/init.d/%s", appName))); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove SysV service: %w", err)
	}
	return nil
}

func sysVServiceActive() (bool, error) {
	output, err := exec.Command("service", appName, "status").CombinedOutput()
	status := strings.TrimSpace(string(output))
	if status == appName+" is stopped" {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 3 {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("stopped status returned an unexpected exit: %w", err)
		}
		return false, fmt.Errorf("stopped status returned success instead of exit code 3")
	}
	const runningPrefix = appName + " is running (pid "
	if strings.HasPrefix(status, runningPrefix) && strings.HasSuffix(status, ")") {
		pidText := strings.TrimSuffix(strings.TrimPrefix(status, runningPrefix), ")")
		pid, parseErr := strconv.Atoi(pidText)
		if err == nil && parseErr == nil && pid > 0 {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("running status returned an unexpected exit: %w", err)
		}
		if parseErr != nil || pid < 1 {
			return false, fmt.Errorf("running status contains invalid pid %q", pidText)
		}
		return false, fmt.Errorf("running status returned success with an invalid response")
	}
	if err != nil {
		return false, fmt.Errorf("query SysV service status: %w", err)
	}
	return false, fmt.Errorf("unrecognized SysV service status %q", status)
}

func installS6() error {
	svDir := rootedPath(fmt.Sprintf("/etc/s6/sv/%s", appName))
	scanDir := serviceS6ScanDirectory()
	if scanDir == "" {
		return fmt.Errorf("could not locate the running s6-svscan directory")
	}
	if err := os.MkdirAll(filepath.Join(svDir, "log"), 0o755); err != nil {
		return fmt.Errorf("create s6 service directory: %w", err)
	}
	if err := os.MkdirAll(rootedPath(fmt.Sprintf("/var/log/%s/%s", orgName, appName)), 0o755); err != nil {
		return fmt.Errorf("create s6 log directory: %w", err)
	}
	runScript, logScript := s6ServiceContents()
	if err := writeServiceFile(filepath.Join(svDir, "run"), []byte(runScript), 0o755); err != nil {
		return fmt.Errorf("write s6 run script: %w", err)
	}
	if err := writeServiceFile(filepath.Join(svDir, "log", "run"), []byte(logScript), 0o755); err != nil {
		return fmt.Errorf("write s6 log script: %w", err)
	}
	if err := copyInstalledBinary(GetBinaryPath()); err != nil {
		return err
	}
	link := filepath.Join(scanDir, appName)
	if err := os.Symlink(svDir, link); err != nil {
		if !os.IsExist(err) {
			return fmt.Errorf("enable s6 service: %w", err)
		}
		target, readErr := os.Readlink(link)
		if readErr != nil || target != svDir {
			return fmt.Errorf("s6 service link %s exists with an unexpected target", link)
		}
	}
	if err := exec.Command("s6-svscanctl", "-a", scanDir).Run(); err != nil {
		return fmt.Errorf("notify s6 scan directory: %w", err)
	}
	return nil
}

func s6ServiceContents() (string, string) {
	runScript := fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", GetBinaryPath())
	logScript := fmt.Sprintf("#!/bin/sh\nexec s6-log n10 s1000000 /var/log/%s/%s\n", orgName, appName)
	return runScript, logScript
}

func refreshInstalledS6() error {
	scanDir := serviceS6ScanDirectory()
	if scanDir == "" {
		return nil
	}
	serviceLink := filepath.Join(scanDir, appName)
	linkInfo, err := os.Lstat(serviceLink)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect installed s6 service link: %w", err)
	}
	if linkInfo.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	svDir := rootedPath(fmt.Sprintf("/etc/s6/sv/%s", appName))
	target, err := os.Readlink(serviceLink)
	if err != nil || target != svDir {
		return nil
	}
	runPath := filepath.Join(svDir, "run")
	logPath := filepath.Join(svDir, "log", "run")
	runScript, logScript := s6ServiceContents()
	changed, err := refreshServiceFile(runPath, []byte(runScript), 0o755)
	if err != nil {
		return fmt.Errorf("refresh s6 run script: %w", err)
	}
	logChanged, err := refreshServiceFile(logPath, []byte(logScript), 0o755)
	if err != nil {
		return fmt.Errorf("refresh s6 log script: %w", err)
	}
	if !changed && !logChanged {
		return nil
	}
	if err := serviceCommandRun("s6-svscanctl", "-a", scanDir); err != nil {
		return fmt.Errorf("reload s6 scan directory: %w", err)
	}
	return nil
}

func refreshServiceFile(path string, generated []byte, mode os.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, nil
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if string(current) == string(generated) {
		if info.Mode().Perm() != mode {
			if err := os.Chmod(path, mode); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if err := os.WriteFile(path, generated, mode); err != nil {
		return false, err
	}
	if err := os.Chmod(path, mode); err != nil {
		return false, err
	}
	return true, nil
}

func refreshInstalledScript(path, generated string, mode os.FileMode, manager string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) || err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect installed %s definition: %w", manager, err)
	}
	_, err = refreshServiceFile(path, []byte(generated), mode)
	if err != nil {
		return fmt.Errorf("refresh installed %s definition: %w", manager, err)
	}
	return nil
}

func refreshInstalledRunit() error {
	serviceDir := rootedPath(fmt.Sprintf("/etc/sv/%s", appName))
	scanDir := serviceRunitScanDirectory()
	if scanDir == "" {
		return fmt.Errorf("could not locate the running runsvdir scan directory")
	}
	linkPath := filepath.Join(scanDir, appName)
	linkInfo, err := os.Lstat(linkPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect installed runit service link: %w", err)
	}
	if linkInfo.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	target, err := os.Readlink(linkPath)
	if err != nil || target != serviceDir {
		return nil
	}
	runScript, logScript := runitServiceContents()
	if _, err := refreshServiceFile(filepath.Join(serviceDir, "run"), []byte(runScript), 0o755); err != nil {
		return fmt.Errorf("refresh runit run script: %w", err)
	}
	if _, err := refreshServiceFile(filepath.Join(serviceDir, "log", "run"), []byte(logScript), 0o755); err != nil {
		return fmt.Errorf("refresh runit log script: %w", err)
	}
	return nil
}

func uninstallS6() error {
	scanDir := serviceS6ScanDirectory()
	if scanDir == "" {
		scanDir = "/run/service"
	}
	servicePath := filepath.Join(scanDir, appName)
	if _, err := os.Lstat(servicePath); err == nil {
		active, err := s6ServiceActive(servicePath)
		if err != nil {
			return fmt.Errorf("check s6 service state: %w", err)
		}
		if active {
			if err := serviceCommandRun("s6-svc", "-d", servicePath); err != nil {
				return fmt.Errorf("stop s6 service: %w", err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				active, err = s6ServiceActive(servicePath)
				if err != nil {
					return fmt.Errorf("verify s6 service stopped: %w", err)
				}
				if !active {
					break
				}
				time.Sleep(100 * time.Millisecond)
			}
			if active {
				return fmt.Errorf("s6 service %s remained active after stop", appName)
			}
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect s6 service link: %w", err)
	}
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove s6 service link: %w", err)
	}
	if serviceCommandAvailable("s6-svscanctl") {
		runCommandBestEffort("s6-svscanctl", "-a", scanDir)
	}
	if err := os.RemoveAll(rootedPath(fmt.Sprintf("/etc/s6/sv/%s", appName))); err != nil {
		return fmt.Errorf("remove s6 service definition: %w", err)
	}
	return nil
}

func s6ServiceActive(servicePath string) (bool, error) {
	output, err := exec.Command("s6-svstat", servicePath).Output()
	if err != nil {
		return false, err
	}
	state := strings.Fields(string(output))
	if len(state) == 0 {
		return false, fmt.Errorf("empty s6 status response")
	}
	switch state[0] {
	case "up":
		return true, nil
	case "down":
		return false, nil
	default:
		return false, fmt.Errorf("unrecognized s6 status response %q", output)
	}
}

func copyInstalledBinary(binaryPath string) error {
	if executable, err := os.Executable(); err == nil && filepath.Clean(executable) != filepath.Clean(binaryPath) {
		if err := copyBinary(executable, binaryPath); err != nil {
			return fmt.Errorf("install binary: %w", err)
		}
	}
	return nil
}

// uninstallSystemd removes systemd service
func uninstallSystemd(languages ...string) error {
	language := serviceLanguage(languages)
	servicePath := rootedPath(fmt.Sprintf("/etc/systemd/system/%s.service", appName))

	if err := stopSystemdService(); err != nil {
		return err
	}

	// Disable service
	if err := serviceCommandRun("systemctl", "disable", appName); err != nil {
		return fmt.Errorf("disable systemd service: %w", err)
	}

	// Remove service file
	if err := os.Remove(servicePath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove service file: %w", err)
	}

	if err := serviceCommandRun("systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("reload systemd configuration after uninstall: %w", err)
	}

	printServiceMessage(language, "service_systemd_uninstall_success", map[string]any{"service_path": servicePath})
	return nil
}

func stopSystemdService(scope ...string) error {
	stopArgs := append(append([]string(nil), scope...), "stop", appName)
	stopErr := serviceCommandRun("systemctl", stopArgs...)
	active, stateErr := systemdServiceActive(scope...)
	if stateErr == nil && active {
		return fmt.Errorf("systemd service %s remained active after stop", appName)
	}
	if stateErr != nil && stopErr != nil {
		return fmt.Errorf("stop systemd service: %w", stopErr)
	}
	return nil
}

func systemdServiceActive(scope ...string) (bool, error) {
	args := append(append([]string(nil), scope...), "show", "--property=ActiveState", "--value", appName)
	output, err := exec.Command("systemctl", args...).Output()
	if err != nil {
		return false, err
	}
	return systemdActiveState(output), nil
}

func systemdActiveState(output []byte) bool {
	return strings.TrimSpace(string(output)) == "active"
}

// installRunit creates runit service
func installRunit(languages ...string) error {
	language := serviceLanguage(languages)
	svDir := rootedPath(fmt.Sprintf("/etc/sv/%s", appName))
	binaryPath := GetBinaryPath()

	// Create service directory
	if err := os.MkdirAll(svDir, 0o755); err != nil {
		return fmt.Errorf("failed to create service directory: %w", err)
	}

	runScript, logRunScript := runitServiceContents()

	runPath := filepath.Join(svDir, "run")
	if err := os.WriteFile(runPath, []byte(runScript), 0o755); err != nil {
		return fmt.Errorf("failed to write run script: %w", err)
	}

	// Create log directory
	logDir := filepath.Join(svDir, "log")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return fmt.Errorf("failed to create log directory: %w", err)
	}
	if err := os.MkdirAll(rootedPath(fmt.Sprintf("/var/log/%s/%s", orgName, appName)), 0o755); err != nil {
		return fmt.Errorf("failed to create service log directory: %w", err)
	}

	logRunPath := filepath.Join(logDir, "run")
	if err := os.WriteFile(logRunPath, []byte(logRunScript), 0o755); err != nil {
		return fmt.Errorf("failed to write log run script: %w", err)
	}

	// Link to the service directory, rejecting a pre-existing link to another target.
	scanDir := serviceRunitScanDirectory()
	if scanDir == "" {
		return fmt.Errorf("could not locate the running runsvdir scan directory")
	}
	linkPath := filepath.Join(scanDir, appName)
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return fmt.Errorf("failed to create service link directory: %w", err)
	}
	if err := os.Symlink(svDir, linkPath); err != nil {
		if !os.IsExist(err) {
			return fmt.Errorf("failed to link service directory: %w", err)
		}
		existingTarget, readErr := os.Readlink(linkPath)
		if readErr != nil || existingTarget != svDir {
			return fmt.Errorf("service link %s already exists with an unexpected target", linkPath)
		}
	}
	if err := copyInstalledBinary(binaryPath); err != nil {
		return err
	}

	printServiceMessage(language, "service_runit_install_success", map[string]any{"service_path": svDir})
	return nil
}

func runitServiceContents() (string, string) {
	runScript := fmt.Sprintf("#!/bin/sh\nexec %s 2>&1\n", GetBinaryPath())
	logRunScript := fmt.Sprintf("#!/bin/sh\nexec svlogd -tt /var/log/%s/%s\n", orgName, appName)
	return runScript, logRunScript
}

// uninstallRunit removes runit service
func uninstallRunit(languages ...string) error {
	language := serviceLanguage(languages)
	svDir := rootedPath(fmt.Sprintf("/etc/sv/%s", appName))
	scanDir := serviceRunitScanDirectory()
	if scanDir == "" {
		return fmt.Errorf("could not locate the running runsvdir scan directory")
	}
	linkPath := filepath.Join(scanDir, appName)

	if err := serviceCommandRun("sv", "stop", linkPath); err != nil {
		return fmt.Errorf("stop runit service: %w", err)
	}

	// Remove the service link and directory if they exist.
	if err := os.Remove(linkPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove service link: %w", err)
	}
	if err := os.RemoveAll(svDir); err != nil {
		return fmt.Errorf("failed to remove service directory: %w", err)
	}

	printServiceMessage(language, "service_runit_uninstall_success", nil)
	return nil
}

// installLaunchd creates macOS launchd plist
func installLaunchd(languages ...string) error {
	language := serviceLanguage(languages)
	binaryPath := GetBinaryPath()
	plistPath := rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist"))
	plistContent := launchdServiceContent()

	// Create directories
	dirs := []string{
		rootedPath(fmt.Sprintf("/usr/local/etc/%s/%s", orgName, appName)),
		rootedPath(fmt.Sprintf("/usr/local/var/%s/%s", orgName, appName)),
		rootedPath(fmt.Sprintf("/usr/local/var/log/%s/%s", orgName, appName)),
		rootedPath(fmt.Sprintf("/var/log/%s/%s", orgName, appName)),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	// Write plist file
	if err := writeServiceFile(plistPath, []byte(plistContent), 0o644); err != nil {
		return fmt.Errorf("failed to write plist file: %w", err)
	}

	if err := copyInstalledBinary(binaryPath); err != nil {
		return err
	}
	if err := exec.Command("launchctl", "load", plistPath).Run(); err != nil {
		return fmt.Errorf("load launchd service: %w", err)
	}

	printServiceMessage(language, "service_launchd_install_success", map[string]any{"plist_path": plistPath})

	return nil
}

func launchdServiceContent() string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardErrorPath</key>
    <string>/Library/Logs/%s/%s/error.log</string>
    <key>StandardOutPath</key>
    <string>/Library/Logs/%s/%s/output.log</string>
</dict>
</plist>
`, plistName, GetBinaryPath(), orgName, appName, orgName, appName)
}

// uninstallLaunchd removes macOS launchd plist
func uninstallLaunchd(languages ...string) error {
	language := serviceLanguage(languages)
	plistPath := rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist"))

	// Unload if running
	if err := serviceCommandRun("launchctl", "unload", "-w", plistPath); err != nil {
		return fmt.Errorf("disable and unload LaunchDaemon: %w", err)
	}

	// Remove plist
	if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove plist file: %w", err)
	}

	printServiceMessage(language, "service_launchd_uninstall_success", nil)
	return nil
}

// installWindows creates Windows service
func installWindows(languages ...string) error {
	language := serviceLanguage(languages)
	binaryPath := GetBinaryPath()

	// Copy binary
	binDir := filepath.Dir(binaryPath)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}

	if exePath, err := os.Executable(); err == nil && exePath != binaryPath {
		if err := copyBinary(exePath, binaryPath); err != nil {
			return fmt.Errorf("failed to copy binary: %w", err)
		}
	}

	// Create service using sc.exe
	displayName := "Zipcodes API"
	cmd := exec.Command("sc.exe", "create", appName,
		"binPath=", binaryPath,
		"DisplayName=", displayName,
		"obj=", "NT SERVICE\\"+appName,
		"start=", "auto")

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to create Windows service: %w", err)
	}
	if err := grantWindowsServiceDirectoryAccess(); err != nil {
		return err
	}
	if err := exec.Command("sc.exe", "start", appName).Run(); err != nil {
		return fmt.Errorf("failed to start Windows service: %w", err)
	}

	printServiceMessage(language, "service_windows_install_success", map[string]any{"name": appName})

	return nil
}

func grantWindowsServiceDirectoryAccess() error {
	programData := strings.TrimSpace(os.Getenv("PROGRAMDATA"))
	if programData == "" {
		return fmt.Errorf("PROGRAMDATA is required to prepare Windows service directories")
	}
	base := filepath.Join(programData, orgName, appName)
	for _, directory := range []string{
		base,
		filepath.Join(base, "data"),
		filepath.Join(base, "cache"),
		filepath.Join(base, "logs"),
		filepath.Join(programData, "Backups", orgName, appName),
	} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			return fmt.Errorf("create Windows service directory %s: %w", directory, err)
		}
		if err := exec.Command("icacls.exe", directory, "/grant", "NT SERVICE\\"+appName+":(OI)(CI)F").Run(); err != nil {
			return fmt.Errorf("grant Windows service directory access for %s: %w", directory, err)
		}
	}
	return nil
}

// uninstallWindows removes Windows service
func uninstallWindows(languages ...string) error {
	language := serviceLanguage(languages)
	if err := stopWindowsServiceForUninstall(); err != nil {
		return err
	}

	if err := serviceCommandRun("sc.exe", "delete", appName); err != nil {
		return fmt.Errorf("failed to delete Windows service: %w", err)
	}

	printServiceMessage(language, "service_windows_uninstall_success", map[string]any{"name": appName})
	return nil
}

func stopWindowsServiceForUninstall() error {
	state, err := windowsServiceState()
	if err != nil {
		return fmt.Errorf("check Windows service state: %w", err)
	}
	if state == "STOPPED" {
		return nil
	}
	if state != "STOP_PENDING" {
		if err := serviceCommandRun("sc.exe", "stop", appName); err != nil {
			state, queryErr := windowsServiceState()
			if queryErr != nil || state != "STOPPED" && state != "STOP_PENDING" {
				return fmt.Errorf("stop Windows service: %w", err)
			}
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		state, err = windowsServiceState()
		if err != nil {
			return fmt.Errorf("verify Windows service stopped: %w", err)
		}
		if state == "STOPPED" {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("windows service %s remained active after stop", appName)
}

func windowsServiceState() (string, error) {
	output, err := serviceStatusOutput("sc.exe", "query", appName)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && strings.EqualFold(fields[0], "STATE") {
			state := strings.ToUpper(fields[len(fields)-1])
			switch state {
			case "STOPPED", "START_PENDING", "STOP_PENDING", "RUNNING", "CONTINUE_PENDING", "PAUSE_PENDING", "PAUSED":
				return state, nil
			default:
				return "", fmt.Errorf("unrecognized Windows service state %q", state)
			}
		}
	}
	return "", fmt.Errorf("windows service query did not contain a state")
}

// installBSDRC creates BSD rc.d script
func installBSDRC(languages ...string) error {
	language := serviceLanguage(languages)
	rcPath := rootedPath(fmt.Sprintf("/usr/local/etc/rc.d/%s", appName))
	rcContent := bsdRCServiceContent()

	if err := writeServiceFile(rcPath, []byte(rcContent), 0o755); err != nil {
		return fmt.Errorf("failed to write rc.d script: %w", err)
	}

	if err := copyInstalledBinary(GetBinaryPath()); err != nil {
		return err
	}
	if serviceCommandAvailable("sysrc") {
		if err := exec.Command("sysrc", appName+"_enable=YES").Run(); err != nil {
			return fmt.Errorf("enable BSD service: %w", err)
		}
	}
	if err := exec.Command("service", appName, "start").Run(); err != nil {
		return fmt.Errorf("start BSD service: %w", err)
	}

	printServiceMessage(language, "service_bsd_install_success", map[string]any{"service_path": rcPath, "name": appName})

	return nil
}

func bsdRCServiceContent() string {
	binaryPath := GetBinaryPath()
	return fmt.Sprintf(`#!/bin/sh

# PROVIDE: %s
# REQUIRE: NETWORKING
# KEYWORD: shutdown

. /etc/rc.subr

name="%s"
rcvar="%s_enable"
pidfile="/var/run/%s-%s.pid"
command="/usr/sbin/daemon"
command_args="-P ${pidfile} -r -f %s"
start_precmd="%s_prestart"

%s_prestart()
{
    install -d -m 0755 /var/run/%s/%s /var/log/%s/%s
}

load_rc_config $name
: ${%s_enable:="NO"}

run_rc_command "$1"
`, appName, appName, appName, orgName, appName, binaryPath, appName,
		appName, orgName, appName, orgName, appName, appName)
}

// uninstallBSDRC removes BSD rc.d script
func uninstallBSDRC(languages ...string) error {
	language := serviceLanguage(languages)
	rcPath := rootedPath(fmt.Sprintf("/usr/local/etc/rc.d/%s", appName))

	if err := serviceCommandRun("service", appName, "stop"); err != nil {
		return fmt.Errorf("stop BSD service: %w", err)
	}
	if serviceCommandAvailable("sysrc") {
		if err := serviceCommandRun("sysrc", "-x", appName+"_enable"); err != nil {
			return fmt.Errorf("disable BSD service: %w", err)
		}
	} else {
		return fmt.Errorf("sysrc is required to disable the BSD service")
	}

	// Remove script
	if err := os.Remove(rcPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove rc.d script: %w", err)
	}

	printServiceMessage(language, "service_bsd_uninstall_success", nil)
	return nil
}

func writeServiceFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create service file directory: %w", err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		return fmt.Errorf("write service file: %w", err)
	}
	return nil
}

// copyBinary copies the binary to the destination
func copyBinary(src, dst string) error {
	// Create destination directory if needed
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}

	// Read source
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}

	// Write to destination
	if err := os.WriteFile(dst, data, 0o755); err != nil {
		return err
	}

	return nil
}

// Start starts the service
func Start() error {
	serviceType := detectServiceManager()
	if userServiceManager() {
		if serviceType == ServiceSystemd {
			return exec.Command("systemctl", "--user", "start", appName).Run()
		}
		path, err := userServicePath(serviceType)
		if err != nil {
			return err
		}
		if err := exec.Command("launchctl", "enable", launchdUserTarget()).Run(); err != nil {
			return err
		}
		return exec.Command("launchctl", "bootstrap", "gui/"+strconv.Itoa(os.Getuid()), path).Run()
	}

	switch serviceType {
	case ServiceSystemd:
		return exec.Command("systemctl", "start", appName).Run()
	case ServiceOpenRC:
		return exec.Command("rc-service", appName, "start").Run()
	case ServiceSysV:
		return exec.Command("service", appName, "start").Run()
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return err
		}
		return exec.Command("sv", "start", path).Run()
	case ServiceS6:
		return s6ServiceCommand("-u")
	case ServiceLaunchd:
		plistPath := rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist"))
		return exec.Command("launchctl", "load", "-w", plistPath).Run()
	case ServiceWindows:
		return exec.Command("sc.exe", "start", appName).Run()
	case ServiceBSDRC:
		return exec.Command("service", appName, "start").Run()
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

// Stop stops the service
func Stop() error {
	serviceType := detectServiceManager()
	if userServiceManager() {
		if serviceType == ServiceSystemd {
			return exec.Command("systemctl", "--user", "stop", appName).Run()
		}
		return exec.Command("launchctl", "bootout", launchdUserTarget()).Run()
	}

	switch serviceType {
	case ServiceSystemd:
		return exec.Command("systemctl", "stop", appName).Run()
	case ServiceOpenRC:
		return exec.Command("rc-service", appName, "stop").Run()
	case ServiceSysV:
		return exec.Command("service", appName, "stop").Run()
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return err
		}
		return exec.Command("sv", "stop", path).Run()
	case ServiceS6:
		return s6ServiceCommand("-d")
	case ServiceLaunchd:
		plistPath := rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist"))
		return exec.Command("launchctl", "unload", plistPath).Run()
	case ServiceWindows:
		return exec.Command("sc.exe", "stop", appName).Run()
	case ServiceBSDRC:
		return exec.Command("service", appName, "stop").Run()
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

// Restart restarts the service
func Restart() error {
	serviceType := detectServiceManager()
	if userServiceManager() {
		if serviceType == ServiceSystemd {
			return exec.Command("systemctl", "--user", "restart", appName).Run()
		}
		return exec.Command("launchctl", "kickstart", "-k", launchdUserTarget()).Run()
	}

	switch serviceType {
	case ServiceSystemd:
		return exec.Command("systemctl", "restart", appName).Run()
	case ServiceOpenRC:
		return exec.Command("rc-service", appName, "restart").Run()
	case ServiceSysV:
		return exec.Command("service", appName, "restart").Run()
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return err
		}
		return exec.Command("sv", "restart", path).Run()
	case ServiceS6:
		return s6ServiceCommand("-r")
	case ServiceLaunchd:
		if err := Stop(); err != nil {
			return fmt.Errorf("stop launchd service before restart: %w", err)
		}
		return Start()
	case ServiceWindows:
		runCommandBestEffort("sc.exe", "stop", appName)
		return exec.Command("sc.exe", "start", appName).Run()
	case ServiceBSDRC:
		return exec.Command("service", appName, "restart").Run()
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

// Reload sends reload signal to the service
func Reload() error {
	serviceType := detectServiceManager()
	if userServiceManager() {
		return Restart()
	}

	switch serviceType {
	case ServiceSystemd:
		return exec.Command("systemctl", "reload", appName).Run()
	case ServiceOpenRC:
		return Restart()
	case ServiceSysV:
		return Restart()
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return err
		}
		return exec.Command("sv", "hup", path).Run()
	case ServiceS6:
		return s6ServiceCommand("-h")
	default:
		// For others, restart is the fallback
		return Restart()
	}
}

func s6ServiceCommand(action string) error {
	scanDir := serviceS6ScanDirectory()
	if scanDir == "" {
		return fmt.Errorf("could not locate the running s6-svscan directory")
	}
	return exec.Command("s6-svc", action, filepath.Join(scanDir, appName)).Run()
}

// Disable stops the service and removes its automatic-start registration while
// preserving the service definition and application data.
func Disable() error {
	if userServiceManager() {
		if detectServiceManager() == ServiceSystemd {
			if err := exec.Command("systemctl", "--user", "stop", appName).Run(); err != nil {
				return err
			}
			return exec.Command("systemctl", "--user", "disable", appName).Run()
		}
		if err := exec.Command("launchctl", "disable", launchdUserTarget()).Run(); err != nil {
			return err
		}
		return exec.Command("launchctl", "bootout", launchdUserTarget()).Run()
	}
	switch detectServiceManager() {
	case ServiceSystemd:
		if err := exec.Command("systemctl", "stop", appName).Run(); err != nil {
			return err
		}
		return exec.Command("systemctl", "disable", appName).Run()
	case ServiceOpenRC:
		if err := exec.Command("rc-service", appName, "stop").Run(); err != nil {
			return err
		}
		return exec.Command("rc-update", "del", appName, "default").Run()
	case ServiceSysV:
		if err := exec.Command("service", appName, "stop").Run(); err != nil {
			return err
		}
		if serviceCommandAvailable("update-rc.d") {
			return exec.Command("update-rc.d", "-f", appName, "remove").Run()
		}
		if serviceCommandAvailable("chkconfig") {
			return exec.Command("chkconfig", appName, "off").Run()
		}
		return fmt.Errorf("no supported SysV enablement tool is available")
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return err
		}
		if err := exec.Command("sv", "stop", path).Run(); err != nil {
			return err
		}
		return removeRunitLink(path)
	case ServiceS6:
		if err := s6ServiceCommand("-d"); err != nil {
			return err
		}
		return removeS6Link()
	case ServiceLaunchd:
		return exec.Command("launchctl", "unload", "-w", rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist"))).Run()
	case ServiceWindows:
		if err := exec.Command("sc.exe", "stop", appName).Run(); err != nil {
			return err
		}
		return exec.Command("sc.exe", "config", appName, "start=", "disabled").Run()
	case ServiceBSDRC:
		if err := exec.Command("service", appName, "stop").Run(); err != nil {
			return err
		}
		if serviceCommandAvailable("sysrc") {
			return exec.Command("sysrc", appName+"_enable=NO").Run()
		}
		return fmt.Errorf("sysrc is required to disable the BSD service")
	default:
		return fmt.Errorf("unsupported service manager")
	}
}

func removeRunitLink(link string) error {
	if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove runit service link: %w", err)
	}
	return nil
}

func runitServicePath() (string, error) {
	scanDir := serviceRunitScanDirectory()
	if scanDir == "" {
		return "", fmt.Errorf("could not locate the running runsvdir scan directory")
	}
	return filepath.Join(scanDir, appName), nil
}

func removeS6Link() error {
	scanDir := serviceS6ScanDirectory()
	if scanDir == "" {
		return fmt.Errorf("could not locate the running s6-svscan directory")
	}
	link := filepath.Join(scanDir, appName)
	if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove s6 service link: %w", err)
	}
	return exec.Command("s6-svscanctl", "-a", scanDir).Run()
}

// Status reports whether the service manager considers the service active.
func Status() error {
	var command *exec.Cmd
	if userServiceManager() {
		if detectServiceManager() == ServiceSystemd {
			command = exec.Command("systemctl", "--user", "is-active", appName)
		} else {
			command = exec.Command("launchctl", "list", plistName)
		}
	}
	if command != nil {
		output, err := command.CombinedOutput()
		if len(output) != 0 {
			fmt.Print(string(output))
		}
		if err != nil {
			return fmt.Errorf("user service %s is not active: %w", appName, err)
		}
		return nil
	}
	switch detectServiceManager() {
	case ServiceSystemd:
		command = exec.Command("systemctl", "is-active", appName)
	case ServiceOpenRC:
		command = exec.Command("rc-service", appName, "status")
	case ServiceSysV:
		command = exec.Command("service", appName, "status")
	case ServiceRunit:
		path, err := runitServicePath()
		if err != nil {
			return err
		}
		command = exec.Command("sv", "status", path)
	case ServiceS6:
		scanDir := serviceS6ScanDirectory()
		if scanDir == "" {
			return fmt.Errorf("could not locate the running s6-svscan directory")
		}
		command = exec.Command("s6-svstat", filepath.Join(scanDir, appName))
	case ServiceLaunchd:
		command = exec.Command("launchctl", "list", plistName)
	case ServiceWindows:
		command = exec.Command("sc.exe", "query", appName)
	case ServiceBSDRC:
		command = exec.Command("service", appName, "status")
	default:
		return fmt.Errorf("unsupported service manager")
	}
	output, err := command.CombinedOutput()
	if len(output) != 0 {
		fmt.Print(string(output))
	}
	if err != nil {
		return fmt.Errorf("service %s is not active: %w", appName, err)
	}
	return nil
}
