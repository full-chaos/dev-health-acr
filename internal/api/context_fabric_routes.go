package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/full-chaos/dev-health-acr/internal/auth"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/answerprojection"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
	"github.com/full-chaos/dev-health-acr/internal/limits"
	"github.com/full-chaos/dev-health-acr/internal/storage"
)

// ContextFabricInvestigationsPath is the consumer-neutral ACR investigation
// endpoint (CHAOS-3755). It is registered in App.Handler behind the same
// protectedRuntimeHandler auth/entitlement/scope/limits/timeout/audit
// boundary every other /api/v1/agent-context/* route uses.
const ContextFabricInvestigationsPath = "/api/v1/context-fabric/investigations"

// investigator returns the configured contextfabric.Investigator, or nil if
// the hosted runtime (or the investigator within it) is not configured.
// Handler() calls this at mux-construction time, when a.runtime may itself
// be nil (see TestDevelopmentStub_protected_routes_fail_closed_without_runtime)
// -- a direct a.runtime.Investigator field access there would panic.
func (a *App) investigator() contextfabric.Investigator {
	if a.runtime == nil {
		return nil
	}
	return a.runtime.Investigator
}

// ContextFabricInvestigationHandler returns the fully protected endpoint seam
// for the Reset 1 engine. Hosting composition supplies the investigator; API
// code does not choose a graph backend or canonical fact adapter.
func (a *App) ContextFabricInvestigationHandler(investigator contextfabric.Investigator) http.Handler {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CHAOS-12093: a browser-class credential names one well-formed
		// submission id on every create, or the create is refused here,
		// first: before the stream flag, the body, the header checks, the
		// repeat answer, the gates and admission. Every other class meets
		// the checks below in their old order.
		if principal, ok := auth.PrincipalFromContext(r.Context()); ok && browserSubmissionRequired(principal, r) {
			a.writeSubmissionRequired(w, r)
			return
		}
		// CHAOS-11911: a stream request while the stream is off is refused
		// at once, before any admission work, with no JSON fallback. Inside
		// the protected boundary like every check below: an unauthenticated
		// caller learns nothing about the deployment's flags.
		stream := wantsInvestigationEventStream(r)
		if stream && !a.config.ContextFabricEventStreamEnabled {
			a.writeInvestigationStreamUnavailable(w, r)
			return
		}
		// Accept-first create: it needs the run lease, so a deployment
		// without one refuses it here, before any admission work.
		async := wantsRespondAsync(r)
		if async && !a.runLeaseServed() {
			a.writeRespondAsyncUnavailable(w, r)
			return
		}
		// The nil check MUST live inside the handler body, after
		// protectedRuntimeHandler has already run (auth, scope, rate
		// limit) -- not as an early return from this factory that skips
		// wrapping entirely. An early-return-unwrapped 503 would let an
		// unauthenticated caller observe "investigator not configured"
		// without ever being authenticated, rate-limited, or audited
		// (CHAOS-3755 adversarial review finding H5).
		//
		// CHAOS-11912 (confirmation pass C1/C2): both readiness gates run
		// after a repeat of an admitted submission is answered (below), not
		// here. A repeat executes nothing and reads only the submission and
		// result stores, like a read by id, which neither gate decides.
		var request contextfabric.InvestigationRequest
		if err := decodeJSONBody(w, r, a.config.MaxRequestBodyBytes, &request); err != nil {
			status := http.StatusBadRequest
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			writeError(w, r, status, "invalid_request", "Context Fabric investigation request is invalid", false, invalidBodyDetails(err))
			return
		}
		request.RequestID = RequestID(r.Context())
		if err := request.Validate(); err != nil || request.Options.MaxSerializedBytes > a.config.MaxSerializedBytes {
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Context Fabric investigation request is invalid", false, schemaViolationDetails())
			return
		}
		// CHAOS-11912: a malformed submission id is a client error, refused
		// before anything is admitted.
		submissionID, submissionValid := investigationSubmissionID(r)
		if !submissionValid {
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricSubmissionIDHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Context Fabric investigation submission id is invalid", false, nil)
			return
		}
		// CHAOS-11913: the thread the submission belongs to, stored on its
		// record. Same grammar, same refusal.
		threadID, threadValid := investigationThreadID(r)
		if !threadValid {
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricThreadIDHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Context Fabric investigation thread id is invalid", false, nil)
			return
		}
		// CHAOS-11948: a thread turn is a submission (the thread is the
		// owner's submission records under one thread id), and the
		// retention header belongs to a thread turn. Both refusals are
		// explicit: a header is never silently ignored.
		retention, retentionValid := investigationThreadRetention(r)
		switch {
		case !retentionValid:
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricThreadRetentionHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Context Fabric investigation thread retention must be 0 or 30", false, nil)
			return
		case threadID != "" && submissionID == "":
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricThreadIDHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "A conversation turn needs an X-ACR-Submission-ID", false, nil)
			return
		case retention != nil && threadID == "":
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricThreadRetentionHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Context Fabric investigation thread retention needs an X-ACR-Thread-ID", false, nil)
			return
		case async && submissionID == "":
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricPreferHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Prefer: respond-async needs an X-ACR-Submission-ID", false, nil)
			return
		case async && stream:
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricPreferHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Prefer: respond-async does not take Accept: text/event-stream", false, nil)
			return
		case async && request.SynthesisMode == contractsv1.ContextFabricSynthesisModeClient:
			// The synthesis input is only in the create's own answer, which
			// an accept-first create never delivers.
			a.logSubmissionHeaderRefused(r, contractsv1.ContextFabricPreferHeader)
			writeError(w, r, http.StatusBadRequest, "invalid_request", "Prefer: respond-async does not take synthesis_mode client", false, nil)
			return
		}
		principal, ok := auth.PrincipalFromContext(r.Context())
		if !ok {
			writeError(w, r, http.StatusUnauthorized, "invalid_token", "Missing or invalid ACR credential", false, nil)
			return
		}
		// CHAOS-12092 (design §3.2): the access read ran inside this
		// request's budget; when what is left is below the minimum the
		// create is refused before admission, the repeat answer and the
		// gates: no submission row and no model attempt.
		if liveAccessBudgetExhausted(r.Context()) {
			a.writeBudgetExhausted(w, r, principal)
			return
		}
		// CHAOS-11912 (round-3 F1): a repeat of an admitted submission runs
		// nothing, so it is answered before the service-model gate, which
		// decides EXECUTION on the deployment's model.
		if submissionID != "" && a.answerSubmissionRepeat(w, r, principal, request, submissionID) {
			return
		}
		// Execution needs a configured investigator and ready data stores.
		// Both checks stay inside protectedRuntimeHandler (CHAOS-3755 H5,
		// CHAOS-6745): an unauthenticated caller must never learn that the
		// investigator is not configured or that ClickHouse is down.
		if investigator == nil {
			a.handleRuntimeUnavailable(w, r)
			return
		}
		if !a.dataStoresReady(w, r) {
			return
		}
		gatedCtx, served := a.gateServiceModel(w, r, principal, request)
		if !served {
			return
		}
		// CHAOS-11911: a stream must be able to move its write deadline, or
		// http.Server.WriteTimeout would cut it; proven before anything is
		// admitted, so a refusal here leaves no submission behind.
		if stream && !a.investigationEventStreamWritable(w, r) {
			return
		}
		// CHAOS-11912 (INV-2): a request that names a submission is admitted
		// first. A repeat of the key is answered here and never executes; an
		// admitted one runs under the result id its record reserved.
		var submission *admittedInvestigationSubmission
		reservedResultID := ""
		if submissionID != "" {
			// CHAOS-11949: with the run lease on, a streamed submission runs
			// under this replica's lease, written with the record.
			var lease *contextfabric.RunLeaseGrant
			if (stream || async) && a.runLeaseServed() {
				lease = &contextfabric.RunLeaseGrant{Holder: a.runLease.holder, ExpiresAt: a.now().Add(a.runLease.ttl), RequestID: RequestID(r.Context())}
			}
			admitted, proceed := a.admitInvestigationSubmission(w, r, principal, request, submissionID, threadID, retention, contextfabric.DeploymentModelBound(gatedCtx), lease)
			if !proceed {
				return
			}
			submission = admitted
			reservedResultID = submission.record.ReservedResultID
		} else if contextfabric.DeploymentModelBound(gatedCtx) {
			// CHAOS-11997: a create without a submission id that runs on
			// the deployment's model counts against the same shared limits,
			// under a server-minted key. Its reservation is NOT the run's:
			// reservedResultID stays "", so the answer stays unbound
			// (organization-bearer), exactly as before.
			admitted, proceed := a.admitImplicitInvestigation(w, r, principal, request)
			if !proceed {
				return
			}
			submission = admitted
		}
		// CHAOS-11911: the stream's `accepted` names the result id before the
		// run, so a stream with no submission reserves one now (the same
		// generator the engine mints with).
		if stream && reservedResultID == "" {
			reservedResultID = a.eventStream.reserveID()
		}
		// With no submission (and no stream) the reserved id is "" and the
		// context is the gated one unchanged. A named submission's
		// reservation is marked as such: its save must find the record
		// (CHAOS-11952, design §6 T2); a stream's own reservation has none.
		reservedCtx := contextfabric.WithReservedResultIDFor(gatedCtx, reservedResultID, submission != nil && !submission.implicit)
		meteredCtx, spentModelTokens := contextfabric.WithModelUsageMeter(reservedCtx)
		chargeSpentModelTokensOnClose(r.Context(), spentModelTokens)
		investigateCtx, collectedSynthesisInput := contextfabric.WithSynthesisInputCollector(meteredCtx)
		investigationStarted := a.now()
		// The latency is recorded once, when the request ends, under the
		// status of the answer it delivered; every earlier exit (a failure,
		// or a response-size gate that refuses the answer) is "error".
		deliveredStatus := "error"
		detached := false
		defer func() {
			if !detached {
				a.metrics.InvestigationLatency(r.Context(), deliveredStatus, a.now().Sub(investigationStarted))
			}
		}()
		if async {
			if !a.acceptInvestigationAsync(w, r, principal, submission) {
				return
			}
			// The run outlives this handler, which returns now. The run is
			// leased, so serveInvestigationEventStream detaches it from the
			// request the way it detaches a leased stream: the request's
			// deadline (the run limit) is kept, its cancel is not.
			// The run also takes over the request's limit claim: it charges
			// its real usage and closes the claim once at its own end, on
			// every terminal, the way a leased stream's handler does.
			detached = true
			runRequest := r.Clone(r.Context())
			logCtx := context.WithoutCancel(r.Context())
			closeClaim := DetachLimitClaim(r.Context())
			a.detachedRuns.Add(1)
			go func() {
				defer a.detachedRuns.Done()
				defer closeClaim()
				defer func() {
					if recovered := recover(); recovered != nil {
						a.logger.ErrorContext(logCtx, "request panic recovered",
							"request_id", contextfabric.SanitizeLogAttr(RequestID(logCtx)), "status", http.StatusAccepted, "failure_class", "event_stream_panic")
						a.abandonInvestigationSubmission(runRequest.WithContext(logCtx), principal, submission)
					}
				}()
				delivered := a.serveInvestigationEventStream(noViewerWriter{header: http.Header{}}, runRequest, investigator, principal, request, submission, submissionID, threadID, reservedResultID, investigateCtx, collectedSynthesisInput, true)
				a.metrics.InvestigationLatency(logCtx, delivered, a.now().Sub(investigationStarted))
			}()
			return
		}
		if stream {
			deliveredStatus = a.serveInvestigationEventStream(w, r, investigator, principal, request, submission, submissionID, threadID, reservedResultID, investigateCtx, collectedSynthesisInput, false)
			return
		}
		result, err := investigateRecovered(investigateCtx, investigator, principal, request)
		deliveredStatus = a.deliverInvestigationOutcome(w, r, principal, request, submission, result, err, collectedSynthesisInput)
	})
	return a.protectedRuntimeHandler(limits.RequestClassContext, auth.ScopeContextRead, true, false, handler)
}

