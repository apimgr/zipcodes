package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/apimgr/zipcodes/src/config"
	"github.com/apimgr/zipcodes/src/geoip"
	"github.com/apimgr/zipcodes/src/logging"
	"github.com/go-chi/chi/v5/middleware"
)

func accessLogMiddleware(next http.Handler) http.Handler {
	return accessLogMiddlewareWithConfig(next, configSnapshotForLogging)
}

func accessLogMiddlewareWithConfig(next http.Handler, currentConfig func() accessLogConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		wrapped := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			next.ServeHTTP(wrapped, r)
		}()
		status := wrapped.Status()
		if recovered != nil && status < http.StatusInternalServerError {
			status = http.StatusInternalServerError
		}
		if status >= 200 && status < 300 && isSuccessfulHealthProbe(r.Method, r.URL.Path) {
			return
		}
		elapsed := time.Since(started)
		cfg := currentConfig()
		format := cfg.Format
		requestID := middleware.GetReqID(r.Context())
		if !validRequestUUID(requestID) {
			requestID = resolveRequestID(r)
		}
		remoteIP := requestIP(r.RemoteAddr)
		path := r.URL.EscapedPath()
		query := redactSensitiveQuery(r.URL.RawQuery)
		referer := redactSensitiveURL(r.Referer())
		fullPath := path
		if query != "" {
			fullPath += "?" + query
		}
		switch format {
		case "json":
			line, err := json.Marshal(map[string]any{
				"ip": remoteIP, "time": time.Now().UTC().Format(time.RFC3339Nano),
				"method": r.Method, "path": fullPath, "status": status,
				"size": wrapped.BytesWritten(), "ua": r.UserAgent(), "request_id": requestID,
			})
			if err == nil {
				logging.Record("access", line)
			}
		case "apache_common":
			logging.Record("access", []byte(fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\"", remoteIP, time.Now().Format("02/Jan/2006:15:04:05 -0700"), escapeAccessQuoted(r.Method), escapeAccessQuoted(fullPath), escapeAccessQuoted(r.Proto), status, wrapped.BytesWritten(), requestID)))
		case "nginx":
			logging.Record("access", []byte(fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\" \"%s\" \"%s\"", remoteIP, time.Now().Format("02/Jan/2006:15:04:05 -0700"), escapeAccessQuoted(r.Method), escapeAccessQuoted(fullPath), escapeAccessQuoted(r.Proto), status, wrapped.BytesWritten(), escapeAccessQuoted(referer), escapeAccessQuoted(r.UserAgent()), requestID)))
		case "custom":
			line := cfg.Custom
			values := map[string]string{
				"{time}": time.Now().Format("15:04:05"), "{date}": time.Now().Format("2006-01-02"),
				"{datetime}": time.Now().Format(time.RFC3339), "{remote_ip}": remoteIP,
				"{method}": r.Method, "{path}": path, "{query}": query,
				"{status}": strconv.Itoa(status), "{bytes}": strconv.Itoa(wrapped.BytesWritten()),
				"{latency}": elapsed.String(), "{latency_ms}": strconv.FormatInt(elapsed.Milliseconds(), 10),
				"{user_agent}": r.UserAgent(), "{referer}": referer,
				"{request_id}": requestID, "{fqdn}": r.Host,
				"{protocol}": r.Proto,
			}
			if r.TLS != nil {
				values["{tls_version}"] = tlsVersionName(r.TLS.Version)
			}
			if strings.Contains(line, "{country}") || strings.Contains(line, "{asn}") {
				if location, lookupErr := geoip.LookupOrIP(remoteIP); lookupErr == nil && location != nil {
					values["{country}"] = location.CountryCode
					if location.ASN != 0 {
						values["{asn}"] = strconv.FormatUint(uint64(location.ASN), 10)
					}
				}
			}
			if _, ok := values["{country}"]; !ok {
				values["{country}"] = ""
			}
			if _, ok := values["{asn}"]; !ok {
				values["{asn}"] = ""
			}
			keys := make([]string, 0, len(values))
			for key := range values {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			replacements := make([]string, 0, len(values)*2)
			for _, key := range keys {
				replacements = append(replacements, key, values[key])
			}
			line = strings.NewReplacer(replacements...).Replace(line)
			if !strings.Contains(cfg.Custom, "{request_id}") {
				line += " request_id=" + requestID
			}
			logging.Record("access", []byte(line))
		default:
			logging.Record("access", []byte(fmt.Sprintf("%s - - [%s] \"%s %s %s\" %d %d \"%s\" \"%s\" \"%s\"", remoteIP, time.Now().Format("02/Jan/2006:15:04:05 -0700"), escapeAccessQuoted(r.Method), escapeAccessQuoted(fullPath), escapeAccessQuoted(r.Proto), status, wrapped.BytesWritten(), escapeAccessQuoted(referer), escapeAccessQuoted(r.UserAgent()), requestID)))
		}
		if service := protocolServiceForRequest(r); service != "" {
			line := fmt.Sprintf("%s access method=\"%s\" path=\"%s\" status=%d bytes=%d request_id=\"%s\"", service, escapeAccessQuoted(r.Method), escapeAccessQuoted(fullPath), status, wrapped.BytesWritten(), requestID)
			logging.Record("protocol."+service+".access", []byte(line))
			if status >= http.StatusBadRequest {
				logging.Record("protocol."+service+".error", []byte(fmt.Sprintf("%s request failed method=\"%s\" path=\"%s\" status=%d request_id=\"%s\"", service, escapeAccessQuoted(r.Method), escapeAccessQuoted(fullPath), status, requestID)))
			}
		}
		if status >= http.StatusInternalServerError {
			log.Printf("ERROR HTTP request failed request_id=%s method=%s path=%s status=%d", requestID, r.Method, fullPath, status)
		}
		if recovered != nil {
			panic(recovered)
		}
	})
}

