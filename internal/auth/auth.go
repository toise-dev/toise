// Package auth provides optional bearer-token authentication for Toise's data
// surfaces — the HTTP query surfaces (GraphQL, MCP, debug UI) and the OTLP/gRPC
// ingest. It is off when no tokens are configured, preserving the phase-1
// trusted-network default (ADR 0014 → ADR 0024). Tokens are secrets and are
// sourced from the environment only (ADR 0023).
//
// Tokens carry a role: a full token (auth_tokens) works on both surfaces, a
// read-only token (read_tokens) only on the HTTP query surfaces, an ingest-only
// token (ingest_tokens) only on OTLP ingest — least privilege for a producer
// that should never read, or a dashboard that should never write (0.7.0).
//
// A delegating token may additionally name the user it acts for with the
// Toise-On-Behalf-Of header, for a portal relay that holds one static bearer
// for many people. The header is honored only for such a token and refused
// everywhere else, so an ordinary bearer can never forge an author.
//
// Ingest and read auth are decoupled (#262): in ingest-mTLS-only mode the OTLP
// surface is authenticated by mutual TLS and requires no bearer, while the read
// surfaces (GraphQL, MCP) still require their per-client scoped tokens or OIDC.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/toise-dev/toise/internal/tenant"
)

// OnBehalfOfHeader names the request header a delegating token uses to name the
// user it acts for.
const OnBehalfOfHeader = "Toise-On-Behalf-Of"

const maxOnBehalfOfBytes = 256

// ctxKey is the private type for context values this package sets.
type ctxKey int

const (
	writableKey ctxKey = iota
	// resolvedTenantKey carries the tenant the auth layer resolved for this
	// request when it is not the client header — set by the middleware for an
	// OIDC identity (the tenant comes from a verified claim). EffectiveTenantHTTP
	// reads it so the tenant router routes to the claim's tenant.
	resolvedTenantKey
	principalKey
	onBehalfOfKey
)

// OIDCVerifier verifies an OIDC/JWT bearer on the read surfaces and returns the
// tenant and role ("full"/"read"/"ingest") it grants. It is a narrow interface
// so this package need not depend on internal/oidc (or its go-oidc transitive
// deps). nil disables OIDC.
type OIDCVerifier interface {
	Verify(ctx context.Context, rawToken string) (tenant, role, subject string, ok bool)
}

// WithWritable records the write decision for ctx. A transport without an HTTP
// middleware (the MCP server on stdio, wired locally) must record a decision
// itself; without it CanWrite refuses every write on that transport.
func WithWritable(ctx context.Context, writable bool) context.Context {
	return context.WithValue(ctx, writableKey, writable)
}

// WithPrincipal records the authenticated principal for ctx.
func WithPrincipal(ctx context.Context, principal string) context.Context {
	return context.WithValue(ctx, principalKey, principal)
}

// Principal returns the principal recorded in ctx, or "" if none was.
func Principal(ctx context.Context) string {
	v, _ := ctx.Value(principalKey).(string)
	return v
}

// WithOnBehalfOf records the user a delegating token named as the author.
func WithOnBehalfOf(ctx context.Context, user string) context.Context {
	return context.WithValue(ctx, onBehalfOfKey, user)
}

// OnBehalfOf returns the user a delegating token named, or "" if none was.
func OnBehalfOf(ctx context.Context) string {
	v, _ := ctx.Value(onBehalfOfKey).(string)
	return v
}

// Author returns the identity a write should be attributed to: the delegated
// user when one was accepted, else the authenticated principal.
func Author(ctx context.Context) string {
	if user := OnBehalfOf(ctx); user != "" {
		return user
	}
	return Principal(ctx)
}

// CanWrite reports whether the caller in ctx may perform a write (e.g. annotate
// an entity). Writes require a full or tenant-scoped token; a read-only token
// cannot. It fails closed: writing requires an explicit recorded decision, and
// a context with no decision refuses — the middleware (or the transport wiring)
// is what records it.
func CanWrite(ctx context.Context) bool {
	v, ok := ctx.Value(writableKey).(bool)
	return ok && v
}

// surface is the data surface a token is being checked against.
type surface int

const (
	surfaceRead   surface = iota // the HTTP query surfaces (GraphQL, MCP, debug UI)
	surfaceIngest                // OTLP/gRPC ingest
)

// scopedSets holds the tenant-scoped token maps. It is immutable once
// published: ReloadScopedTokens and WithScopedRoleTokens build a fresh value
// and atomically swap it, so a request never observes a mix of old and new
// maps. The maps are never mutated in place.
type scopedSets struct {
	full   map[string][][]byte // tenant id -> full-role tokens (both surfaces) valid only for that tenant
	read   map[string][][]byte // tenant id -> read-only tokens, that tenant's read surfaces only (per-tenant RBAC)
	ingest map[string][][]byte // tenant id -> ingest-only tokens, that tenant's ingest only (per-tenant RBAC)
}