// deliverInvestigationOutcome delivers one run's outcome, the same for the
// JSON response and the event stream (plan §2.7.3; CHAOS-11911): the stream
// passes a capture as w and turns what it holds into its terminal event. A
// failure abandons the submission and writes the classified error; an answer
// completes the submission (before the response, so a lost response and a
// retry of the key learn the outcome without a second execution) and goes
// through serveContextFabricInvestigationResult. It reports the delivered
// status for the latency metric.
func (a *App) deliverInvestigationOutcome(w http.ResponseWriter, r *http.Request, principal storage.Principal, request contextfabric.InvestigationRequest, submission *admittedInvestigationSubmission, result contextfabric.InvestigationResult, err error, collectedSynthesisInput func() *contractsv1.ContextFabricSynthesisInput) string {
	if err != nil {
		// The run ended without an answer: its record is final now, so a
		// retry of the key is answered submission_abandoned at once instead
		// of in_progress until the budget runs out.
		a.abandonInvestigationSubmission(r, principal, submission)
		if request.SuppliedSynthesis != nil && errors.Is(err, contextfabric.ErrSynthesisRejected) {
			a.writeSuppliedSynthesisRejection(w, r, err)
			return "error"
		}
		a.writeContextFabricError(w, r, err)
		return "error"
	}
	a.finishInvestigationSubmission(r, principal, submission, result)
	return a.serveContextFabricInvestigationResult(w, r, principal, request, result, collectedSynthesisInput)
}

// serveContextFabricInvestigationResult is the one post-processing path of a
// served investigation answer: the service and caller byte bounds, the
// bounded projection, the usage charge, the synthesis-input envelope, the
// audit line and the write. It returns the status the latency metric records:
// the result's status when the answer was written, "error" when a gate
// refused it.
func (a *App) serveContextFabricInvestigationResult(w http.ResponseWriter, r *http.Request, principal storage.Principal, request contextfabric.InvestigationRequest, answer contextfabric.InvestigationResult, collectedSynthesisInput func() *contractsv1.ContextFabricSynthesisInput) string {
	// The service ceiling is the only line past which an answer is
	// refused. The caller's own max_serialized_bytes bounds what is
	// SERVED: an answer that measures over it is delivered as the
	// bounded projection below, never refused and never oversize.
	maximumBytes := int64(a.config.MaxSerializedBytes)
	callerBytes := int64(request.Options.MaxSerializedBytes)
	answer = a.withoutDisabledRenderShapes(answer)
	wordsBound := a.investigationWordsBound(answer, callerBytes, collectedSynthesisInput())
	result, wordsTier := contextfabric.ServeVocabularyLabels(answer, wordsBound)
	itemCounts := contextFabricResultItemCounts(result)
	encoded, measuredBytes, sizeErr := marshalContextFabricResponse(result)
	if sizeErr != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Context Fabric investigation response could not be serialized", false, nil)
		return "error"
	}
	estimatedTokens := (measuredBytes + 3) / 4
	if measuredBytes > maximumBytes {
		// CHAOS-4355 response-bound follow-up: this is a legitimate
		// "the answer does not fit" outcome (a Rows-bearing result over
		// ACR_MAX_SERIALIZED_BYTES, or a caller-requested
		// options.max_serialized_bytes below what the answer needs),
		// never a server bug -- classify and disclose it exactly like
		// the CompleteUsage budget below, instead of the misleading
		// 500 "internal_error" this branch used to return with no
		// measurement at all.
		a.logContextFabricResponseBudgetExceeded(r, contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems), "bytes", measuredBytes, maximumBytes, estimatedTokens, itemCounts)
		writeError(w, r, http.StatusRequestEntityTooLarge, "budget_refusal", "Context Fabric investigation response exceeded service limits", false, map[string]any{
			"measured_bytes": measuredBytes, "max_serialized_bytes": maximumBytes,
		})
		return "error"
	}
	// CHAOS-4355 codex R2 ruling (team-lead): usage.Tokens carries the
	// REAL estimate -- accounting must stay truthful, per
	// window.org.Tokens/credential.Tokens (internal/limits/manager.go's
	// complete()), which Manager.Usage() reports back as-is. What
	// changes is the CEILING that estimate is checked against: the
	// shared RequestClassContext budget's MaxTokens is
	// a.config.MaxOutputTokens (the SAME value
	// cmd/acr-api/server_build.go advertises as
	// CapabilityLimits.MaxOutputTokens and internal/contracts/v1's
	// Context Packet/MCP wire validators cap a caller-REQUESTED budget
	// at, all sized for a text-only answer -- see
	// internal/config/config.go's defaultMaxOutputTokens doc comment
	// for why that must stay untouched). A Context Fabric investigation
	// response carries no caller-declared token budget and can
	// legitimately be a Rows-bearing result several times that size
	// while still comfortably inside ACR_MAX_SERIALIZED_BYTES -- the
	// authoritative "does this fit the wire" gate already enforced
	// above. CompleteUsageWithBudget evaluates against an override
	// budget (MaxTokens: 0, i.e. unlimited per
	// limits.ResourceBudget.allows) instead of the class's shared one,
	// without creating a new RequestClass that would fragment
	// RequestClassContext's shared rate-limit window across
	// context-packets/context-fabric/model-config -- see
	// limits.Claim.CompleteWithBudget's doc comment.
	//
	// CHAOS-4523 codex P2 finding: the SAME truthful-accounting rule
	// applies to Items. usage.Items carries the REAL total
	// (itemCounts.Total(), Paths included) -- Manager.Usage() records
	// this verbatim into the org/credential window (manager.go's
	// complete()), so charging the budgeted() subset here would
	// silently under-report every response that carries any Paths, the
	// same false-accounting defect CompleteWithBudget's own doc
	// comment warns against. What changes is the CEILING: override's
	// MaxItems is widened by itemCounts.Paths and itemCounts.WalkCohortMembers, so the gate condition
	// `total <= MaxItems+Paths` is exactly `budgeted <= MaxItems` --
	// Paths stops binding the gate without the recorded usage ever
	// diverging from what was actually served.
	var projected *contractsv1.ContextFabricAnswerProjection
	servedBytes := measuredBytes
	if measuredBytes > callerBytes {
		if collectedSynthesisInput() != nil {
			// A client synthesis turn needs its synthesis input in the
			// body, which a projection cannot carry, so the caller's
			// ceiling is a refusal here, exactly as it was.
			a.logContextFabricResponseBudgetExceeded(r, contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems), "bytes", measuredBytes, callerBytes, estimatedTokens, itemCounts)
			writeError(w, r, http.StatusRequestEntityTooLarge, "budget_refusal", "Context Fabric investigation response exceeded service limits", false, map[string]any{
				"measured_bytes": measuredBytes, "max_serialized_bytes": callerBytes,
			})
			return "error"
		}
		// The canonical document stands over the caller's bound, so the words
		// are measured on the projection, which sheds them if it must.
		labeled, _ := contextfabric.ServeVocabularyLabels(answer, 0)
		projection, projectionEncoded, projectionBytes, budget, projectedTier, fits := a.projectToCallerOption(labeled, answer, request.Options)
		wordsTier = projectedTier
		if !fits {
			a.logContextFabricResponseBudgetExceeded(r, contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems), "projection_bytes", projectionBytes, callerBytes, estimatedTokens, itemCounts)
			writeError(w, r, http.StatusRequestEntityTooLarge, "budget_refusal", "Context Fabric investigation response exceeded service limits", false, map[string]any{
				"measured_bytes": projectionBytes, "max_serialized_bytes": callerBytes,
			})
			return "error"
		}
		projected = &projection
		encoded = projectionEncoded
		servedBytes = projectionBytes
		displayArgs := answerprojection.DisplayLogArgs(result, projection, budget, false, false)
		displayArgs = append(displayArgs, "request_id", contextfabric.SanitizeLogAttr(RequestID(r.Context())), "surface", "investigation_create",
			"canonical_bytes", measuredBytes, "served_bytes", servedBytes, "caller_max_serialized_bytes", callerBytes, "hosted_max_serialized_bytes", maximumBytes)
		a.logger.InfoContext(r.Context(), "context fabric answer display", displayArgs...)
	}
	usage := limits.ResourceUsage{
		Items:  int64(itemCounts.Total()),
		Tokens: estimatedTokens,
		Bytes:  servedBytes,
	}
	override := limits.ResourceBudget{
		MaxItems: int64(contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems)) + int64(itemCounts.Paths) + int64(itemCounts.WalkCohortMembers), MaxTokens: 0, MaxBytes: int64(a.config.MaxSerializedBytes),
	}
	if err := CompleteUsageWithBudget(r.Context(), usage, override); err != nil {
		a.logContextFabricResponseBudgetExceeded(r, contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems), "items", measuredBytes, maximumBytes, estimatedTokens, itemCounts)
		writeError(w, r, http.StatusRequestEntityTooLarge, "budget_refusal", "Context Fabric investigation response exceeded service limits", false, map[string]any{
			"measured_bytes": usage.Bytes, "measured_items": usage.Items, "estimated_tokens": estimatedTokens,
			"max_items":       contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems),
			"items_breakdown": itemCounts,
		})
		return "error"
	}
	synthesisInputBytes := 0
	if bundle := collectedSynthesisInput(); bundle != nil && projected == nil {
		// The synthesis input has its own bound, so it is not part of the
		// measure above.
		var envelopeBytes int64
		encoded, envelopeBytes, sizeErr = marshalContextFabricResponse(contractsv1.ContextFabricInvestigationResponse{ContextFabricInvestigationResult: result, SynthesisInput: bundle})
		if sizeErr != nil {
			writeError(w, r, http.StatusInternalServerError, "internal_error", "Context Fabric investigation response could not be serialized", false, nil)
			return "error"
		}
		bodyLimit := int64(a.config.MaxSerializedBytes)
		if callerBytes > 0 && callerBytes < bodyLimit {
			bodyLimit = callerBytes
		}
		if envelopeBytes > bodyLimit {
			a.logContextFabricResponseBudgetExceeded(r, contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems), "synthesis_input_bytes", envelopeBytes, bodyLimit, estimatedTokens, itemCounts)
			writeError(w, r, http.StatusRequestEntityTooLarge, "budget_refusal", "Context Fabric investigation response exceeded service limits", false, map[string]any{
				"measured_bytes": envelopeBytes, "max_serialized_bytes": bodyLimit,
			})
			return "error"
		}
		synthesisInputBytes = int(envelopeBytes - measuredBytes)
	}
	a.logVocabularyLabelsShed(r, wordsTier, "investigation_create", wordsBound)
	a.logContextFabricResponseBudgetMeasured(r, contractsv1.ContextFabricPlannedItemCeiling(result, a.config.MaxItems), measuredBytes, maximumBytes, estimatedTokens, itemCounts, "synthesis_input_bytes", synthesisInputBytes, "projected", projected != nil, "served_bytes", servedBytes, "caller_max_serialized_bytes", callerBytes)
	a.recordReadAudit(r.Context(), principal, "context_fabric_investigation_completed", "context_fabric_investigation", result.ResultID, "success", map[string]any{"investigation_status": result.Status})
	// CHAOS-14389: only a fresh canonical body can carry the in-process proof;
	// a reused answer or a projection never states it.
	if projected == nil && !result.Reused && result.Status == contractsv1.ContextFabricInvestigationClarificationRequired && result.SubjectResolution.CandidateSetProvenWhole() {
		w.Header().Set(contractsv1.ContextFabricSubjectCandidatesCompleteHeader, contractsv1.ContextFabricSubjectCandidatesCompleteValue)
	}
	writeEncodedJSON(w, http.StatusOK, encoded)
	return string(result.Status)
}

