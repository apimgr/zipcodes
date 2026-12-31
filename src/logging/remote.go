package logging

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// RemoteConfig controls asynchronous log delivery. Zero values disable both
// sinks and use bounded package defaults for enabled sinks.
type RemoteConfig struct {
	QueueCapacity   int
	ShutdownTimeout time.Duration
	Secrets         []string
	OnDrop          func(sink, kind string, count uint64)
	Loki            LokiConfig
	Syslog          SyslogConfig
}

// LokiConfig configures the Loki JSON push API.
type LokiConfig struct {
	Enabled        bool
	IncludeDebug   bool
	PushURL        string
	TenantID       string
	Environment    string
	AuthType       string
	BearerToken    string
	Username       string
	Password       string
	Labels         map[string]string
	BatchSize      int
	QueueCapacity  int
	FlushInterval  time.Duration
	RequestTimeout time.Duration
}

// SyslogConfig configures an RFC 5424 remote syslog destination.
type SyslogConfig struct {
	Enabled        bool
	ForwardDebug   bool
	Address        string
	Transport      string
	AppName        string
	Facility       string
	QueueCapacity  int
	RequestTimeout time.Duration
	TLS            SyslogTLSConfig
}

// SyslogTLSConfig contains already-resolved paths supplied by the caller.
type SyslogTLSConfig struct {
	VerifyPeer     bool
	VerifyPeerSet  bool
	CAFile         string
	ClientCertFile string
	ClientKeyFile  string
}

// LokiDeliveryStatus is a redacted, read-only summary of Loki delivery.
type LokiDeliveryStatus struct {
	Enabled         bool    `json:"enabled"`
	State           string  `json:"state"`
	QueueDepth      int     `json:"queue_depth"`
	LastSuccessAt   *string `json:"last_success_at"`
	LastFailureCode *string `json:"last_failure_code"`
}

type remoteEvent struct {
	kind  string
	line  string
	level string
	at    time.Time
}

func boundedShutdownTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return 5 * time.Second
	}
	if timeout > 30*time.Second {
		return 30 * time.Second
	}
	return timeout
}

type remoteSink interface {
	name() string
	includeDebug() bool
	enqueue(remoteEvent) bool
	close(time.Duration)
	dropped() uint64
}

func (m *Manager) configureRemote(cfg RemoteConfig) {
	for _, secret := range []string{cfg.Loki.TenantID, cfg.Loki.BearerToken, cfg.Loki.Username, cfg.Loki.Password} {
		if secret != "" {
			m.remoteSecrets = append(m.remoteSecrets, secret)
		}
	}
	if cfg.Loki.Enabled {
		sink, err := newLokiSink(cfg.Loki, cfg, m)
		if err != nil {
			status := LokiDeliveryStatus{Enabled: true, State: "error", LastFailureCode: stringPointer("invalid_config")}
			m.remoteLokiStatusValue = &status
			m.remoteLocalWarning("Loki delivery disabled: " + err.Error())
		} else {
			m.remote = append(m.remote, sink)
		}
	}
	if cfg.Syslog.Enabled {
		sink, err := newSyslogSink(cfg.Syslog, cfg, m)
		if err != nil {
			m.remoteLocalWarning("syslog delivery disabled: " + err.Error())
		} else {
			m.remote = append(m.remote, sink)
		}
	}
}

func (m *Manager) enqueueRemoteLocked(kind, line, level string) {
	if len(m.remote) == 0 || !remoteKindEnabled(kind, true) {
		return
	}
	line = redactRemoteLine(asciiText(controls.ReplaceAllString(flattenLine(line), "")), m.remoteSecrets)
	event := remoteEvent{kind: kind, line: line, level: normalizeRemoteLevel(level), at: time.Now().UTC()}
	for _, sink := range m.remote {
		if strings.EqualFold(kind, "debug") && !sink.includeDebug() {
			continue
		}
		sink.enqueue(event)
	}
}

func remoteKindEnabled(kind string, includeDebug bool) bool {
	switch strings.ToLower(kind) {
	case "access", "server", "error", "audit", "security":
		return true
	case "debug":
		return includeDebug
	default:
		return false
	}
}

func normalizeRemoteLevel(level string) string {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "FATAL", "ERROR", "CRITICAL", "ALERT", "EMERGENCY":
		return "ERROR"
	case "WARN", "WARNING", "NOTICE":
		return "WARN"
	case "DEBUG", "TRACE":
		return "DEBUG"
	default:
		return "INFO"
	}
}

