// Command manyforge is the single deployable for the ManyForge platform
// (Constitution Principle V: modular monolith).
package main

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"expvar"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	smtp "github.com/emersion/go-smtp"
	"github.com/go-chi/chi/v5"

	"github.com/manyforge/manyforge/internal/account"
	"github.com/manyforge/manyforge/internal/agents"
	"github.com/manyforge/manyforge/internal/agents/coding"
	"github.com/manyforge/manyforge/internal/agents/coding/sandbox"
	"github.com/manyforge/manyforge/internal/agents/coding/sandbox/kube"
	"github.com/manyforge/manyforge/internal/analytics"
	"github.com/manyforge/manyforge/internal/authz"
	"github.com/manyforge/manyforge/internal/automations"
	"github.com/manyforge/manyforge/internal/clidist"
	"github.com/manyforge/manyforge/internal/codexoauth"
	"github.com/manyforge/manyforge/internal/connectors"
	"github.com/manyforge/manyforge/internal/connectors/jira"
	"github.com/manyforge/manyforge/internal/connectors/zendesk"
	"github.com/manyforge/manyforge/internal/crm"
	"github.com/manyforge/manyforge/internal/feedback"
	"github.com/manyforge/manyforge/internal/githubapp"
	"github.com/manyforge/manyforge/internal/inbox"
	"github.com/manyforge/manyforge/internal/invitations"
	"github.com/manyforge/manyforge/internal/mailing"
	mailprovider "github.com/manyforge/manyforge/internal/mailing/provider"
	mailrender "github.com/manyforge/manyforge/internal/mailing/render"
	mailtoken "github.com/manyforge/manyforge/internal/mailing/token"
	"github.com/manyforge/manyforge/internal/platform/auth"
	"github.com/manyforge/manyforge/internal/platform/blob"
	"github.com/manyforge/manyforge/internal/platform/config"
	mfcrypto "github.com/manyforge/manyforge/internal/platform/crypto"
	"github.com/manyforge/manyforge/internal/platform/db"
	"github.com/manyforge/manyforge/internal/platform/events"
	"github.com/manyforge/manyforge/internal/platform/httpx"
	"github.com/manyforge/manyforge/internal/platform/mcp"
	"github.com/manyforge/manyforge/internal/platform/netsafe"
	"github.com/manyforge/manyforge/internal/platform/notify"
	"github.com/manyforge/manyforge/internal/platform/observability"
	"github.com/manyforge/manyforge/internal/platform/outbound"
	"github.com/manyforge/manyforge/internal/platform/ratelimit"
	"github.com/manyforge/manyforge/internal/platform/secrets"
	"github.com/manyforge/manyforge/internal/platform/timeseries"
	"github.com/manyforge/manyforge/internal/portaldomain"
	"github.com/manyforge/manyforge/internal/telemetry"
	"github.com/manyforge/manyforge/internal/tenancy"
	"github.com/manyforge/manyforge/internal/ticketing"
	"github.com/manyforge/manyforge/internal/webui"
	"github.com/manyforge/manyforge/internal/work"
	"github.com/manyforge/manyforge/migrations"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// newAnalyticsPublicHandler wires the public collector's rate limit and edge-trust boundaries.
func newAnalyticsPublicHandler(
	database *db.DB,
	logger *slog.Logger,
	metrics *observability.Metrics,
	trusted []*net.IPNet,
	cloudflareSources []*net.IPNet,
	cfg config.Config,
) *analytics.PublicHandler {
	return &analytics.PublicHandler{
		DB:                           database,
		Logger:                       logger,
		Metrics:                      metrics,
		PerIP:                        ratelimit.NewTokenBucket(cfg.IngestRateRPS, cfg.IngestRateBurst),
		TrustedProxies:               trusted,
		CloudflareSourceRanges:       cloudflareSources,
		TrustCloudflareCountryHeader: cfg.TrustCFIPCountry,
	}
}