// investigationWordsBound is the most the canonical answer may measure with its
// served words: the tighter of the service and caller bounds, less what the
// synthesis-input envelope adds to the body, because that body is held to the
// same bound. The envelope's cost does not depend on the words, so it is
// measured once on the answer as the engine returned it. A cost that cannot be
// measured leaves the bound as it is, and the envelope check still stands.
func (a *App) investigationWordsBound(answer contextfabric.InvestigationResult, callerBytes int64, synthesisInput *contractsv1.ContextFabricSynthesisInput) int64 {
	bound := int64(a.config.MaxSerializedBytes)
	if callerBytes > 0 && callerBytes < bound {
		bound = callerBytes
	}
	if synthesisInput == nil {
		return bound
	}
	_, bare, err := marshalContextFabricResponse(answer)
	if err != nil {
		return bound
	}
	_, enveloped, err := marshalContextFabricResponse(contractsv1.ContextFabricInvestigationResponse{ContextFabricInvestigationResult: answer, SynthesisInput: synthesisInput})
	if err != nil {
		return bound
	}
	// Never zero or below: a non-positive bound measures nothing.
	return max(1, bound-(enveloped-bare))
}

// logVocabularyLabelsShed says which tier a served document reached when it left
// words out to stay within bound. The fallback is the generic path, so an
// operator reads it here and not from a reader's report.
func (a *App) logVocabularyLabelsShed(r *http.Request, tier contractsv1.ContextFabricVocabularyLabelsTier, surface string, bound int64) {
	if !tier.Shed() {
		return
	}
	a.logger.InfoContext(r.Context(), "context fabric vocabulary labels shed",
		"request_id", contextfabric.SanitizeLogAttr(RequestID(r.Context())), "surface", surface, "tier", string(tier), "bound_bytes", contextfabric.SanitizeLogInt(bound))
}

// fitProjectionWords encodes a projection at the richest tier of its words within
// bound: the same tiers as the canonical document, so a word never costs a row
// or an answer. With no tier within bound the projection has no map, and the
// caller cuts its rows or refuses it as it would with no words.
func fitProjectionWords(projection contractsv1.ContextFabricAnswerProjection, bound int64) (fitted contractsv1.ContextFabricAnswerProjection, encoded []byte, measured int64, tier contractsv1.ContextFabricVocabularyLabelsTier, err error) {
	tier = contractsv1.ContextFabricVocabularyLabelsFull
	if projection.VocabularyLabels == nil {
		tier = contractsv1.ContextFabricVocabularyLabelsOff
	}
	encoded, measured, err = marshalContextFabricResponse(projection)
	for _, next := range [...]contractsv1.ContextFabricVocabularyLabelsTier{contractsv1.ContextFabricVocabularyLabelsStatusOnly, contractsv1.ContextFabricVocabularyLabelsNone} {
		if err != nil || measured <= bound || projection.VocabularyLabels == nil {
			break
		}
		projection, tier = answerprojection.ShedVocabularyLabels(projection, next), next
		encoded, measured, err = marshalContextFabricResponse(projection)
	}
	if tier == contractsv1.ContextFabricVocabularyLabelsStatusOnly && projection.VocabularyLabels == nil {
		tier = contractsv1.ContextFabricVocabularyLabelsNone
	}
	return projection, encoded, measured, tier, err
}

// unstampedProjection is a projection's last tier: the answer as the engine or
// the store gave it, with none of this serve's words, so the stamped source words
// cost no row and refuse no answer. It is a new projection, because Project copied
// them into the coverage summary, and ok is false when it cannot be served. A
// stored result's old evidence labels (CHAOS-12620) and raw subject text
// (CHAOS-12619) are still restated: no tier serves a raw id.
func unstampedProjection(answer contractsv1.ContextFabricInvestigationResult, budget answerprojection.Budget, fullResultOmitted bool) (projection contractsv1.ContextFabricAnswerProjection, encoded []byte, measured int64, ok bool) {
	projection = answerprojection.ShedVocabularyLabels(answerprojection.Project(contextfabric.ReaderSubjectText(contextfabric.ReaderEvidenceLabels(answer)), budget), contractsv1.ContextFabricVocabularyLabelsNone)
	if fullResultOmitted {
		answerprojection.MarkFullResultOmitted(&projection)
	}
	if projection.Validate() != nil {
		return projection, nil, 0, false
	}
	encoded, measured, err := marshalContextFabricResponse(projection)
	return projection, encoded, measured, err == nil
}

// maxProjectionShrinkSteps bounds how often projectToCallerOption halves the
// projection's count budgets while the encoded projection still overruns the
// caller's byte option. Each step at least halves every array bound, so five
// steps reach the single-element floor from the contract maximum.
const maxProjectionShrinkSteps = 8

// halvedCount halves a projection count bound, reading a non-positive bound
// as the default it stands for, and never goes below one.
func halvedCount(bound, fallback int) int {
	if bound <= 0 {
		bound = fallback
	}
	return max(1, bound/2)
}

// projectToCallerOption serves the answer an investigation produced as the
// bounded projection the MCP tool and the result-by-id route share, sized to
// the caller's max_serialized_bytes. The projection declares that the
// canonical result was left out (full_result_omitted) and carries result_id,
// which the stored-result route serves in full against the service ceiling.
//
// The projection bounds its narrative arrays by the byte option but keeps its
// other arrays at their count bounds, so a very small option can still be
// overrun; the count bounds are then halved, deterministically, until the
// encoded projection fits. fits is false only when even the floor does not.
func (a *App) projectToCallerOption(result, answer contractsv1.ContextFabricInvestigationResult, options contractsv1.ContextFabricInvestigationOptions) (projection contractsv1.ContextFabricAnswerProjection, encoded []byte, bytes int64, budget answerprojection.Budget, tier contractsv1.ContextFabricVocabularyLabelsTier, fits bool) {
	budget = answerprojection.Budget{
		MaxDrivers:         options.MaxDrivers,
		MaxCohortMembers:   options.MaxCohortMembers,
		MaxEvidenceRefs:    options.MaxEvidenceRefs,
		MaxSerializedBytes: options.MaxSerializedBytes,
	}
	for step := 0; ; step++ {
		projection = answerprojection.Project(result, budget)
		answerprojection.MarkFullResultOmitted(&projection)
		if projection.Validate() != nil {
			return projection, nil, 0, budget, tier, false
		}
		// A word never costs a row: the words shed before the counts do.
		var err error
		projection, encoded, bytes, tier, err = fitProjectionWords(projection, int64(options.MaxSerializedBytes))
		if err != nil {
			return projection, nil, 0, budget, tier, false
		}
		if bytes > int64(options.MaxSerializedBytes) {
			if unstamped, unstampedEncoded, unstampedBytes, ok := unstampedProjection(answer, budget, true); ok && unstampedBytes <= int64(options.MaxSerializedBytes) {
				return unstamped, unstampedEncoded, unstampedBytes, budget, tier, true
			}
		}
		if bytes <= int64(options.MaxSerializedBytes) {
			return projection, encoded, bytes, budget, tier, true
		}
		if step >= maxProjectionShrinkSteps {
			return projection, encoded, bytes, budget, tier, false
		}
		budget.MaxDrivers = halvedCount(budget.MaxDrivers, answerprojection.DefaultBudget.MaxDrivers)
		budget.MaxCohortMembers = halvedCount(budget.MaxCohortMembers, answerprojection.DefaultBudget.MaxCohortMembers)
		budget.MaxEvidenceRefs = halvedCount(budget.MaxEvidenceRefs, answerprojection.DefaultBudget.MaxEvidenceRefs)
		budget.MaxFacts = halvedCount(budget.MaxFacts, answerprojection.DefaultBudget.MaxFacts)
		budget.MaxCandidates = halvedCount(budget.MaxCandidates, answerprojection.DefaultBudget.MaxCandidates)
	}
}

