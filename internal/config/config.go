// Package config resolves the toise-server configuration from layered sources.
//
// Precedence, lowest to highest: built-in defaults < YAML file < environment
// variables (TOISE_*) < command-line flags. The file path itself comes from
// --config or TOISE_CONFIG. Secrets are only ever sourced from the environment,
// never required on the command line. See ADR 0023.
package config

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/toise-dev/toise/internal/tenant"
)

// ErrHelp is returned by Load when -h/--help was requested (the flag set has
// already printed the usage). Callers should treat it as a clean exit, not a
// failure.
var ErrHelp = flag.ErrHelp

// Duration wraps time.Duration so it (un)marshals as a Go-duration string ("30s",
// "1h") in YAML, which the standard time.Duration does not.
type Duration time.Duration

// D returns the wrapped time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// UnmarshalYAML parses a Go-duration string into the Duration.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

// MarshalYAML renders the Duration as a Go-duration string.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// Config is the full toise-server configuration. Field tags name the YAML keys;
// the matching environment variable is TOISE_<UPPER_SNAKE> and the flag is the
// kebab-case form (e.g. RelationBufferTTL -> relation_buffer_ttl ->
// TOISE_RELATION_BUFFER_TTL -> --relation-buffer-ttl).
type Config struct {
	Listen     string `yaml:"listen"`
	OTLPListen string `yaml:"otlp_listen"`
	// OTLPMaxRecvBytes caps the size of one OTLP/gRPC export the ingest listener
	// accepts. 0 keeps gRPC's 4 MiB default. The cap was undocumented and
	// unconfigurable while the producer contract urged aggressive batching — a
	// 5,000-host inventory in one export is ~10 MB and was refused whole (#351).
	// The producer sees the ResourceExhausted error; nothing is silent. Raise it
	// deliberately: one export is buffered in memory per in-flight request.
	OTLPMaxRecvBytes      int      `yaml:"otlp_max_recv_bytes"`
	DataDir               string   `yaml:"data_dir"`
	MCPStdio              bool     `yaml:"mcp_stdio"`
	RelationBufferTTL     Duration `yaml:"relation_buffer_ttl"`
	LivenessSweepInterval Duration `yaml:"liveness_sweep_interval"`
	// ResurrectionGrace is how long a deleted entity's identity stays
	// resurrectable: a producer that returns within it gets the original
	// logical id back with a continuous history; past it, the same identity is
	// minted a fresh id and the timeline splits (#344). Zero or absent keeps
	// the built-in 15m default; a negative value disables the time bound
	// (tombstones then live until the cap evicts them). Size it against the
	// fleet's report intervals: a fleet re-asserting every 6 minutes rides out
	// two missed cycles inside the default.
	ResurrectionGrace Duration `yaml:"resurrection_grace"`
	RetentionMaxAge   Duration `yaml:"retention_max_age"`
	// TenantRetentionMaxAge overrides the retention bound per tenant, as
	// "tenant:duration" pairs (e.g. "imagroupe:2160h"). An unlisted tenant keeps
	// RetentionMaxAge; a listed tenant is pruned to its own bound even when the
	// global one is 0/unlimited. Retention is what a multi-tenant offer prices,
	// so it must be expressible per tenant (#350). Storage becomes a per-tenant
	// variable — see the storage-sizing guide. Changing it requires a restart.
	TenantRetentionMaxAge []string `yaml:"tenant_retention_max_age"`
	// TenantNames maps a tenant id to a human label, as "id:name" pairs. A tenant
	// id must be the one identifier that works across every backend, and the
	// Victoria family accepts nothing but an integer account id — so tenants are
	// named 1, 3, 5. That is the right id and a poor label: every surface, and
	// every LLM consumer, says "tenant 3" where a human says "imagroupe".
	//
	// Purely presentational, and deliberately one-way. The id stays the routing
	// key, the on-disk directory, the allowlist entry and the audit field. A name
	// is NEVER accepted as a tenant selector, so it cannot become a second
	// identity for the same thing — which is the mistake this project spends most
	// of its time undoing elsewhere.
	TenantNames        []string `yaml:"tenant_names"`
	CompactionInterval Duration `yaml:"retention_compaction_interval"`
	SnapshotInterval   Duration `yaml:"snapshot_interval"` // 0 = disabled (replay full log on start)
	LogFormat          string   `yaml:"log_format"`        // "text" or "json"
	LogLevel           string   `yaml:"log_level"`         // debug | info | warn | error

	// Production is a hardening profile: when true it forces GraphQLIntrospection,
	// Playground, and DebugUI off regardless of their individual values.
	Production           bool `yaml:"production"`
	GraphQLIntrospection bool `yaml:"graphql_introspection"`
	Playground           bool `yaml:"playground"`
	DebugUI              bool `yaml:"debug_ui"`
	// AllowedOrigins is the browser Origin allowlist for WebSocket subscriptions
	// AND for CORS on the HTTP read surfaces. Empty means same-origin only: no
	// Access-Control header is sent at all, which is the zero-config posture.
	//
	// A listed origin is echoed back in Access-Control-Allow-Origin, never "*",
	// and a preflight is answered for it. The wildcard is deliberately not an
	// option: these surfaces take a bearer token, and a wildcard beside
	// credentials turns a read API into a cross-site read primitive.
	AllowedOrigins []string `yaml:"allowed_origins"`

	// AcceptUnknownTypes opens the producer vocabulary: entity/relation types
	// outside the built-in registry are accepted when their shape is sound
	// (identity present, well-formed key-values), instead of rejected per
	// record. Identity hashing is type-prefixed, so unknown types are
	// first-class identities with no merge ambiguity. Off by default. (#141)
	AcceptUnknownTypes bool `yaml:"accept_unknown_types"`

	// AllowUnauthenticatedWrites decides whether a caller may write (annotate an
	// entity) when no authentication is configured. True by default, so a
	// zero-config instance on a trusted network keeps the one write its operator
	// has: the alternative is removing it silently on upgrade.
	//
	// The production profile forces it OFF, and wins over an explicit value like
	// every other lockdown toggle: under production this cannot be turned back
	// on at all — drop production and set the individual toggles instead. A
	// hardened instance must refuse a write from a caller carrying no write
	// scope.
	AllowUnauthenticatedWrites bool `yaml:"allow_unauthenticated_writes"`

	// ProductionOverrides names the toggles the production lockdown turned off
	// that were on in the resolved layers beneath it. Not configuration: it is
	// resolution output, so an operator can be told that a line they wrote was
	// overridden instead of inferring it from behavior.
	//
	// The silence was real and it cost a reading: a deployment carried
	// debug_ui: true for weeks under production, and its operator believed the
	// interface was being served, because nothing ever said the lockdown had
	// taken the value away.
	ProductionOverrides []string `yaml:"-"`

	// TenantAutoCreate allows a first write to a new tenant id to create its
	// isolated stack (the open multi-tenant posture). Off, only pre-existing
	// tenants and the default are served. TenantAllowlist, when non-empty,
	// restricts which NEW tenant ids may be created; MaxTenants (>0) caps the
	// number of open tenants. See #115.
	TenantAutoCreate bool     `yaml:"tenant_auto_create"`
	TenantAllowlist  []string `yaml:"tenant_allowlist"`
	MaxTenants       int      `yaml:"max_tenants"`
	// TombstoneCap bounds the number of soft-deleted entities kept per tenant
	// for resurrection within resurrection_grace. 0 means the built-in
	// default of 1024. It must be >= 0. Memory grows with the cap because each
	// tombstone keeps its full entity payload. Requires a restart; it is
	// applied when the stack is opened because replay evicts tombstones beyond
	// the cap.
	TombstoneCap int `yaml:"tombstone_cap"`

	// MetricsPublic keeps /metrics outside authentication, as it was before
	// 0.23. The scrape surface is labeled by tenant, so one unauthenticated
	// answer named every client on the instance and its ingest volume — a
	// scoped reader must not learn which other tenants exist (ADR 0028), a rule
	// this route was never held to (#463).
	//
	// It exists only so an upgrade does not blind an operator's scrape the
	// moment it lands: a Prometheus job with no bearer gets 401 the second the
	// server restarts. Set it, add the token to the scrape, then unset it. The
	// server says at startup which mode it is in, because an operator must not
	// have to read the config to know whether this is open.
	MetricsPublic bool `yaml:"metrics_public"`

	// AuthTokens are accepted bearer tokens for the data surfaces (GraphQL, MCP,
	// debug UI, OTLP ingest). Empty disables auth (trusted-network default). These
	// are secrets: source them from TOISE_AUTH_TOKENS (env), never a flag.
	AuthTokens []string `yaml:"auth_tokens"`
	// ReadTokens are bearer tokens valid only on the read surfaces (GraphQL, MCP,
	// debug UI) — a dashboard or assistant that must never ingest. IngestTokens
	// are valid only on OTLP ingest — a producer that must never read. Same secret
	// rules as AuthTokens: TOISE_READ_TOKENS / TOISE_INGEST_TOKENS (env). Tokens in
	// AuthTokens remain full (both surfaces). (0.7.0 token roles.)
	ReadTokens   []string `yaml:"read_tokens"`
	IngestTokens []string `yaml:"ingest_tokens"`
	// TenantTokens are tenant-scoped bearer tokens as "tenant:token" pairs: the
	// token authenticates like any other but is authorized only for its tenant
	// (#104). Same secret rules: TOISE_TENANT_TOKENS (env), never a flag.
	TenantTokens []string `yaml:"tenant_tokens"`
	// TenantReadTokens / TenantIngestTokens are tenant-scoped bearer tokens with a
	// role: read-only or ingest-only, authorized only for their tenant (per-tenant
	// RBAC, ADR 0028). Same "tenant:token" format and secret rules as TenantTokens
	// (TOISE_TENANT_READ_TOKENS / TOISE_TENANT_INGEST_TOKENS, env only). Tokens in
	// TenantTokens stay full (both surfaces) for their tenant.
	TenantReadTokens   []string `yaml:"tenant_read_tokens"`
	TenantIngestTokens []string `yaml:"tenant_ingest_tokens"`
	// DelegatingTokens are bearer tokens (plain, not "tenant:token") allowed to
	// name the person a request acts for via the Toise-On-Behalf-Of header, so a
	// portal relay can attribute annotations to its user. A delegating token
	// grants no access by itself: when a list that authenticates it is
	// configured (auth_tokens, read_tokens, ingest_tokens, tenant_tokens,
	// tenant_read_tokens, tenant_ingest_tokens, or OIDC), each must also be
	// held by one such list and Validate rejects one that no list holds. When
	// no list authenticates, delegating_tokens alone is valid behind a trusted
	// proxy: a call with the delegating bearer and Toise-On-Behalf-Of is
	// attributed to that person and may write even when
	// allow_unauthenticated_writes is false; without the header it stays an
	// anonymous call; nothing else is granted. Secret:
	// TOISE_DELEGATING_TOKENS (env), never a flag. Not reloadable — a restart
	// applies it.
	DelegatingTokens []string `yaml:"delegating_tokens"`
	// TenantTrustMode selects how a request's tenant is decided (ADR 0028, tier-2,
	// off by default):
	//   "trust-header" (default) — the tenant comes from the X-Scope-OrgID header /
	//     tenant.id resource attribute; the network/edge is trusted. Unchanged
	//     behavior, so the zero-config and self-hosted postures are untouched.
	//   "derive-only" — for a tenant-scoped token the tenant is derived from the
	//     token's binding and any client-supplied X-Scope-OrgID / tenant.id is
	//     ignored (anti-spoofing for SaaS). Global (operator) tokens keep
	//     header-based, cross-tenant selection.
	TenantTrustMode string `yaml:"tenant_trust_mode"`
	// TLSCertFile/TLSKeyFile enable native TLS on the HTTP and OTLP listeners when
	// both are set.
	TLSCertFile string `yaml:"tls_cert_file"`
	TLSKeyFile  string `yaml:"tls_key_file"`
	// TLSClientCAFile, when set, requires and verifies a client certificate on the
	// OTLP ingest listener against this PEM CA bundle — optional mTLS for ingest
	// (ADR 0028), on top of bearer auth. Requires TLS to be enabled. Not a secret.
	// The HTTP read surfaces are unaffected (they use bearer/OIDC).
	TLSClientCAFile string `yaml:"tls_client_ca_file"`
	// TLSTerminatedUpstream is a DECLARATION, not a behavior: it changes nothing
	// about how this process serves, only what it is entitled to claim about its
	// own exposure. Set it when a reverse proxy terminates TLS in front of this
	// instance and the listeners are not reachable without passing through it.
	//
	// It exists because the exposed-listener check (ADR 0024) reads the address
	// the process binds, and that address is the whole of what the process can
	// see: not the port publication, not the network namespace, not where TLS
	// ends. Our own container image binds 0.0.0.0 by default, so the check is
	// permanently true on every containerised deployment behind a terminating
	// proxy — which is the deployment we recommend. A control that is always on
	// is a control nobody reads.
	//
	// It suppresses the no_tls reason on a non-loopback listener and NEVER
	// suppresses no_auth: whether a bearer token is required is a fact this
	// process holds, and no claim about the perimeter makes an unauthenticated
	// read surface acceptable. The declaration is itself exported as
	// toise_config_declaration, so quieting the control leaves a trace instead of
	// being indistinguishable from the control passing. Not a secret:
	// TOISE_TLS_TERMINATED_UPSTREAM (env) or yaml.
	TLSTerminatedUpstream bool `yaml:"tls_terminated_upstream"`
	// IngestMTLSOnly decouples ingest auth from read auth (#262): when true, the
	// OTLP ingest surface relies on mutual TLS alone and requires no bearer token,
	// while the read surfaces (GraphQL, MCP) keep requiring their scoped tokens /
	// OIDC. Requires TLSClientCAFile (there must be a verified client cert to rely
	// on). Default false = unchanged (a bearer is required on ingest when tokens
	// are configured). Not a secret: TOISE_INGEST_MTLS_ONLY (env) or yaml.
	IngestMTLSOnly bool `yaml:"ingest_mtls_only"`
	// AuditLog is a file path that, when set, receives an append-only JSON-line
	// audit record for every operator write (annotate_entity) — distinct from the
	// event log (ADR 0028). Empty = auditing off (the default). Not a secret.
	AuditLog string `yaml:"audit_log"`
	// BackupDir, with BackupInterval > 0, enables periodic online backups: every
	// interval each tenant's event log is checkpointed (Pebble's lock-free
	// checkpoint) into <BackupDir>/<timestamp>/<tenant>, for an operator to sync
	// off-node (ADR 0029). Empty = no scheduled backups (the default).
	BackupDir      string   `yaml:"backup_dir"`
	BackupInterval Duration `yaml:"backup_interval"`
	// LogShipDir, with LogShipInterval > 0, enables continuous log shipping: every
	// interval each tenant's new event-log tail is exported as an immutable segment
	// under <LogShipDir>/<tenant>/, the finer-RPO complement to scheduled backups
	// (ADR 0029). The directory may be a mounted object-store bucket / NFS / rsync
	// target. Empty = off (the default).
	LogShipDir      string   `yaml:"log_shipping_dir"`
	LogShipInterval Duration `yaml:"log_shipping_interval"`
	// LogShipRetention bounds how long shipped segments are kept; when 0, no base
	// segments are written and nothing is ever deleted from the shipping target.
	// LogShipBaseInterval is the interval between base segments and is only used
	// when retention > 0.
	LogShipRetention    Duration `yaml:"log_shipping_retention"`
	LogShipBaseInterval Duration `yaml:"log_shipping_base_interval"`
	// LogShipS3* ship segments to an S3-compatible object store instead of a
	// directory (same LogShipInterval). Setting LogShipS3Bucket selects S3. Works
	// against AWS S3 and any compatible store (MinIO/Ceph/R2/…) — one config shape.
	// The access/secret keys are secrets: env-only (TOISE_LOG_SHIPPING_S3_ACCESS_KEY
	// / _SECRET_KEY), never a flag or the config file.
	LogShipS3Endpoint string `yaml:"log_shipping_s3_endpoint"`
	LogShipS3Bucket   string `yaml:"log_shipping_s3_bucket"`
	LogShipS3Region   string `yaml:"log_shipping_s3_region"`
	LogShipS3Prefix   string `yaml:"log_shipping_s3_prefix"`
	// LogShipS3AnnotationsPrefix, when set, lets replicas that ship segments
	// under one prefix each still share operator annotations through this one.
	// Empty keeps annotations under the segment prefix.
	LogShipS3AnnotationsPrefix string `yaml:"log_shipping_s3_annotations_prefix"`
	LogShipS3UseSSL            bool   `yaml:"log_shipping_s3_use_ssl"`
	LogShipS3AccessKey         string `yaml:"-"`
	LogShipS3SecretKey         string `yaml:"-"`
	// OIDC* enable verifying OIDC/JWT bearers on the read surfaces (ADR 0028).
	// OIDCIssuer empty = OIDC off (the default). Not secrets — the issuer/audience
	// and claim names are configuration. OIDCTenantClaim defaults to "tenant";
	// OIDCRoleClaim empty means every valid token is full role.
	OIDCIssuer      string `yaml:"oidc_issuer"`
	OIDCAudience    string `yaml:"oidc_audience"`
	OIDCTenantClaim string `yaml:"oidc_tenant_claim"`
	OIDCRoleClaim   string `yaml:"oidc_role_claim"`
	// IdentityThreshold is the same_as confidence (0–1] at or above which an alias
	// belief joins an entity's canonical group in the read-time identity overlay
	// (ADR 0020). Default 0.9 (the high band). Never merges storage.
	IdentityThreshold float64 `yaml:"identity_confidence_threshold"`
}

