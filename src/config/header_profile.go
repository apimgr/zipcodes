package config

type headerProfile struct {
	audience              string
	compliance            []string
	dataClass             []string
	usesSharedArrayBuffer bool
	usesWASMThreads       bool
	embedsThirdParty      bool
}

var builtInHeaderProfile = headerProfile{}