func main() {
	logger := observability.NewLogger(os.Getenv("LOG_LEVEL"))
	slog.SetDefault(logger)
	if len(os.Args) > 1 && os.Args[1] == "import-support-tickets" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err := importSupportTickets(ctx, os.Args[2:], os.Stdout)
		stop()
		if err != nil {
			logger.Error("bulk historical support import", "err", err)
			os.Exit(1)
		}
		return
	}
	metrics := observability.NewMetrics()

	cfg, err := config.Load()
	if err != nil {
		logger.Error("load config", "err", err)
		os.Exit(1)
	}

	// `manyforge migrate` applies migrations then exits.
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := db.Migrate(cfg.DatabaseURL, "migrations"); err != nil {
			logger.Error("migrate", "err", err)
			os.Exit(1)
		}
		logger.Info("migrations applied")
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "import-support-ticket" {
		if err := importSupportTicket(cfg, os.Args[2:], os.Stdin, os.Stdout); err != nil {
			logger.Error("historical support import", "err", err)
			os.Exit(1)
		}
		return
	}

	// Serve-only requirements (the migrate Job above does not carry them).
	if err := cfg.ValidateServe(); err != nil {
		logger.Error("load config", "err", err)
		os.Exit(1)
	}
	// SECREVIEW-L1: never sign or verify reply tokens with an empty (public) key.
	// Outside production an unset key is replaced by a random per-process one; the
	// key itself is never logged.
	if generated, err := cfg.EnsureReplyTokenKey(); err != nil {
		logger.Error("load config", "err", err)
		os.Exit(1)
	} else if generated {
		logger.Warn("MANYFORGE_INBOUND_REPLY_TOKEN_SECRET unset; using an ephemeral random reply-token key (reply tokens stop verifying after restart)")
	}

	ctx := context.Background()
	database, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("connect database", "err", err)
		os.Exit(1)
	}
	defer database.Close()

	// Fail fast on schema drift: refuse to serve a database that is behind the code. The
	// expected version is the highest embedded migration; a behind/dirty DB would otherwise
	// 500 opaquely at query time on a column/table a pending migration adds (run migrate).
	expectedSchema, err := migrations.LatestVersion()
	if err != nil {
		logger.Error("startup: determine expected schema version", "err", err)
		os.Exit(1)
	}
	if err := database.VerifySchemaCurrent(ctx, expectedSchema); err != nil {
		logger.Error("startup: refusing to serve (database schema drift)", "err", err, "expected_version", expectedSchema)
		os.Exit(1)
	}

	// JWT key ring: load a persistent Ed25519 key from config (Task 1.1) when
	// MANYFORGE_JWT_ACTIVE_KID + MANYFORGE_JWT_SIGNING_KEY_PEM[_PATH] are set,
	// so access tokens survive restarts and verify across replicas. Falls back
	// to an ephemeral dev key ring when unconfigured (see research R4).
	ring, configured, err := auth.LoadKeyRing(cfg.JWTIssuer, cfg.JWTAudience, cfg.JWTActiveKID, cfg.JWTSigningKeyPEM, cfg.JWTVerifyKeys)
	if err != nil {
		logger.Error("load configured JWT keys", "err", err)
		os.Exit(1)
	}
	if configured {
		logger.Info("using configured JWT keys", "kid", cfg.JWTActiveKID)
	} else {
		ring, err = auth.NewDevKeyRing(cfg.JWTIssuer, cfg.JWTAudience)
		if err != nil {
			logger.Error("build key ring", "err", err)
			os.Exit(1)
		}
		logger.Warn("using ephemeral dev JWT keys; access tokens are invalid across restarts")
	}

	var systemDKIM *notify.DKIMConfig
	if cfg.OutboundProvider == "smtp" && cfg.SMTPHost != "" && !cfg.OutboundMailDisabled {
		systemDKIM, err = dkimConfigFromCfg(cfg)
		if err != nil {
			logger.Error("parse system DKIM key", "err", err)
			os.Exit(1)
		}
	}
	sharedMail, err := outbound.New(ctx, cfg, outbound.Dependencies{
		Logger: logger, Suppression: notify.DBSuppression{DB: database},
		DKIM: systemDKIM, HTTPClient: &http.Client{Timeout: 30 * time.Second},
	})
	if err != nil {
		logger.Error("initialize shared outbound mail", "err", err)
		os.Exit(1)
	}
	if cfg.OutboundMailDisabled {
		logger.Warn("outbound mail explicitly disabled; all sends will be rejected")
	} else if cfg.OutboundProvider == "smtp" && cfg.SMTPHost == "" {
		logger.Warn("shared outbound SMTP is not configured; business API mailing profiles remain independent")
	} else {
		logger.Info("shared outbound mail transport selected", "provider", cfg.OutboundProvider)
	}
	if !cfg.OutboundMailDisabled && cfg.Environment == "production" && cfg.OutboundFromEmail == "" {
		logger.Warn("MANYFORGE_OUTBOUND_FROM_EMAIL unset; account and invitation mail unavailable")
	}
	passkeys, err := account.NewPasskeys(cfg.PublicBaseURL)
	if err != nil {
		logger.Warn("passkeys unavailable for the configured public base URL", "err", err)
	}
	acctSvc := &account.Service{
		Passkeys: passkeys,
		DB:       database, Ring: ring, Mailer: sharedMail.Mailer,
		AccessTTL: cfg.AccessTokenTTL, RefreshTTL: 30 * 24 * time.Hour, TokenTTL: 24 * time.Hour,
	}
	tenSvc := &tenancy.Service{DB: database, Metrics: metrics}
	authzSvc := &authz.Service{DB: database}
	invSvc := &invitations.Service{DB: database, Mailer: sharedMail.Mailer}
	// Outbound send rate limiter (FR-020): per-business AND per-recipient token
	// buckets built from the SAME outbound knobs (MANYFORGE_OUTBOUND_RATE_*),
	// mirroring how the ingest limiter is built from the ingest knobs. The
	// ticketing.Service spends a token per Reply; a 429 carries no existence oracle.
	outboundLimiter := ratelimit.NewTokenBucket(cfg.OutboundRateRPS, cfg.OutboundRateBurst)
	// Spec 005 Phase B: the ticketing service threads CRM timeline entries (status
	// change, reply, note) onto its own WithPrincipal tx — atomic with the mutation.
	crmActivity := &crm.ActivityService{DB: database}
	ticketSvc := &ticketing.Service{
		DB:              database,
		ReplyTokenKey:   cfg.InboundReplyTokenSecret,
		SystemDomain:    cfg.InboundSystemDomain,
		OutboundLimiter: outboundLimiter,
		Suppression:     notify.DBSuppression{DB: database},
		Activity:        crmActivity,
	}
	acctH := account.NewHandler(acctSvc)
	tenH := tenancy.NewHandler(tenSvc)
	authzH := authz.NewHandler(authzSvc)
	invH := invitations.NewHandler(invSvc)

	// PermissionResolver adapter over authz.Resolve. RequirePermission is the first
	// consumer (US1 ticketing): it resolves the caller's effective perms at the
	// target business INSIDE the caller's RLS principal context and renders an
	// IDENTICAL 404 (never 403) for a missing principal, an invisible/foreign
	// business, OR a lacking permission — matching the 002 no-oracle contract.
	permResolve := func(ctx context.Context, tx pgx.Tx, pid, bid uuid.UUID) (httpx.Permissions, error) {
		return authz.Resolve(ctx, tx, pid, bid)
	}
	// The ticketing handler also takes the resolver + db for the CONDITIONAL
	// tickets.assign gate on triage (the route is tickets.write; an assignee change
	// additionally requires tickets.assign per the OpenAPI), resolved no-oracle (404).
	ticketH := ticketing.NewHandler(ticketSvc, database, permResolve)
	// businessIDFromPath reads the {id} path param. A malformed id is treated as a
	// 404 by RequirePermission (no oracle), consistent with the read handlers.
	businessIDFromPath := func(r *http.Request) (uuid.UUID, error) {
		return uuid.Parse(chi.URLParam(r, "id"))
	}

	// Spec 005 CRM: tenant-wide contacts + companies. Both services run inside
	// db.WithPrincipal (RLS) and push the tenant_root_id ownership predicate into SQL.
	// The handler carries db+permResolve for symmetry with ticketing; CRM has no
	// conditional handler-side gate (read/write groups are gated by crm.read/crm.write).
	crmContacts := &crm.ContactService{DB: database}
	crmCompanies := &crm.CompanyService{DB: database}
	crmH := crm.NewHandler(crmContacts, crmCompanies, crmActivity, database, permResolve)

	// Spec 006 Feedback / Feature-Request Boards. The authenticated handler (boards, posts,
	// voting, convert→ticket, ingest keys) runs inside db.WithPrincipal (RLS + tenant_root
	// predicate), gated by feedback.read / feedback.write. The public handler is the
	// principal-less SDK/portal ingress — authenticated by a publishable board key, mounted in
	// the ingress group behind the per-IP ingest limiter (all DB access via SECURITY DEFINER).
	// FeedbackMasterKey seals the verified-identity tier's HMAC secret (Task 1, saz.5):
	// unset ⇒ nil sealer, verified tier disabled, anonymous ingress unaffected, server
	// still boots. An explicitly-set-but-wrong-length key is a hard config error already
	// caught in config.Load(); the error below is a defensive check for that same
	// wrong-length condition, which should never actually reach this point.
	var feedbackSealer *mfcrypto.Sealer
	if len(cfg.FeedbackMasterKey) > 0 {
		feedbackSealer, err = mfcrypto.NewSealer(cfg.FeedbackMasterKey)
		if err != nil {
			logger.Error("init feedback sealer", "err", err)
			os.Exit(1)
		}
	}
	feedbackSvc := &feedback.Service{DB: database, Sealer: feedbackSealer}
	feedbackH := feedback.NewHandler(feedbackSvc)
	feedbackPublicH := feedback.NewPublicHandler(database, logger, feedbackSealer)
	feedbackPublicH.AllowedOrigins = cfg.PublicIngestAllowedOrigins
	feedbackPublicH.InstanceOrigin = cfg.PublicBaseURL

	mailingSetupH := mailing.NewSetupHandler(mailing.SetupConfig{
		ManagedSES:           cfg.ManagedSES.Region != "",
		OutboundMailDisabled: cfg.OutboundMailDisabled,
		MailingKeyConfigured: len(cfg.MailingMasterKey) > 0,
		PublicBaseURL:        cfg.PublicBaseURL,
		SMTPConfigured:       cfg.OutboundProvider == "smtp" && cfg.SMTPHost != "",
		DKIMKeyConfigured:    len(cfg.DKIMMasterKey) > 0,
		BlobStoreConfigured:  cfg.BlobURL != "",
	})

	var mailingSealer *mfcrypto.Sealer
	var mailingSvc *mailing.Service
	var mailingH *mailing.Handler
	var mailingPublicH *mailing.PublicHandler
	var mailingWebhookH *mailing.WebhookHandler
	var mailingWorker *mailing.SendWorker
	var automationSvc *automations.Service
	var automationH *automations.Handler
	var automationStepper *automations.Stepper
	if len(cfg.MailingMasterKey) > 0 {
		mailingSealer, err = mfcrypto.NewSealer(cfg.MailingMasterKey)
		if err != nil {
			logger.Error("init mailing sealer", "err", err)
			os.Exit(1)
		}
		mailingTokens, tokenErr := mailtoken.New(cfg.MailingMasterKey)
		if tokenErr != nil {
			logger.Error("init mailing token codec", "err", tokenErr)
			os.Exit(1)
		}
		mailingSvc = &mailing.Service{
			DB: database, Sealer: mailingSealer, Vault: secrets.NewVault(mailingSealer),
			Tokens: mailingTokens, Logger: logger,
			PublicBaseURL: cfg.PublicBaseURL,
		}
		mailingH = mailing.NewHandler(mailingSvc)
		automationSvc = &automations.Service{DB: database}
		automationH = automations.NewHandler(automationSvc)
		mailingPublicH = mailing.NewPublicHandler(mailingSvc, logger, mailingSealer, nil)
		mailingPublicH.S2SEvents = automationSvc
		mailingWebhookH = mailing.NewWebhookHandler(database, mailingSealer, logger)
	} else {
		logger.Warn("MANYFORGE_MAILING_MASTER_KEY unset; mailing API disabled except setup diagnostics")
	}
	// manyforge-p20 telemetry: client registration (authenticated, gated by telemetry.read /
	// telemetry.write) plus the principal-less batch ingest endpoint shared by the analytics and
	// crash-reporting epics. Reuses the feedback sealer's master key semantics: unset ⇒ nil
	// sealer, so clients are minted without an mfs_ signing secret and ingest stays anonymous.
	telemetrySvc := telemetry.NewService(database, feedbackSealer)
	telemetryH := telemetry.NewHandler(telemetrySvc)
	// manyforge-as0 analytics: the embeddable snippet + principal-less collect endpoint, plus the
	// authenticated read API the dashboard renders. Reads go against the p20 rollup tables, never
	// raw events, so the dashboard does not slow down as volume grows.
	analyticsSvc := analytics.NewService(database)
	analyticsH := analytics.NewHandler(analyticsSvc)
	if cfg.SearchConsoleClientID != "" || cfg.SearchConsoleClientSecret != "" {
		var sealer *mfcrypto.Sealer
		if len(cfg.ConnectorMasterKey) > 0 {
			sealer, _ = mfcrypto.NewSealer(cfg.ConnectorMasterKey)
		}
		search, searchErr := analytics.NewSearchConsole(cfg.SearchConsoleClientID, cfg.SearchConsoleClientSecret,
			cfg.PublicBaseURL, sealer)
		if searchErr != nil {
			logger.Warn("search console disabled", "err", searchErr)
		} else {
			analyticsH.Search = search
		}
	}
	// Spec 018 Work Board: the management API (work.read / work.write) plus the `mf sync`
	// endpoint, which authenticates a project-scoped mfw_ token and runs as its issuer. Agents
	// sync after every mutation, so the per-token budget is generous; it bounds a leaked or
	// runaway token rather than normal use.
	workSvc := &work.Service{DB: database}
	workH := work.NewHandler(workSvc)
	workSyncH := work.NewSyncHandler(workSvc, ratelimit.NewTokenBucket(work.SyncTokenRateRPS, work.SyncTokenRateBurst))

	// US2 agent-runtime: agent definition CRUD. Each Create also mints the agent's
	// kind='agent' principal (its acting identity). Gated by agents.configure
	// (migration-0027 catalog), same RLS-bound 404-on-lacking-perm shape as other groups.
	agentSvc := &agents.AgentService{DB: database}
	agentH := agents.NewHandler(agentSvc)

	// US3 agent-runtime: the run loop. The engine acts AS the agent principal; manual
	// trigger + run status are gated by agents.run. Cost uses the AI model registry,
	// keyed on the resolved model id. The credential service resolves the agent's BYO
	// provider key into an SSRF-guarded transport at run start.
	// Agent BYO-credential sealing. Optional: with no AI master key the credential
	// HTTP surface is disabled (handler left nil, like connectors), and the run
	// engine cannot resolve BYO keys. Set MANYFORGE_AI_MASTER_KEY where credentials are used.
	var aiSealer *mfcrypto.Sealer
	if len(cfg.AIMasterKey) > 0 {
		s, serr := mfcrypto.NewSealer(cfg.AIMasterKey)
		if serr != nil {
			logger.Error("init AI credential sealer", "err", serr)
			os.Exit(1)
		}
		aiSealer = s
	} else {
		logger.Warn("MANYFORGE_AI_MASTER_KEY unset; AI provider credential sealing disabled (BYO key creation/resolution will fail)")
	}
	credSvc := &agents.CredentialService{DB: database, Sealer: aiSealer}
	// Credential HTTP surface is only mounted when the AI sealer is configured —
	// without it, Create would return a config error. Mirrors the connectors nil-guard.
	var credH *agents.CredentialHandler
	// codexSvc is declared here (outer scope) but only STARTED as a background worker much later,
	// after workerCtx exists (~line 696: the codex-refresh-worker block below `agentReaper.Run`).
	// It is constructed + wired into credSvc/credH here, in the AI-credential block, because that's
	// where aiSealer/database are already in scope and where every other credential dependency is
	// wired — splitting construction from Run() start is just how workerCtx's declaration position
	// forces this file to be ordered.
	var codexSvc *agents.CodexTokenService
	if aiSealer != nil {
		credH = agents.NewCredentialHandler(credSvc)
		// Codex Increment 2: assemble the codex OAuth service, wire it as the resolver's minter
		// (per-run token mint) and the handler's connect API. The background refresh sweep is
		// started later, once workerCtx exists (see the `if codexSvc != nil` block near the
		// agent reaper below).
		codexSvc = agents.NewCodexTokenService(database, aiSealer, codexoauth.NewClient(30*time.Second), cfg.CodexAccessRefreshMargin)
		// Live per-account model catalog (chatgpt.com/backend-api/codex): the editor's model picker
		// reads this so it shows exactly what the connected plan+client_version returns, instead of a
		// static seed. SSRF-screened host client; degrades to the static catalog on any failure.
		codexSvc.Models = &agents.CodexBackendModels{HTTP: netsafe.NewClient(15 * time.Second)}
		credSvc.Codex = codexSvc // typed-nil-safe: codexSvc is a concrete non-nil pointer here (aiSealer != nil block)
		credH.SetCodex(codexSvc)
	}
	aiReg, err := agents.LoadModelRegistry(ctx, database)
	if err != nil {
		logger.Error("load model registry", "err", err)
		os.Exit(1)
	}
	agentRunStore := &agents.AgentRunStore{DB: database}
	accountingStore := &agents.AccountingStore{DB: database}
	accountingH := agents.NewAccountingHandler(accountingStore)
	// connGateway is declared here (interface-typed, not *connectors.AgentGateway) so it
	// is a TRUE nil interface until the connector block below assigns it. This avoids the
	// typed-nil trap: a (*connectors.AgentGateway)(nil) boxed into ConnectorGateway would
	// be non-nil at the interface level and incorrectly register connector tools.
	var connGateway agents.ConnectorGateway // nil interface = connectors disabled
	agentEngine := &agents.Engine{
		Runs:        agentRunStore,
		Tools:       agents.NewToolRegistry(ticketSvc, connGateway),
		Auditor:     agents.NewDBAuditor(database),
		Resolver:    agents.NewAuthzChecker(database),
		NewProvider: agents.NewCredentialProviderFactory(credSvc),
		Cost:        agents.NewRegistryCostFn(aiReg, logger),
		Limits: agents.RunLimits{ // config keys (MANYFORGE_AGENT_*), defaulting to the code defaults
			MaxIterations:   cfg.AgentMaxIterations,
			MaxTokensPerRun: cfg.AgentMaxTokensPerRun,
			MaxOutputTokens: cfg.AgentMaxOutputTokens,
			WallClock:       cfg.AgentWallClock,
			Temperature:     cfg.AgentTemperature,
		},
	}
	agentRunSvc := agents.NewRunService(agentSvc, agentEngine, agentRunStore)
	agentRunH := agents.NewRunHandler(agentRunSvc)

	// US4 approvals queue: the gate writes pending approval_items via this store, a human
	// with agents.approve decides them, and an approved action is dispatched (via the
	// existing outbox/bus) to the ApprovalExecutor, which re-invokes the approved tool
	// through the SAME ticketing-backed tool registry as the Engine, as the agent principal.
	approvalStore := &agents.ApprovalStore{DB: database}
	agentEngine.Approvals = approvalStore // wire the gate's approval writer
	approvalSvc := agents.NewApprovalService(approvalStore)
	approvalH := agents.NewApprovalHandler(approvalSvc)
	approvalExec := &agents.ApprovalExecutor{
		Approvals: approvalStore,
		Tools:     agents.NewToolRegistry(ticketSvc, connGateway), // reuse the same ticketing service as the Engine
		Auditor:   agents.NewDBAuditor(database),
	}
	// approvalExec subscribes to TopicAgentApproved below, once eventBus is constructed.

	// US5 triage trigger + run drainer (l29 async path). The trigger subscribes to
	// ticket.created (below) and enqueues a queued run per enabled agent — fast +
	// idempotent, it does NOT run the loop. The drainer poller (started after the worker)
	// claims queued runs and runs the loop as the agent, decoupled from the outbox worker
	// so a long run never stalls event delivery.
	triageTrigger := &agents.TriageTrigger{Runs: agentRunStore, Logger: logger}
	replyRetriageTrigger := &agents.ReplyRetriageTrigger{Runs: agentRunStore, RetriageCap: cfg.AgentRetriageCapPerHour, Logger: logger}
	runDrainer := &agents.RunDrainer{Runs: agentRunStore, Engine: agentEngine, Logger: logger}

	// US4 inbox-management identity surface (custom email domains + verification +
	// custom inbound addresses). The DKIM master key seals per-domain Ed25519 private
	// keys at rest; when MANYFORGE_DKIM_MASTER_KEY is unset the sealer is nil and
	// CreateEmailDomain refuses (custom sending degrades to system-only) — the server
	// still boots. An explicitly-set-but-wrong-length key is a hard config error
	// caught at Load(), so NewSealer here only fails on an internal cipher error.
	var dkimSealer ticketing.KeySealer
	if len(cfg.DKIMMasterKey) > 0 {
		sealer, serr := mfcrypto.NewSealer(cfg.DKIMMasterKey)
		if serr != nil {
			logger.Error("init DKIM sealer", "err", serr)
			os.Exit(1)
		}
		dkimSealer = sealer
	} else {
		logger.Warn("MANYFORGE_DKIM_MASTER_KEY unset; custom email-domain signing disabled (system identity only)")
	}
	identitySvc := &ticketing.IdentityService{
		DB:             database,
		Resolver:       ticketing.NetTXTResolver{},
		Sealer:         dkimSealer,
		SystemMailHost: cfg.InboundSystemDomain,
	}
	identityH := ticketing.NewIdentityHandler(identitySvc)

	// Custom portal hostnames: DNS-verified per business, served by host routing.
	portalInstanceHost, perr := resolveInstanceHost(cfg.PublicBaseURL)
	switch {
	case perr != nil:
		// Never log the raw URL (it may carry userinfo); the reason is enough.
		logger.Error("MANYFORGE_PUBLIC_BASE_URL is unusable", "err", perr)
		os.Exit(1)
	case portalInstanceHost != "":
		logger.Info("portal host routing on", "instance_host", portalInstanceHost)
	default:
		logger.Info("portal host routing off: no MANYFORGE_PUBLIC_BASE_URL")
	}
	portalHosts := portaldomain.NewHostResolver(database, 60*time.Second)
	portalDomainSvc := &portaldomain.Service{
		DB:           database,
		Resolver:     ticketing.NetTXTResolver{},
		InstanceHost: portalInstanceHost,
		Reserved:     []string{cfg.InboundSystemDomain, cfg.MailingMessageDomain},
		Forget:       portalHosts.Forget,
	}
	portalDomainH := portaldomain.NewHandler(portalDomainSvc)
	if mailingSvc != nil {
		mailingSvc.PortalBaseURL = portalDomainSvc.BaseURLFor
	}

	// US6 MCP server sealer: seals per-server bearer tokens at rest using a dedicated
	// master key (MANYFORGE_MCP_MASTER_KEY), mirroring EXACTLY the DKIM sealer pattern.
	// When unset, mcpSealer is nil and creating an MCP server WITH an auth token returns
	// a clean ErrValidation (the service already handles nil-sealer + token); servers
	// without auth can still be created and the binary still boots.
	var mcpSealer *mfcrypto.Sealer
	if len(cfg.MCPMasterKey) > 0 {
		s, serr := mfcrypto.NewSealer(cfg.MCPMasterKey)
		if serr != nil {
			logger.Error("init MCP sealer", "err", serr)
			os.Exit(1)
		}
		mcpSealer = s
	} else {
		logger.Warn("MANYFORGE_MCP_MASTER_KEY unset; MCP server bearer-token sealing disabled (auth-token creation will fail)")
	}
	mcpServerSvc := &agents.MCPServerService{DB: database, Sealer: mcpSealer}
	mcpPolicySvc := &agents.MCPToolPolicyService{DB: database} // manyforge-k0d: per-tool effect policy

	// US6 MCP host wiring. The guarded HTTP client honours MCPAllowLoopback so that
	// dev environments may point at localhost MCP servers while production keeps the
	// default SSRF posture (loopback blocked). The ClientFactory wraps mcp.NewClient so
	// the host and executor receive an interface value, keeping them transport-agnostic.
	// agentSvc.MCPServers is assigned AFTER agentSvc is constructed because mcpServerSvc
	// is built after agentSvc; this is the single safe wiring point for the validator.
	mcpHTTP := netsafe.NewClientWithOptions(60*time.Second, netsafe.Options{AllowLoopback: cfg.MCPAllowLoopback})
	mcpConnect := mcp.ClientFactory(func(serverURL, authHeader string) mcp.ClientLike {
		return mcp.NewClient(serverURL, authHeader, mcpHTTP)
	})
	mcpHost := &agents.MCPHost{Servers: mcpServerSvc, Policies: mcpPolicySvc, Connect: mcpConnect, Logger: logger}
	// manyforge-k0d: the policy handler discovers tools via mcpHost and CRUDs via mcpPolicySvc;
	// it nests under /mcp_servers/{serverID} (sharing the agents.configure gate).
	mcpPolicyH := agents.NewMCPToolPolicyHandler(mcpPolicySvc, mcpHost)
	mcpH := agents.NewMCPServerHandler(mcpServerSvc, mcpPolicyH)
	agentEngine.MCP = mcpHost
	approvalExec.MCP = mcpHost
	// security carry-forward (Task 7): wire the validator so allowed_mcp_servers ids are
	// validated on agent create/update in production (cross-tenant/foreign ids rejected).
	agentSvc.MCPServers = mcpServerSvc

	// Spec 004 connector stack (US3 Jira inbound). Mirrors the MCP sealer pattern:
	// unset key ⇒ connector stack disabled (warn, no fatal); the server still boots.
	// An explicitly-set-but-wrong-length key is a hard config error caught at Load().
	var connReg *connectors.Registry
	var connWebhookH *connectors.WebhookHandler
	var connManageH *connectors.Handler
	var inboundSyncSub *connectors.InboundSyncSubscriber
	var connReconciler *connectors.Reconciler
	var outboundDispatcher *connectors.OutboundDispatcher
	if len(cfg.ConnectorMasterKey) > 0 {
		connSealer, serr := mfcrypto.NewSealer(cfg.ConnectorMasterKey)
		if serr != nil {
			logger.Error("init connector sealer", "err", serr)
			os.Exit(1)
		}
		connSvc := &connectors.Service{DB: database, Vault: secrets.NewVault(connSealer)}
		connReg = connectors.NewRegistry(connSvc)
		connReg.Register("jira", jira.NewFactory(60*time.Second))
		connReg.Register("zendesk", zendesk.NewFactory(60*time.Second))
		// Live credential verifier (registry-backed): makes create, credential rotation, and
		// the connector Test action perform a real auth probe instead of "verification
		// unavailable" (manyforge — connector Test verifier).
		connSvc.Verify = connectors.NewRegistryVerifier(connReg)
		connWebhookH = connectors.NewWebhookHandler(database, connSealer, connReg, logger)
		connManageH = connectors.NewHandler(connSvc)
		inboundSyncSub = &connectors.InboundSyncSubscriber{DB: database, Sealer: connSealer, Registry: connReg, Logger: logger}
		// StaleAfter is the per-connector minimum re-poll interval; Every is just the scan
		// tick. At StaleAfter=1m a new external issue auto-syncs within ~1–2m on the polling
		// path (vs ~5–6m before). Webhooks (connWebhookH) remain the real-time path in prod;
		// polling is the backstop, so this mainly helps webhook-less environments (e.g. a
		// localhost dev where Jira Cloud can't reach the webhook endpoint). Lower ⇒ more
		// external-API calls per connector. (manyforge-7kf)
		connReconciler = &connectors.Reconciler{DB: database, Sealer: connSealer, Registry: connReg, Logger: logger, Every: time.Minute, StaleAfter: time.Minute}
		connManageH.SetSyncTrigger(connReconciler) // wire the "Sync now" endpoint to the reconciler
		outboundDispatcher = &connectors.OutboundDispatcher{DB: database, Sealer: connSealer, Registry: connReg, Logger: logger, Every: 15 * time.Second, Batch: 20, StaleAfter: 5 * time.Minute}
		// Assign the gateway and rebuild the tool registry for both the Engine and
		// the ApprovalExecutor so they pick up the connector tools. This mirrors the
		// late-wiring pattern used for MCP (agentEngine.MCP = mcpHost below).
		connGateway = connectors.NewAgentGateway(connSvc, connReg)
		agentEngine.Tools = agents.NewToolRegistry(ticketSvc, connGateway)
		approvalExec.Tools = agents.NewToolRegistry(ticketSvc, connGateway)
	} else {
		logger.Warn("MANYFORGE_CONNECTOR_MASTER_KEY unset; external connectors disabled (no Jira webhook/sync)")
	}

	// Spec 007 code-review sandbox (slice 1). RepoConnectorService uses the same
	// connector sealer vault as the connector stack when available; falls back to a
	// nil vault when MANYFORGE_CONNECTOR_MASTER_KEY is unset (repo-connector creation
	// will fail at runtime, but the server still boots for environments that don't
	// need code review). The egress infra setup is non-fatal: a missing Docker daemon
	// (CI / no-Docker dev) logs a warning and coding reviews fail at run time only.
	var codingH *coding.Handler
	var codingSvc *coding.CodeReviewService
	// Shared live provider catalogs (OpenRouter, HuggingFace): models for the agent form's
	// typeahead AND pricing for code-review cost accounting. Fetched via the SSRF-safe
	// netsafe client; cached in-process, per provider.
	providerCatalogs := agents.NewProviderCatalogs(netsafe.NewClient(15 * time.Second))
	{
		var connVault *secrets.Vault
		if len(cfg.ConnectorMasterKey) > 0 {
			connSealer, serr := mfcrypto.NewSealer(cfg.ConnectorMasterKey)
			if serr != nil {
				// Already validated in the connector block above; won't happen here.
				logger.Error("init connector sealer (coding)", "err", serr)
				os.Exit(1)
			}
			connVault = secrets.NewVault(connSealer)
		}
		repoSvc := &connectors.RepoConnectorService{DB: database, Vault: connVault}
		codingSvc = &coding.CodeReviewService{
			DB:       database,
			Repos:    repoSvc,
			Sandbox:  buildSandboxRunner(ctx, cfg, logger),
			Creds:    &coding.AgentCredResolver{Agents: agentSvc, Credentials: credSvc},
			Image:    cfg.SandboxImage,
			WorkRoot: cfg.SandboxWorkRoot,
			// Sandbox wall-clock cap: heavy uncached agentic lanes (300k+ input tokens)
			// exceed 5m (manyforge-2s1). Configurable (MANYFORGE_SANDBOX_REVIEW_TIMEOUT,
			// default 8m unchanged) so a slow local model isn't killed at the same cap as
			// a fast cloud lane, now that local providers route through this same
			// sandbox path (manyforge-9er).
			Timeout: cfg.SandboxReviewTimeout,
			// Same allowlist that boots the egress proxy above — Trigger validates the
			// run's provider host against it up front (manyforge-0qj).
			EgressAllow: netsafe.ParseHostAllowlist(cfg.SandboxEgressAllow),
			Pricing:     providerCatalogs,
			// Kube mode's app pod is distroless (no git, no shell, read-only root FS):
			// runJob must not clone host-side there — the KubeRunner clones in-cluster
			// via its own init container instead. See CodeReviewService.ClonesInSandbox.
			ClonesInSandbox: cfg.SandboxMode == "kube",
		}
		codingH = &coding.Handler{
			RepoSvc:      repoSvc,
			ReviewSvc:    codingSvc,
			ReviewDimSvc: &coding.ReviewDimensionService{DB: database},
		}
	}

	// Spec 009 instance-level GitHub App integration: operator-gated App setup
	// (manifest create/convert), the principal-less webhook receiver, and the
	// authenticated per-business installation link. Guarded by the App master key
	// exactly like the connector sealer block above; when unset the handler is nil
	// and mountAPIRoutes simply does not register the routes. StateKey is derived
	// from the same master key (no separate secret to provision). DBPermChecker is
	// the M-1 authorization gate: it resolves the caller's connectors.manage perm
	// at the state's business under RLS, identically to httpx.RequirePermission.
	var githubAppH *githubapp.Handler
	if len(cfg.GitHubAppMasterKey) > 0 {
		gaSealer, serr := mfcrypto.NewSealer(cfg.GitHubAppMasterKey)
		if serr != nil {
			logger.Error("init github app sealer", "err", serr)
			os.Exit(1)
		}
		// One store shared by the Handler (App setup/webhook) AND the code-review
		// worker's installation-token source, so both read the same sealed App config.
		gaStore := &githubapp.ConfigStore{DB: database, Sealer: gaSealer}
		githubAppH = &githubapp.Handler{
			Store:             gaStore,
			Installs:          &githubapp.InstallationService{DB: database},
			API:               githubapp.NewClient(15 * time.Second),
			Nonces:            &githubapp.NonceService{DB: database},
			Perms:             githubapp.DBPermChecker{DB: database, Resolve: permResolve},
			OperatorPrincipal: cfg.InstanceOperatorPrincipal,
			PublicBaseURL:     cfg.PublicBaseURL,
			StateKey:          githubapp.DeriveStateKey(cfg.GitHubAppMasterKey),
			Now:               time.Now,
			Logger:            logger,
			// The pull_request webhook → code_review path (spec 011 Slice 2). Without
			// this the handler's handlePullRequestEvent is a no-op (PRReviews nil).
			PRReviews: &githubapp.PRReviewEnqueuer{DB: database},
		}
		// Late-wire the code-review worker's per-repo installation-token source, so a
		// github_app connector's runJob can mint a ghs_ token (spec 011 Slice 2). Fresh
		// mint every call (no cache); 60s client timeout matches the connector factory.
		// codingSvc is built unconditionally above, so this late-wire is always valid —
		// mirrors the agentH.SetMetadata late-wire below.
		codingSvc.Tokens = &githubapp.InstallationTokenSource{
			Store: gaStore,
			API:   githubapp.NewClient(60 * time.Second),
			Now:   time.Now,
		}
	} else {
		logger.Warn("MANYFORGE_GITHUB_APP_MASTER_KEY unset; GitHub App integration disabled")
	}

	// Late-wire the agent handler's read-only metadata endpoints (/agents/tools,
	// /agents/models). The registry is built from the same inputs as the engine's
	// (ticketSvc + the resolved connGateway); only descriptors are read, never
	// invoked. The model catalog reads model_pricing via WithTx (no RLS).
	agentH.SetMetadata(
		agents.NewToolRegistry(ticketSvc, connGateway),
		&agents.ModelCatalog{DB: database},
	)
	// Live per-provider model catalogs (OpenRouter, HuggingFace) for the agent form's
	// typeahead. Fetched through the SSRF-safe netsafe client; cached in-process.
	agentH.SetProviderModels(providerCatalogs)

	// SL-C event bus + transactional-outbox worker. Support-desk services
	// (US1/US2) register their subscribers on eventBus before the worker starts,
	// so no event is drained without a handler. The in-process SMTP receiver
	// (cfg.SMTPAddr) and the inbox/ticketing routes are wired with their adapters
	// and handlers in US1.
	eventBus := events.NewBus()
	outboxWorker := &events.Worker{DB: database, Bus: eventBus, Logger: logger, Metrics: metrics}

	// Attachment object store (SL-E). A configured MANYFORGE_BLOB_URL opens the
	// file://|s3:// bucket; empty (dev) leaves the store nil — NewService tolerates
	// a nil store by emitting no attachment rows (each part is recorded as a dropped
	// attachment instead), so nothing references a blob that is never written.
	var blobStore blob.StreamingStore
	if cfg.BlobURL != "" {
		b, err := blob.Open(ctx, cfg.BlobURL)
		if err != nil {
			logger.Error("open blob store", "err", err)
			os.Exit(1)
		}
		defer func() { _ = b.Close() }()
		blobStore = b
	} else {
		logger.Warn("MANYFORGE_BLOB_URL unset; inbound attachments disabled")
	}
	tenSvc.Blob = blobStore
	ticketSvc.Blob = blobStore
	// mailingSvc is nil when the mailing master key is unset; the brand logo
	// endpoints are unreachable in that mode so there is nothing to wire.
	if mailingSvc != nil {
		mailingSvc.Blob = blobStore
	}

	// US1 inbound ingestion. The reply-token key is always non-empty here:
	// ValidateServe requires a >= 32-byte key in production, and EnsureReplyTokenKey
	// substitutes an ephemeral random key in dev when unset (SECREVIEW-L1).
	inboxSvc := inbox.NewService(database, blobStore, inbox.Config{
		ReplyTokenKey:       cfg.InboundReplyTokenSecret,
		AttachmentMaxBytes:  cfg.AttachmentMaxBytes,
		InboundSystemDomain: cfg.InboundSystemDomain,
		TrustedAuthservIDs:  cfg.InboundTrustedAuthservIDs,
	}, logger)
	inboxWebhookH := inbox.NewWebhookHandler(inboxSvc, cfg.InboundWebhookSecret, cfg.InboundMaxBytes, inbox.Config{
		InboundSystemDomain: cfg.InboundSystemDomain,
	}, logger)
	inboxWebhookH.Metrics = metrics
	// Spec 017: Resend-received support mail. The per-profile Resend webhook
	// (mounted in the public ingress group) loads the received email's metadata with
	// the profile's own credential, then downloads the raw message from its
	// pre-signed URL without the API key and ingests it through inboxSvc. That URL
	// is provider-supplied, so it is fetched with an SSRF-guarded client.
	if mailingWebhookH != nil {
		if err := wireManagedSES(ctx, cfg, mailingSvc, mailingWebhookH, identitySvc, inboxSvc, logger); err != nil {
			logger.Error("Cannot initialize managed SES.")
			os.Exit(1)
		}
		mailingWebhookH.Inbound = inboxSvc
		mailingWebhookH.ResendHTTPClient = &http.Client{Timeout: 30 * time.Second}
		mailingWebhookH.RawDownloadClient = netsafe.NewClient(60 * time.Second)
		mailingWebhookH.MaxReceivedBytes = cfg.InboundMaxBytes
		go func() {
			if err := mailingWebhookH.UpgradeReceivingEvents(ctx); err != nil {
				logger.Warn("mailing Resend receiving upgrade sweep failed", "err", err)
			}
		}()
	}
	// US2 hard-bounce intake (T040): a provider-signed (separate InboundBounceSecret)
	// webhook that suppresses the bounced recipient (global email_suppression) and
	// marks the correlated outbound message failed via a DEFINER. Mounted next to the
	// inbound webhook in the same per-IP ingest-rate-limited public group; no JWT.
	bounceH := inbox.NewBounceHandler(inbox.NewDBBounceSuppressor(database), cfg.InboundBounceSecret, cfg.InboundMaxBytes, logger)
	bounceH.Metrics = metrics

	// FR-001 zero-config inbound: every business gets a system inbound address on
	// creation. tenancy emits business.created (in the create tx, via the outbox); the
	// inbox Provisioner — subscribed here, BEFORE the worker starts — provisions the
	// address inside the worker's tx. This avoids a tenancy→inbox import cycle. The
	// handler is idempotent (deterministic keyed localpart + savepoint-guarded INSERT),
	// safe under at-least-once delivery.
	inboxProvisioner := inbox.NewProvisioner(database, inbox.ProvisionConfig{
		SystemDomain: cfg.InboundSystemDomain,
		SystemKey:    cfg.InboundSystemAddrSecret,
	}, logger)
	eventBus.Subscribe(events.TopicBusinessCreated, inboxProvisioner.Handle)

	if mailingSvc != nil {
		renderer, renderErr := mailrender.New()
		if renderErr != nil {
			logger.Error("init mailing renderer", "err", renderErr)
			os.Exit(1)
		}
		factory := &mailprovider.Factory{
			ManagedSES: mailingSvc.ManagedSES,
			DB:         database, DKIMSealer: dkimSealer,
			Disabled:   cfg.OutboundMailDisabled,
			HTTPClient: &http.Client{Timeout: 30 * time.Second},
		}
		if cfg.OutboundProvider == "smtp" && cfg.SMTPHost != "" && !cfg.OutboundMailDisabled {
			factory.RelaySender = sharedMail.Sender
		}
		mailingSvc.Providers = mailprovider.NewCache(factory.Build, 5*time.Minute)
		mailingSvc.Renderer = renderer
		mailingSvc.OutboundLimiter = outboundLimiter
		mailingSvc.MessageDomain = cfg.MailingMessageDomain
		mailingWorker = &mailing.SendWorker{
			Service: mailingSvc, Batch: cfg.MailingSendBatch, Lease: cfg.MailingLease,
			Every:             cfg.MailingSendEvery,
			FanoutGlobal:      cfg.MailingFanoutGlobal,
			FanoutPerCampaign: cfg.MailingFanoutPerCampaign,
			RollupBatch:       cfg.MailingRollupBatch,
			Limiter:           ratelimit.NewTokenBucket(cfg.MailingRateRPS, cfg.MailingRateBurst),
			Logger:            logger,
		}
		automationPorts := mailing.AutomationPorts{MessageDomain: cfg.MailingMessageDomain}
		automationTrigger := automations.TriggerSubscriber{Subscribers: automationPorts}
		eventBus.Subscribe(events.TopicMailingSubscriberActivated, automationTrigger.Handle)
		eventBus.Subscribe(events.TopicMailingSubscriberTagAdded, automationTrigger.Handle)
		eventBus.Subscribe(events.TopicMailingSubscriberStatusChanged, automationTrigger.Handle)
		eventBus.Subscribe(events.TopicAutomationEventReceived, automationTrigger.Handle)
		automationStepper = &automations.Stepper{
			DB: database,
			Deps: automations.Deps{
				Subscribers: automationPorts, Sender: automationPorts,
				Engagement: automationPorts, Tagger: automationPorts,
				Templates: automationPorts, Lists: automationPorts,
				Steps: automations.SQLStepStore{},
			},
			Every: 5 * time.Second, Batch: 50, Lease: 2 * time.Minute,
			MaxNodesPerTick: 25, MaxNodeAttempts: 5, Logger: logger,
		}
	}
	// SMTP retains per-business custom DKIM identities. API transports use their
	// configured verified From identity while retaining the support Reply-To token.
	sendSub := notify.SendSubscriber{
		Sender: sharedMail.Sender, Logger: logger, Metrics: metrics, Blob: blobStore,
		Suppression: notify.DBSuppression{DB: database},
	}
	// Spec 017: replies for a business with a Resend support identity go through
	// that business's profile. Assign only a non-nil service (no typed-nil interface).
	if mailingSvc != nil {
		sendSub.ProfileSender = mailingSvc
		if mailingSvc.ManagedSES != nil {
			sendSub.ManagedSender = mailingSvc.ManagedSES
		}
	}
	if cfg.OutboundProvider == "smtp" {
		sendSub.Sealer = dkimSealer
	}
	eventBus.Subscribe(events.TopicTicketReplied, sendSub.Handle)

	// Every fresh customer message, including followups, queues independent admin
	// alerts. Separate delivery events isolate recipient failures from fanout.
	adminNotify := notify.SupportAdminSubscriber{
		Sender: sharedMail.Sender, From: cfg.OutboundFromEmail, BaseURL: cfg.PublicBaseURL,
		Suppression: notify.DBSuppression{DB: database},
	}
	if mailingSvc != nil {
		adminNotify.ProfileSender = mailingSvc
		if mailingSvc.ManagedSES != nil {
			adminNotify.ManagedSender = mailingSvc.ManagedSES
		}
	}
	eventBus.Subscribe(events.TopicMessageReceived, adminNotify.Queue)
	eventBus.Subscribe(events.TopicSupportAdminNotify, adminNotify.Send)

	// US5 redact: the attachment.purge worker deletes redacted attachment blobs out-of-
	// band (the redact tx enqueues one event per blob). The handler is idempotent and
	// touches no RLS tables, so the worker's principal-less tx is fine.
	purgeSub := ticketing.AttachmentPurgeSubscriber{Blob: blobStore}
	eventBus.Subscribe(events.TopicAttachmentPurge, purgeSub.Handle)

	// US4 approvals: an approved gated action is enqueued on TopicAgentApproved (in the
	// approve tx) and dispatched by the outbox worker to the ApprovalExecutor, which
	// re-invokes the approved tool as the agent principal (exactly-once via the approval
	// state claim + the draft_reply idempotency key).
	eventBus.Subscribe(agents.TopicAgentApproved, approvalExec.Handle)

	// US5: an enabled agent auto-runs on a brand-new ticket. ONLY ticket.created is
	// subscribed (never message.received) — the structural loop-guard: an agent's own
	// reply emits ticket.replied, not ticket.created, so it can never re-trigger triage.
	eventBus.Subscribe(events.TopicTicketCreated, triageTrigger.Handle)

	// US5 follow-up (manyforge-deo.1): an OPTED-IN agent re-runs when a customer replies to
	// an existing ticket. message.received also fires for a new ticket's first message, but
	// that shares the ticket.created run's dedup key, so a fresh ticket still runs once.
	// Guarded in the enqueue_reply_retriage_run DEFINER (inbound-only + per-ticket/agent cap).
	eventBus.Subscribe(events.TopicMessageReceived, replyRetriageTrigger.Handle)

	// Spec 004 inbound-sync subscriber: fetch external issue + DEFINER upsert.
	// Registered BEFORE the outbox worker starts so no connector.inbound.sync event
	// is drained without a handler. Guard mirrors the other conditional subscribers.
	if inboundSyncSub != nil {
		eventBus.Subscribe(connectors.TopicConnectorInboundSync, inboundSyncSub.Handle)
	}

	mux := httpx.NewRouter(ring)
	mux.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := database.Pool().Ping(r.Context()); err != nil {
			httpx.WriteJSON(w, http.StatusServiceUnavailable, httpx.ErrorBody{Code: "NOT_READY", Message: "database unavailable"})
			return
		}
		_, _ = w.Write([]byte("ready"))
	})
	mux.Handle("/metrics", expvar.Handler())

	// Per-IP rate limiting for the unauthenticated abuse surface — signup, login,
	// email verification (FR-029). The key is the trusted-proxy-aware client IP so
	// a spoofed X-Forwarded-For cannot evade it.
	trusted := parseTrustedCIDRs(cfg.TrustedProxyCIDR, logger)
	portalSvc := &ticketing.PortalService{
		DB: database, Resolve: permResolve, Blob: blobStore,
		ReplyTokenKey: cfg.InboundReplyTokenSecret, SystemDomain: cfg.InboundSystemDomain,
	}
	if mailingSvc != nil {
		portalSvc.Mailer = mailingSvc
		if mailingSvc.ManagedSES != nil {
			portalSvc.ManagedSender = mailingSvc.ManagedSES
		}
	}
	portalH := ticketing.NewPortalHandler(portalSvc, trusted)
	cloudflareSources := parseSourceCIDRs(cfg.CloudflareSourceCIDR, "Cloudflare source", logger)
	authLimiter := ratelimit.NewTokenBucket(cfg.RateLimitRPS, cfg.RateLimitBurst)
	ipKey := func(r *http.Request) string { return ratelimit.ClientIP(r, trusted) }
	tenantMergeLimiter := ratelimit.NewTokenBucket(cfg.RateLimitRPS, cfg.RateLimitBurst)
	tenantMergeKey := func(r *http.Request) string {
		if principalID, ok := httpx.PrincipalFromContext(r.Context()); ok {
			return principalID.String()
		}
		return ratelimit.ClientIP(r, trusted)
	}

	// Public ingest handlers are built HERE, after the trusted-proxy CIDRs are parsed, because
	// both key their rate limiters on the client IP. Constructing them earlier left TrustedProxies
	// nil, which behind the production ingress makes ClientIP fall back to the proxy's own address
	// — collapsing every visitor of every tenant site into a single shared bucket and silently
	// dropping legitimate pageviews as 204s.
	telemetryPublicH := &telemetry.PublicHandler{
		DB:             database,
		Logger:         logger,
		Sealer:         feedbackSealer,
		AllowedOrigins: cfg.PublicIngestAllowedOrigins,
		InstanceOrigin: cfg.PublicBaseURL,
		// PerIP is deliberately nil: PublicRoutes applies the shared per-IP ingest
		// limiter after CORS. A second per-IP bucket here would halve that budget.
		// PerKey is the dimension the outer limiter does NOT cover — it stops one leaked
		// publishable key from being abused across a whole botnet.
		PerKey:         ratelimit.NewTokenBucket(cfg.IngestRateRPS, cfg.IngestRateBurst),
		TrustedProxies: trusted,
		Metrics:        metrics,
	}
	analyticsPublicH := newAnalyticsPublicHandler(
		database, logger, metrics, trusted, cloudflareSources, cfg,
	)

	// Inbound webhook/SMTP rate limiting (FR-020), separate from the analytics limiter above.
	// Two rate limiters shared across both transport layers are built from the same ingest knobs,
	// so a given source/recipient cannot evade one transport by hopping to the other:
	ingestIPLimiter := ratelimit.NewTokenBucket(cfg.IngestRateRPS, cfg.IngestRateBurst)
	ingestRecipientLimiter := ratelimit.NewTokenBucket(cfg.IngestRateRPS, cfg.IngestRateBurst)
	//   - ingestIPLimiter: per-IP. Wraps the webhook group via httpx.RateLimit and
	//     gates inbound SMTP DATA from the connection remote IP. BOTH transports key
	//     on inbox.IPRateLimitKey(<bare client IP>) — the webhook IP comes from the
	//     trusted-proxy-aware ratelimit.ClientIP (spoofed X-Forwarded-For can't evade
	//     it), the SMTP IP from the connection peer. Same IP ⇒ same key ⇒ same bucket,
	//     so an IP at budget on one transport is also throttled on the other (no
	//     transport-hopping evasion). The shared key shape lives in one function so it
	//     cannot silently drift between the two call sites.
	//   - ingestRecipientLimiter: per-DECODED-recipient on the webhook path. Enforced
	//     inside the handler BEFORE recipient resolution so a known and an unknown
	//     recipient throttle identically (no existence oracle).
	inboxWebhookH.SetRecipientLimiter(ingestRecipientLimiter)
	// ingestIPKey unifies the webhook per-IP key with the SMTP per-IP key: both run
	// the bare client IP through inbox.IPRateLimitKey so the two share one bucket.
	ingestIPKey := func(r *http.Request) string { return inbox.IPRateLimitKey(ratelimit.ClientIP(r, trusted)) }
	ingestHTTP := httpx.RateLimit(ingestIPLimiter, ingestIPKey)
	// SECREVIEW-M1: mailing provider webhooks (SES/Resend) arrive from provider
	// egress IPs shared by EVERY tenant, so they must not sit behind the low
	// end-user ingest bucket above (one flooded support address would 429 every
	// other business's delivery/bounce/received events). They get a generous
	// pre-auth per-IP ceiling that only bounds unsigned junk, and a per-sending-
	// profile budget applied in-handler after the provider signature verifies.
	// Both are the sweeping TokenBucket, so key cardinality stays bounded.
	mailingWebhookIPLimiter := ratelimit.NewTokenBucket(cfg.MailingWebhookIPRateRPS, cfg.MailingWebhookIPRateBurst)
	mailingWebhookHTTP := httpx.RateLimit(mailingWebhookIPLimiter, func(r *http.Request) string {
		return ratelimit.ClientIP(r, trusted)
	})
	if mailingWebhookH != nil {
		mailingWebhookH.ProfileLimiter = ratelimit.NewTokenBucket(cfg.MailingWebhookProfileRateRPS, cfg.MailingWebhookProfileRateBurst)
	}
	if mailingPublicH != nil {
		mailingPublicH.ClientIP = func(r *http.Request) string { return ratelimit.ClientIP(r, trusted) }
		mailingPublicH.PerKey = ratelimit.NewTokenBucket(cfg.IngestRateRPS, cfg.IngestRateBurst)
		mailingPublicH.IngestLimit = ingestHTTP
	}

	mountAPIRoutes(mux, apiHandlers{
		account:          acctH,
		tenancy:          tenH,
		authz:            authzH,
		invitations:      invH,
		ticketing:        ticketH,
		portal:           portalH,
		identity:         identityH,
		portalDomains:    portalDomainH,
		inboxWebhook:     inboxWebhookH,
		bounce:           bounceH,
		authLimit:        httpx.RateLimit(authLimiter, ipKey),
		tenantMergeLimit: httpx.RateLimit(tenantMergeLimiter, tenantMergeKey),
		ingestLimit:      ingestHTTP,
		mailingHookLimit: mailingWebhookHTTP,
		ticketsRead:      httpx.RequirePermission(database, permResolve, authz.PermTicketsRead, businessIDFromPath),
		ticketsReply:     httpx.RequirePermission(database, permResolve, authz.PermTicketsReply, businessIDFromPath),
		ticketsWrite:     httpx.RequirePermission(database, permResolve, authz.PermTicketsWrite, businessIDFromPath),
		ticketsAssign:    httpx.RequirePermission(database, permResolve, authz.PermTicketsAssign, businessIDFromPath),
		ticketsDelete:    httpx.RequirePermission(database, permResolve, authz.PermTicketsDelete, businessIDFromPath),
		inboxManage:      httpx.RequirePermission(database, permResolve, authz.PermInboxManage, businessIDFromPath),
		agents:           agentH,
		credentials:      credH,
		agentsConfigure:  httpx.RequirePermission(database, permResolve, authz.PermAgentsConfigure, businessIDFromPath),
		agentRuns:        agentRunH,
		agentsRun:        httpx.RequirePermission(database, permResolve, authz.PermAgentsRun, businessIDFromPath),
		accounting:       accountingH,
		approvals:        approvalH,
		agentsApprove:    httpx.RequirePermission(database, permResolve, authz.PermAgentsApprove, businessIDFromPath),
		mcp:              mcpH,
		mcpConfigure:     httpx.RequirePermission(database, permResolve, authz.PermAgentsConfigure, businessIDFromPath),
		connWebhookH:     connWebhookH,
		connectors:       connManageH,
		connectorsManage: httpx.RequirePermission(database, permResolve, authz.PermConnectorsManage, businessIDFromPath),
		crm:              crmH,
		crmRead:          httpx.RequirePermission(database, permResolve, authz.PermCRMRead, businessIDFromPath),
		crmWrite:         httpx.RequirePermission(database, permResolve, authz.PermCRMWrite, businessIDFromPath),
		feedback:         feedbackH,
		feedbackPublic:   feedbackPublicH,
		feedbackRead:     httpx.RequirePermission(database, permResolve, authz.PermFeedbackRead, businessIDFromPath),
		feedbackWrite:    httpx.RequirePermission(database, permResolve, authz.PermFeedbackWrite, businessIDFromPath),
		mailing:          mailingH,
		mailingSetup:     mailingSetupH,
		mailingPublic:    mailingPublicH,
		mailingWebhook:   mailingWebhookH,
		mailingRead:      httpx.RequirePermission(database, permResolve, authz.PermMailingRead, businessIDFromPath),
		mailingWrite:     httpx.RequirePermission(database, permResolve, authz.PermMailingWrite, businessIDFromPath),
		mailingSend:      httpx.RequirePermission(database, permResolve, authz.PermMailingSend, businessIDFromPath),
		automations:      automationH,
		telemetry:        telemetryH,
		telemetryPublic:  telemetryPublicH,
		telemetryRead:    httpx.RequirePermission(database, permResolve, authz.PermTelemetryRead, businessIDFromPath),
		telemetryWrite:   httpx.RequirePermission(database, permResolve, authz.PermTelemetryWrite, businessIDFromPath),
		analytics:        analyticsH,
		analyticsPublic:  analyticsPublicH,
		codingReviews:    codingH,
		githubApp:        githubAppH,
		work:             workH,
		workSync:         workSyncH,
		workRead:         httpx.RequirePermission(database, permResolve, authz.PermWorkRead, businessIDFromPath),
		workWrite:        httpx.RequirePermission(database, permResolve, authz.PermWorkWrite, businessIDFromPath),
		// Pre-auth per-IP ceiling for `mf sync`. Deliberately NOT the shared ingest bucket
		// (2 rps): several agents behind one NAT each sync after every mutation. The
		// per-token budget inside the handler is the tighter, post-auth bound.
		workSyncLimit: httpx.RateLimit(
			ratelimit.NewTokenBucket(workSyncIPRateRPS, workSyncIPRateBurst),
			func(r *http.Request) string { return ratelimit.ClientIP(r, trusted) },
		),
	})

	acctH.BrowserPasskeyRoutes(mux, httpx.RateLimit(authLimiter, ipKey))

	// Same-origin Angular SPA (Task 1.2). Only registered in ui_embed builds —
	// webui.Handler() returns (nil, false) otherwise, so dev/test/`make test`
	// never need a built frontend. chi is a trie matched by specificity, not
	// registration order: "/api/v1/*", "/healthz", "/readyz", and "/metrics"
	// above all win over this catch-all regardless of where it's mounted.
	// Work Board CLI downloads (spec 018): /cli/install.sh and /cli/mf/{os}/{arch},
	// served from the binaries the image builds into /cli. Mounted beside the SPA,
	// outside /api/v1, because they are plain files rather than API operations.
	(&clidist.Handler{Dir: "/cli", BaseURL: cfg.PublicBaseURL}).Routes(mux)

	if h, ok := webui.Handler(); ok {
		mux.Handle("/*", h)
	}

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           portaldomain.HostRouting(portalInstanceHost, portalHosts.Lookup, mux),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Drain the transactional outbox in the background until shutdown.
	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	go outboxWorker.Run(workerCtx)
	if mailingWorker != nil {
		go mailingWorker.Run(workerCtx)
	}
	if automationStepper != nil {
		go automationStepper.Run(workerCtx)
	}

	// Spec 007 code-review worker: polls the code_review queue and runs pending jobs
	// as the owning principal (RLS re-entered inside runJob). The claim/requeue/fail
	// queries run cross-tenant WITHOUT RLS via AppDBAdapter.WithTx — the same
	// principal-less path the outbox worker uses for system operations.
	// NOTE: ClaimCodeReviews' lease-expiry reclaim IS the boot reconcile — rows
	// whose lease expired while the server was down are automatically reclaimed on
	// the next tick, so no separate startup sweep is needed.
	crWorker := &coding.CodeReviewWorker{
		DB:     &coding.AppDBAdapter{DB: database},
		Svc:    codingSvc,
		Logger: logger,
	}
	go crWorker.Run(workerCtx)

	// Spec 004 reconcile poller: periodically lists connectors past their stale window
	// and enqueues connector.inbound.sync events for externally-updated issues.
	// Started AFTER the outbox worker so the subscriber is registered before the first
	// tick could enqueue events. The guard mirrors the approval-expire sweep pattern.
	if connReconciler != nil {
		go connReconciler.Run(workerCtx)
	}

	// Spec 004 US4 outbound dispatcher: drains connector_outbound_op, posting native
	// replies as external comments + creating external issues, writing external ids back.
	if outboundDispatcher != nil {
		go outboundDispatcher.Run(workerCtx)
	}

	// manyforge-p20 time-series workers. The FIRST maintenance sweep runs SYNCHRONOUSLY, before
	// the server starts accepting traffic: on a fresh database, immediately after a migration, or
	// right at a partition boundary, an ingest request that arrives before today's partition
	// exists would fail with a 500. Starting the worker asynchronously and serving immediately
	// leaves exactly that window open.
	//
	// A failure here is logged loudly but does NOT abort boot — partitions are pre-created several
	// periods ahead, so an existing deployment has days of slack, and taking the whole API down
	// over a transient DB hiccup would be a worse outcome than a degraded ingest path.
	partitionMaint := &timeseries.MaintenanceWorker{DB: database, Logger: logger, Metrics: metrics}
	if created, dropped, perr := partitionMaint.SweepOnce(workerCtx); perr != nil {
		logger.Error("initial partition sweep failed; ingest may 500 until the next sweep succeeds",
			"err", perr)
	} else {
		logger.Info("initial partition sweep", "created", created, "dropped", dropped)
	}

	// Both workers are safe on every replica — the underlying SECURITY DEFINER functions take
	// transaction-scoped advisory locks, so a concurrent sweep is a no-op rather than a race.
	go partitionMaint.Run(workerCtx)
	go (&timeseries.RollupWorker{DB: database, Logger: logger, Metrics: metrics}).Run(workerCtx)
	if analyticsH.Search != nil {
		go analyticsH.Search.Run(workerCtx, database, logger)
	}

	// US4 approvals expire sweep: every 60s, expire stale pending approval_items across
	// ALL tenants via the SECURITY DEFINER expire_stale_approvals() function (migration
	// 0032). Runs on the principal-less WithTx tx — the same tx the outbox worker uses —
	// because the sweep is system-wide and has no per-tenant principal; the definer
	// function (owner-defined, RLS-exempt) is what makes the cross-tenant UPDATE possible.
	go func() {
		t := time.NewTicker(60 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-t.C:
				var n int64
				err := database.WithTx(workerCtx, func(tx pgx.Tx) error {
					return tx.QueryRow(workerCtx, "SELECT expire_stale_approvals()").Scan(&n)
				})
				if err != nil {
					logger.WarnContext(workerCtx, "approval expire sweep", "err", err)
				} else if n > 0 {
					logger.InfoContext(workerCtx, "approval items expired", "count", n)
				}
			}
		}
	}()

	// US5 run drainer: every 2s, drain all queued agent_runs (claim queued→running via the
	// SKIP-LOCKED definer fn, then run the loop as the agent). Serial per tick for v1; the
	// SKIP-LOCKED claim already supports horizontal scaling if we add workers later. The
	// loop is decoupled from the outbox worker so a long run never stalls event delivery.
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-workerCtx.Done():
				return
			case <-t.C:
				for {
					ran, err := runDrainer.DrainOnce(workerCtx)
					if err != nil {
						logger.WarnContext(workerCtx, "agent run drain", "err", err)
						break
					}
					if !ran {
						break
					}
				}
			}
		}
	}()

	// Agent-run reaper (67i): a run is set 'running' then executes a loop capped at 120s; if the
	// worker goroutine dies (restart/crash) the row is stuck 'running' forever and any "agent
	// working" indicator would lie. Reap, every 2m, runs whose updated_at is older than 10m (well
	// above the 120s cap, so a live run is never reaped). Staleness-based — not a startup
	// reap-all — so it stays correct under the horizontal scaling the drainer already anticipates.
	agentReaper := &agents.Reaper{DB: database, Logger: logger, Every: 2 * time.Minute, StaleAfter: 10 * time.Minute}
	go agentReaper.Run(workerCtx)

	// Codex Increment 2 background refresh sweep: codexSvc was constructed (and wired into
	// credSvc/credH) way up in the AI-credential block (~line 200), but workerCtx doesn't exist
	// yet at that point — it's created just above (~line 696). Started here instead, guarded by
	// the aiSealer-derived nil check, and cancelled by the existing workerCancel() on shutdown.
	if codexSvc != nil {
		go (&agents.CodexRefreshWorker{
			Svc:    codexSvc,
			Logger: logger,
			Every:  cfg.CodexRefreshInterval,
		}).Run(workerCtx)
	}

	// In-process inbound SMTP receiver (US1). Started ONLY when MANYFORGE_SMTP_ADDR
	// is set; in dev it is empty and the receiver is disabled. STARTTLS is
	// opportunistic — no cert is configured here, so the listener runs plaintext
	// (inbound MX is best-effort TLS). It reuses the same inbox.Service the webhook
	// path does, so SMTP and webhook deliveries produce identical ticket shapes.
	var smtpAdapter *inbox.SMTPAdapter
	if cfg.SMTPAddr != "" {
		smtpAdapter = inbox.NewSMTPAdapter(cfg.SMTPAddr, inboxSvc, inboxSvc, cfg.InboundMaxBytes, ingestIPLimiter, nil, logger)
		go func() {
			logger.Info("starting inbound SMTP receiver", "addr", cfg.SMTPAddr)
			if err := smtpAdapter.ListenAndServe(); err != nil && !errors.Is(err, smtp.ErrServerClosed) {
				// Do not crash the process on an SMTP bind/serve failure: the HTTP and
				// webhook ingestion paths stay up. Log and continue.
				logger.Error("inbound SMTP receiver stopped", "err", err)
			}
		}()
	}

	go func() {
		logger.Info("starting server", "addr", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-sigCtx.Done()

	workerCancel() // stop draining the outbox before closing the DB pool
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if smtpAdapter != nil {
		if err := smtpAdapter.Shutdown(shutdownCtx); err != nil && !errors.Is(err, smtp.ErrServerClosed) {
			logger.Error("inbound SMTP graceful shutdown failed", "err", err)
		}
	}
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "err", err)
	}
	logger.Info("server stopped")
}

