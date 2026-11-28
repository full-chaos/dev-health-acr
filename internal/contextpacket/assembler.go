package contextpacket

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

const (
	staleAfterSeconds        = 86_400
	defaultSnapshotRetention = 30 * 24 * time.Hour
	snapshotSaveTimeout      = time.Second
)

var ErrEvidenceScopeMismatch = errors.New("contextpacket: evidence bundle scope does not match resolved scope")

type Options struct {
	Now                                   func() time.Time
	ServiceVersion, MinimumSidecarVersion string
	SnapshotStore                         storage.PacketStore
	SnapshotRetention                     time.Duration
	Observer                              AssemblyObserver
	StoreBackend                          StoreBackend
	Tracer                                AssemblyTraceBoundary
	ActionFindings                        ActionFindingsSource
}
type Assembler struct {
	store   storage.EvidenceStore
	options Options
}

func NewAssembler(store storage.EvidenceStore, options Options) *Assembler {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.ServiceVersion == "" {
		options.ServiceVersion = "development"
	}
	if options.MinimumSidecarVersion == "" {
		options.MinimumSidecarVersion = "0.1.0"
	}
	if options.SnapshotRetention <= 0 {
		options.SnapshotRetention = defaultSnapshotRetention
	}
	return &Assembler{store: store, options: options}
}

func (a *Assembler) Assemble(ctx context.Context, principal storage.Principal, request contractsv1.ContextPacketRequest) (packet contractsv1.ContextPacket, resultErr error) {
	started := a.options.Now()
	ctx, completeTrace := a.startTrace(ctx, TraceObservation{Stage: TraceStageRequest})
	defer func() { completeTrace(operationOutcome(resultErr)) }()
	defer func() { a.observePacket(ctx, request, packet, resultErr, a.options.Now().Sub(started)) }()
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return contractsv1.ContextPacket{}, err
		}
		return a.degraded(ctx, a.basePacket(principal, request), principal, request, err)
	}
	if err := request.Validate(); err != nil {
		return contractsv1.ContextPacket{}, fmt.Errorf("validate context packet request: %w", err)
	}
	if a.store == nil {
		return contractsv1.ContextPacket{}, errors.New("contextpacket: evidence store is required")
	}
	packet = a.basePacket(principal, request)
	scope, err := a.resolveScope(ctx, principal, request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return contractsv1.ContextPacket{}, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return a.degraded(ctx, packet, principal, request, context.DeadlineExceeded)
		}
		return a.degraded(ctx, packet, principal, request, err)
	}
	scope, err = normalizeUnresolvedScope(principal, request, packet.ContextPacketID, scope)
	if err != nil {
		return contractsv1.ContextPacket{}, err
	}
	packet.ResolvedScope, packet.Repository.RepoID = scope, scope.RepoID
	bundle, err := a.contextForTask(ctx, principal, request)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return contractsv1.ContextPacket{}, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return a.degraded(ctx, packet, principal, request, context.DeadlineExceeded)
		}
		return a.degraded(ctx, packet, principal, request, err)
	}
	bundle.ResolvedScope, err = normalizeUnresolvedScope(principal, request, packet.ContextPacketID, bundle.ResolvedScope)
	if err != nil {
		return contractsv1.ContextPacket{}, err
	}
	if !sameScope(scope, bundle.ResolvedScope) {
		return a.degraded(ctx, packet, principal, request, ErrEvidenceScopeMismatch)
	}
	if bundle.QueryVersion != "" {
		packet.QueryVersion = bundle.QueryVersion
	}
	validation := validateEvidenceBundle(bundle.Evidence, bundle.Dropped)
	bundle.Evidence = validation.valid
	bundle.Watermarks = validatedEvidenceWatermarks(bundle.Watermarks, validation)
	visible, hidden := displayableEvidence(bundle.Evidence)
	bundle.Evidence = visible
	bundle.Unavailable = append(bundle.Unavailable, hidden...)
	packet.Freshness.Watermarks, packet.Coverage, packet.Warnings = sortedWatermarks(bundle.Watermarks), coverage(bundle), sortedUnique(append(warnings(bundle), roleWarnings(bundle.Evidence)...))
	actionEvidence, actionReason, actionNotes, actionCriteria := a.actionEvidence(ctx, principal, request, scope, packet.Freshness.AsOf)
	packet.Warnings = sortedUnique(append(packet.Warnings, actionNotes...))
	if len(actionNotes) > 0 {
		markActionPartial(&packet, request)
	}
	if actionReason != "" {
		packet.Warnings = sortedUnique(append(packet.Warnings, "action_items_unavailable:"+actionReason))
		markActionSourceUnavailable(&packet, request, actionReason)
	}
	bundle.Evidence = append(bundle.Evidence, actionEvidence...)
	applyEvidenceQuarantine(&packet, validation)
	a.observeEvidenceQuarantines(ctx, validation)
	rankingStarted := a.options.Now()
	rankingContext, completeRankingTrace := a.startTrace(ctx, TraceObservation{Stage: TraceStageRanking})
	ranked, quotaTruncated, laterRows, causeTiers := rankEvidence(bundle.Evidence, scope, request.Goal, request.Options.IncludeLowConfidence, request.Options.RequestedCategories, request.Options.MaxItems)
	items := requestedCategories(ranked, request.Options.RequestedCategories)
	completeRankingTrace(OperationSuccess)
	a.observeRanking(rankingContext, packet.QueryVersion, packet.RankingVersion, a.options.Now().Sub(rankingStarted))
	packet.Budget.Truncated = quotaTruncated
	if err := applyBudget(&packet, items, laterRows, causeTiers); err != nil {
		return contractsv1.ContextPacket{}, err
	}
	if err := finalizePacket(&packet, laterRows, actionCriteria); err != nil {
		return contractsv1.ContextPacket{}, err
	}
	setStatus(&packet, len(ranked))
	if err := finalizePacket(&packet, laterRows, actionCriteria); err != nil {
		return contractsv1.ContextPacket{}, err
	}
	if err := validatePacket(packet); err != nil {
		return contractsv1.ContextPacket{}, err
	}
	return a.saveSnapshot(ctx, principal, packet)
}

