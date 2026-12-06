package config

import "testing"

func TestHeaderProfileHasNoIDEADeclarationsOrTightening(t *testing.T) {
	if builtInHeaderProfile.audience != "" || len(builtInHeaderProfile.compliance) != 0 || len(builtInHeaderProfile.dataClass) != 0 || builtInHeaderProfile.usesSharedArrayBuffer || builtInHeaderProfile.usesWASMThreads || builtInHeaderProfile.embedsThirdParty {
		t.Fatal("built-in header profile must remain empty while IDEA.md declares no header profile")
	}

	headers := DefaultConfig().Web.Headers
	if headers.COOP != "unsafe-none" || headers.COEP != "unsafe-none" || headers.CORP != "cross-origin" {
		t.Fatalf("header defaults were tightened without IDEA declarations: COOP=%q COEP=%q CORP=%q", headers.COOP, headers.COEP, headers.CORP)
	}
}
