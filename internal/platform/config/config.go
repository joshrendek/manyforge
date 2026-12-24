// Package config loads runtime configuration from the environment (12-factor).
// Secrets are never hard-coded; see .env.example for the full set.
package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/manyforge/manyforge/internal/platform/weborigin"
)

var mailingMessageDomainPattern = regexp.MustCompile(`^[a-z0-9.-]+$`)

// Config holds runtime configuration.
type Config struct {
	ManagedSES       ManagedSES
	Environment      string        // development or production
	Addr             string        // HTTP listen address
	DatabaseURL      string        // PostgreSQL DSN for the app role (non-superuser, non-BYPASSRLS)
	AccessTokenTTL   time.Duration // EdDSA access-token lifetime
	TrustedProxyCIDR string        // CIDR allowed to set the client IP via X-Forwarded-For
	JWTIssuer        string        // expected/stamped token issuer
	JWTAudience      string        // expected/stamped token audience
	JWTActiveKID     string        // kid of the persistent signing key (unset ⇒ ephemeral dev ring)
	JWTSigningKeyPEM string        // PKCS8 Ed25519 private key PEM for persistent JWT signing; inline or via *_PATH
	JWTVerifyKeys    string        // additional verify-only keys for rotation: "kid=<pkix pubkey pem>,..."
	RateLimitRPS     float64       // per-IP token refill rate for abuse-sensitive routes (FR-029)
	RateLimitBurst   float64       // per-IP burst allowance for abuse-sensitive routes
	// CloudflareSourceCIDR is the edge-address allowlist used to bind CF-IPCountry trust to the
	// forwarded connection source. It is required when TrustCFIPCountry is enabled.
	CloudflareSourceCIDR string
	// TrustCFIPCountry allows analytics collection to trust Cloudflare's CF-IPCountry header.
	// It is false by default and requires TrustedProxyCIDR plus CloudflareSourceCIDR; each request
	// is accepted only from a trusted peer whose forwarded connection source is a Cloudflare edge.
	// Enabling it also declares that the origin cannot be bypassed and the ingress overwrites the
	// forwarded source before the application receives it.
	TrustCFIPCountry bool

	// Support desk (spec 002).
	SMTPAddr                string // built-in inbound SMTP receiver listen address; empty disables it
	InboundWebhookSecret    string // HMAC-SHA256 secret for the provider webhook signature (constant-time verified)
	InboundBounceSecret     string // HMAC-SHA256 secret for the hard-bounce webhook signature; PURPOSE-SEPARATED from InboundWebhookSecret (a leak of one cannot forge the other)
	InboundReplyTokenSecret []byte // HMAC key minting/verifying the threading reply token; purpose-separated from the webhook + JWT secrets
	InboundSystemAddrSecret []byte // HMAC key deriving the unguessable system inbound-address localpart (FR-001); purpose-separated from the reply-token/webhook/JWT secrets
	BlobURL                 string // attachment object-storage backend (file:///… or s3://…); empty disables attachments
	InboundSystemDomain     string // platform-hosted domain that auto-provisioned system inbound addresses live on
	DKIMKeyPath             string // path to the default DKIM private key for verified custom sending identities
	InboundMaxBytes         int64  // max inbound message size (SMTP MaxMessageBytes + webhook body cap), FR-007/FR-020
	AttachmentMaxBytes      int64  // per-attachment size cap, FR-007

	// InboundTrustedAuthservIDs are the Authentication-Results authserv-ids whose
	// SPF/DKIM/DMARC verdicts are shown to agents (lower-cased); empty trusts none.
	// Resend-received mail only: other inbound transports trust none.
	InboundTrustedAuthservIDs []string

	IngestRateRPS     float64 // per-recipient inbound ingestion refill rate (loop/abuse bound, FR-018/FR-020)
	IngestRateBurst   float64 // per-recipient inbound ingestion burst allowance
	OutboundRateRPS   float64 // per-business outbound send refill rate (FR-020)
	OutboundRateBurst float64 // per-business outbound send burst allowance

	// OutboundMailDisabled rejects every outgoing message, regardless of provider.
	OutboundMailDisabled bool

	// Shared support and transactional mail use one selected provider. Business
	// mailing profiles remain independent overrides, never account-mail defaults.
	OutboundProvider            string // smtp (default), resend, or ses
	OutboundFromEmail           string // bare system sender address; required for API providers and transactional SMTP
	OutboundFromName            string // optional system sender display name
	OutboundResendAPIKey        string
	OutboundSESRegion           string
	OutboundSESAccessKeyID      string
	OutboundSESSecretAccessKey  string
	OutboundSESConfigurationSet string // optional SES configuration set

	// Optional shared SMTP relay for support mail and the mailing relay provider.
	// API providers (Resend and SES) do not require this transport.
	SMTPHost string
	SMTPPort int    // outbound relay port (default 587)
	SMTPUser string // SMTP AUTH username; empty ⇒ no auth
	SMTPPass string // SMTP AUTH password

	// Optional system-domain DKIM signing (FR-013 deliverability). All THREE must be
	// set to sign; otherwise outbound is sent unsigned (the locked default — DKIM is
	// not required for the system domain in dev / un-provisioned envs).
	SystemDKIMDomain        string // d= domain, e.g. the InboundSystemDomain
	SystemDKIMSelector      string // s= selector
	SystemDKIMPrivateKeyPEM string // PEM-encoded private key (ed25519 PKCS#8 or RSA); inline or via *_PATH

	// At-rest master key for sealing per-domain DKIM private keys (US4 custom
	// sending identities). Supplied via MANYFORGE_DKIM_MASTER_KEY as base64 or
	// hex; the decoded value MUST be 32 bytes (AES-256). Nil/empty when unset —
	// custom-domain signing then degrades to system-only and the server still
	// boots; only an explicitly-set-but-invalid key is a hard config error.
	DKIMMasterKey []byte

	// Agent runtime (US6 MCP host).
	// MCPMasterKey is the at-rest master key for sealing MCP server bearer tokens.
	// Supplied via MANYFORGE_MCP_MASTER_KEY as base64 or hex; the decoded value MUST
	// be 32 bytes (AES-256). Nil/empty when unset — auth-token creation then degrades
	// gracefully (the service returns ErrValidation on attempt); the server still boots
	// and MCP servers without auth can still be created. An explicitly-set-but-wrong-
	// length key is a hard config error caught here.
	MCPMasterKey []byte
	// AIMasterKey is the at-rest master key for sealing agent BYO provider credentials
	// (API keys). Supplied via MANYFORGE_AI_MASTER_KEY as base64 or hex; the decoded
	// value MUST be 32 bytes (AES-256). Nil/empty when unset — the credential HTTP
	// surface is disabled and the run engine cannot resolve BYO keys; the server still
	// boots. An explicitly-set-but-wrong-length key is a hard config error caught here.
	AIMasterKey []byte
	// MCPAllowLoopback permits the outbound MCP HTTP client to dial loopback
	// addresses. Default false (locked-secure); set true only for local dev MCP servers.
	MCPAllowLoopback bool

	// ConnectorMasterKey is the sealed-at-rest master key for connector credentials
	// (Jira, Zendesk, etc.). Supplied via MANYFORGE_CONNECTOR_MASTER_KEY as base64 or
	// hex; the decoded value MUST be 32 bytes (AES-256). Nil/empty when unset — the
	// connector stack (webhook handler, inbound-sync subscriber, reconciler) is disabled
	// and the server still boots. An explicitly-set-but-wrong-length key is a hard config
	// error caught here.
	ConnectorMasterKey []byte

	// GitHubAppMasterKey seals the instance GitHub App private key + client/webhook
	// secrets. MANYFORGE_GITHUB_APP_MASTER_KEY (base64/hex, 32 bytes). Nil when unset —
	// GitHub App integration disabled, server still boots. Set-but-wrong-length is fatal.
	GitHubAppMasterKey []byte

	// FeedbackMasterKey seals the per-ingest-key feedback secret used for HMAC-signed
	// verified ingress. Supplied via MANYFORGE_FEEDBACK_MASTER_KEY as base64 or hex; the
	// decoded value MUST be 32 bytes (AES-256). Nil/empty when unset — the verified tier is
	// disabled (anonymous ingress unaffected) and the server still boots. Set-but-wrong-length
	// is a hard config error caught here.
	FeedbackMasterKey []byte
	// MailingMasterKey seals list S2S signing secrets and BYO provider credentials.
	// MANYFORGE_MAILING_MASTER_KEY is optional at boot and must decode to 32 bytes when set.
	MailingMasterKey         []byte
	MailingRateRPS           float64
	MailingRateBurst         float64
	MailingSendBatch         int
	MailingSendEvery         time.Duration
	MailingLease             time.Duration
	MailingFanoutGlobal      int
	MailingFanoutPerCampaign int
	MailingRollupBatch       int
	MailingMessageDomain     string

	// Mailing provider webhooks (SES/Resend, SECREVIEW-M1). Provider egress IPs are
	// shared across every tenant, so the pre-auth per-IP ceiling is generous (it only
	// bounds unsigned junk); the real budget is per sending profile, applied after
	// the provider signature verifies.
	MailingWebhookIPRateRPS        float64
	MailingWebhookIPRateBurst      float64
	MailingWebhookProfileRateRPS   float64
	MailingWebhookProfileRateBurst float64

	// InstanceOperatorPrincipal gates instance setup routes (GitHub App manifest
	// creation, etc.). MANYFORGE_INSTANCE_OPERATOR_PRINCIPAL (UUID). uuid.Nil when
	// unset — setup routes reject everyone (404, no oracle). The operator finds
	// their principal id from GET /api/v1/me.
	InstanceOperatorPrincipal uuid.UUID
	// PublicBaseURL is the externally reachable instance base for GitHub App
	// callbacks and public mailing links (MANYFORGE_PUBLIC_BASE_URL). Enabling
	// public ingest CORS additionally requires it to be an exact valid origin.
	PublicBaseURL             string
	SearchConsoleClientID     string
	SearchConsoleClientSecret string
	// PublicIngestAllowedOrigins opts public feedback/telemetry into exact-origin CORS.
	// Empty disables CORS. The normalized PublicBaseURL origin is also allowed.
	PublicIngestAllowedOrigins []string

	// Agent run loop bounds (Spec 003 §8, manyforge-ji7). Defaults below mirror the code
	// defaults in agents.RunLimits (withDefaults backstops any zero). Tunable per-deployment
	// via env so the loop budget isn't a recompile.
	AgentMaxIterations      int           // MANYFORGE_AGENT_MAX_ITERATIONS (default 8)
	AgentMaxTokensPerRun    int           // MANYFORGE_AGENT_MAX_TOKENS_PER_RUN (default 100000)
	AgentMaxOutputTokens    int           // MANYFORGE_AGENT_MAX_OUTPUT_TOKENS (default 4096)
	AgentWallClock          time.Duration // MANYFORGE_AGENT_WALL_CLOCK (default 120s)
	AgentTemperature        float64       // MANYFORGE_AGENT_TEMPERATURE (default 0.0; deterministic)
	AgentRetriageCapPerHour int           // MANYFORGE_AGENT_RETRIAGE_CAP_PER_HOUR (default 5; per-ticket/agent reply re-triage cap)

	// Spec 007 code-review sandbox (slice 1).
	// SandboxImage is the opencode review sandbox Docker image.
	// Default: manyforge/opencode-sandbox:dev.
	SandboxImage string
	// EgressProxyImage is the allowlisting egress proxy Docker image.
	// Default: manyforge/egress-proxy:dev.
	EgressProxyImage string
	// SandboxEgressAllow is a comma-separated list of provider hostnames the
	// sandbox is allowed to reach through the egress proxy.
	// Default: api.anthropic.com,openrouter.ai,api.openai.com,router.huggingface.co,chatgpt.com.
	SandboxEgressAllow string
	// SandboxWorkRoot is the host-side directory used for per-run checkouts.
	// MUST be a path visible inside the Docker VM (on Colima/Mac that means
	// under $HOME, NOT /tmp). Default: $HOME/.cache/manyforge/sandbox.
	SandboxWorkRoot string
	// SandboxReviewTimeout is the wall-clock cap for a single sandbox review run
	// (CodeReviewService.Timeout), covering every provider including local ones
	// (Ollama/vLLM/LM Studio) now that all reviews route through the sandbox
	// (manyforge-9er) — there is no longer a separate host-side local-provider path.
	// Default 8m matches the prior hardcoded cloud-sandbox cap; operators running a
	// slow local model can raise it. Env: MANYFORGE_SANDBOX_REVIEW_TIMEOUT.
	SandboxReviewTimeout time.Duration
	// CodexRefreshInterval is how often the background codex token-refresh sweep runs.
	// Env: MANYFORGE_CODEX_REFRESH_INTERVAL (default 30m).
	CodexRefreshInterval time.Duration
	// CodexAccessRefreshMargin: refresh a codex access token this far before expiry, both in the
	// lazy run-path and as the scheduler's cutoff. Env: MANYFORGE_CODEX_ACCESS_REFRESH_MARGIN (default 5m).
	CodexAccessRefreshMargin time.Duration

	// SandboxMode selects which sandbox runner backs the code-review sandbox:
	// "off" (disabled), "docker" (DockerRunner), or "kube" (KubeRunner, Task 4.5).
	// Env: MANYFORGE_SANDBOX_MODE. Defaults to "kube" when KUBERNETES_SERVICE_HOST
	// is set (running in-cluster), else "docker". Any other value is a hard config
	// error caught here.
	SandboxMode string
	// SandboxNamespace is the namespace the KubeRunner creates per-review Jobs/
	// Secrets/ConfigMaps in, and the namespace the egress-proxy Service lives in
	// (ProxyAddr is derived from it in main.go). This is deliberately NOT
	// kube.Namespace() — that helper reads the RUNNING POD's own namespace (the
	// app's release namespace), which is a different namespace than the
	// dedicated sandbox namespace the Role/RoleBinding in charts/manyforge/
	// templates/rbac.yaml grant access to. Env: MANYFORGE_SANDBOX_NAMESPACE.
	// Defaults to "manyforge-sandbox", matching the chart's
	// .Values.sandbox.namespace default — keep the two in sync.
	SandboxNamespace string
	// SandboxPullSecret is the name of the image-pull Secret the KubeRunner
	// attaches to every per-review Job's PodSpec (imagePullSecrets), so a
	// private sandbox image (opencode-sandbox, egress-proxy) can be pulled in
	// the dedicated sandbox namespace. Env: MANYFORGE_SANDBOX_PULL_SECRET.
	// Default: "ghcr-auth", matching the chart's imagePullSecrets default —
	// keep the two in sync (see charts/manyforge/values.yaml sandbox.pullSecret).
	SandboxPullSecret string
}