// apiHandlers carries the feature handlers and the group-level middleware that
// mountAPIRoutes wires onto the /api/v1 router. Extracting the mount logic into a
// single function (called by main and by the OpenAPI-drift contract test) keeps
// production route registration and the test's view of it from drifting apart.
type apiHandlers struct {
	account       *account.Handler
	tenancy       *tenancy.Handler
	authz         *authz.Handler
	invitations   *invitations.Handler
	ticketing     *ticketing.Handler
	portal        *ticketing.PortalHandler
	identity      *ticketing.IdentityHandler
	portalDomains *portaldomain.Handler
	inboxWebhook  *inbox.Handler
	bounce        *inbox.BounceHandler
	// connWebhookH is the Spec 004 public connector webhook handler. Nil when
	// MANYFORGE_CONNECTOR_MASTER_KEY is unset (connectors disabled); mountAPIRoutes
	// guards on nil so the route is not registered in that case.
	connWebhookH *connectors.WebhookHandler

	// Group-level middleware. Each gates a route group exactly as main wires it:
	// authLimit (per-IP auth abuse cap), ingestLimit (per-IP inbound ingest cap),
	// ticketsRead (tickets.read permission gate for the US1 ticketing read slice),
	// ticketsReply (tickets.reply gate for the US2 reply + note write slice),
	// ticketsWrite (tickets.write gate for the US3 triage PATCH slice),
	// ticketsAssign (tickets.assign gate for the assignee-picker list endpoint).
	authLimit        func(http.Handler) http.Handler
	tenantMergeLimit func(http.Handler) http.Handler
	ingestLimit      func(http.Handler) http.Handler
	// mailingHookLimit is the generous pre-auth per-IP ceiling for the mailing
	// provider webhooks, which deliberately do NOT sit behind ingestLimit (SECREVIEW-M1).
	mailingHookLimit func(http.Handler) http.Handler
	ticketsRead      func(http.Handler) http.Handler
	ticketsReply     func(http.Handler) http.Handler
	ticketsWrite     func(http.Handler) http.Handler
	ticketsAssign    func(http.Handler) http.Handler
	// ticketsDelete gates the US5 delete/redact slice (DELETE a ticket → soft-delete/
	// redact-in-place) on the tickets.delete permission, same RLS-bound 404 shape.
	ticketsDelete func(http.Handler) http.Handler
	// inboxManage gates the US4 inbox-management slice (email-domain + inbound-address
	// CRUD) on the inbox.manage permission, same RLS-bound 404-on-lacking-perm shape.
	inboxManage func(http.Handler) http.Handler

	// agents is the US2 agent-definition CRUD handler (Spec 003).
	agents *agents.Handler
	// credentials is the AI-provider credential CRUD handler (Phase 1 of the
	// agent-management UI). Nil when MANYFORGE_AI_MASTER_KEY is unset; the mount
	// block guards on nil so the route group is not registered in that case.
	credentials *agents.CredentialHandler
	// agentsConfigure gates the US2 agent-definition CRUD slice on the
	// agents.configure permission, same RLS-bound 404-on-lacking-perm shape as the
	// other groups.
	agentsConfigure func(http.Handler) http.Handler

	// connectors is the Spec 004 connector-management CRUD handler. Nil when
	// MANYFORGE_CONNECTOR_MASTER_KEY is unset (connectors disabled); mountAPIRoutes
	// guards on nil so the route group is not registered in that case.
	connectors *connectors.Handler
	// connectorsManage gates the connector-management CRUD slice on the
	// connectors.manage permission (migration-0048 catalog). Same RLS-bound
	// 404-on-lacking-perm semantics as the other groups.
	connectorsManage func(http.Handler) http.Handler

	// agentRuns is the US3 run trigger/status handler (Spec 003): POST a manual run
	// (202) and GET its status (200) under a business's agent.
	agentRuns *agents.RunHandler
	// agentsRun gates the US3 run slice on the agents.run permission, same RLS-bound
	// 404-on-lacking-perm shape as the other groups.
	agentsRun func(http.Handler) http.Handler

	// accounting is the US7 accounting summary handler (Spec 003): GET per-agent
	// token/cost rollup for a business over a window, gated by agents.run.
	accounting *agents.AccountingHandler

	// approvals is the US4 approvals-queue handler (Spec 003): list/approve/deny.
	approvals *agents.ApprovalHandler
	// agentsApprove gates the US4 approvals slice on the agents.approve permission, same
	// RLS-bound 404-on-lacking-perm shape as the other groups.
	agentsApprove func(http.Handler) http.Handler

	// mcp is the US6 MCP server CRUD handler (Spec 003): create/list/get/patch/delete
	// MCP server connection records for a business, gated by agents.configure.
	mcp *agents.MCPServerHandler
	// mcpConfigure gates the US6 MCP server slice on the agents.configure permission
	// (same gate as the agent-definition CRUD — no new permission needed).
	mcpConfigure func(http.Handler) http.Handler

	// crm is the Spec 005 CRM handler: tenant-wide contacts + companies CRUD + contact
	// merge under a business.
	crm *crm.Handler
	// crmRead / crmWrite gate the CRM read slice (crm.read) and write slice (crm.write)
	// respectively (migration catalog), same RLS-bound 404-on-lacking-perm semantics as
	// the other groups.
	crmRead  func(http.Handler) http.Handler
	crmWrite func(http.Handler) http.Handler

	// feedback is the Spec 006 authenticated feedback handler: boards, posts, voting,
	// convert→ticket, and ingest-key management under a business.
	feedback *feedback.Handler
	// feedbackPublic is the Spec 006 principal-less SDK/portal ingress handler, mounted in the
	// public ingress group behind the per-IP ingest limiter (authenticated by a publishable
	// board key, all DB access via SECURITY DEFINER). Never nil (no external key material).
	feedbackPublic *feedback.PublicHandler
	// feedbackRead / feedbackWrite gate the read slice (feedback.read) and write slice
	// (feedback.write), same RLS-bound 404-on-lacking-perm semantics as the other groups.
	feedbackRead  func(http.Handler) http.Handler
	feedbackWrite func(http.Handler) http.Handler

	mailing        *mailing.Handler
	mailingSetup   *mailing.SetupHandler
	mailingPublic  *mailing.PublicHandler
	mailingWebhook *mailing.WebhookHandler
	mailingRead    func(http.Handler) http.Handler
	mailingWrite   func(http.Handler) http.Handler
	mailingSend    func(http.Handler) http.Handler
	automations    *automations.Handler

	// telemetry is the manyforge-p20 authenticated client-registration handler (register, list,
	// revoke telemetry clients under a business).
	telemetry *telemetry.Handler
	// telemetryPublic is the p20 principal-less batch ingest handler, mounted in the public
	// ingress group behind the per-IP ingest limiter and authenticated by a publishable mfk_
	// client key. Never nil (no external key material required — a nil sealer only disables the
	// signed tier). All DB access goes through SECURITY DEFINER functions.
	telemetryPublic *telemetry.PublicHandler
	// telemetryRead / telemetryWrite gate the read and write slices, same RLS-bound
	// 404-on-lacking-perm semantics as the other groups.
	telemetryRead  func(http.Handler) http.Handler
	telemetryWrite func(http.Handler) http.Handler

	// analytics is the as0 authenticated read handler (dashboard summary), gated on
	// telemetry.read alongside the client-registration surface it reports on.
	analytics *analytics.Handler
	// analyticsPublic serves the embeddable snippet (GET /a.js) and the principal-less collect
	// endpoint (POST /a/e). Both are mounted OUTSIDE the /api/v1 group: an embed tag should be a
	// short, stable URL, and the collect beacon is not a versioned API surface.
	analyticsPublic *analytics.PublicHandler

	// codingReviews is the Spec 007 code-review handler: repo-connector creation gated
	// by connectorsManage (connectors.manage), code-review trigger/get gated by
	// agentsRun (agents.run). Same RLS-bound 404-on-lacking-perm semantics.
	codingReviews *coding.Handler

	// githubApp is the Spec 009 instance GitHub App handler. Nil when
	// MANYFORGE_GITHUB_APP_MASTER_KEY is unset (integration disabled); mountAPIRoutes
	// guards on nil so the routes are not registered in that case. Its three surfaces
	// are mounted distinctly: the webhook in the public ingress group (principal-less,
	// HMAC-authed), the operator setup + link routes in the authenticated group
	// (operator gate / in-handler perm gate applied inside the route methods), and the
	// per-business install-url behind the connectors.manage {id}-path gate.
	githubApp *githubapp.Handler

	// work is the Spec 018 Work Board management handler; workRead / workWrite gate its read
	// slice (work.read) and its mutation + token-management slice (work.write), same
	// RLS-bound 404-on-lacking-perm semantics as the other groups.
	work      *work.Handler
	workRead  func(http.Handler) http.Handler
	workWrite func(http.Handler) http.Handler
	// workSync is the token-authenticated `mf sync` endpoint, mounted in its own public group
	// (NOT under RequireAuth) behind workSyncLimit, a pre-auth per-IP ceiling.
	workSync      *work.SyncHandler
	workSyncLimit func(http.Handler) http.Handler
}

