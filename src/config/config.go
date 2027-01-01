package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"math/big"
	"mime"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/apimgr/zipcodes/src/blocklist"
	"github.com/apimgr/zipcodes/src/common/i18n"
	"github.com/apimgr/zipcodes/src/common/specversion"
	"github.com/apimgr/zipcodes/src/logging"
	projectpaths "github.com/apimgr/zipcodes/src/paths"
	sslmanager "github.com/apimgr/zipcodes/src/ssl"
	"github.com/microsoft/go-mssqldb/msdsn"
	"golang.org/x/text/language"
	"gopkg.in/yaml.v3"
)

// OrgName is the organization name for directory paths
const OrgName = "apimgr"

const SpecVersion = specversion.Current

// ServerConfig represents the complete server configuration
type ServerConfig struct {
	Lang        string                     `yaml:"-"`
	Output      *OutputConfig              `yaml:"-"`
	Server      ServerSettingsConfig       `yaml:"server"`
	Cache       DirectoryConfig            `yaml:"cache"`
	Compression CompressionConfig          `yaml:"compression"`
	Tor         TorConfig                  `yaml:"tor"`
	I2P         I2PConfig                  `yaml:"i2p"`
	Database    DatabaseConfig             `yaml:"db"`
	Log         LoggingConfig              `yaml:"logging"`
	Limit       LimitConfig                `yaml:"limit"`
	Maintenance MaintenanceConfig          `yaml:"maintenance"`
	Metrics     MetricsConfig              `yaml:"metric"`
	Healthz     HealthzConfig              `yaml:"healthz"`
	SSL         SSLConfig                  `yaml:"ssl"`
	Security    SecurityConfig             `yaml:"security"`
	Restore     RestoreConfig              `yaml:"restore"`
	Proxy       ProxyConfig                `yaml:"proxy"`
	Token       TokensConfig               `yaml:"token"`
	Contact     ServerContactConfig        `yaml:"contact"`
	Privacy     PrivacyConfig              `yaml:"privacy"`
	Analytics   AnalyticsTrackingConfig    `yaml:"analytics"`
	Branding    BrandingConfig             `yaml:"branding"`
	SEO         SEOConfig                  `yaml:"seo"`
	Page        PagesConfig                `yaml:"page"`
	I18N        InternationalizationConfig `yaml:"i18n"`
	GeoIP       GeoIPConfig                `yaml:"geoip"`
	Compliance  ComplianceConfig           `yaml:"compliance"`
	Scheduler   SchedulerConfig            `yaml:"scheduler"`
	Notify      NotifyConfig               `yaml:"notify"`
	Data        DataConfig                 `yaml:"data"`
	Backup      BackupConfig               `yaml:"backup"`
	Update      UpdateConfig               `yaml:"update"`
	CLI         CLIConfig                  `yaml:"cli"`
	Announce    WebAnnouncementsConfig     `yaml:"announcements"`
	Terminal    OutputConfig               `yaml:"terminal"`
	Secrets     SecretsConfig              `yaml:"-"`
	WebUI       WebUIConfig                `yaml:"-"`
	WebRobots   WebRobotsConfig            `yaml:"-"`
	WebSecurity WebSecurityConfig          `yaml:"-"`
	Web         WebConfig                  `yaml:"web"`
	Runtime     RuntimeOptions             `yaml:"-"`
}

type serverConfigYAML ServerConfig

func (cfg ServerConfig) MarshalYAML() (any, error) {
	encoded := serverConfigYAML(cfg)
	encoded.Compression = cfg.Server.Compression
	encoded.Cache.Dir = cfg.Runtime.CacheDir
	encoded.SSL = cfg.Server.SSL
	encoded.Security = cfg.Server.Security
	encoded.Restore = cfg.Server.Restore
	encoded.Proxy = ProxyConfig{Trusted: cfg.Server.TrustedProxies.Additional, IPHeader: cfg.Server.TrustedProxies.ClientIPHeader}
	encoded.Token = cfg.Server.Tokens
	encoded.Server.OperatorToken = ""
	encoded.Contact = cfg.Server.Contact
	encoded.Privacy = cfg.Server.Privacy
	encoded.Analytics = cfg.Server.Tracking
	encoded.Branding = cfg.Server.Branding
	encoded.SEO = cfg.Server.SEO
	encoded.Page = cfg.Server.Pages
	encoded.I18N = cfg.Server.I18N
	encoded.GeoIP = cfg.Server.GeoIP
	encoded.Compliance = cfg.Server.Compliance
	encoded.Update = cfg.Server.Update
	encoded.Announce = cfg.Web.Announcements
	if cfg.Output != nil {
		encoded.Terminal = *cfg.Output
	}
	encoded.Log = cfg.Server.Logs
	encoded.Database = cfg.Server.Database
	encoded.Database.Cache = databaseCacheConfigFromRuntime(cfg.Server.Cache, cfg.Server.Database.Cache)
	encoded.Limit = limitConfigFromRuntime(cfg.Server.RateLimit, cfg.Server.Limits)
	encoded.Maintenance = cfg.Server.Maintenance
	encoded.Metrics = cfg.Server.Metrics
	encoded.Healthz = cfg.Server.Healthz
	encoded.Scheduler = cfg.Server.Scheduler
	encoded.Notify = notifyConfigFromRuntime(cfg.Server.Notifications)
	encoded.Log.Defaults = LogDefaultsConfig{}
	encoded.Log.Remote = RemoteLogConfig{}
	encoded.Log.Syslog = cfg.Server.Logs.Remote.Syslog
	encoded.Metrics.Loki = metricsLokiFromRuntime(cfg.Server.Logs.Remote.Loki, cfg.Server.Metrics.Loki)
	encoded.Metrics.AllowUnauthenticated = cfg.Server.Metrics.Auth.AllowUnauthenticated
	return encoded, nil
}

func (cfg *ServerConfig) UnmarshalYAML(node *yaml.Node) error {
	base := DefaultConfig()
	defaultData, err := yaml.Marshal(base)
	if err != nil {
		return fmt.Errorf("encode configuration defaults: %w", err)
	}
	var decoded serverConfigYAML
	if err := yaml.Unmarshal(defaultData, &decoded); err != nil {
		return fmt.Errorf("decode configuration defaults: %w", err)
	}
	decoded.Server = base.Server
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*cfg = ServerConfig(decoded)
	cfg.Server.Compression = cfg.Compression
	cfg.Runtime.CacheDir = cfg.Cache.Dir
	cfg.Server.SSL = cfg.SSL
	cfg.Server.Security = cfg.Security
	cfg.Server.Restore = cfg.Restore
	cfg.Server.TrustedProxies = TrustedProxiesConfig{Additional: cfg.Proxy.Trusted, ClientIPHeader: cfg.Proxy.IPHeader}
	cfg.Server.Tokens = cfg.Token
	cfg.Server.Contact = cfg.Contact
	cfg.Server.Privacy = cfg.Privacy
	cfg.Server.Tracking = cfg.Analytics
	cfg.Server.Branding = cfg.Branding
	cfg.Server.SEO = cfg.SEO
	cfg.Server.Pages = cfg.Page
	cfg.Server.I18N = cfg.I18N
	cfg.Server.GeoIP = cfg.GeoIP
	cfg.Server.Compliance = cfg.Compliance
	cfg.Server.Update = cfg.Update
	cfg.Web.Announcements = cfg.Announce
	cfg.Output = &cfg.Terminal
	if cfg.Web.CORS != "" {
		cfg.Server.CORS = corsConfigFromValue(cfg.Web.CORS)
	}
	cfg.Server.Logs = cfg.Log
	cfg.Server.Database = cfg.Database
	fixedCache := DefaultConfig().Server.Database.Cache
	cfg.Server.Database.Cache.Path = fixedCache.Path
	cfg.Server.Database.Cache.SyncInterval = fixedCache.SyncInterval
	cfg.Server.Database.Cache.MaxAge = fixedCache.MaxAge
	cfg.Server.Cache = runtimeCacheFromDatabaseConfig(cfg.Database.Cache)
	cfg.Server.RateLimit = cfg.Limit.Rate
	fixedRate := DefaultConfig().Server.RateLimit
	cfg.Server.RateLimit.Read.Window = fixedRate.Read.Window
	cfg.Server.RateLimit.Write.Window = fixedRate.Write.Window
	cfg.Server.RateLimit.Health.Window = fixedRate.Health.Window
	cfg.Server.RateLimit.Strict.Window = fixedRate.Strict.Window
	cfg.Server.RateLimit.AuthFailures.Window = fixedRate.AuthFailures.Window
	cfg.Server.Limits = cfg.Limit.RequestLimitsConfig
	cfg.Server.Maintenance = cfg.Maintenance
	cfg.Server.Metrics = cfg.Metrics
	cfg.Server.Healthz = cfg.Healthz
	cfg.Server.Scheduler = cfg.Scheduler
	cfg.Server.Notifications = runtimeNotificationsFromConfig(cfg.Notify)
	cfg.Server.Metrics.Auth.AllowUnauthenticated = cfg.Metrics.AllowUnauthenticated
	cfg.Server.Logs.Remote.Syslog = cfg.Log.Syslog
	cfg.Server.Logs.Remote.Loki = runtimeLokiFromMetrics(cfg.Metrics.Loki)
	cfg.Server.Logs.Defaults = LogDefaultsConfig{
		Custom: cfg.Log.Custom,
		Rotate: cfg.Log.Rotate,
		Keep:   cfg.Log.Keep,
	}
	return nil
}

// OutputConfig controls formatting of the server process's terminal output.
type OutputConfig struct {
	Color string `yaml:"color,omitempty"`
	Emoji *bool  `yaml:"emoji,omitempty"`
}

// RuntimeOptions carries process settings that are not part of server.yml.
type RuntimeOptions struct {
	ConfigPath, ConfigDir, DataDir, LogsDir, CacheDir, BackupDir, PIDFile           string
	Address, Port, BaseURL, Service, Maintenance, Mode, Color, Update, ShellCommand string
	Lang                                                                            string
	Version, CommitID, BuildEpoch, BuildDate, OfficialSite                          string
	Help, ShowVersion, ShowStatus, Daemonize, IncludeSSL, IncludeData               bool
	BaseURLProvided, DebugProvided, Debug, UpdateProvided, FirstRun                 bool
	RawArguments, Arguments                                                         []string
	ConfigurationDegraded                                                           bool
	ConfigDirProvided, DataDirProvided, LogsDirProvided, CacheDirProvided           bool
	BackupDirProvided, PIDFileProvided                                              bool
	ConfigOverrides                                                                 []string
}

// DataConfig controls external security data sets that are kept outside binaries.
type DataConfig struct {
	NVD   NVDDataConfig   `yaml:"nvd"`
	Trivy TrivyDataConfig `yaml:"trivy"`
}

type DirectoryConfig struct {
	Dir string `yaml:"dir"`
}

type ProxyConfig struct {
	Trusted  []string `yaml:"trusted"`
	IPHeader string   `yaml:"ip_header"`
}

type NVDDataConfig struct {
	URL string `yaml:"url"`
}

type TrivyDataConfig struct {
	Enabled bool   `yaml:"enabled"`
	URL     string `yaml:"url"`
}

// CLIConfig controls the public companion-client binary distribution.
type CLIConfig struct {
	BinaryDownload CLIBinaryDownloadConfig `yaml:"binary_download"`
}

// CLIBinaryDownloadConfig configures the operator-provisioned CLI release directory.
type CLIBinaryDownloadConfig struct {
	Dir         string `yaml:"dir"`
	RequireAuth bool   `yaml:"require_auth"`
}

// WebConfig contains public web endpoint configuration.
type WebConfig struct {
	CORS          string                 `yaml:"cors"`
	UI            WebUIConfig            `yaml:"ui"`
	CSRF          WebCSRFConfig          `yaml:"csrf"`
	Robots        WebRobotsConfig        `yaml:"robots"`
	Security      WebPGPSecurityConfig   `yaml:"security"`
	LLMs          WebLLMsConfig          `yaml:"llms"`
	Announcements WebAnnouncementsConfig `yaml:"announcements"`
	HSTS          WebHSTSConfig          `yaml:"hsts"`
	Reports       WebReportsConfig       `yaml:"reports"`
	CSP           WebCSPConfig           `yaml:"csp"`
	Headers       WebHeadersConfig       `yaml:"headers"`
}

type WebCSRFConfig struct {
	Enabled     bool     `yaml:"enabled"`
	Secure      string   `yaml:"secure"`
	ExemptPaths []string `yaml:"exempt_paths"`
}

type WebLLMsConfig struct {
	IncludeEndpoints bool                   `yaml:"include_endpoints"`
	IncludeSchemas   bool                   `yaml:"include_schemas"`
	CustomSections   []WebLLMsCustomSection `yaml:"custom_sections"`
}

type WebLLMsCustomSection struct {
	Title   string `yaml:"title"`
	Content string `yaml:"content"`
}

type WebHSTSConfig struct {
	Enabled           bool  `yaml:"enabled"`
	MaxAgeSeconds     int64 `yaml:"max_age_seconds"`
	IncludeSubdomains bool  `yaml:"include_subdomains"`
	Preload           bool  `yaml:"preload"`
}

type WebReportsConfig struct {
	RateLimitPerMinute  int `yaml:"rate_limit_per_minute"`
	RateLimitPerIPBurst int `yaml:"rate_limit_per_ip_burst"`
}

type WebCSPConfig struct {
	Enabled                bool    `yaml:"enabled"`
	Mode                   string  `yaml:"mode"`
	DefaultSrcExtra        string  `yaml:"default_src_extra"`
	ScriptSrcExtra         string  `yaml:"script_src_extra"`
	StyleSrcExtra          string  `yaml:"style_src_extra"`
	ImgSrcExtra            string  `yaml:"img_src_extra"`
	FontSrcExtra           string  `yaml:"font_src_extra"`
	ConnectSrcExtra        string  `yaml:"connect_src_extra"`
	MediaSrcExtra          string  `yaml:"media_src_extra"`
	WorkerSrcExtra         string  `yaml:"worker_src_extra"`
	ManifestSrcExtra       string  `yaml:"manifest_src_extra"`
	FrameSrcExtra          string  `yaml:"frame_src_extra"`
	FrameAncestorsExtra    string  `yaml:"frame_ancestors_extra"`
	BaseURISrcExtra        string  `yaml:"base_uri_extra"`
	FormActionExtra        string  `yaml:"form_action_extra"`
	ObjectSrcExtra         string  `yaml:"object_src_extra"`
	DefaultSrcOverride     string  `yaml:"default_src_override"`
	ScriptSrcOverride      string  `yaml:"script_src_override"`
	StyleSrcOverride       string  `yaml:"style_src_override"`
	ImgSrcOverride         string  `yaml:"img_src_override"`
	FontSrcOverride        string  `yaml:"font_src_override"`
	ConnectSrcOverride     string  `yaml:"connect_src_override"`
	MediaSrcOverride       string  `yaml:"media_src_override"`
	WorkerSrcOverride      string  `yaml:"worker_src_override"`
	ManifestSrcOverride    string  `yaml:"manifest_src_override"`
	FrameSrcOverride       string  `yaml:"frame_src_override"`
	FrameAncestorsOverride string  `yaml:"frame_ancestors_override"`
	BaseURIOverride        string  `yaml:"base_uri_override"`
	FormActionOverride     string  `yaml:"form_action_override"`
	ObjectSrcOverride      string  `yaml:"object_src_override"`
	ReportsEnabled         bool    `yaml:"reports_enabled"`
	ReportsSampleRate      float64 `yaml:"reports_sample_rate"`
}

type WebHeadersConfig struct {
	COOP                    string                 `yaml:"coop"`
	COEP                    string                 `yaml:"coep"`
	CORP                    string                 `yaml:"corp"`
	CrossDomainPolicies     string                 `yaml:"cross_domain_policies"`
	DNSPrefetchControl      string                 `yaml:"dns_prefetch_control"`
	HonorSecGPC             bool                   `yaml:"honor_sec_gpc"`
	HonorDNT                bool                   `yaml:"honor_dnt"`
	SecFetchValidation      bool                   `yaml:"sec_fetch_validation"`
	ServerTimingInDebugOnly bool                   `yaml:"server_timing_in_debug_only"`
	ClearSiteData           WebClearSiteDataConfig `yaml:"clear_site_data"`
	NEL                     WebNELConfig           `yaml:"nel"`
}

type WebClearSiteDataConfig struct {
	OnTokenRevocation   bool `yaml:"on_token_revocation"`
	OnConsentWithdrawal bool `yaml:"on_consent_withdrawal"`
	ExecutionContexts   bool `yaml:"execution_contexts"`
}

type WebNELConfig struct {
	Enabled           bool    `yaml:"enabled"`
	MaxAgeSeconds     int64   `yaml:"max_age_seconds"`
	IncludeSubdomains bool    `yaml:"include_subdomains"`
	SampleRate        float64 `yaml:"sample_rate"`
}

// WebPGPSecurityConfig controls disclosure key publication.
type WebPGPSecurityConfig struct {
	ReportURL     string   `yaml:"report_url"`
	PublishPGPKey bool     `yaml:"publish_pgp_key"`
	Expires       string   `yaml:"expires"`
	Policy        string   `yaml:"policy"`
	Keyservers    []string `yaml:"keyservers"`
	Admin         string   `yaml:"-"`
	CORS          string   `yaml:"-"`
}

type WebAnnouncementsConfig struct {
	Enabled  bool              `yaml:"enabled"`
	Messages []WebAnnouncement `yaml:"messages"`
}

type WebAnnouncement struct {
	ID          string `yaml:"id"`
	Type        string `yaml:"type"`
	Title       string `yaml:"title"`
	Message     string `yaml:"message"`
	Start       string `yaml:"start"`
	End         string `yaml:"end"`
	Dismissible bool   `yaml:"dismissible"`
}

type SEOConfig struct {
	Keywords       []string              `yaml:"keywords"`
	Author         string                `yaml:"author"`
	OGImage        string                `yaml:"og_image"`
	TwitterHandle  string                `yaml:"twitter_handle"`
	TitleSeparator string                `yaml:"title_separator"`
	MetaTags       map[string]string     `yaml:"meta_tags"`
	Canonical      string                `yaml:"canonical"`
	NoIndex        bool                  `yaml:"noindex"`
	OpenGraph      SEOOpenGraphConfig    `yaml:"opengraph"`
	Twitter        SEOTwitterConfig      `yaml:"twitter"`
	Verification   SEOVerificationConfig `yaml:"verification"`
	Sitemap        SEOSitemapConfig      `yaml:"sitemap"`
	Feed           SEOFeedConfig         `yaml:"feed"`
}

type SEOOpenGraphConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Type     string `yaml:"type"`
	SiteName string `yaml:"site_name"`
}

type SEOTwitterConfig struct {
	Enabled bool   `yaml:"enabled"`
	Card    string `yaml:"card"`
	Creator string `yaml:"creator"`
}

type SEOVerificationConfig struct {
	Google    string               `yaml:"google"`
	Bing      string               `yaml:"bing"`
	Yandex    string               `yaml:"yandex"`
	Baidu     string               `yaml:"baidu"`
	Pinterest string               `yaml:"pinterest"`
	Facebook  string               `yaml:"facebook"`
	Custom    []SEOVerificationTag `yaml:"custom"`
}

type SEOVerificationTag struct {
	Name     string `yaml:"name"`
	Property string `yaml:"property"`
	Content  string `yaml:"content"`
}

type SEOSitemapConfig struct {
	MaxURLs       int  `yaml:"max_urls"`
	IncludeImages bool `yaml:"include_images"`
}

type SEOFeedConfig struct {
	MaxItems int    `yaml:"max_items"`
	Title    string `yaml:"title"`
}

// BrandingConfig supplies the public application identity.
type BrandingConfig struct {
	Title       string          `yaml:"title"`
	Tagline     any             `yaml:"tagline"`
	Description any             `yaml:"description"`
	Logo        string          `yaml:"logo"`
	Favicon     string          `yaml:"favicon"`
	Content     BrandingContent `yaml:"content"`
}

type BrandingContent struct {
	Header  OperatorContent `yaml:"header"`
	Footer  OperatorContent `yaml:"footer"`
	About   OperatorContent `yaml:"about"`
	Privacy OperatorContent `yaml:"privacy"`
	Terms   OperatorContent `yaml:"terms"`
}

type OperatorContent struct {
	Format string `yaml:"format"`
	Body   any    `yaml:"body"`
}

// ServerSettingsConfig contains server-related settings
type ServerSettingsConfig struct {
	I18N           InternationalizationConfig `yaml:"-"`
	Database       DatabaseConfig             `yaml:"-"`
	Cache          CacheConfig                `yaml:"-"`
	Branding       BrandingConfig             `yaml:"-"`
	SEO            SEOConfig                  `yaml:"-"`
	CORS           CORSConfig                 `yaml:"-"`
	Restore        RestoreConfig              `yaml:"-"`
	Compliance     ComplianceConfig           `yaml:"-"`
	Scheduler      SchedulerConfig            `yaml:"-"`
	SSL            SSLConfig                  `yaml:"-"`
	Maintenance    MaintenanceConfig          `yaml:"-"`
	Update         UpdateConfig               `yaml:"-"`
	Port           string                     `yaml:"port"`
	SpecVersion    string                     `yaml:"spec_version"`
	OperatorToken  string                     `yaml:"operator_token,omitempty"`
	APIVersion     string                     `yaml:"api_version"`
	FQDN           string                     `yaml:"-"`
	Address        string                     `yaml:"address"`
	PIDFile        bool                       `yaml:"pid_file"`
	Daemonize      bool                       `yaml:"daemonize"`
	TrustedProxies TrustedProxiesConfig       `yaml:"-"`
	Mode           string                     `yaml:"mode"`
	MaxRadiusMiles float64                    `yaml:"-"`
	BaseURL        string                     `yaml:"base_path"`
	Limits         RequestLimitsConfig        `yaml:"-"`
	Compression    CompressionConfig          `yaml:"-"`
	GeoIP          GeoIPConfig                `yaml:"-"`
	RateLimit      RateLimitConfig            `yaml:"-"`
	Metrics        MetricsConfig              `yaml:"-"`
	Healthz        HealthzConfig              `yaml:"-"`
	Tokens         TokensConfig               `yaml:"-"`
	Pages          PagesConfig                `yaml:"-"`
	Notifications  ServerNotificationsConfig  `yaml:"-"`
	Contact        ServerContactConfig        `yaml:"-"`
	Privacy        PrivacyConfig              `yaml:"-"`
	Tracking       AnalyticsTrackingConfig    `yaml:"-"`
	Logs           LoggingConfig              `yaml:"-"`
	Security       SecurityConfig             `yaml:"-"`
}

type AnalyticsTrackingConfig struct {
	Type string `yaml:"type"`
	ID   string `yaml:"id"`
	URL  string `yaml:"url"`
}

type InternationalizationConfig struct {
	DefaultLanguage    string   `yaml:"default_language"`
	AvailableLanguages []string `yaml:"available_languages"`
}

type DatabaseConfig struct {
	Driver  string              `yaml:"driver"`
	URL     string              `yaml:"url"`
	SSLMode string              `yaml:"sslmode"`
	SSLCA   string              `yaml:"ssl_ca"`
	SSLCert string              `yaml:"ssl_cert"`
	SSLKey  string              `yaml:"ssl_key"`
	Pool    DatabasePoolConfig  `yaml:"pool"`
	Cache   DatabaseCacheConfig `yaml:"cache"`
}

type DatabaseCacheConfig struct {
	Path         string                 `yaml:"-"`
	SyncInterval string                 `yaml:"-"`
	MaxAge       string                 `yaml:"-"`
	Type         string                 `yaml:"type"`
	URL          string                 `yaml:"url"`
	Host         string                 `yaml:"host"`
	Port         int                    `yaml:"port"`
	User         string                 `yaml:"user"`
	Password     string                 `yaml:"password"`
	DB           int                    `yaml:"db"`
	TLS          DatabaseCacheTLSConfig `yaml:"tls"`
	PoolSize     int                    `yaml:"pool_size"`
	Timeout      string                 `yaml:"timeout"`
	KeyPrefix    string                 `yaml:"key_prefix"`
}

type DatabaseCacheTLSConfig struct {
	Mode string `yaml:"mode"`
	CA   string `yaml:"ca"`
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

type LimitConfig struct {
	Rate                RateLimitConfig `yaml:"rate"`
	RequestLimitsConfig `yaml:",inline"`
}

func limitConfigFromRuntime(rate RateLimitConfig, requests RequestLimitsConfig) LimitConfig {
	return LimitConfig{Rate: rate, RequestLimitsConfig: requests}
}

func databaseCacheConfigFromRuntime(runtime CacheConfig, fixed DatabaseCacheConfig) DatabaseCacheConfig {
	fixed.Type = runtime.Type
	fixed.URL = runtime.URL
	fixed.Host = runtime.Host
	fixed.Port = runtime.Port
	fixed.User = runtime.Username
	fixed.Password = runtime.Password
	fixed.DB = runtime.DB
	fixed.TLS.Mode = "off"
	if runtime.TLS {
		fixed.TLS.Mode = "require"
		if !runtime.TLSSkipVerify {
			fixed.TLS.Mode = "verify-full"
		}
	}
	fixed.TLS.CA = runtime.TLSCA
	fixed.TLS.Cert = runtime.TLSCert
	fixed.TLS.Key = runtime.TLSKey
	fixed.PoolSize = runtime.PoolSize
	fixed.Timeout = runtime.Timeout
	fixed.KeyPrefix = runtime.Prefix
	return fixed
}

func runtimeCacheFromDatabaseConfig(source DatabaseCacheConfig) CacheConfig {
	defaults := DefaultConfig().Server.Cache
	tls := source.TLS.Mode != "" && source.TLS.Mode != "off"
	defaults.Type = source.Type
	defaults.URL = source.URL
	defaults.Host = source.Host
	defaults.Port = source.Port
	defaults.Username = source.User
	defaults.Password = source.Password
	defaults.DB = source.DB
	defaults.TLS = tls
	defaults.TLSSkipVerify = source.TLS.Mode != "verify-ca" && source.TLS.Mode != "verify-full"
	defaults.TLSCA = source.TLS.CA
	defaults.TLSCert = source.TLS.Cert
	defaults.TLSKey = source.TLS.Key
	defaults.PoolSize = source.PoolSize
	defaults.Timeout = source.Timeout
	defaults.Prefix = source.KeyPrefix
	return defaults
}

// CacheConfig controls optional Valkey/Redis rate-limit storage.
type CacheConfig struct {
	Type          string `yaml:"type"`
	URL           string `yaml:"url"`
	Host          string `yaml:"host"`
	Port          int    `yaml:"port"`
	Username      string `yaml:"username"`
	Password      string `yaml:"password"`
	DB            int    `yaml:"db"`
	TLS           bool   `yaml:"tls"`
	TLSSkipVerify bool   `yaml:"tls_skip_verify"`
	TLSCA         string `yaml:"tls_ca"`
	TLSCert       string `yaml:"tls_cert"`
	TLSKey        string `yaml:"tls_key"`
	PoolSize      int    `yaml:"pool_size"`
	MinIdle       int    `yaml:"min_idle"`
	Timeout       string `yaml:"timeout"`
	Prefix        string `yaml:"prefix"`
	TTL           string `yaml:"ttl"`
}

type DatabasePoolConfig struct {
	MaxOpen     int    `yaml:"max_open"`
	MaxIdle     int    `yaml:"max_idle"`
	MaxLifetime string `yaml:"max_lifetime"`
	MaxIdleTime string `yaml:"max_idle_time"`
}

type CORSConfig struct {
	AllowedOrigins   []string `yaml:"allowed_origins"`
	AllowCredentials bool     `yaml:"allow_credentials"`
	MaxAge           int      `yaml:"max_age"`
}

func NormalizeDatabaseDriver(driver string) string {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "", "sqlite", "sqlite2", "sqlite3":
		return "sqlite"
	case "libsql", "turso":
		return "libsql"
	case "postgres", "postgresql", "pgsql":
		return "postgres"
	case "mysql", "mariadb":
		return "mysql"
	case "mssql", "sqlserver":
		return "sqlserver"
	default:
		return strings.ToLower(strings.TrimSpace(driver))
	}
}