// Load reads configuration from the environment, applying safe local defaults.
func Load() (Config, error) {
	cfg := Config{
		Environment:          env("MANYFORGE_ENVIRONMENT", defaultEnvironment()),
		Addr:                 env("MANYFORGE_ADDR", ":8080"),
		DatabaseURL:          os.Getenv("MANYFORGE_DATABASE_URL"),
		TrustedProxyCIDR:     os.Getenv("MANYFORGE_TRUSTED_PROXY_CIDR"),
		CloudflareSourceCIDR: os.Getenv("MANYFORGE_CF_SOURCE_CIDR"),
		JWTIssuer:            env("MANYFORGE_JWT_ISSUER", "manyforge"),
		JWTAudience:          env("MANYFORGE_JWT_AUDIENCE", "manyforge-api"),
		JWTActiveKID:         env("MANYFORGE_JWT_ACTIVE_KID", ""),
		JWTVerifyKeys:        env("MANYFORGE_JWT_VERIFY_KEYS", ""),
	}
	switch cfg.Environment {
	case "development", "production":
	default:
		return Config{}, fmt.Errorf("MANYFORGE_ENVIRONMENT: must be development or production")
	}

	ttl, err := envDuration("MANYFORGE_ACCESS_TOKEN_TTL", 15*time.Minute)
	if err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_ACCESS_TOKEN_TTL: %w", err)
	}
	cfg.AccessTokenTTL = ttl

	if cfg.RateLimitRPS, err = envFloat("MANYFORGE_RATELIMIT_RPS", 5); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_RATELIMIT_RPS: %w", err)
	}
	if cfg.RateLimitBurst, err = envFloat("MANYFORGE_RATELIMIT_BURST", 20); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_RATELIMIT_BURST: %w", err)
	}
	if cfg.TrustCFIPCountry, err = envBool("MANYFORGE_TRUST_CF_IPCOUNTRY", false); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_TRUST_CF_IPCOUNTRY: %w", err)
	}
	if cfg.TrustCFIPCountry || strings.TrimSpace(cfg.CloudflareSourceCIDR) != "" {
		trustedProxies, validateErr := validateCIDRList(
			"MANYFORGE_TRUSTED_PROXY_CIDR", cfg.TrustedProxyCIDR,
			minTrustedProxyIPv4Prefix, minTrustedProxyIPv6Prefix,
		)
		if validateErr != nil {
			return Config{}, validateErr
		}
		cloudflareSources, validateErr := validateCIDRList(
			"MANYFORGE_CF_SOURCE_CIDR", cfg.CloudflareSourceCIDR,
			minCloudflareSourceIPv4Prefix, minCloudflareSourceIPv6Prefix,
		)
		if validateErr != nil {
			return Config{}, validateErr
		}
		if cidrListsOverlap(trustedProxies, cloudflareSources) {
			return Config{}, fmt.Errorf(
				"MANYFORGE_TRUSTED_PROXY_CIDR must not overlap MANYFORGE_CF_SOURCE_CIDR",
			)
		}
	}

	// Persistent JWT signing key (Task 1.1): supplied inline (…_PEM) or via a
	// file path (…_PEM_PATH), mirroring the DKIM key pattern below. Unset ⇒ the
	// server falls back to the ephemeral dev key ring (see main.go); a
	// configured-but-unreadable path is a hard config error.
	cfg.JWTSigningKeyPEM = os.Getenv("MANYFORGE_JWT_SIGNING_KEY_PEM")
	if cfg.JWTSigningKeyPEM == "" {
		if p := os.Getenv("MANYFORGE_JWT_SIGNING_KEY_PEM_PATH"); p != "" {
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return Config{}, fmt.Errorf("MANYFORGE_JWT_SIGNING_KEY_PEM_PATH: %w", rerr)
			}
			cfg.JWTSigningKeyPEM = string(b)
		}
	}

	// Support desk (spec 002).
	cfg.SMTPAddr = os.Getenv("MANYFORGE_SMTP_ADDR")
	cfg.InboundWebhookSecret = os.Getenv("MANYFORGE_INBOUND_WEBHOOK_SECRET")
	// Hard-bounce webhook HMAC secret. Purpose-separated from the inbound-webhook
	// secret so a leak of one cannot forge the other; empty in dev fail-closes the
	// bounce verify (every signature is rejected, and the no-oracle ack still 202s).
	cfg.InboundBounceSecret = os.Getenv("MANYFORGE_INBOUND_BOUNCE_SECRET")
	// Reply-token HMAC key: purpose-separated from the webhook + JWT secrets so a
	// leak of one cannot forge the others. Decoded as raw bytes (the string is the
	// key material). Production requires it; when set it must be >= 32 bytes, and an
	// unset dev key is replaced by an ephemeral random one on the serve path
	// (ValidateServe + EnsureReplyTokenKey, SECREVIEW-L1).
	cfg.InboundReplyTokenSecret = []byte(os.Getenv("MANYFORGE_INBOUND_REPLY_TOKEN_SECRET"))
	// System inbound-address HMAC key (FR-001): derives the unguessable localpart of
	// the auto-provisioned b-…@<domain> address. Purpose-separated from the reply-token
	// key; empty in dev is tolerated (the address is still deterministic+idempotent,
	// just not key-protected against enumeration in dev).
	cfg.InboundSystemAddrSecret = []byte(os.Getenv("MANYFORGE_INBOUND_SYSTEM_ADDRESS_SECRET"))
	cfg.BlobURL = os.Getenv("MANYFORGE_BLOB_URL")
	cfg.InboundSystemDomain = env("MANYFORGE_INBOUND_SYSTEM_DOMAIN", "inbound.localhost")
	cfg.DKIMKeyPath = os.Getenv("MANYFORGE_DKIM_KEY_PATH")

	if cfg.InboundMaxBytes, err = envInt64("MANYFORGE_INBOUND_MAX_BYTES", 30<<20); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_INBOUND_MAX_BYTES: %w", err)
	}
	// SECREVIEW-M6: Authentication-Results verdicts are believed only from these
	// authserv-ids. Unset uses the id Resend's receiving pipeline stamps; an
	// explicitly empty value trusts none (every verdict shows as unknown).
	trustedAuthserv, ok := os.LookupEnv("MANYFORGE_INBOUND_TRUSTED_AUTHSERV_IDS")
	if !ok {
		trustedAuthserv = defaultInboundTrustedAuthservIDs
	}
	if cfg.InboundTrustedAuthservIDs, err = parseAuthservIDs(trustedAuthserv); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_INBOUND_TRUSTED_AUTHSERV_IDS: %w", err)
	}
	// SECREVIEW-L3: zero/negative would disable the raw-message download cap.
	if cfg.InboundMaxBytes <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_INBOUND_MAX_BYTES: must be a positive number of bytes")
	}
	if cfg.AttachmentMaxBytes, err = envInt64("MANYFORGE_ATTACHMENT_MAX_BYTES", 25<<20); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_ATTACHMENT_MAX_BYTES: %w", err)
	}
	if cfg.IngestRateRPS, err = envFloat("MANYFORGE_INGEST_RATE_RPS", 2); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_INGEST_RATE_RPS: %w", err)
	}
	if cfg.IngestRateBurst, err = envFloat("MANYFORGE_INGEST_RATE_BURST", 20); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_INGEST_RATE_BURST: %w", err)
	}
	if cfg.OutboundRateRPS, err = envFloat("MANYFORGE_OUTBOUND_RATE_RPS", 2); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_OUTBOUND_RATE_RPS: %w", err)
	}
	if cfg.OutboundRateBurst, err = envFloat("MANYFORGE_OUTBOUND_RATE_BURST", 20); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_OUTBOUND_RATE_BURST: %w", err)
	}

	// Validate only the selected shared provider's prerequisites.
	if cfg.OutboundMailDisabled, err = envBool("MANYFORGE_OUTBOUND_MAIL_DISABLED", false); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_OUTBOUND_MAIL_DISABLED: must be a boolean")
	}
	cfg.OutboundProvider = env("MANYFORGE_OUTBOUND_PROVIDER", "smtp")
	cfg.OutboundFromEmail = os.Getenv("MANYFORGE_OUTBOUND_FROM_EMAIL")
	cfg.OutboundFromName = os.Getenv("MANYFORGE_OUTBOUND_FROM_NAME")
	cfg.OutboundResendAPIKey = os.Getenv("MANYFORGE_OUTBOUND_RESEND_API_KEY")
	cfg.OutboundSESRegion = os.Getenv("MANYFORGE_OUTBOUND_SES_REGION")
	cfg.OutboundSESAccessKeyID = os.Getenv("MANYFORGE_OUTBOUND_SES_ACCESS_KEY_ID")
	cfg.OutboundSESSecretAccessKey = os.Getenv("MANYFORGE_OUTBOUND_SES_SECRET_ACCESS_KEY")
	cfg.OutboundSESConfigurationSet = os.Getenv("MANYFORGE_OUTBOUND_SES_CONFIGURATION_SET")
	if err := cfg.ValidateOutbound(); err != nil {
		return Config{}, err
	}
	cfg.SMTPHost = strings.TrimSpace(os.Getenv("MANYFORGE_SMTP_HOST"))
	cfg.SMTPPort = 587
	if cfg.OutboundProvider == "smtp" && !cfg.OutboundMailDisabled {
		if cfg.SMTPPort, err = envInt("MANYFORGE_SMTP_PORT", 587); err != nil {
			return Config{}, fmt.Errorf("MANYFORGE_SMTP_PORT: must be an integer")
		}
	}
	cfg.SMTPUser = os.Getenv("MANYFORGE_SMTP_USER")
	cfg.SMTPPass = os.Getenv("MANYFORGE_SMTP_PASS")

	// Optional system DKIM. The private key can be supplied inline (…_PEM) or via a
	// file path (…_PEM_PATH); a malformed path is a hard config error so a configured
	// key never silently degrades to unsigned (the no-DKIM default is the empty case).
	cfg.SystemDKIMDomain = os.Getenv("MANYFORGE_SYSTEM_DKIM_DOMAIN")
	cfg.SystemDKIMSelector = os.Getenv("MANYFORGE_SYSTEM_DKIM_SELECTOR")
	cfg.SystemDKIMPrivateKeyPEM = os.Getenv("MANYFORGE_SYSTEM_DKIM_PRIVATE_KEY_PEM")
	if cfg.SystemDKIMPrivateKeyPEM == "" {
		if p := os.Getenv("MANYFORGE_SYSTEM_DKIM_PRIVATE_KEY_PEM_PATH"); p != "" {
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				return Config{}, fmt.Errorf("MANYFORGE_SYSTEM_DKIM_PRIVATE_KEY_PEM_PATH: %w", rerr)
			}
			cfg.SystemDKIMPrivateKeyPEM = string(b)
		}
	}

	// DKIM master key (US4): unset ⇒ nil (no error, signing degrades to system);
	// set-but-not-32-bytes-after-decode ⇒ hard error so a misconfigured key never
	// silently disables custom-domain signing.
	if cfg.DKIMMasterKey, err = envKey32("MANYFORGE_DKIM_MASTER_KEY"); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_DKIM_MASTER_KEY: %w", err)
	}

	// MCP master key (US6): unset ⇒ nil (no error, auth-token sealing degrades);
	// set-but-not-32-bytes-after-decode ⇒ hard error so a misconfigured key never
	// silently disables MCP bearer-token protection.
	if cfg.MCPMasterKey, err = envKey32("MANYFORGE_MCP_MASTER_KEY"); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_MCP_MASTER_KEY: %w", err)
	}

	// AI master key (agent BYO credentials): unset ⇒ nil (no error, credential surface
	// disabled); set-but-not-32-bytes-after-decode ⇒ hard error so a misconfigured key
	// never silently disables BYO provider-key sealing.
	if cfg.AIMasterKey, err = envKey32("MANYFORGE_AI_MASTER_KEY"); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_AI_MASTER_KEY: %w", err)
	}

	// Agent runtime (US6): permit loopback MCP servers in dev; default false (locked-secure).
	if cfg.MCPAllowLoopback, err = envBool("MANYFORGE_MCP_ALLOW_LOOPBACK", false); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_MCP_ALLOW_LOOPBACK: %w", err)
	}

	// Connector master key (US3 Spec 004): unset ⇒ nil (no error, connector stack
	// disabled); set-but-not-32-bytes-after-decode ⇒ hard error so a misconfigured
	// key never silently disables the webhook handler/inbound-sync/reconciler.
	if cfg.ConnectorMasterKey, err = envKey32("MANYFORGE_CONNECTOR_MASTER_KEY"); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_CONNECTOR_MASTER_KEY: %w", err)
	}

	// GitHub App master key: unset ⇒ nil (no error, GitHub App integration disabled);
	// set-but-not-32-bytes-after-decode ⇒ hard error so a misconfigured key never
	// silently disables sealing of the instance GitHub App credentials.
	if cfg.GitHubAppMasterKey, err = envKey32("MANYFORGE_GITHUB_APP_MASTER_KEY"); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_GITHUB_APP_MASTER_KEY: %w", err)
	}

	// Feedback master key (Spec 006 verified-identity tier): unset ⇒ nil (no error,
	// verified tier disabled, anonymous ingress unaffected); set-but-not-32-bytes-
	// after-decode ⇒ hard error so a misconfigured key never silently disables
	// HMAC-signed verified ingress sealing.
	if cfg.FeedbackMasterKey, err = envKey32("MANYFORGE_FEEDBACK_MASTER_KEY"); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_FEEDBACK_MASTER_KEY: %w", err)
	}
	if cfg.MailingMasterKey, err = envKey32("MANYFORGE_MAILING_MASTER_KEY"); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_MASTER_KEY: %w", err)
	}
	if cfg.ManagedSES, err = loadManagedSES(); err != nil {
		return Config{}, err
	}
	if cfg.MailingRateRPS, err = envFloat("MANYFORGE_MAILING_RATE_RPS", 10); err != nil || cfg.MailingRateRPS <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_RATE_RPS: must be a positive number")
	}
	if cfg.MailingRateBurst, err = envFloat("MANYFORGE_MAILING_RATE_BURST", 50); err != nil || cfg.MailingRateBurst <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_RATE_BURST: must be a positive number")
	}
	if cfg.MailingWebhookIPRateRPS, err = envFloat("MANYFORGE_MAILING_WEBHOOK_IP_RATE_RPS", 50); err != nil || cfg.MailingWebhookIPRateRPS <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_WEBHOOK_IP_RATE_RPS: must be a positive number")
	}
	if cfg.MailingWebhookIPRateBurst, err = envFloat("MANYFORGE_MAILING_WEBHOOK_IP_RATE_BURST", 200); err != nil || cfg.MailingWebhookIPRateBurst < 1 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_WEBHOOK_IP_RATE_BURST: must be at least 1")
	}
	if cfg.MailingWebhookProfileRateRPS, err = envFloat("MANYFORGE_MAILING_WEBHOOK_PROFILE_RATE_RPS", 20); err != nil || cfg.MailingWebhookProfileRateRPS <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_WEBHOOK_PROFILE_RATE_RPS: must be a positive number")
	}
	if cfg.MailingWebhookProfileRateBurst, err = envFloat("MANYFORGE_MAILING_WEBHOOK_PROFILE_RATE_BURST", 200); err != nil || cfg.MailingWebhookProfileRateBurst < 1 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_WEBHOOK_PROFILE_RATE_BURST: must be at least 1")
	}
	if cfg.MailingSendBatch, err = envInt("MANYFORGE_MAILING_SEND_BATCH", 100); err != nil || cfg.MailingSendBatch <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_SEND_BATCH: must be a positive integer")
	}
	if cfg.MailingSendEvery, err = envDuration("MANYFORGE_MAILING_SEND_EVERY", 2*time.Second); err != nil || cfg.MailingSendEvery <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_SEND_EVERY: must be a positive duration")
	}
	if cfg.MailingLease, err = envDuration("MANYFORGE_MAILING_LEASE", 2*time.Minute); err != nil || cfg.MailingLease <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_LEASE: must be a positive duration")
	}
	if cfg.MailingFanoutGlobal, err = envInt("MANYFORGE_MAILING_FANOUT_GLOBAL", 1000); err != nil || cfg.MailingFanoutGlobal <= 0 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_FANOUT_GLOBAL: must be a positive integer")
	}
	if cfg.MailingFanoutPerCampaign, err = envInt("MANYFORGE_MAILING_FANOUT_PER_CAMPAIGN", 250); err != nil ||
		cfg.MailingFanoutPerCampaign <= 0 || cfg.MailingFanoutPerCampaign > cfg.MailingFanoutGlobal {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_FANOUT_PER_CAMPAIGN: must be positive and no greater than the global budget")
	}
	if cfg.MailingRollupBatch, err = envInt("MANYFORGE_MAILING_ROLLUP_BATCH", 100); err != nil ||
		cfg.MailingRollupBatch <= 0 || cfg.MailingRollupBatch > 100 {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_ROLLUP_BATCH: must be between 1 and 100")
	}
	cfg.MailingMessageDomain = strings.ToLower(strings.TrimSpace(env("MANYFORGE_MAILING_MESSAGE_DOMAIN", cfg.InboundSystemDomain)))
	if !mailingMessageDomainPattern.MatchString(cfg.MailingMessageDomain) {
		return Config{}, fmt.Errorf("MANYFORGE_MAILING_MESSAGE_DOMAIN: must be a domain")
	}

	// Instance operator principal (GitHub App setup gate): unset ⇒ uuid.Nil, so the
	// operator-only routes 404 for everyone until explicitly configured.
	if v := os.Getenv("MANYFORGE_INSTANCE_OPERATOR_PRINCIPAL"); v != "" {
		if cfg.InstanceOperatorPrincipal, err = uuid.Parse(v); err != nil {
			return Config{}, fmt.Errorf("MANYFORGE_INSTANCE_OPERATOR_PRINCIPAL: %w", err)
		}
	}
	cfg.PublicBaseURL = strings.TrimSuffix(os.Getenv("MANYFORGE_PUBLIC_BASE_URL"), "/")
	cfg.SearchConsoleClientID = strings.TrimSpace(os.Getenv("MANYFORGE_SEARCH_CONSOLE_CLIENT_ID"))
	cfg.SearchConsoleClientSecret = strings.TrimSpace(os.Getenv("MANYFORGE_SEARCH_CONSOLE_CLIENT_SECRET"))
	if raw := os.Getenv("MANYFORGE_PUBLIC_INGEST_ALLOWED_ORIGINS"); raw != "" {
		seen := make(map[string]struct{})
		for _, entry := range strings.Split(raw, ",") {
			origin, normalizeErr := weborigin.Normalize(entry)
			if normalizeErr != nil {
				return Config{}, fmt.Errorf("MANYFORGE_PUBLIC_INGEST_ALLOWED_ORIGINS: %w", normalizeErr)
			}
			if _, exists := seen[origin]; !exists {
				seen[origin] = struct{}{}
				cfg.PublicIngestAllowedOrigins = append(cfg.PublicIngestAllowedOrigins, origin)
			}
		}
		if cfg.PublicBaseURL, err = weborigin.Normalize(os.Getenv("MANYFORGE_PUBLIC_BASE_URL")); err != nil {
			return Config{}, fmt.Errorf("MANYFORGE_PUBLIC_BASE_URL: a valid instance origin is required when public ingest CORS is enabled: %w", err)
		}
	}
	if len(cfg.MailingMasterKey) > 0 {
		publicURL, parseErr := url.Parse(cfg.PublicBaseURL)
		if parseErr != nil || publicURL.Host == "" || (publicURL.Scheme != "http" && publicURL.Scheme != "https") {
			return Config{}, fmt.Errorf("MANYFORGE_PUBLIC_BASE_URL: an absolute http(s) URL is required when mailing is enabled")
		}
	}

	// Agent run loop bounds (Spec 003 §8). Defaults mirror agents.RunLimits; a malformed value
	// is a hard config error rather than a silent fallback (the loop budget is a safety bound).
	if cfg.AgentMaxIterations, err = envInt("MANYFORGE_AGENT_MAX_ITERATIONS", 8); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_AGENT_MAX_ITERATIONS: %w", err)
	}
	if cfg.AgentMaxTokensPerRun, err = envInt("MANYFORGE_AGENT_MAX_TOKENS_PER_RUN", 100_000); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_AGENT_MAX_TOKENS_PER_RUN: %w", err)
	}
	if cfg.AgentMaxOutputTokens, err = envInt("MANYFORGE_AGENT_MAX_OUTPUT_TOKENS", 4096); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_AGENT_MAX_OUTPUT_TOKENS: %w", err)
	}
	if cfg.AgentWallClock, err = envDuration("MANYFORGE_AGENT_WALL_CLOCK", 120*time.Second); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_AGENT_WALL_CLOCK: %w", err)
	}
	if cfg.AgentTemperature, err = envFloat("MANYFORGE_AGENT_TEMPERATURE", 0.0); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_AGENT_TEMPERATURE: %w", err)
	}
	if cfg.AgentRetriageCapPerHour, err = envInt("MANYFORGE_AGENT_RETRIAGE_CAP_PER_HOUR", 5); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_AGENT_RETRIAGE_CAP_PER_HOUR: %w", err)
	}

	// Spec 007 sandbox defaults. SandboxWorkRoot must be bind-mountable into the
	// Docker VM: on Colima/Mac only paths under $HOME are mirrored into the VM,
	// so we default to $HOME/.cache/manyforge/sandbox (never os.TempDir()/tmp).
	cfg.SandboxImage = env("MANYFORGE_SANDBOX_IMAGE", "manyforge/opencode-sandbox:dev")
	cfg.EgressProxyImage = env("MANYFORGE_EGRESS_PROXY_IMAGE", "manyforge/egress-proxy:dev")
	cfg.SandboxEgressAllow = env("MANYFORGE_SANDBOX_EGRESS_ALLOW", "api.anthropic.com,openrouter.ai,api.openai.com,router.huggingface.co,chatgpt.com")
	sandboxWorkRootDefault := "/tmp/mf-sandbox" // fallback only; overridden below when $HOME is available
	if home, herr := os.UserHomeDir(); herr == nil {
		sandboxWorkRootDefault = home + "/.cache/manyforge/sandbox"
	}
	cfg.SandboxWorkRoot = env("MANYFORGE_SANDBOX_WORK_ROOT", sandboxWorkRootDefault)

	if cfg.SandboxReviewTimeout, err = envDuration("MANYFORGE_SANDBOX_REVIEW_TIMEOUT", 8*time.Minute); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_SANDBOX_REVIEW_TIMEOUT: %w", err)
	}
	if cfg.CodexRefreshInterval, err = envDuration("MANYFORGE_CODEX_REFRESH_INTERVAL", 30*time.Minute); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_CODEX_REFRESH_INTERVAL: %w", err)
	}
	if cfg.CodexAccessRefreshMargin, err = envDuration("MANYFORGE_CODEX_ACCESS_REFRESH_MARGIN", 5*time.Minute); err != nil {
		return Config{}, fmt.Errorf("MANYFORGE_CODEX_ACCESS_REFRESH_MARGIN: %w", err)
	}

	// Sandbox mode (Task 4.1, Phase 4 k8s-native sandbox). Defaults to "kube" when
	// KUBERNETES_SERVICE_HOST is set (the standard in-cluster env var Kubernetes
	// injects into every pod), else "docker". Only the env var is consulted here —
	// this package must NOT import client-go — so the default is a cheap, offline
	// signal rather than a real in-cluster API probe.
	cfg.SandboxMode = env("MANYFORGE_SANDBOX_MODE", defaultSandboxMode())
	switch cfg.SandboxMode {
	case "off", "docker", "kube":
	default:
		return Config{}, fmt.Errorf("MANYFORGE_SANDBOX_MODE: must be off|docker|kube, got %q", cfg.SandboxMode)
	}

	// Single source of truth for the sandbox namespace (Task 4.5 fix): the
	// KubeRunner's Namespace and the egress-proxy ProxyAddr in main.go both
	// derive from this, not from kube.Namespace() (which reads the app pod's
	// OWN namespace — the wrong value here).
	cfg.SandboxNamespace = env("MANYFORGE_SANDBOX_NAMESPACE", "manyforge-sandbox")
	cfg.SandboxPullSecret = env("MANYFORGE_SANDBOX_PULL_SECRET", "ghcr-auth")

	return cfg, nil
}