// emptyScopedSets is the shared stand-in for an unset pointer so the zero-value
// Authenticator behaves as having no scoped tokens. Never mutated.
var emptyScopedSets scopedSets

// Authenticator validates bearer tokens and authorizes them per tenant and per
// surface. Global tokens are valid for every tenant; a tenant-scoped token is
// authorized only for its own tenant (#104). Role-restricted global tokens are
// valid on one surface only. The zero/empty value is disabled (everything
// passes), so callers can wire it unconditionally.
type Authenticator struct {
	tokens       [][]byte // global, both surfaces, every tenant
	readTokens   [][]byte // global, read surface only
	ingestTokens [][]byte // global, ingest surface only
	// delegating holds the hashes of tokens whose bearer may name the user it
	// acts for via the Toise-On-Behalf-Of header. It grants no access by
	// itself; the bearer must also be a valid token for the surface.
	delegating [][]byte
	// sets holds the three tenant-scoped maps behind an atomic pointer so they
	// can be replaced wholesale at runtime (ReloadScopedTokens) without a
	// request ever seeing half of the swap. loadSets never returns nil.
	sets atomic.Pointer[scopedSets]
	// onFailure is optional, observed on every rejected authentication.
	onFailure func()
	// deriveOnly is the ADR 0028 anti-spoofing mode: when set, a tenant-scoped
	// token's tenant is derived from its binding and the client-supplied
	// X-Scope-OrgID / tenant.id is ignored. Off by default (trust-header).
	deriveOnly bool
	// oidc, when set, verifies an OIDC/JWT bearer on the read surfaces as a second
	// path after the static tokens (ADR 0028). nil = OIDC off.
	oidc OIDCVerifier
	// oidcDeclared records that the operator configured OIDC, which is NOT the
	// same fact as oidc being set and not a duplicate of it: the verifier is
	// built by a network discovery against the issuer, so there is a window
	// where OIDC is required and no verifier exists yet. Enabled() answers "is a
	// credential required", which is the declaration; the verifier answers "can
	// one be checked here".
	//
	// The distinction is load-bearing. A transport that serves no read surface
	// must not pay for that discovery, yet still has to know a credential is
	// expected: the stdio server is wired before it, and reading the verifier
	// there made it decide that nothing authenticated and grant writes on an
	// OIDC-only deployment.
	oidcDeclared bool
	// ingestMTLSOnly decouples ingest auth from read auth (#262): when set, the
	// OTLP ingest surface is authenticated by mutual TLS at the transport, so the
	// gRPC interceptors neither require nor consult a bearer on ingest — while the
	// HTTP read surfaces still require their scoped tokens / OIDC. The operator
	// asserts the ingest listener runs RequireAndVerifyClientCert (cmd validates
	// mTLS is actually configured before enabling this).
	ingestMTLSOnly bool
	// tenantExempt names paths that authenticate but are not bound to one
	// tenant, so the per-tenant authorization is skipped for them. See
	// SetTenantExemptPaths.
	tenantExempt map[string]bool
	// unauthenticatedWrites decides whether a NON-AUTHENTICATED caller may
	// write — what the middleware records when authentication is off. False by
	// default (the zero value), the safe default for a struct whose zero value
	// must be the safest.
	unauthenticatedWrites bool
}

// loadSets returns the currently published scopedSets. It never returns nil:
// an unset pointer yields the shared empty value, so the zero-value
// Authenticator works without special cases.
func (a *Authenticator) loadSets() *scopedSets {
	if s := a.sets.Load(); s != nil {
		return s
	}
	return &emptyScopedSets
}

// SetTenantExemptPaths names HTTP paths that require a valid read token but do
// NOT target one tenant. The scrape surface is the only one: it is not routed to
// a tenant, it is FILTERED to what the caller's token may see (MetricsScope).
//
// Without this, a tenant-scoped token is refused there with 403 — the middleware
// resolves the request's tenant, finds the default one because the path carries
// none, and rejects the token for a tenant it never asked about. Set before
// serving; not synchronized against concurrent use.
func (a *Authenticator) SetTenantExemptPaths(paths map[string]bool) { a.tenantExempt = paths }

