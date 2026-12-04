//go:build !gui || (!linux && !darwin && !windows)

package gui

func IsGUIAvailable() bool {
	return false
}

func Run(Options) error {
	return ErrUnavailable
}