func databaseDriverOrDefault(driver, fallback string) string {
	normalized := NormalizeDatabaseDriver(driver)
	if supportedDatabaseDriver(normalized) {
		return normalized
	}
	logConfigValidationWarning("Warning: invalid db.driver; using default %q", fallback)
	return fallback
}

func databaseDriverFromEnvironmentOrDefaultNamed(driver, fallback, variable string) string {
	normalized := NormalizeDatabaseDriver(driver)
	if supportedDatabaseDriver(normalized) {
		return normalized
	}
	log.Printf("Warning: invalid %s; using default %q", variable, fallback)
	return fallback
}

func supportedDatabaseDriver(driver string) bool {
	switch driver {
	case "sqlite", "libsql", "postgres", "mysql", "sqlserver":
		return true
	default:
		return false
	}
}

type databaseEnvironment struct {
	typeValue string
	host      string
	token     string
	ignored   []string
	separate  []string
}

func readDatabaseEnvironment() databaseEnvironment {
	env := databaseEnvironment{
		typeValue: strings.TrimSpace(os.Getenv("DB_TYPE")),
		host:      strings.TrimSpace(os.Getenv("DB_HOST")),
		token:     os.Getenv("DB_TOKEN"),
	}
	for _, variable := range []struct{ name, value string }{
		{"DB_TYPE", env.typeValue}, {"DB_HOST", env.host}, {"DB_TOKEN", env.token},
	} {
		if strings.TrimSpace(variable.value) != "" {
			env.separate = append(env.separate, variable.name)
		}
	}
	for _, variable := range []struct{ name, value string }{
		{"DB_PORT", os.Getenv("DB_PORT")}, {"DB_NAME", os.Getenv("DB_NAME")},
		{"DB_USER", os.Getenv("DB_USER")}, {"DB_PASSWORD", os.Getenv("DB_PASSWORD")},
	} {
		if strings.TrimSpace(variable.value) != "" {
			env.ignored = append(env.ignored, variable.name)
		}
	}
	env.separate = append(env.separate, env.ignored...)
	return env
}

func databaseHostImpliesSQLite(host string) bool {
	return filepath.IsAbs(host) || strings.HasPrefix(strings.ToLower(host), "file:")
}

func databaseURLFromHost(driver, host string) string {
	host = strings.TrimSpace(host)
	if host == "" || driver == "sqlite" || strings.Contains(host, "://") {
		return host
	}
	return "libsql://" + host
}

func differingDatabaseEnvironmentNames(database DatabaseConfig, token string, env databaseEnvironment) []string {
	var differing []string
	if env.typeValue != "" && NormalizeDatabaseDriver(env.typeValue) != NormalizeDatabaseDriver(database.Driver) {
		differing = append(differing, "DB_TYPE")
	}
	if env.host != "" && databaseURLFromHost(database.Driver, env.host) != database.URL {
		differing = append(differing, "DB_HOST")
	}
	if env.token != "" && env.token != token {
		differing = append(differing, "DB_TOKEN")
	}
	differing = append(differing, env.ignored...)
	return differing
}

func DatabaseDriverFromURL(value string) string {
	return databaseDriverFromURL(value)
}

type UpdateConfig struct {
	Branch        string `yaml:"branch"`
	AutoInstall   bool   `yaml:"auto_install"`
	DeferDays     int    `yaml:"defer_days"`
	CLIMinVersion string `yaml:"cli_min_version"`
}

type BackupConfig struct {
	Dir       string                `yaml:"dir,omitempty"`
	Retention BackupRetentionConfig `yaml:"retention"`
}

type BackupRetentionConfig struct {
	MaxBackups   int    `yaml:"max_backups"`
	KeepWeekly   int    `yaml:"keep_weekly"`
	KeepMonthly  int    `yaml:"keep_monthly"`
	KeepYearly   int    `yaml:"keep_yearly"`
	MaxTotalSize string `yaml:"max_total_size"`
}

type RestoreConfig struct {
	MaxArchiveSize  string `yaml:"max_archive_size"`
	MaxExpandedSize string `yaml:"max_expanded_size"`
	MaxFiles        int    `yaml:"max_files"`
	MaxPathLength   int    `yaml:"max_path_length"`
}

type ComplianceConfig struct {
	GDPR     bool `yaml:"gdpr"`
	CCPA     bool `yaml:"ccpa"`
	HIPAA    bool `yaml:"hipaa"`
	SOC2     bool `yaml:"soc2"`
	PCIDSS   bool `yaml:"pci_dss"`
	ISO27001 bool `yaml:"iso27001"`
	FedRAMP  bool `yaml:"fedramp"`
	LGPD     bool `yaml:"lgpd"`
	PIPEDA   bool `yaml:"pipeda"`
	APPI     bool `yaml:"appi"`
	PDPA     bool `yaml:"pdpa"`
}

type SchedulerConfig struct {
	Timezone      string                         `yaml:"timezone"`
	CatchUpWindow string                         `yaml:"catch_up_window"`
	Tasks         map[string]ScheduledTaskConfig `yaml:"-"`
}

func (cfg SchedulerConfig) MarshalYAML() (any, error) {
	values := make(map[string]any, len(cfg.Tasks)+2)
	values["timezone"] = cfg.Timezone
	values["catch_up_window"] = cfg.CatchUpWindow
	for name, task := range cfg.Tasks {
		values[name] = task
	}
	return values, nil
}

func (cfg *SchedulerConfig) UnmarshalYAML(node *yaml.Node) error {
	var values map[string]yaml.Node
	if err := node.Decode(&values); err != nil {
		return err
	}
	var decoded SchedulerConfig
	decoded.Tasks = make(map[string]ScheduledTaskConfig)
	for name, value := range values {
		switch name {
		case "timezone":
			if err := value.Decode(&decoded.Timezone); err != nil {
				return err
			}
		case "catch_up_window":
			if err := value.Decode(&decoded.CatchUpWindow); err != nil {
				return err
			}
		case "tasks":
			var tasks map[string]ScheduledTaskConfig
			if err := value.Decode(&tasks); err != nil {
				return err
			}
			for taskName, task := range tasks {
				decoded.Tasks[taskName] = task
			}
		default:
			var task ScheduledTaskConfig
			if err := value.Decode(&task); err != nil {
				return err
			}
			decoded.Tasks[name] = task
		}
	}
	*cfg = decoded
	return nil
}

type ScheduledTaskConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Schedule    string `yaml:"schedule"`
	RetryOnFail bool   `yaml:"retry_on_fail"`
	RetryDelay  string `yaml:"retry_delay"`
	Timeout     string `yaml:"timeout,omitempty"`
}

type SSLConfig struct {
	Enabled     bool              `yaml:"enabled"`
	Cert        string            `yaml:"cert"`
	Key         string            `yaml:"key"`
	MinVersion  string            `yaml:"min_version"`
	LetsEncrypt LetsEncryptConfig `yaml:"letsencrypt"`
}

type LetsEncryptConfig struct {
	Enabled        bool              `yaml:"enabled"`
	Email          string            `yaml:"email"`
	Challenge      string            `yaml:"challenge"`
	Staging        bool              `yaml:"staging"`
	Domains        []string          `yaml:"domains"`
	DNSProvider    string            `yaml:"dns_provider"`
	DNSCredentials map[string]string `yaml:"dns_credentials"`
}

type MaintenanceConfig struct {
	SelfHealing SelfHealingConfig        `yaml:"self_healing"`
	Cleanup     MaintenanceCleanupConfig `yaml:"cleanup"`
	Notify      MaintenanceNotifyConfig  `yaml:"notify"`
}

type SelfHealingConfig struct {
	RetryInterval string `yaml:"retry_interval"`
	MaxAttempts   int    `yaml:"max_attempts"`
}

type MaintenanceCleanupConfig struct {
	DiskThreshold    int `yaml:"disk_threshold"`
	LogRetentionDays int `yaml:"log_retention_days"`
}

type MaintenanceNotifyConfig struct {
	OnEnter bool `yaml:"on_enter"`
	OnExit  bool `yaml:"on_exit"`
}

type PagesConfig struct {
	Contact ContactPageConfig `yaml:"contact"`
	Help    HelpPagesConfig   `yaml:"help"`
}

type PrivacyConfig struct {
	Data       PrivacyDataConfig       `yaml:"data"`
	Retention  PrivacyRetentionConfig  `yaml:"retention"`
	Consent    PrivacyConsentConfig    `yaml:"consent"`
	Cookies    PrivacyCookiesConfig    `yaml:"cookies"`
	ThirdParty PrivacyThirdPartyConfig `yaml:"third_party"`
}

type PrivacyDataConfig struct {
	Sold           bool                  `yaml:"sold"`
	StoredOnServer bool                  `yaml:"stored_on_server"`
	Sharing        []PrivacySharingEntry `yaml:"sharing"`
}

type PrivacySharingEntry struct {
	Condition string `yaml:"condition" json:"condition"`
	When      string `yaml:"when" json:"when"`
	Data      string `yaml:"data" json:"data"`
}

type PrivacyRetentionConfig struct {
	Period            any  `yaml:"period"`
	ExportAvailable   bool `yaml:"export_available"`
	DeletionAvailable bool `yaml:"deletion_available"`
}

type PrivacyConsentConfig struct {
	ShowUntilAcknowledged bool                 `yaml:"show_until_acknowledged"`
	Message               string               `yaml:"message"`
	MessageIfSold         string               `yaml:"message_if_sold"`
	Policy                PrivacyPolicyConfig  `yaml:"policy"`
	Buttons               PrivacyButtonsConfig `yaml:"buttons"`
	Position              string               `yaml:"position"`
	ShowPreferences       bool                 `yaml:"show_preferences"`
	PreferencesText       string               `yaml:"preferences_text"`
}

type PrivacyPolicyConfig struct {
	Text    string `yaml:"text"`
	URL     string `yaml:"url"`
	Version string `yaml:"version"`
}

type PrivacyButtonsConfig struct {
	Decline string `yaml:"decline"`
	Accept  string `yaml:"accept"`
}

type PrivacyCookiesConfig struct {
	Essential   PrivacyCookieCategory `yaml:"essential"`
	Preferences PrivacyCookieCategory `yaml:"preferences"`
	Analytics   PrivacyCookieCategory `yaml:"analytics"`
}

type PrivacyCookieCategory struct {
	Enabled                  bool   `yaml:"enabled"`
	Description              string `yaml:"description"`
	DescriptionSuffixNotSold string `yaml:"description_suffix_not_sold"`
	DescriptionSuffixSold    string `yaml:"description_suffix_sold"`
}

type PrivacyThirdPartyConfig struct {
	Services []PrivacyThirdPartyService `yaml:"services"`
}

type PrivacyThirdPartyService struct {
	Name      string `yaml:"name"`
	Purpose   string `yaml:"purpose"`
	DataSent  string `yaml:"data_sent"`
	PolicyURL string `yaml:"policy_url"`
}

type ContactPageConfig struct {
	Enabled        bool                  `yaml:"enabled"`
	Captcha        string                `yaml:"captcha"`
	CaptchaSiteKey string                `yaml:"captcha_site_key"`
	Antispam       ContactAntispamConfig `yaml:"antispam"`
	SuccessMessage string                `yaml:"success_message"`
}

type ContactAntispamConfig struct {
	Honeypot             bool     `yaml:"honeypot"`
	MinFillSeconds       int      `yaml:"min_fill_seconds"`
	MaxAgeSeconds        int      `yaml:"max_age_seconds"`
	PerIP                int      `yaml:"per_ip"`
	PerEmail             int      `yaml:"per_email"`
	Global               int      `yaml:"global"`
	Window               string   `yaml:"window"`
	MaxLinks             int      `yaml:"max_links"`
	RejectMarkup         bool     `yaml:"reject_markup"`
	BlockedWords         []string `yaml:"blocked_words"`
	BlockedEmailDomains  []string `yaml:"blocked_email_domains"`
	Strikes              int      `yaml:"strikes"`
	BanHours             int      `yaml:"ban_hours"`
	ReviewMinSeconds     int      `yaml:"review_min_seconds"`
	ReviewMaxSeconds     int      `yaml:"review_max_seconds"`
	DuplicateWindowHours int      `yaml:"duplicate_window_hours"`
}

type ServerNotificationsConfig struct {
	WebUI         WebUINotificationConfig         `yaml:"webui"`
	Email         EmailNotificationConfig         `yaml:"email"`
	DatabaseError DatabaseErrorNotificationConfig `yaml:"database_error"`
	DiskLow       DiskLowNotificationConfig       `yaml:"disk_low"`
}

type WebUINotificationConfig struct {
	Position        string `yaml:"position"`
	Duration        int    `yaml:"duration"`
	WarningDuration int    `yaml:"warning_duration"`
}

type DatabaseErrorNotificationConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Failures int    `yaml:"failures"`
	Repeat   string `yaml:"repeat"`
}

type DiskLowNotificationConfig struct {
	Enabled          bool   `yaml:"enabled"`
	ThresholdPercent int    `yaml:"threshold_percent"`
	Repeat           string `yaml:"repeat"`
}

type EmailNotificationConfig struct {
	SMTP    SMTPConfig        `yaml:"smtp"`
	From    EmailSenderConfig `yaml:"from"`
	ReplyTo string            `yaml:"reply_to"`
	Events  []string          `yaml:"events"`
}

type SMTPConfig struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Username string `yaml:"-"`
	TLS      string `yaml:"-"`
}

func (cfg *SMTPConfig) UnmarshalYAML(node *yaml.Node) error {
	var value struct {
		Host string `yaml:"host"`
		Port int    `yaml:"port"`
		User string `yaml:"user"`
		TLS  struct {
			Mode string `yaml:"mode"`
		} `yaml:"tls"`
	}
	if err := node.Decode(&value); err != nil {
		return err
	}
	cfg.Host = value.Host
	cfg.Port = value.Port
	cfg.Username = value.User
	cfg.TLS = value.TLS.Mode
	return nil
}

func (cfg SMTPConfig) MarshalYAML() (any, error) {
	return struct {
		Host string `yaml:"host"`
		Port int    `yaml:"port"`
		User string `yaml:"user"`
		TLS  struct {
			Mode string `yaml:"mode"`
		} `yaml:"tls"`
	}{Host: cfg.Host, Port: cfg.Port, User: cfg.Username, TLS: struct {
		Mode string `yaml:"mode"`
	}{Mode: cfg.TLS}}, nil
}

type EmailSenderConfig struct {
	Name  string `yaml:"name"`
	Email string `yaml:"address"`
}

type NotifyConfig struct {
	WebUI         WebUINotificationConfig         `yaml:"webui"`
	Email         EmailNotificationConfig         `yaml:"email"`
	DatabaseError DatabaseErrorNotificationConfig `yaml:"database_error"`
	DiskLow       DiskLowNotificationConfig       `yaml:"disk_low"`
}

func notifyConfigFromRuntime(value ServerNotificationsConfig) NotifyConfig {
	return NotifyConfig(value)
}

func runtimeNotificationsFromConfig(value NotifyConfig) ServerNotificationsConfig {
	return ServerNotificationsConfig(value)
}

type ServerContactConfig struct {
	Admin    ContactRoleConfig `yaml:"admin"`
	Security ContactRoleConfig `yaml:"security"`
	Abuse    ContactRoleConfig `yaml:"abuse"`
	DPO      DPOContactConfig  `yaml:"dpo"`
	General  ContactRoleConfig `yaml:"general"`
}

type ContactRoleConfig struct {
	Email    string            `yaml:"email"`
	Webhooks map[string]string `yaml:"-"`
}

