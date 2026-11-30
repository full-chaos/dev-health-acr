package devhealthsource

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	"github.com/full-chaos/dev-health-acr/internal/contextfabric/identity"
	"github.com/full-chaos/dev-health-acr/internal/contextpacket"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

// TeamsProjectsSourceName is the Source value a TeamsProjectsSource writes.
const TeamsProjectsSourceName = "dev_health_teams_projects"

// TeamsProjectsSourceVersion is this source's own SourceVersion, independent
// of ClickHouseSourceVersion. Both the name above and this version are what
// make CHAOS-3802's acceptance criterion ("an org rebuild picks the new kinds
// up with no second migration") true for free: projectionrun checkpoints are
// keyed (org_id, source), so this source has never written a checkpoint row
// for any organization. Its first enabled tick therefore reads Cursor == ""
// and takes the full-snapshot path, with no migration and no backfill --
// whereas folding these producers into ClickHouseProjectionSource would have
// required bumping ClickHouseSourceVersion to v4 and forcing
// ErrProjectionSourceVersionChanged (a full rebuild) on every already-projected
// organization, for content none of them asked for.
//
// v2 (CHAOS-3833, embed-text spec v2 §2/§4 Layer A): queryTeams emits the
// canonicalized project_keys property the team template composes. An
// already-projected organization's team nodes carry text without it, so
// the bump forces the same deliberate rebuild ClickHouseSourceVersion v5
// forces for its own producers -- one operator action covers both.
//
// v3 (CHAOS-3916, local/trial slice; codex xhigh review finding on that
// ticket's own PR, confirmed): CHAOS-3898 rewired queryProjects onto
// identity.Derive (project.v2:<provider>:<id> canonical ids, teams_projects.go)
// and CHAOS-4108 widened queryWorkItemProjects' join
// (teams_projects_edges.go) -- BOTH producers this source, not
// ClickHouseProjectionSource, owns -- WITHOUT ever bumping this constant.
// projectionrun checkpoints are keyed (org_id, source) and compared
// independently per source (ProjectionCheckpointStore.LoadProjectionCheckpoint),
// so CHAOS-3916's own ClickHouseSourceVersion v5->v6 bump does NOTHING for
// an already-projected organization's teams/projects checkpoint: it would
// keep advancing incrementally under a stale "v2" marker forever, never
// re-deriving already-committed project/work-item-to-project rows with
// either identity change, exactly the mixed-format risk CHAOS-3916 exists
// to close. This bump is the SAME deliberate-rebuild discipline as every
// entry above, on the source that actually needed it for these two
// changes. Live-verified AT THE TIME (CHAOS-4108's own re-projection
// decision matrix, standing stack, ground-truth org 70d529e0): zero
// project.v2:-shaped nodes existed anywhere in that org's graph as of this
// bump. STALE as of CHAOS-4348: the org's graph now carries real project/
// team nodes (rebuilt under this and later source-version bumps below) --
// see docs/design/context-fabric-team-project-subjects.md §10 for what
// CHAOS-4348 found projection alone does NOT fix (retrieval reachability).
//
// v4 (CHAOS-4193): the work_item -> project edge's READ SHAPE changed --
// querySubjectProjectMemberships (formerly queryWorkItemProjects,
// teams_projects_edges.go) now reads project_membership_presence instead of
// work_items.project_id directly, and additionally projects pull_request ->
// project edges the old source could never see at all. Same deliberate-
// rebuild discipline as v2/v3: an already-projected organization's
// BELONGS_TO_PROJECT edges carry the OLD RelationshipID shape (no
// pull_request_project edges, no ValidFrom on any of them, and a gitlab
// work item's edge -- sourced from work_items.project_id directly before
// this version -- can no longer be re-derived at all, since
// project_membership_presence's column arm deliberately excludes gitlab,
// Context Fabric ruling 2026-08-24 09:55: "gitlab is not registered for
// this kind at all -- GitLab's own 'project' concept IS this schema's
// repo_id"). Incrementally advancing under the stale v3 marker would leave
// every already-projected organization holding edges neither shape fully
// describes; a full rebuild is what makes every edge unambiguously v4-shaped.
//
// v5 (CHAOS-4109): querySubjectProjectMemberships' transition arm now reads
// project_membership_transitions' FULL touch history directly
// (membershipIntervalsCTE, teams_projects_edges.go) instead of
// project_membership_presence's transition arm, which reported only the
// LATEST touch. A transition-sourced edge's RelationshipID now carries a
// ValidFrom suffix so multiple intervals for the same (subject, project)
// pair coexist as distinct graph edges, and a subject with an
// add-remove-re-add history now projects a CLOSED historical edge alongside
// its current OPEN one, where v4 projected only the open one. Same
// deliberate-rebuild discipline as v2/v3/v4: an already-projected
// organization's transition-sourced edges carry the OLD bare RelationshipID
// (no interval suffix) and would collide with, rather than coexist beside,
// a newly-derived closed interval for the same pair under incremental
// catch-up.
// v6 (CHAOS-4109 fast-follow, codex xhigh review HIGH finding, confirmed
// real): the interval rule membershipIntervalsSubquery derives changed --
// a duplicate ADD (immediately preceded by another ADD, no REMOVE between)
// no longer mints its own edge at all; it collapses into the FIRST add's
// interval (team-lead ruling 2026-08-25). An organization already
// projected under v5 that has any such sequence is still holding the OLD
// v5 shape: a spurious second edge, keyed by the duplicate touch's own
// RelationshipID, that this fix's code no longer emits and the checkpoint
// guard has no other reason to remove -- it only rebuilds on a version
// mismatch, and incremental catch-up under a stale v5 marker never
// revisits an already-committed interval. Same deliberate-rebuild
// discipline as v2-v5: a full rebuild is what retracts the now-invalid
// duplicate edge everywhere it was already projected.
//
// v7 (CHAOS-4390): queryTeams now derives Authorization.RepositorySlugs/
// ProjectIDs from the team's CURRENT ownership rows (team_repo_ownership,
// team_project_ownership -- CHAOS-4321: ownership only, never membership),
// instead of leaving both empty. An empty AuthorizationScope list is the
// shared "*"/unrestricted convention (falkorgraph's authorizationValue,
// graphrank/authorize.go's doc comment) -- correct for a genuinely
// unscoped subject, but a team's real repo/project ownership is knowable
// and this producer simply never read it, so every team in an
// already-projected organization carries the wildcard regardless of what
// it actually owns: any repository-scoped principal can see every team in
// the org, not just the ones that own something in scope. Same
// deliberate-rebuild discipline as v2-v6: an already-projected
// organization's team nodes carry the OLD wildcard authorization_repositories/
// authorization_projects attributes, and incremental catch-up under a
// stale v6 marker never revisits an already-committed team row (its own
// `teams.updated_at` did not change), so only a full rebuild replaces the
// wildcard with the real scope everywhere it was already projected.
//
// v8 (CHAOS-4542): queryProjectTeams (teams_projects_edges.go) now resolves
// team<->project ownership on PROJECT IDENTITY -- project_id, with the
// project_key match kept as a second arm -- instead of on project_key
// alone. CHAOS-4530 nulls project_key on the UUID-keyed ownership rows and
// leaves a real Linear project's projects.project_key nil by design, so the
// old key-only join matches NOTHING for Linear the moment 4530 deploys.
// Same deliberate-rebuild discipline as v2-v7, and for the sharpest reason
// yet: the OLD edges are not merely stale, they are the only edges an
// already-projected organization has, and incremental catch-up under a
// stale v7 marker never revisits an already-committed ownership interval
// (team_project_ownership.updated_at does not move just because this
// producer's join did). Without this bump the fix would land, deploy, and
// change nothing for every organization already projected -- the exact
// silent no-op the v3 entry above exists to remember.
// v8 -> v9 (CHAOS-4565), and this one is a MIGRATION, not a shape change.
//
// The retraction machinery below fixes the FUTURE: from v9 on, an ownership
// row that becomes suppressed has its OWNED_BY_TEAM edge tombstoned on the
// next incremental tick, with no rebuild and no checkpoint reset. It cannot
// fix the PAST, and the reason is worth stating precisely because it is the
// same trap the v8 entry above records. An edge that went stale BEFORE this
// deploy went stale without moving its own group's watermark past the
// organization's checkpoint -- that is exactly why it was never retracted --
// so an incremental catch-up under a v8 marker would never revisit it. The
// already-live stale edges are unreachable to the very mechanism that
// removes them.
//
// The bump is the only thing that clears them, and it is a one-time cost
// paid once per organization, exactly as v7 -> v8 paid it. Note what this
// does NOT mean: the rebuild is not how retraction works, it is how the
// backlog is drained. CHAOS-4565's acceptance -- "no rebuild is required,
// and no checkpoint is reset" -- is about the steady state after this
// deploy, and that path is rebuild-free.
//
// v9 -> v10 (CHAOS-4566, codex round-2 finding P2, ARGUED and confirmed
// against this file's own precedent): arm D adds a SECOND retraction shape
// -- an ambiguous key arriving via project_ref rather than the ownership
// row's own project_key -- but a new UNION arm is not a new write. Exactly
// the v8->v9 trap: an organization already caught up under a v9 checkpoint
// has ownership rows whose project_ref-carried key was ALREADY ambiguous
// before this deploy, and neither that row's own updated_at nor the
// colliding project's project_updated_at moved on deploy day, so
// row_watermark never crosses the existing checkpoint and arm D is
// unreachable for every one of them -- forever, without this bump.
//
// The steady state after this deploy (a NEW collision arriving
// post-deploy) is already rebuild-free -- proved, for the project_ref
// shape specifically, by
// subRetractsAnEdgeWhoseAmbiguousKeyArrivesViaProjectRef's second tick,
// which starts from the FIRST tick's own cursor rather than a reset one,
// the same discipline subRetractsAnEdgeWhoseKeyBecomesAmbiguous already
// used for arm C. This bump is only for the backlog that predates the
// deploy.
//
// v10 -> v11 (CHAOS-5675): a project entity gains an alias derived from its
// own URL, beside its provider key. It is a shape change on rows whose own
// updated_at does not move when the producer starts deriving it, so an
// organization already caught up under a v10 checkpoint never re-reads those
// projects and never gains the alias -- the same unreachable-backlog trap the
// v8 and v10 entries above record. The bump drains that backlog once per
// organization; a project whose row changes afterwards picks up its alias on
// the ordinary incremental tick.
//
// v11 -> v12 (CHAOS-6561): a NEW edge family -- repository -> team
// OWNED_BY_TEAM, projected from team_repo_ownership by queryRepositoryTeams
// (teams_projects_edges.go). Same unreachable-backlog trap as v8/v10/v11: an
// organization caught up under a v11 checkpoint already holds ownership rows
// whose own updated_at will never move just because a producer now reads
// them, so the incremental cursor would never reach them and the graph would
// keep having no repository<->team edge at all. The bump forces the one
// rebuild that projects the backlog; ownership rows written afterwards reach
// the graph on the ordinary incremental tick (team_repo_ownership is now a
// registered table in teamsProjectsTables, so its watermark is walked).
//
// v12 -> v13 (CHAOS-7119): repository -> team edges now also project
// ownership rows with a NULL repo_id, resolved by (org, provider,
// lower(repo)) against repos with the one rule the fact reads use
// (ownershipresolve, CHAOS-7073 K11). Same unreachable-backlog trap as
// v8/v10/v11/v12: rows omitted before this deploy carry an updated_at that
// never moves and is already behind an organization's checkpoint watermark,
// so incremental catch-up never re-reads them and the name-only teams (every
// GitHub team-autoimport row) keep having no repository edge. The bump forces
// the one rebuild that projects that backlog; the steady state after it is
// rebuild-free (a new row, or a repos row arriving later with a newer
// last_synced, reaches the graph on the ordinary incremental tick).
//
// v13 -> v14 (CHAOS-7139): a team owning more than 200 repositories was
// quarantined (entity authorization list above the generic 200 bound) and its
// team_repo_ownership edges dropped as endpoint_entity_quarantined. The
// entity bound is now 5000 (contracts/v1 ContextFabricEntityAuthorizationRepositoryMax).
// Those teams' rows carry an updated_at already behind the checkpoint
// watermark, so incremental catch-up never re-reads them; the bump forces the
// one rebuild that projects them.
//
// v14 -> v15 (CHAOS-7130): the team's authorization_repositories list is now
// built from RESOLVED ownership (ownershipresolve strict mode, canonical repos
// slug) instead of the raw repo_full_name values -- ghost names, globs and
// wrong-provider names leave the list, case variants and name+id duplicates
// collapse to one slug. Admission changes in BOTH directions vs v14: narrows
// (canonical slug / repo_id-wins / ghost, glob and wrong-provider names) and
// widens where one source stays open after another closes (the list is now
// derived from the edge's own per-(provider, repository, team, source) latest
// rows, so it equals the open edge set). The edge also stops reading
// future-dated assertions (the as-of-now arm moved into the shared source).
// An already-projected
// team node keeps its old raw list until its entity is re-projected, and its
// team row / ownership rows carry an updated_at already behind the checkpoint
// watermark, so only a full rebuild replaces it.
//
// v15 -> v16 (CHAOS-7242): falkorgraph's referenced team/project endpoint stubs
// no longer inherit a relationship's one-repository authorization scope (they
// carry a fail-closed sentinel until the canonical entity merges). The stub
// MERGE writes attrs ON CREATE only, so a stub created by an earlier build
// keeps its old scope in a graph that is merely re-projected on top. A
// REBUILD starts from an EMPTY graph (legacy: PurgeOrganization deletes the org
// graph, projectionrun/coordinator.go performRebuild; lifecycle: a build-aside
// epoch graph, beginLifecycleBuild), so it is the heal.
//
// What the bump actually forces: the next teams/projects batch this source
// produces under v16 is refused with ErrProjectionSourceVersionChanged
// (projector.go) until the org is rebuilt. It does NOT make the graph epoch
// activation check the source version, so it does not cover (a) a lifecycle
// ROLLBACK that restores a pre-v16 grace epoch, (b) a resumed build that flips
// with a source already marked terminal at a pre-v16 version, or (c) a dormant
// or disabled teams/projects source, which produces no batch for the guard to
// refuse (freshness only logs that a rebuild is required). All three return to
// the pre-#740 baseline (legacy stubs keep their old scope); the class fix (an
// activation-time version guard on flip/resume/rollback) is lifecycle work,
// follow-up filed separately. Operationally: after the forced rebuild, prove the
// active epoch's recorded source version and retire the pre-v16 grace epoch
// (RUNBOOK-REV21-7242); roll back across v16 by helm rollback only.
//
// v16 -> v17 (CHAOS-7252): work item -> team and project -> team edges cite
// ".v2" evidence refs (the attribution row's full key; the ownership group
// with its source), each component escaped, instead of the retired bare-':'
// joins. Already-projected edges carry the retired refs; the bump forces the
// rebuild that re-mints them.
//
// v17 -> v18: a duplicate project-membership ADD now retracts the interval it
// would have opened (a late earlier ADD makes the later projected ADD a
// duplicate). Builds before v18 left both intervals open, and the trailing
// overlap that re-reads a row is finite, so only the rebuild clears an
// already-projected superseded interval.
// v18 -> v19: work item -> team edges now include the co-owner attribution
// rows (is_primary = 2), one edge per team, and the page key carries the team.
// Edges projected before v19 lack the co-owner teams; only the rebuild adds them.
//
// v19 -> v20: an inactive team (teams.is_active = 0) is not an edge end and not
// an identity claimant: the work item, project and repository edges to a team
// join only active team rows. Edges projected before v20 still point at the
// retired team id of a team-id carry; only the rebuild removes them.
//
// v20 -> v21: project -> team and repository -> team ownership edges carry no
// start. team_*_ownership.valid_from is the sync stamp of the assertion, not
// the start of ownership, so the edges projected before v21 hide a synced
// ownership from every graph read of a window that ended before the stamp;
// only the rebuild clears their stored start.
//
// v21 -> v22 (CHAOS-9794): a work item -> team edge is retracted by a
// relationship tombstone when its attribution stops qualifying (the row leaves
// is_primary 1/2). A deactivated team still leaves its edges open (v20). Edges
// that went stale before v22 are only cleared by the rebuild.
//
// v22 -> v23: a team the source proved gone at its provider (teams.gone_at)
// carries a gone_at property, so a read of the team can flag it. Only the
// rebuild gives the teams already projected the property.
const TeamsProjectsSourceVersion = "devhealthsource.teams_projects.v23"