func (m *Manager) remoteLocalWarning(message string) {
	if m == nil || m.console == nil {
		return
	}
	message = "WARN " + asciiText(controls.ReplaceAllString(message, "")) + "\n"
	if m.remoteWarnings != nil {
		select {
		case m.remoteWarnings <- message:
		default:
		}
		return
	}
	m.remoteWarningMu.Lock()
	defer m.remoteWarningMu.Unlock()
	_, _ = io.WriteString(m.console, message)
}

func (m *Manager) startRemoteWarningWorker() {
	m.remoteWarnings = make(chan string, 16)
	m.remoteWarningsStop = make(chan struct{})
	m.remoteWarningsDone = make(chan struct{})
	go func() {
		defer close(m.remoteWarningsDone)
		for {
			select {
			case message := <-m.remoteWarnings:
				m.remoteWarningMu.Lock()
				_, _ = io.WriteString(m.console, message)
				m.remoteWarningMu.Unlock()
			case <-m.remoteWarningsStop:
				for {
					select {
					case message := <-m.remoteWarnings:
						m.remoteWarningMu.Lock()
						_, _ = io.WriteString(m.console, message)
						m.remoteWarningMu.Unlock()
					default:
						return
					}
				}
			}
		}
	}()
}

func (m *Manager) remoteDropWarning(sink string) {
	now := time.Now()
	m.remoteWarningMu.Lock()
	last := m.remoteWarningAt[sink]
	if now.Sub(last) < time.Minute {
		m.remoteWarningMu.Unlock()
		return
	}
	m.remoteWarningAt[sink] = now
	m.remoteWarningMu.Unlock()
	m.remoteLocalWarning("remote " + sink + " queue full; newest event dropped")
}

func (m *Manager) remoteDeliveryWarning(sink string, err error) {
	if err == nil {
		return
	}
	now := time.Now()
	m.remoteWarningMu.Lock()
	last := m.remoteWarningAt[sink+"-delivery"]
	if now.Sub(last) < time.Minute {
		m.remoteWarningMu.Unlock()
		return
	}
	m.remoteWarningAt[sink+"-delivery"] = now
	m.remoteWarningMu.Unlock()
	m.remoteLocalWarning("remote " + sink + " delivery failed: " + redactRemoteLine(err.Error(), m.remoteSecrets))
}

// RemoteDroppedEvents returns a snapshot of asynchronous sink queue drops.
func (m *Manager) RemoteDroppedEvents() map[string]uint64 {
	result := make(map[string]uint64, len(m.remote))
	for _, sink := range m.remote {
		result[sink.name()] = sink.dropped()
	}
	return result
}

// RemoteLokiStatus returns the current delivery summary without log content or
// destination credentials.
func RemoteLokiStatus() LokiDeliveryStatus {
	defaultManagerMu.RLock()
	manager := defaultManager
	defaultManagerMu.RUnlock()
	if manager == nil {
		return LokiDeliveryStatus{State: "disabled"}
	}
	return manager.remoteLokiStatus()
}

func (m *Manager) remoteLokiStatus() LokiDeliveryStatus {
	for _, sink := range m.remote {
		loki, ok := sink.(*lokiSink)
		if !ok {
			continue
		}
		loki.statusMu.RLock()
		status := loki.status
		loki.statusMu.RUnlock()
		status.QueueDepth = int(loki.pending.Load())
		return status
	}
	if m.remoteLokiStatusValue != nil {
		return *m.remoteLokiStatusValue
	}
	return LokiDeliveryStatus{State: "disabled"}
}

type queuedSink struct {
	nameValue string
	debug     bool
	queue     chan remoteEvent
	pending   atomic.Int64
	stop      chan struct{}
	done      chan struct{}
	notify    chan struct{}
	drops     atomic.Uint64
	onDrop    func(string, string, uint64)
	dropMu    sync.Mutex
	dropKinds map[string]uint64
	manager   *Manager
	closeOnce sync.Once
}