// ValidateServe checks settings the long-running server requires but the
// `manyforge migrate` Job does not (the Job loads the same config without
// inbound secrets). Spec 017 R14: an empty reply-token HMAC key lets anyone forge
// a reply token and inject a message into any ticket of a business.
//
// SECREVIEW-L1: whenever the key is set (in ANY environment) it must carry at
// least MinReplyTokenKeyBytes of non-whitespace-trimmed material — a short key is
// brute-forceable offline from a single legitimate token. Non-production may leave
// it unset; the serve path then installs an ephemeral random key via
// EnsureReplyTokenKey so nothing ever signs or verifies with an empty key.
func (cfg Config) ValidateServe() error {
	if cfg.ManagedSES.Region != "" && (len(cfg.MailingMasterKey) == 0 || len(cfg.DKIMMasterKey) == 0) {
		return fmt.Errorf("managed SES requires the mailing and DKIM master keys")
	}

	if cfg.Environment == "production" && len(bytes.TrimSpace(cfg.InboundReplyTokenSecret)) == 0 {
		return errors.New("MANYFORGE_INBOUND_REPLY_TOKEN_SECRET: required in production")
	}
	if len(cfg.InboundReplyTokenSecret) > 0 && len(bytes.TrimSpace(cfg.InboundReplyTokenSecret)) < MinReplyTokenKeyBytes {
		return fmt.Errorf("MANYFORGE_INBOUND_REPLY_TOKEN_SECRET: must be at least %d bytes", MinReplyTokenKeyBytes)
	}
	return nil
}