// errContextFabricPanic classifies a panic that escaped the investigator
// (CHAOS-3810 codex round-1 P3). It is a FIXED sentinel carrying nothing from
// the panic value: a panic value is arbitrary, caller-influenced data, so it
// must never become part of an error the classifier, the log line, or the
// response body can render.
var errContextFabricPanic = errors.New("context fabric investigation panicked")

// investigateRecovered calls the investigator and converts a panic into
// errContextFabricPanic, so a panic exits through writeContextFabricError
// like every other failure -- with a stage and a bounded classification --
// instead of reaching the global recovery middleware, which writes a 500
// carrying no context-fabric signal at all.
//
// The recovered value is deliberately DROPPED: not logged, not wrapped, not
// stringified. The global middleware never logged it either (App.recovery-
// Middleware records only the request ID and status), so nothing is lost by
// handling the panic here; what is gained is failure_stage and
// failure_classification on a failure that previously had neither. The stage
// resolves to "unknown" -- a panic carries no stage, and inventing one would
// be a guess.
//
// Scope is exactly the investigator call. A panic anywhere else in the
// handler still reaches the global middleware unchanged.
func investigateRecovered(ctx context.Context, investigator contextfabric.Investigator, principal storage.Principal, request contextfabric.InvestigationRequest) (result contextfabric.InvestigationResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result, err = contextfabric.InvestigationResult{}, errContextFabricPanic
		}
	}()
	return investigator.Investigate(ctx, principal, request)
}

// Bounded failure classifications for the investigation endpoint
// (CHAOS-3811). Each value names the SENTINEL the classifier matched, never
// anything derived from the error's own text: a raw provider, driver, or
// model message must not reach a log line at any level -- there is no debug
// hatch that widens this set, because a guarantee that holds only at some log
// levels is not a guarantee.
//
// contextFabricClassUnclassified is the one value that means "the classifier
// recognized nothing". Before this existed, EVERY failure looked like that
// from outside; now it is a specific, alertable signal that something reached
// the route with no sentinel of its own.
const (
	contextFabricClassDeadline          = "deadline_exceeded"
	contextFabricClassModelDeadline     = "model_deadline_exceeded"
	contextFabricClassTimeBound         = "invalid_time_bound"
	contextFabricClassRateLimited       = "rate_limited"
	contextFabricClassUnavailable       = "dependency_unavailable"
	contextFabricClassInterpretRejected = "interpretation_rejected"
	contextFabricClassSynthesisRejected = "synthesis_rejected"
	contextFabricClassModelOutput       = "model_output_invalid"
	contextFabricClassNoSubjects        = "no_investigation_subjects"
	contextFabricClassInvalidResult     = "invalid_result"
	contextFabricClassFactReadAborted   = "fact_read_aborted"
	contextFabricClassModelInputSize    = "model_input_too_large"
	contextFabricClassModelReceipt      = "model_receipt_unrecorded"
	contextFabricClassModelReceiptSink  = "model_receipt_sink_unavailable"
	contextFabricClassSynthesisAborted  = "synthesis_aborted"
	contextFabricClassPanic             = "panic"
	contextFabricClassServedShape       = "served_shape_invariant"
	// contextFabricClassBudgetRefusal (CHAOS-4636) is decision D5's PLANNED
	// refusal: the engine measured its own assembled answer, re-synthesized
	// once with a smaller input, and it still did not fit. It is a distinct
	// class from the two 413s below it because it is the only one that
	// carries a diagnosis -- the plan says which ceiling was exceeded and
	// what narrower question would fit -- and because the fix for it is a
	// planner change, not an operator one.
	contextFabricClassBudgetRefusal = "budget_refusal"
	// contextFabricClassInterpretationContract is the refusal of a supplied
	// interpretation that was made under a contract this service does not
	// run. The caller is told the current contract and fetches the prompt
	// again.
	contextFabricClassInterpretationContract = "interpretation_contract_mismatch"
	contextFabricClassClientSynthesis        = "client_synthesis_unavailable"
	// The refusals of a supplied synthesis (a draft the caller wrote).
	contextFabricClassSynthesisContract       = "synthesis_contract_mismatch"
	contextFabricClassSynthesisInputChanged   = "synthesis_input_changed"
	contextFabricClassSynthesisNeedsInterpret = "supplied_synthesis_without_interpretation"
	contextFabricClassSuppliedSynthesisReject = "supplied_synthesis_rejected"
	contextFabricClassUnclassified            = "unclassified"
	contextFabricInvestigationFailureName     = "context_fabric_investigation"
)