func (cfg *ContactRoleConfig) UnmarshalYAML(node *yaml.Node) error {
	var values map[string]yaml.Node
	if err := node.Decode(&values); err != nil {
		return err
	}
	var decoded ContactRoleConfig
	decoded.Webhooks = make(map[string]string)
	for key, value := range values {
		if key == "email" {
			if err := value.Decode(&decoded.Email); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(key, "webhooks_") {
			var endpoint string
			if err := value.Decode(&endpoint); err != nil {
				return err
			}
			decoded.Webhooks[strings.TrimPrefix(key, "webhooks_")] = endpoint
		}
	}
	*cfg = decoded
	return nil
}

func (cfg ContactRoleConfig) MarshalYAML() (any, error) {
	values := map[string]any{}
	if cfg.Email != "" {
		values["email"] = cfg.Email
	}
	for key, endpoint := range cfg.Webhooks {
		values["webhooks_"+key] = endpoint
	}
	return values, nil
}

type DPOContactConfig struct {
	Name  string `yaml:"name"`
	Email string `yaml:"email"`
}

type HelpPagesConfig struct {
	Content string `yaml:"content"`
	MCP     string `yaml:"mcp"`
}

type TokensConfig struct {
	MaxLinked     int    `yaml:"max_linked"`
	CookieMaxAge  string `yaml:"cookie_max_age"`
	IdlePurgeDays int    `yaml:"idle_purge_days"`
}

type HealthzConfig struct {
	RootAlias bool `yaml:"root_alias"`
}

// RequestLimitsConfig controls concurrent HTTP work, timeouts, and request-body limits.
type RequestLimitsConfig struct {
	MaxBodySize       string `yaml:"max_body_size"`
	MaxActiveRequests int    `yaml:"max_active_requests"`
	ReadTimeout       string `yaml:"read_timeout"`
	WriteTimeout      string `yaml:"write_timeout"`
	IdleTimeout       string `yaml:"idle_timeout"`
}

func defaultMaxActiveRequests() int {
	return max(32, min(4096, runtime.NumCPU()*64))
}

// CompressionConfig controls response compression.
type CompressionConfig struct {
	Enabled bool     `yaml:"enabled"`
	Level   int      `yaml:"level"`
	Types   []string `yaml:"types"`
}

// GeoIPConfig controls request location lookups and country policy.
type GeoIPConfig struct {
	DenyCountries       []string            `yaml:"deny_countries"`
	AllowCountries      []string            `yaml:"allow_countries"`
	UnknownBehavior     string              `yaml:"unknown_behavior"`
	TorBehavior         string              `yaml:"tor_behavior"`
	Presets             map[string][]string `yaml:"presets"`
	ContentRestrictions map[string][]string `yaml:"content_restrictions"`
}

type I2PConfig struct {
	Enabled        bool   `yaml:"enabled"`
	PublishAddress bool   `yaml:"publish_address"`
	Binary         string `yaml:"binary"`
	SAMAddress     string `yaml:"sam_address"`
}

type TorConfig struct {
	Enabled        bool   `yaml:"enabled" json:"enabled"`
	Binary         string `yaml:"binary" json:"binary"`
	PublishAddress bool   `yaml:"publish_address" json:"publish_address"`
	ContactEmail   string `yaml:"contact_email" json:"contact_email"`
	Outbound       bool   `yaml:"outbound" json:"outbound"`
}

type SecurityConfig struct {
	Allowlist  []AllowlistEntry      `yaml:"allowlist"`
	IPBlock    IPBlockConfig         `yaml:"ip_block"`
	Blocklists BlocklistsConfig      `yaml:"blocklists"`
	Reports    SecurityReportsConfig `yaml:"reports"`
}

// IPBlockConfig contains permanent IP block entries.
type IPBlockConfig struct {
	Addresses []AllowlistEntry `yaml:"addresses"`
}

type BlocklistsConfig struct {
	Enabled       bool                    `yaml:"enabled"`
	AutoUpdate    bool                    `yaml:"auto_update"`
	Action        string                  `yaml:"action"`
	RejectMessage string                  `yaml:"reject_message"`
	LogBlocked    bool                    `yaml:"log_blocked"`
	ExtraSources  []BlocklistSourceConfig `yaml:"extra_sources"`
}

type BlocklistSourceConfig struct {
	ID      string `yaml:"id"`
	Type    string `yaml:"type"`
	URL     string `yaml:"url"`
	Format  string `yaml:"format"`
	Enabled bool   `yaml:"enabled"`
}

type SecurityReportsConfig struct {
	RetentionDays int `yaml:"retention_days"`
}

type AllowlistEntry struct {
	CIDR        string `yaml:"cidr"`
	Description string `yaml:"description"`
}

// TrustedProxiesConfig contains operator supplied trusted proxy addresses.
type TrustedProxiesConfig struct {
	Additional     []string `yaml:"additional"`
	ClientIPHeader string   `yaml:"client_ip_header"`
}

// RateLimitConfig contains per-IP request limits.
type RateLimitConfig struct {
	Read         RateLimitRule            `yaml:"read"`
	Write        RateLimitRule            `yaml:"write"`
	Health       RateLimitRule            `yaml:"health"`
	Strict       RateLimitRule            `yaml:"strict"`
	AuthFailures AuthFailureRateLimitRule `yaml:"auth_failures"`
	GlobalBurst  int                      `yaml:"global_burst"`
}

// RateLimitRule defines a count and sliding-window duration in seconds.
type RateLimitRule struct {
	Requests int `yaml:"requests"`
	Window   int `yaml:"-"`
}

// AuthFailureRateLimitRule defines per-IP, per-prefix, and global failed-authentication budgets.
type AuthFailureRateLimitRule struct {
	Requests       int `yaml:"requests"`
	Window         int `yaml:"-"`
	PrefixRequests int `yaml:"prefix_requests"`
	GlobalRequests int `yaml:"global_requests"`
}

// MetricsConfig controls internal Prometheus, Grafana, and Loki endpoints.
type MetricsConfig struct {
	Enabled              bool        `yaml:"enabled"`
	RootAlias            bool        `yaml:"root_alias"`
	Auth                 MetricsAuth `yaml:"-"`
	AllowUnauthenticated bool        `yaml:"allow_unauthenticated"`
	IncludeSystem        bool        `yaml:"include_system"`
	IncludeRuntime       bool        `yaml:"include_runtime"`
	Loki                 MetricsLoki `yaml:"loki"`
	DurationBuckets      []float64   `yaml:"duration_buckets"`
	SizeBuckets          []float64   `yaml:"size_buckets"`
}

type MetricsAuth struct {
	AllowUnauthenticated bool `yaml:"allow_unauthenticated"`
}

type MetricsLoki struct {
	MaxEntries  int    `yaml:"max_entries"`
	MaxAge      string `yaml:"max_age"`
	URL         string `yaml:"url"`
	Enabled     bool   `yaml:"enabled"`
	Debug       bool   `yaml:"debug"`
	Tenant      string `yaml:"tenant"`
	Environment string `yaml:"environment"`
}

func metricsLokiFromRuntime(source LokiLogConfig, current MetricsLoki) MetricsLoki {
	current.URL = source.PushURL
	current.Enabled = source.Enabled
	current.Debug = source.Debug
	current.Tenant = source.TenantID
	current.Environment = source.Environment
	return current
}

func runtimeLokiFromMetrics(source MetricsLoki) LokiLogConfig {
	defaults := DefaultConfig().Server.Logs.Remote.Loki
	defaults.Enabled = source.Enabled
	defaults.PushURL = source.URL
	defaults.Debug = source.Debug
	defaults.TenantID = source.Tenant
	defaults.Environment = source.Environment
	return defaults
}

// LoggingConfig contains logging settings
type LoggingConfig struct {
	Dir      string                              `yaml:"dir"`
	Level    string                              `yaml:"level"`
	Compress bool                                `yaml:"compress"`
	Custom   string                              `yaml:"custom"`
	Rotate   string                              `yaml:"rotate"`
	Keep     string                              `yaml:"keep"`
	Defaults LogDefaultsConfig                   `yaml:"-"`
	Access   LogFileConfig                       `yaml:"access_log"`
	Server   LogFileConfig                       `yaml:"server_log"`
	Error    LogFileConfig                       `yaml:"error_log"`
	Audit    LogFileConfig                       `yaml:"audit_log"`
	Security LogFileConfig                       `yaml:"security_log"`
	Debug    LogFileConfig                       `yaml:"debug_log"`
	Protocol map[string]map[string]LogFileConfig `yaml:"protocol"`
	Remote   RemoteLogConfig                     `yaml:"-"`
	Syslog   RemoteSyslogConfig                  `yaml:"syslog"`
}

type RemoteLogConfig struct {
	Loki   LokiLogConfig      `yaml:"loki"`
	Syslog RemoteSyslogConfig `yaml:"syslog"`
}

type LokiLogConfig struct {
	Enabled       bool              `yaml:"enabled"`
	PushURL       string            `yaml:"push_url"`
	Debug         bool              `yaml:"debug"`
	TenantID      string            `yaml:"tenant_id"`
	Environment   string            `yaml:"environment"`
	Auth          LokiLogAuthConfig `yaml:"auth"`
	Labels        map[string]string `yaml:"labels"`
	BatchSize     int               `yaml:"batch_size"`
	FlushInterval string            `yaml:"flush_interval"`
	QueueCapacity int               `yaml:"queue_capacity"`
}

type LokiLogAuthConfig struct {
	Type        string `yaml:"type"`
	BearerToken string `yaml:"bearer_token"`
	Username    string `yaml:"username"`
	Password    string `yaml:"password"`
}

type RemoteSyslogConfig struct {
	Enabled       bool                  `yaml:"enabled"`
	ForwardDebug  bool                  `yaml:"forward_debug"`
	Address       string                `yaml:"address"`
	Transport     string                `yaml:"transport"`
	AppName       string                `yaml:"app_name"`
	Facility      string                `yaml:"facility"`
	QueueCapacity int                   `yaml:"queue_capacity"`
	TLS           RemoteSyslogTLSConfig `yaml:"tls"`
	TLSVerifyPeer bool                  `yaml:"-"`
	TLSCAFile     string                `yaml:"-"`
	TLSClientCert string                `yaml:"-"`
	TLSClientKey  string                `yaml:"-"`
}

type RemoteSyslogTLSConfig struct {
	VerifyPeer     bool   `yaml:"verify"`
	CAFile         string `yaml:"ca"`
	ClientCertFile string `yaml:"cert"`
	ClientKeyFile  string `yaml:"key"`
}

func (cfg *RemoteSyslogConfig) UnmarshalYAML(node *yaml.Node) error {
	type wire struct {
		Enabled       bool                  `yaml:"enabled"`
		ForwardDebug  bool                  `yaml:"forward_debug"`
		Address       string                `yaml:"address"`
		Transport     string                `yaml:"transport"`
		AppName       string                `yaml:"app_name"`
		Facility      string                `yaml:"facility"`
		QueueCapacity int                   `yaml:"queue_capacity"`
		TLS           RemoteSyslogTLSConfig `yaml:"tls"`
	}
	var decoded wire
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*cfg = RemoteSyslogConfig{
		Enabled: decoded.Enabled, ForwardDebug: decoded.ForwardDebug, Address: decoded.Address,
		Transport: decoded.Transport, AppName: decoded.AppName, Facility: decoded.Facility,
		QueueCapacity: decoded.QueueCapacity, TLSVerifyPeer: decoded.TLS.VerifyPeer,
		TLSCAFile: decoded.TLS.CAFile, TLSClientCert: decoded.TLS.ClientCertFile,
		TLSClientKey: decoded.TLS.ClientKeyFile,
		TLS:          decoded.TLS,
	}
	return nil
}

func (cfg RemoteSyslogConfig) MarshalYAML() (any, error) {
	type wire struct {
		Enabled       bool                  `yaml:"enabled"`
		ForwardDebug  bool                  `yaml:"forward_debug"`
		Address       string                `yaml:"address"`
		Transport     string                `yaml:"transport"`
		AppName       string                `yaml:"app_name"`
		Facility      string                `yaml:"facility"`
		QueueCapacity int                   `yaml:"queue_capacity"`
		TLS           RemoteSyslogTLSConfig `yaml:"tls"`
	}
	return wire{
		Enabled: cfg.Enabled, ForwardDebug: cfg.ForwardDebug, Address: cfg.Address,
		Transport: cfg.Transport, AppName: cfg.AppName, Facility: cfg.Facility,
		QueueCapacity: cfg.QueueCapacity,
		TLS:           RemoteSyslogTLSConfig{VerifyPeer: cfg.TLSVerifyPeer, CAFile: cfg.TLSCAFile, ClientCertFile: cfg.TLSClientCert, ClientKeyFile: cfg.TLSClientKey},
	}, nil
}

// LogDefaultsConfig contains values inherited by log kinds unless overridden.
type LogDefaultsConfig struct {
	Custom string `yaml:"custom"`
	Rotate string `yaml:"rotate"`
	Keep   string `yaml:"keep"`
}

// LogFileConfig configures one server log stream.
type LogFileConfig struct {
	Enabled          bool            `yaml:"enabled"`
	Filename         string          `yaml:"file"`
	Format           string          `yaml:"format"`
	Rotate           string          `yaml:"rotate"`
	Keep             string          `yaml:"keep"`
	Compress         *bool           `yaml:"compress"`
	Group            string          `yaml:"group"`
	Events           map[string]bool `yaml:"events"`
	IncludeUserAgent bool            `yaml:"include_user_agent"`
}

func EffectiveLogCompression(logs LoggingConfig, file LogFileConfig) bool {
	if file.Compress != nil {
		return *file.Compress
	}
	return logs.Compress
}

// WebUIConfig contains web UI settings
type WebUIConfig struct {
	Theme         string              `yaml:"theme"`
	Accent        string              `yaml:"accent"`
	Logo          string              `yaml:"-"`
	Favicon       string              `yaml:"-"`
	Notifications NotificationsConfig `yaml:"-"`
}

// NotificationsConfig contains notification settings
type NotificationsConfig struct {
	Enabled       bool     `yaml:"enabled"`
	Announcements []string `yaml:"announcements"`
}

// WebRobotsConfig contains robots.txt settings
type WebRobotsConfig struct {
	Allow []string `yaml:"allow"`
	Deny  []string `yaml:"deny"`
}

// WebSecurityConfig contains security settings
type WebSecurityConfig struct {
	Admin string `yaml:"admin"`
	CORS  string `yaml:"cors"`
}

var (
	current                *ServerConfig
	mu                     sync.RWMutex
	configPath             string
	configSecretsPath      string
	unsafeProtocolFilename = regexp.MustCompile(`[\\/\x00-\x1f\x7f]`)
)

// DefaultConfig returns the default configuration
func DefaultConfig() *ServerConfig {
	i2pDefaults := I2PConfig{Enabled: isApplicationContainer(), SAMAddress: ""}
	torDefaults := TorConfig{Enabled: true}
	return &ServerConfig{
		CLI:  CLIConfig{BinaryDownload: CLIBinaryDownloadConfig{}},
		Data: DataConfig{NVD: NVDDataConfig{URL: "https://nvd.nist.gov/feeds/json/cve/2.0"}, Trivy: TrivyDataConfig{Enabled: false, URL: "ghcr.io/aquasecurity/trivy-db:2"}},
		Tor:  torDefaults,
		I2P:  i2pDefaults,
		Server: ServerSettingsConfig{
			I18N:     InternationalizationConfig{DefaultLanguage: "en", AvailableLanguages: []string{"en", "es", "fr", "de", "it", "ar"}},
			Database: DatabaseConfig{Driver: "sqlite", Pool: DatabasePoolConfig{MaxOpen: 25, MaxIdle: 5, MaxLifetime: "5m", MaxIdleTime: "1m"}, Cache: DatabaseCacheConfig{SyncInterval: "30s", MaxAge: "1h"}},
			Cache:    CacheConfig{Type: "memory", Host: "localhost", Port: 6379, TLSSkipVerify: true, PoolSize: 10, MinIdle: 2, Timeout: "5s", Prefix: "zipcodes:", TTL: "1h"},
			Branding: BrandingConfig{Title: "Zipcodes API", Tagline: "United States ZIP code lookup", Description: "Search ZIP codes and explore their geographic data through a public API."},
			SEO: SEOConfig{
				Keywords: []string{}, TitleSeparator: " - ", MetaTags: map[string]string{},
				OpenGraph:    SEOOpenGraphConfig{Enabled: true, Type: "website"},
				Twitter:      SEOTwitterConfig{Enabled: true, Card: "summary_large_image"},
				Verification: SEOVerificationConfig{Custom: []SEOVerificationTag{}},
				Sitemap:      SEOSitemapConfig{MaxURLs: 50000}, Feed: SEOFeedConfig{MaxItems: 50},
			},
			CORS:          CORSConfig{AllowedOrigins: []string{"*"}, AllowCredentials: false, MaxAge: 86400},
			SSL:           SSLConfig{LetsEncrypt: LetsEncryptConfig{Domains: []string{}}},
			Notifications: ServerNotificationsConfig{WebUI: WebUINotificationConfig{Position: "top-right", Duration: 3, WarningDuration: 5}, Email: EmailNotificationConfig{SMTP: SMTPConfig{Port: 587, TLS: "auto"}, Events: []string{"backup_failed", "ssl_expiring", "ssl_renewal_failed", "security_alert", "scheduler_error", "update_installed", "update_failed", "update_staged", "maintenance_entered", "maintenance_recovered"}}, DatabaseError: DatabaseErrorNotificationConfig{Enabled: true, Failures: 3, Repeat: "24h"}, DiskLow: DiskLowNotificationConfig{Enabled: true, ThresholdPercent: 85, Repeat: "24h"}},
			Restore:       RestoreConfig{MaxArchiveSize: "20GB", MaxExpandedSize: "50GB", MaxFiles: 1000000, MaxPathLength: 4096},
			Scheduler: SchedulerConfig{Timezone: "America/New_York", CatchUpWindow: "1h", Tasks: map[string]ScheduledTaskConfig{
				"backup_daily":        {Enabled: true, Schedule: "0 2 * * *"},
				"backup_hourly":       {Enabled: false, Schedule: "@hourly"},
				"blocklist_update":    {Enabled: true, Schedule: "0 4 * * *", RetryOnFail: true, RetryDelay: "1h"},
				"cookie_key_rotation": {Enabled: true, Schedule: "20 3 * * *"},
				"cve_update":          {Enabled: true, Schedule: "0 5 * * *", RetryOnFail: true, RetryDelay: "5m"},
				"database_check":      {Enabled: true, Schedule: "@every 1m"},
				"disk_check":          {Enabled: true, Schedule: "@every 5m"},
				"geoip_update":        {Enabled: true, Schedule: "0 3 * * 0"},
				"healthcheck_self":    {Enabled: true, Schedule: "@every 5m"},
				"health_probe":        {Enabled: true, Schedule: "@every 30s"},
				"ip_block_cleanup":    {Enabled: true, Schedule: "@every 1m"},
				"i2p_health":          {Enabled: true, Schedule: "@every 10m"},
				"keyserver_retry":     {Enabled: true, Schedule: "@every 15m"},
				"log_rotation":        {Enabled: true, Schedule: "0 0 * * *"},
				"public_ip_refresh":   {Enabled: true, Schedule: "@every 12h"},
				"security_cleanup":    {Enabled: true, Schedule: "30 3 * * *"},
				"ssl_renewal":         {Enabled: true, Schedule: "0 3 * * *"},
				"token_cleanup":       {Enabled: true, Schedule: "@every 15m"},
				"tor_health":          {Enabled: true, Schedule: "@every 10m"},
				"update_check":        {Enabled: true, Schedule: "0 6 * * *"},
			}},
			Maintenance: MaintenanceConfig{
				SelfHealing: SelfHealingConfig{RetryInterval: "30s", MaxAttempts: 0},
				Cleanup:     MaintenanceCleanupConfig{DiskThreshold: 90, LogRetentionDays: 7},
				Notify:      MaintenanceNotifyConfig{OnEnter: true, OnExit: true},
			},
			Port:           "",
			SpecVersion:    SpecVersion,
			APIVersion:     "v1",
			FQDN:           "",
			Address:        "[::]",
			PIDFile:        true,
			Mode:           "production",
			Update:         UpdateConfig{Branch: "stable", DeferDays: 0},
			MaxRadiusMiles: 100,
			Tokens:         TokensConfig{MaxLinked: 25, CookieMaxAge: "1y"},
			Pages: PagesConfig{
				Contact: ContactPageConfig{
					Enabled:        true,
					Captcha:        "simple",
					SuccessMessage: "Thank you for your message. We'll respond soon.",
					Antispam: ContactAntispamConfig{
						Honeypot: true, MinFillSeconds: 3, MaxAgeSeconds: 43200,
						PerIP: 5, PerEmail: 3, Global: 60, Window: "1h",
						MaxLinks: 10, RejectMarkup: true, BlockedWords: []string{}, BlockedEmailDomains: []string{},
						Strikes: 3, BanHours: 24, ReviewMinSeconds: 2, ReviewMaxSeconds: 900, DuplicateWindowHours: 24,
					},
				},
				Help: HelpPagesConfig{Content: "Search United States ZIP codes by postal code, city, state, or geographic radius. The public lookup API is read-only and does not require a user account or API token.", MCP: "Zipcodes exposes ZIP lookup, search, autocomplete, city/state listing, nearby lookup, aggregate statistics, random records, the complete dataset, and GeoIP operations. Try asking: Find the ZIP code for Beverly Hills; list ZIP codes near 90210 within 10 miles; look up the caller's public IP location. ZIP records are read-only. Nearby search is bounded by the configured maximum radius. Local GeoIP lookup may be unavailable when its database files have not been downloaded."},
			},
			BaseURL:     "/",
			Limits:      RequestLimitsConfig{MaxBodySize: "10MB", MaxActiveRequests: defaultMaxActiveRequests(), ReadTimeout: "30s", WriteTimeout: "30s", IdleTimeout: "120s"},
			Compression: CompressionConfig{Enabled: true, Level: 5, Types: []string{"text/html", "text/css", "text/javascript", "application/json", "application/xml"}},
			GeoIP:       GeoIPConfig{DenyCountries: []string{}, AllowCountries: []string{}, UnknownBehavior: "allow", TorBehavior: "allow", Presets: map[string][]string{}, ContentRestrictions: map[string][]string{}},
			RateLimit: RateLimitConfig{
				Read:         RateLimitRule{Requests: 120, Window: 60},
				Write:        RateLimitRule{Requests: 10, Window: 60},
				Health:       RateLimitRule{Requests: 120, Window: 60},
				Strict:       RateLimitRule{Requests: 10, Window: 900},
				AuthFailures: AuthFailureRateLimitRule{Requests: 5, Window: 900, PrefixRequests: 20, GlobalRequests: 1000},
				GlobalBurst:  240,
			},
			TrustedProxies: TrustedProxiesConfig{Additional: []string{}, ClientIPHeader: "auto"},
			Metrics:        MetricsConfig{Enabled: true, RootAlias: true, IncludeSystem: true, IncludeRuntime: true, Loki: MetricsLoki{MaxEntries: 1000, MaxAge: "1h"}, DurationBuckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}, SizeBuckets: []float64{100, 1000, 10000, 100000, 1000000, 10000000}},
			Contact: ServerContactConfig{
				Admin:    ContactRoleConfig{Webhooks: map[string]string{}},
				Security: ContactRoleConfig{Email: "security@{fqdn}", Webhooks: map[string]string{}},
				Abuse:    ContactRoleConfig{Webhooks: map[string]string{}},
				General:  ContactRoleConfig{Webhooks: map[string]string{}},
			},
			Privacy: PrivacyConfig{
				Data:       PrivacyDataConfig{Sold: false, StoredOnServer: true, Sharing: []PrivacySharingEntry{{Condition: "security", When: "Requests are processed to prevent abuse and protect the service", Data: "Request IP address and security event metadata"}, {Condition: "email", When: "SMTP is configured and a visitor submits a contact or security report", Data: "The visitor's email address and submitted report"}, {Condition: "analytics", When: "Tracking configured (server.tracking.type set) and the visitor consents", Data: "Anonymized page views, browser type, and country"}}},
				Retention:  PrivacyRetentionConfig{Period: "", ExportAvailable: true, DeletionAvailable: true},
				Consent:    PrivacyConsentConfig{ShowUntilAcknowledged: true, Message: "We use essential cookies to operate this service. With your consent, preference cookies remember your settings and analytics cookies help improve the service. We store public ZIP code data and do not sell personal information.", MessageIfSold: "We use essential cookies to operate this service. With your consent, preference cookies remember your settings and analytics cookies help improve the service. See the Privacy Policy for information about data sharing.", Policy: PrivacyPolicyConfig{Text: "Privacy Policy", URL: "/server/privacy", Version: "1"}, Buttons: PrivacyButtonsConfig{Decline: "Decline", Accept: "I Agree"}, Position: "bottom", ShowPreferences: true, PreferencesText: "Manage Preferences"},
				Cookies:    PrivacyCookiesConfig{Essential: PrivacyCookieCategory{Enabled: true, Description: "Required for the site to function. Includes security and consent cookies."}, Preferences: PrivacyCookieCategory{Enabled: true, Description: "Remember settings such as theme, language and UI preferences. These cookies are written only with preference consent."}, Analytics: PrivacyCookieCategory{Enabled: true, Description: "Help the operator understand how visitors use this service.", DescriptionSuffixNotSold: "Analytics data is not sold.", DescriptionSuffixSold: "Analytics data may be shared as described in this policy."}},
				ThirdParty: PrivacyThirdPartyConfig{Services: []PrivacyThirdPartyService{}},
			},
			Logs: LoggingConfig{
				Level:    "",
				Custom:   "",
				Rotate:   "weekly,50MB",
				Keep:     "none",
				Defaults: LogDefaultsConfig{Rotate: "weekly,50MB", Keep: "none"},
				Access:   LogFileConfig{Filename: "access.log", Format: "apache", Rotate: "monthly"},
				Server:   LogFileConfig{Filename: "server.log", Format: "text"},
				Error:    LogFileConfig{Filename: "error.log", Format: "text"},
				Audit: LogFileConfig{Enabled: true, Format: "json", Rotate: "daily", Events: map[string]bool{
					"configuration": true, "security": true, "backup": true, "server": true,
				}, IncludeUserAgent: true, Filename: "audit.log"},
				Security: LogFileConfig{Filename: "security.log", Format: "fail2ban"},
				Debug:    LogFileConfig{Filename: "debug.log", Format: "text"},
				Protocol: map[string]map[string]LogFileConfig{
					"tor": {
						"access": {Filename: "tor-access.log", Format: "text"},
						"daemon": {Filename: "tor.log", Format: "text"},
						"error":  {Filename: "tor-error.log", Format: "text"},
					},
					"i2p": {
						"access": {Filename: "i2pd-access.log", Format: "text"},
						"daemon": {Filename: "i2pd.log", Format: "text"},
						"error":  {Filename: "i2pd-error.log", Format: "text"},
					},
					"email": {"delivery": {Filename: "mail.log", Format: "text"}},
				},
				Remote: RemoteLogConfig{
					Loki:   LokiLogConfig{Auth: LokiLogAuthConfig{Type: "none"}, Labels: map[string]string{"service": "zipcodes"}, BatchSize: 1000, FlushInterval: "1s", QueueCapacity: 10000},
					Syslog: RemoteSyslogConfig{Transport: "udp", AppName: "zipcodes", Facility: "user", QueueCapacity: 10000, TLSVerifyPeer: true},
				},
			},
			Security: SecurityConfig{IPBlock: IPBlockConfig{Addresses: []AllowlistEntry{}}, Blocklists: BlocklistsConfig{Enabled: true, AutoUpdate: true, Action: "reject", LogBlocked: true, ExtraSources: []BlocklistSourceConfig{}}, Reports: SecurityReportsConfig{RetentionDays: 365}},
		},
		WebUI: WebUIConfig{Theme: "dark"},
		WebRobots: WebRobotsConfig{
			Allow: []string{"/", "/api"},
			Deny:  []string{"/debug"},
		},
		WebSecurity: WebSecurityConfig{
			Admin: "",
			CORS:  "*",
		},
		Backup: BackupConfig{Retention: BackupRetentionConfig{MaxBackups: 1, MaxTotalSize: "10%"}},
		Web: WebConfig{
			CORS:          "*",
			UI:            WebUIConfig{Theme: "dark"},
			CSRF:          WebCSRFConfig{Enabled: true, Secure: "auto", ExemptPaths: []string{}},
			Robots:        WebRobotsConfig{Allow: []string{"/"}, Deny: []string{"/debug"}},
			Security:      WebPGPSecurityConfig{ReportURL: "", PublishPGPKey: true, Keyservers: []string{"keys.openpgp.org"}},
			LLMs:          WebLLMsConfig{IncludeEndpoints: true, CustomSections: []WebLLMsCustomSection{}},
			Announcements: WebAnnouncementsConfig{Enabled: true, Messages: []WebAnnouncement{}},
			HSTS:          WebHSTSConfig{Enabled: true, MaxAgeSeconds: 63072000, IncludeSubdomains: true, Preload: true},
			Reports:       WebReportsConfig{RateLimitPerMinute: 60, RateLimitPerIPBurst: 10},
			CSP:           WebCSPConfig{Enabled: true, ReportsEnabled: true, ReportsSampleRate: 1},
			Headers: WebHeadersConfig{
				COOP: "unsafe-none", COEP: "unsafe-none", CORP: "cross-origin",
				CrossDomainPolicies: "none", HonorSecGPC: true, SecFetchValidation: true, ServerTimingInDebugOnly: true,
				ClearSiteData: WebClearSiteDataConfig{OnTokenRevocation: true, OnConsentWithdrawal: true},
				NEL:           WebNELConfig{Enabled: true, MaxAgeSeconds: 2592000, IncludeSubdomains: true, SampleRate: 1},
			},
		},
	}
}

// Load loads configuration from a YAML file.
func LoadFile(path string) (*ServerConfig, error) {
	originalPath := path
	resolvedPath, resolveErr := projectpaths.ResolveAppFileTarget(path)
	if resolveErr != nil {
		return nil, fmt.Errorf("resolve configuration file: %w", resolveErr)
	}
	path = resolvedPath
	if filepath.Clean(originalPath) != filepath.Clean(path) {
		log.Printf("INFO: resolved app path %s -> %s", originalPath, path)
	}
	originalSecretsPath := filepath.Join(filepath.Dir(path), "secrets.yml")
	secretsPath, resolveErr := projectpaths.ResolveAppFileTarget(originalSecretsPath)
	if resolveErr != nil {
		return nil, fmt.Errorf("resolve secrets file: %w", resolveErr)
	}
	if filepath.Clean(originalSecretsPath) != filepath.Clean(secretsPath) {
		log.Printf("INFO: resolved app path %s -> %s", originalSecretsPath, secretsPath)
	}
	return LoadFileAtResolvedPaths(path, secretsPath)
}

