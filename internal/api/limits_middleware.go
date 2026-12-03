package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/limits"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

type limitClaimContextKey struct{}

// limitClaimHolder carries a request's limit claim. The middleware closes the
// claim when the handler returns, unless the handler detached it to work that
// outlives the request (an accept-first investigation run), which then closes
// it itself at its end.
type limitClaimHolder struct {
	claim    *limits.Claim
	detached atomic.Bool
	spent    atomic.Pointer[func() int64]
}

// close closes the claim. A claim no answer charged is charged the model
// tokens its run spent, with no ceiling: the tokens are spent already.
func (h *limitClaimHolder) close() {
	var tokens int64
	if spent := h.spent.Load(); spent != nil {
		tokens = (*spent)()
	}
	if tokens <= 0 {
		h.claim.DoneClaim()
		return
	}
	_ = h.claim.CompleteWithBudget(limits.ResourceUsage{Tokens: tokens}, limits.ResourceBudget{})
}

// chargeSpentModelTokensOnClose binds spent to ctx's limit claim, so the
// claim's close charges those tokens when no answer charged it first.
func chargeSpentModelTokensOnClose(ctx context.Context, spent func() int64) {
	holder, _ := ctx.Value(limitClaimContextKey{}).(*limitClaimHolder)
	if holder == nil || holder.claim == nil {
		return
	}
	holder.spent.Store(&spent)
}

// DetachLimitClaim hands ctx's limit claim to work that outlives its
// request: the middleware no longer closes it, and the returned close (once,
// at that work's end) does. The claim stays in the request context, so the
// work charges its real usage to it before the close. Without a claim the
// close does nothing.
func DetachLimitClaim(ctx context.Context) (closeClaim func()) {
	holder, _ := ctx.Value(limitClaimContextKey{}).(*limitClaimHolder)
	if holder == nil || holder.claim == nil {
		return func() {}
	}
	holder.detached.Store(true)
	return holder.close
}

func claimOf(ctx context.Context) *limits.Claim {
	holder, _ := ctx.Value(limitClaimContextKey{}).(*limitClaimHolder)
	if holder == nil {
		return nil
	}
	return holder.claim
}

// limitSubjectOf is what principal's requests count under. For a user's
// credentials it is the owner of contextfabric.SameSubmissionOwner, the user on
// one surface: a refresh and a new Connect are new credential rows of one owner,
// so they neither take a new tracked subject nor start a new quota. A browser
// credential lives 10 minutes, so keying it on its id filled the organization's
// tracked credentials and refused its new tokens. The user id goes in as a hash:
// an accepted user id can hold what limits.Subject refuses (a space, or more
// than its length), and a refused subject is a 503. Every other principal keys on
// its subject, as the authenticator set it (a workload's binding id).
func limitSubjectOf(principal storage.Principal) limits.Subject {
	if owner, err := contextfabric.SubmissionOwnerOf(principal); err == nil && owner.UserID != "" {
		sum := sha256.Sum256([]byte(owner.UserID))
		return limits.Subject{OrgID: principal.OrgID, CredentialID: hex.EncodeToString(sum[:]), Surface: string(owner.Surface)}
	}
	return limits.Subject{OrgID: principal.OrgID, CredentialID: principal.Subject}
}

func LimitMiddleware(manager *limits.Manager, class limits.RequestClass, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if manager == nil {
			writeError(w, r, http.StatusServiceUnavailable, "upstream_unavailable", "Request controls are temporarily unavailable", true, nil)
			return
		}
		principal, ok := auth.PrincipalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "invalid_token", "Missing or invalid ACR credential", false, nil)
			return
		}
		claim, decision, err := manager.Claim(r.Context(), limitSubjectOf(principal), class)
		if err != nil {
			writeError(w, r, http.StatusServiceUnavailable, "upstream_unavailable", "Request controls are temporarily unavailable", true, nil)
			return
		}
		if !decision.Allowed || claim == nil {
			writeRateLimitError(w, r, decision.RetryAfter, limitTokenForClass(class))
			return
		}
		holder := &limitClaimHolder{claim: claim}
		defer func() {
			if !holder.detached.Load() {
				holder.close()
			}
		}()
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), limitClaimContextKey{}, holder)))
	})
}

func CompleteUsage(ctx context.Context, usage limits.ResourceUsage) error {
	return claimOf(ctx).Complete(usage)
}

// CompleteUsageWithBudget is CompleteUsage, except it evaluates usage
// against override instead of the request's RequestClass's own configured
// resource budget -- see limits.Claim.CompleteWithBudget's doc comment for
// why a route needs this rather than a new RequestClass or a change to the
// class's shared policy.
func CompleteUsageWithBudget(ctx context.Context, usage limits.ResourceUsage, override limits.ResourceBudget) error {
	return claimOf(ctx).CompleteWithBudget(usage, override)
}

// limitTokenForClass names the budget a refusal came from: the capabilities
// class has its own token so a caller can tell the discovery budget from the
// organization's request budget.
func limitTokenForClass(class limits.RequestClass) string {
	if class == limits.RequestClassCapabilities {
		return contractsv1.RateLimitCapabilitiesBudget
	}
	return contractsv1.RateLimitRequestBudget
}

func writeRateLimitError(w http.ResponseWriter, r *http.Request, retryAfter time.Duration, limit string) {
	details := map[string]any{contractsv1.RateLimitDetailsLimitKey: limit}
	if retryAfter > 0 {
		seconds := max(1, int((retryAfter+time.Second-1)/time.Second))
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		details["retry_after_seconds"] = seconds
	}
	writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Request rate limit exceeded", true, details)
}