func (a *App) writeContextFabricError(w http.ResponseWriter, r *http.Request, err error) {
	// A panic is classified FIRST, ahead of both context checks (CHAOS-3811
	// codex round-2 F3). It lost twice to them before: a panic racing a
	// client disconnect returned at the cancellation check with no log at
	// all, and a panic under an exceeded deadline was reported as a timeout
	// -- so the failure mode P3 exists to make visible was invisible exactly
	// when a request was already going badly.
	//
	// The LOG fires regardless of context state, because observability is
	// the whole point of the branch; the RESPONSE still obeys the
	// cancellation rule below, since a disconnected client has nothing to
	// receive. Under an exceeded deadline the response is written and says
	// panic, not timeout: the request did not run out of time, it broke.
	if errors.Is(err, errContextFabricPanic) {
		a.logContextFabricFailure(r, err, contextFabricClassPanic, http.StatusInternalServerError)
		if errors.Is(r.Context().Err(), context.Canceled) {
			return
		}
		writeError(w, r, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(r.Context().Err(), context.Canceled) {
		return
	}
	if a.writeOrgPurged(w, r, err) {
		return
	}
	// CHAOS-4636 / decision D5: the PLANNED, EXPLAINED refusal.
	//
	// Classified BEFORE the deadline check on purpose. The engine refuses
	// rather than retrying when too little of the deadline remains to run a
	// second synthesis safely, so this error and an exceeded deadline
	// legitimately arrive together -- and reporting it as a timeout would
	// hide the one diagnosis that says what to do about it. The request did
	// not run out of time; the answer did not fit, and the engine declined
	// to gamble the remaining deadline on a retry that would have 504'd.
	//
	// Still a 413, and still not retryable: the same question asked again
	// produces the same oversized answer. What is new is that the response
	// says which ceiling was exceeded, by how much, and along which axis a
	// narrower question would fit -- instead of a bare acr_rejected_request.
	//
	// CHAOS-4735: `narrower_question` -- a fixed English sentence the engine
	// picked by switching on the question family -- is GONE from this body,
	// replaced by `narrower_continuation`, an object of closed tokens. The
	// engine does not author user language (chris, 2026-08-31 13:35/13:40);
	// naming the axis is a structural claim it can make, phrasing it is not.
	//
	// The shape change is safe for the deployed consumer and that was
	// verified rather than assumed: ask-dev's parseUpstreamError reads only
	// `request_id`, `error.code` and `error.retryable`, and `error.message`
	// is deliberately absent from its UpstreamError type -- it never reads
	// `error.details` at all. error.v1 types `details` as an open object
	// (additionalProperties: true), so this is not a schema change either
	// and needs no pin bump.
	var budgetRefusal contextfabric.AnswerBudgetRefusal
	if errors.As(err, &budgetRefusal) {
		details := map[string]any{
			"overrun":              string(budgetRefusal.Overrun),
			"measured_items":       budgetRefusal.MeasuredItems,
			"measured_bytes":       budgetRefusal.MeasuredBytes,
			"max_items":            budgetRefusal.MaxItems,
			"max_serialized_bytes": budgetRefusal.MaxSerializedBytes,
			"question_family":      string(budgetRefusal.Family),
			"retry_attempted":      budgetRefusal.RetryAttempted,
		}
		// Present only when true: the answer as sent overran the byte ceiling
		// and no row table held more than one row left to cut.
		if budgetRefusal.NothingLeftToCut {
			details["nothing_left_to_cut"] = true
		}
		// OMITTED, not served as "none". A continuation is advice; when no
		// axis could be named there is no advice, and an object saying
		// `{"axis": "none"}` invites a consumer to render "narrow by: none".
		// Absence is the honest encoding of "we have nothing to suggest",
		// and it is the same discipline the answer contract uses elsewhere:
		// missing is not a value.
		if budgetRefusal.NarrowerContinuationAxis != contextfabric.NarrowingContinuationNone &&
			budgetRefusal.NarrowerContinuationAxis != "" {
			details["narrower_continuation"] = map[string]any{
				"family": string(budgetRefusal.Family),
				"axis":   string(budgetRefusal.NarrowerContinuationAxis),
			}
		}
		a.writeContextFabricFailure(w, r, err, contextFabricClassBudgetRefusal, http.StatusRequestEntityTooLarge, "budget_refusal", "The Context Fabric answer did not fit the response budget", false, details)
		return
	}
	if errors.Is(err, contextfabric.ErrModelTimeout) && errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
		a.writeContextFabricFailure(w, r, err, contextFabricClassModelDeadline, http.StatusGatewayTimeout, "upstream_unavailable", "A Context Fabric model call exceeded ACR_CONTEXT_FABRIC_MODEL_TIMEOUT before the request deadline", true, map[string]any{contractsv1.DeadlineDetailsKey: contractsv1.DeadlineModel})
		return
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(r.Context().Err(), context.DeadlineExceeded) {
		var details map[string]any
		if errors.Is(r.Context().Err(), context.DeadlineExceeded) {
			details = map[string]any{contractsv1.DeadlineDetailsKey: contractsv1.DeadlineRequest}
		}
		a.writeContextFabricFailure(w, r, err, contextFabricClassDeadline, http.StatusGatewayTimeout, "upstream_unavailable", "The Context Fabric investigation timed out", true, details)
		return
	}
	// A historical question whose BOUNDS this engine will not answer --
	// an as-of time in the future, or a range wider than it will read
	// (CHAOS-3781, contextfabric.ErrInvalidTimeBound). 400, not 5xx: the
	// request was well-formed but asked for something outside those
	// bounds, so presenting it as an ACR outage would be wrong -- and it
	// is not retryable, because the same request can never start
	// succeeding.
	//
	// This REPLACES the CHAOS-3755 H6 mapping of ErrUnsupportedTimeAxis,
	// which refused every non-current axis outright. Historical questions
	// are answered now; only unanswerable bounds are refused. AC-3781-6
	// required that removal land in the same change as the engine's and
	// the providers' -- a layer left refusing would either contradict the
	// others, or answer with current data under a historical label.
	//
	// The classification travels with the sentinel, not with the retired
	// one's name: an operator alerting on this signal must read "these
	// bounds are not answerable", never "historical questions are
	// refused", which CHAOS-3781 made false.
	if errors.Is(err, contextfabric.ErrInvalidTimeBound) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassTimeBound, http.StatusBadRequest, "invalid_request", "The requested time is not answerable: it must not be in the future, and a range must be narrower than the supported window", false, nil)
		return
	}
	// Rate limiting: contextfabric.ErrRateLimited is the vendor-neutral
	// classification a graph backend adapter wraps its own rate-limit
	// error into -- falkorgraph.ErrRateLimited is DECLARED wrapping this
	// sentinel (falkorgraph/config.go), so it carries the pair however it
	// is constructed, and falkorgraph/client.go's neutralClass table is the
	// specification that declaration is tested against.
	// ErrModelRateLimited is the pre-existing, distinct classification for
	// the model runtime (ADR 0008). Both mean the same thing to a caller:
	// back off and retry later.
	//
	// REPORTED LIMIT, so this comment stays true (CHAOS-4874): the MAPPING
	// exists, but at this commit NOTHING IN falkorgraph PRODUCES a
	// rate-limit error -- classifyFalkorError has no rate-limit arm,
	// because no FalkorDB rate-limit message has been verified live and
	// every other text in that switch has been. So this branch is reachable
	// for the model runtime and for a caller-supplied
	// falkorgraph.ErrRateLimited, and NOT yet by a real FalkorDB
	// backpressure response. Before CHAOS-4874 this comment claimed the
	// wrap already happened; it did not, and a graph rate limit would have
	// answered 500.
	if errors.Is(err, contextfabric.ErrRateLimited) || errors.Is(err, contextfabric.ErrModelRateLimited) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassRateLimited, http.StatusTooManyRequests, "rate_limited", "Context Fabric is rate limited; retry later", true, nil)
		return
	}
	// contextfabric.ErrUnavailable already covers both a graph/model
	// dependency being down AND a graph backend rejecting ACR's own
	// service credential: falkorgraph's neutralClass table pairs
	// falkorgraph.ErrUnauthorized (its WRONGPASS/NOAUTH classification)
	// with ErrUnavailable, so an ACR-side credential problem is never
	// presented to the caller as "you are unauthorized". The same table
	// puts falkorgraph's genuinely UNCLASSIFIED residual here too -- a
	// connection refused, a mid-handshake EOF, a TLS alert -- which before
	// CHAOS-4874 carried no sentinel at all and fell through to the generic
	// 500 below. ErrModelUnavailable joins the same bucket for the model
	// runtime.
	if errors.Is(err, contextfabric.ErrUnavailable) || errors.Is(err, contextfabric.ErrModelUnavailable) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassUnavailable, http.StatusServiceUnavailable, "upstream_unavailable", "Context Fabric is temporarily unavailable", true, nil)
		return
	}
	// Interpretation/synthesis bound violations (CHAOS-3784). The model
	// produced structurally parseable output that ACR's OWN contracts/v1
	// bounds rejected (InterpretedQuestion.Validate /
	// SynthesisDraft.ValidateAgainst) -- distinct from a raw provider/
	// schema failure below, and worth a distinct code plus (when
	// determinable) the violated bound's name: CHAOS-3770 evidence showed 5
	// of 8 real failures were exactly one bound (requested_judgment's
	// 256-character cap) with zero signal at this endpoint. Checked BEFORE
	// the plain ErrModelOutput branch: both these sentinels also wrap
	// ErrModelOutput (contextfabric.RuntimeQuestionInterpreter.Interpret /
	// RuntimeAnswerSynthesizer.Synthesize), so the more specific check must
	// run first.
	//
	// Status is 422 (Unprocessable Entity), deliberately NOT 502: a bound
	// violation is not the provider misbehaving (that stays 502, below) and
	// not an ACR bug (that stays 500) -- it is ACR's own validator
	// rejecting a derived artifact, the same "well-formed but semantically
	// rejected" shape 422 already names elsewhere in HTTP. Retryable
	// because a fresh model call, independent of the rejected one, may
	// produce compliant output.
	//
	// Only the violated bound's fixed, ACR-owned registry NAME goes in
	// details (contractsv1.ContextFabricModelFacingBounds) -- e.g.
	// "interpretation.requested_judgment.max_length" -- never the rejected
	// value or any other model-generated text. A business-rule rejection
	// (an invalid enum, a claim-binding/grounding failure) has no single
	// bound to name, so details is omitted for those.
	if errors.Is(err, contextfabric.ErrClientSynthesisUnavailable) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassClientSynthesis, http.StatusBadRequest, "invalid_request", "This deployment cannot return a synthesis input for client synthesis", false, nil)
		return
	}
	var contractMismatch *contextfabric.SuppliedInterpretationContractMismatch
	if errors.As(err, &contractMismatch) {
		details := map[string]any{contractsv1.ContextFabricInterpretationContractDetailsKey: contractMismatch.Refusal}
		a.writeContextFabricFailure(w, r, err, contextFabricClassInterpretationContract, http.StatusConflict, "invalid_request", "The supplied interpretation was made under an interpretation contract this service does not run", false, details)
		return
	}
	var synthesisMismatch *contextfabric.SynthesisContractMismatch
	if errors.As(err, &synthesisMismatch) {
		details := map[string]any{contractsv1.ContextFabricSynthesisContractDetailsKey: contractsv1.ContextFabricSynthesisContractRefusal{Mismatch: synthesisMismatch.Mismatch, Current: synthesisMismatch.Current}}
		a.writeContextFabricFailure(w, r, err, contextFabricClassSynthesisContract, http.StatusConflict, "invalid_request", "The supplied synthesis was made under a synthesis contract this service does not run", false, details)
		return
	}
	var inputChanged *contextfabric.SynthesisInputChanged
	if errors.As(err, &inputChanged) && inputChanged.Input != nil {
		details := map[string]any{
			contractsv1.ContextFabricSuppliedSynthesisReasonKey: contractsv1.ContextFabricSuppliedSynthesisReasonInputChanged,
			contractsv1.ContextFabricSynthesisInputDetailsKey:   inputChanged.Input,
		}
		a.writeContextFabricFailure(w, r, err, contextFabricClassSynthesisInputChanged, http.StatusConflict, "invalid_request", "The supplied synthesis was written from an input that has changed", false, details)
		return
	}
	if errors.Is(err, contextfabric.ErrSuppliedInterpretationRequired) {
		details := map[string]any{contractsv1.ContextFabricSuppliedSynthesisReasonKey: contractsv1.ContextFabricSuppliedSynthesisReasonInterpretationRequired}
		a.writeContextFabricFailure(w, r, err, contextFabricClassSynthesisNeedsInterpret, http.StatusBadRequest, "invalid_request", "A supplied synthesis is accepted only together with a supplied interpretation", false, details)
		return
	}
	if errors.Is(err, contextfabric.ErrInterpretationRejected) {
		a.writeContextFabricRejectionError(w, r, err, contextFabricClassInterpretRejected, "interpretation_rejected", "The model's output for this question was rejected by Context Fabric's interpretation rules; the question itself is not over a limit")
		return
	}
	if errors.Is(err, contextfabric.ErrSynthesisRejected) {
		a.writeContextFabricRejectionError(w, r, err, contextFabricClassSynthesisRejected, "synthesis_rejected", "Context Fabric's synthesized answer violated a v1 bound")
		return
	}
	// A provider/transport-level failure: the raw generation call failed,
	// or Genkit itself could not parse the provider's response into the
	// expected schema (genkitruntime.classifyModelError). This is still an
	// upstream data-quality failure, not an ACR bug: 502 (not 500) so a
	// caller can tell the two apart, and retryable because a fresh model
	// call may succeed even though this one didn't. Never a bound
	// violation -- no violated_bound in details.
	//
	// Code stays upstream_invalid_output (unchanged from before CHAOS-3784,
	// deliberately NOT renamed to a new "provider_error" value): round-2
	// review flagged a rename here as gratuitous breakage for any existing
	// upstream_invalid_output matcher outside this repo, for zero benefit
	// -- the new interpretation_rejected/synthesis_rejected codes above
	// already carry the distinguishing signal this ticket asked for.
	if errors.Is(err, contextfabric.ErrModelOutput) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassModelOutput, http.StatusBadGateway, "upstream_invalid_output", "Context Fabric produced an invalid answer; retry", true, nil)
		return
	}
	// CHAOS-3810/CHAOS-3811: the two ACR-side invariant breaches. Both stay
	// 500/non-retryable -- reaching either means ACR produced something it
	// should not have, and no amount of retrying fixes that -- but they are
	// now NAMED instead of anonymous. ErrNoInvestigationSubjects in
	// particular was the whole of CHAOS-3810's observable symptom: every
	// real-corpus investigation landed in the fallthrough below, which is
	// exactly why nobody could tell an unresolved subject apart from a
	// genuine ACR fault.
	if errors.Is(err, contextfabric.ErrNoInvestigationSubjects) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassNoSubjects, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	if _, fired := contextfabric.WorkItemTupleRuleFiredBy(err); fired {
		a.writeContextFabricFailure(w, r, err, contextFabricClassServedShape, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	if errors.Is(err, contextfabric.ErrInvalidResult) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassInvalidResult, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	// LAST of the named classes: every error the engine's fact read returns
	// carries this sentinel, so a more specific one in the same chain (a
	// deadline, an unavailable dependency, a rejected interpretation, no
	// subjects) has already been matched above.
	if errors.Is(err, contextfabric.ErrFactReadAborted) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassFactReadAborted, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	// A model call that was not placed because its input is larger than the
	// runtime's bound. For answer synthesis this is what is left after the
	// facts were bounded and the input still did not fit. Not retryable: the
	// same question assembles the same input.
	if errors.Is(err, contextfabric.ErrModelInputTooLarge) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassModelInputSize, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	// A model call whose receipt was not recorded. Below every model class:
	// when the call itself also failed, that failure names the request.
	// A sink write failure can be transient, so it is 503 retryable; a receipt
	// that failed its own validation stays a deterministic 500.
	if errors.Is(err, contextfabric.ErrModelReceiptSinkUnavailable) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassModelReceiptSink, http.StatusServiceUnavailable, "upstream_unavailable", "Context Fabric is temporarily unavailable", true, nil)
		return
	}
	if errors.Is(err, contextfabric.ErrModelReceiptUnrecorded) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassModelReceipt, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	// Every error the engine's synthesis call returns carries this sentinel,
	// so it is checked after every class a synthesis failure can also carry.
	if errors.Is(err, contextfabric.ErrSynthesisAborted) {
		a.writeContextFabricFailure(w, r, err, contextFabricClassSynthesisAborted, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
		return
	}
	a.writeContextFabricFailure(w, r, err, contextFabricClassUnclassified, http.StatusInternalServerError, "internal_error", "Context Fabric investigation failed", false, nil)
}