// SetDelegatingTokens marks tokens whose bearer may name the user it acts for
// via the Toise-On-Behalf-Of header. A delegating token grants no access by
// itself: when auth is on it must also be configured as a full, read, or
// tenant-scoped token, and the header is refused for every other bearer; when
// auth is off it alone proves the delegation and grants nothing else — except
// that a call carrying a valid delegation header may write, since it names a
// person. Returns a for chaining; set before serving, like SetOIDC.
func (a *Authenticator) SetDelegatingTokens(tokens []string) *Authenticator {
	a.delegating = toBytes(tokens)
	return a
}

// SetOIDC attaches an OIDC verifier for the read surfaces (ADR 0028); returns a
// for chaining. nil (the default) leaves OIDC off. Set before serving.
func (a *Authenticator) SetOIDC(v OIDCVerifier) *Authenticator {
	a.oidc = v
	// Setting the verifier sets the declaration with it, in both directions, so
	// the pair cannot hold the contradictory state "declared, never verifiable"
	// — which would refuse every bearer OIDC was meant to accept. An earlier
	// shape only ever declared, and claimed in this comment that the two could
	// not contradict each other, while SetOIDC(nil) left the declaration
	// standing: a guarantee asserted in prose and not in the code.
	a.oidcDeclared = v != nil
	return a
}

// SetOIDCDeclared records that OIDC is configured, before the verifier exists.
// Call it as soon as the configuration is known and SetOIDC once discovery has
// produced a verifier. Returns a for chaining; set before serving.
func (a *Authenticator) SetOIDCDeclared(v bool) *Authenticator {
	a.oidcDeclared = v
	return a
}

// SetTenantTrustMode switches the ADR 0028 anti-spoofing derivation on
// (derive-only) or off (trust-header, the default). Set before serving; it is
// not synchronized against concurrent use.
func (a *Authenticator) SetTenantTrustMode(deriveOnly bool) { a.deriveOnly = deriveOnly }

// SetIngestMTLSOnly decouples the ingest surface's auth from the read surface
// (#262): with v true, OTLP ingest is authenticated by mutual TLS and the gRPC
// path does not require a bearer, while GraphQL/MCP still require their scoped
// tokens. Returns a for chaining; set before serving.
func (a *Authenticator) SetIngestMTLSOnly(v bool) *Authenticator { a.ingestMTLSOnly = v; return a }

// SetUnauthenticatedWrites sets whether a caller may write when authentication
// is off (no tokens configured) — the decision the middleware records in that
// case. Returns a for chaining; set before serving; it is not synchronized
// against concurrent use, like the other setters.
func (a *Authenticator) SetUnauthenticatedWrites(v bool) *Authenticator {
	a.unauthenticatedWrites = v
	return a
}

// UnauthenticatedWritesAllowed reports whether a caller carrying no credential
// may write: the opt-in, and only while nothing authenticates. Once any token
// or OIDC is configured the operator has asked for writes to carry a
// credential, and the opt-in grants nothing.
//
// It is exported because a transport without the HTTP middleware has to take
// the same decision — the stdio MCP server — and asking here keeps one source
// for it. A predicate rebuilt over the configuration would be a second
// enumeration to keep in step by hand, and the two drifting apart is the shape
// of the hole this gate closes.
func (a *Authenticator) UnauthenticatedWritesAllowed() bool {
	return a.unauthenticatedWrites && !a.Enabled()
}

// TenantForBearer returns the single tenant a scoped bearer is bound to, and
// true, when the token is a per-client tenant-scoped token. A global (operator)
// token, an unknown token, or one bound to multiple tenants returns ("", false)
// — those keep header-based tenant selection even in derive-only mode.
func (a *Authenticator) TenantForBearer(h string) (string, bool) {
	return a.tenantForBearer(h, a.loadSets())
}

func (a *Authenticator) tenantForBearer(h string, m *scopedSets) (string, bool) {
	t := bearer(h)
	if t == "" {
		return "", false
	}
	got := hashToken(t)
	if matchAny(got, a.tokens) || matchAny(got, a.readTokens) || matchAny(got, a.ingestTokens) {
		return "", false // a global/operator token is never derived
	}
	// A scoped token of any role (full/read/ingest) derives its tenant; collect
	// the distinct tenants it is bound to and derive only when there is exactly one.
	seen := map[string]struct{}{}
	for _, mm := range []map[string][][]byte{m.full, m.read, m.ingest} {
		for tid, toks := range mm {
			if matchAny(got, toks) {
				seen[tid] = struct{}{}
			}
		}
	}
	if len(seen) == 1 {
		for tid := range seen {
			return tid, true
		}
	}
	return "", false // unknown, or ambiguous (bound to several tenants)
}