// Pre-auth per-IP budget for POST /api/v1/work/sync.
const (
	workSyncIPRateRPS   = 20
	workSyncIPRateBurst = 60
)

// mountAPIRoutes registers every /api/v1 route onto mux. It is the single source of
// truth for the route table, shared by main (runtime) and the OpenAPI-drift test
// (which passes zero-value handlers + no-op middleware to enumerate the routes).
func mountAPIRoutes(mux chi.Router, h apiHandlers) {
	// as0 analytics embed surface, mounted at the ROOT rather than under /api/v1.
	//
	// A tenant pastes the snippet URL into their site's HTML and forgets it, so the URL must be
	// short and stable across API versioning — /api/v1 in an embed tag would either freeze v1
	// forever or break every embedding site on a version bump. The collect beacon shares that
	// origin for the same reason. Both carry the per-IP ingest limiter internally; neither takes a
	// principal. Guard on nil so a zero-value apiHandlers (the OpenAPI-drift test) does not panic.
	if h.analyticsPublic != nil {
		h.analyticsPublic.SnippetRoutes(mux)
		h.analyticsPublic.CollectRoutes(mux)
	}
	analytics.SearchConsoleCallbackRoutes(mux)
	if h.mailingPublic != nil {
		h.mailingPublic.RootRoutes(mux)
	}

	mux.Route("/api/v1", func(r chi.Router) {
		r.Group(func(pub chi.Router) {
			pub.Use(h.authLimit)
			h.account.PublicRoutes(pub)
		})
		// Inbound provider webhook (US1): public, authenticated by the per-provider
		// HMAC signature, NOT by JWT and NOT the per-IP auth limiter. Its own public
		// group carries the per-IP INGEST limiter (trusted-proxy-aware client IP, so a
		// spoofed X-Forwarded-For can't evade it); the per-recipient cap is enforced
		// inside the handler before resolution (no existence oracle). T032/FR-020.
		r.Group(func(ingress chi.Router) {
			ingress.Use(h.ingestLimit)
			h.inboxWebhook.PublicRoutes(ingress)
			// Hard-bounce intake (T040): same public, HMAC-authed, per-IP ingest-rate-
			// limited group. Its own purpose-separated secret + uniform no-oracle 202.
			h.bounce.PublicRoutes(ingress)
			// Spec 004 connector webhook: public, per-connector HMAC-authed, per-IP
			// ingest-rate-limited. Guard on nil: when MANYFORGE_CONNECTOR_MASTER_KEY is
			// unset the handler is nil and the route is simply not registered.
			if h.connWebhookH != nil {
				h.connWebhookH.PublicRoutes(ingress)
			}
			// Spec 009 GitHub App webhook: public, HMAC-authed by the App's webhook
			// secret (verified in-handler), per-IP ingest-rate-limited. Guard on nil:
			// when MANYFORGE_GITHUB_APP_MASTER_KEY is unset the handler is nil and the
			// route is simply not registered.
			if h.githubApp != nil {
				h.githubApp.WebhookRoutes(ingress)
			}
			if h.mailingPublic != nil {
				h.mailingPublic.PublicRoutes(ingress)
			}
		})
		// Mailing provider webhooks (SES/Resend): public, provider-signature-authed.
		// Deliberately OUTSIDE the ingest group above — provider egress IPs are shared
		// across tenants, so the low per-IP ingest bucket would let one flooded
		// tenant starve every other (SECREVIEW-M1). The group carries only a generous
		// pre-auth per-IP ceiling; the per-profile budget runs after verification.
		if h.mailingWebhook != nil {
			r.Group(func(provider chi.Router) {
				provider.Use(h.mailingHookLimit)
				h.mailingWebhook.PublicRoutes(provider)
			})
		}
		// Only public feedback/telemetry opt into browser CORS. Their route-local
		// middleware wraps the SAME shared ingest limiter, exposing actual 429s
		// while answering preflights before limiter or key/database access.
		r.Group(func(public chi.Router) {
			h.feedbackPublic.PublicRoutes(public, h.ingestLimit)
			h.telemetryPublic.PublicRoutes(public, h.ingestLimit)
		})
		// Spec 018 `mf sync`: public (no JWT), authenticated in-handler by a project-scoped
		// mfw_ work token and re-authorized as the token's issuer. Guard on nil so a
		// zero-value apiHandlers does not panic.
		if h.workSync != nil {
			r.Group(func(ws chi.Router) {
				if h.workSyncLimit != nil {
					ws.Use(h.workSyncLimit)
				}
				h.workSync.Routes(ws)
			})
		}
		if h.portal != nil {
			h.portal.CustomerRoutes(r)
		}
		r.Group(func(pr chi.Router) {
			pr.Use(httpx.RequireAuth)
			if h.portal != nil {
				h.portal.ManagementRoutes(pr)
			}
			h.account.ProtectedRoutes(pr)
			h.tenancy.ProtectedRoutes(pr)
			pr.Group(func(merge chi.Router) {
				merge.Use(h.tenantMergeLimit)
				h.tenancy.TenantMergeRoutes(merge)
			})
			h.authz.ProtectedRoutes(pr)
			h.invitations.ProtectedRoutes(pr)
			// US1 ticketing read slice: every endpoint gated on tickets.read at the
			// {id} business. RequirePermission resolves under the caller's RLS
			// principal and 404s (never 403) on a lacking perm — so an outsider sees
			// the same not-found as for a business that does not exist.
			pr.Group(func(tk chi.Router) {
				tk.Use(h.ticketsRead)
				h.ticketing.ProtectedRoutes(tk)
			})
			// US2 ticketing write slice: reply + note, both gated on tickets.reply
			// (the migration-0015 catalog: "Send replies AND internal notes on a
			// ticket"). Same RLS-bound 404-on-lacking-perm semantics as the read group.
			pr.Group(func(tw chi.Router) {
				tw.Use(h.ticketsReply)
				h.ticketing.WriteRoutes(tw)
			})
			// US3 ticketing triage slice: PATCH status/priority/tags/assignee, gated on
			// tickets.write (migration-0015 catalog). Same RLS-bound 404-on-lacking-perm
			// semantics as the read/write groups.
			pr.Group(func(tw2 chi.Router) {
				tw2.Use(h.ticketsWrite)
				h.ticketing.TriageRoutes(tw2)
			})
			// Assignee-picker slice: list a business's assignable members, gated on
			// tickets.assign (the same permission the triage assignee write checks).
			// Same RLS-bound 404-on-lacking-perm semantics as the other groups.
			pr.Group(func(ta chi.Router) {
				ta.Use(h.ticketsAssign)
				h.ticketing.AssignableRoutes(ta)
			})
			// US5 delete/redact slice: DELETE a ticket → soft-delete/redact-in-place,
			// gated on tickets.delete (migration-0015 catalog). Same RLS-bound
			// 404-on-lacking-perm semantics as the other groups.
			pr.Group(func(td chi.Router) {
				td.Use(h.ticketsDelete)
				h.ticketing.DeleteRoutes(td)
			})
			// US4 inbox-management slice: custom email-domain create/list/verify +
			// custom inbound-address create/list/send-as update, all gated on inbox.manage (migration-0015
			// catalog). Same RLS-bound 404-on-lacking-perm semantics as the other groups.
			pr.Group(func(im chi.Router) {
				im.Use(h.inboxManage)
				h.identity.Routes(im)
				h.portalDomains.Routes(im)
			})
			// US2 agent-definition slice: CRUD agents under a business, gated on
			// agents.configure (migration-0027 catalog). Same RLS-bound
			// 404-on-lacking-perm semantics as the other groups.
			pr.Group(func(ag chi.Router) {
				ag.Use(h.agentsConfigure)
				h.agents.ProtectedRoutes(ag)
			})
			// AI-provider credential slice: create/list/delete BYO provider keys,
			// gated on agents.configure (same permission as agent-definition CRUD).
			if h.credentials != nil {
				pr.Group(func(cg chi.Router) {
					cg.Use(h.agentsConfigure)
					h.credentials.ProtectedRoutes(cg)
				})
			}
			// US3 agent-run slice: manual trigger + run status under a business's agent,
			// gated on agents.run (migration-0029 catalog). The engine runs AS the agent
			// principal; same RLS-bound 404-on-lacking-perm semantics as the other groups.
			// US7 accounting summary is co-gated by agents.run (same permission).
			pr.Group(func(ag chi.Router) {
				ag.Use(h.agentsRun)
				h.agentRuns.ProtectedRoutes(ag)
				h.accounting.ProtectedRoutes(ag)
			})
			// US4 approvals slice: a human works a business's flat approvals queue
			// (list/approve/deny), gated on agents.approve (migration-0031 catalog;
			// human-only, never granted to agent_runtime). Same RLS-bound
			// 404-on-lacking-perm semantics as the other groups.
			pr.Group(func(ap chi.Router) {
				ap.Use(h.agentsApprove)
				h.approvals.ProtectedRoutes(ap)
			})
			// US6 MCP server slice: CRUD MCP server connection records under a business,
			// gated on agents.configure (same permission as agent-definition CRUD —
			// configuring MCP servers is part of configuring the agent runtime).
			pr.Group(func(mc chi.Router) {
				mc.Use(h.mcpConfigure)
				h.mcp.ProtectedRoutes(mc)
			})
			// Connectors management slice: CRUD external connectors under a business, gated on
			// connectors.manage (migration-0048 catalog). Same RLS-bound 404-on-lacking-perm semantics.
			// Guard on nil: when MANYFORGE_CONNECTOR_MASTER_KEY is unset the handler is nil and the
			// route group is simply not registered.
			if h.connectors != nil {
				pr.Group(func(cg chi.Router) {
					cg.Use(h.connectorsManage)
					h.connectors.ProtectedRoutes(cg)
				})
			}
			// Spec 005 CRM read slice: contacts + companies list/get, gated on crm.read.
			// Same RLS-bound 404-on-lacking-perm semantics as the other groups.
			pr.Group(func(cr chi.Router) {
				cr.Use(h.crmRead)
				h.crm.ReadRoutes(cr)
			})
			// Spec 005 CRM write slice: contacts + companies create/update/delete +
			// contact merge, gated on crm.write. Same RLS-bound 404-on-lacking-perm semantics.
			pr.Group(func(cw chi.Router) {
				cw.Use(h.crmWrite)
				h.crm.WriteRoutes(cw)
			})
			// Spec 006 feedback read slice: boards/posts/keys list+get, gated on feedback.read.
			pr.Group(func(fr chi.Router) {
				fr.Use(h.feedbackRead)
				h.feedback.ReadRoutes(fr)
			})
			// Spec 006 feedback write slice: board+post+key mutations, internal vote, and
			// convert→ticket, gated on feedback.write. Same RLS-bound 404-on-lacking-perm semantics.
			pr.Group(func(fw chi.Router) {
				fw.Use(h.feedbackWrite)
				h.feedback.WriteRoutes(fw)
			})
			// Spec 018 Work Board: projects/tasks/summary reads gated on work.read; task and
			// project mutations plus work-token management gated on work.write.
			if h.work != nil {
				pr.Group(func(wr chi.Router) { wr.Use(h.workRead); h.work.ReadRoutes(wr) })
				pr.Group(func(ww chi.Router) { ww.Use(h.workWrite); h.work.WriteRoutes(ww) })
			}
			if h.mailingSetup != nil {
				pr.Group(func(mr chi.Router) { mr.Use(h.mailingRead); h.mailingSetup.ReadRoutes(mr) })
			}
			if h.mailing != nil {
				pr.Group(func(mr chi.Router) { mr.Use(h.mailingRead); h.mailing.ReadRoutes(mr) })
				pr.Group(func(mw chi.Router) { mw.Use(h.mailingWrite); h.mailing.WriteRoutes(mw) })
				pr.Group(func(ms chi.Router) { ms.Use(h.mailingSend); h.mailing.SendRoutes(ms) })
			}
			if h.automations != nil {
				pr.Group(func(ar chi.Router) { ar.Use(h.mailingRead); h.automations.ReadRoutes(ar) })
				pr.Group(func(aw chi.Router) { aw.Use(h.mailingWrite); h.automations.WriteRoutes(aw) })
				pr.Group(func(as chi.Router) { as.Use(h.mailingSend); h.automations.SendRoutes(as) })
			}
			// manyforge-p20 telemetry read slice: list registered clients, gated on
			// telemetry.read. Publishable keys are returned deliberately — an operator needs
			// them to configure an SDK.
			pr.Group(func(tr chi.Router) {
				tr.Use(h.telemetryRead)
				h.telemetry.ReadRoutes(tr)
				// as0 dashboard reads: same telemetry.read gate as the sites they describe.
				if h.analytics != nil {
					h.analytics.ReadRoutes(tr)
				}
			})
			// nk50 cross-business overview. Mounted on the authenticated router WITHOUT
			// h.telemetryRead: that middleware resolves the permission from a business id in the
			// path, and this route has none, so it would 404 unconditionally. The check is not
			// dropped — Service.Overview filters to businesses holding telemetry.read in SQL, which
			// is the only form that works when the answer is a set of businesses rather than one.
			if h.analytics != nil {
				h.analytics.OverviewRoutes(pr)
				h.analytics.SearchConsoleCompletionRoutes(pr)
			}
			if h.mailing != nil {
				// Cross-business reporting applies mailing.read in SQL, not a path-id gate.
				h.mailing.ReportingRoutes(pr)
			}
			// Spec 019 cross-business support overview: same shape — tickets.read is applied per
			// business in SQL because there is no path id for RequirePermission to resolve.
			h.ticketing.OverviewRoutes(pr)
			// manyforge-p20 telemetry write slice: register + revoke clients, gated on
			// telemetry.write. Same RLS-bound 404-on-lacking-perm semantics.
			pr.Group(func(tw chi.Router) {
				tw.Use(h.telemetryWrite)
				h.telemetry.WriteRoutes(tw)
				if h.analytics != nil {
					h.analytics.WriteRoutes(tw)
				}
			})
			// Spec 007 code-review slice: repo-connector create gated on connectors.manage,
			// code-review trigger/get gated on agents.run — same RLS-bound 404-on-lacking-perm
			// semantics as the other permission groups. Spec 008 adds the review-panel config
			// surface, gated on agents.configure (configuring the panel is distinct from running
			// a review). Guard on nil so a zero-value apiHandlers (as used by the OpenAPI-drift
			// contract test) does not panic.
			if h.codingReviews != nil {
				pr.Group(func(cg chi.Router) {
					cg.Use(h.connectorsManage)
					h.codingReviews.RepoConnectorRoutes(cg)
				})
				pr.Group(func(ag chi.Router) {
					ag.Use(h.agentsRun)
					h.codingReviews.CodeReviewRoutes(ag)
				})
				pr.Group(func(cf chi.Router) {
					cf.Use(h.agentsConfigure)
					h.codingReviews.ReviewConfigRoutes(cf)
				})
			}
			// Spec 009 GitHub App setup + linking (authenticated). Three distinct
			// gates, each applied INSIDE the route method (not here), so the drift
			// walk and production share one registration seam:
			//   - OperatorRoutes: instance-operator-only (operatorOnly, in-method),
			//   - LinkRoutes: perm checked in-handler on the state's business (M-1),
			//   - BusinessRoutes: connectors.manage on the {id} path param.
			// Guard on nil so a zero-value apiHandlers (OpenAPI-drift test) does not panic.
			if h.githubApp != nil {
				pr.Group(func(g chi.Router) { h.githubApp.OperatorRoutes(g) })
				pr.Group(func(g chi.Router) { h.githubApp.LinkRoutes(g) })
				pr.Group(func(g chi.Router) {
					g.Use(h.connectorsManage)
					h.githubApp.BusinessRoutes(g)
				})
			}
		})
	})
}