// writeContextFabricFailure is the single exit for every failed
// investigation: it emits ONE structured log line carrying the bounded stage
// and classification alongside the pre-existing failure_class, then writes
// the caller-facing error.
//
// Both new fields are closed enums (contextfabric.InvestigationStage and the
// contextFabricClass* constants above). Nothing derived from the error's own
// message is logged, at any level -- the whole point is that an operator can
// tell a resolution failure from a fact-read failure from an ACR-side
// invariant breach WITHOUT anyone ever being tempted to log the raw
// dependency text to find out.
//
// Level tracks who has to act: 5xx (and anything unclassified) is ACR's
// problem and logs at Error; a classified 4xx is the caller's and logs at
// Warn, so a spike in refusals is still visible without drowning the error
// stream.
func (a *App) writeContextFabricFailure(w http.ResponseWriter, r *http.Request, err error, classification string, status int, code, message string, retryable bool, details map[string]any) {
	a.logContextFabricFailure(r, err, classification, status)
	writeError(w, r, status, code, message, retryable, details)
}

// logContextFabricFailure emits the one structured failure line. It is split
// out from writeContextFabricFailure so the panic branch can record a failure
// whose RESPONSE is deliberately skipped (a canceled request has no reader)
// without the log depending on whether anything was written.
//
// The logger is called with context.WithoutCancel: slog handlers may consult
// the context, and this line must survive the very cancellation that makes it
// worth having. RequestID is read from the same context, which carries its
// values either way.
//
// CHAOS-4088: an "unclassified" line ONLY names the taxonomy's own gap, never
// what specifically fell into it. failure_error_type closes that for the
// residual unclassified branch (the population left after CHAOS-4077 carved
// the never-projected-org case out of it): the Go %T type name of the
// innermost error in err's chain, e.g. "*net.OpError" -- never err.Error()
// text, which is exactly the raw dependency content this whole classifier
// exists to keep out of a log line. It is omitted for every classified
// branch, where the sentinel already names the cause.
func (a *App) logContextFabricFailure(r *http.Request, err error, classification string, status int) {
	stage, _ := contextfabric.FailureStage(err)
	var budgetRefusal contextfabric.AnswerBudgetRefusal
	refusedOnBudget := errors.As(err, &budgetRefusal)
	if refusedOnBudget && stage == contextfabric.StageUnknown && contextfabric.ValidInvestigationStage(budgetRefusal.Stage) {
		stage = budgetRefusal.Stage
	}
	level := slog.LevelWarn
	if status >= http.StatusInternalServerError || classification == contextFabricClassUnclassified {
		level = slog.LevelError
	}
	fields := []any{
		"request_id", contextfabric.SanitizeLogAttr(RequestID(r.Context())),
		"failure_class", contextFabricInvestigationFailureName,
		"failure_stage", string(stage),
		"failure_classification", classification,
		"http_status", status,
	}
	if classification == contextFabricClassUnclassified {
		fields = append(fields, "failure_error_type", contextFabricInnermostErrorType(err))
	}
	// failure_dependency_cause: the closed driver cause class a graph adapter
	// attached to a flattened dependency error (eof, connection_reset, ...),
	// never error text.
	if cause, ok := contextfabric.DependencyCause(err); ok {
		fields = append(fields, "failure_dependency_cause", contextfabric.SanitizeLogAttr(cause))
	}
	if refusedOnBudget {
		fields = append(fields, contextFabricBudgetRefusalFields(budgetRefusal)...)
	}
	// CHAOS-4355 follow-up: violated_bound was previously ONLY in the HTTP
	// response body (writeContextFabricRejectionError below), never logged
	// server-side -- the 2026-08-27 diagnosis session had to re-derive it
	// from source instead of the live 422's own logs. Bound is always one
	// of the fixed, ACR-owned registry names (never model output, per
	// ModelBoundViolation's own doc comment), so it is exactly as safe to
	// log as failure_classification above. claim_index is included only
	// when the violated bound is claim-scoped (>= 0); omitted otherwise so
	// a driver/finding/interpretation bound doesn't carry a meaningless -1.
	var violation *contextfabric.ModelBoundViolation
	if errors.As(err, &violation) {
		fields = append(fields, "violated_bound", violation.Bound)
		if violation.ClaimIndex >= 0 {
			fields = append(fields, "claim_index", violation.ClaimIndex)
		}
	}
	// CHAOS-4522: violated_bound above covers only the SUBSET of synthesis
	// rejections attributable to a contracts/v1 model-facing bound. Every
	// business-rule and grounding rejection -- the majority, and the whole
	// class this ticket was filed on -- carried no name at all, so a live
	// 422 said "synthesis_rejected" and nothing more, and diagnosing it
	// required re-running the server with instrumentation added after the
	// fact. rejection_reason names the exact ValidateAgainst statement from
	// a CLOSED vocabulary (contextfabric.SynthesisRejectionReason); it is
	// as content-safe as failure_classification, since every value is a
	// fixed identifier chosen at the rejecting statement, never model
	// output. Emitted only for a rejection error, so an unrelated failure
	// never carries a meaningless "unclassified".
	if rule, fired := contextfabric.WorkItemTupleRuleFiredBy(err); fired {
		fields = append(fields, "failure_rule", rule)
	}
	var rejection *contextfabric.SynthesisRejection
	if errors.As(err, &rejection) {
		fields = append(fields, "rejection_reason", string(contextfabric.SynthesisRejectionReasonOf(err)))
		// CHAOS-4962: for the three subject-scope reasons only, classify the
		// subject that rejected. "absent" is the expected steady state (the
		// model named a subject nothing in its input mentioned);
		// "shown_uncitable_by_policy" is ordinary model misuse of a subject
		// shown on purpose; "shown_should_be_citable" is THE ALARM -- ACR
		// serialized a subject and then refused the model for citing it,
		// which is an ACR defect, and is what this ticket was.
		//
		// A closed-vocabulary constant, never the subject itself -- the same
		// content-safety rule rejection_reason above follows, so no corpus
		// text reaches a log field. Omitted entirely on rejections that are
		// not subject-scope, so no line carries a meaningless default.
		if basis, ok := contextfabric.SynthesisSubjectScopeBasisOf(err); ok {
			fields = append(fields, "subject_scope_basis", string(basis))
		}
		// For the three reasons that delegate to a model-minted
		// struct's own Validate() -- driver_invalid, claim_invalid,
		// finding_invalid -- name WHICH clause of that validator refused.
		// Those reasons name the struct and nothing else, while the validators
		// behind them decide on twenty, twelve and ten clauses, so the line
		// could say a driver was refused without saying whether the model
		// overran a title, named a category outside the vocabulary, or cited
		// no evidence at all.
		//
		// A closed-vocabulary constant from the contracts package's own table,
		// never model output, never a field's contents -- the same
		// content-safety rule rejection_reason follows. Omitted entirely on
		// rejections that carry no clause, so no line carries a meaningless
		// default. It COMPLEMENTS violated_bound above rather than repeating
		// it: the clause names the field and rule that rejected, and
		// violated_bound (present only where that clause is a registered
		// maximum) names the bound value behind it.
		if clause, ok := contextfabric.SynthesisRejectionClauseOf(err); ok {
			fields = append(fields, "rejected_clause", string(clause))
		}
	}
	// The INTERPRET-side half of the same field, on the same line, for the
	// same reason. Without it a 422 interpretation_rejected reaching this
	// sink says only failure_classification=interpretation_rejected and
	// nothing more -- which is the exact complaint that produced this
	// ticket, one layer further out than the model decision line.
	//
	// It matters most for the two fact_registry producers: those rejections
	// never pass through genkitruntime at all, so the model decision line
	// (which is where the interpret reason otherwise appears) is not even
	// emitted for them. This event is their ONLY telemetry surface.
	//
	// Mutually exclusive with the synthesis branch above in practice -- one
	// error is not both -- so the two never write the same key twice.
	var interpretationRejection *contextfabric.InterpretationRejection
	if errors.As(err, &interpretationRejection) {
		fields = append(fields, "rejection_reason", string(contextfabric.InterpretationRejectionReasonOf(err)))
	}
	// CHAOS-4726: a rejected synthesis never reaches stage 3, so
	// RecordPlanNarrowing's "context fabric plan narrowing" assembled_result
	// line -- the only place the narrowing basis was previously visible --
	// is structurally absent for every synthesis_rejected 422 (40/40 live,
	// proven on org 70d529e0). narrowing_basis is stage 1's always-declared
	// order; narrowing_last_stage/narrowing_last_basis name whichever of
	// stage 1/2 most recently narrowed before synthesis was invoked, empty
	// when neither did. Present for ANY error at or after the synthesis
	// call site (Engine.Investigate), not only a classified rejection --
	// the state is equally true and equally diagnosable for an upstream
	// synthesis fault.
	// The VALIDATION-side half, on the same line and the same discipline as
	// the two rejection_reason branches above: an invalid_result failure
	// names the rule that refused the document, with quoted values redacted
	// (contextFabricValidationRule).
	if errors.Is(err, contextfabric.ErrInvalidResult) {
		fields = append(fields, "validation_rule", contextFabricValidationRule(err))
	}
	if classification == contextFabricClassBudgetRefusal {
		a.metrics.BudgetRefusal(r.Context())
	}
	var factReadAbort *contextfabric.FactReadAbortDetail
	if errors.As(err, &factReadAbort) {
		a.metrics.FactReadAbort(r.Context(), factReadAbortCause(factReadAbort.Err))
		fields = append(fields,
			"fact_read_cause", factReadAbortCause(factReadAbort.Err),
			"fact_read_requirement_count", factReadAbort.RequirementCount,
			"fact_read_subject_kinds", factReadAbort.SubjectKinds,
			"fact_read_member_kind", contextfabric.SanitizeLogAttr(factReadAbort.MemberKind),
		)
	}
	var overflow *contextfabric.ModelInputOverflow
	if errors.As(err, &overflow) {
		fields = append(fields, "input_bytes", overflow.Bytes, "max_input_bytes", overflow.MaxBytes)
	}
	if snapshot, ok := contextfabric.SynthesisNarrowingSnapshotOf(err); ok {
		fields = append(fields,
			"narrowing_basis", string(snapshot.DeclaredBasis),
			"narrowing_last_stage", string(snapshot.LastStage),
			"narrowing_last_basis", string(snapshot.LastBasis),
		)
	}
	a.logger.Log(context.WithoutCancel(r.Context()), level, "context fabric investigation failed", fields...)
}

