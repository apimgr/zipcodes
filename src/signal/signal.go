package signal

// Action describes how the application should respond to a process signal.
type Action uint8

const (
	ActionShutdown Action = iota
	ActionIgnore
	ActionReopenLogs
	ActionStatus
)
