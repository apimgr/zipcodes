package main

import (
	"io"

	commonbanner "github.com/apimgr/zipcodes/src/common/banner"
	"github.com/apimgr/zipcodes/src/common/i18n"
)

func printClientStartupBanner(binaryName, version, server, language string, output io.Writer, colorEnabled bool, emojiSetting *bool) error {
	label := i18n.T(language, "cli.banner_server_label", nil)
	info := commonbanner.Banner{
		Micro: binaryName, MicroURL: server,
		Groups: [][]commonbanner.Line{
			{{Plain: binaryName + " · " + version, Fancy: "🚀 " + binaryName + " · 📦 " + version}},
			{{Icon: "📡", Plain: label + ": " + server}},
		},
		ForceColor: &colorEnabled, ForceEmoji: emojiSetting,
	}
	return commonbanner.Print(info, output)
}

func clientBannerHeaders(binaryName, version, server, language string) (string, string, string, string) {
	title := binaryName + " · " + version
	serverLine := i18n.T(language, "cli.banner_server_label", nil) + ": " + server
	return title, "🚀 " + binaryName + " · 📦 " + version, serverLine, "📡 " + serverLine
}