// teamsProjectsTables is this source's bounded coverage. Both tables were
// already canonical Dev Health data; neither introduces a new ingest path.
//
// Deliberately NOT read here, with the reason each was ruled out against
// live data (org 70d529e0-3c06-4597-8480-794fd02328b6, 2026-08-13):
//
//   - work_unit_membership: its node_type values are issue/pr/commit and its
//     category_kind values are theme/subcategory. It is work-unit THEME
//     clustering, not team or project membership -- so the work_unit_id
//     (SHA space) vs work_item_id (linear:CHAOS-xxxx space) hazard around it
//     never arises here, because it is not a source for either kind.
//   - team_memberships: there is no person/member SubjectKind to point an
//     edge at. (It is also append-per-sync: 1526 rows collapse to 4 distinct
//     (team_id, member_id) pairs.)
//   - projects.team_ids: the provider's own native team id space. Live, the
//     Linear projects carry ca148f86-…, while that team's teams.id is CHAOS
//     and its teams.team_uuid is 3d89b2cf-… -- the array matches NEITHER, so
//     it cannot carry a project->team edge.
//
// devhealthschema:not-a-production-replica this is the PRODUCER REGISTRY for the CHAOS-3802
// subjects -- the same table-to-query pairing tables.go holds for the
// original producers. It mirrors no column type, engine or sort key, so it
// cannot drift from production the way a rival schema declaration would;
// devhealthschema stays the only physical source for these four tables.
//
// teamsProjectsTables is built per source rather than declared as a package
// var so the ownership producer can be handed a real logger (it omits
// ambiguous project keys and must say so) without a package-level global or
// shared mutable state -- the coordinator projects organizations
// concurrently, so a shared counter would be a race.
//
// ingest pages team_project_ownership and project_membership_presence on
// their ingest columns (ops migrations 099 and 100) instead of their
// provider/event times.
func teamsProjectsTablesFor(omissions *ambiguityLedger, presence *presenceTelemetryLedger, teamAuth *teamAuthorizationLedger, repoOwnership *repositoryOwnershipLedger, ingest bool) []entityTable {
	return []entityTable{
		{name: "teams", carry: true, dimension: true, query: teamsQuery(teamAuth), subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectTeam}},
		{name: "projects", carry: true, dimension: true, query: queryProjects, subjectKinds: []contractsv1.ContextFabricSubjectKind{contractsv1.ContextFabricSubjectProject}},
		{name: "project_membership_presence", carry: true, query: subjectProjectMembershipsQuery(presence, ingest)},
		{name: "work_item_team_attributions", carry: true, query: workItemTeamsQuery(presence)},
		{name: "team_project_ownership", carry: true, query: projectTeamsQuery(omissions)},
		// CHAOS-6561: repository -> team OWNED_BY_TEAM, the ownership edge
		// team_repo_ownership carries (queryTeams reads the same table only
		// for a team's authorization scope).
		{name: "team_repo_ownership", carry: true, query: repositoryTeamsQuery(repoOwnership)},
	}
}

// teamsProjectsTables is teamsProjectsTablesFor on the pre-migration cursor
// columns.
func teamsProjectsTables(omissions *ambiguityLedger, presence *presenceTelemetryLedger, teamAuth *teamAuthorizationLedger, repoOwnership *repositoryOwnershipLedger) []entityTable {
	return teamsProjectsTablesFor(omissions, presence, teamAuth, repoOwnership, false)
}

// TeamsProjectsSource is the canonical Dev Health ProjectionSource for Team
// and Project subjects (CHAOS-3802). Both kinds were already members of
// ContextFabricSubjectKind and both were already declared by fact providers;
// they were simply never projected, so no team or project subject could ever
// resolve and every team-scoped fact provider stayed dark.
type TeamsProjectsSource struct {
	client  contextpacket.ClickHouseQueryClient
	enabled bool
	now     func() time.Time
	logger  *slog.Logger

	// overlap and window (CHAOS-7263): the trailing late-arrival re-read.
	overlap time.Duration
	window  *windowMemo
	// windowInterval is the pause between window passes (WithWindowPassInterval).
	windowInterval time.Duration
	// windowCarry serves complete tables' next window pages from memory within one call (WithWindowCarry).
	windowCarry bool

	// ingest caches whether the ingest columns exist (ingest_probe.go).
	ingest ingestProbe

	// omissionsMu guards omissions, which accumulates ambiguity telemetry
	// per organization ACROSS the pages of a source run. The coordinator
	// projects organizations concurrently, so this is genuinely shared state.
	omissionsMu sync.Mutex
	omissions   map[string]*ambiguityLedger

	// presenceMu guards presence, CHAOS-4193's own run-scoped telemetry for
	// the project_membership_presence read (rows read by source/subject_kind,
	// rows dropped for an unresolved or ambiguous (provider, project_id)) --
	// same per-organization, accumulate-across-pages discipline as omissions.
	presenceMu sync.Mutex
	presence   map[string]*presenceTelemetryLedger

	// teamAuthMu guards teamAuth, CHAOS-4390's own run-scoped telemetry for
	// how many teams got a real ownership-derived authorization_repositories
	// scope versus the shared wildcard fallback -- same per-organization,
	// accumulate-across-pages discipline as omissions/presence.
	teamAuthMu sync.Mutex
	teamAuth   map[string]*teamAuthorizationLedger

	// repoOwnershipMu guards repoOwnership, CHAOS-6561's run-scoped
	// telemetry for the repository -> team ownership edge (asserted, closed,
	// inferred, orphan-scoped, NULL-repo_id omitted) -- same per-organization,
	// accumulate-across-pages discipline as omissions/presence/teamAuth.
	repoOwnershipMu sync.Mutex
	repoOwnership   map[string]*repositoryOwnershipLedger

	// consumedMu guards consumed, which memoises the furthest cursor a
	// NextProjectionBatch call proved holds nothing publishable, per
	// organization. ConsumedWithoutPublishing hands it to the worker.
	consumedMu sync.Mutex
	consumed   map[string]consumedProgress

	// censusMu guards census, CHAOS-4566's per-organization cache of the
	// catalog ambiguity fact for one source run -- same run-scoped-not-
	// page-scoped discipline as omissions/presence/teamAuth. Without it, an
	// oversized backfill reissued the org-wide `projects FINAL` scan on
	// every PAGE (NextProjectionBatch is one call per page) even though the
	// fact it establishes -- "this organization has N ambiguous keys" --
	// cannot change within a run.
	censusMu sync.Mutex
	census   map[string]*catalogCensus
}

// catalogCensus memoises one organization's ambiguous-key catalog count
// (CHAOS-4566) for the run. done is set only AFTER a successful query: a
// failed attempt must not be cached as a permanent zero, or a transient
// ClickHouse error on page one would silence every later page's chance to
// report a real ambiguity.
type catalogCensus struct {
	done bool
}