// TenantForBearerGRPC is TenantForBearer for the gRPC ingest metadata.
func (a *Authenticator) TenantForBearerGRPC(ctx context.Context) (string, bool) {
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) == 0 {
		return "", false
	}
	return a.TenantForBearer(vals[0])
}

// EffectiveTenantHTTP resolves the tenant an HTTP request targets, honoring the
// trust mode. An OIDC identity's tenant (resolved by the middleware from a
// verified claim) takes precedence; then, in derive-only, a scoped token's tenant
// is derived from its binding (the client X-Scope-OrgID is ignored); otherwise it
// falls back to the header. ok mirrors tenant.FromHTTP (false = invalid header).
func (a *Authenticator) EffectiveTenantHTTP(r *http.Request) (string, bool) {
	return a.effectiveTenantHTTP(r, a.loadSets())
}

func (a *Authenticator) effectiveTenantHTTP(r *http.Request, m *scopedSets) (string, bool) {
	if id, ok := r.Context().Value(resolvedTenantKey).(string); ok && id != "" {
		return id, true
	}
	if a.deriveOnly && a.enabledWith(m) {
		if id, ok := a.tenantForBearer(r.Header.Get("Authorization"), m); ok {
			return id, true
		}
	}
	return tenant.FromHTTP(r)
}

// MetricsScope reports which tenants' series a caller may read on the scrape
// surface: all is true for a global token (and when auth is disabled, the
// trusted-network default), otherwise the single tenant the bearer is bound to.
//
// It fails CLOSED. A bearer that is neither global nor bound to exactly one
// tenant gets the empty tenant, which matches no series, because the middleware
// has already authenticated the request before this runs: reaching here without
// a resolvable scope means a token bound to several tenants, and handing that
// caller every tenant's series is the exact disclosure this exists to prevent.
//
// The scrape surface needs its own resolver rather than EffectiveTenantHTTP:
// that one falls back to the client-supplied header, which decides nothing here
// — a caller must not widen its own scope by naming a tenant.
func (a *Authenticator) MetricsScope(r *http.Request) (tenantID string, all bool) {
	m := a.loadSets()
	if !a.enabledWith(m) {
		return "", true
	}
	if id, ok := r.Context().Value(resolvedTenantKey).(string); ok && id != "" {
		return id, false // a verified OIDC claim is always one tenant
	}
	h := r.Header.Get("Authorization")
	t := bearer(h)
	if t == "" {
		return "", false
	}
	if got := hashToken(t); matchAny(got, a.tokens) || matchAny(got, a.readTokens) {
		return "", true
	}
	if id, ok := a.tenantForBearer(h, m); ok {
		return id, false
	}
	return "", false
}

// EffectiveTenantGRPC resolves the ingest tenant from the gRPC metadata, honoring
// the trust mode. In derive-only a scoped token's tenant is derived and locked
// — the caller MUST then ignore any per-ResourceLogs tenant.id override, else
// that override is a spoofing channel. locked is false in trust-header mode or
// for a global token; ok mirrors tenant.FromGRPC.
func (a *Authenticator) EffectiveTenantGRPC(ctx context.Context) (id string, locked, ok bool) {
	m := a.loadSets()
	if a.deriveOnly && a.enabledWith(m) {
		if t, found := a.tenantForBearerGRPC(ctx, m); found {
			return t, true, true
		}
	}
	id, ok = tenant.FromGRPC(ctx)
	return id, false, ok
}

func (a *Authenticator) tenantForBearerGRPC(ctx context.Context, m *scopedSets) (string, bool) {
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) == 0 {
		return "", false
	}
	return a.tenantForBearer(vals[0], m)
}

// OnFailure registers fn to run on every rejected authentication, HTTP or
// gRPC — the hook a metrics counter hangs off (#113). Set it before serving;
// it is not synchronized against concurrent use.
func (a *Authenticator) OnFailure(fn func()) { a.onFailure = fn }

func (a *Authenticator) failed() {
	if a.onFailure != nil {
		a.onFailure()
	}
}

// New builds an Authenticator accepting the given global, full-role tokens.
func New(tokens []string) *Authenticator {
	return NewWithTenantTokens(tokens, nil)
}

// NewWithTenantTokens builds an Authenticator with global full-role tokens plus
// tenant-scoped tokens. A scoped token authenticates, but is authorized only for
// its tenant (#104).
func NewWithTenantTokens(global []string, scoped map[string][]string) *Authenticator {
	return NewWithRoles(global, nil, nil, scoped)
}