// LoadFileAtResolvedPaths loads configuration using paths already pinned by the caller.
func LoadFileAtResolvedPaths(path, secretsPath string) (*ServerConfig, error) {
	mu.Lock()
	defer mu.Unlock()
	finishWarnings := beginInvalidTypeWarningScope()
	defer finishWarnings()
	info, statErr := os.Stat(path)
	if statErr == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("configuration path %s is not a regular file", filepath.Base(path))
	}
	if statErr != nil && !os.IsNotExist(statErr) {
		return nil, fmt.Errorf("inspect configuration path: %w", statErr)
	}
	firstRun := os.IsNotExist(statErr)
	defaults := DefaultConfig()
	if firstRun {
		if value, ok := os.LookupEnv("I2P_ENABLED"); ok {
			defaults.I2P.Enabled = ParseBoolOrDefault("I2P_ENABLED", value, defaults.I2P.Enabled)
		}
	}

	configPath = path
	configSecretsPath = secretsPath

	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := saveConfig(defaults, path); err != nil {
			return nil, fmt.Errorf("failed to create default config: %w", err)
		}
	}

	if err := os.Chmod(path, 0o600); err != nil {
		log.Printf("Warning: could not secure config file %s: %v", path, err)
	}
	data, err := os.ReadFile(path)
	configUnavailable := err != nil
	if configUnavailable {
		log.Printf("ERROR: could not read configuration file %s; ignoring its layer: %v", path, err)
	}

	defaultData, err := yaml.Marshal(defaults)
	if err != nil {
		return nil, fmt.Errorf("failed to encode default config: %w", err)
	}
	var defaultValues map[string]any
	if err := yaml.Unmarshal(defaultData, &defaultValues); err != nil {
		return nil, fmt.Errorf("failed to decode default config: %w", err)
	}
	values := cloneYAMLMap(defaultValues)
	configParsed := true
	if !configUnavailable {
		if mainValues, parseErr := decodeConfigMap(data, path, false); parseErr != nil {
			log.Printf("Warning: ignoring invalid config file %s", filepath.Base(path))
			configParsed = false
		} else {
			mergeConfigMap(values, mainValues, defaultValues)
		}
	} else {
		configParsed = false
	}
	dropInDir := projectpaths.ResolveConfigDropInDir(filepath.Dir(path))
	if err := mergeDropInConfigWithWarnings(values, defaultValues, dropInDir, false); err != nil {
		return nil, err
	}
	if !configUnavailable {
		warnUnknownConfigFile(path, ServerConfig{})
	}
	warnUnknownConfigFile(secretsPath, SecretsConfig{})
	warnUnknownConfigDropins(dropInDir, ServerConfig{})
	if !configUnavailable {
		// Re-read inputs after unknown-key cleanup so this load uses the same
		// values that the next startup will read.
		data, err = os.ReadFile(path)
		if err != nil {
			configUnavailable = true
			log.Printf("ERROR: could not read configuration file %s after key cleanup; ignoring its layer: %v", path, err)
		}
	}
	values = cloneYAMLMap(defaultValues)
	if configUnavailable {
		configParsed = false
	} else {
		if mainValues, parseErr := decodeConfigMap(data, path, true); parseErr != nil {
			log.Printf("Warning: ignoring invalid config file %s", filepath.Base(path))
			configParsed = false
		} else {
			normalizeEmailEventsSource(mainValues, path)
			mergeConfigMap(values, mainValues, defaultValues)
		}
	}
	dropInDir = projectpaths.ResolveConfigDropInDir(filepath.Dir(path))
	if err := mergeDropInConfig(values, defaultValues, dropInDir); err != nil {
		return nil, err
	}
	rawValues := cloneYAMLMap(values)
	secrets, err := loadSecrets(secretsPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load secrets: %w", err)
	}
	values = expandConfigEnvironmentValues(values).(map[string]any)
	if !secrets.Unavailable {
		if changed := moveContactWebhookURLsToSecrets(values, &secrets); changed {
			if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
				return nil, fmt.Errorf("secure contact webhook URLs: %w", err)
			}
			if configParsed {
				if err := scrubContactWebhookURLs(path); err != nil {
					return nil, fmt.Errorf("remove webhook URLs from server.yml: %w", err)
				}
				if err := scrubContactWebhookURLsDir(dropInDir); err != nil {
					return nil, fmt.Errorf("remove webhook URLs from config drop-ins: %w", err)
				}
			}
		}
	}
	operatorTokenSecret := takeNestedString(values, "server", "operator_token")
	takeNestedString(rawValues, "server", "operator_token")
	captchaSecret := takeNestedString(values, "page", "contact", "captcha", "secret_key")
	takeNestedString(rawValues, "page", "contact", "captcha", "secret_key")
	if !secrets.Unavailable && operatorTokenSecret != "" && containsString(secrets.GeneratedKeys, "server.operator_token") {
		secrets.Server.Token = operatorTokenSecret
		secrets.InvalidToken = !ValidOperatorToken(operatorTokenSecret)
		if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
			return nil, fmt.Errorf("secure operator token: %w", err)
		}
	}
	if configParsed && !secrets.Unavailable && captchaSecret != "" {
		if err := scrubCaptchaSecret(path); err != nil {
			return nil, fmt.Errorf("remove captcha secret from server.yml: %w", err)
		}
		if err := scrubCaptchaSecretDir(dropInDir); err != nil {
			return nil, fmt.Errorf("remove captcha secret from config drop-ins: %w", err)
		}
	}
	databaseURLSecret := ""
	if candidate := nestedString(values, "db", "url"); databaseURLHasCredential(candidate) {
		databaseURLSecret = takeNestedString(rawValues, "db", "url")
		setNestedString(values, "", "db", "url")
	}
	if databaseURL := nestedString(values, "db", "url"); databaseURL != "" {
		cleanURL, _, _, changed, removedOptions := normalizeLibSQLURLToken(databaseURL)
		if changed {
			setNestedString(values, cleanURL, "db", "url")
			logRemovedLibSQLQueryOptions("db.url", removedOptions)
		}
	}
	cachePasswordSecret := takeNestedString(rawValues, "db", "cache", "password")
	takeNestedString(values, "db", "cache", "password")
	cacheURLSecret := ""
	if candidate := nestedString(values, "db", "cache", "url"); databaseURLHasCredential(candidate) {
		cacheURLSecret = takeNestedString(rawValues, "db", "cache", "url")
		setNestedString(values, "", "db", "cache", "url")
	}
	if configParsed && !secrets.Unavailable {
		if err := scrubDatabaseURL(path); err != nil {
			return nil, fmt.Errorf("remove credential URL from server.yml: %w", err)
		}
		if err := scrubDatabaseURLDir(dropInDir); err != nil {
			return nil, fmt.Errorf("remove credential URL from config drop-ins: %w", err)
		}
		if err := scrubCacheCredentials(path); err != nil {
			return nil, fmt.Errorf("remove cache credentials from server.yml: %w", err)
		}
		if err := scrubCacheCredentialsDir(dropInDir); err != nil {
			return nil, fmt.Errorf("remove cache credentials from config drop-ins: %w", err)
		}
	}
	validationSources := configValidationSources(path)
	normalizeSMTPPort(values, validationSources)
	normalizeSecurityIPPolicyEntries(values, validationSources)
	normalizeInvalidConfigTypes(values, defaultValues, reflect.TypeOf(ServerConfig{}), path, dropInDir)
	values = NormalizeBooleanValuesWithSources(values, ServerConfig{}, defaults, configValidationSources(path))
	mergedData, err := yaml.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("failed to encode merged config: %w", err)
	}
	cfg := DefaultConfig()
	if err := yaml.Unmarshal(mergedData, cfg); err != nil {
		log.Printf("Warning: ignoring invalid merged config")
		cfg = defaults
	}
	cfg.Runtime.FirstRun = firstRun
	cfg.Runtime.ConfigurationDegraded = configUnavailable || secrets.Unavailable || secrets.InvalidToken
	cfg.Runtime.ConfigOverrides = collectConfigOverrides(path)
	syncConfigAliases(cfg)
	runtimeSecrets := expandSecretsEnvironment(secrets)
	applySecretContactWebhookURLs(cfg, runtimeSecrets)
	if !secrets.Unavailable {
		webhookSecretsChanged, err := ensureContactWebhookSecrets(&secrets, cfg.Server.Contact)
		if err != nil {
			return nil, fmt.Errorf("secure contact webhook secrets: %w", err)
		}
		if webhookSecretsChanged {
			if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
				return nil, fmt.Errorf("persist contact webhook secrets: %w", err)
			}
		}
	}
	if !secrets.Unavailable && captchaSecret != "" && secrets.Server.Pages.Contact.CaptchaSecretKey == "" {
		secrets.Server.Pages.Contact.CaptchaSecretKey = captchaSecret
		if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
			return nil, fmt.Errorf("secure captcha secret: %w", err)
		}
	}
	databaseSecretChanged := false
	if !secrets.Unavailable && databaseURLSecret != "" && secrets.Server.Database.URL == "" {
		secrets.Server.Database.URL = databaseURLSecret
		databaseSecretChanged = true
	}
	var databaseURLToken string
	var databaseURLTokenFound bool
	var databaseURLChanged bool
	var removedOptions []string
	if !secrets.Unavailable {
		secrets.Server.Database.URL, databaseURLToken, databaseURLTokenFound, databaseURLChanged, removedOptions = normalizeLibSQLURLToken(secrets.Server.Database.URL)
		logRemovedLibSQLQueryOptions("db.url", removedOptions)
	}
	databaseSecretChanged = databaseSecretChanged || databaseURLChanged
	if databaseSecretChanged {
		if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
			return nil, fmt.Errorf("secure database connection URL: %w", err)
		}
	}
	if !secrets.Unavailable && cachePasswordSecret != "" && secrets.Server.Cache.Password == "" {
		secrets.Server.Cache.Password = cachePasswordSecret
	}
	if !secrets.Unavailable && cacheURLSecret != "" && secrets.Server.Cache.URL == "" {
		secrets.Server.Cache.URL = cacheURLSecret
	}
	if !secrets.Unavailable && ((cachePasswordSecret != "" && secrets.Server.Cache.Password == cachePasswordSecret) || (cacheURLSecret != "" && secrets.Server.Cache.URL == cacheURLSecret)) {
		if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
			return nil, fmt.Errorf("secure cache credentials: %w", err)
		}
	}
	runtimeSecrets = expandSecretsEnvironment(secrets)
	effectiveDatabaseURL, queryToken, tokenFound, urlChanged, removedRuntimeOptions := normalizeLibSQLURLToken(runtimeSecrets.Server.Database.URL)
	if urlChanged {
		runtimeSecrets.Server.Database.URL = effectiveDatabaseURL
		logRemovedLibSQLQueryOptions("db.url", removedRuntimeOptions)
	}
	if tokenFound && !databaseURLTokenFound {
		databaseURLToken = queryToken
		databaseURLTokenFound = true
	}
	if !secrets.Unavailable && databaseURLTokenFound {
		existingToken := strings.TrimSpace(runtimeSecrets.Server.Database.Token)
		switch {
		case existingToken == "" && strings.TrimSpace(databaseURLToken) != "":
			secrets.Server.Database.Token = databaseURLToken
			runtimeSecrets.Server.Database.Token = databaseURLToken
			if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
				return nil, fmt.Errorf("secure libSQL token from database URL: %w", err)
			}
		case existingToken != "" && strings.TrimSpace(databaseURLToken) != "" && existingToken != databaseURLToken:
			log.Print("Warning: db.token is already set; dropping the token from db.url")
		}
	}
	cfg.Secrets = runtimeSecrets
	applySecretDNSCredentials(cfg)
	if runtimeSecrets.Server.Database.URL != "" {
		cfg.Server.Database.URL = runtimeSecrets.Server.Database.URL
	}
	if runtimeSecrets.Server.Cache.Password != "" {
		cfg.Server.Cache.Password = runtimeSecrets.Server.Cache.Password
	}
	if runtimeSecrets.Server.Cache.URL != "" {
		cfg.Server.Cache.URL = runtimeSecrets.Server.Cache.URL
	}
	if cfg.Server.Contact.Security.Email == "security@{fqdn}" {
		if strings.TrimSpace(cfg.Server.FQDN) == "" {
			cfg.Server.FQDN = resolveConfigFQDN()
		}
		if strings.TrimSpace(cfg.Server.FQDN) == "" {
			cfg.Server.Contact.Security.Email = ""
		} else {
			cfg.Server.Contact.Security.Email = "security@" + strings.TrimSpace(cfg.Server.FQDN)
		}
	}
	applySMTPEnvironment(cfg)

	validateConfigWithSources(cfg, path)
	if err := initializeRandomizedSchedules(cfg, path, configParsed && !configUnavailable, firstRun); err != nil {
		return nil, err
	}
	databaseEnv := readDatabaseEnvironment()
	if firstRun && !secrets.Unavailable {
		driver := databaseEnv.typeValue
		savedURL := cfg.Server.Database.URL
		if cfg.Secrets.Server.Database.URL != "" {
			savedURL = cfg.Secrets.Server.Database.URL
		}
		if connectionURL := strings.TrimSpace(os.Getenv("DATABASE_URL")); connectionURL != "" && savedURL == "" {
			if len(databaseEnv.separate) > 0 {
				log.Printf("Warning: DATABASE_URL takes precedence; ignoring %s", strings.Join(databaseEnv.separate, ", "))
			}
			connectionURL, queryToken, queryTokenFound, _, removedOptions := normalizeLibSQLURLToken(connectionURL)
			logRemovedLibSQLQueryOptions("DATABASE_URL", removedOptions)
			if queryTokenFound {
				existingToken := strings.TrimSpace(runtimeSecrets.Server.Database.Token)
				switch {
				case existingToken == "" && strings.TrimSpace(queryToken) != "":
					secrets.Server.Database.Token = queryToken
					runtimeSecrets.Server.Database.Token = queryToken
					cfg.Secrets.Server.Database.Token = queryToken
					if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
						return nil, fmt.Errorf("secure libSQL token from DATABASE_URL: %w", err)
					}
				case existingToken != "" && strings.TrimSpace(queryToken) != "" && existingToken != queryToken:
					log.Print("Warning: db.token is already set; dropping the token from DATABASE_URL")
				}
			}
			if inferred := databaseDriverFromURL(connectionURL); inferred != "" {
				if driver != "" && NormalizeDatabaseDriver(driver) != inferred && len(databaseEnv.separate) == 0 {
					log.Printf("Warning: DATABASE_URL scheme selects database driver %s; ignoring DB_TYPE", inferred)
				}
				cfg.Server.Database.Driver = inferred
			} else if driver != "" {
				cfg.Server.Database.Driver = databaseDriverFromEnvironmentOrDefaultNamed(driver, defaults.Server.Database.Driver, "DB_TYPE")
			}
			if databaseURLHasCredential(connectionURL) {
				secrets.Server.Database.URL = connectionURL
				runtimeSecrets = expandSecretsEnvironment(secrets)
				cfg.Secrets = runtimeSecrets
				cfg.Server.Database.URL = ""
				if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
					return nil, fmt.Errorf("save initial database URL secret: %w", err)
				}
			} else {
				cfg.Server.Database.URL = connectionURL
			}
			if err := saveConfig(cfg, path); err != nil {
				return nil, fmt.Errorf("save initial database connection: %w", err)
			}
			if secrets.Server.Database.URL != "" {
				cfg.Server.Database.URL = runtimeSecrets.Server.Database.URL
			}
		} else if len(databaseEnv.separate) > 0 && savedURL == "" {
			selectedDriver := driver
			if selectedDriver != "" {
				selectedDriver = databaseDriverFromEnvironmentOrDefaultNamed(selectedDriver, defaults.Server.Database.Driver, "DB_TYPE")
			}
			if selectedDriver == "" && databaseHostImpliesSQLite(databaseEnv.host) {
				selectedDriver = "sqlite"
			}
			databaseTypeMissing := selectedDriver == "" && databaseEnv.host != ""
			if selectedDriver == "" && databaseEnv.host != "" {
				log.Print("Error: DB_HOST requires DB_TYPE when it is not a SQLite file path")
				selectedDriver = "libsql"
				cfg.Server.Database.URL = "invalid://database-type-required"
			} else if selectedDriver == "" {
				selectedDriver = defaults.Server.Database.Driver
			}
			cfg.Server.Database.Driver = selectedDriver
			switch selectedDriver {
			case "sqlite":
				if databaseEnv.host != "" {
					if !databaseHostImpliesSQLite(databaseEnv.host) {
						log.Print("Error: DB_HOST for SQLite must be a file URL or absolute path")
						cfg.Server.Database.URL = "invalid://sqlite-host-required"
					} else {
						cfg.Server.Database.URL = databaseEnv.host
					}
				}
				if databaseEnv.token != "" {
					log.Print("Warning: DB_TOKEN is only used by libSQL; ignoring DB_TOKEN")
				}
			case "libsql":
				if databaseEnv.host != "" && !databaseTypeMissing {
					cfg.Server.Database.URL = databaseURLFromHost(selectedDriver, databaseEnv.host)
				}
				if databaseEnv.token != "" {
					currentToken := strings.TrimSpace(cfg.Secrets.Server.Database.Token)
					switch {
					case currentToken == "":
						secrets.Server.Database.Token = databaseEnv.token
						cfg.Secrets.Server.Database.Token = databaseEnv.token
						if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
							return nil, fmt.Errorf("save initial database token: %w", err)
						}
					case currentToken != databaseEnv.token:
						log.Print("Warning: DB_TOKEN differs from saved db.token; ignoring DB_TOKEN")
					}
				}
			}
			ignored := append([]string(nil), databaseEnv.ignored...)
			if selectedDriver != "libsql" && databaseEnv.token != "" {
				ignored = append(ignored, "DB_TOKEN")
			}
			if len(ignored) > 0 {
				log.Printf("Warning: ignoring unsupported database environment settings: %s", strings.Join(ignored, ", "))
			}
			if err := saveConfig(cfg, path); err != nil {
				return nil, fmt.Errorf("save initial database settings: %w", err)
			}
		} else if savedURL != "" {
			if environmentURL := strings.TrimSpace(os.Getenv("DATABASE_URL")); environmentURL != "" && environmentURL != savedURL {
				log.Print("Warning: DATABASE_URL is init-only and differs from the saved database URL; ignoring it")
			}
			if ignored := differingDatabaseEnvironmentNames(cfg.Server.Database, cfg.Secrets.Server.Database.Token, databaseEnv); len(ignored) > 0 {
				log.Printf("Warning: database environment settings are init-only; ignoring %s", strings.Join(ignored, ", "))
			}
		}
	} else {
		if environmentURL := strings.TrimSpace(os.Getenv("DATABASE_URL")); environmentURL != "" && environmentURL != cfg.Server.Database.URL && environmentURL != cfg.Secrets.Server.Database.URL {
			log.Print("Warning: DATABASE_URL is init-only and differs from the saved database URL; ignoring it")
		}
		if ignored := differingDatabaseEnvironmentNames(cfg.Server.Database, cfg.Secrets.Server.Database.Token, databaseEnv); len(ignored) > 0 {
			log.Printf("Warning: database environment settings are init-only; ignoring %s", strings.Join(ignored, ", "))
		}
	}
	savedCacheURL := cfg.Server.Cache.URL
	if cfg.Secrets.Server.Cache.URL != "" {
		savedCacheURL = cfg.Secrets.Server.Cache.URL
	}
	cacheEnv := readCacheEnvironment()
	if firstRun && !secrets.Unavailable {
		if cacheEnv.URL != "" && len(cacheEnv.SeparateNames) > 0 {
			log.Printf("Warning: CACHE_URL takes precedence; ignoring %s", strings.Join(cacheEnv.SeparateNames, ", "))
		}
		if savedCacheURL == "" {
			switch {
			case cacheEnv.URL != "":
				if inferred := cacheTypeFromURL(cacheEnv.URL); inferred != "" {
					cfg.Server.Cache.Type = inferred
				}
				if databaseURLHasCredential(cacheEnv.URL) {
					secrets.Server.Cache.URL = cacheEnv.URL
					cfg.Server.Cache.URL = ""
				} else {
					cfg.Server.Cache.URL = cacheEnv.URL
				}
				if err := saveConfig(cfg, path); err != nil {
					return nil, fmt.Errorf("save initial cache connection: %w", err)
				}
				if secrets.Server.Cache.URL != "" {
					if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
						return nil, fmt.Errorf("save initial cache URL secret: %w", err)
					}
				}
			case len(cacheEnv.SeparateNames) > 0:
				applyCacheEnvironment(cfg, &secrets, cacheEnv, defaults.Server.Cache)
				if cacheEnv.Password != "" {
					if err := writeSecretsAtomic(secretsPath, secrets); err != nil {
						return nil, fmt.Errorf("save initial cache password: %w", err)
					}
				}
				if err := saveConfig(cfg, path); err != nil {
					return nil, fmt.Errorf("save initial cache connection: %w", err)
				}
			}
		}
	} else if names := differingCacheEnvironmentNames(cfg.Server.Cache, cfg.Secrets.Server.Cache, cacheEnv); len(names) > 0 {
		log.Printf("Warning: cache connection environment variables are init-only and differ from the saved settings; ignoring %s", strings.Join(names, ", "))
	}
	cacheSecrets := expandSecretsEnvironment(secrets).Server.Cache
	cfg.Secrets.Server.Cache = cacheSecrets
	if cacheSecrets.URL != "" {
		cfg.Server.Cache.URL = cacheSecrets.URL
	}
	if cacheSecrets.Password != "" {
		cfg.Server.Cache.Password = cacheSecrets.Password
	}
	current = cfg
	return cfg, nil
}

type cacheEnvironment struct {
	URL           string
	Type          string
	Host          string
	Port          string
	DB            string
	User          string
	Password      string
	SeparateNames []string
}

type randomizedScheduleDefault struct {
	task         string
	defaultValue string
	weekdayOnly  bool
}

var randomizedScheduleDefaults = []randomizedScheduleDefault{
	{task: "geoip_update", defaultValue: "0 3 * * 0", weekdayOnly: true},
	{task: "blocklist_update", defaultValue: "0 4 * * *"},
	{task: "cve_update", defaultValue: "0 5 * * *"},
	{task: "update_check", defaultValue: "0 6 * * *"},
}

func initializeRandomizedSchedules(cfg *ServerConfig, path string, persist, freshInstall bool) error {
	if cfg.Server.Scheduler.Tasks == nil {
		cfg.Server.Scheduler.Tasks = make(map[string]ScheduledTaskConfig)
	}
	var sources []string
	if persist && !freshInstall {
		dropins, err := configDropins(projectpaths.ResolveConfigDropInDir(filepath.Dir(path)))
		if err != nil {
			return fmt.Errorf("read scheduler configuration sources: %w", err)
		}
		sources = append([]string{path}, dropins...)
	}
	for _, definition := range randomizedScheduleDefaults {
		task := cfg.Server.Scheduler.Tasks[definition.task]
		if strings.TrimSpace(task.Schedule) != definition.defaultValue {
			continue
		}
		if !freshInstall && scheduleWasExplicit(path, sources, definition) {
			continue
		}
		schedule, err := randomizedDailySchedule(definition.weekdayOnly)
		if err != nil {
			return fmt.Errorf("generate %s schedule: %w", definition.task, err)
		}
		if persist {
			if err := persistSettingInFile(path, []string{"scheduler", definition.task, "schedule"}, schedule, true); err != nil {
				return fmt.Errorf("save randomized %s schedule: %w", definition.task, err)
			}
		}
		task.Schedule = schedule
		cfg.Server.Scheduler.Tasks[definition.task] = task
	}
	return nil
}

func scheduleWasExplicit(path string, dropins []string, definition randomizedScheduleDefault) bool {
	explicit := false
	for _, source := range append([]string{path}, dropins...) {
		data, err := os.ReadFile(source)
		if err != nil {
			continue
		}
		values, err := decodeYAMLMap(data)
		if err != nil {
			continue
		}
		value, exists := getPath(values, []string{"scheduler", definition.task, "schedule"})
		if !exists || value == nil {
			continue
		}
		raw, ok := value.(string)
		explicit = ok && strings.TrimSpace(raw) == definition.defaultValue
	}
	return explicit
}

func randomizedDailySchedule(weekly bool) (string, error) {
	minuteOffset, err := rand.Int(rand.Reader, big.NewInt(180))
	if err != nil {
		return "", err
	}
	minuteOfDay := randomizedScheduleMinuteOfDay(int(minuteOffset.Int64()))
	weekday := "*"
	if weekly {
		weekday = "0"
	}
	return fmt.Sprintf("%d %d * * %s", minuteOfDay%60, minuteOfDay/60, weekday), nil
}

func randomizedScheduleMinuteOfDay(index int) int {
	return 180 + index
}

func persistSettingInFile(path string, setting []string, value any, allowBaseSymlink bool) error {
	if !allowBaseSymlink {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("configuration source %s is a read-only symlink", filepath.Base(path))
		}
	}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var document yaml.Node
	if len(data) > 0 {
		if err := yaml.Unmarshal(data, &document); err != nil {
			return invalidYAMLFileError(path)
		}
	}
	if len(document.Content) == 0 {
		document.Kind = yaml.DocumentNode
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	valueData, err := yaml.Marshal(value)
	if err != nil {
		return err
	}
	var encodedValue yaml.Node
	if err := yaml.Unmarshal(valueData, &encodedValue); err != nil || len(encodedValue.Content) == 0 {
		return fmt.Errorf("encode configuration setting")
	}
	setYAMLNodePath(document.Content[0], setting, encodedValue.Content[0])
	encoded, err := marshalYAMLIndent(&document)
	if err != nil {
		return err
	}
	return writePrivateAtomic(path, encoded)
}

func readCacheEnvironment() cacheEnvironment {
	env := cacheEnvironment{
		URL:      strings.TrimSpace(os.Getenv("CACHE_URL")),
		Type:     strings.TrimSpace(os.Getenv("CACHE_TYPE")),
		Host:     strings.TrimSpace(os.Getenv("CACHE_HOST")),
		Port:     strings.TrimSpace(os.Getenv("CACHE_PORT")),
		DB:       strings.TrimSpace(os.Getenv("CACHE_DB")),
		User:     strings.TrimSpace(os.Getenv("CACHE_USER")),
		Password: os.Getenv("CACHE_PASSWORD"),
	}
	for _, item := range []struct {
		name  string
		value string
	}{
		{name: "CACHE_TYPE", value: env.Type},
		{name: "CACHE_HOST", value: env.Host},
		{name: "CACHE_PORT", value: env.Port},
		{name: "CACHE_DB", value: env.DB},
		{name: "CACHE_USER", value: env.User},
		{name: "CACHE_PASSWORD", value: env.Password},
	} {
		if item.value != "" {
			env.SeparateNames = append(env.SeparateNames, item.name)
		}
	}
	return env
}

func applyCacheEnvironment(cfg *ServerConfig, secrets *SecretsConfig, env cacheEnvironment, defaults CacheConfig) {
	cache := &cfg.Server.Cache
	if env.Type != "" {
		switch value := strings.ToLower(env.Type); value {
		case "valkey", "redis", "memory", "none":
			cache.Type = value
		default:
			log.Print("Warning: invalid CACHE_TYPE; using the default cache type")
			cache.Type = defaults.Type
		}
	} else if env.Host != "" {
		cache.Type = "valkey"
	}
	if env.Host != "" {
		if strings.HasPrefix(strings.ToLower(env.Host), "unix://") {
			cache.Host = env.Host
			cache.Type = "valkey"
		} else {
			cache.Host = env.Host
		}
	}
	unixSocket := strings.HasPrefix(strings.ToLower(env.Host), "unix://")
	if env.Port != "" && !unixSocket {
		port, err := strconv.Atoi(env.Port)
		if err != nil || port < 1 || port > 65535 {
			log.Print("Warning: invalid CACHE_PORT; using the default cache port")
			cache.Port = defaults.Port
		} else {
			cache.Port = port
		}
	}
	if env.DB != "" {
		database, err := strconv.Atoi(env.DB)
		if err != nil || database < 0 {
			log.Print("Warning: invalid CACHE_DB; using the default cache database")
			cache.DB = defaults.DB
		} else {
			cache.DB = database
		}
	}
	if env.User != "" {
		cache.Username = env.User
	}
	if env.Password != "" {
		secrets.Server.Cache.Password = env.Password
	}
}

func differingCacheEnvironmentNames(cache CacheConfig, secret SecretCacheConfig, env cacheEnvironment) []string {
	var differing []string
	if env.URL != "" && env.URL != cache.URL && env.URL != secret.URL {
		differing = append(differing, "CACHE_URL")
	}
	if env.Type != "" && !strings.EqualFold(env.Type, cache.Type) {
		differing = append(differing, "CACHE_TYPE")
	}
	if env.Host != "" {
		if env.Host != cache.Host {
			differing = append(differing, "CACHE_HOST")
		}
	}
	if env.Port != "" && !strings.HasPrefix(strings.ToLower(env.Host), "unix://") {
		if port, err := strconv.Atoi(env.Port); err != nil || port != cache.Port {
			differing = append(differing, "CACHE_PORT")
		}
	}
	if env.DB != "" {
		if database, err := strconv.Atoi(env.DB); err != nil || database != cache.DB {
			differing = append(differing, "CACHE_DB")
		}
	}
	if env.User != "" && env.User != cache.Username {
		differing = append(differing, "CACHE_USER")
	}
	if env.Password != "" && env.Password != cache.Password && env.Password != secret.Password {
		differing = append(differing, "CACHE_PASSWORD")
	}
	return differing
}

func warnUnknownConfigDropins(directory string, schema any) {
	paths, err := configDropins(directory)
	if err != nil {
		log.Printf("Warning: could not inspect configuration drop-in keys")
		return
	}
	for _, path := range paths {
		warnUnknownConfigFile(path, schema)
	}
}

// SetConfigFilePath selects the config file used by runtime persistence helpers.
func SetConfigFilePath(path string) {
	mu.Lock()
	configPath = path
	mu.Unlock()
}

func databaseDriverFromURL(value string) string {
	value = strings.TrimSpace(value)
	if !strings.Contains(value, "://") {
		if parsed, ok := parseNativePostgresConnection(value); ok && parsed.Host != "" {
			return "postgres"
		}
		if parsed, err := msdsn.Parse(value); err == nil && strings.TrimSpace(parsed.Parameters[msdsn.Server]) != "" && strings.TrimSpace(parsed.Host) != "" {
			return "sqlserver"
		}
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "libsql", "https", "http":
		return "libsql"
	case "file":
		return "sqlite"
	case "postgres", "postgresql":
		return "postgres"
	case "mysql", "mariadb":
		return "mysql"
	case "sqlserver", "mssql":
		return "sqlserver"
	default:
		return ""
	}
}

func takeNestedString(root map[string]any, path ...string) string {
	if len(path) == 0 {
		return ""
	}
	current := root
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			return ""
		}
		current = next
	}
	value, _ := current[path[len(path)-1]].(string)
	delete(current, path[len(path)-1])
	return strings.TrimSpace(value)
}

func nestedString(root map[string]any, path ...string) string {
	current := root
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			return ""
		}
		current = next
	}
	value, _ := current[path[len(path)-1]].(string)
	return value
}

func setNestedString(root map[string]any, value string, path ...string) {
	if len(path) == 0 {
		return
	}
	current := root
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[key] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

func expandConfigEnvironment(value string) string {
	pattern := regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)
	return pattern.ReplaceAllStringFunc(value, func(reference string) string {
		match := pattern.FindStringSubmatch(reference)
		if current, ok := os.LookupEnv(match[1]); ok && (current != "" || match[2] == "") {
			return current
		}
		return match[2]
	})
}

func expandConfigEnvironmentValues(value any) any {
	switch typed := value.(type) {
	case string:
		return expandConfigEnvironment(typed)
	case map[string]any:
		for key, item := range typed {
			typed[key] = expandConfigEnvironmentValues(item)
		}
	case []any:
		for index, item := range typed {
			typed[index] = expandConfigEnvironmentValues(item)
		}
	}
	return value
}

func expandSecretsEnvironment(secrets SecretsConfig) SecretsConfig {
	data, err := yaml.Marshal(secrets)
	if err != nil {
		return secrets
	}
	var values map[string]any
	if yaml.Unmarshal(data, &values) != nil {
		return secrets
	}
	values = expandConfigEnvironmentValues(values).(map[string]any)
	data, err = yaml.Marshal(values)
	if err != nil {
		return secrets
	}
	var expanded SecretsConfig
	if yaml.Unmarshal(data, &expanded) != nil {
		return secrets
	}
	expanded.GeneratedKeys = secrets.GeneratedKeys
	expanded.Unavailable = secrets.Unavailable
	expanded.ErrorLine = secrets.ErrorLine
	expanded.InvalidToken = secrets.InvalidToken
	return expanded
}

func databaseURLHasCredential(value string) bool {
	value = strings.TrimSpace(value)
	if !strings.Contains(value, "://") {
		if parsed, ok := parseNativePostgresConnection(value); ok {
			return nativePostgresHasKey(value, "password") && parsed.Password != ""
		}
		if parsed, err := msdsn.Parse(value); err == nil && strings.TrimSpace(parsed.Parameters[msdsn.Server]) != "" {
			return strings.TrimSpace(parsed.Parameters[msdsn.Password]) != ""
		}
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}
	if parsed.User != nil {
		return true
	}
	query := parsed.Query()
	for key, values := range query {
		switch strings.ToLower(key) {
		case "authtoken", "auth_token", "jwt":
			return true
		case "token", "password", "pwd":
			for _, item := range values {
				if item != "" {
					return true
				}
			}
		}
	}
	return false
}

