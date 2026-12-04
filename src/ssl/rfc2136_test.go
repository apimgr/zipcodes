package ssl

import (
	"context"
	"encoding/base64"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
)

const (
	rfc2136TestFQDN   = "_acme-challenge.api.example.test."
	rfc2136TestKey    = "acme.example.test."
	rfc2136TestSecret = "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4"
)

func TestRFC2136InProcessSignedUnsignedAndAliases(t *testing.T) {
	t.Setenv("LEGO_DISABLE_CNAME_SUPPORT", "1")
	for _, test := range []struct {
		name   string
		prefix string
		signed bool
	}{
		{name: "signed DNSUPDATE spelling", prefix: "DNSUPDATE_", signed: true},
		{name: "unsigned DNSUPDATE spelling", prefix: "DNSUPDATE_"},
		{name: "signed RFC2136 spelling", prefix: "RFC2136_", signed: true},
		{name: "unsigned RFC2136 spelling", prefix: "RFC2136_"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, updates := startRFC2136Server(t, test.signed, rfc2136TestSecret)
			credentials := map[string]string{
				test.prefix + "NAMESERVER": server,
				test.prefix + "ZONES":      "example.test",
			}
			if test.signed {
				credentials[test.prefix+"TSIG_KEY"] = rfc2136TestKey
				credentials[test.prefix+"TSIG_SECRET"] = rfc2136TestSecret
				credentials[test.prefix+"TSIG_ALGORITHM"] = "hmac-sha256."
			}
			provider := rfc2136Provider(t, credentials)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := provider.Present(ctx, "api.example.test", "token", "test-key-authorization"); err != nil {
				t.Fatalf("insert challenge TXT: %v", err)
			}
			if err := provider.CleanUp(ctx, "api.example.test", "token", "test-key-authorization"); err != nil {
				t.Fatalf("remove challenge TXT: %v", err)
			}
			got := []dnsUpdateRecord{receiveDNSUpdate(t, updates), receiveDNSUpdate(t, updates)}
			if got[0].name != rfc2136TestFQDN || got[0].class != dns.ClassINET || got[0].rrType != dns.TypeTXT || got[0].value == "" {
				t.Fatalf("insert update = %+v", got[0])
			}
			if got[1].name != rfc2136TestFQDN || got[1].class != dns.ClassNONE || got[1].rrType != dns.TypeTXT || got[1].value != got[0].value {
				t.Fatalf("remove update = %+v", got[1])
			}
		})
	}
}

