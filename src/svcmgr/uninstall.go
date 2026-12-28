package svcmgr

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/apimgr/zipcodes/src/paths"
)

type UninstallPaths struct {
	Config   string
	Data     string
	Database string
	Cache    string
	Logs     string
	Backup   string
	PID      string
}

func DefaultUninstallPaths() UninstallPaths {
	dataDir := paths.GetDataDir(appName)
	configDir := paths.GetConfigDir(appName)
	cacheDir := paths.GetCacheDir(appName)
	logsDir := paths.GetLogsDir(appName)
	installedSystemService := false
	if paths.IsSystemMode() {
		if systemPaths, installed := installedSystemServicePaths(runtime.GOOS); installed {
			installedSystemService = true
			configDir, dataDir, cacheDir, logsDir = systemPaths.Config, systemPaths.Data, systemPaths.Cache, systemPaths.Logs
		}
	}
	databaseDir := strings.TrimSpace(os.Getenv("DATABASE_DIR"))
	if databaseDir == "" {
		if installedSystemService {
			databaseDir = filepath.Join(dataDir, "db")
		} else {
			databaseDir = paths.GetDatabaseDir(dataDir)
		}
	}
	backupDir := strings.TrimSpace(os.Getenv("BACKUP_DIR"))
	if backupDir == "" {
		if installedSystemService {
			switch runtime.GOOS {
			case "darwin":
				backupDir = filepath.Join(string(filepath.Separator), "Library", "Backups", orgName, appName)
			case "windows":
				backupDir = filepath.Join(os.Getenv("PROGRAMDATA"), "Backups", orgName, appName)
			case "freebsd", "openbsd", "netbsd":
				backupDir = filepath.Join("/var/backups", orgName, appName)
			default:
				backupDir = filepath.Join(string(filepath.Separator), "mnt", "Backups", orgName, appName)
			}
		} else if paths.IsContainer() {
			backupDir = filepath.Join("/data", "backups", appName)
		} else if runtime.GOOS == "darwin" && paths.IsSystemMode() {
			backupDir = filepath.Join("/Library/Backups", orgName, appName)
		} else if runtime.GOOS == "windows" && paths.IsSystemMode() {
			backupDir = filepath.Join(os.Getenv("PROGRAMDATA"), "Backups", orgName, appName)
		} else if paths.IsSystemMode() {
			backupDir = filepath.Join(string(filepath.Separator), "mnt", "Backups", orgName, appName)
		} else {
			home, _ := os.UserHomeDir()
			backupDir = filepath.Join(home, ".local", "share", "Backups", orgName, appName)
		}
	}
	return UninstallPaths{
		Config:   configDir,
		Data:     dataDir,
		Database: databaseDir,
		Cache:    cacheDir,
		Logs:     logsDir,
		Backup:   backupDir,
		PID:      paths.DefaultPIDFile(appName, dataDir, paths.IsSystemMode()),
	}
}

func installedSystemServicePaths(goos string) (UninstallPaths, bool) {
	serviceFiles := map[ServiceType]string{
		ServiceSystemd: rootedPath(filepath.Join("/etc/systemd/system", appName+".service")),
		ServiceOpenRC:  rootedPath(filepath.Join("/etc/init.d", appName)),
		ServiceSysV:    rootedPath(filepath.Join("/etc/init.d", appName)),
		ServiceRunit:   rootedPath(filepath.Join("/etc/sv", appName, "run")),
		ServiceS6:      rootedPath(filepath.Join("/etc/s6/sv", appName, "run")),
		ServiceLaunchd: rootedPath(filepath.Join("/Library/LaunchDaemons", plistName+".plist")),
		ServiceBSDRC:   rootedPath(filepath.Join("/usr/local/etc/rc.d", appName)),
	}
	serviceFile, supported := serviceFiles[detectServiceManager()]
	if !supported || !servicePathExists(serviceFile) {
		return UninstallPaths{}, false
	}
	var targets UninstallPaths
	switch goos {
	case "windows":
		base := filepath.Join(os.Getenv("PROGRAMDATA"), orgName, appName)
		targets = UninstallPaths{Config: base, Data: filepath.Join(base, "data"), Cache: filepath.Join(base, "cache"), Logs: filepath.Join(base, "logs")}
	case "darwin":
		base := filepath.Join(string(filepath.Separator), "Library", "Application Support", orgName, appName)
		targets = UninstallPaths{Config: base, Data: filepath.Join(base, "data"), Cache: filepath.Join(string(filepath.Separator), "Library", "Caches", orgName, appName), Logs: filepath.Join(string(filepath.Separator), "Library", "Logs", orgName, appName)}
	case "freebsd", "openbsd", "netbsd":
		targets = UninstallPaths{Config: filepath.Join("/usr/local/etc", orgName, appName), Data: filepath.Join("/var/db", orgName, appName), Cache: filepath.Join("/var/cache", orgName, appName), Logs: filepath.Join("/var/log", orgName, appName)}
	default:
		targets = UninstallPaths{Config: filepath.Join("/etc", orgName, appName), Data: filepath.Join("/var/lib", orgName, appName), Cache: filepath.Join("/var/cache", orgName, appName), Logs: filepath.Join("/var/log", orgName, appName)}
	}
	return targets, true
}