// TLSEnabled reports whether both a certificate and key are configured.
func (c Config) TLSEnabled() bool { return c.TLSCertFile != "" && c.TLSKeyFile != "" }

// Validate rejects configurations that would start but silently not do what
// they say (#115): half-set TLS serving plaintext, a retention age nothing
// ever prunes, a log level that falls back to info unnoticed.
func (c Config) Validate() error {
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return fmt.Errorf("tls_cert_file and tls_key_file must be set together: half-set TLS would silently serve plaintext")
	}
	if c.TLSClientCAFile != "" && !c.TLSEnabled() {
		return fmt.Errorf("tls_client_ca_file (ingest mTLS) requires tls_cert_file and tls_key_file: there is no TLS handshake to verify a client cert on")
	}
	if c.IngestMTLSOnly && c.TLSClientCAFile == "" {
		return fmt.Errorf("ingest_mtls_only requires tls_client_ca_file: with no verified client certificate, ingest would be left open")
	}
	if c.IngestMTLSOnly {
		// ingest_mtls_only decouples ingest auth (mTLS) from read auth, so the
		// read surfaces MUST have their own authenticator — otherwise mTLS protects
		// ingest while GraphQL/MCP/debug UI are wide open, the opposite of #262.
		readAuth := len(c.AuthTokens) > 0 || len(c.ReadTokens) > 0 ||
			len(c.TenantTokens) > 0 || len(c.TenantReadTokens) > 0 || c.OIDCIssuer != ""
		if !readAuth {
			return fmt.Errorf("ingest_mtls_only leaves the read surfaces open: configure a read authenticator (read_tokens / tenant_read_tokens / auth_tokens / oidc_issuer) or drop ingest_mtls_only")
		}
		// A client certificate carries no tenant, so mTLS-only ingest takes the
		// tenant from the request header/resource attribute — which derive-only
		// exists precisely to distrust. The combination silently defeats the
		// anti-spoofing guarantee; refuse it rather than pretend to enforce it.
		if c.TenantTrustMode == "derive-only" {
			return fmt.Errorf("ingest_mtls_only is incompatible with tenant_trust_mode: derive-only: a client cert carries no tenant, so ingest cannot enforce per-tenant isolation — bind certs to tenants at the gateway with trust-header, or drop ingest_mtls_only")
		}
	}
	if c.RetentionMaxAge.D() > 0 && c.CompactionInterval.D() <= 0 {
		return fmt.Errorf("retention_max_age is set but retention_compaction_interval is 0: nothing would ever prune")
	}
	if c.BackupDir != "" && c.BackupInterval.D() <= 0 {
		return fmt.Errorf("backup_dir is set but backup_interval is 0: no backup would ever be written")
	}
	if c.LogShipDir != "" && c.LogShipInterval.D() <= 0 {
		return fmt.Errorf("log_shipping_dir is set but log_shipping_interval is 0: no segment would ever be shipped")
	}
	if c.LogShipS3AnnotationsPrefix != "" && !c.LogShipS3Enabled() {
		return fmt.Errorf("log_shipping_s3_annotations_prefix is set but log_shipping_s3_bucket is empty: annotations sync only through an S3 target")
	}
	if c.LogShipS3Enabled() {
		if c.LogShipDir != "" {
			return fmt.Errorf("log_shipping_dir and log_shipping_s3_bucket are both set: pick one shipping target")
		}
		if c.LogShipInterval.D() <= 0 {
			return fmt.Errorf("log_shipping_s3_bucket is set but log_shipping_interval is 0: no segment would ever be shipped")
		}
		if c.LogShipS3Endpoint == "" {
			return fmt.Errorf("log_shipping_s3_bucket is set but log_shipping_s3_endpoint is empty")
		}
	}
	if c.LogShipRetention < 0 {
		return fmt.Errorf("log_shipping_retention must not be negative, got %v", c.LogShipRetention)
	}
	if c.LogShipBaseInterval < 0 {
		return fmt.Errorf("log_shipping_base_interval must not be negative, got %v", c.LogShipBaseInterval)
	}
	if c.LogShipRetention > 0 && c.LogShipBaseInterval <= 0 {
		return fmt.Errorf("log_shipping_retention is set but log_shipping_base_interval is not positive: no base segment would ever be written")
	}
	if c.IdentityThreshold <= 0 || c.IdentityThreshold > 1 {
		return fmt.Errorf("identity_confidence_threshold must be in (0,1], got %v", c.IdentityThreshold)
	}
	switch strings.ToLower(c.LogLevel) {
	// "warning" is accepted as an alias for "warn" to match SlogLevel, which
	// already maps it — Validate must not reject a level the handler honors.
	case "debug", "info", "warn", "warning", "error":
	default:
		return fmt.Errorf("unknown log_level %q: use debug, info, warn, or error", c.LogLevel)
	}
	switch strings.ToLower(c.LogFormat) {
	case "text", "json":
	default:
		return fmt.Errorf("unknown log_format %q: use text or json", c.LogFormat)
	}
	if _, err := c.TenantNamesMap(); err != nil {
		return err
	}
	tenantTokens, err := c.TenantTokensMap()
	if err != nil {
		return err
	}
	tenantReadTokens, err := c.TenantReadTokensMap()
	if err != nil {
		return err
	}
	tenantIngestTokens, err := c.TenantIngestTokensMap()
	if err != nil {
		return err
	}
	if len(c.DelegatingTokens) > 0 {
		anyAuth := len(c.AuthTokens) > 0 || len(c.ReadTokens) > 0 || len(c.IngestTokens) > 0 ||
			len(c.TenantTokens) > 0 || len(c.TenantReadTokens) > 0 || len(c.TenantIngestTokens) > 0 ||
			c.OIDCEnabled()
		if anyAuth {
			known := make(map[string]struct{})
			add := func(tokens ...string) {
				for _, t := range tokens {
					known[t] = struct{}{}
				}
			}
			add(c.AuthTokens...)
			add(c.ReadTokens...)
			add(c.IngestTokens...)
			for _, tokens := range tenantTokens {
				add(tokens...)
			}
			for _, tokens := range tenantReadTokens {
				add(tokens...)
			}
			for _, tokens := range tenantIngestTokens {
				add(tokens...)
			}
			for i, tok := range c.DelegatingTokens {
				if _, ok := known[tok]; !ok {
					return fmt.Errorf("delegating_tokens entry %d is not listed in any token list: with a token list configured, a delegating token must also be held by one that authenticates it (auth_tokens, read_tokens, tenant_tokens or another list); with none configured it stands alone", i+1)
				}
			}
		}
	}
	if c.MaxTenants < 0 {
		return fmt.Errorf("max_tenants must be >= 0 (0 = unbounded), got %d", c.MaxTenants)
	}
	if c.TombstoneCap < 0 {
		return fmt.Errorf("tombstone_cap must be >= 0 (0 = the default), got %d", c.TombstoneCap)
	}
	switch c.TenantTrustMode {
	case "", "trust-header", "derive-only":
	default:
		return fmt.Errorf("unknown tenant_trust_mode %q: use trust-header or derive-only", c.TenantTrustMode)
	}
	// Tenant ids become X-Scope-OrgID header values and on-disk stack directory
	// names; an empty or whitespace-bearing allowlist entry can never match a
	// real tenant and signals a malformed config rather than a deliberate rule.
	for _, t := range c.TenantAllowlist {
		if t == "" || strings.ContainsAny(t, " \t\r\n") {
			return fmt.Errorf("tenant_allowlist entry %q is invalid: tenant ids must not be empty or contain whitespace", t)
		}
	}
	return nil
}