// NewWithRoles builds an Authenticator with full-role global tokens (both), plus
// read-only and ingest-only global tokens, plus full-role tenant-scoped tokens.
// Blank tokens are ignored; with none left, the Authenticator is disabled.
func NewWithRoles(both, readOnly, ingestOnly []string, scoped map[string][]string) *Authenticator {
	a := &Authenticator{}
	a.tokens = toBytes(both)
	a.readTokens = toBytes(readOnly)
	a.ingestTokens = toBytes(ingestOnly)
	a.sets.Store(&scopedSets{full: hashScopedMap(scoped)})
	return a
}

// WithScopedRoleTokens adds per-tenant role-scoped tokens — read-only and
// ingest-only — authorized only for their tenant and matching surface
// (per-tenant RBAC, ADR 0028). Full-role tenant tokens stay in place. Returns a
// for chaining; call before serving.
func (a *Authenticator) WithScopedRoleTokens(read, ingest map[string][]string) *Authenticator {
	prev := a.loadSets()
	a.sets.Store(&scopedSets{
		full:   prev.full,
		read:   hashScopedMap(read),
		ingest: hashScopedMap(ingest),
	})
	return a
}

// ReloadScopedTokens replaces all three tenant-scoped token maps atomically, so
// a request in flight never sees a mix of the old and new maps. It is safe for
// concurrent use with serving requests. The swap must not change whether auth
// is enabled — turning authentication on or off under live traffic is a restart
// decision, not a reload — so when enabled-ness would differ nothing changes
// and an error is returned.
func (a *Authenticator) ReloadScopedTokens(full, read, ingest map[string][]string) error {
	next := &scopedSets{
		full:   hashScopedMap(full),
		read:   hashScopedMap(read),
		ingest: hashScopedMap(ingest),
	}
	if a.enabledWith(a.loadSets()) != a.enabledWith(next) {
		return errReloadTogglesAuth
	}
	a.sets.Store(next)
	return nil
}

var errReloadTogglesAuth = errors.New("token reload would turn authentication on or off: restart required")

// hashScopedMap hashes a tenant -> tokens map into tenant -> token hashes,
// dropping blanks. Returns nil when nothing is left (so Enabled stays accurate).
func hashScopedMap(m map[string][]string) map[string][][]byte {
	var out map[string][][]byte
	for tenantID, toks := range m {
		for _, t := range toks {
			if t = strings.TrimSpace(t); t == "" {
				continue
			}
			if out == nil {
				out = make(map[string][][]byte)
			}
			out[tenantID] = append(out[tenantID], hashToken(t))
		}
	}
	return out
}

// scopedRoleSet returns the role-scoped token map that grants surface s — read
// tokens for the read surface, ingest tokens for ingest. Full scoped tokens
// (m.full) grant both surfaces and are checked separately.
func scopedRoleSet(s surface, m *scopedSets) map[string][][]byte {
	if s == surfaceIngest {
		return m.ingest
	}
	return m.read
}

func toBytes(toks []string) [][]byte {
	var out [][]byte
	for _, t := range toks {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, hashToken(t))
		}
	}
	return out
}

// hashToken returns the SHA-256 of a token. Configured tokens are stored as
// hashes, never plaintext (ADR 0028): a heap dump never yields a usable token,
// and each request hashes the presented bearer and matches in constant time.
// SHA-256 (unsalted) fits high-entropy random tokens — unlike a low-entropy
// password there is no precomputation advantage to defend against.
func hashToken(t string) []byte {
	sum := sha256.Sum256([]byte(t))
	return sum[:]
}

// tokenPrincipal derives a stable, non-reversible principal label for a static
// bearer: the first 8 lowercase hex chars of its hash.
func tokenPrincipal(h string) string {
	return "token:" + hex.EncodeToString(hashToken(bearer(h))[:4])
}

// reservedPrincipal reports whether v collides with a value the auth layer
// itself may record as a principal — every literal given to WithPrincipal in
// the code base: tokenPrincipal's "token:" prefix, "oidc"/"oidc:<subject>",
// "unauthenticated", and "local" (set by cmd/toise-server). A future principal
// kind must be added here.
func reservedPrincipal(v string) bool {
	return strings.HasPrefix(v, "token:") || strings.HasPrefix(v, "oidc:") ||
		v == "oidc" || v == "unauthenticated" || v == "local"
}

// enabledWith reports whether the configuration represented by m — together
// with the global token sets and the OIDC state — requires a credential.
func (a *Authenticator) enabledWith(m *scopedSets) bool {
	return len(a.tokens) > 0 || len(a.readTokens) > 0 || len(a.ingestTokens) > 0 ||
		len(m.full) > 0 || len(m.read) > 0 || len(m.ingest) > 0 ||
		a.oidc != nil || a.oidcDeclared
}