// censusFor returns this organization's census cache, starting a fresh one
// when the run starts from scratch -- the identical boundary ledgerFor
// already uses for the ambiguity ledger, so the two caches share one
// lifetime definition instead of drifting into two.
func (s *TeamsProjectsSource) censusFor(orgID string, fromScratch bool) *catalogCensus {
	s.censusMu.Lock()
	defer s.censusMu.Unlock()
	if s.census == nil {
		s.census = map[string]*catalogCensus{}
	}
	if fromScratch || s.census[orgID] == nil {
		s.census[orgID] = &catalogCensus{}
	}
	return s.census[orgID]
}

// consumedProgress is a memo, never a source of truth. It records the cursor
// a call advanced to AND the checkpoint cursor it started from, so
// ConsumedWithoutPublishing can refuse a memo that does not belong to the
// checkpoint being asked about -- a stale memo must never move a cursor.
type consumedProgress struct{ from, to string }

// ConsumedWithoutPublishing implements contextfabric.ProjectionProgress.
//
// The memo comes from the immediately preceding NextProjectionBatch call for
// this organization, which is safe because the coordinator holds a
// single-flight advisory lock per organization -- the same guarantee
// ProjectionWorker.RunOnce's own source-version claim relies on. The
// from-cursor check makes that safety explicit rather than assumed: a memo
// recorded against a different checkpoint is discarded, so the worst case is
// a lost optimisation, never a skipped row.
//
// The memo is consumed on read. If the worker's CAS then fails, the next tick
// simply re-derives the same progress by re-reading the same rows.
func (s *TeamsProjectsSource) ConsumedWithoutPublishing(_ context.Context, checkpoint contextfabric.ProjectionCheckpoint) (contextfabric.ConsumedProgress, bool, error) {
	if s == nil || !s.enabled {
		return contextfabric.ConsumedProgress{}, false, nil
	}
	orgID := strings.TrimSpace(checkpoint.OrgID)
	s.consumedMu.Lock()
	defer s.consumedMu.Unlock()
	progress, ok := s.consumed[orgID]
	if !ok {
		return contextfabric.ConsumedProgress{}, false, nil
	}
	delete(s.consumed, orgID)
	if progress.from != checkpoint.Cursor || progress.to == "" || progress.to == checkpoint.Cursor {
		return contextfabric.ConsumedProgress{}, false, nil
	}
	return contextfabric.ConsumedProgress{NextCursor: progress.to, SourceVersion: TeamsProjectsSourceVersion}, true, nil
}

// forgetConsumed drops any memo for this organization.
//
// Called at the START of a from-scratch call and whenever a call returns a
// batch, which together enforce the memo's whole invariant: a memo may exist
// ONLY for a call that published nothing from the checkpoint it names.
//
// Both halves close real holes (CHAOS-3802, self-found then sharpened by codex
// round-4 F2). noteConsumed fires on the skip path, but a LATER iteration of
// the same paging loop can find payload and return a batch -- leaving behind a
// memo that claims "published nothing" about a call that published something.
// Separately, Coordinator.Rebuild purges the backend and resets the checkpoint
// to an empty cursor, and a surviving memo recorded at an empty cursor would
// then match the post-rebuild checkpoint exactly and skip a backfill the purge
// made mandatory.
//
// Clearing on from-scratch is what makes a rebuild safe without a new
// persisted discriminator: a reset is observable as Cursor == "", so the very
// next call drops the memo before any progress can be offered. A rebuild
// generation counter would cover the same hazard but needs a new durable
// checkpoint field -- schema, contract and migration -- for a condition
// existing state already marks unambiguously. The source-version binding
// (ConsumedProgress.SourceVersion) covers the orthogonal producer-identity
// hazard, so between them no window is left for one discriminator to close.
func (s *TeamsProjectsSource) forgetConsumed(orgID string) {
	s.consumedMu.Lock()
	defer s.consumedMu.Unlock()
	delete(s.consumed, strings.TrimSpace(orgID))
}

func (s *TeamsProjectsSource) recordConsumed(fromCursor string) func(orgID, cursor string) {
	return func(orgID, cursor string) {
		s.consumedMu.Lock()
		defer s.consumedMu.Unlock()
		if s.consumed == nil {
			s.consumed = map[string]consumedProgress{}
		}
		s.consumed[strings.TrimSpace(orgID)] = consumedProgress{from: fromCursor, to: cursor}
	}
}

// ambiguityLedger counts DISTINCT ambiguous (provider, project_key) keys
// whose ownership edges were omitted, accumulated over a source run rather
// than per page (CHAOS-3802 codex round-2 F3).
//
// Both properties were wrong before and both understated the signal. The
// count was keyed by team_id:source, so several distinct ambiguous keys
// collapsed into one; and it was page-scoped, so a multi-page catch-up
// reported each page's slice instead of the run's total. Understated
// omission telemetry reads as health -- measurement failing toward fine.
type ambiguityLedger struct {
	mu          sync.Mutex
	teamEdges   int
	conflicts   map[string]struct{}
	retractions map[retractionReason]int
}

// addConflict records an ownership row whose project_id and project_key
// resolve to DIFFERENT projects. Kept separate from the ambiguous-key set
// because the two are different operator questions: an ambiguous key means
// "this key names several projects", a conflicting identity means "this ROW
// names two projects and disagrees with itself". Collapsing them into one
// number would tell an operator that something was dropped without saying
// which kind of wrong the data is.
func (l *ambiguityLedger) addConflict(provider, rowKey string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conflicts == nil {
		l.conflicts = map[string]struct{}{}
	}
	l.conflicts[provider+"\x00"+rowKey] = struct{}{}
}

func (l *ambiguityLedger) conflictCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.conflicts)
}

// addRetraction counts one OWNED_BY_TEAM edge RETRACTED by a tombstone
// (CHAOS-4565), under the closed reason vocabulary retractionReason
// declares. Kept on this ledger, and therefore on the same run-scoped
// lifetime, because a retraction is the OUTCOME of the suppression this
// ledger already counts: an operator reading "N conflicting identities
// suppressed" needs "and M edges were withdrawn as a result" beside it, not
// in a differently-scoped counter they have to align by hand.
//
// A COUNT PER REASON, never a set of ids. addConflict de-duplicates because
// its question is "how many DISTINCT ownership rows disagree"; this one
// counts EVENTS, because its question is "how much of the graph did this
// tick remove", and two retractions of the same edge across two ticks are
// two removals, not one. Both are org-hashed at the log boundary and carry
// no project id, key, team id or row key.
func (l *ambiguityLedger) addRetraction(reason retractionReason) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.retractions == nil {
		l.retractions = map[retractionReason]int{}
	}
	l.retractions[reason]++
}

// retractionCount reports the retractions recorded for one reason.
func (l *ambiguityLedger) retractionCount(reason retractionReason) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.retractions[reason]
}

// ledgerFor returns this organization's ledger, starting a fresh one when the
// run starts from scratch (an empty cursor -- a first projection or a
// post-rebuild reset). That is what bounds "a source run": totals accumulate
// across every page of one catch-up and reset when a new one begins, rather
// than growing forever in a long-lived process.
func (s *TeamsProjectsSource) ledgerFor(orgID string, fromScratch bool) *ambiguityLedger {
	s.omissionsMu.Lock()
	defer s.omissionsMu.Unlock()
	if s.omissions == nil {
		s.omissions = map[string]*ambiguityLedger{}
	}
	if fromScratch || s.omissions[orgID] == nil {
		s.omissions[orgID] = &ambiguityLedger{}
	}
	return s.omissions[orgID]
}

// teamAuthorizationLedger (CHAOS-4390) counts, over one source run, how many
// team rows queryTeams scanned were ADMITTED a real, ownership-derived
// authorization_repositories scope (admitted > 0 owned repositories) versus
// how many were DENIED one -- noTeamOwnershipSentinel's doc comment below --
// because this organization's team_repo_ownership carries no CURRENT row
// for that team (denied). Diagnosability from the run's own artifacts
// (AGENTS.md telemetry-same-change rule): without this, an organization
// where every team is denied -- because it genuinely has no ownership data
// yet (the CHAOS-4365 gap), not because of a code defect -- is
// indistinguishable from one where the join itself silently stopped
// matching. Same run-scoped-not-page-scoped discipline as ambiguityLedger
// (CHAOS-3802 codex round-2 F3).
type teamAuthorizationLedger struct {
	mu       sync.Mutex
	admitted int
	denied   int
	// quarantined counts team rows skipped at the producer because the id is
	// blank or has surrounding whitespace.
	quarantined int
	// large (CHAOS-7139) holds teams whose owned-repository list is above the
	// generic 200 bound (team id -> count), so an operator can see a big team
	// is being projected under the widened entity bound, or (count above
	// ContextFabricEntityAuthorizationRepositoryMax) will fail closed.
	large  map[string]int
	warned map[string]int
}

// recordLarge notes a team whose owned-repository count exceeds the generic
// authorization bound.
func (l *teamAuthorizationLedger) recordLarge(teamID string, owned int) {
	if l == nil || owned <= 200 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.large == nil {
		l.large = map[string]int{}
	}
	l.large[teamID] = owned
}

// unwarnedLargeTeams returns the large teams not yet reported at this owned
// count and marks them reported: one Warn per team per run (a multi-page
// catch-up must not repeat it on every page), again only if the count changes.
func (l *teamAuthorizationLedger) unwarnedLargeTeams() map[string]int {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.warned == nil {
		l.warned = map[string]int{}
	}
	out := map[string]int{}
	for k, v := range l.large {
		if l.warned[k] != v {
			out[k] = v
			l.warned[k] = v
		}
	}
	return out
}

func (l *teamAuthorizationLedger) record(hasOwnedRepositories bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if hasOwnedRepositories {
		l.admitted++
	} else {
		l.denied++
	}
}

func (l *teamAuthorizationLedger) recordQuarantinedID() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.quarantined++
}

func (l *teamAuthorizationLedger) quarantinedIDs() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.quarantined
}

// teamIDQuarantined reports a team id the hosted evidence route would refuse
// (blank, or with surrounding whitespace). The producer never mints it, so no
// entity, edge or ref names a team the route cannot expand.
func teamIDQuarantined(id string) bool {
	return id == "" || strings.TrimSpace(id) != id
}