// TenantTokensMap parses the full-role "tenant:token" pairs into tenant -> tokens.
func (c Config) TenantTokensMap() (map[string][]string, error) {
	return parseTenantTokens(c.TenantTokens, "tenant_tokens")
}

// TenantReadTokensMap / TenantIngestTokensMap parse the role-scoped tenant tokens
// (per-tenant RBAC, ADR 0028): tenant -> read-only / ingest-only tokens.
func (c Config) TenantReadTokensMap() (map[string][]string, error) {
	return parseTenantTokens(c.TenantReadTokens, "tenant_read_tokens")
}
func (c Config) TenantIngestTokensMap() (map[string][]string, error) {
	return parseTenantTokens(c.TenantIngestTokens, "tenant_ingest_tokens")
}

// parseTenantTokens parses "tenant:token" pairs into tenant -> tokens. The tenant
// part must be a canonical tenant id; a malformed pair is a hard error (a typo
// here must not silently widen or narrow access). label names the source field
// in the error.
func parseTenantTokens(pairs []string, label string) (map[string][]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string][]string, len(pairs))
	for _, pair := range pairs {
		id, token, found := strings.Cut(pair, ":")
		san, ok := tenant.Sanitize(id)
		if !found || !ok || san != id || strings.TrimSpace(token) == "" {
			return nil, fmt.Errorf("invalid %s entry: want \"<tenant>:<token>\" with a canonical tenant id and a non-empty token", label)
		}
		out[id] = append(out[id], token)
	}
	return out, nil
}