// Enabled reports whether any token or OIDC is configured (i.e. auth is
// enforced). An OIDC-only deployment (no static tokens) still enforces auth —
// from the moment it is DECLARED, not from the moment its verifier is built, so
// a caller that asks before discovery is not told that nothing authenticates.
func (a *Authenticator) Enabled() bool {
	return a.enabledWith(a.loadSets())
}

// matchAny reports, in constant time per candidate, whether token equals any of
// the set (no early return, so timing does not leak which matched).
func matchAny(token []byte, set [][]byte) bool {
	ok := false
	for _, want := range set {
		if subtle.ConstantTimeCompare(token, want) == 1 {
			ok = true
		}
	}
	return ok
}

// roleSet returns the global role-restricted set for the surface.
func (a *Authenticator) roleSet(s surface) [][]byte {
	if s == surfaceIngest {
		return a.ingestTokens
	}
	return a.readTokens
}

// valid reports whether token is accepted on the surface (authentication only):
// a full token, or a role token matching the surface, or any tenant-scoped
// token. Per-tenant authorization is allowedForTenant.
func (a *Authenticator) valid(token string, s surface, m *scopedSets) bool {
	got := hashToken(token)
	full := matchAny(got, a.tokens)
	role := matchAny(got, a.roleSet(s))
	scoped := false
	for _, toks := range m.full {
		if matchAny(got, toks) {
			scoped = true
		}
	}
	// A role-scoped token grants only its matching surface.
	for _, toks := range scopedRoleSet(s, m) {
		if matchAny(got, toks) {
			scoped = true
		}
	}
	return full || role || scoped
}

// allowedForTenant reports whether token may touch tenantID on the surface:
// global tokens (full, or role matching the surface) may touch every tenant; a
// full scoped token only its own; a role-scoped token only its own and only on
// the matching surface (per-tenant RBAC, ADR 0028).
func (a *Authenticator) allowedForTenant(token, tenantID string, s surface, m *scopedSets) bool {
	got := hashToken(token)
	full := matchAny(got, a.tokens)
	role := matchAny(got, a.roleSet(s))
	scoped := matchAny(got, m.full[tenantID]) || matchAny(got, scopedRoleSet(s, m)[tenantID])
	return full || role || scoped
}

// bearer extracts the token from an "Authorization: Bearer <token>" header
// value, or "" if the header is not a bearer.
func bearer(h string) string {
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

func (a *Authenticator) validHeader(h string, s surface, m *scopedSets) bool {
	t := bearer(h)
	return t != "" && a.valid(t, s, m)
}

func (a *Authenticator) headerAllowedForTenant(h, tenantID string, s surface, m *scopedSets) bool {
	t := bearer(h)
	return t != "" && a.allowedForTenant(t, tenantID, s, m)
}

// canWriteHeader reports whether the bearer is a write-capable token: a full
// global token or any tenant-scoped token. Read-only tokens are not.
func (a *Authenticator) canWriteHeader(h string, m *scopedSets) bool {
	t := bearer(h)
	if t == "" {
		return false
	}
	got := hashToken(t)
	if matchAny(got, a.tokens) {
		return true
	}
	for _, toks := range m.full {
		if matchAny(got, toks) {
			return true
		}
	}
	return false
}

// validateOnBehalfOf enforces the shape of a Toise-On-Behalf-Of value: 1 to
// maxOnBehalfOfBytes bytes, valid UTF-8, no control characters, no comma, no
// leading or trailing whitespace (a whitespace-only value included — it is
// never trimmed silently), and no collision with a reserved authentication
// principal.
func validateOnBehalfOf(v string) error {
	if len(v) < 1 || len(v) > maxOnBehalfOfBytes {
		return errors.New("Toise-On-Behalf-Of must be 1 to 256 bytes")
	}
	if !utf8.ValidString(v) {
		return errors.New("Toise-On-Behalf-Of must be valid UTF-8")
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return errors.New("Toise-On-Behalf-Of must not contain control characters")
		}
	}
	// HTTP may fold repeated headers into a single "a, b" value; a comma can
	// never be a legitimate part of a single delegated user.
	if strings.Contains(v, ",") {
		return errors.New("Toise-On-Behalf-Of must not contain a comma")
	}
	first, _ := utf8.DecodeRuneInString(v)
	last, _ := utf8.DecodeLastRuneInString(v)
	if unicode.IsSpace(first) || unicode.IsSpace(last) {
		return errors.New("Toise-On-Behalf-Of must not start or end with whitespace")
	}
	if reservedPrincipal(v) {
		return errors.New("Toise-On-Behalf-Of must not collide with an authentication principal")
	}
	return nil
}