func (l *teamAuthorizationLedger) counts() (admitted, denied int) {
	if l == nil {
		return 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.admitted, l.denied
}

// teamAuthLedgerFor mirrors ledgerFor exactly, for the team-authorization
// telemetry ledger instead of the ownership-omission one.
func (s *TeamsProjectsSource) teamAuthLedgerFor(orgID string, fromScratch bool) *teamAuthorizationLedger {
	s.teamAuthMu.Lock()
	defer s.teamAuthMu.Unlock()
	if s.teamAuth == nil {
		s.teamAuth = map[string]*teamAuthorizationLedger{}
	}
	if fromScratch || s.teamAuth[orgID] == nil {
		s.teamAuth[orgID] = &teamAuthorizationLedger{}
	}
	return s.teamAuth[orgID]
}

// logTeamAuthorizationTelemetry surfaces the admitted-versus-denied-by-
// ownership split once per batch, unconditionally (CHAOS-4193's
// logPresenceTelemetry convention: a zero split is itself informative, e.g.
// an organization with zero admitted denies every team and that should be
// visible, not silently absent). Carries counts and the org id only --
// never a team id or name.
func logTeamAuthorizationTelemetry(ctx context.Context, logger *slog.Logger, orgID string, ledger *teamAuthorizationLedger, edgesQuarantined int) {
	if logger == nil {
		return
	}
	// Codex round-1 finding: truly unconditional, matching this doc
	// comment's own claim -- a zero/zero run (this tick touched no team
	// rows at all, e.g. an org with no teams, or a page with none) is
	// itself informative and must not read as "telemetry never ran".
	admitted, denied := ledger.counts()
	quarantined := ledger.quarantinedIDs()
	logger.InfoContext(ctx, "devhealthsource team authorization scoped by ownership",
		"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
		"teams_admitted_by_ownership", admitted,
		"teams_denied_no_ownership_data", denied,
		"teams_id_quarantined", quarantined,
		"team_edges_id_quarantined", edgesQuarantined)
	if quarantined > 0 || edgesQuarantined > 0 {
		logger.WarnContext(ctx, "devhealthsource quarantined team rows and edges whose team id is blank or has surrounding whitespace",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"teams_id_quarantined", quarantined, "team_edges_id_quarantined", edgesQuarantined)
	}
	// CHAOS-7139: one Warn per team above the generic 200 bound. Team id and
	// counts only (ids are canonical, never names). Sorted for stable output.
	large := ledger.unwarnedLargeTeams()
	ids := make([]string, 0, len(large))
	for id := range large {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		owned := large[id]
		overBound := owned > contractsv1.ContextFabricEntityAuthorizationRepositoryMax
		reason := ""
		if overBound {
			reason = quarantineAuthorizationRepositoriesExceeded
		}
		logger.WarnContext(ctx, "devhealthsource team owns more repositories than the generic authorization bound",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"team_id", contextfabric.SanitizeLogAttr(id), "owned_repositories", owned,
			"generic_bound", 200, "entity_bound", contractsv1.ContextFabricEntityAuthorizationRepositoryMax,
			"fail_closed_sentinel", overBound, "reason", contextfabric.SanitizeLogAttr(reason))
	}
}

// repositoryOwnershipLedger (CHAOS-6561) accumulates queryRepositoryTeams'
// outcomes over one source run -- same run-scoped-not-page-scoped discipline
// as ambiguityLedger: edges asserted (and how many of those are closed or
// inferred), edges scoped to the orphan sentinel because their repo_id has no
// repos row (yet: the repos row's last_synced is in queryRepositoryTeams'
// watermark, so its later arrival re-emits the edge with the real slug), and
// groups OMITTED because repo_id is NULL and no repos row matches the name
// (CHAOS-7119: a NULL repo_id that DOES match by name is an ordinary edge).
// The omission count is what keeps an unresolved row from being a silent
// drop: an operator reading "0 edges" must be able to tell "no ownership
// data" from "ownership rows the graph cannot represent".
type repositoryOwnershipLedger struct {
	mu         sync.Mutex
	teamEdges  int
	asserted   int
	closed     int
	inferred   int
	orphaned   int
	unresolved map[string]struct{}
}

func (l *repositoryOwnershipLedger) recordAsserted(open, inferred bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asserted++
	if !open {
		l.closed++
	}
	if inferred {
		l.inferred++
	}
}

func (l *repositoryOwnershipLedger) recordOrphanedRepository() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.orphaned++
}

// recordUnresolved keys on the GROUP (provider, team, source) -- the
// unresolved rows' group, since their repo_key is empty -- so a page boundary
// re-reading the same group cannot double-count it.
func (l *repositoryOwnershipLedger) recordUnresolved(provider, teamID, source string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unresolved == nil {
		l.unresolved = map[string]struct{}{}
	}
	l.unresolved[identity.JoinSegments(provider, teamID, source)] = struct{}{}
}

func (l *repositoryOwnershipLedger) counts() (asserted, closed, inferred, orphaned, unresolved int) {
	if l == nil {
		return 0, 0, 0, 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asserted, l.closed, l.inferred, l.orphaned, len(l.unresolved)
}

// repositoryOwnershipLedgerFor mirrors ledgerFor exactly.
func (s *TeamsProjectsSource) repositoryOwnershipLedgerFor(orgID string, fromScratch bool) *repositoryOwnershipLedger {
	s.repoOwnershipMu.Lock()
	defer s.repoOwnershipMu.Unlock()
	if s.repoOwnership == nil {
		s.repoOwnership = map[string]*repositoryOwnershipLedger{}
	}
	if fromScratch || s.repoOwnership[orgID] == nil {
		s.repoOwnership[orgID] = &repositoryOwnershipLedger{}
	}
	return s.repoOwnership[orgID]
}

// logRepositoryOwnershipTelemetry reports the run's repository->team edge
// outcomes once per batch. The INFO line is unconditional (a zero line is
// itself informative: an organization whose ownership rows produce no edge
// must be visible, not silently absent). The WARN line fires only when rows
// were omitted or scoped to the orphan sentinel. Counts and the hashed org id
// only -- never a repository name, repo id or team id.
func logRepositoryOwnershipTelemetry(ctx context.Context, logger *slog.Logger, orgID string, ledger *repositoryOwnershipLedger) {
	if logger == nil {
		return
	}
	asserted, closed, inferred, orphaned, unresolved := ledger.counts()
	logger.InfoContext(ctx, "devhealthsource projected repository ownership edges",
		"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
		"repository_team_edges_asserted", asserted,
		"repository_team_edges_closed", closed,
		"repository_team_edges_inferred", inferred,
		"repository_team_edges_orphaned_repository", orphaned,
		"repository_team_groups_unresolved", unresolved)
	if unresolved > 0 || orphaned > 0 {
		logger.WarnContext(ctx, "devhealthsource repository ownership rows the graph cannot fully represent",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"reason", "team_repo_ownership.repo_id is NULL and no repos row matches its (provider, name) (no repository node; omitted), or repo_id names no repos row (edge scoped to the orphaned-repository sentinel)",
			"repository_team_groups_unresolved", unresolved,
			"repository_team_edges_orphaned_repository", orphaned)
	}
}

// presenceTelemetryLedger accumulates CHAOS-4193's own read-shape telemetry
// for one source run: how many project_membership_presence rows this
// producer read, broken down by (source, subject_kind), and how many were
// dropped because (provider, project_id) did not resolve to EXACTLY ONE
// `projects` row. The two failure shapes are counted separately --
// "unresolved" (zero matches) and "ambiguous" (more than one) -- rather
// than folded into one number, because an operator reading this run's log
// needs to tell "nothing ever wrote this project" from "two projects claim
// the same id" apart; conflating them is exactly the kind of measurement
// that reads as one health signal while hiding two different causes.
//
// Same run-scoped-not-page-scoped discipline as ambiguityLedger (CHAOS-3802
// codex round-2 F3): understated telemetry reads as health.
//
// unresolved/ambiguous carry BOTH a distinct-key set and a plain row count
// (codex xhigh review R1, Medium): the set alone answers "how many DIFFERENT
// bad (provider, project_id) values did this run hit", which is what an
// operator acts on, but it silently equals 1 whether that one bad value
// dropped a single row or fanned out across thousands -- exactly the
// "understated telemetry reads as health" failure this ledger's own sibling
// (ambiguityLedger) was built to close, reached from the other direction.
// The two numbers answer different questions and both are logged.
type presenceTelemetryLedger struct {
	mu             sync.Mutex
	teamEdges      int
	reads          map[string]int      // "source\x00subject_kind" -> rows read
	unresolved     map[string]struct{} // distinct "provider\x00project_id" with zero projects matches
	unresolvedRows int                 // total ROWS dropped for an unresolved key (can exceed len(unresolved))
	ambiguous      map[string]struct{} // distinct "provider\x00project_id" with >1 projects matches
	ambiguousRows  int                 // total ROWS dropped for an ambiguous key (can exceed len(ambiguous))
	// malformedTouch/malformedTouchRows (CHAOS-4109) count
	// membershipIntervalsSubquery's is_malformed rows -- a REMOVE touch with
	// no prior ADD to close (either the very first tracked touch of a
	// (subject, project) pair, or a second REMOVE with nothing reopened in
	// between; see that subquery's own doc comment). Same distinct-key/
	// row-count split as unresolved/ambiguous above, for the same reason:
	// one bad touch sequence can recur across many re-syncs of the same
	// pair.
	malformedTouch     map[string]struct{} // distinct "provider\x00project_id" with a dangling-REMOVE touch
	malformedTouchRows int                 // total ROWS skipped for a dangling-REMOVE touch
	// duplicateAdd/duplicateAddRows (CHAOS-4109, team-lead ruling
	// 2026-08-25) count membershipIntervalsSubquery's is_duplicate_add rows
	// -- an ADD touch immediately preceded by another ADD, no REMOVE
	// between. NOT malformed: #1896's discard-and-replay path and an
	// ordinary re-sync of an unchanged board membership both legitimately
	// produce this for a subject that never left, so it is a continuation
	// of the already-open interval (attribution keeps working, unlike a
	// malformed touch) -- but still counted, never silently absorbed.
	duplicateAdd     map[string]struct{} // distinct "provider\x00project_id" with a duplicate-ADD touch
	duplicateAddRows int                 // total ROWS collapsed for a duplicate-ADD touch
	// workItemTeamCollapsed counts work_item_team_attributions rows folded
	// into another row of the same (work item, team) by queryWorkItemTeams.
	// Only qualifying rows (primary or co-owner) are counted: a candidate row
	// grouped into the pair is neither an edge nor a collapse.
	workItemTeamCollapsed int
	// workItemTeamRetracted counts the work item team tombstones the built
	// batches carry (recordWorkItemTeamRetractions). A tombstone for an edge
	// that was never projected is a no-op, so this is an upper bound on edges
	// removed, not on tombstones emitted.
	workItemTeamRetracted int
	// membership is the page-level record of the read
	// (membership_read_telemetry.go).
	membership membershipReadLedger
	// tables is the same record for every other table of the cursor
	// (table_read_telemetry.go).
	tables tableReadLedger
}

func (l *presenceTelemetryLedger) recordRead(source, subjectKind string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reads == nil {
		l.reads = map[string]int{}
	}
	l.reads[source+"\x00"+subjectKind]++
}

func (l *presenceTelemetryLedger) recordUnresolved(provider, projectID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unresolved == nil {
		l.unresolved = map[string]struct{}{}
	}
	l.unresolved[provider+"\x00"+projectID] = struct{}{}
	l.unresolvedRows++
}

func (l *presenceTelemetryLedger) recordAmbiguous(provider, projectID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ambiguous == nil {
		l.ambiguous = map[string]struct{}{}
	}
	l.ambiguous[provider+"\x00"+projectID] = struct{}{}
	l.ambiguousRows++
}

func (l *presenceTelemetryLedger) recordMalformedTouch(provider, projectID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.malformedTouch == nil {
		l.malformedTouch = map[string]struct{}{}
	}
	l.malformedTouch[provider+"\x00"+projectID] = struct{}{}
	l.malformedTouchRows++
}

func (l *presenceTelemetryLedger) recordDuplicateAdd(provider, projectID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.duplicateAdd == nil {
		l.duplicateAdd = map[string]struct{}{}
	}
	l.duplicateAdd[provider+"\x00"+projectID] = struct{}{}
	l.duplicateAddRows++
}

func (l *presenceTelemetryLedger) recordWorkItemTeamCollapsed(rows int) {
	if l == nil || rows <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.workItemTeamCollapsed += rows
}

// workItemTeamRetractionReason is the reason of every tombstone
// queryWorkItemTeams emits; the batch count reads it back.
const workItemTeamRetractionReason = "work item team attribution no longer qualifies: not a primary or co-owner row"

// recordWorkItemTeamRetractions counts, at batch assembly, the work item team
// tombstones the batch carries.
func (l *presenceTelemetryLedger) recordWorkItemTeamRetractions(batch contextfabric.ProjectionBatch) {
	if l == nil {
		return
	}
	n := 0
	for _, tombstone := range batch.Tombstones {
		if tombstone.Kind == "relationship" && tombstone.Reason == workItemTeamRetractionReason {
			n++
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.workItemTeamRetracted += n
}

func (l *presenceTelemetryLedger) workItemTeamRetractedCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.workItemTeamRetracted
}

func (l *presenceTelemetryLedger) workItemTeamCollapsedCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.workItemTeamCollapsed
}

// presenceReadCount reports how many rows this run read for one (source,
// subjectKind) pair -- zero if the ledger is nil or that combination was
// never seen, never an error, so a caller can enumerate the full closed
// vocabulary unconditionally.
func (l *presenceTelemetryLedger) presenceReadCount(source, subjectKind string) int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads[source+"\x00"+subjectKind]
}