// TenantRetentionMap parses TenantRetentionMaxAge ("tenant:duration" pairs)
// into tenant -> max age. A malformed pair is a hard error: a typo here would
// silently prune a paying tenant's history to the wrong bound, which is the
// same class of accident as a token pair widening access.
func (c Config) TenantRetentionMap() (map[string]time.Duration, error) {
	if len(c.TenantRetentionMaxAge) == 0 {
		return nil, nil
	}
	out := make(map[string]time.Duration, len(c.TenantRetentionMaxAge))
	for _, pair := range c.TenantRetentionMaxAge {
		id, raw, found := strings.Cut(pair, ":")
		san, ok := tenant.Sanitize(id)
		if !found || !ok || san != id {
			return nil, fmt.Errorf("invalid tenant_retention_max_age entry %q: want \"<tenant>:<duration>\" with a canonical tenant id", pair)
		}
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid tenant_retention_max_age entry %q: duration must be a positive Go duration like 720h", pair)
		}
		if _, dup := out[id]; dup {
			return nil, fmt.Errorf("invalid tenant_retention_max_age: tenant %q appears twice; one bound per tenant", id)
		}
		out[id] = d
	}
	return out, nil
}

// TenantNamesMap parses TenantNames ("tenant:name" pairs) into tenant -> label.
// A malformed pair is a hard error at boot rather than a silently unnamed
// tenant: a label that does not appear is read as "this tenant has no name",
// and a typo would make that indistinguishable from a deliberate omission.
//
// The name is free text, bounded, and never parsed back: nothing resolves a
// name to an id.
func (c Config) TenantNamesMap() (map[string]string, error) {
	if len(c.TenantNames) == 0 {
		return nil, nil
	}
	const maxNameLen = 64
	out := make(map[string]string, len(c.TenantNames))
	for _, pair := range c.TenantNames {
		id, raw, found := strings.Cut(pair, ":")
		san, ok := tenant.Sanitize(id)
		if !found || !ok || san != id {
			return nil, fmt.Errorf("invalid tenant_names entry %q: want \"<tenant>:<name>\" with a canonical tenant id", pair)
		}
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, fmt.Errorf("invalid tenant_names entry %q: the name is empty; omit the entry instead of naming a tenant nothing", pair)
		}
		if len(name) > maxNameLen {
			return nil, fmt.Errorf("invalid tenant_names entry %q: name longer than %d characters", pair, maxNameLen)
		}
		if _, dup := out[id]; dup {
			return nil, fmt.Errorf("invalid tenant_names: tenant %q appears twice; one name per tenant", id)
		}
		out[id] = name
	}
	return out, nil
}