// MinReplyTokenKeyBytes is the minimum reply-token HMAC key length (SECREVIEW-L1).
const MinReplyTokenKeyBytes = 32

// EnsureReplyTokenKey installs a random, process-lifetime reply-token key when
// none is configured outside production (SECREVIEW-L1), and reports whether it
// did so the caller can log a warning. Tokens minted under the ephemeral key stop
// verifying after a restart; threading then falls back to RFC 822 headers. Call
// it only after ValidateServe, which refuses an unset key in production.
func (cfg *Config) EnsureReplyTokenKey() (bool, error) {
	if len(cfg.InboundReplyTokenSecret) > 0 {
		return false, nil
	}
	if cfg.Environment == "production" {
		return false, errors.New("MANYFORGE_INBOUND_REPLY_TOKEN_SECRET: required in production")
	}
	raw := make([]byte, MinReplyTokenKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return false, fmt.Errorf("MANYFORGE_INBOUND_REPLY_TOKEN_SECRET: generate ephemeral key: %w", err)
	}
	// Hex-encode so the key has no whitespace bytes: ValidateServe measures the
	// trimmed key, and raw random bytes ending in 0x20/\t/\n would come up short.
	cfg.InboundReplyTokenSecret = []byte(hex.EncodeToString(raw))
	return true, nil
}

