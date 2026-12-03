package genkitruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// CHAOS-4632, codex round 1 finding 1 (P1): bind each versioned model-facing
// contract to a DIGEST of its own content, so changing the content without
// bumping the version is a build failure rather than a silent reuse defect.
//
// WHY THIS GUARD DID NOT EXIST AND SHOULD HAVE. Both version constants
// already carry doc comments stating the rule in as many words --
// DefaultInterpretationPromptVersion's v9 note says "any change to the
// interpolated fact-kind list is a prompt content change and must bump this
// version", and DefaultSchemaVersion's v2 note reasons at length about
// version drift. But NOTHING ENFORCED EITHER. A doc comment is not a gate,
// and this slice proved it: the interpret prompt gained five paragraphs and
// the model-output schema gained five fields, every test in the repository
// stayed green, and both constants sat unchanged.
//
// The consequence is not cosmetic. Both constants are CONJUNCTIVE ReuseKey
// dimensions (ports.go; answer_reuse.go:376,403), and the reuse lookup runs
// BEFORE Interpret -- so an unbumped version means a stored answer produced
// under the OLD prompt keeps being served after deployment, and precisely
// the questions whose interpretation the new instructions were meant to
// change get answered from a cache that predates them. That is the class
// CHAOS-3862 closed, and TestCHAOS3862_PromptVersionChangeInvalidatesStoredAnswerReuse
// proves the mechanism works -- it just could not know the version had gone
// stale.
//
// HOW TO RESPOND WHEN THIS FAILS. Do NOT update the digest on its own. Bump
// the version constant, THEN update the digest, and say in the constant's
// doc comment what changed and why -- exactly as v9 and v2 each did. The
// digest is a tripwire for a decision, not a lockfile to be refreshed.
//
// The digest covers the RENDERED prompt, not the source text, so a change
// reaching it through an interpolated vocabulary (which is how v9 itself
// came about, via contextFabricFactKindList) trips it too.
func TestVersionedModelContractsAreBoundToTheirContent(t *testing.T) {
	t.Parallel()
	// The MODEL-OUTPUT SCHEMA is bound here alongside the prompts.
	//
	// Codex round 2 caught that the first version of this guard covered
	// only the two prompt texts, even though the P1 it was written for was
	// about BOTH DefaultInterpretationPromptVersion and
	// DefaultSchemaVersion. A later interpretationOutput change without a
	// v3 -> v4 bump would have sailed through the very guard added to stop
	// exactly that, and reuse could again serve a result produced under a
	// different output contract. A guard that covers half its own finding
	// is worse than none, because it reads as coverage.
	//
	// The schema is reflected from the Go type genkit actually sends
	// (InterpretationOutputSchema, exchange_support.go), so a field added
	// to interpretationOutput trips this even though no literal schema
	// text exists in the repository to diff.
	schema, err := InterpretationOutputSchema()
	if err != nil {
		t.Fatalf("InterpretationOutputSchema: %v", err)
	}
	for _, binding := range []struct {
		name    string
		version string
		content string
		digest  string
	}{
		{
			name:    "interpretation system prompt",
			version: DefaultInterpretationPromptVersion,
			content: interpretationSystemPrompt,
			// v11 -> v12 (CHAOS-4736, seam 7): the question_family ask and
			// the family vocabulary list are REMOVED. See
			// DefaultInterpretationPromptVersion's own doc comment for what
			// changed and why a subtractive change still bumps the version.
			// v12 -> v13: the grouped_members sentence tells the model to
			// express a grouping as asked and leaves I6 to the server.
			// v14 -> v15: the requested_judgment_kind paragraph. See
			// DefaultInterpretationPromptVersion's own doc comment.
			// v15 -> v16: the fact-kind glossary and the word-to-kind
			// fact_requirements rules. See the constant's own doc comment.
			// v16 -> v17: the time rules; time_context is copied, not inferred.
			// v17 -> v18: goal cues, emphasis ends, dimension word lists, judgment-kind cues, clarification and follow-up rules.
			// v18 -> v19: the shape mapping, the flat-field restatement, the proper-name first term, the subject expression rules and the kind-word rule for requested_subject_kind.
			// v19 -> v20: rule precedence with the count rule before the share rule, the member-kind, event-member and assignee rules, more state conditions, and worked examples for the members of a named parent.
			// v21 -> v22: the status line of the fact-kind glossary lists all eight status values.
			// v22 -> v23: the investment line of the fact-kind glossary names organization among its subject kinds.
			// v23 -> v24: the reachability sentences: continuous_integration and deployments are reached through a team's or project's repositories, incidents through those repositories' deployments, and operational_deficiencies through a project's owning teams.
			// v24 -> v25: a pull_request member's status value is one of a closed set, with the review phrases mapped onto it, and two worked examples.
			// v31 -> v32: "system", "service" and "codebase" say repository.
			// v32 -> v33: the commitment glossary line says the fact lists up to 25 dated issues.
			// v34 -> v35: the frame, its subject_expression and the kind are required on the Anthropic wire; the prompt says every question carries them.
			// v35 -> v36 (CHAOS-12595): the prompt says what each window_class means.
			// v36 -> v37 (CHAOS-12632): one pull request named inside its repository keeps the repository as the subject term; two worked examples.
			// v37 -> v38 (CHAOS-12632): the same rule names GitLab merge requests; two more worked examples.
			// v38 -> v39 (CHAOS-13000): the metrics line names a team's window pull request cycle median; a rule routes a team's cycle time to metrics; a project's stays flow.
			// v39 -> v40 (CHAOS-14818): the work line names the created and last updated times; a creation date is no longer an attribute no kind holds.
			digest: "cb1649b4bbdd8cb8c2653d549237878a7d64143b6b7f3cf3dca42e3d4bf45f37",
		},
		{
			name:    "synthesis system prompt",
			version: DefaultSynthesisPromptVersion,
			content: synthesisSystemPrompt,
			// v14 -> v15: the answer_budget paragraph. The payload gained
			// the object and the prompt gained the sentence that tells the
			// model what it is for -- including that the cohort member rows
			// are charged before per_member is published, a sentence an
			// earlier revision stated while it was false. See
			// DefaultSynthesisPromptVersion's own doc comment.
			// v15 -> v16: the score_meaning/judgment_mismatch paragraph and the
			// instruction that an unrankable member is never given a ranking
			// superlative. See DefaultSynthesisPromptVersion's own doc comment.
			// v16 -> v17: the instruction to restate relevant supplied facts as
			// claimed_facts. See DefaultSynthesisPromptVersion's own doc comment.
			// v26 -> v27: the deficiency rule basis is dated by
			// rule_basis_as_of_day when present. See DefaultSynthesisPromptVersion's
			// own doc comment.
			// v27 -> v28 (CHAOS-11600): every reader-facing sentence that states a
			// derived number must carry appears, leans or suggests.
			// v28 -> v29: a comparison claims every compared subject (CHAOS-12549).
			// v29 -> v30: a fact lists its detail tables, claimed with value null
			// only when the question asks for that breakdown (CHAOS-12554).
			// v30 -> v31: a fact gives each detail table's row count, and a
			// breakdown with rows is never called unavailable (CHAOS-12887).
			// v31 -> v32: the rule says the service shows the rows beside the
			// answer, and the model is not to write that they were not supplied.
			digest: "4746c155bf85957c09f73a9f6dadc9ffb73576656f9df79e3f3fab74080720cf",
		},
		{
			name:    "interpretation model-output schema",
			version: DefaultSchemaVersion,
			content: string(schema),
			// v5 -> v6: requested_judgment_kind. See DefaultSchemaVersion's
			// own doc comment.
			// v6 -> v7: fact_requirements[].kind is an enum over the fact-kind
			// vocabulary. See DefaultSchemaVersion's own doc comment.
			// v9 -> v10: the enum gained security_alerts. See DefaultSchemaVersion's
			// own doc comment.
			// v10 -> v11: the enum gained commitment.
			digest: "61c7afb76f281a68b8422e9622df9ef558fc2f6d4359a0514e00bbefc8222ce6",
		},
	} {
		t.Run(binding.name, func(t *testing.T) {
			t.Parallel()
			sum := sha256.Sum256([]byte(binding.content))
			got := hex.EncodeToString(sum[:])
			if got != binding.digest {
				t.Errorf("the %s changed but its pinned digest did not.\n  version constant: %s\n  pinned digest:    %s\n  actual digest:    %s\n\nThis is a MODEL-FACING CONTRACT CHANGE. Each version here is a conjunctive ReuseKey dimension and the reuse lookup runs BEFORE Interpret, so leaving the version unchanged means stored answers produced under the OLD contract keep being served. Bump the version constant, THEN update this digest, and record what changed in the constant's own doc comment.",
					binding.name, binding.version, binding.digest, got)
			}
		})
	}
}
