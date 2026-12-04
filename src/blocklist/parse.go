package blocklist

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

var fixedSafeRanges = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
	"169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16",
	"::/128", "::1/128", "fc00::/7", "fe80::/10",
}

func (m *Manager) parse(src Source, data []byte) (parsedList, error) {
	list := parsedList{status: Status{ID: src.ID, Type: src.Type}}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		line = trimEntryTail(line)
		if line == "" {
			continue
		}
		if src.Type == "ip" {
			prefix, err := parseSourceIPEntry(src.Format, line)
			if err != nil || (src.ID == FireholID && prefix.Addr().Is6()) || overlapsAny(prefix, m.trusted) {
				list.status.Skipped++
				continue
			}
			list.ipEntries = append(list.ipEntries, prefix)
			list.status.ValidEntries++
		} else {
			entry, ok := normalizeDomainEntry(line)
			if !ok {
				list.status.Skipped++
				continue
			}
			list.domains = append(list.domains, entry)
			list.status.ValidEntries++
		}
	}
	if err := scanner.Err(); err != nil {
		return list, err
	}
	if list.status.ValidEntries == 0 {
		return list, errors.New("blocklist contains no valid entries")
	}
	return list, nil
}

func parseSourceIPEntry(format, value string) (netip.Prefix, error) {
	if format == "" {
		format = FormatAuto
	}
	if format == FormatHosts {
		ip, err := netip.ParseAddr(value)
		if err != nil {
			return netip.Prefix{}, err
		}
		bits := 128
		if ip.Is4() {
			bits = 32
		}
		return canonicalPrefix(netip.PrefixFrom(ip, bits)), nil
	}
	return parsePrefix(value)
}

func trimEntryTail(line string) string {
	if index := strings.IndexAny(line, " \t\r\n#;"); index >= 0 {
		line = line[:index]
	}
	return strings.TrimSpace(line)
}

func parsePrefix(value string) (netip.Prefix, error) {
	if prefix, err := netip.ParsePrefix(value); err == nil {
		return canonicalPrefix(prefix), nil
	}
	ip, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	bits := 128
	if ip.Is4() {
		bits = 32
	}
	return canonicalPrefix(netip.PrefixFrom(ip, bits)), nil
}

func canonicalPrefix(prefix netip.Prefix) netip.Prefix {
	prefix = prefix.Masked()
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		return netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96).Masked()
	}
	return prefix
}

func overlapsAny(candidate netip.Prefix, ranges []netip.Prefix) bool {
	for _, trusted := range ranges {
		if candidate.Addr().Is4() != trusted.Addr().Is4() {
			continue
		}
		if candidate.Contains(trusted.Addr()) || trusted.Contains(candidate.Addr()) {
			return true
		}
	}
	return false
}

func normalizeDomainEntry(value string) (domainEntry, bool) {
	value = strings.TrimSpace(strings.ToLower(value))
	wildcard := strings.HasPrefix(value, "*.")
	if wildcard {
		value = strings.TrimPrefix(value, "*.")
	}
	host, ok := normalizeHost(value)
	if !ok {
		return domainEntry{}, false
	}
	if wildcard {
		publicSuffix, _ := publicsuffix.PublicSuffix(host)
		if publicSuffix == host {
			return domainEntry{}, false
		}
	}
	return domainEntry{name: host, wildcard: wildcard}, true
}

// NormalizeTarget extracts and canonicalizes a URL host, email domain, or bare hostname.
func NormalizeTarget(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	if at := strings.LastIndex(value, "@"); at >= 0 {
		value = value[at+1:]
	}
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		value = parsed.Host
		if parsed.User != nil {
			value = strings.TrimPrefix(value, parsed.User.String()+"@")
		}
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	} else if strings.Count(value, ":") == 1 {
		if host, _, ok := strings.Cut(value, ":"); ok {
			value = host
		}
	}
	value = strings.TrimSuffix(strings.Trim(value, "[]"), ".")
	if value == "" {
		return "", false
	}
	if _, err := netip.ParseAddr(value); err == nil {
		return "", false
	}
	return normalizeHost(value)
}

func normalizeHost(value string) (string, bool) {
	value = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if value == "" || strings.ContainsAny(value, "/\\:@[]") {
		return "", false
	}
	host, err := idna.Lookup.ToASCII(value)
	if err != nil || len(host) > 253 {
		return "", false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", false
			}
		}
	}
	return host, true
}

func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".blocklist-*-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace blocklist file: %w", err)
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}