// unresolvedCount is the distinct-key count -- how many DIFFERENT
// (provider, project_id) values failed to resolve.
func (l *presenceTelemetryLedger) unresolvedCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.unresolved)
}

// unresolvedRowCount is the total ROW count -- how many presence rows were
// dropped, which can exceed unresolvedCount when one bad key fans out
// across many rows (codex xhigh review R1, Medium: the distinct-key count
// alone reports "1" whether that key dropped one row or thousands).
func (l *presenceTelemetryLedger) unresolvedRowCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.unresolvedRows
}

func (l *presenceTelemetryLedger) ambiguousCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.ambiguous)
}

func (l *presenceTelemetryLedger) ambiguousRowCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ambiguousRows
}

func (l *presenceTelemetryLedger) malformedTouchCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.malformedTouch)
}

func (l *presenceTelemetryLedger) malformedTouchRowCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.malformedTouchRows
}

func (l *presenceTelemetryLedger) duplicateAddCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.duplicateAdd)
}

func (l *presenceTelemetryLedger) duplicateAddRowCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.duplicateAddRows
}

// presenceLedgerFor mirrors ledgerFor exactly, for the presence telemetry
// ledger instead of the ownership-omission one.
func (s *TeamsProjectsSource) presenceLedgerFor(orgID string, fromScratch bool) *presenceTelemetryLedger {
	s.presenceMu.Lock()
	defer s.presenceMu.Unlock()
	if s.presence == nil {
		s.presence = map[string]*presenceTelemetryLedger{}
	}
	if fromScratch || s.presence[orgID] == nil {
		// A new run record: its number tells a restarted read (a rebuild, or a
		// first page asked again) from a continued one in the page log, and
		// a run that starts from an empty cursor owes a summary even if it
		// reads nothing.
		run := 1
		if previous := s.presence[orgID]; previous != nil {
			run = previous.membership.run + 1
		}
		s.presence[orgID] = &presenceTelemetryLedger{membership: membershipReadLedger{run: run, summaryOwed: fromScratch}, tables: tableReadLedger{summaryOwed: fromScratch}}
	}
	return s.presence[orgID]
}

// logPresenceTelemetry surfaces the presence read shape once per batch --
// CHAOS-4193's own telemetry-same-change requirement (diagnosability from
// the run's own artifacts). The read-count line is unconditional (a
// zero-row combination is itself informative: e.g. work_item_column
// carrying a pull_request row would violate the view's own invariant and
// must be visible, not silently absent from the log); the drop line only
// fires when there is something to report, matching logAmbiguousProjectKeys'
// own convention. Neither line carries a project id, key, or org id --
// counts and the closed source/subject_kind vocabulary only.
func logPresenceTelemetry(ctx context.Context, logger *slog.Logger, orgID string, ledger *presenceTelemetryLedger) {
	if logger == nil {
		return
	}
	logger.InfoContext(ctx, "devhealthsource read project_membership_presence",
		"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
		"presence_rows_transition_work_item", ledger.presenceReadCount("transition", "work_item"),
		"presence_rows_transition_pull_request", ledger.presenceReadCount("transition", "pull_request"),
		"presence_rows_work_item_column_work_item", ledger.presenceReadCount("work_item_column", "work_item"),
		"presence_rows_work_item_column_pull_request", ledger.presenceReadCount("work_item_column", "pull_request"))
	unresolved, unresolvedRows := ledger.unresolvedCount(), ledger.unresolvedRowCount()
	ambiguous, ambiguousRows := ledger.ambiguousCount(), ledger.ambiguousRowCount()
	if unresolved > 0 || ambiguous > 0 {
		// Both the distinct-key count and the row count are logged (codex
		// xhigh review R1, Medium): the key count is what an operator
		// investigates (how many DIFFERENT bad ids), the row count is the
		// blast radius (one bad id can drop one row or thousands) -- the
		// key count alone cannot tell those apart.
		logger.WarnContext(ctx, "devhealthsource dropped project membership edges for an unresolved (provider, project_id)",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"reason", "(provider, project_id) did not resolve to exactly one projects row",
			"unresolved_project_entity", unresolved, "unresolved_project_entity_rows", unresolvedRows,
			"ambiguous_project_entity", ambiguous, "ambiguous_project_entity_rows", ambiguousRows)
	}
	// CHAOS-4109: malformed touch sequences are a DIFFERENT failure mode
	// from unresolved/ambiguous above (a project-identity join miss) --
	// this one is a data-quality anomaly in project_membership_transitions'
	// own touch history (a REMOVE with no prior ADD to close, see
	// membershipIntervalsSubquery) -- so it gets its own line rather than
	// folding into the warning above and reading as the same cause.
	if malformed, malformedRows := ledger.malformedTouchCount(), ledger.malformedTouchRowCount(); malformed > 0 {
		logger.WarnContext(ctx, "devhealthsource skipped a malformed project membership touch sequence",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"reason", "a REMOVE touch with no prior ADD to close (no open interval, nothing reopened)",
			"malformed_touch_entity", malformed, "malformed_touch_entity_rows", malformedRows)
	}
	// CHAOS-4109 (team-lead ruling 2026-08-25): a duplicate ADD is NOT the
	// malformed case above -- it is a legitimate continuation this producer
	// keeps attributing through -- so it gets its own INFO line (not WARN:
	// nothing is missing or wrong, this is diagnostic volume only).
	if duplicate, duplicateRows := ledger.duplicateAddCount(), ledger.duplicateAddRowCount(); duplicate > 0 {
		logger.InfoContext(ctx, "devhealthsource collapsed a duplicate project membership ADD touch",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"reason", "an ADD touch immediately preceded by another ADD, no intervening REMOVE -- treated as a continuation of the already-open interval",
			"duplicate_add_entity", duplicate, "duplicate_add_entity_rows", duplicateRows)
	}
	logWorkItemTeamCollapsed(ctx, logger, orgID, ledger)
}

// logWorkItemTeamCollapsed reports the work item team attribution rows folded
// onto one edge per work item and team. The overlap re-walk reads through its
// own ledger, so the line is written for that ledger too.
func logWorkItemTeamCollapsed(ctx context.Context, logger *slog.Logger, orgID string, ledger *presenceTelemetryLedger) {
	if logger == nil {
		return
	}
	if collapsed := ledger.workItemTeamCollapsedCount(); collapsed > 0 {
		logger.InfoContext(ctx, "devhealthsource collapsed work item team attribution rows onto one edge per work item and team",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"counts", "qualifying (primary or co-owner) rows beyond the first of each work item and team; candidate rows are not counted",
			"work_item_team_rows_collapsed", collapsed)
	}
	if retracted := ledger.workItemTeamRetractedCount(); retracted > 0 {
		logger.InfoContext(ctx, "devhealthsource tombstoned work item team edges whose attribution no longer qualifies",
			"org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)), "source", TeamsProjectsSourceName,
			"counts", "tombstones in the built batches; a tombstone for an edge that was never projected is a no-op, so this is an upper bound on edges removed",
			"work_item_team_edge_tombstones", retracted)
	}
}

// NewTeamsProjectsSource returns a TeamsProjectsSource. enabled mirrors
// ACR_CONTEXT_FABRIC_PROJECT_TEAMS_PROJECTS_ENABLED; when false the source is
// a documented no-op rather than a partially-working adapter.
func NewTeamsProjectsSource(client contextpacket.ClickHouseQueryClient, enabled bool) (*TeamsProjectsSource, error) {
	if client == nil {
		return nil, fmt.Errorf("devhealthsource: clickhouse query client is required")
	}
	return &TeamsProjectsSource{client: client, enabled: enabled, now: time.Now, logger: slog.Default(), overlap: defaultReprojectOverlap, windowInterval: DefaultWindowPassInterval, windowCarry: true, window: newWindowMemo()}, nil
}

// WithOverlap sets the trailing re-read window once caught up (CHAOS-7263;
// see overlap.go). It must be > 0.
func (s *TeamsProjectsSource) WithOverlap(d time.Duration) (*TeamsProjectsSource, error) {
	if d <= 0 {
		return nil, fmt.Errorf("devhealthsource: projection overlap must be > 0, got %s", d)
	}
	s.overlap = d
	return s, nil
}

// WithWindowPassInterval sets the pause between the end of one trailing-window
// pass and the start of the next. Zero starts the next pass at once.
func (s *TeamsProjectsSource) WithWindowPassInterval(d time.Duration) (*TeamsProjectsSource, error) {
	if d < 0 {
		return nil, fmt.Errorf("devhealthsource: window pass interval must be >= 0, got %s", d)
	}
	s.windowInterval = d
	return s, nil
}

// Overlap is the trailing re-read window this source walks once caught up.
func (s *TeamsProjectsSource) Overlap() time.Duration { return s.overlap }

// WithWindowCarry turns on (the default) or off serving a complete table's
// next window page from memory within one call.
func (s *TeamsProjectsSource) WithWindowCarry(on bool) *TeamsProjectsSource {
	s.windowCarry = on
	return s
}

// WindowCarry reports whether complete tables are served from memory within one window call.
func (s *TeamsProjectsSource) WindowCarry() bool { return s.windowCarry }

// WindowPassInterval is the pause between trailing-window passes.
func (s *TeamsProjectsSource) WindowPassInterval() time.Duration { return s.windowInterval }

func (s *TeamsProjectsSource) overlapDuration() time.Duration { return s.overlap }
func (s *TeamsProjectsSource) windowMemo() *windowMemo        { return s.window }

// WithLogger overrides the default logger, mirroring
// ClickHouseProjectionSource.WithLogger: only cmd/acr-projector wires a real
// one, and a nil logger is a no-op rather than a panic.
func (s *TeamsProjectsSource) WithLogger(logger *slog.Logger) *TeamsProjectsSource {
	if logger != nil {
		s.logger = logger
	}
	return s
}

// CurrentProjectionSourceVersion implements contextfabric.ProjectionSourceVersion
// (CHAOS-3887) so a per-tick freshness signal can be computed for a dormant
// organization even when NextProjectionBatch reports available=false (no new
// rows, or the source is disabled) and never builds a batch to read a
// current SourceVersion from.
func (s *TeamsProjectsSource) CurrentProjectionSourceVersion() string {
	return TeamsProjectsSourceVersion
}

// Enabled implements contextfabric.ProjectionSourceEnablement (CHAOS-3898
// S2a-2): reports the SAME enabled flag NextProjectionBatch already gates
// on, so a build-completion classifier can name a disabled source
// "disabled_at_freeze" rather than conflating it with a genuinely empty one.
func (s *TeamsProjectsSource) Enabled() bool {
	return s != nil && s.enabled
}