// contextFabricValidationRule renders the validator's own rule text for an
// ErrInvalidResult failure, with every quoted value REDACTED.
//
// WHY THIS EXISTS. A result the engine built and its own validator refused
// used to log `failure_stage=validation, failure_classification=invalid_result`
// and nothing else -- no rule, no field path. That is a failure whose reason
// cannot be recovered from the run's own artifacts, which is exactly what
// this repository's telemetry standard forbids: "a defect there must be
// diagnosable from the run's own completed artifacts alone -- never by
// re-reading source, re-running with instrumentation added after the fact, or
// transcript archaeology." Diagnosing one 500 on the rig required all three.
//
// WHY REDACTION RATHER THAN THE RAW MESSAGE. contracts/v1's validators build
// their errors as a STATIC rule skeleton plus, sometimes, a `%q` of the
// offending value -- "answer plan groups %q members by their own kind",
// "claimed fact rows+time_series_rows combined cell count violates v1
// bounds". The skeleton is the rule and the field path, which is the whole
// diagnostic value; the quoted value is request-derived and may be a subject
// LABEL, which is question-adjacent content this sink must never carry.
// Redacting every double-quoted run keeps the first and removes the second,
// without depending on a per-validator audit of which ones interpolate what.
//
// WHAT THIS ENFORCES, AND WHAT IT DOES NOT — stated as a limit rather than
// patched a third time (round 2, Low). Redaction covers DOUBLE-QUOTED runs.
// It does NOT cover values a validator interpolates OUTSIDE quotes: two
// cohort-group rules emit `group-derived complete=%v` / `truncated=%v`, and
// those booleans reach the line. They are bounded values from the
// validator's own message, not request-derived content, which is why this is
// a reported limit and not a leak — but the honest statement of the
// guarantee is "quoted values are redacted", not "no value is emitted", and
// the guarantee therefore rests on validators QUOTING request-derived
// strings. TestValidationRuleUnquotedInterpolationsAreBounded pins the two
// known unquoted sites by name so this limit fails loudly if a validator
// ever interpolates a string there.
//
// The bound is a byte cap, not a rune cap, because the field is a log value
// and the thing being bounded is line size.
func contextFabricValidationRule(err error) string {
	const maxRuleBytes = 300
	text := err.Error()
	var out []byte
	quoted := false
	for i := 0; i < len(text); i++ {
		// A BACKSLASH ESCAPES THE NEXT BYTE INSIDE A QUOTED RUN, and missing
		// that is a content leak, not a cosmetic bug. `%q` of a value that
		// itself contains a quote emits `"a\"SECRET"`; treating the escaped
		// quote as a terminator ends redaction early and prints the rest of
		// the value. Found by review, reproduced: the fixtures here were all
		// quote-free, so every one of them passed while the one shape that
		// matters leaked.
		if quoted && text[i] == '\\' {
			i++ // consume the escaped byte; both stay redacted
			continue
		}
		if text[i] == '"' {
			if !quoted {
				out = append(out, "<redacted>"...)
			}
			quoted = !quoted
			continue
		}
		if !quoted {
			out = append(out, text[i])
		}
	}
	if quoted {
		// An unbalanced quote means the tail was being redacted when the
		// string ended; fail CLOSED and keep it redacted rather than
		// emitting the remainder.
		out = append(out, "<unterminated>"...)
	}
	if len(out) > maxRuleBytes {
		out = append(out[:maxRuleBytes], "<truncated>"...)
	}
	return string(out)
}

// contextFabricInnermostErrorType walks err's Unwrap chain to the deepest
// node and returns its Go type name (%T). It never reads Error() text, so
// the result is corpus-safe by construction: a type name is static per
// error implementation, never a rendering of the dependency's own message,
// an org identifier, or any other request-derived content.
//
// A multi-error node (Unwrap() []error, e.g. a fmt.Errorf("%w: %w", ...)
// double-wrap) ends the walk there rather than picking one branch to
// descend into arbitrarily -- errors.Unwrap only follows the single-error
// Unwrap() error shape, so the walk naturally stops at the first node that
// doesn't implement it, and that node's own type is still real signal.
func contextFabricInnermostErrorType(err error) string {
	for {
		next := errors.Unwrap(err)
		if next == nil {
			return fmt.Sprintf("%T", err)
		}
		err = next
	}
}

// writeSuppliedSynthesisRejection answers a rejected draft the caller wrote:
// the closed rejection reason is the one thing the caller can act on, and it
// is the engine's own token, never caller text.
func (a *App) writeSuppliedSynthesisRejection(w http.ResponseWriter, r *http.Request, err error) {
	rejection := contractsv1.ContextFabricSuppliedSynthesisRejection{RejectionReason: string(contextfabric.SynthesisRejectionReasonOf(err))}
	if class, ok := contextfabric.SynthesisRejectionClassOf(err); ok {
		rejection.RejectionClass = class
	}
	var details map[string]any
	if raw, marshalErr := json.Marshal(rejection); marshalErr == nil {
		_ = json.Unmarshal(raw, &details)
	}
	a.writeContextFabricFailure(w, r, err, contextFabricClassSuppliedSynthesisReject, http.StatusUnprocessableEntity, "synthesis_rejected", "The supplied synthesis was rejected", false, details)
}

// writeContextFabricRejectionError writes the shared 422 response shape for
// ErrInterpretationRejected/ErrSynthesisRejected, attaching
// details.violated_bound only when err carries a
// *contextfabric.ModelBoundViolation.
func (a *App) writeContextFabricRejectionError(w http.ResponseWriter, r *http.Request, err error, classification, code, message string) {
	var violation *contextfabric.ModelBoundViolation
	var details map[string]any
	if errors.As(err, &violation) {
		details = map[string]any{"violated_bound": violation.Bound}
	}
	// CHAOS-4522: rejection_reason is deliberately NOT disclosed in the
	// response body, only in the server-side failure log below (codex R2
	// findings 2 and 3). Publishing it here would put a closed vocabulary
	// on an externally visible surface while `details` stays an untyped map
	// in the Go contract and an open object in the JSON Schema/OpenAPI --
	// so a generated consumer could neither discover the vocabulary nor
	// have parity checks detect drift in it. Doing that properly is a
	// contract widening (Go type + schema + OpenAPI + MCP + fixtures +
	// parity tests, and an ask-dev pin bump), which is a deliberate,
	// separately-ratified change and not a side effect of a defect fix.
	//
	// Nothing is lost for the audience the field exists for: AGENTS.md's
	// diagnosis-in-artifacts rule is satisfied by "a trace event, a report
	// field, or a structured log field", and the operator diagnosing a 422
	// has the log line, which carries the reason, the group size, and the
	// request id that ties them to this response.
	a.writeContextFabricFailure(w, r, err, classification, http.StatusUnprocessableEntity, code, message, true, details)
}

// contextFabricItemCounts is the CHAOS-4523 item-budget breakdown: one
// field per closed-vocabulary category contextFabricResultItems sums, so a
// 413 -- or a bytes-exceeded response, which logs the same breakdown for
// consistency -- is diagnosable from its own log line and error details
// without re-running with instrumentation added after the fact (CANONICAL
// ARCHITECTURE's diagnosis-in-artifacts rule).
//
// CHAOS-4636: the struct, its Total/Budgeted arithmetic and the counting
// itself MOVED to internal/contracts/v1 (context_fabric_response_budget.go)
// so the ENGINE can charge the identical numbers before it validates and
// persists an answer. internal/api imports internal/contextfabric and not
// the reverse, so a measurement defined here is unreachable from below; only
// internal/contracts/v1 is imported by both planes. This alias keeps every
// existing call site in this package reading the same way while there is now
// exactly ONE definition -- the route's gate is an assertion over the
// numbers the engine already checked, not a second, drifting measurement.
//
// The Paths-exclusion rationale that used to live on budgeted() here is
// preserved verbatim beside the code that now performs it. In short: a
// ContextFabricRelationshipPath is graph-evidence provenance whose count
// scales with graph density around the resolved subject, not with the size
// of the answer a client renders, and charging one path the same as one
// claimed fact 413'd plain repository-status questions on provenance nobody
// renders (CHAOS-4450 Run J Wall C). Both call sites still record
// usage.Items = Total() (truthful accounting -- Manager.Usage() writes it
// verbatim into the org/credential window) and widen override.MaxItems by
// Paths, so the GATE condition `total <= MaxItems+Paths` stays algebraically
// identical to `Budgeted() <= MaxItems` without ever recording a number
// smaller than what was actually served.
type contextFabricItemCounts = contractsv1.ContextFabricResultItemCounts