// DeriveOnlyTenancy reports whether the derive-only tenant trust mode is in
// effect (ADR 0028): a scoped token's tenant is derived from its binding and a
// client-supplied X-Scope-OrgID / tenant.id is ignored. The empty value is
// trust-header (the default).
func (c Config) DeriveOnlyTenancy() bool { return c.TenantTrustMode == "derive-only" }

// OIDCEnabled reports whether OIDC/JWT verification is configured (an issuer is
// set). Off by default (ADR 0028 / 0030).
func (c Config) OIDCEnabled() bool { return c.OIDCIssuer != "" }

// Default returns the built-in configuration (the lowest-precedence layer). These
// mirror the historical flag defaults: loopback listeners, no retention cap.
func Default() Config {
	return Config{
		Listen:                     "127.0.0.1:8080",
		OTLPListen:                 "127.0.0.1:4317",
		DataDir:                    "toise-data",
		MCPStdio:                   false,
		RelationBufferTTL:          Duration(30 * time.Second),
		LivenessSweepInterval:      Duration(30 * time.Second),
		RetentionMaxAge:            0,
		CompactionInterval:         Duration(time.Hour),
		SnapshotInterval:           Duration(5 * time.Minute),
		LogFormat:                  "text",
		LogLevel:                   "info",
		TenantTrustMode:            "trust-header",
		Production:                 false,
		GraphQLIntrospection:       true,
		Playground:                 true,
		DebugUI:                    true,
		TenantAutoCreate:           true,
		AllowUnauthenticatedWrites: true,
		IdentityThreshold:          0.9,
		LogShipS3UseSSL:            true,
		LogShipBaseInterval:        Duration(24 * time.Hour),
	}
}

// LogShipS3Enabled reports whether log shipping targets an S3-compatible store
// (selected by setting the bucket) rather than a directory.
func (c Config) LogShipS3Enabled() bool { return c.LogShipS3Bucket != "" }

// LogShipEnabled reports whether continuous log shipping is on (a directory or an
// S3 bucket, with an interval).
func (c Config) LogShipEnabled() bool {
	return (c.LogShipDir != "" || c.LogShipS3Enabled()) && c.LogShipInterval.D() > 0
}