func (a *Assembler) basePacket(principal storage.Principal, request contractsv1.ContextPacketRequest) contractsv1.ContextPacket {
	now := a.options.Now().UTC()
	if request.Scope.AsOf != nil {
		now = request.Scope.AsOf.UTC()
	}
	return contractsv1.ContextPacket{SchemaVersion: contractsv1.ContextPacketSchema, ContextPacketID: packetID(principal, request), RequestID: request.RequestID, GeneratedAt: now, Goal: request.Goal, Repository: request.Repository, RequestedScope: request.Scope, QueryVersion: QueryVersionV1, RankingVersion: RankingVersionV1, Summary: "Evidence-backed context for the requested goal.", Items: []contractsv1.ContextPacketItem{}, RequiredChecks: []contractsv1.RequiredCheck{}, RecommendedNextSteps: []contractsv1.RecommendedStep{}, Freshness: contractsv1.Freshness{AsOf: now, StaleAfterSeconds: staleAfterSeconds, Watermarks: []contractsv1.SourceWatermark{}}, Coverage: contractsv1.Coverage{SourcesConsidered: []string{}, SourcesAvailable: []string{}, SourcesUnavailable: []contractsv1.UnavailableSource{}, DegradedReasons: []string{}}, Budget: contractsv1.PacketBudget{MaxItems: request.Options.MaxItems, MaxOutputTokens: request.Options.MaxOutputTokens, MaxSerializedBytes: request.Options.MaxSerializedBytes}, Warnings: []string{}, Compatibility: contractsv1.Compatibility{ServiceVersion: a.options.ServiceVersion, MinimumSidecarVersion: a.options.MinimumSidecarVersion, SupportedSchemaVersions: []string{contractsv1.ContextPacketSchema, contractsv1.ContextPacketItemSchema, contractsv1.EvidenceRefSchema}}}
}

