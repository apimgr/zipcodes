//go:build !windows

package update

type WindowsUpdateAuditRecorder func(action, previousVersion, attemptedVersion, failureStage, reason string) error

func RunWindowsReplacementHelper() (bool, error) { return false, nil }

func RunWindowsReplacementHelperWithAudit(WindowsUpdateAuditRecorder) (bool, error) {
	return false, nil
}

func ApplyWindowsServiceArguments([]string) error { return nil }

func MarkWindowsServerProcess() error { return nil }

func MarkWindowsServiceProcess() error { return nil }

func WindowsServiceProcess() bool { return false }

func setWindowsUpdateFailureContext(string, string, string) error { return nil }