// applyFile overlays the YAML at path onto c, touching only the keys the file
// sets. Unknown keys are rejected so a typo fails loudly rather than being
// silently ignored.
func (c *Config) applyFile(path string) error {
	data, err := os.ReadFile(path) // #nosec G304 -- path is the config file the operator names on the command line or in the environment
	if err != nil {
		return fmt.Errorf("reading config file %s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return fmt.Errorf("parsing config file %s: %w", path, err)
	}
	return nil
}

// applyEnv overlays TOISE_* environment variables onto c. An empty/unset variable
// leaves the current value untouched; a malformed value is a hard error.
func (c *Config) applyEnv(getenv func(string) string) error {
	if v := getenv("TOISE_LISTEN"); v != "" {
		c.Listen = v
	}
	if v := getenv("TOISE_OTLP_LISTEN"); v != "" {
		c.OTLPListen = v
	}
	if v := getenv("TOISE_DATA_DIR"); v != "" {
		c.DataDir = v
	}
	if v := getenv("TOISE_LOG_FORMAT"); v != "" {
		c.LogFormat = v
	}
	if v := getenv("TOISE_LOG_LEVEL"); v != "" {
		c.LogLevel = v
	}
	if v := getenv("TOISE_TENANT_TOKENS"); v != "" {
		c.TenantTokens = splitOrigins(v)
	}
	if v := getenv("TOISE_TENANT_READ_TOKENS"); v != "" {
		c.TenantReadTokens = splitOrigins(v)
	}
	if v := getenv("TOISE_TENANT_INGEST_TOKENS"); v != "" {
		c.TenantIngestTokens = splitOrigins(v)
	}
	if v := getenv("TOISE_DELEGATING_TOKENS"); v != "" {
		c.DelegatingTokens = splitOrigins(v)
	}
	if v := getenv("TOISE_ACCEPT_UNKNOWN_TYPES"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid TOISE_ACCEPT_UNKNOWN_TYPES %q: %w", v, err)
		}
		c.AcceptUnknownTypes = b
	}
	if v := getenv("TOISE_METRICS_PUBLIC"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid TOISE_METRICS_PUBLIC %q: %w", v, err)
		}
		c.MetricsPublic = b
	}
	if v := getenv("TOISE_TENANT_AUTO_CREATE"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid TOISE_TENANT_AUTO_CREATE %q: %w", v, err)
		}
		c.TenantAutoCreate = b
	}
	if v := getenv("TOISE_TENANT_RETENTION_MAX_AGE"); v != "" {
		c.TenantRetentionMaxAge = splitOrigins(v)
	}
	if v := getenv("TOISE_TENANT_NAMES"); v != "" {
		c.TenantNames = splitOrigins(v)
	}
	if v := getenv("TOISE_TENANT_ALLOWLIST"); v != "" {
		c.TenantAllowlist = splitOrigins(v)
	}
	if v := getenv("TOISE_TENANT_TRUST_MODE"); v != "" {
		c.TenantTrustMode = v
	}
	if v := getenv("TOISE_MAX_TENANTS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid TOISE_MAX_TENANTS %q: %w", v, err)
		}
		c.MaxTenants = n
	}
	if v := getenv("TOISE_TOMBSTONE_CAP"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid TOISE_TOMBSTONE_CAP %q: %w", v, err)
		}
		c.TombstoneCap = n
	}
	if v := getenv("TOISE_OTLP_MAX_RECV_BYTES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid TOISE_OTLP_MAX_RECV_BYTES %q: %w", v, err)
		}
		c.OTLPMaxRecvBytes = n
	}
	if v := getenv("TOISE_MCP_STDIO"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("TOISE_MCP_STDIO: invalid bool %q: %w", v, err)
		}
		c.MCPStdio = b
	}
	for _, e := range []struct {
		key string
		dst *Duration
	}{
		{"TOISE_RELATION_BUFFER_TTL", &c.RelationBufferTTL},
		{"TOISE_LIVENESS_SWEEP_INTERVAL", &c.LivenessSweepInterval},
		{"TOISE_RESURRECTION_GRACE", &c.ResurrectionGrace},
		{"TOISE_RETENTION_MAX_AGE", &c.RetentionMaxAge},
		{"TOISE_RETENTION_COMPACTION_INTERVAL", &c.CompactionInterval},
		{"TOISE_SNAPSHOT_INTERVAL", &c.SnapshotInterval},
		{"TOISE_BACKUP_INTERVAL", &c.BackupInterval},
		{"TOISE_LOG_SHIPPING_INTERVAL", &c.LogShipInterval},
		{"TOISE_LOG_SHIPPING_RETENTION", &c.LogShipRetention},
		{"TOISE_LOG_SHIPPING_BASE_INTERVAL", &c.LogShipBaseInterval},
	} {
		if v := getenv(e.key); v != "" {
			parsed, err := time.ParseDuration(v)
			if err != nil {
				return fmt.Errorf("%s: invalid duration %q: %w", e.key, v, err)
			}
			*e.dst = Duration(parsed)
		}
	}
	for _, e := range []struct {
		key string
		dst *bool
	}{
		{"TOISE_PRODUCTION", &c.Production},
		{"TOISE_GRAPHQL_INTROSPECTION", &c.GraphQLIntrospection},
		{"TOISE_PLAYGROUND", &c.Playground},
		{"TOISE_DEBUG_UI", &c.DebugUI},
		{"TOISE_INGEST_MTLS_ONLY", &c.IngestMTLSOnly},
		{"TOISE_ALLOW_UNAUTHENTICATED_WRITES", &c.AllowUnauthenticatedWrites},
		{"TOISE_TLS_TERMINATED_UPSTREAM", &c.TLSTerminatedUpstream},
	} {
		if v := getenv(e.key); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return fmt.Errorf("%s: invalid bool %q: %w", e.key, v, err)
			}
			*e.dst = b
		}
	}
	if v := getenv("TOISE_ALLOWED_ORIGINS"); v != "" {
		c.AllowedOrigins = splitOrigins(v)
	}
	if v := getenv("TOISE_AUTH_TOKENS"); v != "" {
		c.AuthTokens = splitOrigins(v)
	}
	if v := getenv("TOISE_READ_TOKENS"); v != "" {
		c.ReadTokens = splitOrigins(v)
	}
	if v := getenv("TOISE_INGEST_TOKENS"); v != "" {
		c.IngestTokens = splitOrigins(v)
	}
	if v := getenv("TOISE_OIDC_ISSUER"); v != "" {
		c.OIDCIssuer = v
	}
	if v := getenv("TOISE_OIDC_AUDIENCE"); v != "" {
		c.OIDCAudience = v
	}
	if v := getenv("TOISE_OIDC_TENANT_CLAIM"); v != "" {
		c.OIDCTenantClaim = v
	}
	if v := getenv("TOISE_OIDC_ROLE_CLAIM"); v != "" {
		c.OIDCRoleClaim = v
	}
	if v := getenv("TOISE_BACKUP_DIR"); v != "" {
		c.BackupDir = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_DIR"); v != "" {
		c.LogShipDir = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_ENDPOINT"); v != "" {
		c.LogShipS3Endpoint = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_BUCKET"); v != "" {
		c.LogShipS3Bucket = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_REGION"); v != "" {
		c.LogShipS3Region = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_PREFIX"); v != "" {
		c.LogShipS3Prefix = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_ANNOTATIONS_PREFIX"); v != "" {
		c.LogShipS3AnnotationsPrefix = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_USE_SSL"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("TOISE_LOG_SHIPPING_S3_USE_SSL: invalid bool %q: %w", v, err)
		}
		c.LogShipS3UseSSL = b
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_ACCESS_KEY"); v != "" {
		c.LogShipS3AccessKey = v
	}
	if v := getenv("TOISE_LOG_SHIPPING_S3_SECRET_KEY"); v != "" {
		c.LogShipS3SecretKey = v
	}
	if v := getenv("TOISE_IDENTITY_CONFIDENCE_THRESHOLD"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Errorf("TOISE_IDENTITY_CONFIDENCE_THRESHOLD: invalid float %q: %w", v, err)
		}
		c.IdentityThreshold = f
	}
	if v := getenv("TOISE_AUDIT_LOG"); v != "" {
		c.AuditLog = v
	}
	if v := getenv("TOISE_TLS_CERT_FILE"); v != "" {
		c.TLSCertFile = v
	}
	if v := getenv("TOISE_TLS_CLIENT_CA_FILE"); v != "" {
		c.TLSClientCAFile = v
	}
	if v := getenv("TOISE_TLS_KEY_FILE"); v != "" {
		c.TLSKeyFile = v
	}
	return nil
}