// dkimConfigFromCfg builds the optional system-domain DKIM signer. It returns
// (nil, nil) UNLESS all three of domain, selector, and a private key are configured
// — the locked default is unsigned mail, which must always work. When a key IS
// configured but cannot be parsed it returns an error so startup fails loudly rather
// than silently sending unsigned (a deliverability/spoofing hazard). The PEM is
// parsed as PKCS#8 (ed25519) first, then PKCS#1 (RSA) as a fallback.
func dkimConfigFromCfg(cfg config.Config) (*notify.DKIMConfig, error) {
	if cfg.SystemDKIMDomain == "" || cfg.SystemDKIMSelector == "" || cfg.SystemDKIMPrivateKeyPEM == "" {
		return nil, nil
	}
	block, _ := pem.Decode([]byte(cfg.SystemDKIMPrivateKeyPEM))
	if block == nil {
		return nil, errors.New("DKIM private key: no PEM block found")
	}
	var signer crypto.Signer
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		s, ok := key.(crypto.Signer)
		if !ok {
			return nil, errors.New("DKIM private key: PKCS#8 key is not a crypto.Signer")
		}
		signer = s
	} else if rsaKey, rerr := x509.ParsePKCS1PrivateKey(block.Bytes); rerr == nil {
		signer = rsaKey
	} else {
		return nil, errors.New("DKIM private key: unsupported PEM (want PKCS#8 ed25519 or PKCS#1 RSA)")
	}
	return &notify.DKIMConfig{
		Domain:     cfg.SystemDKIMDomain,
		Selector:   cfg.SystemDKIMSelector,
		PrivateKey: signer,
	}, nil
}