func TestRFC2136WrongKeyReturnsBADSIG(t *testing.T) {
	t.Setenv("LEGO_DISABLE_CNAME_SUPPORT", "1")
	server, _ := startRFC2136Server(t, true, rfc2136TestSecret)
	provider := rfc2136Provider(t, map[string]string{
		"DNSUPDATE_NAMESERVER":     server,
		"DNSUPDATE_ZONES":          "example.test",
		"DNSUPDATE_TSIG_KEY":       rfc2136TestKey,
		"DNSUPDATE_TSIG_SECRET":    base64.StdEncoding.EncodeToString([]byte("wrong secret material")),
		"DNSUPDATE_TSIG_ALGORITHM": "hmac-sha256.",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := provider.Present(ctx, "api.example.test", "token", "test-key-authorization")
	errorText := ""
	if err != nil {
		errorText = strings.ToUpper(err.Error())
	}
	if err == nil || !strings.Contains(errorText, "BADSIG") && !strings.Contains(errorText, "BAD SIGNATURE") {
		t.Fatalf("wrong TSIG key error = %v, want BADSIG", err)
	}
}

func TestRFC2136NameserverWithoutPortUsesPort53(t *testing.T) {
	t.Setenv("LEGO_DISABLE_CNAME_SUPPORT", "1")
	server, updates := startRFC2136ServerAtPort53(t)
	host, _, err := net.SplitHostPort(server)
	if err != nil {
		t.Fatal(err)
	}
	provider := rfc2136Provider(t, map[string]string{
		"DNSUPDATE_NAMESERVER": host,
		"DNSUPDATE_ZONES":      "example.test",
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := provider.Present(ctx, "api.example.test", "token", "test-key-authorization"); err != nil {
		t.Fatalf("insert via default port: %v", err)
	}
	if update := receiveDNSUpdate(t, updates); update.port != "53" {
		t.Fatalf("update destination port = %s, want 53", update.port)
	}
}

type dnsUpdateRecord struct {
	name   string
	class  uint16
	rrType uint16
	port   string
	value  string
}

func startRFC2136Server(t *testing.T, signed bool, secret string) (string, <-chan dnsUpdateRecord) {
	t.Helper()
	packetConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serveRFC2136(t, packetConn, signed, secret)
}

func startRFC2136ServerAtPort53(t *testing.T) (string, <-chan dnsUpdateRecord) {
	t.Helper()
	packetConn, err := net.ListenPacket("udp", "127.0.0.1:53")
	if err != nil {
		t.Fatalf("bind in-process DNS server to port 53: %v", err)
	}
	return serveRFC2136(t, packetConn, false, "")
}

func serveRFC2136(t *testing.T, packetConn net.PacketConn, signed bool, secret string) (string, <-chan dnsUpdateRecord) {
	t.Helper()
	updates := make(chan dnsUpdateRecord, 8)
	go func() {
		buffer := make([]byte, 65535)
		for {
			size, remote, err := packetConn.ReadFrom(buffer)
			if err != nil {
				return
			}
			request := new(dns.Msg)
			if err := request.Unpack(buffer[:size]); err != nil {
				t.Logf("decode RFC2136 request: %v", err)
				continue
			}
			response := new(dns.Msg)
			response.SetReply(request)
			response.Extra = nil
			requestMAC := ""
			badSignature := false
			if signed {
				requestTSIG := request.IsTsig()
				if requestTSIG == nil || dns.TsigVerify(buffer[:size], secret, "", false) != nil {
					response.Rcode = dns.RcodeBadSig
					badSignature = true
				} else {
					requestMAC = requestTSIG.MAC
				}
			}
			if response.Rcode == dns.RcodeSuccess && request.Opcode == dns.OpcodeUpdate {
				for _, rr := range request.Ns {
					header := rr.Header()
					value := ""
					if txt, ok := rr.(*dns.TXT); ok && len(txt.Txt) > 0 {
						value = txt.Txt[0]
					}
					if header.Class == dns.ClassINET || header.Class == dns.ClassNONE {
						updates <- dnsUpdateRecord{name: header.Name, class: header.Class, rrType: header.Rrtype, port: strconv.Itoa(packetConn.LocalAddr().(*net.UDPAddr).Port), value: value}
					}
				}
			}
			var answer []byte
			if signed && badSignature {
				requestTSIG := request.IsTsig()
				if requestTSIG != nil {
					response.SetEdns0(4096, false)
					response.SetTsig(requestTSIG.Hdr.Name, requestTSIG.Algorithm, 300, time.Now().Unix())
					response.IsTsig().Error = dns.RcodeBadSig
				}
				answer, err = response.Pack()
			} else if signed {
				requestTSIG := request.IsTsig()
				response.SetTsig(requestTSIG.Hdr.Name, requestTSIG.Algorithm, 300, time.Now().Unix())
				answer, _, err = dns.TsigGenerate(response, secret, requestMAC, false)
			} else {
				answer, err = response.Pack()
			}
			if err == nil {
				if _, err := packetConn.WriteTo(answer, remote); err != nil {
					t.Logf("write RFC2136 response: %v", err)
				}
			} else {
				t.Logf("encode RFC2136 response: %v", err)
			}
		}
	}()
	t.Cleanup(func() { _ = packetConn.Close() })
	return packetConn.LocalAddr().String(), updates
}

func receiveDNSUpdate(t *testing.T, updates <-chan dnsUpdateRecord) dnsUpdateRecord {
	t.Helper()
	select {
	case update := <-updates:
		return update
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for RFC2136 update")
		return dnsUpdateRecord{}
	}
}

func rfc2136Provider(t *testing.T, credentials map[string]string) interface {
	Present(context.Context, string, string, string) error
	CleanUp(context.Context, string, string, string) error
} {
	t.Helper()
	manager := NewManager(Config{
		CertPath: t.TempDir(),
		LetsEncrypt: LetsEncryptConfig{
			Enabled: true, Challenge: "dns-01", DNSProvider: "rfc2136", DNSCredentials: credentials,
			EncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
			PersistCreds:  func(map[string]string) error { return nil },
		},
	})
	provider, err := manager.newDNSProvider()
	if err != nil {
		t.Fatal(err)
	}
	challengeProvider, ok := provider.(interface {
		Present(context.Context, string, string, string) error
		CleanUp(context.Context, string, string, string) error
	})
	if !ok {
		t.Fatalf("unexpected RFC2136 provider type %T", provider)
	}
	return challengeProvider
}