func UninstallWithPaths(targets UninstallPaths, languages ...string) error {
	language := serviceLanguage(languages)
	fmt.Fprint(os.Stderr, serviceMessage(language, "service_uninstall_confirm", nil))
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && err != os.ErrClosed {
		return fmt.Errorf("read uninstall confirmation: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(answer), "y") && !strings.EqualFold(strings.TrimSpace(answer), "yes") {
		return fmt.Errorf("%s", serviceMessage(language, "service_uninstall_cancelled", nil))
	}

	pathsToRemove, err := uninstallPathsToRemove(targets)
	if err != nil {
		return err
	}
	createdAccount := serviceAccountWasCreated()
	if err := uninstallServiceManager(language); err != nil {
		return err
	}
	if err := removeUninstallPaths(pathsToRemove); err != nil {
		return err
	}
	if createdAccount && installRoot == string(filepath.Separator) && (runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "freebsd") {
		if err := removeServiceAccount(); err != nil {
			return err
		}
	}
	if err := os.Remove(serviceAccountMarker()); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove service account marker: %w", err)
	}
	fmt.Println(serviceMessage(language, "service_uninstalled_delete_binary", map[string]any{"binary_path": GetBinaryPath()}))
	return nil
}

func uninstallPathsToRemove(targets UninstallPaths) ([]string, error) {
	pathsToRemove := make([]string, 0, 14)
	seen := make(map[string]struct{}, 14)
	for _, target := range []string{targets.Config, targets.Data, targets.Database, targets.Cache, targets.Logs, targets.Backup, targets.PID} {
		if strings.TrimSpace(target) == "" {
			continue
		}
		path, err := safeUninstallPath(target)
		if err != nil {
			return nil, err
		}
		resolved, err := paths.ResolveAppFileTarget(path)
		if err != nil {
			return nil, fmt.Errorf("resolve uninstall path %s: %w", path, err)
		}
		resolved, err = safeUninstallPath(resolved)
		if err != nil {
			return nil, err
		}
		for _, candidate := range []string{resolved, path} {
			if _, exists := seen[candidate]; exists {
				continue
			}
			seen[candidate] = struct{}{}
			pathsToRemove = append(pathsToRemove, candidate)
		}
	}
	return pathsToRemove, nil
}

func removeUninstallPaths(pathsToRemove []string) error {
	for _, path := range pathsToRemove {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove service data %s: %w", path, err)
		}
	}
	return nil
}

func safeUninstallPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve uninstall path: %w", err)
	}
	clean := filepath.Clean(absolute)
	if clean == string(filepath.Separator) || clean == "." || clean == ".." {
		return "", fmt.Errorf("refusing unsafe uninstall path %q", path)
	}
	for _, protected := range []string{
		"/bin", "/boot", "/dev", "/etc", "/home", "/lib", "/lib64", "/opt", "/proc", "/root", "/run", "/sbin", "/sys", "/usr", "/var",
	} {
		protectedPath := filepath.Clean(filepath.Join(installRoot, protected))
		relative, relErr := filepath.Rel(clean, protectedPath)
		if relErr == nil && (relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))) {
			return "", fmt.Errorf("refusing uninstall path %q because it contains protected system data", path)
		}
	}
	return clean, nil
}