// ValidateOutbound checks the selected shared provider without disclosing input values.
// Disabled mail still rejects unknown providers and unsafe configured identities.
func (cfg Config) ValidateOutbound() error {
	switch cfg.OutboundProvider {
	case "", "smtp", "resend", "ses":
	default:
		return fmt.Errorf("MANYFORGE_OUTBOUND_PROVIDER: must be smtp, resend, or ses")
	}
	if strings.IndexFunc(cfg.OutboundFromName, unicode.IsControl) >= 0 {
		return fmt.Errorf("MANYFORGE_OUTBOUND_FROM_NAME: must not contain control characters")
	}
	if cfg.OutboundFromEmail != "" {
		address, err := mail.ParseAddress(cfg.OutboundFromEmail)
		if err != nil || strings.IndexFunc(cfg.OutboundFromEmail, unicode.IsControl) >= 0 ||
			address.Name != "" || address.Address != cfg.OutboundFromEmail {
			return fmt.Errorf("MANYFORGE_OUTBOUND_FROM_EMAIL: must be a bare email address without control characters")
		}
	}
	if cfg.OutboundMailDisabled || cfg.OutboundProvider == "" || cfg.OutboundProvider == "smtp" {
		return nil
	}
	if cfg.OutboundFromEmail == "" {
		return fmt.Errorf("MANYFORGE_OUTBOUND_FROM_EMAIL: required for the selected API provider")
	}
	if cfg.OutboundProvider == "resend" {
		if strings.TrimSpace(cfg.OutboundResendAPIKey) == "" {
			return fmt.Errorf("MANYFORGE_OUTBOUND_RESEND_API_KEY: required for resend")
		}
		return nil
	}
	if strings.TrimSpace(cfg.OutboundSESRegion) == "" {
		return fmt.Errorf("MANYFORGE_OUTBOUND_SES_REGION: required for ses")
	}
	if strings.TrimSpace(cfg.OutboundSESAccessKeyID) == "" {
		return fmt.Errorf("MANYFORGE_OUTBOUND_SES_ACCESS_KEY_ID: required for ses")
	}
	if strings.TrimSpace(cfg.OutboundSESSecretAccessKey) == "" {
		return fmt.Errorf("MANYFORGE_OUTBOUND_SES_SECRET_ACCESS_KEY: required for ses")
	}
	return nil
}