func newQueuedSink(name string, capacity int, manager *Manager, onDrop func(string, string, uint64)) *queuedSink {
	if capacity <= 0 {
		capacity = 10000
	} else if capacity > 100000 {
		capacity = 100000
	}
	sink := &queuedSink{nameValue: name, queue: make(chan remoteEvent, capacity), stop: make(chan struct{}), done: make(chan struct{}), notify: make(chan struct{}, 1), manager: manager, onDrop: onDrop, dropKinds: make(map[string]uint64)}
	if onDrop != nil {
		go func() {
			for {
				select {
				case <-sink.notify:
					sink.flushDropNotifications()
				case <-sink.stop:
					sink.flushDropNotifications()
					return
				}
			}
		}()
	}
	return sink
}

func (s *queuedSink) flushDropNotifications() {
	s.dropMu.Lock()
	pending := s.dropKinds
	s.dropKinds = make(map[string]uint64)
	s.dropMu.Unlock()
	for kind, count := range pending {
		if count > 0 {
			s.onDrop(s.nameValue, kind, count)
		}
	}
}

func (s *queuedSink) name() string { return s.nameValue }

func (s *queuedSink) includeDebug() bool { return s.debug }

func (s *queuedSink) enqueue(event remoteEvent) bool {
	select {
	case <-s.stop:
		return false
	default:
	}
	s.pending.Add(1)
	select {
	case s.queue <- event:
		return true
	default:
		s.pending.Add(-1)
		s.drops.Add(1)
		if s.onDrop != nil {
			s.dropMu.Lock()
			s.dropKinds[event.kind]++
			s.dropMu.Unlock()
			select {
			case s.notify <- struct{}{}:
			default:
			}
		}
		s.manager.remoteDropWarning(s.nameValue)
		return false
	}
}

func (s *queuedSink) close(timeout time.Duration) {
	s.closeOnce.Do(func() { close(s.stop) })
	if timeout <= 0 {
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-s.done:
	case <-timer.C:
	}
}

func (s *queuedSink) dropped() uint64 { return s.drops.Load() }

func (s *queuedSink) run(send func(remoteEvent) error, retryCount int, retryBase time.Duration) {
	defer close(s.done)
	for {
		select {
		case event := <-s.queue:
			if err := retryRemote(retryCount, retryBase, func() error { return send(event) }); err != nil {
				s.manager.remoteDeliveryWarning(s.nameValue, err)
			}
			s.pending.Add(-1)
		case <-s.stop:
			for {
				select {
				case event := <-s.queue:
					if err := retryRemote(retryCount, retryBase, func() error { return send(event) }); err != nil {
						s.manager.remoteDeliveryWarning(s.nameValue, err)
					}
					s.pending.Add(-1)
				default:
					return
				}
			}
		}
	}
}

type lokiSink struct {
	*queuedSink
	config   LokiConfig
	client   *http.Client
	url      string
	labels   map[string]string
	flush    time.Duration
	batch    int
	statusMu sync.RWMutex
	status   LokiDeliveryStatus
}

type lokiPush struct {
	Streams []lokiStream `json:"streams"`
}

type lokiStream struct {
	Stream map[string]string `json:"stream"`
	Values [][2]string       `json:"values"`
}

// ValidateLokiPushURL checks the required push endpoint and permits cleartext
// HTTP only for loopback or private-network destinations.
func ValidateLokiPushURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || !strings.HasSuffix(parsed.Path, "/loki/api/v1/push") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("invalid Loki push URL")
	}
	if parsed.Scheme == "http" && !privateNetworkHost(parsed.Hostname()) {
		return errors.New("loki HTTP is allowed only for loopback or private-network hosts")
	}
	return nil
}

func privateNetworkHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return false
	}
	for _, address := range addresses {
		if !address.IP.IsLoopback() && !address.IP.IsPrivate() {
			return false
		}
	}
	return true
}

func privateNetworkDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := &net.Dialer{}
	connection, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	remote, ok := connection.RemoteAddr().(*net.TCPAddr)
	if !ok || (!remote.IP.IsLoopback() && !remote.IP.IsPrivate()) {
		_ = connection.Close()
		return nil, errors.New("loki HTTP resolved to a non-private address")
	}
	return connection, nil
}