// AllowedForTenantGRPC reports whether the bearer carried in ctx's gRPC metadata
// may ingest into tenantID. With auth disabled it always allows. The ingest
// receiver calls it per resolved tenant — including the per-ResourceLogs
// tenant.id override an interceptor cannot see (#104).
func (a *Authenticator) AllowedForTenantGRPC(ctx context.Context, tenantID string) bool {
	if a.ingestMTLSOnly {
		return true // ingest is gated by mutual TLS, not a per-tenant bearer (#262)
	}
	m := a.loadSets()
	if !a.enabledWith(m) {
		return true
	}
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) == 0 {
		return false
	}
	return a.headerAllowedForTenant(vals[0], tenantID, surfaceIngest, m)
}

// HTTPMiddleware wraps next, requiring a valid read-surface bearer token on every
// request whose path is not in public. When auth is disabled it is a
// pass-through.
func (a *Authenticator) HTTPMiddleware(public map[string]bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if !a.Enabled() {
			writable := a.UnauthenticatedWritesAllowed()
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// With no credential configured, only a delegating bearer proves
				// the proxy-injected delegation; anything else would let anyone
				// forge an author.
				user, code, err := a.delegation(r.Header)
				if err != nil {
					if code == http.StatusForbidden {
						a.failed()
					}
					http.Error(w, err.Error(), code)
					return
				}
				if user != "" {
					ctx := WithWritable(r.Context(), true)
					ctx = WithPrincipal(ctx, "unauthenticated")
					ctx = WithOnBehalfOf(ctx, user)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
				ctx := WithWritable(r.Context(), writable)
				ctx = WithPrincipal(ctx, "unauthenticated")
				next.ServeHTTP(w, r.WithContext(ctx))
			})
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if public[r.URL.Path] {
				next.ServeHTTP(w, r)
				return
			}
			m := a.loadSets()
			h := r.Header.Get("Authorization")
			if a.validHeader(h, surfaceRead, m) {
				// Static token authenticated for reads; now authorize it for the
				// request's EFFECTIVE tenant — in derive-only that is the scoped
				// token's own tenant (so a scoped token is always allowed for it),
				// not the client header. An invalid tenant header passes through —
				// the tenant router rejects it with a 400 and better context.
				if id, ok := a.effectiveTenantHTTP(r, m); ok && !a.tenantExempt[r.URL.Path] && !a.allowedForTenant(bearer(h), id, surfaceRead, m) {
					a.failed()
					http.Error(w, "token not authorized for this tenant", http.StatusForbidden)
					return
				}
				// Tag the request so write handlers (annotate) can reject a
				// read-only token: full/scoped tokens may write, read-only cannot.
				ctx := WithWritable(r.Context(), a.canWriteHeader(h, m))
				ctx = WithPrincipal(ctx, tokenPrincipal(h))
				// Pin the tenant this snapshot authorized, so routing cannot
				// re-derive it from a newer one: a token removed by a reload in
				// between would otherwise fall back to the client header.
				if a.deriveOnly {
					if id, found := a.tenantForBearer(h, m); found {
						ctx = context.WithValue(ctx, resolvedTenantKey, id)
					}
				}
				// The header is honored only for a delegating token; for any
				// other bearer it is refused, never silently dropped — a relay
				// that believes it delegated would otherwise record the wrong
				// author.
				user, code, err := a.delegation(r.Header)
				if err != nil {
					if code == http.StatusForbidden {
						a.failed()
					}
					http.Error(w, err.Error(), code)
					return
				}
				if user != "" {
					ctx = WithOnBehalfOf(ctx, user)
				}
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			// Second path: a verified OIDC/JWT bearer authenticates with a
			// claim-derived tenant and role (ADR 0028). The tenant comes from the
			// claim (the client X-Scope-OrgID is ignored), flowed to the router via
			// resolvedTenantKey. An ingest-only role may not read.
			if a.oidc != nil {
				if tID, role, subject, ok := a.oidc.Verify(r.Context(), bearer(h)); ok {
					if role == "ingest" {
						a.failed()
						http.Error(w, "token not authorized for this tenant", http.StatusForbidden)
						return
					}
					if len(r.Header.Values(OnBehalfOfHeader)) > 0 {
						a.failed()
						http.Error(w, "Toise-On-Behalf-Of is only accepted from a delegating token", http.StatusForbidden)
						return
					}
					ctx := context.WithValue(r.Context(), resolvedTenantKey, tID)
					ctx = WithWritable(ctx, role == "full")
					principal := "oidc"
					if subject != "" {
						principal = "oidc:" + subject
					}
					ctx = WithPrincipal(ctx, principal)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				}
			}
			a.failed()
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		})
	}
}

