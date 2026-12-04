//go:build !windows

package update

func RunWindowsReplacementHelper() (bool, error) { return false, nil }

func ApplyWindowsServiceArguments([]string) error { return nil }

func MarkWindowsServerProcess() error { return nil }

func setWindowsUpdateFailureContext(string, string, string) error { return nil }