func serviceAccountMarker() string {
	return rootedPath(filepath.Join(string(filepath.Separator), "etc", orgName, "."+appName+"-service-account"))
}

func markServiceAccountCreated(account *user.User) error {
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return fmt.Errorf("parse created service UID: %w", err)
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil {
		return fmt.Errorf("parse created service GID: %w", err)
	}
	marker := serviceAccountMarker()
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		return fmt.Errorf("create service account marker directory: %w", err)
	}
	if err := os.Chown(filepath.Dir(marker), 0, 0); err != nil {
		return fmt.Errorf("secure service account marker directory owner: %w", err)
	}
	if err := os.Chmod(filepath.Dir(marker), 0o755); err != nil {
		return fmt.Errorf("secure service account marker directory: %w", err)
	}
	if err := os.WriteFile(marker, []byte(fmt.Sprintf("%d:%d\n", uid, gid)), 0o600); err != nil {
		return fmt.Errorf("record created service account: %w", err)
	}
	if err := os.Chmod(marker, 0o600); err != nil {
		return fmt.Errorf("secure service account marker: %w", err)
	}
	return nil
}

func serviceAccountWasCreated() bool {
	marker, err := os.ReadFile(serviceAccountMarker())
	if err != nil {
		return false
	}
	account, err := user.Lookup(appName)
	if err != nil {
		return false
	}
	group, err := user.LookupGroup(appName)
	if err != nil {
		return false
	}
	uid, uidErr := strconv.Atoi(account.Uid)
	gid, gidErr := strconv.Atoi(account.Gid)
	groupID, groupErr := strconv.Atoi(group.Gid)
	return uidErr == nil && gidErr == nil && groupErr == nil && gid == groupID && strings.TrimSpace(string(marker)) == fmt.Sprintf("%d:%d", uid, gid)
}

func removeServiceAccount() error {
	if runtime.GOOS == "darwin" {
		if _, err := user.Lookup(appName); err == nil {
			if err := exec.Command("dscl", ".", "-delete", "/Users/"+appName).Run(); err != nil {
				return fmt.Errorf("remove service user: %w", err)
			}
		}
		if _, err := user.LookupGroup(appName); err == nil {
			if err := exec.Command("dscl", ".", "-delete", "/Groups/"+appName).Run(); err != nil {
				return fmt.Errorf("remove service group: %w", err)
			}
		}
		return nil
	}
	if runtime.GOOS == "freebsd" {
		if _, err := user.Lookup(appName); err == nil {
			if err := exec.Command("pw", "userdel", "-n", appName).Run(); err != nil {
				return fmt.Errorf("remove service user: %w", err)
			}
		}
		if _, err := user.LookupGroup(appName); err == nil {
			if err := exec.Command("pw", "groupdel", "-n", appName).Run(); err != nil {
				return fmt.Errorf("remove service group: %w", err)
			}
		}
		return nil
	}
	if _, err := user.Lookup(appName); err == nil {
		if _, lookupErr := exec.LookPath("userdel"); lookupErr == nil {
			if err := exec.Command("userdel", appName).Run(); err != nil {
				return fmt.Errorf("remove service user: %w", err)
			}
		} else if _, lookupErr := exec.LookPath("deluser"); lookupErr == nil {
			if err := exec.Command("deluser", appName).Run(); err != nil {
				return fmt.Errorf("remove service user: %w", err)
			}
		} else {
			return fmt.Errorf("no supported service user removal command is available")
		}
	}
	if _, err := user.LookupGroup(appName); err == nil {
		if _, lookupErr := exec.LookPath("groupdel"); lookupErr == nil {
			if err := exec.Command("groupdel", appName).Run(); err != nil {
				return fmt.Errorf("remove service group: %w", err)
			}
		} else if _, lookupErr := exec.LookPath("delgroup"); lookupErr == nil {
			if err := exec.Command("delgroup", appName).Run(); err != nil {
				return fmt.Errorf("remove service group: %w", err)
			}
		} else {
			return fmt.Errorf("no supported service group removal command is available")
		}
	}
	return nil
}