// contextFabricResultItemCounts charges every collection the item budget
// covers. It delegates: see contextFabricItemCounts above for why the
// definition is not here.
func contextFabricResultItemCounts(result contextfabric.InvestigationResult) contextFabricItemCounts {
	return contractsv1.CountContextFabricResultItems(result)
}

// contextFabricResultItems is contextFabricResultItemCounts(result).Total()
// -- kept as a standalone function (CHAOS-3755 M3 probe,
// TestContextFabricResultItemsCountsClaimedFacts) so the "every category
// counts toward measured size" contract that test pins stays expressed
// exactly as before. It is no longer what is charged against ACR_MAX_ITEMS
// -- see contractsv1.ContextFabricResultItemCounts.Budgeted.
func contextFabricResultItems(result contextfabric.InvestigationResult) int {
	return contextFabricResultItemCounts(result).Total()
}

// marshalContextFabricResponse encodes a Context Fabric response payload
// and reports its measured size unconditionally -- unlike encodeBounded
// (read_decode.go), which discards the encoded bytes on an over-budget
// result, leaving nothing to disclose (CHAOS-4355 response-bound
// follow-up). Both context-fabric response routes (the investigation POST
// handler and the result GET handler) share this so a measurement, once
// taken, is never thrown away before the caller sees why their response
// did not fit.
func marshalContextFabricResponse(payload any) (encoded []byte, measuredBytes int64, err error) {
	encoded, err = json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	return encoded, int64(len(encoded)), nil
}

// MarshalContextFabricResponse is marshalContextFabricResponse's exported
// form (CHAOS-4386): the trial harness (internal/runtime/hosted) calls
// investigator.Investigate() in-process and never traverses this route's
// own limits.Claim.CompleteWithBudget gate, so every measured "did this
// response fit" number the harness reports up to now was the responder's
// raw model-completion output_bytes -- a smaller upstream proxy, never the
// assembled InvestigationResult (Rows, evidence, drivers) this gate
// actually bounds. Exporting this lets the harness measure a case's
// per-result byte count with the EXACT SAME encoder this route uses,
// instead of a second, independently-drifting json.Marshal call -- see
// this ticket's own reuse-not-duplicate instruction.
func MarshalContextFabricResponse(payload any) (encoded []byte, measuredBytes int64, err error) {
	return marshalContextFabricResponse(payload)
}

// contextFabricResponseBudgetFields (CHAOS-4540) is the closed field set
// shared by the exceed-path WARN and the passing-path INFO measurement line
// below -- the SAME numbers either way, so a passing run's headroom is
// exactly as diagnosable as a failing run's overrun. estimatedTokens is
// reported for diagnostics only -- these routes deliberately do not gate on
// it (see the usage.Tokens comment at both call sites). counts carries the
// CHAOS-4523 per-category breakdown so a reader can see exactly which
// categories drove the measured count -- e.g. distinguishing 27 provenance
// Paths (not charged, see contractsv1.ContextFabricResultItemCounts.
// Budgeted) from 30 genuine ClaimedFacts/Drivers (charged) -- without
// re-running the request with a debugger attached, on a pass exactly as
// much as on a 413.
func contextFabricResponseBudgetFields(maxItems int, measuredBytes, maximumBytes, estimatedTokens int64, counts contextFabricItemCounts) []any {
	return []any{
		// max_serialized_bytes is the ONE value on this line that derives
		// from the request (min of the server ceiling and the caller's own
		// Options.MaxSerializedBytes), so it is the one that needs the
		// numeric log barrier -- see contextfabric.SanitizeLogInt. Every
		// other number here is measured from the encoded response or read
		// from server configuration.
		"measured_bytes", measuredBytes, "max_serialized_bytes", contextfabric.SanitizeLogInt(maximumBytes),
		// measured_items is the TRUTHFUL total (counts.Total(), Paths
		// included) -- the same value recorded as usage.Items -- not the
		// budgeted() subset the gate actually compares against; that
		// subset and its effective ceiling are max_items+items_paths, so
		// a reader can derive "budgeted = measured_items - items_paths"
		// without a false accounting record (CHAOS-4523 codex P2 finding).
		"estimated_tokens", estimatedTokens, "measured_items", counts.Total(),
		"max_items", maxItems, "max_items_effective_for_paths_exclusion", maxItems + counts.Paths,
		"items_candidates", counts.Candidates, "items_drivers", counts.Drivers, "items_paths", counts.Paths,
		"items_remaining_work", counts.RemainingWork, "items_readiness_gaps", counts.ReadinessGaps,
		"items_conflicts", counts.Conflicts, "items_claimed_facts", counts.ClaimedFacts, "items_cohort_members", counts.CohortMembers,
	}
}

// logContextFabricResponseBudgetExceeded is the CHAOS-4355 response-bound
// follow-up's decision-basis telemetry (CANONICAL ARCHITECTURE's
// diagnosis-in-artifacts rule): every time a Context Fabric response fails
// to fit, the measured size and which check rejected it -- "bytes" for the
// MaxSerializedBytes gate (encodeBounded's replacement above), "items" for
// the CompleteUsage item-count budget -- land in the SAME log line the
// request_id already carries, so the defect is diagnosable from the run's
// own artifacts without re-running with instrumentation added after the
// fact. See writeError's "details" map on the caller side for the
// caller-visible half of this same disclosure.
func (a *App) logContextFabricResponseBudgetExceeded(r *http.Request, maxItems int, reason string, measuredBytes, maximumBytes, estimatedTokens int64, counts contextFabricItemCounts) {
	fields := append([]any{
		"request_id", contextfabric.SanitizeLogAttr(RequestID(r.Context())), "failure_class", "context_fabric_response_budget", "reason", reason,
	}, contextFabricResponseBudgetFields(maxItems, measuredBytes, maximumBytes, estimatedTokens, counts)...)
	a.logger.WarnContext(r.Context(), "context fabric response exceeded service limits", fields...)
	a.metrics.BudgetRefusal(r.Context())
}

// logContextFabricResponseBudgetMeasured (CHAOS-4540) is the exceed line's
// success-path counterpart: emitted UNCONDITIONALLY on every assembled
// answer that passes both budget gates, carrying the SAME closed fields at
// INFO rather than WARN. Before this, the only place measured_items/
// measured_bytes/estimated_tokens were ever logged was a run that had
// already failed -- so a passing configuration's own margin could only ever
// be stated as "it fits", never as a number, and #328's item-count
// regression from 40-42 down to under 30 had nowhere to be read off from a
// successful run. The exceed-path WARN above is unchanged in name, level and
// field set, so existing consumers of it are unaffected.
func (a *App) logContextFabricResponseBudgetMeasured(r *http.Request, maxItems int, measuredBytes, maximumBytes, estimatedTokens int64, counts contextFabricItemCounts, extra ...any) {
	fields := append([]any{"request_id", contextfabric.SanitizeLogAttr(RequestID(r.Context()))},
		contextFabricResponseBudgetFields(maxItems, measuredBytes, maximumBytes, estimatedTokens, counts)...)
	fields = append(fields, extra...)
	a.logger.InfoContext(r.Context(), "context fabric response measured", fields...)
}

// factReadAbortCause names a fact-read abort by a closed value. The error text
// itself is never logged: it can carry canonical ids from the failed request.
func factReadAbortCause(err error) string {
	switch {
	case errors.Is(err, contextfabric.ErrNoFactRequirements):
		return "no_fact_requirements"
	case errors.Is(err, contextfabric.ErrNoInvestigationSubjects):
		return "no_investigation_subjects"
	default:
		return "other"
	}
}

// contextFabricBudgetRefusalSectionShare is the smallest share of the measured
// bytes a section must hold to be named on the refusal line.
const contextFabricBudgetRefusalSectionShare = 0.05

// contextFabricBudgetRefusalFields is what a budget refusal measured, on the
// one failure line: the numbers, whether anything was left to cut, and every
// section holding at least 5% of the measured bytes ("name=bytes", largest
// first). Section names are the answer contract's own top-level keys, never
// content.
func contextFabricBudgetRefusalFields(refusal contextfabric.AnswerBudgetRefusal) []any {
	var sections []string
	for _, section := range refusal.Sections {
		if refusal.MeasuredBytes > 0 && float64(section.Bytes) >= contextFabricBudgetRefusalSectionShare*float64(refusal.MeasuredBytes) {
			sections = append(sections, fmt.Sprintf("%s=%d", contextfabric.SanitizeLogAttr(section.Name), section.Bytes))
		}
	}
	// The overrun axis is a closed two-value vocabulary; a value outside it is
	// not logged as if it were one.
	overrun := "unrecognized"
	switch refusal.Overrun {
	case contractsv1.ContextFabricBudgetOverrunItems, contractsv1.ContextFabricBudgetOverrunBytes:
		overrun = string(refusal.Overrun)
	}
	return []any{
		"budget_overrun", overrun,
		"budget_measured_bytes", refusal.MeasuredBytes,
		"budget_max_serialized_bytes", refusal.MaxSerializedBytes,
		"budget_measured_items", refusal.MeasuredItems,
		"budget_max_items", refusal.MaxItems,
		"budget_nothing_left_to_cut", refusal.NothingLeftToCut,
		"budget_retry_attempted", refusal.RetryAttempted,
		"budget_question_family", contextfabric.SanitizeLogAttr(string(refusal.Family)),
		"budget_sections", strings.Join(sections, ","),
	}
}

// withoutDisabledRenderShapes is the one reading of the deployment's render
// switches at both doors that serve a result.
func (a *App) withoutDisabledRenderShapes(answer contractsv1.ContextFabricInvestigationResult) contractsv1.ContextFabricInvestigationResult {
	return contextfabric.WithoutDisabledRenderShapes(answer, contextfabric.RenderShapeOptions{
		InvestmentThemeShare:       a.config.ContextFabricInvestmentTreemapEnabled,
		InvestmentSubcategoryShare: a.config.ContextFabricInvestmentSunburstEnabled,
		ComparisonSideBySide:       a.config.ContextFabricComparisonTableEnabled,
		LandscapePosition:          a.config.ContextFabricLandscapeQuadrantEnabled,
		CompletionForecast:         a.config.ContextFabricCompletionDistributionEnabled,
		// CHAOS-12582.
		InvestmentRepositoryFlow: a.config.ContextFabricInvestmentSankeyEnabled,
	})
}