// parseTrustedCIDRs parses a comma-separated CIDR list (MANYFORGE_TRUSTED_PROXY_CIDR)
// into networks whose X-Forwarded-For headers are honored for client-IP resolution.
// Malformed entries are logged and skipped; an empty list means no proxy is trusted
// (the direct peer is authoritative).
func parseTrustedCIDRs(s string, logger *slog.Logger) []*net.IPNet {
	return parseSourceCIDRs(s, "trusted proxy", logger)
}

// parseSourceCIDRs parses a comma-separated network list. Malformed entries are logged with kind
// and skipped; an empty list returns nil.
func parseSourceCIDRs(s, kind string, logger *slog.Logger) []*net.IPNet {
	var out []*net.IPNet
	for _, c := range strings.Split(s, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			logger.Warn("ignoring malformed CIDR", "kind", kind, "cidr", c, "err", err)
			continue
		}
		out = append(out, n)
	}
	return out
}

// buildSandboxRunner selects the code-review sandbox backend by cfg.SandboxMode
// (Phase 4, Task 4.5 — k8s-native sandbox). "docker" preserves the original
// Spec 007 behavior unchanged: EnsureEgressInfra boots the local egress-proxy
// container (non-fatal on error — a missing Docker daemon just means reviews
// fail at run time, not that the server won't boot) and DockerRunner shells
// out to `docker run`.
//
// "kube" is the Talos deploy target, which has no Docker daemon for
// DockerRunner to shell out to: it builds an in-cluster Kubernetes clientset
// and runs each review as a hardened Job instead. EnsureEgressInfra is
// deliberately NOT called here — it's docker-only; the chart deploys the
// egress-proxy Deployment/Service directly (see
// charts/manyforge/templates/sandbox-egress-proxy.yaml), and ProxyAddr below
// points at its in-cluster Service DNS name. A clientset build failure (e.g.
// this binary isn't actually running in-cluster — a misconfigured
// MANYFORGE_SANDBOX_MODE, or a dev box) is logged and falls back to the
// docker runner rather than crashing the whole server: cloud reviews then
// fail at run time, but the rest of the app still boots.
//
// "off" skips sandbox setup entirely — LOCAL-provider reviews still run
// host-side in CodeReviewService without a runner at all; only cloud/
// sandboxed reviews need one, and those fail at run time under this
// placeholder DockerRunner.
func buildSandboxRunner(ctx context.Context, cfg config.Config, logger *slog.Logger) sandbox.SandboxRunner {
	switch cfg.SandboxMode {
	case "kube":
		cs, err := kube.InClusterClientset()
		if err != nil {
			logger.Error("kube sandbox: not in-cluster", "err", err)
			return sandbox.NewDockerRunner(sandbox.NetworkName, sandbox.ProxyDNSAddr)
		}
		return &kube.KubeRunner{
			CS:         cs,
			Namespace:  cfg.SandboxNamespace,
			ProxyAddr:  "http://egress-proxy." + cfg.SandboxNamespace + ":8080",
			Image:      cfg.SandboxImage,
			PullSecret: cfg.SandboxPullSecret,
		}
	case "off":
		logger.Info("code-review sandbox disabled (MANYFORGE_SANDBOX_MODE=off); local-provider reviews only")
		return sandbox.NewDockerRunner(sandbox.NetworkName, sandbox.ProxyDNSAddr)
	default: // "docker"
		egressAllow := strings.Split(cfg.SandboxEgressAllow, ",")
		if err := sandbox.EnsureEgressInfra(ctx, cfg.EgressProxyImage, egressAllow); err != nil {
			logger.Warn("sandbox egress infra unavailable; coding reviews will fail at run time", "err", err)
		}
		return sandbox.NewDockerRunner(sandbox.NetworkName, sandbox.ProxyDNSAddr)
	}
}
