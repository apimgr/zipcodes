package app

import (
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/mode"
	"github.com/apimgr/zipcodes/src/notifications"
	"github.com/apimgr/zipcodes/src/server/banner"
)

func printStartupBanner(ctx context.Context, cfg *config.ServerConfig, runConfig RunConfig, dataDir string, servers []*http.Server, tlsListeners []bool, torEnabled bool, torAddress, i2pAddress func() string, setupToken, displayHost string, smtpStatus notifications.Status) {
	startedAt := time.Now()
	if displayHost == "" {
		log.Printf("WARN public server hostname could not be resolved; startup banner omits listening URLs")
	}
	urls := startupURLs(displayHost, cfg.Server.BaseURL, servers, tlsListeners)
	onion, i2p := waitStartupOverlayAddresses(ctx, dataDir, torEnabled, cfg.Server.I2P.Enabled, torAddress, i2pAddress)
	lang := i18n.ResolveCLI(runConfig.Lang, cfg.Lang)
	var forceColor *bool
	if colorSetting := strings.TrimSpace(runConfig.Color); colorSetting != "" && !strings.EqualFold(colorSetting, "auto") {
		if value, err := config.ParseBool(colorSetting, false); err == nil {
			forceColor = &value
		}
	}
	smtpAddress, smtpPort := startupBannerSMTP(cfg, smtpStatus)
	var forceEmoji *bool
	outputColor := "auto"
	if cfg.Output != nil {
		outputColor = cfg.Output.Color
		if outputColor == "" {
			outputColor = "auto"
		}
		forceEmoji = cfg.Output.Emoji
	}
	info := banner.ServerBannerInfo{
		AppName: cfg.Server.Branding.Title, Version: runConfig.Version, AppMode: mode.GetAppModeString(),
		StartupDatetime: startupDateTime(lang, startedAt), URLs: urls, OnionAddress: onion, I2PAddress: i2p,
		SMTPAddress: smtpAddress,
		SMTPPort:    smtpPort, SetupToken: setupToken, ForceColor: forceColor, ForceEmoji: forceEmoji, ColorSetting: outputColor, Lang: lang,
	}
	if err := banner.PrintServerStartupBanner(info); err != nil {
		log.Printf("WARN startup banner could not be written: %v", err)
	}
}

func startupBannerSMTP(cfg *config.ServerConfig, status notifications.Status) (string, int) {
	if cfg == nil {
		return "", 0
	}
	configured := cfg.Server.Notifications.Email.SMTP
	if host := strings.TrimSpace(configured.Host); host != "" {
		return host, configured.Port
	}
	if status.Configured {
		return status.Host, status.Port
	}
	return "", configured.Port
}

func startupDateTime(lang string, instant time.Time) string {
	zone := strings.TrimSpace(os.Getenv("TZ"))
	if zone == "" {
		zone = "America/New_York"
	}
	return i18n.FormatTimeInZone(instant, lang, zone)
}

func startupURLs(fqdn, baseURL string, servers []*http.Server, tlsListeners []bool) []string {
	if fqdn == "" {
		return nil
	}
	base := strings.TrimSpace(baseURL)
	if base == "/" {
		base = ""
	}
	if base != "" && !strings.HasPrefix(base, "/") {
		base = "/" + base
	}
	addresses := make([]string, 0, len(servers))
	for index, server := range servers {
		if server == nil {
			continue
		}
		_, port, err := net.SplitHostPort(server.Addr)
		if err != nil {
			continue
		}
		parsed, err := strconv.Atoi(port)
		if err != nil || parsed < 1 || parsed > 65535 {
			continue
		}
		secure := parsed == 443 || index < len(tlsListeners) && tlsListeners[index]
		protocol := "http"
		if secure {
			protocol = "https"
		}
		host := fqdn
		if ip := net.ParseIP(fqdn); ip != nil && ip.To4() == nil {
			host = "[" + fqdn + "]"
		}
		portSuffix := ":" + port
		if protocol == "http" && parsed == 80 || protocol == "https" && parsed == 443 {
			portSuffix = ""
		}
		addresses = append(addresses, protocol+"://"+host+portSuffix+base)
	}
	return addresses
}

func resolveStartupFQDN(refreshInterfaceAddresses bool) string {
	if value := strings.TrimSpace(os.Getenv("DOMAIN")); value != "" {
		primary := strings.TrimSpace(strings.Split(value, ",")[0])
		if validStartupHost(primary) {
			return primary
		}
		log.Printf("WARN DOMAIN primary host is invalid; resolving startup hostname from the host system")
	}
	if hostname, err := os.Hostname(); err == nil && validStartupHost(hostname) {
		return hostname
	}
	if hostname := strings.TrimSpace(os.Getenv("HOSTNAME")); validStartupHost(hostname) {
		return hostname
	}
	if !refreshInterfaceAddresses {
		return ""
	}
	addresses := publicInterfaceAddresses()
	for _, address := range addresses {
		if address.To4() == nil {
			return address.String()
		}
	}
	for _, address := range addresses {
		if address.To4() != nil {
			return address.String()
		}
	}
	return ""
}

func validStartupHost(host string) bool {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if host == "" || strings.EqualFold(host, "localhost") || strings.ContainsAny(host, " /\\?#") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsMulticast()
	}
	if len(host) > 253 || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, char := range label {
			if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') && char != '-' {
				return false
			}
		}
	}
	return true
}

func publicInterfaceAddresses() []net.IP {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ipv6, ipv4 []net.IP
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, item := range addresses {
			var ip net.IP
			switch address := item.(type) {
			case *net.IPNet:
				ip = address.IP
			case *net.IPAddr:
				ip = address.IP
			}
			if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
				continue
			}
			if ip.To4() == nil {
				ipv6 = append(ipv6, ip)
			} else {
				ipv4 = append(ipv4, ip)
			}
		}
	}
	return append(ipv6, ipv4...)
}

func waitStartupOverlayAddresses(ctx context.Context, dataDir string, torEnabled, i2pEnabled bool, torAddress, i2pAddress func() string) (string, string) {
	if !torEnabled && !i2pEnabled {
		return "", ""
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var onion, i2p string
	read := func() {
		if torEnabled && torAddress != nil {
			onion = strings.TrimSpace(torAddress())
		}
		if torEnabled && onion == "" {
			onion = readOverlayAddress(filepath.Join(dataDir, "tor", "site", "hostname"), ".onion")
		}
		if i2pEnabled && i2pAddress != nil {
			i2p = strings.TrimSpace(i2pAddress())
		}
		if i2pEnabled && i2p == "" {
			i2p = readOverlayAddress(filepath.Join(dataDir, "i2p", "site", "hostname"), ".b32.i2p")
		}
	}
	read()
	for (torEnabled && onion == "") || (i2pEnabled && i2p == "") {
		select {
		case <-ctx.Done():
			return onion, i2p
		case <-deadline.C:
			return onion, i2p
		case <-ticker.C:
			read()
		}
	}
	return onion, i2p
}

func readOverlayAddress(path, suffix string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	address := strings.TrimSpace(string(data))
	if strings.HasSuffix(address, suffix) {
		return address
	}
	return ""
}