// splitOrigins parses a comma-separated origin list, trimming spaces and dropping
// empty entries.
func splitOrigins(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Load resolves the configuration from all layers (defaults < file < env < flags)
// and validates it — the server entry point.
func Load(args []string, getenv func(string) string) (Config, error) {
	cfg, err := resolve(args, getenv)
	if err != nil {
		return Config{}, err
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LoadCold resolves the configuration without the server-runtime Validate. The
// cold subcommands (checkpoint, drop-snapshot, delete-tenant, restore-log) use it:
// they need only the resolved data dir / shipping target, and must not be blocked
// by run()-time invariants (e.g. a shipping interval) that do not apply to them.
func LoadCold(args []string, getenv func(string) string) (Config, error) {
	return resolve(args, getenv)
}

// resolve applies every layer in precedence order (defaults < file < env < flags)
// and the production lockdown, but does not Validate. getenv is injected (pass
// os.Getenv) so resolution is testable without touching the process environment.
func resolve(args []string, getenv func(string) string) (Config, error) {
	cfg := Default()

	// The config-file path underlays env and flags, so resolve it first — from
	// TOISE_CONFIG, then overridden by an explicit --config on the command line.
	path := getenv("TOISE_CONFIG")
	if p, ok := configPathFromArgs(args); ok {
		path = p
	}
	if path != "" {
		if err := cfg.applyFile(path); err != nil {
			return Config{}, err
		}
	}
	if err := cfg.applyEnv(getenv); err != nil {
		return Config{}, err
	}

	// Flags have the highest precedence. Seeding each flag's default with the
	// file+env-resolved value makes an unset flag keep that value and a set flag
	// win — so precedence falls out of flag.Parse with no per-flag bookkeeping.
	fs := flag.NewFlagSet("toise-server", flag.ContinueOnError)
	configPath := fs.String("config", path, "path to a YAML config file (env: TOISE_CONFIG)")
	listen := fs.String("listen", cfg.Listen, "address for the GraphQL/HTTP server (loopback by default; phase 1 has no auth)")
	otlpListen := fs.String("otlp-listen", cfg.OTLPListen, "address for the OTLP/gRPC ingestion server")
	otlpMaxRecvBytes := fs.Int("otlp-max-recv-bytes", cfg.OTLPMaxRecvBytes,
		"maximum size in bytes of one OTLP export accepted on ingest (0 = gRPC's 4 MiB default)")
	dataDir := fs.String("data-dir", cfg.DataDir, "directory for the Pebble event log")
	mcpStdio := fs.Bool("mcp-stdio", cfg.MCPStdio, "serve only the MCP server over stdio (for Claude Desktop); no HTTP or OTLP servers")
	relationBufferTTL := fs.Duration("relation-buffer-ttl", cfg.RelationBufferTTL.D(),
		"how long to hold an out-of-order edge waiting for its endpoints before dropping it (0 = disabled)")
	livenessSweepInterval := fs.Duration("liveness-sweep-interval", cfg.LivenessSweepInterval.D(),
		"how often to expire entities past their heartbeat interval (0 = disabled)")
	resurrectionGrace := fs.Duration("resurrection-grace", cfg.ResurrectionGrace.D(),
		"how long a deleted entity's identity keeps its logical id on return (0 = built-in 15m, negative = no time bound)")
	retentionMaxAge := fs.Duration("retention-max-age", cfg.RetentionMaxAge.D(),
		"maximum age of retained events (0 = unlimited)")
	compactionInterval := fs.Duration("retention-compaction-interval", cfg.CompactionInterval.D(),
		"interval between heartbeat-coalescing compactions")
	snapshotInterval := fs.Duration("snapshot-interval", cfg.SnapshotInterval.D(),
		"how often to snapshot the projection for fast restart (0 = disabled)")
	logFormat := fs.String("log-format", cfg.LogFormat, "log output format: text or json")
	logLevel := fs.String("log-level", cfg.LogLevel, "log level: debug, info, warn, or error")
	production := fs.Bool("production", cfg.Production, "hardening profile: disable introspection, playground, and the debug UI")
	introspection := fs.Bool("graphql-introspection", cfg.GraphQLIntrospection, "expose GraphQL introspection (off under --production)")
	playground := fs.Bool("playground", cfg.Playground, "serve the GraphQL playground at /playground (off under --production)")
	debugUI := fs.Bool("debug-ui", cfg.DebugUI, "serve the debug UI at / (off under --production)")
	allowedOrigins := fs.String("allowed-origins", strings.Join(cfg.AllowedOrigins, ","),
		"comma-separated browser Origin allowlist for WebSocket/CORS (empty = same-origin only)")
	acceptUnknownTypes := fs.Bool("accept-unknown-types", cfg.AcceptUnknownTypes, "accept entity/relation types outside the built-in registry (shape still validated)")
	allowUnauthWrites := fs.Bool("allow-unauthenticated-writes", cfg.AllowUnauthenticatedWrites,
		"let an unauthenticated caller write (annotate); forced off under --production")
	tenantAutoCreate := fs.Bool("tenant-auto-create", cfg.TenantAutoCreate, "allow a first write to a new tenant id to create its stack")
	tenantAllowlist := fs.String("tenant-allowlist", strings.Join(cfg.TenantAllowlist, ","), "comma-separated tenant ids allowed to be created (empty: any)")
	tenantNames := fs.String("tenant-names", strings.Join(cfg.TenantNames, ","), "comma-separated tenant:name pairs, a human label beside the id (presentational only; never a tenant selector)")
	maxTenants := fs.Int("max-tenants", cfg.MaxTenants, "cap on open tenants, 0 = unbounded")
	tombstoneCap := fs.Int("tombstone-cap", cfg.TombstoneCap, "per-tenant projection cap on soft-deleted entities kept for resurrection, 0 = default")
	tenantTrustMode := fs.String("tenant-trust-mode", cfg.TenantTrustMode, "how a request's tenant is decided: trust-header (default) or derive-only (derive a scoped token's tenant, ignore the client header)")
	oidcIssuer := fs.String("oidc-issuer", cfg.OIDCIssuer, "OIDC issuer URL to verify JWT bearers on the read surfaces; empty = OIDC off")
	oidcAudience := fs.String("oidc-audience", cfg.OIDCAudience, "expected OIDC audience (aud) for JWT verification")
	oidcTenantClaim := fs.String("oidc-tenant-claim", cfg.OIDCTenantClaim, "JWT claim carrying the tenant id (default: tenant)")
	oidcRoleClaim := fs.String("oidc-role-claim", cfg.OIDCRoleClaim, "JWT claim carrying the role read/ingest/full (empty = full)")
	backupDir := fs.String("backup-dir", cfg.BackupDir, "directory for periodic online backups (with --backup-interval); empty = off")
	backupInterval := fs.Duration("backup-interval", cfg.BackupInterval.D(), "interval between online backups of every tenant's event log (0 = off)")
	logShipDir := fs.String("log-shipping-dir", cfg.LogShipDir, "directory to ship event-log segments to (with --log-shipping-interval); may be a mounted bucket/NFS; empty = off")
	logShipInterval := fs.Duration("log-shipping-interval", cfg.LogShipInterval.D(), "interval between event-log segment ships of every tenant (0 = off)")
	logShipRetention := fs.Duration("log-shipping-retention", cfg.LogShipRetention.D(), "keep shipped segments at least this long and bound the target with periodic base segments (0 = keep everything forever)")
	logShipBaseInterval := fs.Duration("log-shipping-base-interval", cfg.LogShipBaseInterval.D(), "interval between base segments when --log-shipping-retention is set")
	identityThreshold := fs.Float64("identity-confidence-threshold", cfg.IdentityThreshold, "same_as confidence (0,1] at/above which an alias joins the canonical view (ADR 0020)")
	auditLog := fs.String("audit-log", cfg.AuditLog, "append-only JSON-line audit file for operator writes (annotate_entity); empty = off")
	tlsCertFile := fs.String("tls-cert-file", cfg.TLSCertFile, "PEM certificate file; with --tls-key-file, serves HTTP and OTLP over TLS")
	tlsKeyFile := fs.String("tls-key-file", cfg.TLSKeyFile, "PEM private key file (pairs with --tls-cert-file)")
	tlsClientCAFile := fs.String("tls-client-ca-file", cfg.TLSClientCAFile, "PEM CA bundle; when set, requires+verifies a client certificate on OTLP ingest (mTLS, needs TLS)")
	ingestMTLSOnly := fs.Bool("ingest-mtls-only", cfg.IngestMTLSOnly, "authenticate OTLP ingest by mTLS alone (no bearer); reads still need their scoped tokens (needs --tls-client-ca-file)")
	tlsTerminatedUpstream := fs.Bool("tls-terminated-upstream", cfg.TLSTerminatedUpstream, "declare that a reverse proxy terminates TLS in front of these listeners; suppresses the no_tls exposure condition, never no_auth, and is itself published as toise_config_declaration")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}

	_ = *configPath // already consumed via configPathFromArgs; defined for --help and validation
	cfg.Listen = *listen
	cfg.OTLPListen = *otlpListen
	cfg.OTLPMaxRecvBytes = *otlpMaxRecvBytes
	cfg.DataDir = *dataDir
	cfg.MCPStdio = *mcpStdio
	cfg.RelationBufferTTL = Duration(*relationBufferTTL)
	cfg.LivenessSweepInterval = Duration(*livenessSweepInterval)
	cfg.ResurrectionGrace = Duration(*resurrectionGrace)
	cfg.RetentionMaxAge = Duration(*retentionMaxAge)
	cfg.CompactionInterval = Duration(*compactionInterval)
	cfg.SnapshotInterval = Duration(*snapshotInterval)
	cfg.Production = *production
	cfg.GraphQLIntrospection = *introspection
	cfg.Playground = *playground
	cfg.DebugUI = *debugUI
	cfg.AllowedOrigins = splitOrigins(*allowedOrigins)
	cfg.AcceptUnknownTypes = *acceptUnknownTypes
	cfg.AllowUnauthenticatedWrites = *allowUnauthWrites
	cfg.TenantAutoCreate = *tenantAutoCreate
	cfg.TenantAllowlist = splitOrigins(*tenantAllowlist)
	cfg.TenantNames = splitOrigins(*tenantNames)
	cfg.MaxTenants = *maxTenants
	cfg.TombstoneCap = *tombstoneCap
	cfg.TenantTrustMode = *tenantTrustMode
	cfg.OIDCIssuer = *oidcIssuer
	cfg.OIDCAudience = *oidcAudience
	cfg.OIDCTenantClaim = *oidcTenantClaim
	cfg.OIDCRoleClaim = *oidcRoleClaim
	cfg.BackupDir = *backupDir
	cfg.BackupInterval = Duration(*backupInterval)
	cfg.LogShipDir = *logShipDir
	cfg.LogShipInterval = Duration(*logShipInterval)
	cfg.LogShipRetention = Duration(*logShipRetention)
	cfg.LogShipBaseInterval = Duration(*logShipBaseInterval)
	cfg.IdentityThreshold = *identityThreshold
	cfg.AuditLog = *auditLog
	cfg.TLSCertFile = *tlsCertFile
	cfg.TLSKeyFile = *tlsKeyFile
	cfg.TLSClientCAFile = *tlsClientCAFile
	cfg.IngestMTLSOnly = *ingestMTLSOnly
	cfg.TLSTerminatedUpstream = *tlsTerminatedUpstream
	cfg.LogFormat = *logFormat
	cfg.LogLevel = *logLevel

	// The production profile is a lockdown: it wins over the individual toggles so
	// "be safe" can never be silently re-opened. For fine-grained control, set the
	// toggles without --production.
	if cfg.Production {
		for _, t := range []struct {
			name string
			on   *bool
		}{
			{"graphql_introspection", &cfg.GraphQLIntrospection},
			{"playground", &cfg.Playground},
			{"debug_ui", &cfg.DebugUI},
			{"allow_unauthenticated_writes", &cfg.AllowUnauthenticatedWrites},
		} {
			if *t.on {
				cfg.ProductionOverrides = append(cfg.ProductionOverrides, t.name)
				*t.on = false
			}
		}
	}
	return cfg, nil
}

// SlogLevel maps the configured log level to a slog.Level. Unknown values fall
// back to Info.
func (c Config) SlogLevel() slog.Level {
	switch strings.ToLower(c.LogLevel) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// NewLogHandler builds the slog handler for the configured format and level,
// writing to w. An unknown format falls back to text.
func (c Config) NewLogHandler(w io.Writer) slog.Handler {
	opts := &slog.HandlerOptions{Level: c.SlogLevel()}
	if strings.EqualFold(c.LogFormat, "json") {
		return slog.NewJSONHandler(w, opts)
	}
	return slog.NewTextHandler(w, opts)
}

// configPathFromArgs pre-scans args for the --config flag, so the file can be
// loaded before the full flag set is parsed (the file underlays the flags). It
// accepts -config/--config with the value attached (=) or as the next argument.
func configPathFromArgs(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-config" || a == "--config":
			if i+1 < len(args) {
				return args[i+1], true
			}
		case strings.HasPrefix(a, "-config="):
			return strings.TrimPrefix(a, "-config="), true
		case strings.HasPrefix(a, "--config="):
			return strings.TrimPrefix(a, "--config="), true
		}
	}
	return "", false
}
