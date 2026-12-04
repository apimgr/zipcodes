package backup

import "errors"

// RestoreAuthorization describes the caller checks performed by the CLI layer.
type RestoreAuthorization struct {
	DatabaseEmpty    bool
	RunningAsRoot    bool
	Confirmed        bool
	RunningAsService bool
	OperatorTokenOK  bool
}

// AuthorizeRestore enforces the destructive restore authorization matrix.
func AuthorizeRestore(authorization RestoreAuthorization) error {
	if authorization.DatabaseEmpty {
		return nil
	}
	if authorization.RunningAsRoot {
		if !authorization.Confirmed {
			return errors.New("restore requires explicit confirmation when running as root")
		}
		return nil
	}
	if authorization.RunningAsService && authorization.OperatorTokenOK {
		return nil
	}
	return errors.New("restore is not authorized for this user")
}

// ValidateEncryptionPolicy refuses plaintext backups when compliance is enabled.
// It reports whether the caller should show the unencrypted-backup warning.
func ValidateEncryptionPolicy(password string, complianceEnabled bool) (bool, error) {
	if complianceEnabled && password == "" {
		return false, errors.New("backup blocked: set server.backup.encryption_password in secrets.yml")
	}
	return password == "", nil
}

// BackupEncryptionWarning returns the operator-facing warning for plaintext backups.
func BackupEncryptionWarning() string {
	return "BACKUP ENCRYPTION NOT CONFIGURED: backups are not encrypted; set server.backup.encryption_password in secrets.yml"
}