// defaultSandboxMode picks "kube" when KUBERNETES_SERVICE_HOST is present (the pod
// is running in-cluster), else "docker".
func defaultSandboxMode() string {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return "kube"
	}
	return "docker"
}

func defaultEnvironment() string {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return "production"
	}
	return "development"
}

// defaultInboundTrustedAuthservIDs is the authserv-id Resend's inbound pipeline
// (Amazon SES) stamps as the topmost Authentication-Results header, verified
// against real Resend-received mail.
const defaultInboundTrustedAuthservIDs = "amazonses.com"

// parseAuthservIDs splits a comma-separated authserv-id list, trimming,
// lower-casing and de-duplicating entries and skipping empty ones. An id is a
// single token (a domain name), so whitespace, ';', '=', quotes and comments are
// rejected rather than silently widening or breaking the match.
func parseAuthservIDs(raw string) ([]string, error) {
	var out []string
	for _, entry := range strings.Split(raw, ",") {
		id := strings.ToLower(strings.TrimSpace(entry))
		if id == "" {
			continue
		}
		if strings.ContainsAny(id, " \t;=\"()") {
			return nil, fmt.Errorf("invalid authserv-id %q", id)
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func envInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	return strconv.Atoi(v)
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	return time.ParseDuration(v)
}

func envFloat(key string, def float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	return strconv.ParseFloat(v, 64)
}

func envBool(key string, def bool) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	return strconv.ParseBool(v)
}

const (
	maxTrustCIDRs                 = 64
	minTrustedProxyIPv4Prefix     = 16
	minTrustedProxyIPv6Prefix     = 32
	minCloudflareSourceIPv4Prefix = 8
	minCloudflareSourceIPv6Prefix = 16
)

func validateCIDRList(key, value string, minIPv4Prefix, minIPv6Prefix int) ([]*net.IPNet, error) {
	count := 0
	var ipv4Ranges, ipv6Ranges []ipRange
	var networks []*net.IPNet
	for _, raw := range strings.Split(value, ",") {
		cidr := strings.TrimSpace(raw)
		if cidr == "" {
			continue
		}
		_, network, err := net.ParseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("%s contains invalid CIDR %q: %w", key, cidr, err)
		}
		prefixBits, addressBits := network.Mask.Size()
		minPrefix := minIPv6Prefix
		family := 6
		if addressBits == net.IPv4len*8 {
			minPrefix = minIPv4Prefix
			family = 4
		}
		if prefixBits < minPrefix {
			return nil, fmt.Errorf(
				"%s must use IPv%d prefixes /%d or narrower; got %q",
				key, family, minPrefix, cidr,
			)
		}
		r, bits := networkRange(network)
		if bits == net.IPv6len*8 && overlapsIPv4MappedRange(r) {
			return nil, fmt.Errorf("%s must use native IPv4 CIDRs instead of IPv4-mapped range %q", key, cidr)
		}
		if bits == net.IPv4len*8 {
			ipv4Ranges = append(ipv4Ranges, r)
		} else {
			ipv6Ranges = append(ipv6Ranges, r)
		}
		networks = append(networks, network)
		count++
		if count > maxTrustCIDRs {
			return nil, fmt.Errorf("%s must contain at most %d CIDRs", key, maxTrustCIDRs)
		}
	}
	if count == 0 {
		return nil, fmt.Errorf("%s must contain at least one CIDR", key)
	}
	if rangesCoverAddressSpace(ipv4Ranges, net.IPv4len*8) {
		return nil, fmt.Errorf("%s must not collectively trust every IPv4 peer", key)
	}
	if rangesCoverAddressSpace(ipv6Ranges, net.IPv6len*8) {
		return nil, fmt.Errorf("%s must not collectively trust every IPv6 peer", key)
	}
	return networks, nil
}