func (s *TeamsProjectsSource) NextProjectionBatch(ctx context.Context, checkpoint contextfabric.ProjectionCheckpoint) (_ contextfabric.ProjectionBatch, _ bool, err error) {
	if s == nil {
		return contextfabric.ProjectionBatch{}, false, fmt.Errorf("devhealthsource: teams/projects source is not configured")
	}
	if !s.enabled {
		return contextfabric.ProjectionBatch{}, false, nil
	}
	defer func() { s.ingest.forgetOn(err) }()
	fromScratch := checkpoint.Cursor == ""
	if fromScratch {
		// A reset (first run, or what Coordinator.Rebuild leaves behind)
		// invalidates any memo: it was derived from a cursor space that no
		// longer describes what still needs projecting.
		s.forgetConsumed(checkpoint.OrgID)
	}
	ledger := s.ledgerFor(strings.TrimSpace(checkpoint.OrgID), fromScratch)
	// The closure is load-bearing. `defer log(..., ledger.conflictCount())`
	// evaluates the count HERE, before any query runs -- always 0, and a zero
	// is suppressed -- so the telemetry would report the PREVIOUS call's
	// total and a single-call run would say nothing at all. That was a real
	// bug on the ambiguity line before it moved (CHAOS-4542 defect 7); the
	// sibling defers below pass their ledger POINTER and read it when the
	// deferred call runs, which is why only the one passing an int was silent.
	defer func() { logConflictingIdentities(ctx, s.logger, checkpoint.OrgID, ledger.conflictCount()) }()
	// Passes the ledger POINTER, read when the deferred call runs -- the
	// shape the comment above says is the safe one, not the int the
	// conflict line has to keep in a closure.
	defer logRetractions(ctx, s.logger, checkpoint.OrgID, ledger)
	// A catalog FACT, not a reconstruction of which rows were dropped. The
	// reconstructive census that used to live here was wrong in four
	// consecutive review rounds, in both directions, and left with its own
	// ticket: recovering per-row outcomes from aggregate SQL is the wrong
	// shape for the job. What an operator gets here is "this organization has
	// N ambiguous keys", which a plain query can actually establish.
	//
	// Once per RUN (CHAOS-4566), not once per page. NextProjectionBatch is
	// one call per page, and this used to re-run the org-wide `projects
	// FINAL` scan on every one of them -- harmless at today's 20-project
	// scale, a real cost against an oversized backfill. census caches
	// success for the run's lifetime (censusFor's fromScratch boundary, the
	// same one ledgerFor already uses), so a multi-page catch-up pays for
	// the scan once. A failed query is never cached: done is set only after
	// countAmbiguousProjectKeysInCatalog returns cleanly, so the very next
	// page retries rather than silencing the fact for the rest of the run.
	// Routed through the SAME boundary as every source-table read (codex
	// R3). Returning this error raw skipped tableReadError and
	// logTableReadFailure entirely, so a census failure reached the
	// coordinator unclassified and with no ClickHouse code or class --
	// inside the very change that added that classification because its
	// absence had cost this lane two rounds. A read is a read: it does not
	// get a private error path because it is telemetry.
	census := s.censusFor(strings.TrimSpace(checkpoint.OrgID), fromScratch)
	if !census.done {
		if err := countAmbiguousProjectKeysInCatalog(ctx, s.client, s.logger, strings.TrimSpace(checkpoint.OrgID)); err != nil {
			logTableReadFailure(ctx, s.logger, TeamsProjectsSourceName, checkpoint.OrgID, ambiguityCensusTable, err)
			return contextfabric.ProjectionBatch{}, false, &tableReadError{table: ambiguityCensusTable, cause: err}
		}
		census.done = true
	}
	presence := s.presenceLedgerFor(strings.TrimSpace(checkpoint.OrgID), fromScratch)
	defer logPresenceTelemetry(ctx, s.logger, checkpoint.OrgID, presence)
	defer logMembershipPages(ctx, s.logger, checkpoint.OrgID, presence)
	defer func() {
		if err != nil {
			presence.recordTableCallFailed()
		}
		logTableReadPages(ctx, s.logger, checkpoint.OrgID, presence)
	}()
	teamAuth := s.teamAuthLedgerFor(strings.TrimSpace(checkpoint.OrgID), fromScratch)
	repoOwnership := s.repositoryOwnershipLedgerFor(strings.TrimSpace(checkpoint.OrgID), fromScratch)
	defer func() {
		logTeamAuthorizationTelemetry(ctx, s.logger, checkpoint.OrgID, teamAuth, ledger.teamEdgesQuarantinedCount()+presence.teamEdgesQuarantinedCount()+repoOwnership.teamEdgesQuarantinedCount())
	}()
	defer logRepositoryOwnershipTelemetry(ctx, s.logger, checkpoint.OrgID, repoOwnership)
	windowPresence := &presenceTelemetryLedger{}
	defer logWorkItemTeamCollapsed(ctx, s.logger, checkpoint.OrgID, windowPresence)
	ingest, _ := s.ingest.availableAt(ctx, s.client, s.logger, sourcePlan{now: s.now}.clock())
	space := cursorSpaceIngest
	if ingest {
		space = cursorSpaceIngestColumns
	}
	return sourcePlan{
		client:         s.client,
		source:         TeamsProjectsSourceName,
		version:        TeamsProjectsSourceVersion,
		space:          space,
		tables:         teamsProjectsTablesFor(ledger, presence, teamAuth, repoOwnership, ingest),
		windowTables:   teamsProjectsTablesFor(&ambiguityLedger{}, windowPresence, &teamAuthorizationLedger{}, &repositoryOwnershipLedger{}, ingest),
		logger:         s.logger,
		now:            s.now,
		overlap:        s.overlapDuration(),
		windowInterval: s.windowInterval,
		windowCarry:    s.windowCarry,
		window:         s.windowMemo(),
		reconciles:     []reconcilePlan{teamsReconcilePlan(&teamAuthorizationLedger{}), projectTeamsReconcilePlan(&ambiguityLedger{})},
		recordConsumed: s.recordConsumed(checkpoint.Cursor),
		dropConsumed:   s.forgetConsumed,
		observePage: func(all []candidate) {
			presence.recordConsumed(all)
			presence.recordTableConsumed(all)
		},
		observeRead: presence.recordTableStatement,
		observe: func(_ context.Context, batch contextfabric.ProjectionBatch, _ []candidate) {
			presence.recordWorkItemTeamRetractions(batch)
		},
		// Without this the shared engine's per-item quarantine drops items
		// on THIS source with no signal at all -- a silent loss, which the
		// standing ruling forbids outright. The ClickHouse source got the
		// observer when quarantine was added; this one shares the same
		// engine and must not be the quiet exception.
		observeQuarantine:    quarantineLogger(s.logger, TeamsProjectsSourceName),
		observeNormalization: normalizationLogger(s.logger, TeamsProjectsSourceName),
		// No seed: the synthesized Organization entity belongs to
		// ClickHouseProjectionSource's full snapshot and must be projected
		// exactly once per organization, not once per source.
	}.nextBatch(ctx, checkpoint)
}

// queryTeams projects the Team subject from `teams`
// (ReplacingMergeTree(updated_at) ORDER BY (org_id, id), so FINAL collapses
// cleanly to one row per team).
//
// CHAOS-7263: the cursor position is the row's INGEST stamp
// (queryTeamsIngestExpr: teams.last_synced, server insert time, or the
// ownership/repos ingest watermark), NOT updated_at: a team's updated_at can be
// provider-stamped (atlassianteams/write.go stamps the first team's provider
// UpdatedAt), so keying on it skipped rows that landed after the cursor passed.
// The exposed observedAt stays the effective updated_at. last_synced is
// whole-second on live data; ties are broken by the row key, and the trailing
// overlap re-read (overlap.go) covers a same-second late arrival.
// DateTime64's timezone is display metadata; the comparison is on ticks.
// ownedRepositoriesJoinSQL is queryTeams' LEFT JOIN fragment aggregating
// each team's CURRENT repository ownership (team_repo_ownership, CHAOS-4321:
// ownership only, never team_memberships) into one groupUniqArray per
// team_id, aliased "tro" with a "repos" column plus a "latest_update" column
// (queryTeamsEffectiveUpdatedAtExpr's own doc comment explains the second
// one). "Currently owned" mirrors devhealthfacts/shared.go's
// ownershipValidityPredicate non-timebound arm (valid_from <= now64(3)):
// authorization reflects present-tense visibility, never a historical
// ownership window, so a closed/superseded ownership row must not leave a
// repository in a team's authorization_repositories list.
//
// SUPERSEDED where it says the LATEST assertion decides: a fact is current
// when an open row exists for its key (see queryProjectTeams' FOURTH note).
//
// Codex round-1 finding (HIGH): a bare `WHERE valid_to IS NULL` after FINAL
// is not enough to express "currently owned". team_repo_ownership's
// ReplacingMergeTree key is (org_id, provider, repo_full_name, team_id,
// source, valid_from) -- valid_from is PART of the dedup key, so FINAL
// keeps BOTH an older OPEN assertion (valid_from=t1, valid_to=NULL) and a
// LATER assertion that actually closed it (valid_from=t2>t1,
// valid_to=<past>) as two distinct rows for the identical (team, repo,
// source): they differ only in valid_from. A naive `valid_to IS NULL`
// filter would still surface the repository via the stale open row even
// though the org's LATEST assertion revoked it. The inner subquery below
// resolves this exactly the way queryProjectTeams' own FIRST/SECOND finding
// notes already established for team_project_ownership: collapse to ONE
// row per (team_id, repo_full_name) [CHAOS-7130: now per (team_id, resolved
// repository, SOURCE), below] using the SAME NULL-preserving
// "an open assertion wins, then the latest by (valid_from, valid_to)" rule
// -- verified live against this ClickHouse version there, not re-derived
// here -- and only keep the repository when THAT latest assertion is open.
// CHAOS-7130 (supersedes the per-(team, repo_full_name) collapse above): the
// list is NOT a second derivation of "what is currently owned". It aggregates,
// per team, the SAME per-(provider, resolved repository, team, source) latest
// assertion rows the repository->team edge projects
// (repositoryTeamsGroupedSQL: same ownership source and filters incl.
// valid_from <= now64(3), same latest order, same open predicate), keeps the
// resolved canonical slug of every row whose latest assertion is open, and so
// equals the set of open edges by construction. Basis for any-source-open:
// CHAOS-2600 (AGENTS.md) -- manual mappings are fallback only, never
// overrides, never outranking native facts: a later manual close must not
// cancel an open native assertion. Three earlier rounds (#733 r1-r3) each
// found a disagreement between two hand-written derivations; there is now one.
//
// Codex round-2 finding (HIGH): the outer aggregation used to filter to
// `WHERE latest_is_open` BEFORE computing `latest_update`, so a repository
// whose ownership just got REVOKED (latest_is_open flips to false) drops
// out of the aggregation entirely -- taking its own updated_at with it.
// If that revoked repository held the team's highest ownership timestamp,
// `latest_update` regresses to an OLDER value (or NULL, falling back to
// the epoch), which can be LOWER than what an earlier page already
// consumed -- sincePredicate's strict `>` then skips the team forever, and
// the revocation itself is what never gets picked up: exactly the stale-
// authorization failure mode this join exists to close, now triggered by
// a revocation instead of a grant. `groupUniqArrayIf(repo_full_name,
// latest_is_open)` fixes this: the repository LIST is still filtered to
// open-only, but `max(updated_at)` is computed over EVERY row in the
// group -- open and closed alike -- so the watermark advances on a
// revocation exactly as reliably as it does on a grant.
//
// Codex C5 (sincePredicate's own doc comment): every column this join's
// caller selects from `teams` MUST be qualified (tm.id, tm.updated_at, ...)
// -- team_repo_ownership carries its own updated_at, and an unqualified
// reference would silently paginate on the wrong table's column the moment
// this join exists.
// noTeamOwnershipSentinel (CHAOS-4390) is the RepositorySlugs value queryTeams
// uses when this organization's team_repo_ownership carries no CURRENT row
// for a team. Deliberately NOT a bare empty list: falkorgraph's shared
// authorizationValue convention (projection.go, unchanged since the
// FalkorDB adapter's original commit dc88590b) turns an empty
// RepositorySlugs into the literal string "*", which authorizes
// UNCONDITIONALLY for any repository-scoped principal (scopeContainsAttr's
// wildcard branch, authorize.go) -- the exact over-exposure CHAOS-4390
// exists to close: every team in the org was visible to every repo-scoped
// principal, regardless of whether that team owns anything in scope. This
// sentinel forces the ordinary, correct outcome instead: a team with no
// recorded ownership is DENIED to a repository-scoped principal (fail
// closed) until real ownership data exists for it, same sentinel
// discipline as noRepositorySentinel/orphanedRepositorySentinel
// (clickhouse.go) -- a DIFFERENT signal (an ownership table with no
// CURRENT row for this team, not a work item's own repo_id column), so
// deliberately its own distinct literal rather than collapsing into
// either of those. Cannot collide with a real "owner/repo" slug (always
// contains '/') or with either work-item sentinel.
const noTeamOwnershipSentinel = contractsv1.ContextFabricNoTeamOwnershipSentinel