func (a *Assembler) degraded(ctx context.Context, packet contractsv1.ContextPacket, principal storage.Principal, request contractsv1.ContextPacketRequest, cause error) (contractsv1.ContextPacket, error) {
	if packet.ResolvedScope.RepoID == "" {
		scope, err := unresolvedScope(principal, request, packet.ContextPacketID)
		if err != nil {
			return contractsv1.ContextPacket{}, err
		}
		packet.ResolvedScope, packet.Repository.RepoID = scope, scope.RepoID
	}
	packet.Status = contractsv1.PacketDegraded
	packet.Coverage.Partial = true
	// Classify the cause into a bounded, fixed vocabulary. The generic default
	// collapsed every distinct failure into one reason, which made a malformed
	// evidence row indistinguishable from a genuine retrieval outage and left the
	// actual culprit undiagnosable without a rebuild. Every branch below emits
	// only fixed tokens plus a catalog source ID -- never row content, SQL,
	// bindings, or credentials.
	reason := "evidence_retrieval_unavailable"
	summary := "Evidence retrieval did not complete for the requested goal."
	var rowErr *evidenceRowError
	switch {
	case errors.Is(cause, ErrEvidenceScopeMismatch):
		reason = "evidence_scope_mismatch"
	case errors.Is(cause, context.DeadlineExceeded):
		reason = "evidence_retrieval_timed_out"
	case errors.Is(cause, ErrInvalidEvidenceID):
		reason = "invalid_evidence_handle"
		summary = "Evidence was retrieved but could not be addressed for the requested goal."
	case errors.As(cause, &rowErr):
		reason = rowErr.reason()
		summary = "Evidence was retrieved but failed validation for the requested goal."
	}
	packet.Coverage.DegradedReasons, packet.Warnings, packet.Summary = []string{reason}, []string{reason}, summary
	if slices.Contains(request.Options.RequestedCategories, contractsv1.CategoryAction) {
		packet.Coverage.SourcesUnavailable = append(packet.Coverage.SourcesUnavailable, contractsv1.UnavailableSource{Source: actionCoverageSource, Reason: reason})
	}
	if err := finalizePacket(&packet, nil, nil); err != nil {
		return contractsv1.ContextPacket{}, err
	}
	if err := validatePacket(packet); err != nil {
		return contractsv1.ContextPacket{}, err
	}
	return a.saveSnapshot(ctx, principal, packet)
}

func (a *Assembler) saveSnapshot(ctx context.Context, principal storage.Principal, packet contractsv1.ContextPacket) (contractsv1.ContextPacket, error) {
	if a.options.SnapshotStore == nil {
		return packet, nil
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return packet, nil
	}
	if packet.Status == contractsv1.PacketDegraded {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			ctx = context.Background()
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, snapshotSaveTimeout)
		defer cancel()
	}
	expiresAt := a.options.Now().UTC().Add(a.options.SnapshotRetention)
	if err := a.options.SnapshotStore.SaveSnapshot(ctx, principal, packet, expiresAt); err != nil {
		return contractsv1.ContextPacket{}, fmt.Errorf("save packet snapshot: %w", err)
	}
	return packet, nil
}

func unresolvedScope(principal storage.Principal, request contractsv1.ContextPacketRequest, id string) (contractsv1.ResolvedScope, error) {
	plan, err := BuildReadPlanV1(principal, request)
	if err != nil {
		return contractsv1.ResolvedScope{}, err
	}
	return contractsv1.ResolvedScope{RepoID: "unresolved:" + id, RepoSlug: plan.RepoSlug, Branch: plan.Branch, CommitSHA: plan.CommitSHA, Resolution: contractsv1.ScopeUnresolved, FallbackReasons: []string{"scope_resolution_unavailable"}}, nil
}

func normalizeUnresolvedScope(principal storage.Principal, request contractsv1.ContextPacketRequest, packetID string, scope contractsv1.ResolvedScope) (contractsv1.ResolvedScope, error) {
	if scope.Resolution != contractsv1.ScopeUnresolved || scope.RepoID != "" {
		return scope, nil
	}
	normalized, err := unresolvedScope(principal, request, packetID)
	if err != nil {
		return contractsv1.ResolvedScope{}, err
	}
	if scope.RepoSlug != "" {
		normalized.RepoSlug = scope.RepoSlug
	}
	if len(scope.FallbackReasons) > 0 {
		normalized.FallbackReasons = scope.FallbackReasons
	}
	return normalized, nil
}
func sameScope(a, b contractsv1.ResolvedScope) bool {
	return a.RepoID == b.RepoID && a.RepoSlug == b.RepoSlug && a.Branch == b.Branch && a.CommitSHA == b.CommitSHA && a.Resolution == b.Resolution && strings.Join(a.FallbackReasons, "\000") == strings.Join(b.FallbackReasons, "\000")
}
func packetID(p storage.Principal, r contractsv1.ContextPacketRequest) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{p.OrgID, r.RequestID, r.Repository.Slug, r.Scope.Branch, r.Scope.CommitSHA}, "\000")))
	return "pkt_" + hex.EncodeToString(sum[:12])
}