func cidrListsOverlap(a, b []*net.IPNet) bool {
	for _, left := range a {
		for _, right := range b {
			if left.Contains(right.IP) || right.Contains(left.IP) {
				return true
			}
		}
	}
	return false
}

type ipRange struct {
	start big.Int
	end   big.Int
}

func networkRange(network *net.IPNet) (ipRange, int) {
	prefixBits, addressBits := network.Mask.Size()
	ip := network.IP
	if addressBits == net.IPv4len*8 {
		ip = ip.To4()
	} else {
		ip = ip.To16()
	}

	var r ipRange
	r.start.SetBytes(ip)
	hostCount := new(big.Int).Lsh(big.NewInt(1), uint(addressBits-prefixBits))
	r.end.Sub(hostCount, big.NewInt(1))
	r.end.Add(&r.end, &r.start)
	return r, addressBits
}

func overlapsIPv4MappedRange(r ipRange) bool {
	mappedStart := new(big.Int).SetBytes(net.IP{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 0, 0, 0, 0})
	mappedEnd := new(big.Int).Add(new(big.Int).Set(mappedStart), new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 32), big.NewInt(1)))
	return r.start.Cmp(mappedEnd) <= 0 && r.end.Cmp(mappedStart) >= 0
}

func rangesCoverAddressSpace(ranges []ipRange, addressBits int) bool {
	if len(ranges) == 0 {
		return false
	}
	sort.Slice(ranges, func(i, j int) bool {
		return ranges[i].start.Cmp(&ranges[j].start) < 0
	})
	if ranges[0].start.Sign() != 0 {
		return false
	}

	coveredThrough := new(big.Int).Set(&ranges[0].end)
	for i := 1; i < len(ranges); i++ {
		nextAfterCovered := new(big.Int).Add(new(big.Int).Set(coveredThrough), big.NewInt(1))
		if ranges[i].start.Cmp(nextAfterCovered) > 0 {
			return false
		}
		if ranges[i].end.Cmp(coveredThrough) > 0 {
			coveredThrough.Set(&ranges[i].end)
		}
	}
	lastAddress := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), uint(addressBits)), big.NewInt(1))
	return coveredThrough.Cmp(lastAddress) >= 0
}