// overBoundTeamOwnershipSentinel (CHAOS-7139) is the RepositorySlugs value
// queryTeams uses for a team whose CURRENT owned-repository list is above the
// entity authorization bound (contracts/v1
// ContextFabricEntityAuthorizationRepositoryMax). The team entity is still
// PROJECTED -- so its OWNED_BY_TEAM edges never point at an unwritten node and
// no cursor state is involved -- but fails closed: like noTeamOwnershipSentinel
// it can match no real "owner/repo" slug (always contains '/'), so every
// repository-scoped principal is denied the team node while an unrestricted
// principal still sees it. A loud Warn per run names the team and count. When
// the team drops back within the bound, its team watermark advances on the
// ownership change and the real list is re-projected.
const overBoundTeamOwnershipSentinel = contractsv1.ContextFabricTeamOwnershipOverBoundSentinel

var ownedRepositoriesJoinSQL = `LEFT JOIN (
	SELECT g.owning_team_id AS team_id,
		groupUniqArrayIf(g.resolved_repo_slug, g.latest_is_open != 0 AND g.resolved_repo_slug != '') AS repos,
		max(g.observed_at) AS latest_update
	FROM (` + repositoryTeamsGroupedSQL() + `) AS g
	GROUP BY g.owning_team_id
) AS tro ON tro.team_id = tm.id`

// queryTeamsEffectiveUpdatedAtExpr is the SQL expression queryTeams uses as
// BOTH its cursor/pagination watermark (sincePredicate/orderBy) and its
// scanned "updated_at" column (which becomes candidate.observedAt and
// entity.ObservedAt). Codex round-1 finding (HIGH): pre-fix, the watermark
// was bare `tm.updated_at` -- a grant or revocation that touches ONLY
// team_repo_ownership (the team's own `teams` row untouched) would never
// advance the team's own last-changed timestamp, so incremental catch-up
// (sincePredicate's `WHERE updated_at > {since}`) would never re-select
// that team row again, and the graph would keep serving a STALE
// authorization scope -- either a revoked repository still authorized, or
// a newly granted one never surfacing -- until some UNRELATED team change
// or a full rebuild happened to touch it. `greatest()` over both tables'
// own `updated_at` values makes the watermark advance whenever EITHER
// side changes, the same shared-watermark discipline `queryProjectTeams`
// already applies at the edge level via its own `max(updated_at)`. The
// `ifNull` fallback is a fixed epoch, never `tm.updated_at` again, so the
// expression has no circular self-reference.
// queryTeamsIngestExpr (CHAOS-7263) is the team row's position in the shared
// cursor: the INGEST stamp (teams.last_synced, server insert time) or the
// ownership/repos ingest watermark, whichever is later. The exposed
// observedAt stays queryTeamsEffectiveUpdatedAtExpr.
const queryTeamsIngestExpr = `greatest(tm.last_synced, ifNull(tro.latest_update, toDateTime64(0, 3, 'UTC')))`

const queryTeamsEffectiveUpdatedAtExpr = `greatest(tm.updated_at, ifNull(tro.latest_update, toDateTime64(0, 3, 'UTC')))`

// teamsQuery binds the run-scoped team-authorization telemetry ledger to
// queryTeams, the same closure-constructor shape projectTeamsQuery already
// uses for the ownership-omission ledger.
func teamsQuery(ledger *teamAuthorizationLedger) func(context.Context, contextpacket.ClickHouseQueryClient, string, cursorState, int) ([]candidate, bool, error) {
	return func(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
		return queryTeams(ctx, client, orgID, cursor, limit, ledger)
	}
}

func queryTeams(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int, teamAuth *teamAuthorizationLedger) ([]candidate, bool, error) {
	const rowKey = "tm.id"
	statement := `SELECT tm.id, tm.name, ifNull(tm.description, ''), tm.provider, ifNull(tm.native_team_key, ''), tm.is_active, ifNull(toString(tm.gone_at), ''), ` + queryTeamsEffectiveUpdatedAtExpr + `, tm.project_keys, ifNull(tro.repos, []), ` + queryTeamsIngestExpr + `
FROM teams AS tm FINAL
` + ownedRepositoriesJoinSQL + `
WHERE tm.org_id = {org_id:String}` + sincePredicate(cursor, queryTeamsIngestExpr, rowKey) + orderBy(queryTeamsIngestExpr, rowKey)
	return fetchTeams(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, teamAuth)
}

// teamsReconcileQuery is queryTeams' reconcile-pass read (reconcile.go): the
// same SELECT, ownership join and row scan over the organization's CURRENT
// teams, in id order after `after`, without the cursor predicate. A repos row
// that was hard-deleted is absent from the join, so the team is re-derived
// without its slug even though no watermark moved.
func teamsReconcileQuery(ledger *teamAuthorizationLedger) func(context.Context, contextpacket.ClickHouseQueryClient, string, string, int) ([]candidate, bool, error) {
	return func(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID, after string, limit int) ([]candidate, bool, error) {
		statement := `SELECT tm.id, tm.name, ifNull(tm.description, ''), tm.provider, ifNull(tm.native_team_key, ''), tm.is_active, ifNull(toString(tm.gone_at), ''), ` + queryTeamsEffectiveUpdatedAtExpr + `, tm.project_keys, ifNull(tro.repos, []), ` + queryTeamsIngestExpr + `
FROM teams AS tm FINAL
` + ownedRepositoriesJoinSQL + `
WHERE tm.org_id = {org_id:String} AND toString(tm.id) > {after:String}
ORDER BY toString(tm.id) ASC LIMIT {row_limit:UInt32}`
		return fetchTeams(ctx, client, statement, rowLimitBindings(orgID, cursorState{After: after}, limit), limit, ledger)
	}
}

func fetchTeams(ctx context.Context, client contextpacket.ClickHouseQueryClient, statement string, bindings []contextpacket.ClickHouseBinding, limit int, teamAuth *teamAuthorizationLedger) ([]candidate, bool, error) {
	return fetchIngest(ctx, client, statement, bindings, limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var id, name, description, provider, nativeKey, goneAt string
		var projectKeys, ownedRepos []string
		var isActive uint8
		var observedAt time.Time
		if err := r.Scan(&id, &name, &description, &provider, &nativeKey, &isActive, &goneAt, &observedAt, &projectKeys, &ownedRepos); err != nil {
			return nil, err
		}
		if teamIDQuarantined(id) {
			teamAuth.recordQuarantinedID()
			return []candidate{progressCandidate(observedAt.UTC(), id)}, nil
		}
		observedAt = observedAt.UTC()
		hasOwnedRepositories := len(ownedRepos) > 0
		teamAuth.record(hasOwnedRepositories)
		teamAuth.recordLarge(id, len(ownedRepos))
		// CHAOS-4390: an empty ownedRepos here must NOT reach
		// ContextFabricAuthorizationScope as a bare empty list -- see
		// noTeamOwnershipSentinel's own doc comment for why that would
		// silently authorize this team for every repository-scoped
		// principal in the org.
		repositorySlugs := ownedRepos
		if !hasOwnedRepositories {
			repositorySlugs = []string{noTeamOwnershipSentinel}
		}
		if len(ownedRepos) > contractsv1.ContextFabricEntityAuthorizationRepositoryMax {
			repositorySlugs = []string{overBoundTeamOwnershipSentinel}
		}
		label := name
		if label == "" {
			label = id
		}
		subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectTeam, CanonicalID: teamCanonicalID(id), Label: label}
		properties := map[string]contractsv1.ContextFabricScalarValue{"is_active": boolScalar(isActive != 0)}
		if description != "" && description != name {
			properties["description"] = stringScalar(description)
		}
		// gone_at: the time a sync proved the team gone at its provider.
		// is_active stays true and the validity window stays open: the
		// source neither asserts nor retracts the team's edges, so a read
		// flags the team instead.
		setStringProperty(properties, "gone_at", goneAt, 0)
		if _, set := properties["gone_at"]; !set {
			// An explicit null: the projector merges properties additively, so
			// an omitted gone_at would leave the old value on a team that is
			// listed again at its provider.
			properties["gone_at"] = contractsv1.ContextFabricScalarValue{Null: true}
		}
		// CHAOS-3833 (embed-text spec §2): the team template's
		// project_keys line, canonicalized at the producer (sorted,
		// deduplicated, capped, joined) so an unordered source array never
		// yields two different texts for the same row.
		setStringProperty(properties, "project_keys", joinedSortedList(projectKeys, 10, 80, ", "), 0)
		entity := contractsv1.ContextFabricEntityProjection{
			Subject: subject,
			// falkorgraph's entitySearchText is Label + Aliases +
			// PreviousNames, so these ARE the lexical handles: without
			// them a question naming a team by its key ("CHAOS",
			// "full.chaos") cannot resolve, because the key is not a word
			// inside the display name. Raw UUIDs are deliberately absent
			// -- teams.team_uuid is lexical noise, and exact identity
			// already resolves through ResolveDeps.ExactHint on
			// canonical_id.
			Aliases:     distinctNonEmpty(id, nativeKey),
			ProviderIDs: providerID(provider, id),
			Properties:  properties,
			// CHAOS-4390 (v7): RepositorySlugs now carries the team's real,
			// CURRENT repository ownership (ownedRepositoriesJoinSQL above)
			// alongside its own TeamIDs -- never memberships (CHAOS-4321).
			// When this org's data genuinely has no team_repo_ownership rows
			// for this team yet, repositorySlugs is noTeamOwnershipSentinel
			// (denies every repository-scoped principal) rather than a bare
			// empty list (which falkorgraph's shared authorizationValue
			// convention would turn into the "*" wildcard -- see that
			// sentinel's own doc comment for why that must not happen here).
			Authorization:  contractsv1.ContextFabricAuthorizationScope{TeamIDs: []string{id}, RepositorySlugs: repositorySlugs},
			EvidenceRefIDs: []string{contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityTeam, id)},
			ObservedAt:     observedAt,
			SourceVersion:  TeamsProjectsSourceVersion,
		}
		applyActiveValidity(&entity, isActive, observedAt)
		return []candidate{{observedAt: observedAt, sortKey: id, entity: &entity}}, nil
	})
}