func normalizeLibSQLURLToken(value string) (string, string, bool, bool, []string) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return value, "", false, false, nil
	}
	switch strings.ToLower(parsed.Scheme) {
	case "libsql", "https", "http":
	default:
		return value, "", false, false, nil
	}
	if parsed.RawQuery == "" {
		return value, "", false, false, nil
	}
	remaining := make([]string, 0, strings.Count(parsed.RawQuery, "&"))
	removedOptions := make([]string, 0)
	token := ""
	tokenFound := false
	for _, part := range strings.Split(parsed.RawQuery, "&") {
		key := part
		encodedValue := ""
		if index := strings.IndexByte(part, '='); index >= 0 {
			key, encodedValue = part[:index], part[index+1:]
		}
		decodedKey, decodeErr := url.QueryUnescape(key)
		if decodeErr == nil && isLibSQLTokenQueryKey(decodedKey) {
			decodedValue, valueErr := url.QueryUnescape(encodedValue)
			if valueErr == nil && token == "" {
				token = decodedValue
			}
			tokenFound = true
			continue
		}
		removedOptions = append(removedOptions, decodedOrRawQueryKey(key))
	}
	parsed.RawQuery = strings.Join(remaining, "&")
	parsed.ForceQuery = false
	return parsed.String(), token, tokenFound, true, removedOptions
}

func decodedOrRawQueryKey(key string) string {
	decoded, err := url.QueryUnescape(key)
	if err != nil {
		return key
	}
	return decoded
}

func logRemovedLibSQLQueryOptions(setting string, options []string) {
	for _, option := range options {
		log.Printf("Warning: %s contains unsupported libSQL query option %q; removing it", setting, option)
	}
}

func isLibSQLTokenQueryKey(key string) bool {
	switch strings.ToLower(key) {
	case "authtoken", "auth_token", "jwt":
		return true
	default:
		return false
	}
}