func newLokiSink(cfg LokiConfig, remote RemoteConfig, manager *Manager) (*lokiSink, error) {
	parsed, err := url.Parse(strings.TrimSpace(cfg.PushURL))
	if err != nil || parsed == nil || ValidateLokiPushURL(cfg.PushURL) != nil {
		return nil, errors.New("invalid Loki push URL")
	}
	mode := strings.ToLower(strings.TrimSpace(cfg.AuthType))
	switch mode {
	case "", "none":
		if cfg.BearerToken != "" || cfg.Username != "" || cfg.Password != "" {
			return nil, errors.New("loki credentials require bearer or basic auth")
		}
	case "bearer":
		if strings.TrimSpace(cfg.BearerToken) == "" || cfg.Username != "" || cfg.Password != "" {
			return nil, errors.New("invalid Loki bearer auth configuration")
		}
	case "basic":
		if cfg.Username == "" || cfg.Password == "" || cfg.BearerToken != "" {
			return nil, errors.New("invalid Loki basic auth configuration")
		}
	default:
		return nil, errors.New("unsupported Loki auth type")
	}
	labels := map[string]string{}
	secrets := append([]string(nil), remote.Secrets...)
	secrets = append(secrets, cfg.TenantID, cfg.BearerToken, cfg.Username, cfg.Password)
	for key, value := range cfg.Labels {
		if !validLabelName(key) || strings.TrimSpace(value) == "" || len(value) > 128 || strings.ContainsAny(value, "{}") || hasLabelSensitiveWord(key) || hasLabelSensitiveValue(value) || net.ParseIP(value) != nil || strings.Contains(value, "/") || redactRemoteLine(value, secrets) != value {
			return nil, fmt.Errorf("invalid or high-cardinality Loki label %q", key)
		}
		labels[key] = value
	}
	if labels["service"] == "" {
		labels["service"] = "zipcodes"
	}
	if environment := strings.TrimSpace(cfg.Environment); environment != "" {
		if len(environment) > 128 || strings.ContainsAny(environment, "{}") || hasLabelSensitiveValue(environment) || net.ParseIP(environment) != nil || strings.Contains(environment, "/") || redactRemoteLine(environment, secrets) != environment {
			return nil, errors.New("invalid or high-cardinality Loki environment label")
		}
		labels["environment"] = environment
	}
	queueCapacity := cfg.QueueCapacity
	if queueCapacity <= 0 {
		queueCapacity = remote.QueueCapacity
	}
	base := newQueuedSink("loki", queueCapacity, manager, remote.OnDrop)
	base.debug = cfg.IncludeDebug
	requestTimeout := cfg.RequestTimeout
	if requestTimeout <= 0 {
		requestTimeout = 10 * time.Second
	} else if requestTimeout > 30*time.Second {
		requestTimeout = 30 * time.Second
	}
	batch := cfg.BatchSize
	if batch <= 0 || batch > 10000 {
		batch = 1000
	}
	flush := cfg.FlushInterval
	if flush <= 0 || flush > time.Minute {
		flush = time.Second
	}
	transport := &http.Transport{}
	if parsed.Scheme == "http" {
		transport.DialContext = privateNetworkDialContext
	}
	client := &http.Client{Timeout: requestTimeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	sink := &lokiSink{queuedSink: base, config: cfg, client: client, url: parsed.String(), labels: labels, flush: flush, batch: batch, status: LokiDeliveryStatus{Enabled: true, State: "idle"}}
	go sink.runBatches()
	return sink, nil
}

func (s *lokiSink) runBatches() {
	defer close(s.done)
	timer := time.NewTimer(s.flush)
	defer timer.Stop()
	batch := make([]remoteEvent, 0, s.batch)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		pending := len(batch)
		s.setLokiState("sending", "")
		if err := retryRemote(4, 150*time.Millisecond, func() error { return s.sendBatch(batch) }); err != nil {
			s.setLokiState("error", lokiFailureCode(err))
			s.manager.remoteDeliveryWarning(s.nameValue, err)
		} else {
			s.setLokiSuccess(time.Now().UTC())
		}
		batch = batch[:0]
		s.pending.Add(-int64(pending))
	}
	for {
		select {
		case event := <-s.queue:
			batch = append(batch, event)
			if len(batch) >= s.batch {
				flush()
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(s.flush)
			}
		case <-timer.C:
			flush()
			timer.Reset(s.flush)
		case <-s.stop:
			for {
				select {
				case event := <-s.queue:
					batch = append(batch, event)
					if len(batch) >= s.batch {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

func (s *lokiSink) setLokiState(state, failureCode string) {
	s.statusMu.Lock()
	s.status.State = state
	if failureCode != "" {
		s.status.LastFailureCode = stringPointer(failureCode)
	}
	s.statusMu.Unlock()
}

func (s *lokiSink) setLokiSuccess(at time.Time) {
	s.statusMu.Lock()
	s.status.State = "idle"
	s.status.LastSuccessAt = stringPointer(at.Format(time.RFC3339Nano))
	s.statusMu.Unlock()
}

func stringPointer(value string) *string { return &value }

func lokiFailureCode(err error) string {
	var transient transientRemoteError
	if errors.As(err, &transient) && transient.status != 0 {
		switch {
		case transient.status == http.StatusTooManyRequests:
			return "http_429"
		case transient.status >= 500:
			return "http_5xx"
		default:
			return "http_timeout"
		}
	}
	var response remoteHTTPError
	if errors.As(err, &response) {
		if response.status >= 400 && response.status < 500 {
			return "http_4xx"
		}
		if response.status >= 500 {
			return "http_5xx"
		}
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return "timeout"
	}
	return "transport_error"
}

func (s *lokiSink) sendBatch(events []remoteEvent) error {
	streams := make(map[string]*lokiStream)
	for _, event := range events {
		labels := cloneLabels(s.labels)
		labels["level"] = strings.ToLower(event.level)
		labels["kind"] = event.kind
		key, _ := json.Marshal(labels)
		stream := streams[string(key)]
		if stream == nil {
			stream = &lokiStream{Stream: labels}
			streams[string(key)] = stream
		}
		stream.Values = append(stream.Values, [2]string{strconv.FormatInt(event.at.UnixNano(), 10), event.line})
	}
	keys := make([]string, 0, len(streams))
	for key := range streams {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	push := lokiPush{Streams: make([]lokiStream, 0, len(keys))}
	for _, key := range keys {
		push.Streams = append(push.Streams, *streams[key])
	}
	body, err := json.Marshal(push)
	if err != nil {
		return fmt.Errorf("encode Loki batch: %w", err)
	}
	request, err := http.NewRequest(http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create Loki request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if s.config.TenantID != "" {
		request.Header.Set("X-Scope-OrgID", s.config.TenantID)
	}
	switch strings.ToLower(strings.TrimSpace(s.config.AuthType)) {
	case "bearer":
		request.Header.Set("Authorization", "Bearer "+s.config.BearerToken)
	case "basic":
		request.SetBasicAuth(s.config.Username, s.config.Password)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return transientRemoteError{cause: err}
	}
	_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	closeErr := response.Body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return transientRemoteError{cause: err}
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	if response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusRequestTimeout || response.StatusCode >= 500 {
		return transientRemoteError{status: response.StatusCode}
	}
	return remoteHTTPError{status: response.StatusCode}
}

type syslogSink struct {
	*queuedSink
	config    SyslogConfig
	transport string
	address   string
	unixSocket bool
	appName   string
	facility  int
	tlsConfig *tls.Config
}

func newSyslogSink(cfg SyslogConfig, remote RemoteConfig, manager *Manager) (*syslogSink, error) {
	transport := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if transport == "" {
		transport = "udp"
	}
	if transport != "udp" && transport != "tcp" && transport != "tls" {
		return nil, errors.New("unsupported syslog transport")
	}
	address := strings.TrimSpace(cfg.Address)
	if address == "" {
		return nil, errors.New("syslog address is required")
	}
	unixSocket := strings.HasPrefix(address, "/")
	var host string
	if unixSocket {
		if transport == "tls" || !validUnixSyslogPath(address) {
			return nil, errors.New("invalid syslog Unix socket address")
		}
	} else {
		if _, _, err := net.SplitHostPort(address); err != nil {
			host = strings.Trim(address, "[]")
			port := "514"
			if transport == "tls" {
				port = "6514"
			}
			address = net.JoinHostPort(host, port)
		}
		parsedHost, port, err := net.SplitHostPort(address)
		host = parsedHost
		if err != nil || host == "" {
			return nil, errors.New("invalid syslog address")
		}
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return nil, errors.New("invalid syslog port")
		}
	}
	facility, ok := syslogFacility(strings.ToLower(strings.TrimSpace(cfg.Facility)))
	if !ok {
		return nil, errors.New("invalid syslog facility")
	}
	appName := cfg.AppName
	if appName == "" {
		appName = "zipcodes"
	}
	if len(appName) > 48 || !validSyslogToken(appName) {
		return nil, errors.New("invalid syslog app name")
	}
	var tlsConfig *tls.Config
	if transport == "tls" {
		verify := true
		if cfg.TLS.VerifyPeerSet {
			verify = cfg.TLS.VerifyPeer
		}
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, InsecureSkipVerify: !verify} // #nosec G402 -- opt-out is explicit configuration.
		if verify && cfg.TLS.CAFile != "" {
			pem, readErr := os.ReadFile(filepath.Clean(cfg.TLS.CAFile))
			if readErr != nil {
				return nil, fmt.Errorf("read syslog custom CA: %w", readErr)
			}
			pool, poolErr := x509.SystemCertPool()
			if poolErr != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("syslog custom CA contains no certificates")
			}
			tlsConfig.RootCAs = pool
		}
		if cfg.TLS.ClientCertFile != "" || cfg.TLS.ClientKeyFile != "" {
			if cfg.TLS.ClientCertFile == "" || cfg.TLS.ClientKeyFile == "" {
				return nil, errors.New("syslog mutual TLS requires both client certificate and key")
			}
			certificate, loadErr := tls.LoadX509KeyPair(filepath.Clean(cfg.TLS.ClientCertFile), filepath.Clean(cfg.TLS.ClientKeyFile))
			if loadErr != nil {
				return nil, fmt.Errorf("load syslog client certificate: %w", loadErr)
			}
			tlsConfig.Certificates = []tls.Certificate{certificate}
		}
	}
	capacity := cfg.QueueCapacity
	if capacity <= 0 {
		capacity = remote.QueueCapacity
	}
	base := newQueuedSink("syslog", capacity, manager, remote.OnDrop)
	base.debug = cfg.ForwardDebug
	sink := &syslogSink{queuedSink: base, config: cfg, transport: transport, address: address, unixSocket: unixSocket, appName: appName, facility: facility, tlsConfig: tlsConfig}
	go base.run(sink.send, 4, 150*time.Millisecond)
	return sink, nil
}

func (s *syslogSink) send(event remoteEvent) (sendErr error) {
	message := formatRFC5424(s.facility, event, s.appName)
	timeout := s.config.RequestTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	} else if timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	dialer := net.Dialer{Timeout: timeout}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var connection net.Conn
	var err error
	switch s.transport {
	case "udp":
		network := "udp"
		if s.unixSocket {
			network = "unixgram"
		}
		connection, err = dialer.DialContext(ctx, network, s.address)
	case "tcp":
		network := "tcp"
		if s.unixSocket {
			network = "unix"
		}
		connection, err = dialer.DialContext(ctx, network, s.address)
	case "tls":
		connection, err = tls.DialWithDialer(&dialer, "tcp", s.address, s.tlsConfig)
	}
	if err != nil {
		return transientRemoteError{cause: err}
	}
	defer func() {
		if closeErr := connection.Close(); closeErr != nil && sendErr == nil {
			sendErr = transientRemoteError{cause: closeErr}
		}
	}()
	if err := connection.SetDeadline(time.Now().Add(timeout)); err != nil {
		return fmt.Errorf("set syslog deadline: %w", err)
	}
	if s.transport == "tcp" || s.transport == "tls" {
		message = strconv.Itoa(len(message)) + " " + message
	}
	if _, err := io.WriteString(connection, message); err != nil {
		return transientRemoteError{cause: err}
	}
	return nil
}

func validUnixSyslogPath(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	for _, character := range path {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}
	return true
}

type transientRemoteError struct {
	status int
	cause  error
}

type remoteHTTPError struct {
	status int
}

func (e remoteHTTPError) Error() string {
	return fmt.Sprintf("remote sink rejected request with HTTP status %d", e.status)
}

func (e transientRemoteError) Error() string {
	if e.status != 0 {
		return fmt.Sprintf("remote sink returned transient HTTP status %d", e.status)
	}
	return fmt.Sprintf("remote sink transport failed: %v", e.cause)
}

func retryRemote(attempts int, base time.Duration, send func() error) error {
	if attempts < 1 {
		attempts = 1
	}
	wait := base
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		err = send()
		if err == nil {
			return nil
		}
		var transient transientRemoteError
		if !errors.As(err, &transient) {
			return err
		}
		if attempt+1 < attempts {
			time.Sleep(wait)
			wait *= 2
			if wait > 2*time.Second {
				wait = 2 * time.Second
			}
		}
	}
	return err
}

func formatRFC5424(facility int, event remoteEvent, appName string) string {
	severity := 6
	switch strings.ToUpper(event.level) {
	case "FATAL", "ERROR":
		severity = 3
	case "WARN", "WARNING":
		severity = 4
	case "INFO":
		severity = 6
	case "DEBUG", "TRACE":
		severity = 7
	}
	if event.kind == "security" && severity > 4 {
		severity = 4
	}
	priority := facility*8 + severity
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "-"
	}
	messageID := strings.ToUpper(event.kind)
	if !validSyslogToken(messageID) {
		messageID = "APP"
	}
	return fmt.Sprintf("<%d>1 %s %s %s %d %s - %s", priority, event.at.UTC().Format(time.RFC3339Nano), syslogToken(hostname), appName, os.Getpid(), messageID, escapeSyslogMessage(event.line))
}

func escapeSyslogMessage(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return controls.ReplaceAllString(value, " ")
}

func syslogToken(value string) string {
	if value == "" || !validSyslogToken(value) {
		return "-"
	}
	return value
}

func validSyslogToken(value string) bool {
	for _, r := range value {
		if r < 33 || r > 126 || strings.ContainsRune("\"[]", r) {
			return false
		}
	}
	return value != ""
}

func syslogFacility(value string) (int, bool) {
	values := map[string]int{"kern": 0, "user": 1, "mail": 2, "daemon": 3, "auth": 4, "syslog": 5, "lpr": 6, "news": 7, "uucp": 8, "clock": 9, "cron": 9, "authpriv": 10, "ftp": 11, "ntp": 12, "audit": 13, "alert": 14, "clock2": 15, "local0": 16, "local1": 17, "local2": 18, "local3": 19, "local4": 20, "local5": 21, "local6": 22, "local7": 23}
	if value == "" {
		value = "user"
	}
	n, ok := values[value]
	return n, ok
}

func validLabelName(value string) bool {
	if value == "" {
		return false
	}
	if !validLabelStart(value[0]) {
		return false
	}
	for _, r := range value[1:] {
		if !validLabelCharacter(r) {
			return false
		}
	}
	return true
}

func validLabelStart(value byte) bool {
	return value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value == '_'
}

func validLabelCharacter(value rune) bool {
	return value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '_'
}

func hasLabelSensitiveWord(value string) bool {
	value = strings.ToLower(value)
	for _, word := range []string{"request", "user", "ip", "path", "token", "session", "address", "url", "host"} {
		if strings.Contains(value, word) {
			return true
		}
	}
	return false
}

func hasLabelSensitiveValue(value string) bool {
	value = strings.ToLower(value)
	return strings.Contains(value, "${") || strings.Contains(value, "{{") || strings.Contains(value, "request_id") || strings.Contains(value, "user_id")
}

func cloneLabels(labels map[string]string) map[string]string {
	result := make(map[string]string, len(labels)+2)
	for key, value := range labels {
		result[key] = value
	}
	return result
}

func redactRemoteLine(line string, secrets []string) string {
	ordered := append([]string(nil), secrets...)
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	for _, secret := range ordered {
		if secret != "" {
			line = strings.ReplaceAll(line, secret, "xxxxx")
		}
	}
	line = regexpReplace(line, `(?i)([a-z][a-z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`, `${1}xxxxx:xxxxx@`)
	line = regexpReplace(line, `(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)[^\s,;"}]+`, `${1}xxxxx`)
	line = regexpReplace(line, `(?i)(["']?(?:authorization|password|passwd|access[_-]?token|token|client[_-]?secret|secret|api[_-]?key|credential)["']?\s*:\s*["']?)[^"'\s,}]+`, `${1}xxxxx`)
	line = regexpReplace(line, `(?i)(password|passwd|access[_-]?token|token|client[_-]?secret|secret|api[_-]?key|credential)(\s*[:=]\s*)[^\s,;"}]+`, `${1}${2}xxxxx`)
	return line
}

func regexpReplace(value, pattern, replacement string) string {
	return regexp.MustCompile(pattern).ReplaceAllString(value, replacement)
}