// queryProjects projects the Project subject from `projects`
// (ReplacingMergeTree(updated_at) ORDER BY (org_id, provider, id)).
//
// Two live facts drive the shape here. First, this ENTITY's own canonical id
// is minted from projects.id verbatim -- including both id SHAPES that space
// contains, a provider-composite ("<org>:gitlab:71133891") and a bare Linear
// UUID -- never from project_key, which would strand every Linear project
// (carries no project_key at all). This is independent of which arm
// work_items.project_id itself joins on the OTHER end of the BELONGS_TO_PROJECT
// edge: that is queryWorkItemProjects' own concern (teams_projects_edges.go),
// which CHAOS-4108 corrected from a false single-arm ("projects.id is the
// ONLY id space work_items.project_id joins") to the real dual-arm join --
// this entity's own canonical id is unaffected either way, since
// queryWorkItemProjects always derives the edge's project endpoint from the
// JOINED row's own (provider, id), the SAME pair this function uses. Second,
// FINAL matters: the ground-truth org holds 56 raw rows that collapse to 20.
//
// The dedup key includes provider, so projects.id is only unique PER PROVIDER
// in principle. Checked across every organization in live ClickHouse
// (2026-08-13): zero (org_id, id) pairs carry more than one provider. Two
// providers colliding on one id would project two entity candidates sharing a
// canonical id -- a last-write-wins node rather than a rejected batch, since
// ContextFabricProjectionBatch.Validate() enforces uniqueness for
// relationships/contents/episodes/tombstones but not entities. Accepted as a
// bounded, verified-absent risk rather than paid for with a GROUP BY that
// would complicate keyset pagination for no live benefit.
//
// On the reserved-namespace obligation: this IS the "future canonical project
// producer" teams_projects.go's old doc comment and organizationScopePrefix
// (clickhouse.go) both anticipated -- the first producer ever to populate real
// ProjectIDs, the same ContextFabricAuthorizationScope field the synthesized
// Organization entity uses for its organization-wide scope. That obligation is
// discharged here by NOT re-implementing it: since CHAOS-3753 finding W2 the
// check lives in the contract itself, and
// ContextFabricEntityProjection.Validate() rejects a non-organization entity
// whose ProjectIDs fall in the namespace ("authorization: project id falls
// inside the reserved organization-scope namespace"). That is strictly
// stronger than a producer-local guard, because it cannot be forgotten by the
// next producer. A duplicate guard here was written first and then removed:
// mutation-testing showed no test could tell whether it ran, because the
// contract rejected the row either way -- dead defensive code no guard holds.
// The rejection is a rejection, never a silent rename: a renamed project would
// look projected while being unjoinable to every work item referencing its
// real id.
func queryProjects(ctx context.Context, client contextpacket.ClickHouseQueryClient, orgID string, cursor cursorState, limit int) ([]candidate, bool, error) {
	// CHAOS-3898 D-5: repo_id-shaped precedent -- provider qualifies the
	// pagination rowKey too, so a hypothetical future cross-provider id
	// collision (none live today, per this function's own doc comment)
	// cannot tie at the SQL keyset-pagination tiebreaker the way D-6
	// documents for the other four kinds.
	const rowKey = "concat(provider, ':', id)"
	statement := `SELECT id, name, ifNull(project_key, ''), provider, state, url, is_active, updated_at, last_synced
FROM projects FINAL
WHERE org_id = {org_id:String}` + sincePredicate(cursor, "last_synced", rowKey) + orderBy("last_synced", rowKey)
	return fetchIngest(ctx, client, statement, rowLimitBindings(orgID, cursor, limit), limit, func(r contextpacket.ClickHouseRowScanner) ([]candidate, error) {
		var id, name, projectKey, provider, state, url string
		var isActive uint8
		var observedAt time.Time
		if err := r.Scan(&id, &name, &projectKey, &provider, &state, &url, &isActive, &observedAt); err != nil {
			return nil, err
		}
		observedAt = observedAt.UTC()
		authorization, err := projectAuthorizationScope(id)
		if err != nil {
			return nil, err
		}
		canonicalID, omitted, err := identity.Derive(identity.KindProject, []string{provider, id}, nil)
		if err != nil {
			return nil, err
		}
		rowSortKey := provider + ":" + id
		if omitted {
			return []candidate{progressCandidate(observedAt, rowSortKey)}, nil
		}
		label := name
		if label == "" {
			label = id
		}
		subject := contractsv1.ContextFabricSubjectRef{Kind: contractsv1.ContextFabricSubjectProject, CanonicalID: canonicalID, Label: label}
		properties := map[string]contractsv1.ContextFabricScalarValue{"is_active": boolScalar(isActive != 0)}
		if state != "" {
			properties["state"] = stringScalar(state)
		}
		if url != "" {
			properties["url"] = stringScalar(url)
		}
		entity := contractsv1.ContextFabricEntityProjection{
			Subject:        subject,
			Aliases:        distinctNonEmpty(projectKey, projectURLHandle(provider, url)),
			ProviderIDs:    providerID(provider, id),
			Properties:     properties,
			Authorization:  authorization,
			EvidenceRefIDs: []string{contractsv1.EvidenceRefID(contractsv1.ContextFabricEvidenceEntityProject, provider+":"+id)},
			ObservedAt:     observedAt,
			SourceVersion:  TeamsProjectsSourceVersion,
		}
		applyActiveValidity(&entity, isActive, observedAt)
		return []candidate{{observedAt: observedAt, sortKey: rowSortKey, entity: &entity}}, nil
	})
}

// teamCanonicalID is NOT a free choice (CHAOS-3802 §4). devhealthfacts minted
// teamPrefix = "team:" (workload.go) and its subjectIndex strips exactly that
// prefix to feed `team_id IN {ids:Array(String)}` against capacity_forecasts,
// estimate_coverage_metrics_daily and the team
// health tables -- whose team_id values were live-verified to be the teams.id
// space ({CHAOS} and {gl:full.chaos, CHAOS} respectively, both subsets of
// teams.id). Any other shape leaves all five existing team fact providers
// dark while still looking like a working projection.
func teamCanonicalID(teamID string) string { return contextfabric.TeamCanonicalID(teamID) }

// projectAuthorizationScope builds a project's authorization scope and is the
// producer-side half of the reserved-namespace obligation
// organizationScopePrefix (clickhouse.go) has carried since CHAOS-3753.
// queryProjects is the first producer ever to populate real ProjectIDs -- the
// same ContextFabricAuthorizationScope field the synthesized Organization
// entity uses for its organization-wide scope -- so a project id equal to that
// reserved namespace would silently inherit organization-wide authorization.
//
// The contract enforces this too (ContextFabricEntityProjection.Validate),
// and that backstop is the stronger of the two because it cannot be forgotten
// by a future producer. This guard is not redundant with it: it refuses the
// row at the producer, before a batch is built, so the failure is attributable
// to this table and this id instead of surfacing as a whole-batch validation
// error. A rejection, never a silent rename -- a renamed project would look
// projected while being unjoinable to every work item referencing its real id.
//
// An earlier version of this guard was written inline and then removed after
// mutation-testing showed no test could tell whether it ran, because the
// contract rejected the row either way. The lesson taken was the wrong one:
// the fix is a seam the guard can be tested through
// (ProjectAuthorizationScopeForTest), not deletion of the guard.
func projectAuthorizationScope(projectID string) (contractsv1.ContextFabricAuthorizationScope, error) {
	if IsReservedAuthorizationScopeID(projectID) {
		return contractsv1.ContextFabricAuthorizationScope{}, &ProducerRejection{Reason: "project id falls inside the reserved organization-scope namespace"}
	}
	return contractsv1.ContextFabricAuthorizationScope{ProjectIDs: []string{projectID}}, nil
}

// applyActiveValidity states an owned entity's validity window explicitly in
// both directions -- the CHAOS-3785 R3-1 discipline. falkorgraph's OWNED
// write branch asserts valid_from/valid_to either way, so a nil here actively
// CLEARS a window some earlier referenced/stub write may have seeded, rather
// than leaving stale data stacked underneath the canonical row.
//
// Neither `teams` nor `projects` has a validity column; is_active is the only
// lifecycle signal either carries. An inactive row closes its window at
// updated_at instead of becoming a tombstone (CHAOS-3802 D3): is_active = 0
// is not a deletion -- the ground-truth org's inactive projects are
// state = "completed" -- and tombstoning would erase exactly the history the
// CHAOS-3781 temporal axis exists to answer over.
func applyActiveValidity(entity *contractsv1.ContextFabricEntityProjection, isActive uint8, observedAt time.Time) {
	if isActive != 0 {
		entity.ValidFrom, entity.ValidTo = nil, nil
		return
	}
	retiredAt := observedAt
	entity.ValidFrom, entity.ValidTo = nil, &retiredAt
}

func boolScalar(value bool) contractsv1.ContextFabricScalarValue {
	return contractsv1.ContextFabricScalarValue{Boolean: &value}
}

func providerID(provider, id string) map[string]string {
	if provider == "" {
		return nil
	}
	return map[string]string{provider: id}
}

// distinctNonEmpty preserves argument order while dropping blanks and
// repeats, so a team whose id and native_team_key are the same string (every
// Linear team: both are "CHAOS") contributes one alias, not two.
func distinctNonEmpty(values ...string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// TeamsProjectsSource is the only source in this package that can consume
// unpublishable rows, so it is the only one implementing the optional
// progress capability.
var _ contextfabric.ProjectionProgress = (*TeamsProjectsSource)(nil)

// projectURLHandle returns the retrieval handle a project's own URL carries,
// or "" when the URL carries none that the alias contract admits.
//
// WHY A PROJECT NEEDS ONE AT ALL. A project's only alias channel is its
// provider key, and that key is absent for a whole provider: measured on the
// trial org, jira supplies one for 16 of 16 projects and gitlab for 2 of 2,
// while linear supplies none for any of 18. Those eighteen reach retrieval
// with their display label and nothing else, so a question that names the
// project the way its URL does -- the spelling that appears in every link
// anyone pastes -- has no handle to match and depends on the label alone.
//
// THE HANDLE IS THE LAST PATH SEGMENT. For linear, whose project URLs end the
// segment with an opaque twelve-hex id, that id is removed so the handle is
// the readable half a caller would type. The removal is scoped to linear
// because linear is the provider whose suffix is KNOWN to be an id: a gitlab or
// jira segment that happens to end in twelve hex characters is part of the
// name, and stripping it there would publish a spelling the URL does not
// carry. A linear project named "release-0123456789ab" has the URL segment
// "release-0123456789ab-<id>", so removing exactly one trailing id keeps the
// name whole.
//
// SCREENED, NEVER REPAIRED. The candidate is checked against the contract's
// own alias rule and dropped if it fails. A URL decodes "%20" and "%7C" into a
// space and a '|', and a path can exceed the per-value bound; any of those
// fails the entity's WHOLE projection, not only this alias. Trimming or
// truncating would instead invent a spelling no source carries.
//
// IT IS NOT A MATCHING RULE. This adds one more exact handle to the same
// alias channel jira and gitlab keys already use; nothing about how a term is
// compared to a handle changes, and no kind acquires typing it did not have.
func projectURLHandle(provider, rawURL string) string {
	// PARSED, NEVER STRING-SLICED. Taking the text after the last "/" reads
	// the HOST as the handle for a URL with no path, and a host is shared by
	// every project on the provider -- one term would then match all of them.
	// Requiring a scheme and a host, and reading the handle out of the PATH,
	// is what makes the no-path case yield nothing; the host requirement alone
	// is what rejects a scheme with no host, such as a file: URL.
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	path := strings.Trim(parsed.Path, "/")
	if path == "" {
		return ""
	}
	handle := path[strings.LastIndex(path, "/")+1:]
	if provider == linearProvider && hasHexIDSuffix(handle) {
		handle = handle[:len(handle)-13]
	}
	if !contractsv1.ValidContextFabricEntityAlias(handle) {
		return ""
	}
	return handle
}

// linearProvider is the provider whose project URL segments end in an opaque
// twelve-hex id.
const linearProvider = "linear"

// hasHexIDSuffix reports whether a URL segment ends in "-" followed by exactly
// twelve lowercase hexadecimal characters -- the shape linear appends to a
// project slug.
func hasHexIDSuffix(segment string) bool {
	if len(segment) < 13 || segment[len(segment)-13] != '-' {
		return false
	}
	for _, r := range segment[len(segment)-12:] {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func (l *ambiguityLedger) recordTeamEdgeQuarantined() {
	if l != nil {
		l.mu.Lock()
		l.teamEdges++
		l.mu.Unlock()
	}
}

func (l *ambiguityLedger) teamEdgesQuarantinedCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.teamEdges
}

func (l *presenceTelemetryLedger) recordTeamEdgeQuarantined() {
	if l != nil {
		l.mu.Lock()
		l.teamEdges++
		l.mu.Unlock()
	}
}

func (l *presenceTelemetryLedger) teamEdgesQuarantinedCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.teamEdges
}

func (l *repositoryOwnershipLedger) recordTeamEdgeQuarantined() {
	if l != nil {
		l.mu.Lock()
		l.teamEdges++
		l.mu.Unlock()
	}
}

func (l *repositoryOwnershipLedger) teamEdgesQuarantinedCount() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.teamEdges
}