func scrubDatabaseURLDir(directory string) error {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yml") && !strings.HasSuffix(entry.Name(), ".yaml")) {
			continue
		}
		if err := scrubDatabaseURL(filepath.Join(directory, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func moveContactWebhookURLsToSecrets(values map[string]any, secrets *SecretsConfig) bool {
	if secrets == nil {
		return false
	}
	contact, _ := values["contact"].(map[string]any)
	roles := []struct {
		name string
		keys *SecretContactRoleConfig
	}{
		{"admin", &secrets.Server.Contact.Admin},
		{"security", &secrets.Server.Contact.Security},
		{"abuse", &secrets.Server.Contact.Abuse},
		{"general", &secrets.Server.Contact.General},
	}
	changed := false
	for _, role := range roles {
		configured, _ := contact[role.name].(map[string]any)
		if configured == nil {
			continue
		}
		for key, raw := range configured {
			if !strings.HasPrefix(key, "webhooks_") {
				continue
			}
			endpoint, ok := raw.(string)
			if !ok || strings.TrimSpace(endpoint) == "" {
				continue
			}
			name := strings.TrimPrefix(key, "webhooks_")
			if role.keys.Webhooks == nil {
				role.keys.Webhooks = map[string]string{}
			}
			if strings.TrimSpace(role.keys.Webhooks[name]) == "" {
				role.keys.Webhooks[name] = endpoint
			}
			delete(configured, key)
			changed = true
		}
	}
	return changed
}

func scrubContactWebhookURLsDir(directory string) error {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || (filepath.Ext(entry.Name()) != ".yml" && filepath.Ext(entry.Name()) != ".yaml") {
			continue
		}
		if err := scrubContactWebhookURLs(filepath.Join(directory, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func scrubContactWebhookURLs(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return invalidYAMLFileError(path)
	}
	root := &document
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	contact := yamlMapValue(root, "contact")
	if contact == nil || contact.Kind != yaml.MappingNode {
		return nil
	}
	changed := false
	for roleIndex := 0; roleIndex+1 < len(contact.Content); roleIndex += 2 {
		role := contact.Content[roleIndex+1]
		if role.Kind != yaml.MappingNode {
			continue
		}
		for index := 0; index+1 < len(role.Content); index += 2 {
			if strings.HasPrefix(role.Content[index].Value, "webhooks_") {
				role.Content = append(role.Content[:index], role.Content[index+2:]...)
				index -= 2
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	return writePrivateAtomic(path, output.Bytes())
}

func scrubDatabaseURL(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return invalidYAMLFileError(path)
	}
	root := &document
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	node := root
	node = yamlMapValue(node, "db")
	if node == nil {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == "url" {
			if !databaseURLHasCredential(node.Content[index+1].Value) {
				return nil
			}
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			var output bytes.Buffer
			encoder := yaml.NewEncoder(&output)
			encoder.SetIndent(2)
			if err := encoder.Encode(&document); err != nil {
				return err
			}
			if err := encoder.Close(); err != nil {
				return err
			}
			return writePrivateAtomic(path, output.Bytes())
		}
	}
	return nil
}

func scrubCacheCredentialsDir(directory string) error {
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yml") && !strings.HasSuffix(entry.Name(), ".yaml")) {
			continue
		}
		if err := scrubCacheCredentials(filepath.Join(directory, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func scrubCacheCredentials(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return invalidYAMLFileError(path)
	}
	root := &document
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	node := yamlMapValue(root, "db")
	node = yamlMapValue(node, "cache")
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	changed := false
	for index := 0; index+1 < len(node.Content); index += 2 {
		key, value := node.Content[index].Value, node.Content[index+1]
		if key == "password" && value.Value != "" || key == "url" && databaseURLHasCredential(value.Value) {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			index -= 2
			changed = true
		}
	}
	if !changed {
		return nil
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	return writePrivateAtomic(path, output.Bytes())
}

func scrubCaptchaSecretDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yml") && !strings.HasSuffix(entry.Name(), ".yaml")) {
			continue
		}
		if err := scrubCaptchaSecret(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

func scrubCaptchaSecret(path string) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return invalidYAMLFileError(path)
	}
	root := &document
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	node := root
	for _, key := range []string{"page", "contact", "captcha"} {
		node = yamlMapValue(node, key)
		if node == nil {
			return nil
		}
	}
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == "secret_key" {
			node.Content = append(node.Content[:index], node.Content[index+2:]...)
			var output bytes.Buffer
			encoder := yaml.NewEncoder(&output)
			encoder.SetIndent(2)
			if err := encoder.Encode(&document); err != nil {
				return err
			}
			if err := encoder.Close(); err != nil {
				return err
			}
			return writePrivateAtomic(path, output.Bytes())
		}
	}
	return nil
}

func applySMTPEnvironment(cfg *ServerConfig) {
	if cfg == nil {
		return
	}
	set := func(name string, target *string) {
		if value, ok := os.LookupEnv(name); ok {
			*target = value
		}
	}
	set("SMTP_HOST", &cfg.Server.Notifications.Email.SMTP.Host)
	set("SMTP_USERNAME", &cfg.Server.Notifications.Email.SMTP.Username)
	set("SMTP_TLS", &cfg.Server.Notifications.Email.SMTP.TLS)
	set("SMTP_FROM_NAME", &cfg.Server.Notifications.Email.From.Name)
	set("SMTP_FROM_EMAIL", &cfg.Server.Notifications.Email.From.Email)
	set("SMTP_PASSWORD", &cfg.Secrets.Notify.Email.SMTPPassword)
	cfg.Secrets.Server.Notifications.Email.SMTP.Password = cfg.Secrets.Notify.Email.SMTPPassword
	if value, ok := os.LookupEnv("SMTP_PORT"); ok {
		port, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || port < 1 || port > 65535 {
			log.Printf("WARN invalid SMTP_PORT; using default key=notify.email.smtp.port")
			port = 587
		}
		cfg.Server.Notifications.Email.SMTP.Port = port
	}
}

func normalizeSMTPPort(values map[string]any, sources []string) {
	notify, _ := values["notify"].(map[string]any)
	email, _ := notify["email"].(map[string]any)
	smtp, _ := email["smtp"].(map[string]any)
	if smtp == nil {
		return
	}
	port := 0
	switch value := smtp["port"].(type) {
	case int:
		port = value
	case int64:
		port = int(value)
	case uint64:
		if value <= 65535 {
			port = int(value)
		}
	case float64:
		if value == float64(int(value)) {
			port = int(value)
		}
	case string:
		port, _ = strconv.Atoi(strings.TrimSpace(value))
	}
	if port >= 1 && port <= 65535 {
		smtp["port"] = port
		return
	}
	logConfigValidationWarningWithSources("Warning: invalid notify.email.smtp.port; using default 587", sources)
	smtp["port"] = 587
}

func normalizeSecurityIPPolicyEntries(values map[string]any, sources []string) {
	security, _ := values["security"].(map[string]any)
	if security == nil {
		return
	}
	type ipPolicyList struct {
		key     string
		entries []any
		set     func([]any)
	}
	policies := []ipPolicyList{
		{key: "security.allowlist", entries: anySlice(security["allowlist"]), set: func(entries []any) { security["allowlist"] = entries }},
	}
	ipBlock, _ := security["ip_block"].(map[string]any)
	if ipBlock != nil {
		policies = append(policies, ipPolicyList{key: "security.ip_block.addresses", entries: anySlice(ipBlock["addresses"]), set: func(entries []any) { ipBlock["addresses"] = entries }})
	}
	for _, policy := range policies {
		if policy.entries == nil {
			continue
		}
		name := policy.key
		path := strings.Split(name, ".")
		entries := policy.entries
		retained := entries[:0]
		for index, value := range entries {
			entryPath := append(append([]string(nil), path...), configPathIndex(index))
			entry, ok := value.(map[string]any)
			if !ok {
				logIPPolicyEntryWarning(entryPath, sources, name, "entry")
				continue
			}
			cidr, exists := entry["cidr"]
			if !exists {
				logIPPolicyEntryWarning(append(entryPath, "cidr"), sources, name, "cidr")
				continue
			}
			if _, duplicate := cidr.(duplicateConfigValue); duplicate {
				continue
			}
			if _, valid := cidr.(string); !valid {
				logIPPolicyEntryWarning(append(entryPath, "cidr"), sources, name, "cidr")
				continue
			}
			description, exists := entry["description"]
			if exists {
				if _, duplicate := description.(duplicateConfigValue); duplicate {
					continue
				}
				if _, valid := description.(string); !valid {
					logIPPolicyEntryWarning(append(entryPath, "description"), sources, name, "description")
					continue
				}
			}
			retained = append(retained, value)
		}
		policy.set(retained)
	}
}

func anySlice(value any) []any {
	entries, _ := value.([]any)
	return entries
}

func logIPPolicyEntryWarning(pathParts, sources []string, name, field string) {
	message := fmt.Sprintf("invalid %s entry field %s; skipping entry", name, field)
	key := formatConfigPath(pathParts)
	if path, line, ok := findConfigPathLocation(sources, pathParts); ok {
		log.Printf("%s in %s:%d: %q", message, filepath.Base(path), line, key)
		return
	}
	if len(pathParts) > 1 {
		if path, line, ok := findConfigPathLocation(sources, pathParts[:len(pathParts)-1]); ok {
			log.Printf("%s in %s:%d: %q", message, filepath.Base(path), line, key)
			return
		}
	}
	log.Printf("%s; configuration key %q", message, key)
}

func decodeYAMLMap(data []byte) (map[string]any, error) {
	var values map[string]any
	if yaml.Unmarshal(data, &values) != nil {
		return nil, fmt.Errorf("invalid YAML")
	}
	if values == nil {
		return map[string]any{}, nil
	}
	return values, nil
}

func invalidYAMLFileError(path string) error {
	return fmt.Errorf("invalid YAML in %s", filepath.Base(path))
}

func mergeDropInConfig(values, defaults map[string]any, directory string) error {
	return mergeDropInConfigWithWarnings(values, defaults, directory, true)
}

func mergeDropInConfigWithWarnings(values, defaults map[string]any, directory string, reportDuplicates bool) error {
	return mergeDropInConfigWithFileChmod(values, defaults, directory, reportDuplicates, os.Chmod)
}

func mergeDropInConfigWithFileChmod(values, defaults map[string]any, directory string, reportDuplicates bool, chmod func(string, os.FileMode) error) error {
	absoluteDirectory, err := filepath.Abs(directory)
	if err != nil {
		log.Printf("Warning: ignoring config drop-ins because their directory could not be resolved: %v", err)
		return nil
	}
	directory = absoluteDirectory
	entries, err := os.ReadDir(directory)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		log.Printf("Warning: ignoring config drop-ins because the directory could not be read: %v", err)
		return nil
	}
	if err := chmod(directory, 0o700); err != nil {
		info, statErr := os.Stat(directory)
		if statErr != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			log.Printf("Warning: ignoring config drop-ins because the directory could not be secured: %v", err)
			return nil
		}
		projectpaths.WarnReadOnlyConfigPathOnce(directory)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || entry.IsDir() || (filepath.Ext(name) != ".yml" && filepath.Ext(name) != ".yaml") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".orig") {
			continue
		}
		path := filepath.Join(directory, name)
		linkInfo, err := os.Lstat(path)
		if err != nil {
			continue
		}
		isSymlink := linkInfo.Mode()&os.ModeSymlink != 0
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if isSymlink {
			projectpaths.WarnReadOnlyConfigPathOnce(resolved)
		} else if info.Mode().Perm() != 0o600 {
			if err := chmod(resolved, 0o600); err != nil {
				if info.Mode().Perm()&0o077 != 0 {
					log.Printf("Warning: ignoring config drop-in %s because its permissions cannot be secured", name)
					continue
				}
				projectpaths.WarnReadOnlyConfigPathOnce(resolved)
			}
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			log.Printf("Warning: ignoring unreadable config drop-in %s: %v", name, err)
			continue
		}
		dropIn, err := decodeConfigMap(data, resolved, reportDuplicates)
		if err != nil {
			log.Printf("Warning: ignoring invalid config drop-in %s", name)
			continue
		}
		if reportDuplicates {
			normalizeEmailEventsSource(dropIn, resolved)
		}
		mergeConfigMap(values, dropIn, defaults)
		log.Printf("Loaded config drop-in: %s", name)
	}
	return nil
}

func mergeConfigMap(destination, source, defaults map[string]any) {
	for key, value := range source {
		if value == nil {
			if defaultValue, ok := defaults[key]; ok {
				destination[key] = cloneYAMLValue(defaultValue)
			}
			continue
		}
		sourceMap, sourceIsMap := value.(map[string]any)
		if sourceIsMap {
			destinationMap, ok := destination[key].(map[string]any)
			if !ok {
				destinationMap = map[string]any{}
				destination[key] = destinationMap
			}
			defaultMap, _ := defaults[key].(map[string]any)
			mergeConfigMap(destinationMap, sourceMap, defaultMap)
			continue
		}
		destination[key] = value
	}
}

func normalizeEmailEventsSource(source map[string]any, sourcePath string) {
	notify, ok := source["notify"].(map[string]any)
	if !ok {
		return
	}
	email, ok := notify["email"].(map[string]any)
	if !ok {
		return
	}
	rawEvents, exists := email["events"]
	if !exists || rawEvents == nil {
		delete(email, "events")
		return
	}
	events, ok := rawEvents.([]any)
	if !ok {
		logConfigValidationWarningAtPathWithSources(
			[]string{"notify", "email", "events"}, []string{sourcePath},
			"Warning: invalid notify.email.events; lower-precedence value applies",
		)
		delete(email, "events")
		return
	}
	if len(events) == 0 {
		delete(email, "events")
		return
	}
	validNames := map[string]struct{}{
		"startup": {}, "shutdown": {},
		"backup_complete": {}, "backup_failed": {},
		"ssl_expiring": {}, "ssl_renewed": {}, "ssl_renewal_failed": {},
		"security_alert": {}, "scheduler_error": {}, "ip_blocked": {},
		"update_available": {}, "update_installed": {}, "update_failed": {}, "update_staged": {},
		"maintenance_entered": {}, "maintenance_recovered": {},
	}
	valid := make([]any, 0, len(events))
	for index, value := range events {
		name, isString := value.(string)
		if _, found := validNames[name]; !isString || !found {
			logConfigValidationWarningAtPathWithSources(
				[]string{"notify", "email", "events", configPathIndex(index)}, []string{sourcePath},
				"Warning: invalid notify.email.events[%d]; ignoring", index,
			)
			continue
		}
		valid = append(valid, name)
	}
	if len(valid) == 0 {
		delete(email, "events")
		return
	}
	email["events"] = valid
}

func cloneYAMLMap(source map[string]any) map[string]any {
	cloned := make(map[string]any, len(source))
	for key, value := range source {
		cloned[key] = cloneYAMLValue(value)
	}
	return cloned
}

func cloneYAMLValue(value any) any {
	if source, ok := value.(map[string]any); ok {
		return cloneYAMLMap(source)
	}
	if source, ok := value.([]any); ok {
		cloned := make([]any, len(source))
		for i := range source {
			cloned[i] = cloneYAMLValue(source[i])
		}
		return cloned
	}
	return value
}

// Get returns the current configuration
func Get() *ServerConfig {
	mu.RLock()
	defer mu.RUnlock()
	if current == nil {
		return DefaultConfig()
	}
	return current
}

// Save saves the current configuration to file
func Save() error {
	mu.Lock()
	defer mu.Unlock()
	if current == nil || configPath == "" {
		return fmt.Errorf("no configuration loaded")
	}
	return saveConfig(current, configPath)
}

// PersistDNSCredentials atomically replaces the encrypted credential map in secrets.yml.
func PersistDNSCredentials(values map[string]string) error {
	mu.RLock()
	secretPath := configSecretsPath
	base := configPath
	mu.RUnlock()
	if secretPath == "" && base != "" {
		var err error
		secretPath, err = projectpaths.ResolveAppFileTarget(filepath.Join(filepath.Dir(base), "secrets.yml"))
		if err != nil {
			return fmt.Errorf("resolve secrets file: %w", err)
		}
	}
	if base == "" || secretPath == "" {
		return fmt.Errorf("configuration path is unavailable")
	}
	secrets := SecretsConfig{}
	data, err := os.ReadFile(secretPath)
	if err == nil {
		secrets, err = decodeSecretsConfig(data, secretPath)
		if err != nil {
			return fmt.Errorf("parse secrets.yml for DNS credentials")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	secrets.Server.SSL.LetsEncrypt.DNSCredentials = make(map[string]string, len(values))
	for name, value := range values {
		secrets.Server.SSL.LetsEncrypt.DNSCredentials[name] = value
	}
	return writeSecretsAtomic(secretPath, secrets)
}

// ImportStartupDNSCredentials applies key-file values captured before privilege
// drop and persists changed provider values encrypted in secrets.yml.
func ImportStartupDNSCredentials(cfg *ServerConfig, path string, imported map[string]string) ([]string, error) {
	if cfg == nil {
		return nil, fmt.Errorf("configuration is unavailable for DNS credential import")
	}
	if len(imported) == 0 {
		return nil, nil
	}
	credentials := cfg.Server.SSL.LetsEncrypt.DNSCredentials
	plain := make(map[string]string, len(credentials)+len(imported))
	for name, value := range credentials {
		if name == "DNSUPDATE_TSIG_FILE" || name == "RFC2136_TSIG_FILE" {
			continue
		}
		if strings.HasPrefix(value, "enc:v1:") {
			key, err := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
			if err != nil || len(key) != 32 {
				return nil, fmt.Errorf("DNS credential encryption key is unavailable")
			}
			value, err = sslmanager.DecryptCredential(key, value)
			if err != nil {
				return nil, fmt.Errorf("existing DNS credential %s cannot be decrypted", name)
			}
		}
		plain[name] = value
	}
	changed := make([]string, 0, len(imported))
	for name, value := range imported {
		if name == "DNSUPDATE_TSIG_FILE" || name == "RFC2136_TSIG_FILE" {
			continue
		}
		if name == "DNSUPDATE_NAMESERVER" && strings.TrimSpace(plain[name]) != "" {
			continue
		}
		if plain[name] == value {
			continue
		}
		plain[name] = value
		changed = append(changed, name)
	}
	sort.Strings(changed)
	if len(changed) == 0 {
		return nil, nil
	}
	key, err := hex.DecodeString(cfg.Secrets.Server.Security.EncryptionKey)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("DNS credential encryption key is unavailable")
	}
	secretPath, err := projectpaths.ResolveAppFileTarget(filepath.Join(filepath.Dir(path), "secrets.yml"))
	if err != nil {
		return nil, fmt.Errorf("resolve secrets file: %w", err)
	}
	secrets, err := loadSecrets(secretPath)
	if err != nil || secrets.Unavailable {
		return nil, fmt.Errorf("secrets.yml is unavailable for DNS credential import")
	}
	stored := make(map[string]string, len(secrets.Server.SSL.LetsEncrypt.DNSCredentials)+len(changed))
	for name, value := range secrets.Server.SSL.LetsEncrypt.DNSCredentials {
		if name == "DNSUPDATE_TSIG_FILE" || name == "RFC2136_TSIG_FILE" {
			continue
		}
		if !strings.HasPrefix(value, "enc:v1:") {
			encrypted, encryptErr := sslmanager.EncryptCredential(key, value)
			if encryptErr != nil {
				return nil, fmt.Errorf("encrypt existing DNS credential %s", name)
			}
			value = encrypted
		}
		stored[name] = value
	}
	for _, name := range changed {
		encrypted, encryptErr := sslmanager.EncryptCredential(key, plain[name])
		if encryptErr != nil {
			return nil, fmt.Errorf("encrypt imported DNS credential %s", name)
		}
		stored[name] = encrypted
	}
	secrets.Server.SSL.LetsEncrypt.DNSCredentials = stored
	if err := writeSecretsAtomic(secretPath, secrets); err != nil {
		return nil, fmt.Errorf("persist imported DNS credentials")
	}
	if cfg.Server.SSL.LetsEncrypt.DNSCredentials == nil {
		cfg.Server.SSL.LetsEncrypt.DNSCredentials = make(map[string]string, len(stored)+2)
	}
	for name, value := range stored {
		cfg.Server.SSL.LetsEncrypt.DNSCredentials[name] = value
	}
	for name := range cfg.Server.SSL.LetsEncrypt.DNSCredentials {
		if name == "DNSUPDATE_TSIG_FILE" || name == "RFC2136_TSIG_FILE" {
			delete(cfg.Server.SSL.LetsEncrypt.DNSCredentials, name)
		}
	}
	cfg.Secrets.Server.SSL.LetsEncrypt.DNSCredentials = stored
	return changed, nil
}

// PersistServerPort records the selected initial listen port in its source file.
func PersistServerPort(port string) error {
	port = strings.TrimSpace(port)
	if port == "" {
		return fmt.Errorf("server port is empty")
	}
	mu.RLock()
	path := configPath
	mu.RUnlock()
	if path == "" {
		return fmt.Errorf("configuration path is unavailable")
	}
	return PersistSetting(filepath.Dir(path), []string{"server", "port"}, port)
}

// PersistServerMode changes only server.mode in the existing node configuration.
func PersistServerMode(path, value string) error {
	value = strings.TrimSpace(value)
	switch value {
	case "production", "development", "debug":
	default:
		return fmt.Errorf("unsupported server mode %q", value)
	}
	target, err := projectpaths.ResolveAppFileTarget(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("server configuration is not a regular file")
	}
	return PersistSetting(filepath.Dir(path), []string{"server", "mode"}, value)
}

func ensureYAMLMap(parent *yaml.Node, name string) *yaml.Node {
	if node := yamlMapValue(parent, name); node != nil && node.Kind == yaml.MappingNode {
		return node
	}
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if existing := yamlMapValue(parent, name); existing != nil {
		for index := 0; index+1 < len(parent.Content); index += 2 {
			if parent.Content[index].Value == name {
				parent.Content[index+1] = node
				return node
			}
		}
	}
	parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, node)
	return node
}

func yamlMapValue(node *yaml.Node, name string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == name {
			return node.Content[index+1]
		}
	}
	return nil
}

func writePrivateAtomic(path string, data []byte) error {
	target, err := projectpaths.ResolveAppFileTarget(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("configuration file is not a regular file")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return writePrivateAtomicWithOwner(target, data, info)
}

func writePrivateAtomicWithOwner(path string, data []byte, owner os.FileInfo) error {
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-write-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if owner != nil {
		if err := preserveFileOwner(tmpPath, owner); err != nil {
			_ = tmp.Close()
			return err
		}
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
		return err
	}
	return os.Chmod(path, 0o600)
}

// saveConfig writes configuration to a YAML file
func saveConfig(cfg *ServerConfig, path string) error {
	target, err := projectpaths.ResolveAppFileTarget(path)
	if err != nil {
		return fmt.Errorf("resolve config file target: %w", err)
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("failed to secure config directory: %w", err)
	}

	content := generateConfigYAML(cfg)
	content = preserveConfigEnvironmentReferences(content, path)
	if err := writePrivateAtomic(path, []byte(content)); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	return nil
}

func resolveConfigFQDN() string {
	validHost := func(value string) bool {
		value = strings.TrimSpace(value)
		if value == "" || strings.ContainsAny(value, "/\\ \t\r\n") {
			return false
		}
		if ip := net.ParseIP(strings.Trim(value, "[]")); ip != nil {
			return true
		}
		return regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`).MatchString(value)
	}
	if domain := strings.TrimSpace(strings.Split(os.Getenv("DOMAIN"), ",")[0]); validHost(domain) {
		return domain
	}
	if hostname, err := os.Hostname(); err == nil && validHost(hostname) && hostname != "localhost" {
		return hostname
	}
	if hostname := strings.TrimSpace(os.Getenv("HOSTNAME")); validHost(hostname) && hostname != "localhost" {
		return hostname
	}
	var ipv6, ipv4 string
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, addrErr := iface.Addrs()
		if addrErr != nil {
			continue
		}
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ip == nil || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
				continue
			}
			if ip.To4() == nil && ipv6 == "" {
				ipv6 = ip.String()
			} else if ip.To4() != nil && ipv4 == "" {
				ipv4 = ip.String()
			}
		}
	}
	if ipv6 != "" {
		return ipv6
	}
	return ipv4
}

func preserveConfigEnvironmentReferences(content, path string) string {
	effective, err := decodeYAMLMap([]byte(content))
	if err != nil {
		return content
	}
	defaults := DefaultConfig()
	defaultData, err := yaml.Marshal(defaults)
	if err != nil {
		return content
	}
	var defaultValues map[string]any
	if yaml.Unmarshal(defaultData, &defaultValues) != nil {
		return content
	}
	raw := cloneYAMLMap(defaultValues)
	if data, readErr := os.ReadFile(path); readErr == nil {
		if values, parseErr := decodeYAMLMap(data); parseErr == nil {
			mergeConfigMap(raw, values, defaultValues)
		}
	}
	if mergeDropInConfig(raw, defaultValues, projectpaths.ResolveConfigDropInDir(filepath.Dir(path))) != nil {
		return content
	}
	restoreConfigEnvironmentReferences(effective, raw, defaultValues)
	encoded, err := yaml.Marshal(effective)
	if err != nil {
		return content
	}
	return string(encoded)
}

func restoreConfigEnvironmentReferences(effective, raw, defaults any) {
	switch current := effective.(type) {
	case map[string]any:
		source, ok := raw.(map[string]any)
		if !ok {
			return
		}
		defaultMap, _ := defaults.(map[string]any)
		for key, rawValue := range source {
			value, exists := current[key]
			if rawString, isString := rawValue.(string); isString && strings.Contains(rawString, "${") {
				expanded := expandConfigEnvironment(rawString)
				if effectiveString, isString := value.(string); exists && isString && expanded == effectiveString {
					current[key] = rawString
					continue
				}
				if !exists {
					if defaultString, isString := defaultMap[key].(string); isString && expanded == defaultString {
						current[key] = rawString
					}
				}
				continue
			}
			if exists {
				restoreConfigEnvironmentReferences(value, rawValue, defaultMap[key])
			}
		}
	case []any:
		if source, ok := raw.([]any); ok {
			for index := 0; index < len(current) && index < len(source); index++ {
				restoreConfigEnvironmentReferences(current[index], source[index], nil)
			}
		}
	}
}

// generateConfigYAML writes canonical settings and no credentials to server.yml.
func generateConfigYAML(cfg *ServerConfig) string {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return ""
	}
	values, err := decodeYAMLMap(data)
	if err != nil {
		return ""
	}
	defaultData, err := yaml.Marshal(DefaultConfig())
	if err != nil {
		return ""
	}
	defaultValues, err := decodeYAMLMap(defaultData)
	if err != nil {
		return ""
	}
	for _, path := range [][]string{
		{"server", "operator_token"}, {"db", "password"}, {"db", "token"},
		{"security", "encryption_key"}, {"notify", "email", "smtp", "password"},
		{"page", "contact", "captcha", "secret_key"}, {"backup", "encryption", "password"},
		{"metric", "prometheus", "token"}, {"metric", "grafana", "token"},
		{"metric", "loki", "status_token"}, {"metric", "loki", "push_token"},
		{"metric", "loki", "user"}, {"metric", "loki", "password"},
		{"db", "cache", "password"},
	} {
		deleteConfigValueAtPath(values, path)
	}
	removeDefaultConfigValues(values, defaultValues)
	if cacheURL := nestedString(values, "db", "cache", "url"); databaseURLHasCredential(cacheURL) {
		setNestedString(values, "", "db", "cache", "url")
	}
	if contact, ok := values["contact"].(map[string]any); ok {
		for _, role := range []string{"admin", "security", "abuse", "general"} {
			if fields, ok := contact[role].(map[string]any); ok {
				for key := range fields {
					if strings.HasPrefix(key, "webhooks_") {
						delete(fields, key)
					}
				}
			}
		}
	}
	server, ok := values["server"].(map[string]any)
	if !ok {
		server = make(map[string]any)
		values["server"] = server
	}
	server["spec_version"] = SpecVersion
	formatted, err := yaml.Marshal(values)
	if err != nil {
		return ""
	}
	return serverConfigHeader + string(formatted)
}

func removeDefaultConfigValues(values, defaults map[string]any) {
	for key, value := range values {
		if defaultValue, exists := defaults[key]; exists {
			currentMap, currentIsMap := value.(map[string]any)
			defaultMap, defaultIsMap := defaultValue.(map[string]any)
			if currentIsMap && defaultIsMap {
				removeDefaultConfigValues(currentMap, defaultMap)
				if len(currentMap) == 0 {
					delete(values, key)
				}
				continue
			}
			if reflect.DeepEqual(value, defaultValue) {
				delete(values, key)
			}
		}
	}
}

func deleteConfigValueAtPath(values map[string]any, path []string) {
	if len(path) == 0 {
		return
	}
	current := values
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			return
		}
		current = next
	}
	delete(current, path[len(path)-1])
}

func formatStringSlice(values []string) string {
	if len(values) == 0 {
		return "[]"
	}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		parts = append(parts, strconv.Quote(value))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func marshalYAMLIndent(value any) ([]byte, error) {
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

// PersistSetting updates a setting in the highest-precedence file that owns it.
func PersistSetting(configDir string, setting []string, value any) error {
	if len(setting) == 0 {
		return fmt.Errorf("configuration setting path is empty")
	}
	basePath := filepath.Join(configDir, "server.yml")
	ownerPath := basePath
	dropInDir := projectpaths.ResolveConfigDropInDir(configDir)
	dropIns, err := configDropins(dropInDir)
	if err != nil {
		return err
	}
	for _, path := range append([]string{basePath}, dropIns...) {
		data, readErr := os.ReadFile(path)
		if os.IsNotExist(readErr) {
			continue
		}
		if readErr != nil {
			return fmt.Errorf("read configuration source %s: %w", filepath.Base(path), readErr)
		}
		values, parseErr := decodeYAMLMap(data)
		if parseErr != nil {
			return invalidYAMLFileError(path)
		}
		if _, exists := getPath(values, setting); exists {
			ownerPath = path
		}
	}
	if filepath.Clean(ownerPath) != filepath.Clean(basePath) {
		if info, err := os.Lstat(ownerPath); err != nil {
			return err
		} else if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("configuration source %s is a read-only symlink", filepath.Base(ownerPath))
		}
	}
	data, err := os.ReadFile(ownerPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var document yaml.Node
	if len(data) > 0 {
		if err := yaml.Unmarshal(data, &document); err != nil {
			return invalidYAMLFileError(ownerPath)
		}
	}
	if len(document.Content) == 0 {
		document.Kind = yaml.DocumentNode
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	valueData, err := yaml.Marshal(value)
	if err != nil {
		return err
	}
	var encodedValue yaml.Node
	if err := yaml.Unmarshal(valueData, &encodedValue); err != nil || len(encodedValue.Content) == 0 {
		return fmt.Errorf("encode configuration setting")
	}
	setYAMLNodePath(document.Content[0], setting, encodedValue.Content[0])
	encoded, err := marshalYAMLIndent(&document)
	if err != nil {
		return err
	}
	return writePrivateAtomic(ownerPath, encoded)
}

func setYAMLNodePath(mapping *yaml.Node, path []string, value *yaml.Node) {
	if len(path) == 1 {
		setYAMLScalarNode(mapping, path[0], value)
		return
	}
	child := ensureYAMLMap(mapping, path[0])
	setYAMLNodePath(child, path[1:], value)
}

func setYAMLScalarNode(mapping *yaml.Node, key string, value *yaml.Node) {
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		if mapping.Content[index].Value == key {
			mapping.Content[index+1] = value
			return
		}
	}
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

// PersistPGPPublication updates the file that currently supplies the setting.
func PersistPGPPublication(enabled bool) error {
	mu.RLock()
	base := configPath
	mu.RUnlock()
	if base == "" {
		return fmt.Errorf("no configuration loaded")
	}
	return PersistSetting(filepath.Dir(base), []string{"web", "security", "publish_pgp_key"}, enabled)
}

// GetTheme returns the current theme
func GetTheme() string {
	cfg := Get()
	return cfg.WebUI.Theme
}

// GetCORS returns the CORS setting
func GetCORS() string {
	cfg := Get()
	if len(cfg.Server.CORS.AllowedOrigins) == 0 {
		return ""
	}
	return cfg.Server.CORS.AllowedOrigins[0]
}

func syncConfigAliases(cfg *ServerConfig) {
	cfg.Web.CORS = strings.Join(cfg.Server.CORS.AllowedOrigins, ",")
	cfg.WebUI = cfg.Web.UI
	cfg.WebRobots = cfg.Web.Robots
	cfg.WebUI.Logo = cfg.Server.Branding.Logo
	cfg.WebUI.Favicon = cfg.Server.Branding.Favicon
	cfg.WebUI.Notifications = NotificationsConfig{Enabled: cfg.Web.Announcements.Enabled}
	for _, announcement := range cfg.Web.Announcements.Messages {
		cfg.WebUI.Notifications.Announcements = append(cfg.WebUI.Notifications.Announcements, announcement.Message)
	}
	cfg.WebSecurity.Admin = cfg.Web.Security.Admin
	cfg.WebSecurity.CORS = GetConfiguredCORS(cfg.Server.CORS)
}

func corsConfigFromValue(value string) CORSConfig {
	origins := make([]string, 0)
	for _, raw := range strings.Split(value, ",") {
		if origin := strings.TrimSpace(raw); origin != "" {
			origins = append(origins, origin)
		}
	}
	return CORSConfig{AllowedOrigins: origins, AllowCredentials: len(origins) != 1 || origins[0] != "*", MaxAge: 86400}
}

func GetConfiguredCORS(cors CORSConfig) string {
	if len(cors.AllowedOrigins) == 0 {
		return ""
	}
	return cors.AllowedOrigins[0]
}

func validateLocalizedBrandingText(value *any, fallback any, field string, availableLanguages []string) {
	switch typed := (*value).(type) {
	case string:
		return
	case map[string]any:
		available := make(map[string]struct{}, len(availableLanguages))
		for _, language := range availableLanguages {
			available[canonicalConfiguredLanguage(language)] = struct{}{}
		}
		localized := make(map[string]string, len(typed))
		for language, rawText := range typed {
			code := canonicalConfiguredLanguage(language)
			text, ok := rawText.(string)
			if !ok {
				logConfigValidationWarningAtPath([]string{"branding", field, language}, "invalid localized branding value; ignoring")
				continue
			}
			if _, ok := available[code]; !ok || code == "" {
				logConfigValidationWarningAtPath([]string{"branding", field, language}, "unknown branding language; ignoring")
				continue
			}
			localized[code] = text
		}
		if len(localized) == 0 {
			*value = fallback
			return
		}
		*value = localized
	default:
		logConfigValidationWarningAtPath([]string{"branding", field}, "invalid localized branding value; using default")
		*value = fallback
	}
}

func validateConfig(cfg *ServerConfig) {
	defaults := DefaultConfig()
	if cfg.Output == nil {
		cfg.Output = &OutputConfig{}
	}
	if cfg.Output.Color == "" {
		cfg.Output.Color = "auto"
	} else if strings.ToLower(strings.TrimSpace(cfg.Output.Color)) != "auto" {
		if _, err := ParseBool(cfg.Output.Color, false); err != nil {
			logConfigValidationWarningAtPath([]string{"terminal", "color"}, "Warning: invalid terminal.color; using default")
			cfg.Output.Color = "auto"
		}
	}
	validateInternationalizationConfig(&cfg.Server.I18N, defaults.Server.I18N)
	validateLocalizedBrandingText(&cfg.Server.Branding.Tagline, defaults.Server.Branding.Tagline, "tagline", cfg.Server.I18N.AvailableLanguages)
	validateLocalizedBrandingText(&cfg.Server.Branding.Description, defaults.Server.Branding.Description, "description", cfg.Server.I18N.AvailableLanguages)
	validateWebUINotifications(&cfg.Server.Notifications.WebUI, defaults.Server.Notifications.WebUI)
	validateEmailEvents(&cfg.Server.Notifications.Email.Events, defaults.Server.Notifications.Email.Events)
	if invalidField := normalizeAnalyticsTracking(&cfg.Server.Tracking); invalidField != "" {
		logConfigValidationWarningAtPath([]string{"server", "tracking", invalidField}, "Warning: invalid analytics tracking configuration; disabling tracking")
	}
	if cfg.Server.Security.Blocklists.Action != "reject" && cfg.Server.Security.Blocklists.Action != "drop" {
		logConfigValidationWarning("Warning: invalid security.blocklists.action; using default %q", defaults.Server.Security.Blocklists.Action)
		cfg.Server.Security.Blocklists.Action = defaults.Server.Security.Blocklists.Action
	}
	if !validClientIPHeader(cfg.Server.TrustedProxies.ClientIPHeader) {
		logConfigValidationWarning("Warning: invalid proxy.ip_header; using default %q", defaults.Server.TrustedProxies.ClientIPHeader)
		cfg.Server.TrustedProxies.ClientIPHeader = defaults.Server.TrustedProxies.ClientIPHeader
	}
	sources := make([]blocklist.Source, 0, len(cfg.Server.Security.Blocklists.ExtraSources))
	for index := range cfg.Server.Security.Blocklists.ExtraSources {
		source := &cfg.Server.Security.Blocklists.ExtraSources[index]
		if source.Format == "" {
			source.Format = blocklist.FormatAuto
		}
		sources = append(sources, blocklist.Source{ID: source.ID, Type: source.Type, URL: source.URL, Format: source.Format, Enabled: source.Enabled})
	}
	if err := blocklist.Validate(sources); err != nil {
		logConfigValidationWarning("Warning: invalid security.blocklists.extra_sources; using the empty default: %v", err)
		cfg.Server.Security.Blocklists.ExtraSources = []BlocklistSourceConfig{}
	}
	cfg.Server.Database.Driver = databaseDriverOrDefault(cfg.Server.Database.Driver, defaults.Server.Database.Driver)
	validateCacheConfig(&cfg.Server.Cache, defaults.Server.Cache)
	validateLoggingConfig(&cfg.Server.Logs, &defaults.Server.Logs)
	if cfg.Server.Database.Pool.MaxOpen <= 0 {
		logConfigValidationWarning("Warning: invalid db.pool.max_open; using default %d", defaults.Server.Database.Pool.MaxOpen)
		cfg.Server.Database.Pool.MaxOpen = defaults.Server.Database.Pool.MaxOpen
	}
	if cfg.Server.Database.Pool.MaxIdle < 0 {
		logConfigValidationWarning("Warning: invalid db.pool.max_idle; using default %d", defaults.Server.Database.Pool.MaxIdle)
		cfg.Server.Database.Pool.MaxIdle = defaults.Server.Database.Pool.MaxIdle
	}
	if cfg.Server.Database.Pool.MaxIdle > cfg.Server.Database.Pool.MaxOpen {
		logConfigValidationWarning("Warning: invalid db.pool.max_idle; using max_open %d", cfg.Server.Database.Pool.MaxOpen)
		cfg.Server.Database.Pool.MaxIdle = cfg.Server.Database.Pool.MaxOpen
	}
	if _, err := time.ParseDuration(cfg.Server.Database.Pool.MaxLifetime); err != nil {
		logConfigValidationWarning("Warning: invalid db.pool.max_lifetime; using default %s", defaults.Server.Database.Pool.MaxLifetime)
		cfg.Server.Database.Pool.MaxLifetime = defaults.Server.Database.Pool.MaxLifetime
	}
	if _, err := time.ParseDuration(cfg.Server.Database.Pool.MaxIdleTime); err != nil {
		logConfigValidationWarning("Warning: invalid db.pool.max_idle_time; using default %s", defaults.Server.Database.Pool.MaxIdleTime)
		cfg.Server.Database.Pool.MaxIdleTime = defaults.Server.Database.Pool.MaxIdleTime
	}
	if duration, err := time.ParseDuration(cfg.Server.Database.Cache.SyncInterval); err != nil || duration <= 0 {
		logConfigValidationWarning("Warning: invalid db.cache.sync_interval; using default %s", defaults.Server.Database.Cache.SyncInterval)
		cfg.Server.Database.Cache.SyncInterval = defaults.Server.Database.Cache.SyncInterval
	}
	if duration, err := time.ParseDuration(cfg.Server.Database.Cache.MaxAge); err != nil || duration <= 0 {
		logConfigValidationWarning("Warning: invalid db.cache.max_age; using default %s", defaults.Server.Database.Cache.MaxAge)
		cfg.Server.Database.Cache.MaxAge = defaults.Server.Database.Cache.MaxAge
	}
	cfg.Server.Metrics.DurationBuckets = normalizeMetricBuckets(cfg.Server.Metrics.DurationBuckets, defaults.Server.Metrics.DurationBuckets, "duration_buckets")
	cfg.Server.Metrics.SizeBuckets = normalizeMetricBuckets(cfg.Server.Metrics.SizeBuckets, defaults.Server.Metrics.SizeBuckets, "size_buckets")
	branch := normalizeUpdateBranch(cfg.Server.Update.Branch)
	if branch == "" {
		logConfigValidationWarning("Warning: invalid server.update.branch; using stable")
		branch = "stable"
	}
	cfg.Server.Update.Branch = branch
	if cfg.Server.Update.DeferDays < 0 || cfg.Server.Update.DeferDays > 365 {
		logConfigValidationWarning("Warning: invalid server.update.defer_days; using 0")
		cfg.Server.Update.DeferDays = defaults.Server.Update.DeferDays
	}
	if cfg.Backup.Retention.MaxBackups < 1 {
		logConfigValidationWarning("Warning: backup.retention.max_backups invalid; using default 1")
		cfg.Backup.Retention.MaxBackups = defaults.Backup.Retention.MaxBackups
	}
	for name, value := range map[string]*int{
		"keep_weekly":  &cfg.Backup.Retention.KeepWeekly,
		"keep_monthly": &cfg.Backup.Retention.KeepMonthly,
		"keep_yearly":  &cfg.Backup.Retention.KeepYearly,
	} {
		if *value < 0 {
			logConfigValidationWarning("Warning: backup.retention.%s invalid; using default 0", name)
			*value = 0
		}
	}
	if cfg.Backup.Retention.MaxBackups > 7 {
		logConfigValidationWarning("Warning: backup.retention.max_backups exceeds recommended 7")
	}
	if cfg.Backup.Retention.KeepWeekly > 8 {
		logConfigValidationWarning("Warning: backup.retention.keep_weekly exceeds recommended 8")
	}
	if cfg.Backup.Retention.KeepMonthly > 12 {
		logConfigValidationWarning("Warning: backup.retention.keep_monthly exceeds recommended 12")
	}
	if cfg.Backup.Retention.KeepYearly > 2 {
		logConfigValidationWarning("Warning: backup.retention.keep_yearly exceeds recommended 2")
	}
	if cfg.Backup.Retention.MaxTotalSize == "" {
		logConfigValidationWarning("Warning: invalid backup.retention.max_total_size; using default %s", defaults.Backup.Retention.MaxTotalSize)
		cfg.Backup.Retention.MaxTotalSize = defaults.Backup.Retention.MaxTotalSize
	}
	maxTotalSize := strings.TrimSpace(strings.ToLower(cfg.Backup.Retention.MaxTotalSize))
	if IsFalsy(maxTotalSize) || maxTotalSize == "none" {
		cfg.Backup.Retention.MaxTotalSize = "0"
	} else if strings.HasSuffix(maxTotalSize, "%") {
		percent, err := strconv.Atoi(strings.TrimSuffix(maxTotalSize, "%"))
		if err != nil || percent < 1 || percent > 100 {
			logConfigValidationWarning("Warning: invalid backup.retention.max_total_size; using default %s", defaults.Backup.Retention.MaxTotalSize)
			cfg.Backup.Retention.MaxTotalSize = defaults.Backup.Retention.MaxTotalSize
		}
	} else if _, err := ParseSize(maxTotalSize); err != nil {
		logConfigValidationWarning("Warning: invalid backup.retention.max_total_size; using default %s", defaults.Backup.Retention.MaxTotalSize)
		cfg.Backup.Retention.MaxTotalSize = defaults.Backup.Retention.MaxTotalSize
	}
	if cfg.Server.Restore.MaxArchiveSize == "" {
		logConfigValidationWarning("Warning: invalid restore.max_archive_size; using default %s", defaults.Server.Restore.MaxArchiveSize)
		cfg.Server.Restore.MaxArchiveSize = defaults.Server.Restore.MaxArchiveSize
	}
	if cfg.Server.Restore.MaxExpandedSize == "" {
		logConfigValidationWarning("Warning: invalid restore.max_expanded_size; using default %s", defaults.Server.Restore.MaxExpandedSize)
		cfg.Server.Restore.MaxExpandedSize = defaults.Server.Restore.MaxExpandedSize
	}
	if cfg.Server.Restore.MaxFiles < 1 {
		logConfigValidationWarning("Warning: invalid restore.max_files; using default %d", defaults.Server.Restore.MaxFiles)
		cfg.Server.Restore.MaxFiles = defaults.Server.Restore.MaxFiles
	}
	if cfg.Server.Restore.MaxPathLength < 1 {
		logConfigValidationWarning("Warning: invalid restore.max_path_length; using default %d", defaults.Server.Restore.MaxPathLength)
		cfg.Server.Restore.MaxPathLength = defaults.Server.Restore.MaxPathLength
	}
	for key, value := range map[string]*string{
		"max_archive_size":  &cfg.Server.Restore.MaxArchiveSize,
		"max_expanded_size": &cfg.Server.Restore.MaxExpandedSize,
	} {
		if _, err := ParseSize(*value); err != nil {
			logConfigValidationWarning("Warning: invalid restore.%s; using default", key)
			switch key {
			case "max_archive_size":
				*value = defaults.Server.Restore.MaxArchiveSize
			case "max_expanded_size":
				*value = defaults.Server.Restore.MaxExpandedSize
			}
		}
	}
	if cfg.Server.Scheduler.Tasks == nil {
		cfg.Server.Scheduler.Tasks = defaults.Server.Scheduler.Tasks
	}
	for _, name := range []string{"cookie_key_rotation", "health_probe", "healthcheck_self", "i2p_health", "keyserver_retry", "log_rotation", "security_cleanup", "ssl_renewal", "token_cleanup", "tor_health"} {
		task, exists := cfg.Server.Scheduler.Tasks[name]
		if !exists {
			task = defaults.Server.Scheduler.Tasks[name]
		}
		if !task.Enabled {
			logConfigValidationWarningAtPath(
				[]string{"scheduler", name, "enabled"},
				"Warning: scheduler.%s.enabled cannot be disabled; keeping it enabled", name,
			)
			task.Enabled = true
		}
		cfg.Server.Scheduler.Tasks[name] = task
	}
	cleanupTask, hasIPBlockCleanup := cfg.Server.Scheduler.Tasks["ip_block_cleanup"]
	if !hasIPBlockCleanup {
		cleanupTask = defaults.Server.Scheduler.Tasks["ip_block_cleanup"]
	}
	if !cleanupTask.Enabled {
		logConfigValidationWarningAtPath(
			[]string{"scheduler", "ip_block_cleanup", "enabled"},
			"Warning: scheduler.ip_block_cleanup.enabled cannot be disabled; keeping it enabled",
		)
		cleanupTask.Enabled = true
	}
	if strings.TrimSpace(cleanupTask.Schedule) == "" {
		if hasIPBlockCleanup {
			logConfigValidationWarning("Warning: invalid scheduler.ip_block_cleanup.schedule; using default %s", defaults.Server.Scheduler.Tasks["ip_block_cleanup"].Schedule)
		}
		cleanupTask.Schedule = defaults.Server.Scheduler.Tasks["ip_block_cleanup"].Schedule
	}
	cfg.Server.Scheduler.Tasks["ip_block_cleanup"] = cleanupTask
	if strings.TrimSpace(cfg.Server.Scheduler.Timezone) == "" {
		logConfigValidationWarning("Warning: invalid scheduler.timezone; using default %s", defaults.Server.Scheduler.Timezone)
		cfg.Server.Scheduler.Timezone = defaults.Server.Scheduler.Timezone
	}
	if duration, err := time.ParseDuration(cfg.Server.Scheduler.CatchUpWindow); err != nil || duration <= 0 {
		logConfigValidationWarning("Warning: invalid scheduler.catch_up_window; using default %s", defaults.Server.Scheduler.CatchUpWindow)
		cfg.Server.Scheduler.CatchUpWindow = defaults.Server.Scheduler.CatchUpWindow
	}
	for name, task := range cfg.Server.Scheduler.Tasks {
		if strings.TrimSpace(task.Timeout) != "" {
			if duration, err := time.ParseDuration(task.Timeout); err != nil || duration <= 0 {
				logConfigValidationWarningAtPath(
					[]string{"scheduler", name, "timeout"},
					"Warning: invalid scheduler.%s.timeout; using the 1h default", name,
				)
				task.Timeout = ""
			}
		}
		cfg.Server.Scheduler.Tasks[name] = task
	}
	if cfg.Server.Notifications.DatabaseError.Failures < 1 {
		logConfigValidationWarning("Warning: invalid notify.database_error.failures; using default %d", defaults.Server.Notifications.DatabaseError.Failures)
		cfg.Server.Notifications.DatabaseError.Failures = defaults.Server.Notifications.DatabaseError.Failures
	}
	if duration, err := time.ParseDuration(cfg.Server.Notifications.DatabaseError.Repeat); err != nil || duration <= 0 {
		logConfigValidationWarning("Warning: invalid notify.database_error.repeat; using default %s", defaults.Server.Notifications.DatabaseError.Repeat)
		cfg.Server.Notifications.DatabaseError.Repeat = defaults.Server.Notifications.DatabaseError.Repeat
	}
	if cfg.Server.Notifications.DiskLow.ThresholdPercent < 1 || cfg.Server.Notifications.DiskLow.ThresholdPercent > 100 {
		logConfigValidationWarning("Warning: invalid notify.disk_low.threshold_percent; using default %d", defaults.Server.Notifications.DiskLow.ThresholdPercent)
		cfg.Server.Notifications.DiskLow.ThresholdPercent = defaults.Server.Notifications.DiskLow.ThresholdPercent
	}
	if duration, err := time.ParseDuration(cfg.Server.Notifications.DiskLow.Repeat); err != nil || duration <= 0 {
		logConfigValidationWarning("Warning: invalid notify.disk_low.repeat; using default %s", defaults.Server.Notifications.DiskLow.Repeat)
		cfg.Server.Notifications.DiskLow.Repeat = defaults.Server.Notifications.DiskLow.Repeat
	}
	if cfg.Server.Maintenance.Cleanup.DiskThreshold < 1 || cfg.Server.Maintenance.Cleanup.DiskThreshold > 100 {
		logConfigValidationWarning("Warning: invalid server.maintenance.cleanup.disk_threshold; using default 90")
		cfg.Server.Maintenance.Cleanup.DiskThreshold = defaults.Server.Maintenance.Cleanup.DiskThreshold
	}
	if duration, err := time.ParseDuration(cfg.Server.Maintenance.SelfHealing.RetryInterval); err != nil || duration <= 0 {
		logConfigValidationWarning("Warning: invalid server.maintenance.self_healing.retry_interval; using default 30s")
		cfg.Server.Maintenance.SelfHealing.RetryInterval = defaults.Server.Maintenance.SelfHealing.RetryInterval
	}
	if cfg.Server.Maintenance.SelfHealing.MaxAttempts < 0 {
		logConfigValidationWarning("Warning: invalid server.maintenance.self_healing.max_attempts; using default 0")
		cfg.Server.Maintenance.SelfHealing.MaxAttempts = defaults.Server.Maintenance.SelfHealing.MaxAttempts
	}
	if cfg.Server.Maintenance.Cleanup.LogRetentionDays < 1 {
		logConfigValidationWarning("Warning: invalid server.maintenance.cleanup.log_retention_days; using default 7")
		cfg.Server.Maintenance.Cleanup.LogRetentionDays = defaults.Server.Maintenance.Cleanup.LogRetentionDays
	}
	if strings.TrimSpace(cfg.Server.Branding.Title) == "" {
		logConfigValidationWarning("Warning: invalid branding.title; using the default")
		cfg.Server.Branding.Title = defaults.Server.Branding.Title
	}
	for key, value := range map[string]*string{
		"branding.logo":       &cfg.Server.Branding.Logo,
		"branding.favicon":    &cfg.Server.Branding.Favicon,
		"seo.opengraph.image": &cfg.Server.SEO.OGImage,
	} {
		if !validImageReference(*value) {
			logConfigValidationWarning("Warning: invalid %s; using embedded default", key)
			*value = ""
		}
	}
	cfg.Server.GeoIP.DenyCountries = normalizeCountryCodes(cfg.Server.GeoIP.DenyCountries, "geoip.deny_countries")
	cfg.Server.GeoIP.AllowCountries = normalizeCountryCodes(cfg.Server.GeoIP.AllowCountries, "geoip.allow_countries")
	cfg.Server.GeoIP.UnknownBehavior = normalizeGeoIPBehavior(cfg.Server.GeoIP.UnknownBehavior, defaults.Server.GeoIP.UnknownBehavior, "geoip.unknown_behavior")
	cfg.Server.GeoIP.TorBehavior = normalizeGeoIPBehavior(cfg.Server.GeoIP.TorBehavior, defaults.Server.GeoIP.TorBehavior, "geoip.tor_behavior")
	if cfg.Server.GeoIP.Presets == nil {
		cfg.Server.GeoIP.Presets = map[string][]string{}
	}
	if cfg.Server.GeoIP.ContentRestrictions == nil {
		cfg.Server.GeoIP.ContentRestrictions = map[string][]string{}
	}
	cfg.Server.GeoIP.ContentRestrictions = normalizeContentRestrictions(cfg.Server.GeoIP.ContentRestrictions)
	if cfg.Server.Security.Reports.RetentionDays < 1 {
		logConfigValidationWarning("Warning: invalid security.reports.retention_days; using default %d", defaults.Server.Security.Reports.RetentionDays)
		cfg.Server.Security.Reports.RetentionDays = defaults.Server.Security.Reports.RetentionDays
	}
	for name, codes := range cfg.Server.GeoIP.Presets {
		if !validPresetName(name) {
			logConfigValidationWarningAtPath(
				[]string{"geoip", "presets", name},
				"Warning: invalid geoip.presets name %q; skipping", name,
			)
			delete(cfg.Server.GeoIP.Presets, name)
			continue
		}
		cfg.Server.GeoIP.Presets[name] = normalizeCountryCodes(codes, "geoip.presets."+name)
	}
	cfg.Server.Security.Allowlist = validateIPEntries(cfg.Server.Security.Allowlist, "security.allowlist", true)
	cfg.Server.Security.IPBlock.Addresses = validateIPEntries(cfg.Server.Security.IPBlock.Addresses, "security.ip_block.addresses", false)
	if cfg.Server.Port != "" {
		ports, err := ParsePortSpec(cfg.Server.Port)
		if err != nil {
			logConfigValidationWarning("Warning: invalid server.port; using a random port")
			cfg.Server.Port = ""
		} else {
			canonical := make([]string, len(ports))
			for index, port := range ports {
				canonical[index] = strconv.Itoa(port)
			}
			cfg.Server.Port = strings.Join(canonical, ",")
		}
	}
	if !regexp.MustCompile(`^v[1-9][0-9]*$`).MatchString(cfg.Server.APIVersion) {
		logConfigValidationWarning("Warning: invalid server.api_version; using %s", defaults.Server.APIVersion)
		cfg.Server.APIVersion = defaults.Server.APIVersion
	}
	if cfg.Server.MaxRadiusMiles <= 0 || cfg.Server.MaxRadiusMiles > 100 {
		logConfigValidationWarning("Warning: invalid server.max_radius_miles; using %.0f", defaults.Server.MaxRadiusMiles)
		validRadius := func(candidate any) bool {
			switch radius := candidate.(type) {
			case int:
				return radius > 0 && radius <= 100
			case int64:
				return radius > 0 && radius <= 100
			case float64:
				return radius > 0 && radius <= 100
			default:
				return false
			}
		}
		if candidate, ok := lowerValidatedConfigValue("server.max_radius_miles", defaults.Server.MaxRadiusMiles, reflect.TypeOf(defaults.Server.MaxRadiusMiles), validRadius); ok {
			switch radius := candidate.(type) {
			case int:
				cfg.Server.MaxRadiusMiles = float64(radius)
			case int64:
				cfg.Server.MaxRadiusMiles = float64(radius)
			case float64:
				cfg.Server.MaxRadiusMiles = radius
			}
		} else {
			cfg.Server.MaxRadiusMiles = defaults.Server.MaxRadiusMiles
		}
	}
	if cfg.Server.BaseURL == "" {
		logConfigValidationWarning("Warning: invalid server.base_path; using %s", defaults.Server.BaseURL)
		cfg.Server.BaseURL = defaults.Server.BaseURL
	}
	if !strings.HasPrefix(cfg.Server.BaseURL, "/") || strings.Contains(cfg.Server.BaseURL, "..") || strings.ContainsAny(cfg.Server.BaseURL, "?#") {
		logConfigValidationWarning("Warning: invalid server.base_path; using %s", defaults.Server.BaseURL)
		cfg.Server.BaseURL = defaults.Server.BaseURL
	}
	if cfg.Server.Limits.MaxBodySize == "" {
		logConfigValidationWarning("Warning: invalid limit.max_body_size; using default %s", defaults.Server.Limits.MaxBodySize)
		cfg.Server.Limits.MaxBodySize = defaults.Server.Limits.MaxBodySize
	}
	if cfg.Server.Limits.ReadTimeout == "" {
		logConfigValidationWarning("Warning: invalid limit.read_timeout; using default %s", defaults.Server.Limits.ReadTimeout)
		cfg.Server.Limits.ReadTimeout = defaults.Server.Limits.ReadTimeout
	}
	if cfg.Server.Limits.WriteTimeout == "" {
		logConfigValidationWarning("Warning: invalid limit.write_timeout; using default %s", defaults.Server.Limits.WriteTimeout)
		cfg.Server.Limits.WriteTimeout = defaults.Server.Limits.WriteTimeout
	}
	if cfg.Server.Limits.IdleTimeout == "" {
		logConfigValidationWarning("Warning: invalid limit.idle_timeout; using default %s", defaults.Server.Limits.IdleTimeout)
		cfg.Server.Limits.IdleTimeout = defaults.Server.Limits.IdleTimeout
	}
	if _, err := ParseSize(cfg.Server.Limits.MaxBodySize); err != nil {
		logConfigValidationWarning("Warning: invalid limit.max_body_size; using default")
		cfg.Server.Limits.MaxBodySize = defaults.Server.Limits.MaxBodySize
	}
	if cfg.Server.Limits.MaxActiveRequests < 1 || cfg.Server.Limits.MaxActiveRequests > 65536 {
		logConfigValidationWarningAtPath([]string{"limit", "max_active_requests"}, "Warning: invalid limit.max_active_requests; using default")
		cfg.Server.Limits.MaxActiveRequests = defaults.Server.Limits.MaxActiveRequests
	}
	for _, setting := range []struct {
		key      string
		value    *string
		fallback string
	}{
		{key: "limit.read_timeout", value: &cfg.Server.Limits.ReadTimeout, fallback: defaults.Server.Limits.ReadTimeout},
		{key: "limit.write_timeout", value: &cfg.Server.Limits.WriteTimeout, fallback: defaults.Server.Limits.WriteTimeout},
		{key: "limit.idle_timeout", value: &cfg.Server.Limits.IdleTimeout, fallback: defaults.Server.Limits.IdleTimeout},
	} {
		duration, err := time.ParseDuration(*setting.value)
		if err != nil || duration < time.Second || duration > 10*time.Minute {
			logConfigValidationWarning("Warning: invalid %s; using %s", setting.key, setting.fallback)
			*setting.value = setting.fallback
		}
	}
	if cfg.Server.Compression.Level < 1 || cfg.Server.Compression.Level > 9 {
		logConfigValidationWarning("Warning: invalid compression.level; using %d", defaults.Server.Compression.Level)
		cfg.Server.Compression.Level = defaults.Server.Compression.Level
	}
	if len(cfg.Server.Compression.Types) == 0 {
		logConfigValidationWarning("Warning: invalid compression.types; using defaults")
		cfg.Server.Compression.Types = defaults.Server.Compression.Types
	}
	for _, limit := range []struct {
		name         string
		current      *RateLimitRule
		defaultValue RateLimitRule
	}{
		{name: "read", current: &cfg.Server.RateLimit.Read, defaultValue: defaults.Server.RateLimit.Read},
		{name: "write", current: &cfg.Server.RateLimit.Write, defaultValue: defaults.Server.RateLimit.Write},
		{name: "health", current: &cfg.Server.RateLimit.Health, defaultValue: defaults.Server.RateLimit.Health},
		{name: "strict", current: &cfg.Server.RateLimit.Strict, defaultValue: defaults.Server.RateLimit.Strict},
	} {
		if limit.current.Requests <= 0 {
			logConfigValidationWarningAtPath([]string{"limit", "rate", limit.name, "requests"}, "Warning: invalid limit.%s.requests; using default %d", limit.name, limit.defaultValue.Requests)
			limit.current.Requests = limit.defaultValue.Requests
		}
	}
	if cfg.Server.RateLimit.AuthFailures.Requests <= 0 {
		logConfigValidationWarningAtPath([]string{"limit", "rate", "auth_failures", "requests"}, "Warning: invalid limit.auth_failures.requests; using default %d", defaults.Server.RateLimit.AuthFailures.Requests)
		cfg.Server.RateLimit.AuthFailures.Requests = defaults.Server.RateLimit.AuthFailures.Requests
	}
	if cfg.Server.RateLimit.AuthFailures.PrefixRequests < 1 || cfg.Server.RateLimit.AuthFailures.PrefixRequests > 1_000_000 {
		logConfigValidationWarning("Warning: invalid limit.auth_failures.prefix_requests; using default %d", defaults.Server.RateLimit.AuthFailures.PrefixRequests)
		cfg.Server.RateLimit.AuthFailures.PrefixRequests = defaults.Server.RateLimit.AuthFailures.PrefixRequests
	}
	if cfg.Server.RateLimit.AuthFailures.GlobalRequests < 1 || cfg.Server.RateLimit.AuthFailures.GlobalRequests > 1_000_000 {
		logConfigValidationWarning("Warning: invalid limit.auth_failures.global_requests; using default %d", defaults.Server.RateLimit.AuthFailures.GlobalRequests)
		cfg.Server.RateLimit.AuthFailures.GlobalRequests = defaults.Server.RateLimit.AuthFailures.GlobalRequests
	}
	if cfg.Server.RateLimit.GlobalBurst <= 0 {
		logConfigValidationWarning("Warning: invalid limit.global_burst; using default %d", defaults.Server.RateLimit.GlobalBurst)
		cfg.Server.RateLimit.GlobalBurst = defaults.Server.RateLimit.GlobalBurst
	}
	validateWebConfig(cfg, defaults)
	syncConfigAliases(cfg)
}

func validateInternationalizationConfig(value *InternationalizationConfig, defaults InternationalizationConfig) {
	allowed := make([]string, 0, len(value.AvailableLanguages))
	seen := make(map[string]bool, len(value.AvailableLanguages))
	for index, language := range value.AvailableLanguages {
		code := canonicalConfiguredLanguage(language)
		if code == "" || !i18n.IsSupported(code) || seen[code] {
			logConfigValidationWarningAtPath([]string{"server", "i18n", "available_languages", configPathIndex(index)}, "invalid or duplicate language; ignoring")
			continue
		}
		seen[code] = true
		allowed = append(allowed, code)
	}
	if len(allowed) == 0 {
		logConfigValidationWarningAtPath([]string{"server", "i18n", "available_languages"}, "no supported languages configured; using defaults")
		allowed = append(allowed, defaults.AvailableLanguages...)
	}
	value.AvailableLanguages = allowed
	defaultLanguage := canonicalConfiguredLanguage(value.DefaultLanguage)
	if defaultLanguage == "" || !i18n.IsSupported(defaultLanguage) || (defaultLanguage != "en" && !seen[defaultLanguage]) {
		logConfigValidationWarningAtPath([]string{"server", "i18n", "default_language"}, "invalid or unavailable default language; using %q", defaults.DefaultLanguage)
		defaultLanguage = defaults.DefaultLanguage
	}
	value.DefaultLanguage = defaultLanguage
}

func canonicalConfiguredLanguage(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if index := strings.IndexAny(value, "-_."); index >= 0 {
		value = value[:index]
	}
	return value
}

// ResolveBrandingText returns the configured branding copy for one language.
func ResolveBrandingText(value any, requestedLanguage, defaultLanguage string) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]string:
		return resolveBrandingLanguageMap(typed, requestedLanguage, defaultLanguage)
	case map[string]any:
		localized := make(map[string]string, len(typed))
		for language, item := range typed {
			if text, ok := item.(string); ok {
				localized[language] = text
			}
		}
		return resolveBrandingLanguageMap(localized, requestedLanguage, defaultLanguage)
	default:
		return ""
	}
}

func resolveBrandingLanguageMap(values map[string]string, requestedLanguage, defaultLanguage string) string {
	canonical := make(map[string]string, len(values))
	for language, text := range values {
		canonical[canonicalConfiguredLanguage(language)] = text
	}
	for _, language := range []string{requestedLanguage, defaultLanguage, "en"} {
		if text, ok := canonical[canonicalConfiguredLanguage(language)]; ok {
			return text
		}
	}
	keys := make([]string, 0, len(canonical))
	for language := range canonical {
		keys = append(keys, language)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return canonical[keys[0]]
}

func configPathIndex(index int) string {
	return configPathIndexPrefix + strconv.Itoa(index)
}

func validClientIPHeader(value string) bool {
	if strings.EqualFold(strings.TrimSpace(value), "auto") {
		return true
	}
	for _, header := range []string{"X-Forwarded-For", "Forwarded", "CF-Connecting-IP", "True-Client-IP", "X-Real-IP", "X-Client-IP"} {
		if strings.EqualFold(strings.TrimSpace(value), header) {
			return true
		}
	}
	return false
}

func validateWebUINotifications(settings *WebUINotificationConfig, defaults WebUINotificationConfig) {
	switch settings.Position {
	case "top-right", "top-left", "bottom-right", "bottom-left":
	default:
		logConfigValidationWarning("Warning: invalid notify.webui.position; using %s", defaults.Position)
		settings.Position = defaults.Position
	}
	if settings.Duration < 0 || settings.Duration > 300 {
		logConfigValidationWarning("Warning: invalid notify.webui.duration; using %d", defaults.Duration)
		settings.Duration = defaults.Duration
	}
	if settings.WarningDuration < 0 || settings.WarningDuration > 300 {
		logConfigValidationWarning("Warning: invalid notify.webui.warning_duration; using %d", defaults.WarningDuration)
		settings.WarningDuration = defaults.WarningDuration
	}
}

func validateEmailEvents(events *[]string, defaults []string) {
	if *events == nil {
		*events = append([]string(nil), defaults...)
		return
	}
	validNames := map[string]struct{}{
		"startup": {}, "shutdown": {},
		"backup_complete": {}, "backup_failed": {},
		"ssl_expiring": {}, "ssl_renewed": {}, "ssl_renewal_failed": {},
		"security_alert": {}, "scheduler_error": {}, "ip_blocked": {},
		"update_available": {}, "update_installed": {}, "update_failed": {}, "update_staged": {},
		"maintenance_entered": {}, "maintenance_recovered": {},
	}
	valid := make([]string, 0, len(*events))
	for index, name := range *events {
		if _, ok := validNames[name]; !ok {
			logConfigValidationWarningAtPath(
				[]string{"notify", "email", "events", configPathIndexPrefix + strconv.Itoa(index)},
				"Warning: invalid notify.email.events[%d]; ignoring", index,
			)
			continue
		}
		valid = append(valid, name)
	}
	*events = valid
}

func validateLoggingConfig(logs, defaults *LoggingConfig) {
	logs.Level = strings.ToLower(strings.TrimSpace(logs.Level))
	if logs.Level != "" && logs.Level != "debug" && logs.Level != "info" && logs.Level != "warn" && logs.Level != "error" {
		logConfigValidationWarning("Warning: invalid log.level %q; using mode default", logs.Level)
		logs.Level = defaults.Level
	}
	if !validRotationPolicy(logs.Defaults.Rotate) {
		logConfigValidationWarning("Warning: invalid log.rotate %q; using default", logs.Defaults.Rotate)
		logs.Defaults.Rotate = defaults.Defaults.Rotate
	}
	if !validRetentionPolicy(logs.Defaults.Keep) {
		logConfigValidationWarning("Warning: invalid log.keep %q; using default", logs.Defaults.Keep)
		logs.Defaults.Keep = defaults.Defaults.Keep
	}
	validate := func(name string, file *LogFileConfig, fallback LogFileConfig, formats []string) {
		format := strings.ToLower(strings.TrimSpace(file.Format))
		valid := format == ""
		for _, allowed := range formats {
			valid = valid || format == allowed
		}
		if !valid {
			logConfigValidationWarning("Warning: invalid log.%s.type %q; using default", name, file.Format)
			file.Format = fallback.Format
		} else {
			file.Format = format
		}
		if name == "audit" && file.Format != "" && file.Format != "json" {
			logConfigValidationWarning("Warning: invalid log.audit.type; audit log format must be json")
			file.Format = "json"
		}
		if file.Filename == "" {
			file.Filename = fallback.Filename
		} else if filepath.Base(file.Filename) != file.Filename {
			logConfigValidationWarning("Warning: invalid log.%s.file; using default", name)
			file.Filename = fallback.Filename
		}
		if file.Rotate != "" && !validRotationPolicy(file.Rotate) {
			logConfigValidationWarning("Warning: invalid log.%s.rotate %q; using default", name, file.Rotate)
			file.Rotate = fallback.Rotate
		}
		if file.Keep != "" && !validRetentionPolicy(file.Keep) {
			logConfigValidationWarning("Warning: invalid log.%s.keep %q; using default", name, file.Keep)
			file.Keep = fallback.Keep
		}
		if name == "audit" && file.Events == nil {
			file.Events = fallback.Events
		}
	}
	validate("access", &logs.Access, defaults.Access, []string{"apache", "apache_common", "nginx", "json", "custom"})
	if logs.Access.Format == "custom" && logs.Defaults.Custom == "" {
		logConfigValidationWarning("Warning: invalid log.custom; custom access format is empty, using apache")
		logs.Access.Format = defaults.Access.Format
	}
	validate("server", &logs.Server, defaults.Server, []string{"text", "json"})
	validate("error", &logs.Error, defaults.Error, []string{"text", "json"})
	validate("audit", &logs.Audit, defaults.Audit, []string{"json"})
	validate("security", &logs.Security, defaults.Security, []string{"fail2ban", "syslog", "cef", "json", "text"})
	validate("debug", &logs.Debug, defaults.Debug, []string{"text", "json"})
	validateProtocolLogConfig(logs, defaults)
	validateRemoteLoggingConfig(logs, defaults)
	logs.Custom = logs.Defaults.Custom
	logs.Rotate = logs.Defaults.Rotate
	logs.Keep = logs.Defaults.Keep
}

func validateProtocolLogConfig(logs, defaults *LoggingConfig) {
	if logs.Protocol == nil {
		logs.Protocol = make(map[string]map[string]LogFileConfig, len(defaults.Protocol))
	}
	for service, streams := range logs.Protocol {
		defaultStreams, knownService := defaults.Protocol[service]
		if !knownService {
			logConfigValidationWarning("Warning: unknown log.protocol.%s; ignoring protocol log settings", service)
			delete(logs.Protocol, service)
			continue
		}
		for stream, file := range streams {
			fallback, knownStream := defaultStreams[stream]
			if !knownStream {
				logConfigValidationWarning("Warning: unknown log.protocol.%s.%s; ignoring protocol log settings", service, stream)
				delete(streams, stream)
				continue
			}
			if file.Filename == "" || filepath.Base(file.Filename) != file.Filename || file.Filename == "." || file.Filename == ".." || unsafeProtocolFilename.MatchString(file.Filename) {
				logConfigValidationWarning("Warning: invalid log.protocol.%s.%s.file; using default", service, stream)
				file.Filename = fallback.Filename
			}
			file.Format = strings.ToLower(strings.TrimSpace(file.Format))
			if file.Format == "" {
				file.Format = fallback.Format
			}
			if file.Format != "text" {
				logConfigValidationWarning("Warning: invalid log.protocol.%s.%s.type %q; using default", service, stream, file.Format)
				file.Format = fallback.Format
			}
			streams[stream] = file
		}
	}
	for service, defaultsForService := range defaults.Protocol {
		streams, exists := logs.Protocol[service]
		if !exists {
			streams = make(map[string]LogFileConfig, len(defaultsForService))
			logs.Protocol[service] = streams
		}
		for stream, fallback := range defaultsForService {
			if _, exists := streams[stream]; !exists {
				streams[stream] = fallback
			}
		}
	}
	used := map[string]string{
		logs.Access.Filename: "access", logs.Server.Filename: "server", logs.Error.Filename: "error",
		logs.Audit.Filename: "audit", logs.Security.Filename: "security", logs.Debug.Filename: "debug",
	}
	services := make([]string, 0, len(defaults.Protocol))
	for service := range defaults.Protocol {
		services = append(services, service)
	}
	sort.Strings(services)
	for _, service := range services {
		streams := logs.Protocol[service]
		streamNames := make([]string, 0, len(defaults.Protocol[service]))
		for stream := range defaults.Protocol[service] {
			streamNames = append(streamNames, stream)
		}
		sort.Strings(streamNames)
		for _, stream := range streamNames {
			file, exists := streams[stream]
			if !exists {
				continue
			}
			key := "protocol." + service + "." + stream
			fallback := defaults.Protocol[service][stream]
			if owner, duplicate := used[file.Filename]; duplicate && owner != key {
				logConfigValidationWarning("Warning: log.protocol.%s.%s.file duplicates %s.file; using %q", service, stream, owner, fallback.Filename)
				file.Filename = fallback.Filename
			}
			used[file.Filename] = key
			streams[stream] = file
		}
	}
}

func validateRemoteLoggingConfig(logs, defaults *LoggingConfig) {
	remote := &logs.Remote
	defaultRemote := defaults.Remote
	remote.Loki.Auth.Type = strings.ToLower(strings.TrimSpace(remote.Loki.Auth.Type))
	switch remote.Loki.Auth.Type {
	case "none", "bearer", "basic":
	default:
		remote.Loki.Auth.Type = defaultRemote.Loki.Auth.Type
	}
	if remote.Loki.BatchSize < 1 || remote.Loki.BatchSize > 10000 {
		remote.Loki.BatchSize = defaultRemote.Loki.BatchSize
	}
	if remote.Loki.QueueCapacity < 1 || remote.Loki.QueueCapacity > 100000 {
		remote.Loki.QueueCapacity = defaultRemote.Loki.QueueCapacity
	}
	flushInterval, err := time.ParseDuration(strings.TrimSpace(remote.Loki.FlushInterval))
	if err != nil || flushInterval <= 0 {
		remote.Loki.FlushInterval = defaultRemote.Loki.FlushInterval
	}
	if len(remote.Loki.Labels) == 0 {
		remote.Loki.Labels = cloneStringMap(defaultRemote.Loki.Labels)
	} else {
		for name := range remote.Loki.Labels {
			if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(name) {
				remote.Loki.Labels = cloneStringMap(defaultRemote.Loki.Labels)
				break
			}
		}
	}
	if remote.Loki.Enabled {
		if logging.ValidateLokiPushURL(remote.Loki.PushURL) != nil {
			logConfigValidationWarning("Warning: invalid metrics.loki.url; disabling Loki delivery")
			remote.Loki.Enabled = false
			remote.Loki.PushURL = ""
		}
	}

	remote.Syslog.Transport = strings.ToLower(strings.TrimSpace(remote.Syslog.Transport))
	switch remote.Syslog.Transport {
	case "udp", "tcp", "tls":
	default:
		logConfigValidationWarning("Warning: invalid log.syslog.transport; using default")
		remote.Syslog.Transport = defaultRemote.Syslog.Transport
	}
	remote.Syslog.Facility = strings.ToLower(strings.TrimSpace(remote.Syslog.Facility))
	if !validSyslogFacility(remote.Syslog.Facility) {
		remote.Syslog.Facility = defaultRemote.Syslog.Facility
	}
	if remote.Syslog.QueueCapacity < 1 {
		remote.Syslog.QueueCapacity = defaultRemote.Syslog.QueueCapacity
	}
	if remote.Syslog.Enabled && !validRemoteSyslogAddressForTransport(remote.Syslog.Address, remote.Syslog.Transport) {
		logConfigValidationWarning("Warning: invalid log.syslog.address; disabling remote syslog")
		remote.Syslog.Enabled = false
		remote.Syslog.Address = ""
	}
}

func validRemoteSyslogAddress(address string) bool {
	return validRemoteSyslogAddressForTransport(address, "udp")
}

func validRemoteSyslogAddressForTransport(address, transport string) bool {
	address = strings.TrimSpace(address)
	if address == "" {
		return false
	}
	if strings.HasPrefix(address, "/") {
		if transport == "tls" || !filepath.IsAbs(address) {
			return false
		}
		for _, character := range address {
			if character < 0x20 || character == 0x7f {
				return false
			}
		}
		return true
	}
	if strings.ContainsAny(address, " \t\r\n/\\") {
		return false
	}
	if strings.HasSuffix(strings.ToLower(address), ".sock") {
		return false
	}
	if host, port, err := net.SplitHostPort(address); err == nil {
		if host == "" || port == "" {
			return false
		}
		value, err := strconv.Atoi(port)
		return err == nil && value > 0 && value <= 65535
	}
	if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		return net.ParseIP(strings.Trim(address, "[]")) != nil
	}
	if strings.Count(address, ":") > 1 {
		return net.ParseIP(address) != nil
	}
	return net.ParseIP(address) != nil || regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*[A-Za-z0-9]$|^[A-Za-z0-9]$`).MatchString(address)
}

func validSyslogFacility(facility string) bool {
	switch facility {
	case "kern", "user", "mail", "daemon", "auth", "syslog", "lpr", "news", "uucp", "clock", "authpriv", "ftp", "ntp", "audit", "alert", "cron", "local0", "local1", "local2", "local3", "local4", "local5", "local6", "local7":
		return true
	default:
		return false
	}
}

func cloneStringMap(source map[string]string) map[string]string {
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func validRotationPolicy(policy string) bool {
	policy = strings.TrimSpace(strings.ToLower(policy))
	if policy == "" || policy == "never" {
		return true
	}
	parts := strings.Split(policy, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		switch part {
		case "daily", "weekly", "monthly", "yearly":
			continue
		}
		var multiplier int64
		if strings.HasSuffix(part, "gb") {
			multiplier, part = 1<<30, strings.TrimSuffix(part, "gb")
		} else if strings.HasSuffix(part, "mb") {
			multiplier, part = 1<<20, strings.TrimSuffix(part, "mb")
		} else {
			return false
		}
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil || n <= 0 || n > int64(^uint64(0)>>1)/multiplier {
			return false
		}
	}
	return len(parts) > 0
}

func validRetentionPolicy(policy string) bool {
	policy = strings.TrimSpace(strings.ToLower(policy))
	if policy == "" || policy == "none" || policy == "forever" {
		return true
	}
	if count, err := strconv.Atoi(policy); err == nil {
		return count >= 0
	}
	if schedule, value, ok := strings.Cut(policy, ":"); ok && (schedule == "weekly" || schedule == "monthly") {
		count, err := strconv.Atoi(value)
		return err == nil && count >= 0
	}
	if len(policy) > 1 && strings.ContainsRune("dwm", rune(policy[len(policy)-1])) {
		count, err := strconv.Atoi(policy[:len(policy)-1])
		return err == nil && count >= 0
	}
	return false
}

func validateCacheConfig(cache *CacheConfig, defaults CacheConfig) {
	warn := func(field, format string, args ...any) {
		logConfigValidationWarningAtPath([]string{"db", "cache", field}, format, args...)
	}
	cache.Type = strings.ToLower(strings.TrimSpace(cache.Type))
	if inferred := cacheTypeFromURL(cache.URL); inferred != "" {
		if cache.Type != "" && cache.Type != "memory" && cache.Type != inferred {
			warn("type", "Warning: invalid db.cache.type; db.cache.url selects %s, ignoring configured type %q", inferred, cache.Type)
		}
		cache.Type = inferred
	}
	switch cache.Type {
	case "", "memory":
		cache.Type = "memory"
	case "none", "valkey", "redis":
	default:
		warn("type", "Warning: invalid db.cache.type; using memory")
		cache.Type = defaults.Type
	}
	if cache.Host == "" {
		if strings.TrimSpace(cache.URL) == "" {
			warn("host", "Warning: invalid db.cache.host; using default %s", defaults.Host)
		}
		cache.Host = defaults.Host
	}
	if cache.Port < 1 || cache.Port > 65535 {
		if strings.TrimSpace(cache.URL) == "" {
			warn("port", "Warning: invalid db.cache.port; using default %d", defaults.Port)
		}
		cache.Port = defaults.Port
	}
	if cache.DB < 0 {
		if strings.TrimSpace(cache.URL) == "" {
			warn("db", "Warning: invalid db.cache.db; using default %d", defaults.DB)
		}
		cache.DB = defaults.DB
	}
	if cache.PoolSize < 1 {
		warn("pool_size", "Warning: invalid db.cache.pool_size; using default %d", defaults.PoolSize)
		cache.PoolSize = defaults.PoolSize
	}
	if _, err := time.ParseDuration(cache.Timeout); err != nil {
		warn("timeout", "Warning: invalid db.cache.timeout; using default %s", defaults.Timeout)
		cache.Timeout = defaults.Timeout
	}
	if strings.TrimSpace(cache.Prefix) == "" {
		warn("key_prefix", "Warning: invalid db.cache.key_prefix; using default %s", defaults.Prefix)
		cache.Prefix = defaults.Prefix
	}
}

func cacheTypeFromURL(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "redis", "rediss":
		return "redis"
	case "valkey", "valkeys":
		return "valkey"
	case "unix":
		return "valkey"
	default:
		return ""
	}
}

func validateWebConfig(cfg, defaults *ServerConfig) {
	validateWebSecurityHeaders(&cfg.Web, &defaults.Web)
	validateWebCSRFConfig(&cfg.Web.CSRF, defaults.Web.CSRF)
	validateWebLLMsConfig(&cfg.Web.LLMs)
	if cfg.Web.UI.Theme != "dark" && cfg.Web.UI.Theme != "light" && cfg.Web.UI.Theme != "auto" {
		logConfigValidationWarning("Warning: invalid web.ui.theme; using %s", defaults.Web.UI.Theme)
		cfg.Web.UI.Theme = defaults.Web.UI.Theme
	}
	if cfg.Web.UI.Accent != "" && !regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`).MatchString(cfg.Web.UI.Accent) {
		logConfigValidationWarning("Warning: invalid web.ui.accent; using the built-in accent")
		cfg.Web.UI.Accent = defaults.Web.UI.Accent
	}
	seo := &cfg.Server.SEO
	defaultSEO := defaults.Server.SEO
	if utf8.RuneCountInString(seo.TitleSeparator) > 8 {
		logConfigValidationWarning("Warning: invalid seo.title_separator; using default")
		seo.TitleSeparator = defaultSEO.TitleSeparator
	}
	if seo.Canonical != "" && !validAbsoluteHTTPSURL(seo.Canonical) {
		logConfigValidationWarning("Warning: invalid seo.canonical_url; using default")
		seo.Canonical = defaultSEO.Canonical
	}
	if seo.MetaTags == nil {
		seo.MetaTags = map[string]string{}
	}
	reserved := map[string]bool{"description": true, "keywords": true, "author": true, "robots": true, "viewport": true}
	for name := range seo.MetaTags {
		if !regexp.MustCompile(`^[a-z0-9:_.-]+$`).MatchString(name) || reserved[name] {
			logConfigValidationWarningAtPath(
				[]string{"seo", "meta_tags", name},
				"Warning: invalid seo.meta_tags key %q; entry ignored", name,
			)
			delete(seo.MetaTags, name)
		}
	}
	metaTagNames := make([]string, 0, len(seo.MetaTags))
	for name := range seo.MetaTags {
		metaTagNames = append(metaTagNames, name)
	}
	sort.Strings(metaTagNames)
	if len(metaTagNames) > 20 {
		for _, name := range metaTagNames[20:] {
			logConfigValidationWarningAtPath(
				[]string{"seo", "meta_tags", name},
				"Warning: seo.meta_tags exceeds the 20-entry limit; entry %q ignored", name,
			)
			delete(seo.MetaTags, name)
		}
	}
	if seo.OpenGraph.Type == "" {
		logConfigValidationWarning("Warning: invalid seo.opengraph.type; using default %s", defaultSEO.OpenGraph.Type)
		seo.OpenGraph.Type = defaultSEO.OpenGraph.Type
	}
	if seo.Twitter.Card != "summary" && seo.Twitter.Card != "summary_large_image" {
		logConfigValidationWarning("Warning: invalid seo.twitter.card; using default")
		seo.Twitter.Card = defaultSEO.Twitter.Card
	}
	if seo.Sitemap.MaxURLs < 1 || seo.Sitemap.MaxURLs > 50000 {
		logConfigValidationWarning("Warning: invalid seo.sitemap.max_urls; using default")
		seo.Sitemap.MaxURLs = defaultSEO.Sitemap.MaxURLs
	}
	if seo.Feed.MaxItems < 1 || seo.Feed.MaxItems > 200 {
		logConfigValidationWarning("Warning: invalid seo.feed.max_items; using default")
		seo.Feed.MaxItems = defaultSEO.Feed.MaxItems
	}
	providerPatterns := map[string]*regexp.Regexp{
		"google":    regexp.MustCompile(`^[A-Za-z0-9_-]{1,43}$`),
		"bing":      regexp.MustCompile(`^[A-F0-9]{1,32}$`),
		"yandex":    regexp.MustCompile(`^[a-f0-9]{1,32}$`),
		"baidu":     regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`),
		"pinterest": regexp.MustCompile(`^[a-f0-9]{1,32}$`),
		"facebook":  regexp.MustCompile(`^[a-z0-9]{1,64}$`),
	}
	for name, pattern := range providerPatterns {
		value := verificationValue(&seo.Verification, name)
		if *value != "" && !pattern.MatchString(*value) {
			logConfigValidationWarning("Warning: invalid seo.verification.%s; value ignored", name)
			*value = ""
		}
	}
	custom := seo.Verification.Custom[:0]
	customNamePattern := regexp.MustCompile(`^[A-Za-z0-9_:-]+$`)
	for index, tag := range seo.Verification.Custom {
		validName := (tag.Name != "") != (tag.Property != "")
		if tag.Name != "" {
			validName = validName && customNamePattern.MatchString(tag.Name)
		}
		if tag.Property != "" {
			validName = validName && customNamePattern.MatchString(tag.Property)
		}
		if !validName || tag.Content == "" || len(tag.Content) > 256 {
			logConfigValidationWarning("Warning: invalid seo.verification.custom[%d] entry ignored", index)
			continue
		}
		custom = append(custom, tag)
	}
	seo.Verification.Custom = custom
	if cfg.Server.CORS.AllowedOrigins == nil {
		cfg.Server.CORS.AllowedOrigins = append([]string(nil), defaults.Server.CORS.AllowedOrigins...)
	}
	validOrigins := true
	for _, raw := range cfg.Server.CORS.AllowedOrigins {
		if raw == "" || raw == "*" {
			continue
		}
		if !validCORSOrigin(raw) {
			validOrigins = false
			break
		}
	}
	if !validOrigins || (containsString(cfg.Server.CORS.AllowedOrigins, "*") && len(cfg.Server.CORS.AllowedOrigins) != 1) {
		logConfigValidationWarning("Warning: invalid web.cors; using defaults")
		cfg.Server.CORS.AllowedOrigins = append([]string(nil), defaults.Server.CORS.AllowedOrigins...)
	}
	if cfg.Server.CORS.MaxAge < 0 || cfg.Server.CORS.MaxAge > 86400 {
		logConfigValidationWarning("Warning: invalid web.cors.max_age; using default %d", defaults.Server.CORS.MaxAge)
		cfg.Server.CORS.MaxAge = defaults.Server.CORS.MaxAge
	}
}