// delegation applies the Toise-On-Behalf-Of rules to a header set: the bearer
// must be a delegating token, the header may appear at most once, and its
// value must be well-formed. Checks run in exactly that order. It returns the
// validated on-behalf-of user, an HTTP status to reject with (0 on success),
// and the reason for the rejection.
func (a *Authenticator) delegation(h http.Header) (user string, code int, err error) {
	vals := h.Values(OnBehalfOfHeader)
	if len(vals) == 0 {
		return "", 0, nil
	}
	if !matchAny(hashToken(bearer(h.Get("Authorization"))), a.delegating) {
		return "", http.StatusForbidden, errors.New("Toise-On-Behalf-Of is only accepted from a delegating token")
	}
	if len(vals) > 1 {
		return "", http.StatusBadRequest, errors.New("Toise-On-Behalf-Of must appear at most once")
	}
	if verr := validateOnBehalfOf(vals[0]); verr != nil {
		return "", http.StatusBadRequest, verr
	}
	return vals[0], 0, nil
}

// DelegatedContext re-applies the Toise-On-Behalf-Of rules to a request
// header set outside HTTPMiddleware. It exists because the MCP SDK runs tool
// handlers on the session context, so the header of each tools/call request
// must be re-read there. The session context is derived from the initialize
// request and may still carry delegation, writability, and a principal from
// that request's token, so none of them may be inherited: the write
// credential is always recomputed from this call's Authorization header,
// never taken from the session, and an absent header clears any delegation
// left over from the session.
func (a *Authenticator) DelegatedContext(ctx context.Context, h http.Header) (context.Context, error) {
	if a.Enabled() {
		// Recompute the write credential from this call's bearer, whether
		// or not a delegation header is present: the session context may
		// carry the initialize request's writable flag and principal, and a
		// read-only credential on this call must not inherit them.
		// Per-tenant authorization is not repeated here because the MCP
		// handler is built per tenant stack and HTTPMiddleware already
		// refused, on this same POST, a token not allowed for the tenant.
		callAuth := h.Get("Authorization")
		m := a.loadSets()
		switch {
		case a.validHeader(callAuth, surfaceRead, m):
			ctx = WithWritable(ctx, a.canWriteHeader(callAuth, m))
			ctx = WithPrincipal(ctx, tokenPrincipal(callAuth))
		case a.oidc != nil:
			_, role, subject, ok := a.oidc.Verify(ctx, bearer(callAuth))
			if !ok || role == "ingest" {
				return ctx, errors.New("unauthorized")
			}
			ctx = WithWritable(ctx, role == "full")
			principal := "oidc"
			if subject != "" {
				principal = "oidc:" + subject
			}
			ctx = WithPrincipal(ctx, principal)
		default:
			return ctx, errors.New("unauthorized")
		}
	}
	if len(h.Values(OnBehalfOfHeader)) == 0 {
		ctx = WithOnBehalfOf(ctx, "")
		if !a.Enabled() {
			ctx = WithWritable(ctx, a.UnauthenticatedWritesAllowed())
			ctx = WithPrincipal(ctx, "unauthenticated")
		}
		return ctx, nil
	}
	user, _, err := a.delegation(h)
	if err != nil {
		return ctx, err
	}
	if !a.Enabled() {
		ctx = WithWritable(ctx, true)
		ctx = WithPrincipal(ctx, "unauthenticated")
	}
	return WithOnBehalfOf(ctx, user), nil
}

// UnaryInterceptor authenticates unary gRPC calls (the OTLP Export is unary).
func (a *Authenticator) UnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := a.checkContext(ctx); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// StreamInterceptor authenticates streaming gRPC calls.
func (a *Authenticator) StreamInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := a.checkContext(ss.Context()); err != nil {
			return err
		}
		return handler(srv, ss)
	}
}

// checkContext validates the ingest-surface bearer token in the gRPC metadata.
func (a *Authenticator) checkContext(ctx context.Context) error {
	if a.ingestMTLSOnly {
		// Ingest is authenticated by mutual TLS at the transport (the gRPC server
		// runs RequireAndVerifyClientCert); no bearer is required or consulted on
		// this surface, decoupled from the read surfaces' tokens (#262).
		return nil
	}
	m := a.loadSets()
	if !a.enabledWith(m) {
		return nil
	}
	md, _ := metadata.FromIncomingContext(ctx)
	vals := md.Get("authorization")
	if len(vals) == 0 || !a.validHeader(vals[0], surfaceIngest, m) {
		a.failed()
		return status.Error(codes.Unauthenticated, "missing or invalid bearer token")
	}
	return nil
}