func envInt64(key string, def int64) (int64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	return strconv.ParseInt(v, 10, 64)
}

// envKey32 decodes a 32-byte key from base64 (std then url) or hex. An unset/empty
// var returns (nil, nil): the feature degrades rather than blocking boot. A value
// that fails to decode, or decodes to a non-32-byte length, is a hard error.
//
// Each encoding is tried in turn, preferring the first that yields exactly 32
// bytes. A 64-char hex key is also valid base64 (decoding to 48 bytes), so we
// must not commit to the first successful decode regardless of length.
// hexKey32Re anchors the bare-form hex auto-detect: exactly 64 hex chars (a 32-byte
// key). Anything else in bare form is treated as base64. This makes the hex-vs-base64
// choice deterministic instead of "first decoder that happens to yield 32 bytes".
var hexKey32Re = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// envKey32 loads a 32-byte secret from the named env var (manyforge-no9). The value
// is parsed unambiguously:
//   - "hex:<v>"    — v is hex (authoritative; no auto-detect)
//   - "base64:<v>" — v is base64, std or URL alphabet, padded or raw (authoritative)
//   - bare <v>     — auto-detected: a 64-char [0-9a-fA-F] string is hex; anything
//     else is base64. Back-compatible with the two canonical encodings of a 32-byte
//     key (44-char base64, 64-char hex); the explicit prefixes remove all doubt.
//
// Empty/unset ⇒ (nil, nil). A value that decodes but isn't 32 bytes, or doesn't
// decode at all, is a config error.
func envKey32(key string) ([]byte, error) {
	v := os.Getenv(key)
	if v == "" {
		return nil, nil
	}

	var (
		b   []byte
		err error
	)
	switch {
	case strings.HasPrefix(v, "hex:"):
		b, err = hex.DecodeString(strings.TrimPrefix(v, "hex:"))
	case strings.HasPrefix(v, "base64:"):
		b, err = decodeBase64(strings.TrimPrefix(v, "base64:"))
	case hexKey32Re.MatchString(v):
		b, err = hex.DecodeString(v)
	default:
		b, err = decodeBase64(v)
	}
	if err != nil {
		return nil, fmt.Errorf("not valid base64 or hex")
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("decoded key must be 32 bytes, got %d", len(b))
	}
	return b, nil
}

// decodeBase64 accepts a base64 string in either the standard or URL-safe alphabet,
// padded or raw (unpadded) — the four forms a 32-byte key can take.
func decodeBase64(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.URLEncoding,
		base64.RawStdEncoding, base64.RawURLEncoding,
	} {
		if b, derr := enc.DecodeString(s); derr == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("invalid base64")
}
