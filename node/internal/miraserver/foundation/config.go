package foundation

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/ssine/mira/node/internal/sitewire"
)

const (
	DefaultListenHost         = "127.0.0.1"
	DefaultListenPort         = 8787
	DefaultDatabaseURL        = "postgresql://mira:mira-local@127.0.0.1:55432/mira"
	DefaultMaxBodyBytes int64 = 64 * 1024 * 1024
	DefaultPoolSize     int32 = 20
)

// Config contains the process-independent Mira Server foundation settings.
// Environment names intentionally stay compatible with the released server.
type Config struct {
	WebRouting         WebRouting
	PreviewDomain      string
	PreviewIngresses   []PreviewIngress
	ListenHost         string
	ListenPort         int
	DatabaseURL        string
	CodexStoreEndpoint string
	SecureCookies      bool
	TrustProxyHeaders  bool
	MaxBodyBytes       int64
	PoolSize           int32
	SiteStreamBudget   int
	ColdStorage        ColdStorageConfig
}

func LoadConfig() (Config, error) {
	return ConfigFromLookup(os.LookupEnv)
}

func ConfigFromLookup(lookup func(string) (string, bool)) (Config, error) {
	host := envOr(lookup, "LISTEN_HOST", DefaultListenHost)
	portText := envOr(lookup, "LISTEN_PORT", strconv.Itoa(DefaultListenPort))
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return Config{}, fmt.Errorf("LISTEN_PORT must be an integer between 1 and 65535")
	}
	databaseURL := envOr(lookup, "DATABASE_URL", DefaultDatabaseURL)
	if databaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL must not be empty")
	}
	endpoint, present := lookup("MIRA_CODEX_STORE_ENDPOINT")
	if !present {
		endpoint = "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	}
	endpoint = strings.TrimSuffix(endpoint, "/")
	if endpoint == "" {
		return Config{}, fmt.Errorf("MIRA_CODEX_STORE_ENDPOINT must not be empty")
	}
	secureCookies, securePresent := lookup("MIRA_SECURE_COOKIES")
	trustProxy, _ := lookup("MIRA_TRUST_PROXY_HEADERS")
	poolSize, err := strconv.ParseInt(envOr(lookup, "MIRA_NODE_DATABASE_POOL_SIZE", strconv.Itoa(int(DefaultPoolSize))), 10, 32)
	if err != nil || poolSize < 4 || poolSize > 128 {
		return Config{}, fmt.Errorf("MIRA_NODE_DATABASE_POOL_SIZE must be an integer between 4 and 128")
	}
	streamBudget, err := sitewire.ParseStreamBudget(envOr(lookup, "MIRA_NODE_SITE_STREAM_BUDGET", ""))
	if err != nil {
		return Config{}, fmt.Errorf("MIRA_NODE_SITE_STREAM_BUDGET: %w", err)
	}
	previewDomain := strings.ToLower(strings.TrimSuffix(envOr(lookup, "MIRA_NODE_PREVIEW_DOMAIN", ""), "."))
	validDomain := regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	validPreview := len(previewDomain) <= 253 && strings.Contains(previewDomain, ".")
	for _, label := range strings.Split(previewDomain, ".") {
		validPreview = validPreview && validDomain.MatchString(label)
	}
	if previewDomain != "" && !validPreview {
		return Config{}, fmt.Errorf("MIRA_NODE_PREVIEW_DOMAIN must be a DNS suffix without wildcard or scheme")
	}
	secure := !securePresent || secureCookies != "false"
	previewIngresses, err := parsePreviewIngresses(envOr(lookup, "MIRA_NODE_PREVIEW_INGRESSES", ""), secure, previewDomain)
	if err != nil {
		return Config{}, err
	}
	webRouting, err := parseWebRouting(envOr(lookup, "MIRA_NODE_WEB_ROUTING", ""), secure, previewDomain, previewIngresses)
	if err != nil {
		return Config{}, err
	}
	coldStorage, err := parseColdStorage(lookup)
	if err != nil {
		return Config{}, err
	}
	return Config{
		WebRouting:    webRouting,
		ColdStorage:   coldStorage,
		PreviewDomain: previewDomain, PreviewIngresses: previewIngresses,
		ListenHost: host, ListenPort: port, DatabaseURL: databaseURL,
		CodexStoreEndpoint: endpoint,
		SecureCookies:      secure,
		TrustProxyHeaders:  trustProxy == "true",
		MaxBodyBytes:       DefaultMaxBodyBytes, PoolSize: int32(poolSize),
		SiteStreamBudget: streamBudget,
	}, nil
}

func envOr(lookup func(string) (string, bool), name, fallback string) string {
	if value, ok := lookup(name); ok {
		return value
	}
	return fallback
}