func validateWebCSRFConfig(settings *WebCSRFConfig, defaults WebCSRFConfig) {
	settings.Secure = strings.ToLower(strings.TrimSpace(settings.Secure))
	if settings.Secure != "auto" && settings.Secure != "true" && settings.Secure != "false" {
		logConfigValidationWarning("Warning: invalid web.csrf.secure; using %s", defaults.Secure)
		settings.Secure = defaults.Secure
	}
	paths := make([]string, 0, len(settings.ExemptPaths))
	for index, pattern := range settings.ExemptPaths {
		pattern = strings.TrimSpace(pattern)
		if !validCSRFExemptPath(pattern) {
			logConfigValidationWarningAtPath(
				[]string{"web", "csrf", "exempt_paths", configPathIndex(index)},
				"Warning: invalid web.csrf.exempt_paths entry; entry ignored",
			)
			continue
		}
		paths = append(paths, pattern)
	}
	settings.ExemptPaths = paths
}

func validCSRFExemptPath(pattern string) bool {
	if !strings.HasPrefix(pattern, "/") || strings.ContainsAny(pattern, "?#") || pattern == "/api" || strings.HasPrefix(pattern, "/api/") {
		return false
	}
	_, err := path.Match(pattern, "")
	return err == nil
}

func validateWebLLMsConfig(settings *WebLLMsConfig) {
	if settings.CustomSections == nil {
		settings.CustomSections = []WebLLMsCustomSection{}
	}
	sections := make([]WebLLMsCustomSection, 0, min(len(settings.CustomSections), 10))
	for index, section := range settings.CustomSections {
		section.Title = strings.Join(strings.Fields(section.Title), " ")
		if len(sections) >= 10 || section.Title == "" || utf8.RuneCountInString(section.Title) > 80 || utf8.RuneCountInString(section.Content) > 4096 {
			logConfigValidationWarningAtPath(
				[]string{"web", "llms", "custom_sections", configPathIndex(index)},
				"Warning: invalid web.llms.custom_sections entry; entry skipped",
			)
			continue
		}
		sections = append(sections, section)
	}
	settings.CustomSections = sections
}