// actionEvidence turns the stored findings of the repository's owning team(s)
// into recommendation evidence. Nothing is generated: with no source, no
// owner, no grant or no fired finding it returns none and the closed reason.
func (a *Assembler) actionEvidence(ctx context.Context, principal storage.Principal, request contractsv1.ContextPacketRequest, scope contractsv1.ResolvedScope, asOf time.Time) ([]contractsv1.EvidenceRef, string, []string, map[string][]string) {
	if len(request.Options.RequestedCategories) > 0 && !slices.Contains(request.Options.RequestedCategories, contractsv1.CategoryAction) {
		return nil, "", nil, nil
	}
	if a.options.ActionFindings == nil {
		return nil, ActionUnavailableNoSource, nil, nil
	}
	if request.Scope.AsOf != nil {
		return nil, ActionUnavailableHistorical, nil, nil
	}
	if scope.RepoID == "" || strings.HasPrefix(scope.RepoID, "unresolved:") {
		return nil, ActionUnavailableNoOwner, nil, nil
	}
	result, err := a.options.ActionFindings.ActionFindings(ctx, principal, scope.RepoID)
	if err != nil {
		return nil, ActionUnavailableReadFailed, nil, nil
	}
	served := []contractsv1.EvidenceRef{}
	criteria := map[string][]string{}
	findingsRead := 0
	for _, team := range result.Teams {
		findingsRead += len(team.Findings)
		if ref, ok := actionFindingEvidence(team, asOf); ok {
			served = append(served, ref)
			if stated := actionFindingCriteria(team); len(stated) > 0 {
				criteria[ref.EvidenceRefID] = stated
			}
		}
	}
	reason := ""
	if len(served) == 0 {
		reason = result.Reason
	}
	var notes []string
	if result.WithheldTeams > 0 {
		notes = append(notes, "action_items_partial:"+ActionUnavailableNoGrant+":"+strconv.Itoa(result.WithheldTeams))
	}
	if result.NotEvaluatedTeams > 0 {
		notes = append(notes, "action_items_partial:"+ActionUnavailableNotEvaluated+":"+strconv.Itoa(result.NotEvaluatedTeams))
	}
	slog.InfoContext(ctx, "context packet action findings", "teams_read", len(result.Teams), "findings_read", findingsRead, "items_served", len(served), "withheld_teams", result.WithheldTeams, "not_evaluated_teams", result.NotEvaluatedTeams, "reason", reason)
	return served, reason, notes, criteria
}

// markActionSourceUnavailable records, in the packet's own coverage, that the
// action category is not served because no stored source was read, so an
// absent category is never read as zero or complete. The packet is partial
// only when the request names the action category.
func markActionSourceUnavailable(packet *contractsv1.ContextPacket, request contractsv1.ContextPacketRequest, reason string) {
	packet.Coverage.SourcesUnavailable = append(packet.Coverage.SourcesUnavailable, contractsv1.UnavailableSource{Source: actionCoverageSource, Reason: reason})
	for _, category := range request.Options.RequestedCategories {
		if category == contractsv1.CategoryAction {
			packet.Coverage.Partial = true
		}
	}
}

// markActionPartial makes the packet partial when the request names the action
// category and some owning team's findings were withheld or never evaluated.
func markActionPartial(packet *contractsv1.ContextPacket, request contractsv1.ContextPacketRequest) {
	if slices.Contains(request.Options.RequestedCategories, contractsv1.CategoryAction) {
		packet.Coverage.Partial = true
	}
}
