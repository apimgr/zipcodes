package banner

import (
	"strconv"
	"strings"

	common "github.com/apimgr/zipcodes/src/common/banner"
	"github.com/apimgr/zipcodes/src/common/i18n"
)

type ServerBannerInfo struct {
	AppName         string
	Version         string
	AppMode         string
	StartupDatetime string
	URLs            []string
	OnionAddress    string
	I2PAddress      string
	SMTPAddress     string
	SMTPPort        int
	SetupToken      string
	ForceColor      *bool
	ForceEmoji      *bool
	ColorSetting    string
	Lang            string
}

func serverBanner(info ServerBannerInfo) common.Banner {
	label := func(key string) string { return i18n.T(info.Lang, key, nil) }
	modeIcon := "🔒"
	if strings.HasPrefix(info.AppMode, "development") {
		modeIcon = "🔧"
	}
	b := common.Banner{Micro: info.AppName, ColorSetting: info.ColorSetting, ForceColor: info.ForceColor, ForceEmoji: info.ForceEmoji}
	b.Groups = append(b.Groups,
		[]common.Line{{Plain: info.AppName + " · " + info.Version, Fancy: "🚀 " + info.AppName + " · 📦 " + info.Version}},
		[]common.Line{{Icon: modeIcon, Plain: label("cli.running_in_mode_label") + ": " + info.AppMode}},
	)
	var overlays []common.Line
	for _, item := range []struct{ icon, key, value string }{
		{"🧅", "cli.banner_onion_label", info.OnionAddress},
		{"🔗", "cli.banner_i2p_label", info.I2PAddress},
	} {
		if item.value != "" {
			overlays = append(overlays, common.Line{Icon: item.icon, Plain: label(item.key) + ": http://" + item.value})
		}
	}
	if info.SMTPAddress != "" {
		address := info.SMTPAddress
		if info.SMTPPort > 0 {
			address += ":" + strconv.Itoa(info.SMTPPort)
		}
		overlays = append(overlays, common.Line{Icon: "📧", Plain: label("cli.banner_smtp_label") + ": " + address})
	}
	if len(overlays) > 0 {
		b.Groups = append(b.Groups, overlays)
	}
	var tail []common.Line
	for _, address := range info.URLs {
		tail = append(tail, common.Line{Icon: "📡", Plain: label("cli.banner_listening_label") + " " + address})
	}
	tail = append(tail, common.Line{Icon: "✅", Plain: label("cli.banner_started_label") + " " + info.StartupDatetime})
	b.Groups = append(b.Groups, tail)
	if len(info.URLs) > 0 {
		b.MicroURL = info.URLs[0]
	}
	if info.SetupToken != "" {
		b.After = append(b.After, label("cli.banner_admin_token_label")+": "+info.SetupToken)
	}
	return b
}

func PrintServerStartupBanner(info ServerBannerInfo) error {
	return common.Print(serverBanner(info), nil)
}
