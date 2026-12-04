package gui

import "errors"

var ErrUnavailable = errors.New("gui_unavailable: native GUI is unavailable in this build")

var ErrSetupCancelled = errors.New("server setup cancelled")

// ErrStartOnLoginFailed identifies a failed per-user OS autostart update.
var ErrStartOnLoginFailed = errors.New("automatic login startup update failed")

type LookupFunc func(zip string) (string, error)

type (
	APIRequestFunc     func(method, path, body string) (response string, err error)
	CommandRequestFunc func(command, input string) (response string, err error)
)

type Connection struct {
	ServerURL    string
	Token        string
	SaveConfig   bool
	SetAsDefault bool
	StartOnLogin bool
}

type Options struct {
	Title          string
	Language       string
	ServerURL      string
	Token          string
	StartOnLogin   bool
	SetupMode      bool
	Lookup         LookupFunc
	APIRequest     APIRequestFunc
	CommandRequest CommandRequestFunc
	TestConnection func(serverURL, token string) error
	Connect        func(Connection) error
	SaveConnection func(Connection) error
	OnCancel       func()
}