func escapeAccessQuoted(value string) string {
	var escaped strings.Builder
	escaped.Grow(len(value))
	for _, char := range value {
		if unicode.IsControl(char) {
			escaped.WriteByte(' ')
			continue
		}
		switch char {
		case '\\':
			escaped.WriteString(`\\`)
		case '"':
			escaped.WriteString(`\"`)
		default:
			escaped.WriteRune(char)
		}
	}
	return escaped.String()
}

func isSuccessfulHealthProbe(method, path string) bool {
	if method != http.MethodGet {
		return false
	}
	if path == "/server/healthz" || path == "/api/healthz" || path == "/healthz" {
		return true
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	return len(parts) == 4 && parts[0] == "api" && parts[1] != "" && parts[2] == "server" && parts[3] == "healthz"
}

var sensitiveQueryNames = map[string]struct{}{
	"token": {}, "session": {}, "code": {}, "key": {}, "password": {}, "secret": {},
	"auth": {}, "pwd": {}, "api_key": {}, "apikey": {}, "access_token": {}, "refresh_token": {}, "security_id": {},
}

func redactSensitiveQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	parts := strings.Split(rawQuery, "&")
	for index, part := range parts {
		key, _, _ := strings.Cut(part, "=")
		decodedKey, err := url.QueryUnescape(key)
		if err != nil {
			decodedKey = key
		}
		name := strings.ToLower(decodedKey)
		_, sensitive := sensitiveQueryNames[name]
		if sensitive || strings.HasSuffix(name, "_token") {
			parts[index] = key + "=[redacted]"
		}
	}
	return strings.Join(parts, "&")
}

func redactSensitiveURL(value string) string {
	queryStart := strings.IndexByte(value, '?')
	if queryStart < 0 {
		return value
	}
	queryAndFragment := value[queryStart+1:]
	fragmentStart := strings.IndexByte(queryAndFragment, '#')
	if fragmentStart < 0 {
		return value[:queryStart+1] + redactSensitiveQuery(queryAndFragment)
	}
	return value[:queryStart+1] + redactSensitiveQuery(queryAndFragment[:fragmentStart]) + queryAndFragment[fragmentStart:]
}

func tlsVersionName(version uint16) string {
	switch version {
	case 0x0301:
		return "TLS1.0"
	case 0x0302:
		return "TLS1.1"
	case 0x0303:
		return "TLS1.2"
	case 0x0304:
		return "TLS1.3"
	default:
		return ""
	}
}

type accessLogConfig struct {
	Format string
	Custom string
}

func configSnapshotForLogging() accessLogConfig {
	cfg := config.Get()
	format := cfg.Server.Logs.Access.Format
	if format == "" {
		format = "apache"
	}
	return accessLogConfig{Format: format, Custom: cfg.Server.Logs.Defaults.Custom}
}