func validateWebSecurityHeaders(web, defaults *WebConfig) {
	if web.HSTS.MaxAgeSeconds < 0 {
		logConfigValidationWarning("Warning: invalid web.hsts.max_age_seconds; using default")
		web.HSTS.MaxAgeSeconds = defaults.HSTS.MaxAgeSeconds
	}
	if web.HSTS.Enabled && web.HSTS.MaxAgeSeconds == 0 {
		logConfigValidationWarning("Warning: web.hsts.max_age_seconds is zero; HSTS is disabled")
	}
	if web.HSTS.Preload && web.HSTS.MaxAgeSeconds < 31536000 {
		logConfigValidationWarning("Warning: web.hsts.preload requires max_age_seconds of at least one year; disabling preload")
		web.HSTS.Preload = false
	}
	if web.Reports.RateLimitPerMinute < 1 || web.Reports.RateLimitPerMinute > 10000 {
		logConfigValidationWarning("Warning: invalid web.reports.rate_limit_per_minute; using default")
		web.Reports.RateLimitPerMinute = defaults.Reports.RateLimitPerMinute
	}
	if web.Reports.RateLimitPerIPBurst < 1 || web.Reports.RateLimitPerIPBurst > web.Reports.RateLimitPerMinute {
		logConfigValidationWarning("Warning: invalid web.reports.rate_limit_per_ip_burst; using default")
		web.Reports.RateLimitPerIPBurst = defaults.Reports.RateLimitPerIPBurst
	}
	web.CSP.Mode = strings.ToLower(strings.TrimSpace(web.CSP.Mode))
	if web.CSP.Mode != "" && web.CSP.Mode != "enforce" && web.CSP.Mode != "report-only" {
		logConfigValidationWarning("Warning: invalid web.csp.mode; using default")
		web.CSP.Mode = defaults.CSP.Mode
	}
	if web.CSP.ReportsSampleRate < 0 || web.CSP.ReportsSampleRate > 1 {
		logConfigValidationWarning("Warning: invalid web.csp.reports_sample_rate; using default")
		web.CSP.ReportsSampleRate = defaults.CSP.ReportsSampleRate
	}
	for _, directive := range []struct {
		key   string
		value *string
	}{
		{key: "default_src_extra", value: &web.CSP.DefaultSrcExtra}, {key: "script_src_extra", value: &web.CSP.ScriptSrcExtra},
		{key: "style_src_extra", value: &web.CSP.StyleSrcExtra}, {key: "img_src_extra", value: &web.CSP.ImgSrcExtra},
		{key: "font_src_extra", value: &web.CSP.FontSrcExtra}, {key: "connect_src_extra", value: &web.CSP.ConnectSrcExtra},
		{key: "media_src_extra", value: &web.CSP.MediaSrcExtra}, {key: "worker_src_extra", value: &web.CSP.WorkerSrcExtra},
		{key: "manifest_src_extra", value: &web.CSP.ManifestSrcExtra}, {key: "frame_src_extra", value: &web.CSP.FrameSrcExtra},
		{key: "frame_ancestors_extra", value: &web.CSP.FrameAncestorsExtra}, {key: "base_uri_extra", value: &web.CSP.BaseURISrcExtra},
		{key: "form_action_extra", value: &web.CSP.FormActionExtra}, {key: "object_src_extra", value: &web.CSP.ObjectSrcExtra},
		{key: "default_src_override", value: &web.CSP.DefaultSrcOverride}, {key: "script_src_override", value: &web.CSP.ScriptSrcOverride},
		{key: "style_src_override", value: &web.CSP.StyleSrcOverride}, {key: "img_src_override", value: &web.CSP.ImgSrcOverride},
		{key: "font_src_override", value: &web.CSP.FontSrcOverride}, {key: "connect_src_override", value: &web.CSP.ConnectSrcOverride},
		{key: "media_src_override", value: &web.CSP.MediaSrcOverride}, {key: "worker_src_override", value: &web.CSP.WorkerSrcOverride},
		{key: "manifest_src_override", value: &web.CSP.ManifestSrcOverride}, {key: "frame_src_override", value: &web.CSP.FrameSrcOverride},
		{key: "frame_ancestors_override", value: &web.CSP.FrameAncestorsOverride}, {key: "base_uri_override", value: &web.CSP.BaseURIOverride},
		{key: "form_action_override", value: &web.CSP.FormActionOverride}, {key: "object_src_override", value: &web.CSP.ObjectSrcOverride},
	} {
		value := strings.TrimSpace(*directive.value)
		if len(value) > 2048 || strings.ContainsAny(value, ";\r\n\x00") {
			logConfigValidationWarning("Warning: invalid web.csp.%s; using an empty value", directive.key)
			value = ""
		}
		*directive.value = value
	}
	for name, setting := range map[string]*string{"coop": &web.Headers.COOP, "coep": &web.Headers.COEP, "corp": &web.Headers.CORP} {
		value := strings.ToLower(strings.TrimSpace(*setting))
		valid := false
		switch name {
		case "coop":
			valid = value == "unsafe-none" || value == "same-origin" || value == "same-origin-allow-popups"
		case "coep":
			valid = value == "unsafe-none" || value == "require-corp"
		case "corp":
			valid = value == "cross-origin" || value == "same-site" || value == "same-origin"
		}
		if !valid {
			logConfigValidationWarning("Warning: invalid web.headers.%s; using default", name)
			*setting = map[string]string{"coop": defaults.Headers.COOP, "coep": defaults.Headers.COEP, "corp": defaults.Headers.CORP}[name]
		} else {
			*setting = value
		}
	}
	web.Headers.CrossDomainPolicies = strings.ToLower(strings.TrimSpace(web.Headers.CrossDomainPolicies))
	switch web.Headers.CrossDomainPolicies {
	case "none", "master-only", "by-content-only", "by-ftp-only":
	default:
		logConfigValidationWarning("Warning: invalid web.headers.cross_domain_policies; using default")
		web.Headers.CrossDomainPolicies = defaults.Headers.CrossDomainPolicies
	}
	web.Headers.DNSPrefetchControl = strings.ToLower(strings.TrimSpace(web.Headers.DNSPrefetchControl))
	if web.Headers.DNSPrefetchControl != "" && web.Headers.DNSPrefetchControl != "on" && web.Headers.DNSPrefetchControl != "off" {
		logConfigValidationWarning("Warning: invalid web.headers.dns_prefetch_control; using default")
		web.Headers.DNSPrefetchControl = defaults.Headers.DNSPrefetchControl
	}
	if web.Headers.NEL.MaxAgeSeconds < 0 {
		logConfigValidationWarning("Warning: invalid web.headers.nel.max_age_seconds; using default")
		web.Headers.NEL.MaxAgeSeconds = defaults.Headers.NEL.MaxAgeSeconds
	}
	if web.Headers.NEL.SampleRate < 0 || web.Headers.NEL.SampleRate > 1 {
		logConfigValidationWarning("Warning: invalid web.headers.nel.sample_rate; using default")
		web.Headers.NEL.SampleRate = defaults.Headers.NEL.SampleRate
	}
}

func validAbsoluteHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
}

func validImageReference(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return true
	}
	if strings.HasPrefix(strings.ToLower(value), "data:") {
		return validImageDataURI(value)
	}
	u, err := url.Parse(value)
	if err == nil && u.Scheme != "" {
		return u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
	}
	if filepath.Base(value) != value || strings.ContainsAny(value, `/\\`) {
		return false
	}
	switch strings.ToLower(filepath.Ext(value)) {
	case ".svg", ".png", ".ico", ".webp", ".jpg":
		return true
	default:
		return false
	}
}

const maxBrandingDataURIBytes = 256 << 10

func validImageDataURI(value string) bool {
	if len(value) > maxBrandingDataURIBytes*4/3+1024 {
		return false
	}
	comma := strings.IndexByte(value, ',')
	if comma < len("data:")+1 {
		return false
	}
	metadata, payload := value[len("data:"):comma], value[comma+1:]
	parts := strings.Split(metadata, ";")
	if len(parts) != 2 || !strings.EqualFold(parts[1], "base64") {
		return false
	}
	contentType, _, err := mime.ParseMediaType(parts[0])
	if err != nil {
		return false
	}
	switch strings.ToLower(contentType) {
	case "image/png", "image/jpeg", "image/webp", "image/x-icon", "image/svg+xml":
	default:
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(payload)
	return err == nil && len(decoded) > 0 && len(decoded) <= maxBrandingDataURIBytes
}

func verificationValue(config *SEOVerificationConfig, name string) *string {
	switch name {
	case "google":
		return &config.Google
	case "bing":
		return &config.Bing
	case "yandex":
		return &config.Yandex
	case "baidu":
		return &config.Baidu
	case "pinterest":
		return &config.Pinterest
	default:
		return &config.Facebook
	}
}

func validCORSOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func normalizeMetricBuckets(values, fallback []float64, key string) []float64 {
	valid := len(values) > 0
	previous := 0.0
	for _, value := range values {
		if value <= previous || math.IsNaN(value) || math.IsInf(value, 0) {
			valid = false
			break
		}
		previous = value
	}
	if valid {
		return append([]float64(nil), values...)
	}
	logConfigValidationWarning("Warning: invalid metrics.%s; using defaults", key)
	return append([]float64(nil), fallback...)
}

func normalizeUpdateBranch(branch string) string {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case "", "stable":
		return "stable"
	case "beta":
		return "beta"
	case "devel", "daily", "rolling", "dev", "development":
		return "devel"
	default:
		return ""
	}
}

// WriteUpdateBranch persists the update channel in the file that supplies it.
func WriteUpdateBranch(configDir, branch string) error {
	branch = normalizeUpdateBranch(branch)
	if branch == "" {
		return fmt.Errorf("invalid update branch")
	}
	return PersistSetting(configDir, []string{"server", "update", "branch"}, branch)
}

func validateIPEntries(entries []AllowlistEntry, key string, rejectBroad bool) []AllowlistEntry {
	validated := make([]AllowlistEntry, 0, len(entries))
	for index, entry := range entries {
		entry.CIDR = strings.TrimSpace(entry.CIDR)
		var network *net.IPNet
		if _, parsed, err := net.ParseCIDR(entry.CIDR); err == nil {
			network = parsed
		} else if ip := net.ParseIP(entry.CIDR); ip != nil {
			if v4 := ip.To4(); v4 != nil {
				network = &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)}
			} else {
				network = &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)}
			}
		}
		if network == nil {
			logConfigValidationWarningAtPath(append(strings.Split(key, "."), configPathIndexPrefix+strconv.Itoa(index), "cidr"), "Warning: invalid %s[%d].cidr; skipping", key, index)
			continue
		}
		prefix, bits := network.Mask.Size()
		if rejectBroad && ((bits == 32 && prefix < 8) || (bits == 128 && prefix < 16)) {
			logConfigValidationWarningAtPath(append(strings.Split(key, "."), configPathIndexPrefix+strconv.Itoa(index), "cidr"), "Warning: overly broad %s[%d].cidr; skipping", key, index)
			continue
		}
		entry.CIDR = network.String()
		if strings.TrimSpace(entry.Description) == "" {
			entry.Description = "(no description)"
		}
		validated = append(validated, entry)
	}
	return validated
}

func normalizeCountryCodes(codes []string, field string) []string {
	valid := make([]string, 0, len(codes))
	seen := make(map[string]struct{}, len(codes))
	for index, code := range codes {
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(code) != 2 {
			logConfigValidationWarningAtPath(append(strings.Split(field, "."), configPathIndexPrefix+strconv.Itoa(index)), "Warning: invalid %s[%d] country code; skipping", field, index)
			continue
		}
		if _, err := language.ParseRegion(code); err != nil {
			logConfigValidationWarningAtPath(append(strings.Split(field, "."), configPathIndexPrefix+strconv.Itoa(index)), "Warning: invalid %s[%d] country code; skipping", field, index)
			continue
		}
		if _, exists := seen[code]; exists {
			continue
		}
		seen[code] = struct{}{}
		valid = append(valid, code)
	}
	return valid
}

func normalizeGeoIPBehavior(value, fallback, field string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "allow" || value == "deny" {
		return value
	}
	logConfigValidationWarningAtPath(strings.Split(field, "."), "Warning: invalid %s; using default %q", field, fallback)
	return fallback
}

func normalizeContentRestrictions(restrictions map[string][]string) map[string][]string {
	selectors := make([]string, 0, len(restrictions))
	for selector := range restrictions {
		selectors = append(selectors, selector)
	}
	sort.Strings(selectors)
	normalized := make(map[string][]string, len(restrictions))
	for _, rawSelector := range selectors {
		selector := strings.ToUpper(strings.TrimSpace(rawSelector))
		if selector != "UNKNOWN" && selector != "TOR" {
			if len(selector) != 2 {
				logConfigValidationWarningAtPath(
					[]string{"geoip", "content_restrictions", rawSelector},
					"Warning: invalid geoip.content_restrictions selector %q; skipping", rawSelector,
				)
				continue
			}
			if _, err := language.ParseRegion(selector); err != nil {
				logConfigValidationWarningAtPath(
					[]string{"geoip", "content_restrictions", rawSelector},
					"Warning: invalid geoip.content_restrictions selector %q; skipping", rawSelector,
				)
				continue
			}
		}
		seen := make(map[string]struct{}, len(restrictions[rawSelector]))
		for index, rawID := range restrictions[rawSelector] {
			id := strings.TrimSpace(rawID)
			resourceType, canonicalID, ok := strings.Cut(id, ":")
			if !ok || resourceType != "zipcode" || len(canonicalID) != 5 || !isASCIIDigits(canonicalID) {
				logConfigValidationWarningAtPath(
					[]string{"geoip", "content_restrictions", rawSelector, configPathIndexPrefix + strconv.Itoa(index)},
					"Warning: invalid geoip.content_restrictions ID; skipping",
				)
				continue
			}
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			normalized[selector] = append(normalized[selector], id)
		}
	}
	return normalized
}

func isASCIIDigits(value string) bool {
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return value != ""
}

func validPresetName(name string) bool {
	if name == "" || len(name) > 40 {
		return false
	}
	for _, char := range name {
		letter := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
		digit := char >= '0' && char <= '9'
		if !letter && !digit && char != '-' && char != '_' {
			return false
		}
	}
	return true
}

// ParseSize converts a byte count with an optional binary unit suffix.
func ParseSize(value string) (int64, error) {
	value = strings.TrimSpace(strings.ToUpper(value))
	unit := int64(1)
	for _, suffix := range []struct {
		name string
		size int64
	}{{"GIB", 1 << 30}, {"GB", 1 << 30}, {"G", 1 << 30}, {"MIB", 1 << 20}, {"MB", 1 << 20}, {"M", 1 << 20}, {"KIB", 1 << 10}, {"KB", 1 << 10}, {"K", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(value, suffix.name) {
			unit = suffix.size
			value = strings.TrimSpace(strings.TrimSuffix(value, suffix.name))
			break
		}
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number <= 0 || number > (1<<40)/unit {
		return 0, fmt.Errorf("invalid size")
	}
	return number * unit, nil
}
