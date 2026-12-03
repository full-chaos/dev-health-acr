// Command checkendpointprofiles is the CHAOS-3273 L3 CI gate for
// dev-health-acr: enforces guardrail G-1 ("a route without a registered
// profile fails CI and may not ship") against
// contracts/auth/v1/endpoint-profiles.acr.json.
//
// Modelled on dev-health-ops's ci/check_endpoint_profiles.py, which is in
// turn modelled on ci/check_transitional_inventory.py (CUT-01): independent
// re-discovery from source, a bidirectional discovery/inventory parity
// check, closed-vocabulary validation, and anchor existence + content-drift
// validation. Discovery is delegated to the SIBLING ci/discover_acr_routes.go
// (lane auth-cp/L1's discovery half) by invoking it as a subprocess (`go run
// ci/discover_acr_routes.go`) rather than duplicating its parsing logic --
// it lives in package main in ci/ and cannot be imported directly, and this
// repo has no existing convention for splitting a CI script into an
// importable package, so subprocess invocation is the least-invasive reuse
// path that does not touch L1's already-committed file.
//
// CROSS-REPO INPUTS: the endpoint-profile schema
// (contracts/auth/v1/endpoint-profile.schema.json), the credential-class
// closed vocabulary (contracts/auth/v1/credential-classes.json) and that
// vocabulary's own schema (contracts/auth/v1/credential-classes.schema.json)
// are OWNED BY OPS (docs/endpoint-profiles.md: "Shared schema (owned by ops,
// reused as is)") and are NOT vendored into this repo. This gate takes their
// paths as REQUIRED flags rather than defaulting to a same-repo path that
// would not exist in a real acr-only checkout. .github/workflows/ci.yml
// supplies them from a sparse checkout of the ops repo at the commit named in
// ci/ops-contract.pin.
//
// KNOWN LIMITS -- each carries a ticket, because a documented limitation with
// no ticket reads as an excuse and one with a ticket reads as a known gap
// someone owns:
//   - Discovery re-derives registrations from SOURCE TEXT, not from a served
//     router object, so a registration it cannot resolve is not cross-checked.
//     It fails closed (UNRESOLVED REGISTRATION) rather than skipping.
//     CHAOS-4761.
//   - Multi-mount route collapse in the discovery half: CHAOS-4760.
//   - Anchor CONTENT verification is a construct match, not a proof that the
//     construct is the validator or that a given route reaches it.
//   - Every anchor (primary_validator, reachable_validators[], issued_credential[])
//     carries an explicit marker (the anchor's `note` field: the source text
//     that opens a call or a `func` declaration, or the first backticked span
//     of a longer note) that this gate finds in the PARSED SOURCE, as an AST
//     node (CHAOS-7128, extended to all three kinds and from text to AST by
//     CHAOS-7245): the marker must START a call or a function declaration, so
//     the same text inside a string literal, a comment or another call's
//     arguments is not the anchor (ANCHOR MARKER NOT A CODE NODE). An
//     issued_credential anchor carries two markers: the enclosing `func`
//     declaration and the mint call inside its body, exactly once
//     (ANCHOR CONTENT MISMATCH otherwise). The declared line is an advisory
//     hint and is not compared. One invariant per (file, marker): no line
//     holds two of its sites, and its site count equals the number of
//     distinct sites the rows declare (rows citing one shared definition line
//     are one site; a `func` declaration is always one). More = AMBIGUOUS
//     ANCHOR MARKER; none/fewer = ANCHOR MARKER NOT FOUND. The mint call must
//     be the anchored function's OWN call: any call inside a nested func literal
//     does not count (an uncalled, immediately invoked, deferred or go literal
//     alike), and neither does a call no execution reaches (CHAOS-7280): in a
//     branch a constant condition rules out (literals, true/false, the
//     package's and the function's own constants, folded), in a tagless switch
//     case that is constant false, or after a statement that never falls
//     through (return, break, continue, goto, panic, an if whose branches all
//     end) and before the next label. A condition that is not constant is not
//     judged. Generic function declarations are not supported as anchors
//     (refused, fail closed).
//   - A validator anchor (primary_validator, reachable_validators[]) is BOUND
//     to its row's route (CHAOS-7280), through the wrapper-chain walk of the
//     route's registration (see "wrapper-chain reconciliation" below): a call
//     marker, the route's OWN call, must sit (innermost enclosing declaration,
//     on a path the rule above does not rule out) in a function on the route's
//     handler path: the function that registers it, or a builder or wrapper
//     the walk resolves in a handler position. A `func` marker must declare a
//     function the walk reaches from the route: on the handler path, called
//     from it, or a method of the guard's own type the guard calls (the rows
//     marked by protectedRuntimeHandler's declaration, by
//     authenticateWebAssertion's). ANCHOR OFF ROUTE otherwise. Still not proof
//     (CHAOS-4780): the walk is lexical, so a bound anchor is ON the route's
//     chain, not shown to run; and a call in a func literal of a builder counts
//     as the builder's.
//   - Two rows whose primary_validator anchors point at the SAME source line
//     (two rows can share one dispatch line) necessarily
//     share one marker too. If both anchors drift onto the same wrong line at
//     once, the marker re-location cannot tell them apart: CHAOS-5652.
//   - The inventory's declared source_commit and credential_class_source are
//     NOT verified by this gate: CHAOS-4765.
//   - CHAOS-7128: rows address a surface by SYMBOL, not line. A row is matched
//     to a discovered registration by (source.file, method, route); a
//     primary_validator anchor is located by its `note` marker. The
//     source.line / anchor.line values remain in the file only because the
//     ops-owned schema requires them, and are advisory hints: a moved line
//     passes (CHAOS-7245: nothing reads the file's content at a declared
//     line), a renamed/removed route (PHANTOM ROW + UNOWNED SURFACE) or a
//     marker that no longer exists (ANCHOR MARKER NOT FOUND) fails loudly.
//     Two registrations on one line are therefore both profilable
//     (CHAOS-4774's limitation no longer applies to source rows).
//   - The inventory's declared source_commit and credential_class_source are
//     NOT verified by this gate: CHAOS-4765.
//   - ★ WHAT THE CLAIM RECONCILIATION DOES AND DOES NOT PROVE. Each row's
//     classification and primary_validator are reconciled with the WRAPPER
//     CHAIN found in the parsed registration (see "wrapper-chain
//     reconciliation" below): a public row on a route whose chain contains a
//     guard fails, a protected row on a route whose chain contains none fails
//     unless its gaps carry an exact `wrapper-chain: <reason>` entry, a
//     primary_validator of null on a guarded row fails, and a chain the walk
//     cannot resolve fails closed. That is a LEXICAL claim: a guard call sits
//     in the chain. It is not a proof that control flow reaches the guard,
//     that the scope it names is the right one, that the credential classes a
//     row lists are the ones the guard accepts, or that the primary_validator
//     anchor is the guard that actually protects this route. CHAOS-4780,
//     CHAOS-10101.
//   - Two checks in scripts/ci/test-workflow-contract.sh assert a guard is
//     PRESENT rather than that its property HOLDS: CHAOS-4781.
//
// Usage:
//
//	go run ./ci/checkendpointprofiles \
//	    -root PATH \
//	    -inventory contracts/auth/v1/endpoint-profiles.acr.json \
//	    -schema /path/to/endpoint-profile.schema.json \
//	    -credential-classes /path/to/credential-classes.json \
//	    -credential-classes-schema /path/to/credential-classes.schema.json \
//	    [-sidecar-guard internal/sidecar/api_client_credential_class_guard_test.go]
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/printer"
	"go/token"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	// LIBRARY CONSTRAINT (decision-sheet B12, commit 8ced6f749; recorded
	// here too because a sheet entry is not where someone swapping a
	// dependency looks): the schema declares Draft 2020-12
	// ("$schema": "https://json-schema.org/draft/2020-12/schema"). This
	// repo's go.mod has THREE JSON Schema packages -- picking the wrong
	// one is a live mistake, not a hypothetical:
	//   - github.com/google/jsonschema-go (this one): doc.go states it
	//     validates "the draft 2020-12 and draft-07 specifications" and
	//     that other drafts are "not supported." Correct.
	//   - github.com/xeipuuv/gojsonschema: NEVER use here. Its draft.go:30-33
	//     caps out at Draft 7 -- against a 2020-12 schema it would silently
	//     accept constructs it cannot interpret, producing a green gate
	//     that checks LESS than it claims. The exact failure class this
	//     whole file exists to close.
	//   - github.com/invopop/jsonschema: a schema GENERATOR, not a
	//     validator -- wrong tool entirely.
	jsonschema "github.com/google/jsonschema-go/jsonschema"
)

// --- discovery report shape (mirrors ci/discover_acr_routes.go's Report) --

type discoveredRoute struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	// Service is the deployed app whose mux discovery found this route on.
	// See discover_acr_routes.go's deployedService for why discovery can
	// state this at all.
	Service string `json:"service"`
}

type discoverReport struct {
	Routes     []discoveredRoute `json:"routes"`
	Unresolved []string          `json:"unresolved"`
}

type surfaceKey struct {
	File string
	Line int
}

// routeKey is a REST surface's identity (CHAOS-7128): the registering file
// plus the mux pattern's method and path. A row is matched to a discovered
// surface by this key, never by line number, so an unrelated edit that
// shifts a registration does not invalidate its row, while a renamed or
// removed route (a changed method or path) fails loudly as PHANTOM ROW +
// UNOWNED SURFACE. The rows' source.line / anchor.line values stay in the
// file because the ops-owned schema requires them, but they are advisory
// hints only.
// markerKey identifies a primary_validator marker: the anchor's file and its
// literal `note` text (CHAOS-7128).
type markerKey struct {
	Path string
	Note string
}

type routeKey struct {
	File   string
	Method string
	Path   string
}

func runDiscovery(root, discovererPath string) (*discoverReport, error) {
	tmp, err := os.CreateTemp("", "acr-discover-*.json")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)

	// discover_acr_routes.go's relPath() reports each route's file relative
	// to the PROCESS'S CURRENT WORKING DIRECTORY (os.Getwd()), matching its
	// documented "go run ci/discover_acr_routes.go" invocation from the repo
	// root -- not relative to -root. Running it with cmd.Dir unset would
	// inherit THIS process's cwd (e.g. ci/checkendpointprofiles when driven
	// by `go test`, or wherever `go run` for this gate itself was launched
	// from), producing paths like "../../internal/api/app.go" that never
	// match the inventory's repo-relative anchors. Set Dir = root so the
	// subprocess's cwd IS root, exactly matching the discoverer's own
	// documented usage, for both the real tree and a tmp_path fixture root.
	cmd := exec.Command("go", "run", discovererPath, "-root", root, "-out", tmpPath)
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("running discover_acr_routes: %w", err)
	}

	raw, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, err
	}
	var report discoverReport
	if err := json.Unmarshal(raw, &report); err != nil {
		return nil, fmt.Errorf("parsing discovery report: %w", err)
	}
	return &report, nil
}

// --- generic JSON helpers --------------------------------------------------

func loadJSON(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	return out, nil
}

func asObject(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asArray(v any) []any {
	a, _ := v.([]any)
	return a
}

// asCanonicalPath reads a repo-relative path field and canonicalizes it
// (filepath.ToSlash(filepath.Clean)) so `internal/api/./app.go` and
// `internal/api/app.go` are ONE key for site counting, marker occurrences
// and route ownership (r3 P1). Cleaning never hides an escape: ".." prefixes
// and absolute paths survive Clean and are still rejected by
// anchorPathWithinRoot / checkAnchorExists.
func asCanonicalPath(v any) (string, bool) {
	s, ok := asString(v)
	if !ok || s == "" {
		return s, ok
	}
	return filepath.ToSlash(filepath.Clean(s)), true
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// NOTE ON LIVE VOCABULARY (merge-gate round on 896ca76e): this file used to
// carry a schemaEnum() helper that read a field's enum out of the schema, and
// a test named for the gate's live-vocabulary property that called only that
// helper. The helper had NO call path from check() -- it was dead code, and
// the test that appeared to prove the property proved nothing about the gate.
// Both are gone. The property is real and is delivered by validateAgainstSchema
// below: full Draft 2020-12 validation reads every enum out of the schema
// document by construction, so a schema-level vocabulary addition is accepted
// with zero checker change. That is proven at GATE level, through check(), by
// TestGateReadsIssuedCredentialDirectionAndExposureReachabilityLive.

// validateAgainstSchema validates one loaded JSON document against one
// Draft 2020-12 schema file, appending each reported violation to errs under
// the given label. ONE code path for both documents the gate validates: the
// merge-gate round found the credential-class document going unvalidated
// precisely because it had no path through here, and two parallel
// implementations would let that happen again.
//
// A failure to read, parse or resolve the SCHEMA ITSELF is returned as an
// error rather than appended: the gate must fail loudly when it cannot
// validate, never report a clean run it did not perform.
func validateAgainstSchema(schemaPath string, document any, label string, errs *[]string) error {
	schemaBytes, err := os.ReadFile(schemaPath)
	if err != nil {
		return fmt.Errorf("reading schema %s: %w", schemaPath, err)
	}
	var schemaTyped jsonschema.Schema
	if err := json.Unmarshal(schemaBytes, &schemaTyped); err != nil {
		return fmt.Errorf("parsing schema %s: %w", schemaPath, err)
	}
	resolved, err := schemaTyped.Resolve(&jsonschema.ResolveOptions{Loader: siblingSchemaLoader(schemaPath, schemaTyped.ID)})
	if err != nil {
		return fmt.Errorf("resolving schema %s: %w", schemaPath, err)
	}
	if err := resolved.Validate(document); err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				*errs = append(*errs, label+": "+line)
			}
		}
	}
	return nil
}

// siblingSchemaLoader serves a $ref that points at another ops-owned schema
// file. ops' credential-classes.schema.json borrows two properties from
// jsonschema/endpoint-auth-profile.v1.schema.json, addressed relative to its
// own $id, so a standalone compile cannot resolve it and the first pin that
// carries the $ref could not be adopted (the schemas are fetched, not vendored).
//
// The loader is deliberately narrow, so it can only fail closed: a URI is
// loaded only when it lies under the directory of the root schema's own $id,
// and is then read from the same relative path beside the root schema file. A
// URI under any other base, a path that climbs out of that base, and a file
// that was not fetched are all errors that name the reference; none is skipped.
func siblingSchemaLoader(schemaPath, rootID string) jsonschema.Loader {
	return func(uri *url.URL) (*jsonschema.Schema, error) {
		base, err := url.Parse(rootID)
		if err != nil || rootID == "" || base.Host == "" {
			return nil, fmt.Errorf("schema reference %s cannot be loaded: %s has no absolute $id to resolve it against", uri, schemaPath)
		}
		baseDir := path.Dir(base.Path) + "/"
		if uri.Scheme != base.Scheme || uri.Host != base.Host || !strings.HasPrefix(uri.Path, baseDir) {
			return nil, fmt.Errorf("schema reference %s is outside the $id base %s%s%s of %s and is not loaded", uri, base.Scheme+"://", base.Host, baseDir, schemaPath)
		}
		rel := path.Clean(strings.TrimPrefix(uri.Path, baseDir))
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || path.IsAbs(rel) {
			return nil, fmt.Errorf("schema reference %s escapes the $id base of %s", uri, schemaPath)
		}
		schemaDir := filepath.Dir(schemaPath)
		file := filepath.Join(schemaDir, filepath.FromSlash(rel))
		// A fetched file may be a symlink; the file read must still lie under
		// the root schema's directory, or the gate would validate against a
		// schema that is not the one the $ref names and report nothing.
		if real, err := filepath.EvalSymlinks(file); err == nil {
			realDir, dirErr := filepath.EvalSymlinks(schemaDir)
			if dirErr != nil {
				return nil, fmt.Errorf("schema reference %s: resolving the directory of %s: %w", uri, schemaPath, dirErr)
			}
			if r, relErr := filepath.Rel(realDir, real); relErr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				return nil, fmt.Errorf("schema reference %s resolves through a symlink to %s, outside the directory of %s", uri, real, schemaPath)
			}
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("schema reference %s needs %s, which was not found beside %s (add it to the sparse checkout of the ops contract): %w", uri, rel, schemaPath, err)
		}
		var ref jsonschema.Schema
		if err := json.Unmarshal(data, &ref); err != nil {
			return nil, fmt.Errorf("parsing referenced schema %s: %w", file, err)
		}
		return &ref, nil
	}
}

// credentialClassVocabulary reduces the ops-owned credential-class document
// to the set of ids the inventory may reference, AND reports ids declared
// more than once.
//
// Merge-gate finding (CHAOS-3273, terra round on 896ca76e; the same class
// ops fixed): the previous version collapsed classes into a set and returned
// only that, so two CONFLICTING definitions of one class_id -- different
// issuer, different validator, different lifecycle authority -- both
// survived as a single set member and the gate returned no errors. A closed
// vocabulary that can hold one id twice with two meanings is not closed.
//
// This cannot be expressed in JSON Schema: uniqueness of a field ACROSS
// objects in an array has no keyword (uniqueItems compares whole items, so
// two entries differing in any other field are already "unique"). It is a
// checker rule by necessity, not by preference.
func credentialClassVocabulary(credentialClasses map[string]any) (map[string]bool, []string) {
	classes := asArray(credentialClasses["classes"])
	out := map[string]bool{}
	counts := map[string]int{}
	var order []string
	for _, c := range classes {
		obj := asObject(c)
		if id, ok := asString(obj["class_id"]); ok {
			if counts[id] == 0 {
				order = append(order, id)
			}
			counts[id]++
			out[id] = true
		}
	}
	var errs []string
	for _, id := range order {
		if counts[id] > 1 {
			errs = append(errs, fmt.Sprintf(
				"DUPLICATE CREDENTIAL CLASS: class_id %q is declared %d times in the credential-class document -- "+
					"a closed vocabulary cannot hold one id with two definitions (JSON Schema cannot express cross-object id uniqueness)",
				id, counts[id],
			))
		}
	}
	return out, errs
}

// Names in the sidecar transport guard test that this gate reads. The test
// holds a copy of the ops class_ids (acr does not vendor credential-classes.json):
// the accepted class as a constant, every other class as the first argument of a
// row(...) or hexNeedle(...) call in otherClassRows.
const (
	sidecarGuardOwnClassConst = "ownCredentialClassID"
	sidecarGuardRowsFunc      = "otherClassRows"
)

var sidecarGuardRowCalls = map[string]bool{"row": true, "hexNeedle": true}

// sidecarGuardClassIDs reads the class ids the sidecar guard test table
// covers, from the PARSED test source (an id inside a comment or a string that
// is not a row's first argument does not count). It fails closed: an unreadable
// file, a missing constant or function, or an empty table is an error, never an
// empty set that would read as "nothing to compare".
func sidecarGuardClassIDs(guardPath string) (map[string]bool, []string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, guardPath, nil, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing sidecar guard test table: %w", err)
	}
	ids := map[string]bool{}
	var dups []string
	add := func(id string) {
		if ids[id] {
			dups = append(dups, id)
		}
		ids[id] = true
	}
	ownFound := false
	var rowsFunc *ast.FuncDecl
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok != token.CONST {
				continue
			}
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if name.Name != sidecarGuardOwnClassConst || i >= len(vs.Values) {
						continue
					}
					if id, ok := stringLiteral(vs.Values[i]); ok {
						add(id)
						ownFound = true
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == sidecarGuardRowsFunc {
				rowsFunc = d
			}
		}
	}
	if !ownFound {
		return nil, nil, fmt.Errorf("sidecar guard test table unparseable: no string constant %s in %s", sidecarGuardOwnClassConst, guardPath)
	}
	if rowsFunc == nil || rowsFunc.Body == nil {
		return nil, nil, fmt.Errorf("sidecar guard test table unparseable: no function %s in %s", sidecarGuardRowsFunc, guardPath)
	}
	rows := 0
	ast.Inspect(rowsFunc.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		fn, ok := call.Fun.(*ast.Ident)
		if !ok || !sidecarGuardRowCalls[fn.Name] {
			return true
		}
		if id, ok := stringLiteral(call.Args[0]); ok {
			add(id)
			rows++
		}
		return true
	})
	if rows == 0 {
		return nil, nil, fmt.Errorf("sidecar guard test table unparseable: %s in %s holds no row(...) or hexNeedle(...) class id", sidecarGuardRowsFunc, guardPath)
	}
	return ids, dups, nil
}

func stringLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	return v, err == nil
}

// sidecarGuardTableErrors compares the ops class vocabulary with the sidecar
// guard test table in BOTH directions: a class ops has and the table lacks is a
// class the transport guard is never shown (an ops addition the acr test did not
// follow); a table id ops lacks is a stale copy of a removed or renamed class.
func sidecarGuardTableErrors(classVocab map[string]bool, guardPath string) []string {
	table, dups, err := sidecarGuardClassIDs(guardPath)
	if err != nil {
		return []string{"SIDECAR GUARD TABLE UNPARSEABLE: " + err.Error()}
	}
	var errs []string
	for _, id := range sortedKeys(classVocab) {
		if !table[id] {
			errs = append(errs, fmt.Sprintf(
				"CREDENTIAL CLASS MISSING FROM SIDECAR GUARD TABLE: ops class_id %q has no row in %s -- the transport guard is never shown a value of that class",
				id, filepath.Base(guardPath)))
		}
	}
	for _, id := range sortedKeys(table) {
		if !classVocab[id] {
			errs = append(errs, fmt.Sprintf(
				"SIDECAR GUARD TABLE CLASS NOT IN OPS: %q in %s is not a class_id in the pinned ops credential-classes.json (removed or renamed upstream)",
				id, filepath.Base(guardPath)))
		}
	}
	for _, id := range dups {
		errs = append(errs, fmt.Sprintf("DUPLICATE SIDECAR GUARD TABLE CLASS: %q is declared more than once in %s", id, filepath.Base(guardPath)))
	}
	return errs
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var advisoryFields = []string{
	"action", "resource_resolver", "current_state_cache_behavior",
	"entitlement_requirement", "disclosure_behavior", "token_shape",
}

// gapsNameField reports whether row.gaps has a string entry beginning "<field>:".
func gapsNameField(row map[string]any, field string) bool {
	for _, g := range asArray(row["gaps"]) {
		if s, ok := asString(g); ok && strings.HasPrefix(strings.TrimSpace(s), field+":") {
			return true
		}
	}
	return false
}

// gapsMention reports whether row.gaps contains an entry mentioning needle
// (case-sensitive substring, matching the ops checker's convention).
func gapsMention(row map[string]any, needle string) bool {
	gaps := asArray(row["gaps"])
	for _, g := range gaps {
		if s, ok := asString(g); ok && containsFold(s, needle) {
			return true
		}
	}
	return false
}

func containsFold(haystack, needle string) bool {
	hl := toLower(haystack)
	nl := toLower(needle)
	return indexOf(hl, nl) >= 0
}

func toLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func indexOf(haystack, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	for i := 0; i+n <= len(haystack); i++ {
		if haystack[i:i+n] == needle {
			return i
		}
	}
	return -1
}

// --- the gate ---------------------------------------------------------------

// Required-field / top-level-shape / enum vocabulary rules formerly lived
// here as hand-rolled package vars (topLevelRequired, rowRequired). They
// are now enforced by real Draft 2020-12 validation against the schema
// itself (see check()) -- keeping a parallel hand-rolled list invites
// exactly the drift Codex found: a schema-declared rule this file never
// re-derived.

func check(root, inventoryPath, schemaPath, credentialClassesPath, credentialClassesSchemaPath, discovererPath, sidecarGuardPath string) ([]string, error) {
	var errs []string

	inventory, err := loadJSON(inventoryPath)
	if err != nil {
		return nil, fmt.Errorf("loading inventory: %w", err)
	}
	credentialClasses, err := loadJSON(credentialClassesPath)
	if err != nil {
		return nil, fmt.Errorf("loading credential classes: %w", err)
	}
	classVocab, vocabErrs := credentialClassVocabulary(credentialClasses)
	errs = append(errs, vocabErrs...)
	errs = append(errs, sidecarGuardTableErrors(classVocab, sidecarGuardPath)...)

	// Merge-gate finding (CHAOS-3273, terra round on 896ca76e): the
	// credential-class document was loaded only to harvest ids, and never
	// validated against credential-classes.schema.json -- the schema that
	// makes each entry carry an issuer, a validator, a lifecycle authority
	// and an allowed route set. Every class reduced to bare {"class_id":
	// "..."} therefore passed. The inventory's closed vocabulary was being
	// enforced against a document whose own contents nothing checked, which
	// makes "closed vocabulary" a claim about ids only.
	if err := validateAgainstSchema(credentialClassesSchemaPath, credentialClasses, "CREDENTIAL CLASS SCHEMA VIOLATION", &errs); err != nil {
		return nil, err
	}

	report, err := runDiscovery(root, discovererPath)
	if err != nil {
		return nil, err
	}

	// CHAOS-7128: a row addresses a surface by (file, method, route), so two
	// registrations written on ONE line are both profilable and a moved line
	// never invalidates a row. Only a same method+route registered twice in
	// one file is a collision (DUPLICATE REGISTRATION below).
	discoveredKeys := map[routeKey]discoveredRoute{}
	for _, r := range report.Routes {
		key := routeKey{r.File, r.Method, r.Path}
		if _, clash := discoveredKeys[key]; clash {
			errs = append(errs, fmt.Sprintf(
				"DUPLICATE REGISTRATION: %s registers %s %s more than once -- a row addresses a surface by "+
					"method+route, so the duplicate cannot be profiled separately",
				r.File, r.Method, r.Path,
			))
			continue
		}
		discoveredKeys[key] = r
	}

	// Codex-verified gap (round 1): discovery's Unresolved field -- lines
	// matching mux.Handle(...)/mux.HandleFunc(...) whose pattern expression
	// could not be resolved to a literal, so they never became a Route at
	// all -- was ignored here. A dynamically-expressed registration this
	// discoverer cannot parse would be entirely invisible to the
	// unowned-surface check below: not a missing row, an INVISIBLE route.
	// Fail closed instead: "cannot resolve" must never mean "cannot see".
	for _, u := range report.Unresolved {
		errs = append(errs, fmt.Sprintf(
			"UNRESOLVED REGISTRATION: discovery could not resolve a route pattern (%s) -- "+
				"resolve it in discover_acr_routes.go or the gate cannot guard it (guardrail G-1)",
			u,
		))
	}

	// FULL Draft 2020-12 JSON Schema validation over the whole document
	// (top-level shape, every row's required fields, every field's declared
	// type/enum, including nested $defs like issuedCredential.direction and
	// exposure.reachability) -- real structural validation via
	// github.com/google/jsonschema-go (already a direct dependency; see
	// tests/fullstack/assertrun/schema.go for the same pattern in this
	// repo), never a hand-rolled re-derivation of the schema's own rules.
	// Codex-verified gap (round 1): the hand-rolled version only checked
	// TOP-LEVEL shape plus a handful of per-field enums (two of which --
	// issued_credential.direction, exposure.reachability -- were hardcoded
	// Go maps instead of read from the schema); nothing checked row-level
	// field TYPES at all, so a row with an obviously wrong type anywhere
	// passed silently.
	if err := validateAgainstSchema(schemaPath, inventory, "JSON SCHEMA VIOLATION", &errs); err != nil {
		return nil, err
	}

	chains := discoverChains(root, report.Routes)
	rowsRaw, _ := inventory["rows"].([]any)

	idsSeen := map[string]int{}
	rowKeys := map[routeKey]bool{}
	// Every (file, method, route) claimed as a row's `source`, mapped to every
	// row id that claims it -- a discovered surface must be owned by EXACTLY one
	// row. Codex-verified gap (round 1): two rows with DIFFERENT ids both
	// anchored at the same surface (possibly with conflicting
	// classifications) previously returned OK -- worse than a missing row,
	// since both look registered. Not expressible as a JSON Schema
	// constraint; it's a cross-row uniqueness rule.
	surfaceOwners := map[routeKey][]string{}

	// Per (file, marker): the DISTINCT declared lines across every row's
	// anchors of every kind (primary_validator, reachable_validators,
	// issued_credential) -- the number of sites the rows claim (rows citing
	// one shared definition line are one site). checkAnchorMarker requires
	// the marker's occurrence count in the file to equal it; the lines
	// themselves are only counted and ranked, never compared with the file.
	declaredSites := map[markerKey]map[int]bool{}
	sources := sourceCache{}
	for _, raw := range rowsRaw {
		for _, a := range rowAnchorObjects(asObject(raw)) {
			path, _ := asCanonicalPath(a["path"])
			lineF, _ := a["line"].(float64)
			if path == "" || lineF < 1 {
				continue
			}
			note, _ := asString(a["note"])
			if marker, _ := anchorMarkers(note); marker != "" {
				mk := markerKey{path, marker}
				if declaredSites[mk] == nil {
					declaredSites[mk] = map[int]bool{}
				}
				declaredSites[mk][int(lineF)] = true
			}
		}
	}

	for idx, raw := range rowsRaw {
		row := asObject(raw)
		id, _ := asString(row["id"])
		if id == "" {
			id = fmt.Sprintf("<row %d, no id>", idx)
		}

		// 3. duplicate id.
		if rid, ok := asString(row["id"]); ok {
			if firstIdx, seen := idsSeen[rid]; seen {
				errs = append(errs, fmt.Sprintf("DUPLICATE ID: %q used by more than one row (first seen at index %d, again at %d)", rid, firstIdx, idx))
			} else {
				idsSeen[rid] = idx
			}
		}

		// CHAOS-7280: the route's wrapper-chain verdict, which a validator
		// anchor is bound to (bindAnchor). A row discovery did not find has
		// none: PHANTOM ROW reports it.
		var route *chainVerdict
		if src := asObject(row["source"]); src != nil {
			file, _ := asCanonicalPath(src["file"])
			method, _ := asString(row["method"])
			path, _ := asString(row["route"])
			if v, ok := chains[routeKey{file, method, path}]; ok {
				route = &v
			}
		}

		classification, _ := asString(row["classification"])
		if classification == "public" {
			rationale, _ := asString(row["public_rationale"])
			if rationale == "" {
				errs = append(errs, fmt.Sprintf("MISSING public_rationale: row %q is classification=public but public_rationale is null/empty", id))
			}
		}
		if classification == "protected" {
			if len(asArray(row["accepted_credential_classes"])) == 0 {
				errs = append(errs, fmt.Sprintf("EMPTY accepted_credential_classes: row %q is classification=protected but lists no accepted credential class", id))
			}
		}

		for _, c := range asArray(row["accepted_credential_classes"]) {
			cls, _ := asString(c)
			if !classVocab[cls] {
				errs = append(errs, fmt.Sprintf("UNKNOWN accepted_credential_class: row %q claims %q, not in credential-classes.json's closed vocabulary", id, cls))
			}
		}

		// Advisory fields: absent = not applicable, null = undetermined and
		// needs a gaps entry beginning "<field>:". A substring match would
		// let prose such as "transaction details" excuse a null action.
		for _, field := range advisoryFields {
			if v, present := row[field]; present && v == nil && !gapsNameField(row, field) {
				errs = append(errs, fmt.Sprintf("UNSTATED NULL: row %q has %s=null (undetermined) with no gaps entry beginning %q; use an absent field when it does not apply", id, field, field+":"))
			}
		}

		// issued_credential: four-valued (absent / null / [] / [entries]).
		if icRaw, present := row["issued_credential"]; present {
			switch ic := icRaw.(type) {
			case nil:
				if !gapsMention(row, "issued_credential") {
					errs = append(errs, fmt.Sprintf("UNSTATED NULL: row %q has issued_credential=null (undetermined) with no gaps entry explaining it", id))
				}
			case []any:
				for entryIdx, entryRaw := range ic {
					entry := asObject(entryRaw)
					if entry == nil {
						continue // reported by the full schema validation above
					}
					classID, _ := asString(entry["class_id"])
					if !classVocab[classID] {
						errs = append(errs, fmt.Sprintf("UNKNOWN issued_credential class_id: row %q entry %d claims %q", id, entryIdx, classID))
					}
					anchorRaw, hasAnchor := entry["anchor"]
					if !hasAnchor || anchorRaw == nil {
						if !gapsMention(row, "issued_credential") {
							errs = append(errs, fmt.Sprintf("UNSTATED NULL: row %q issued_credential entry %d has anchor=null with no gaps entry explaining it", id, entryIdx))
						}
					} else {
						anchorObj := asObject(anchorRaw)
						checkAnchorExists(root, id, anchorObj, &errs, "issued_credential anchor")
						checkAnchorMarker(root, id, "issued_credential", anchorObj, declaredSites, sources, &errs)
					}
				}
			}
			// default (not a list, not nil): reported by the full schema
			// validation above.
		}

		// exposure: absent / null / object, reachability=unknown gated.
		if expRaw, present := row["exposure"]; present {
			switch exp := expRaw.(type) {
			case nil:
				if !gapsMention(row, "exposure") {
					errs = append(errs, fmt.Sprintf("UNSTATED NULL: row %q has exposure=null (undetermined) with no gaps entry explaining it", id))
				}
			case map[string]any:
				reachability, _ := asString(exp["reachability"])
				src, _ := asString(exp["source"])
				if src == "" {
					errs = append(errs, fmt.Sprintf("MISSING exposure.source: row %q has an exposure claim with no source artifact cited", id))
				}
				if reachability == "unknown" && !gapsMention(row, "exposure") {
					errs = append(errs, fmt.Sprintf("UNSTATED NULL: row %q has exposure.reachability='unknown' with no gaps entry explaining it", id))
				}
			}
			// default: reported by the full schema validation above.
		}

		// primary_validator.anchor null. NOTE: this is about anchor being
		// null while primary_validator itself is a present object (an
		// unresolved anchor on a validator the row DOES claim to have) --
		// distinct from primary_validator itself being null, which is
		// schema-legal for a genuinely public route with no validator at
		// all (falls through the pv != nil guard below). Codex-verified
		// gap (round 1): this used to be scoped to classification ==
		// "protected" only, so a PUBLIC row could set an anchor object
		// with anchor=null and gaps=[] and pass -- but the schema's anchor
		// rule ("null MUST be paired with a gaps entry") is unconditional
		// on classification.
		if pv := asObject(row["primary_validator"]); pv != nil {
			anchorRaw, hasAnchor := pv["anchor"]
			if !hasAnchor || anchorRaw == nil {
				if !gapsMention(row, "primary_validator") {
					errs = append(errs, fmt.Sprintf("UNSTATED NULL: row %q has primary_validator.anchor=null and no gaps entry explaining it", id))
				}
			} else {
				checkAnchorExists(root, id, asObject(anchorRaw), &errs, "primary_validator anchor")
				if checkAnchorMarker(root, id, "primary_validator", asObject(anchorRaw), declaredSites, sources, &errs) != nil && route != nil {
					bindAnchor(root, id, "primary_validator", asObject(anchorRaw), *route, sources, &errs)
				}
			}
		}

		// reachable_validators anchors.
		for rvIdx, rvRaw := range asArray(row["reachable_validators"]) {
			rv := asObject(rvRaw)
			anchorRaw, hasAnchor := rv["anchor"]
			if !hasAnchor || anchorRaw == nil {
				if !gapsMention(row, "reachable_validator") {
					errs = append(errs, fmt.Sprintf("UNSTATED NULL: row %q reachable_validators[%d] has anchor=null and no gaps entry explaining it", id, rvIdx))
				}
			} else {
				rvLabel := fmt.Sprintf("reachable_validators[%d]", rvIdx)
				checkAnchorExists(root, id, asObject(anchorRaw), &errs, rvLabel+" anchor")
				if checkAnchorMarker(root, id, rvLabel, asObject(anchorRaw), declaredSites, sources, &errs) != nil && route != nil {
					bindAnchor(root, id, rvLabel, asObject(anchorRaw), *route, sources, &errs)
				}
			}
		}

		// source anchor.
		src := asObject(row["source"])
		if src != nil {
			file, _ := asCanonicalPath(src["file"])
			rowMethod, _ := asString(row["method"])
			rowRoute, _ := asString(row["route"])
			if file != "" && rowMethod != "" && rowRoute != "" {
				key := routeKey{file, rowMethod, rowRoute}
				rowKeys[key] = true
				surfaceOwners[key] = append(surfaceOwners[key], id)
				if v, ok := chains[key]; ok {
					reconcileChain(id, classification, row, v, &errs)
				}
			}
		}
	}

	// 3b. duplicate surface ownership: two DIFFERENT ids both claiming the
	// same discovered (file, line) surface.
	for key, owners := range surfaceOwners {
		if len(owners) > 1 {
			sorted := append([]string(nil), owners...)
			sort.Strings(sorted)
			errs = append(errs, fmt.Sprintf(
				"DUPLICATE SURFACE OWNERSHIP: rows %v all claim %s %s in %s -- exactly one row may own a discovered surface",
				sorted, key.Method, key.Path, key.File,
			))
		}
	}

	// 1 & 2. bidirectional surface/row parity.
	sortedDiscoveredKeys := make([]routeKey, 0, len(discoveredKeys))
	for k := range discoveredKeys {
		sortedDiscoveredKeys = append(sortedDiscoveredKeys, k)
	}
	sort.Slice(sortedDiscoveredKeys, func(i, j int) bool {
		if sortedDiscoveredKeys[i].File != sortedDiscoveredKeys[j].File {
			return sortedDiscoveredKeys[i].File < sortedDiscoveredKeys[j].File
		}
		if sortedDiscoveredKeys[i].Path != sortedDiscoveredKeys[j].Path {
			return sortedDiscoveredKeys[i].Path < sortedDiscoveredKeys[j].Path
		}
		return sortedDiscoveredKeys[i].Method < sortedDiscoveredKeys[j].Method
	})
	for _, key := range sortedDiscoveredKeys {
		if !rowKeys[key] {
			errs = append(errs, fmt.Sprintf("UNOWNED SURFACE: rest route %s %s in %s (discovered at line %d) has no row in %s. Add an owning row (guardrail G-1).", key.Method, key.Path, key.File, discoveredKeys[key].Line, filepath.Base(inventoryPath)))
		}
	}

	for idx, raw := range rowsRaw {
		row := asObject(raw)
		id, _ := asString(row["id"])
		if id == "" {
			id = fmt.Sprintf("<row %d, no id>", idx)
		}
		src := asObject(row["source"])
		if src == nil {
			continue
		}
		file, _ := asCanonicalPath(src["file"])
		method, _ := asString(row["method"])
		route, _ := asString(row["route"])
		surface, ok := discoveredKeys[routeKey{file, method, route}]
		if !ok {
			errs = append(errs, fmt.Sprintf("PHANTOM ROW: row %q claims %s %s in %s which independent discovery did not find (renamed or removed route -- re-key or remove the row)", id, method, route, file))
			continue
		}
		line := surface.Line // discovered line, for messages only

		// 5. content/anchor drift: matched row vs discovered surface.
		if sk, _ := asString(row["surface_kind"]); sk != "rest" {
			errs = append(errs, fmt.Sprintf("STALE ANCHOR: row %q claims surface_kind=%q but %s:%d is a REST route (content drift)", id, sk, file, line))
		}

		// Merge-gate finding (CHAOS-3273, terra round on 896ca76e; same
		// class ops fixed in 4bab8745b): `service` was validated against
		// the schema's closed enum but never compared with what discovery
		// actually found, so relabelling a row to a DIFFERENT VALID value
		// returned OK. That is not a cosmetic mislabel. `service` selects
		// which deployed app -- and therefore which middleware stack --
		// the row's whole security analysis applies to, so a row attributed
		// to the wrong app silently invalidates its own reasoning while
		// still satisfying guardrail G-1.
		//
		// Only compared when discovery states a service: an older
		// discoverer report (or a future one that walks a source it cannot
		// attribute) leaves it empty, and comparing against "" would
		// manufacture a failure on every row rather than checking anything.
		if surface.Service != "" {
			if svc, _ := asString(row["service"]); svc != surface.Service {
				errs = append(errs, fmt.Sprintf(
					"SERVICE MISMATCH: row %q claims service=%q but %s:%d is registered on the %q mux "+
						"(the row's reachable-validator and middleware reasoning is attributed to the wrong deployed app)",
					id, svc, file, line, surface.Service,
				))
			}
		}
	}

	sort.Strings(errs)
	return errs, nil
}

func checkAnchorExists(root, rowID string, anchor map[string]any, errs *[]string, label string) {
	if anchor == nil {
		*errs = append(*errs, fmt.Sprintf("SCHEMA VIOLATION: row %q %s must be an object or null", rowID, label))
		return
	}
	path, _ := asString(anchor["path"])
	lineF, _ := anchor["line"].(float64)
	if path == "" {
		*errs = append(*errs, fmt.Sprintf("STALE ANCHOR: row %q %s has no path", rowID, label))
		return
	}
	// Merge-gate round 2 (CHAOS-3273, EXECUTED): the path was joined to root
	// with no containment check, so a row could name
	// "../../../../../../etc/hosts" as its authentication validator and the
	// gate returned OK. The schema's anchor path is defined as relative to
	// the owning repository; an anchor that leaves the repository is not a
	// stale claim about this codebase, it is a claim about a different one.
	if !anchorPathWithinRoot(root, path) {
		*errs = append(*errs, fmt.Sprintf(
			"ANCHOR ESCAPES REPO: row %q %s references %q, which is absolute or resolves outside the repository root -- "+
				"anchor paths are repo-relative by schema, and a validator anchored outside this repo cannot be verified by this gate",
			rowID, label, path,
		))
		return
	}
	full := filepath.Join(root, path)
	if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() {
		*errs = append(*errs, fmt.Sprintf("STALE ANCHOR: row %q %s references missing file %s", rowID, label, path))
		return
	}
	// CHAOS-7245: this check is deliberately blind to the FILE'S CONTENT at the
	// declared line. `line` / `line_end` are advisory hints (the ops schema
	// requires them), so an unrelated edit that shifts the anchored symbol
	// must not fail them: bounds against the file length and the triviality
	// of the declared line both did, and each unrelated 4-line insertion above
	// protectedRuntimeHandler failed ten rows as TRIVIAL ANCHOR. What the
	// anchor points AT is decided by its marker, at the marker's own site --
	// checkAnchorMarker. What is left here is the part of a hint that is wrong
	// whatever the file says: not a positive line, or a reversed range.
	line := int(lineF)
	if line < 1 {
		*errs = append(*errs, fmt.Sprintf("STALE ANCHOR: row %q %s in %s has line=%d, which is not a line number", rowID, label, path, line))
		return
	}
	// Merge-gate round 2 (EXECUTED): only the START line was validated, and
	// the issued-credential path silently CLAMPED a reversed range. The
	// shipped inventory already carried two of them (line=158 line_end=157,
	// line=185 line_end=184) -- both produced by a re-anchoring edit that
	// bumped `line` and left `line_end` behind. A range the gate silently
	// repairs is a range nobody is told is wrong.
	if raw, ok := anchor["line_end"]; ok && raw != nil {
		endF, isNum := raw.(float64)
		switch {
		case !isNum:
			*errs = append(*errs, fmt.Sprintf("SCHEMA VIOLATION: row %q %s line_end must be a number", rowID, label))
		case int(endF) < line:
			*errs = append(*errs, fmt.Sprintf(
				"INVALID ANCHOR RANGE: row %q %s has line_end=%d before line=%d in %s -- "+
					"a reversed range is silently clamped by readers, so it reads as verified while describing nothing",
				rowID, label, int(endF), line, path,
			))
		}
	}
}

// anchorMarkers splits an anchor's `note` into the source text the anchor is
// located by. The markers are the backtick-quoted spans of the note, in order
// (the rest of the note is prose for the reader); a note with no backticks is
// one marker, itself. marker is the first; mint is the second, or "" when there
// is none. A primary_validator or reachable_validators anchor needs marker
// only; an issued_credential anchor needs both (the enclosing func, then the
// mint call inside it).
func anchorMarkers(note string) (marker, mint string) {
	var spans []string
	rest := note
	for {
		open := strings.IndexByte(rest, '`')
		if open < 0 {
			break
		}
		n := strings.IndexByte(rest[open+1:], '`')
		if n < 0 {
			break
		}
		if n > 0 {
			spans = append(spans, rest[open+1:open+1+n])
		}
		rest = rest[open+1+n+1:]
	}
	switch len(spans) {
	case 0:
		return note, ""
	case 1:
		return spans[0], ""
	}
	return spans[0], spans[1]
}

// rowAnchorObjects returns every anchor object a row carries, of every kind
// the gate locates by marker: primary_validator, reachable_validators[] and
// issued_credential[]. A null or absent anchor is skipped (the "null needs a
// gaps entry" rules report it elsewhere).
func rowAnchorObjects(row map[string]any) []map[string]any {
	var out []map[string]any
	add := func(v any) {
		if a := asObject(v); a != nil {
			out = append(out, a)
		}
	}
	if pv := asObject(row["primary_validator"]); pv != nil {
		add(pv["anchor"])
	}
	for _, rv := range asArray(row["reachable_validators"]) {
		if o := asObject(rv); o != nil {
			add(o["anchor"])
		}
	}
	for _, ic := range asArray(row["issued_credential"]) {
		if o := asObject(ic); o != nil {
			add(o["anchor"])
		}
	}
	return out
}

// --- source, as an AST --------------------------------------------------------

// sourceFile is one anchored Go file, read and parsed once per gate run.
type sourceFile struct {
	src  []byte
	fset *token.FileSet
	file *ast.File
	err  error // read or parse error; os.IsNotExist for a missing file

	consts map[string]ast.Expr // the package's constants, read on first use (see packageConsts)
}

type sourceCache map[string]*sourceFile

func (c sourceCache) load(root, path string) *sourceFile {
	if sf, ok := c[path]; ok {
		return sf
	}
	sf := &sourceFile{}
	sf.src, sf.err = os.ReadFile(filepath.Join(root, path))
	if sf.err == nil {
		sf.fset = token.NewFileSet()
		sf.file, sf.err = parser.ParseFile(sf.fset, path, sf.src, parser.SkipObjectResolution)
	}
	c[path] = sf
	return sf
}

// codeSite is a node a marker resolved to.
type codeSite struct {
	line int
	off  int
	node ast.Node
}

func (sf *sourceFile) offset(p token.Pos) int { return sf.fset.Position(p).Offset }

// goFuncDeclRE captures the name of a `func Name(` or `func (recv T) Name(`
// declaration header.
var goFuncDeclRE = regexp.MustCompile(`^func\s+(?:\([^)]*\)\s*)?(\w+)\s*\(`)

// sites returns every AST node the marker text ANCHORS, in source order:
//   - a marker starting `func ` anchors a function or method declaration: the
//     marker must be a prefix of the declaration's own source text from its
//     `func` keyword, so it names the receiver and the declared function;
//   - any other marker anchors a call expression: the marker must be a prefix
//     of the call's own source text and open a call (a `(` after at least one
//     character), so the text before that `(` is the callee.
//
// Because a site is a node START, text that merely CONTAINS the marker -- in a
// string literal, in a comment, mid-expression, or in a call to some other
// function -- is not a site, however exactly it matches. That is the whole
// difference from a text search, and it is the point (CHAOS-7245 r1): a real
// validator call removed and its text left behind in a string used to satisfy
// the gate.
func (sf *sourceFile) sites(marker string) []codeSite {
	var (
		out    []codeSite
		seen   = map[int]bool{}
		isFunc = strings.HasPrefix(marker, "func ")
	)
	if isFunc {
		if !goFuncDeclRE.MatchString(marker) {
			return nil
		}
	} else if strings.IndexByte(marker, '(') < 1 {
		return nil
	}
	add := func(n ast.Node) {
		off := sf.offset(n.Pos())
		if seen[off] || !bytes.HasPrefix(sf.src[off:], []byte(marker)) {
			return
		}
		seen[off] = true
		out = append(out, codeSite{line: sf.fset.Position(n.Pos()).Line, off: off, node: n})
	}
	ast.Inspect(sf.file, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if isFunc {
				add(x)
			}
		case *ast.CallExpr:
			if !isFunc {
				add(x)
			}
		}
		return true
	})
	sort.Slice(out, func(i, j int) bool { return out[i].off < out[j].off })
	return out
}

// checkAnchorMarker requires every anchor -- primary_validator,
// reachable_validators[] and issued_credential[] alike -- to carry a marker in
// its `note` (see anchorMarkers) and locates the anchor by parsing the file and
// finding the AST node the marker anchors (see sourceFile.sites), never by the
// declared line number and never by a text search. It returns the site the
// anchor resolves to, or nil when it does not resolve (the reason is in errs,
// or reported by checkAnchorExists).
//
// This is the CHAOS-5652 fix for a real, committed defect a denylist of
// trivial lines cannot catch by construction: a re-anchoring edit (CHAOS-5637,
// #519) shifted the real `return a.protectedRuntimeHandler(...)` call for the
// "GET /api/v1/context-fabric/investigations/{result_id}" row from line 185 to
// its new home at line 228 -- and line 185, at the time, held
// `Items: int64(itemCounts.Total()),`, a plausible-looking struct field
// literal, not a comment, not blank, not in any denylist shape. A marker the
// anchor's own author commits to, and this gate independently re-locates on
// every run, is a POSITIVE check.
//
// CHAOS-7245 extends that from primary_validator to every anchor kind, moves
// the checks off the declared line, and (r1) off the marker's TEXT onto its
// AST NODE: a marker proves the construct only if it starts the call or
// declaration it names. Measured on 1a1ef01e: inserting four comment lines at
// the top of any single anchored file failed the gate for 10 of the 13
// anchored files, because reachable_validators and issued_credential anchors
// had no marker and their content checks read whatever the declared line then
// held.
//
// For an issued_credential anchor the first marker must be the enclosing
// function and the second the MINT CALL inside that function's body,
// exactly once: a mint call moved out of the function, renamed, or gone fails.
func checkAnchorMarker(root, rowID, label string, anchor map[string]any, declaredSites map[markerKey]map[int]bool, cache sourceCache, errs *[]string) *codeSite {
	if anchor == nil {
		return nil // reported elsewhere (checkAnchorExists)
	}
	path, _ := asCanonicalPath(anchor["path"])
	lineF, _ := anchor["line"].(float64)
	line := int(lineF)
	if path == "" || line < 1 || !anchorPathWithinRoot(root, path) {
		return nil // reported elsewhere
	}
	note, _ := asString(anchor["note"])
	marker, mint := anchorMarkers(note)
	if strings.TrimSpace(marker) == "" {
		*errs = append(*errs, fmt.Sprintf(
			"MISSING ANCHOR MARKER: row %q %s anchor (%s:%d) has no note -- "+
				"every anchor must name, in its note, a literal call or `func` declaration "+
				"this gate finds in the parsed source (in a longer note, the first `backticked` span), "+
				"so a future edit that renames or removes the symbol fails loudly and one that merely moves it does not",
			rowID, label, path, line))
		return nil
	}
	wantMint := label == "issued_credential"
	if wantMint && strings.TrimSpace(mint) == "" {
		*errs = append(*errs, fmt.Sprintf(
			"MISSING ANCHOR MARKER: row %q issued_credential anchor (%s:%d) names no mint call -- "+
				"its note needs two `backticked` spans: the enclosing `func` declaration, then the call inside it that mints the credential",
			rowID, path, line))
		return nil
	}
	sf := cache.load(root, path)
	if sf.err != nil {
		if !os.IsNotExist(sf.err) {
			*errs = append(*errs, fmt.Sprintf("STALE ANCHOR: row %q %s anchor: %s cannot be read as Go source: %v", rowID, label, path, sf.err))
		}
		return nil // a missing file is reported by checkAnchorExists
	}

	// ONE INVARIANT (CHAOS-7128, r1/r2 P1 re-found twice as per-branch
	// discounting): the declared line is an advisory hint; the marker is the
	// anchor. For each (file, marker):
	//   - no single line may hold two of its sites (one line cannot say which
	//     is the validator);
	//   - the number of sites must EQUAL the number of distinct sites the rows
	//     declare for it (rows citing one shared definition line are one site,
	//     which is how nine rows can share protectedRuntimeHandler's one
	//     definition). More = AMBIGUOUS ANCHOR MARKER; fewer =
	//     ANCHOR MARKER NOT FOUND.
	// A `func` declaration is declared once, so its site count is 1 whatever
	// hints the rows carry (two issued entries minted by one function may cite
	// it from different lines); a call marker's count is the distinct lines the
	// rows declare, since one call can legitimately appear at several sites.
	want := len(declaredSites[markerKey{path, marker}])
	if want < 1 || strings.HasPrefix(marker, "func ") {
		want = 1
	}
	found := sf.sites(marker)
	lines := make([]int, len(found))
	for i, s := range found {
		lines[i] = s.line
		if i > 0 && lines[i-1] == s.line {
			*errs = append(*errs, fmt.Sprintf(
				"AMBIGUOUS ANCHOR MARKER: row %q %s marker %q anchors two nodes on line %d of %s -- "+
					"one line cannot say which is the real validator. Use a longer, more specific marker",
				rowID, label, marker, s.line, path))
			return nil
		}
	}
	switch {
	case len(found) > want:
		*errs = append(*errs, fmt.Sprintf(
			"AMBIGUOUS ANCHOR MARKER: row %q %s marker %q anchors %d nodes (lines %v) in %s but the rows declare %d site(s) for it -- "+
				"a marker cannot tell which is the real validator. Use a longer, more specific marker",
			rowID, label, marker, len(found), lines, path, want))
		return nil
	case len(found) < want:
		if raw := bytes.Count(sf.src, []byte(marker)); raw > 0 && len(found) == 0 {
			*errs = append(*errs, fmt.Sprintf(
				"ANCHOR MARKER NOT A CODE NODE: row %q %s marker %q appears %d time(s) in %s, but never as the start of a call or `func` declaration "+
					"with that callee/name -- only inside a string literal, a comment, or mid-expression, so the construct it names is not there",
				rowID, label, marker, raw, path))
		} else {
			*errs = append(*errs, fmt.Sprintf(
				"ANCHOR MARKER NOT FOUND: row %q %s anchor's marker %q anchors %d node(s) in %s but the rows declare %d site(s) for it -- "+
					"the marked symbol was renamed or removed",
				rowID, label, marker, len(found), path, want))
		}
		return nil
	}

	// Only an issued anchor reads the site back (its function's body holds the
	// mint call), and that anchor's first marker is a `func` declaration, which
	// has exactly one site.
	site := found[0]

	if wantMint {
		checkMintCall(root, rowID, path, marker, mint, sf, site, errs)
	}
	return &site
}

// directCallOffsets returns the source offset of every call expression whose
// INNERMOST enclosing function is decl: calls in decl's own body, at any depth
// of blocks and expressions, but not calls inside a func literal within it.
func directCallOffsets(sf *sourceFile, decl *ast.FuncDecl) map[int]bool {
	out := map[int]bool{}
	lits := 0
	var stack []ast.Node
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if n == nil { // post-order: leave the node pushed last
			if _, wasLit := stack[len(stack)-1].(*ast.FuncLit); wasLit {
				lits--
			}
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.FuncLit:
			lits++
		case *ast.CallExpr:
			if lits == 0 {
				out[sf.offset(x.Pos())] = true
			}
		}
		return true
	})
	return out
}

// checkMintCall requires the issued_credential anchor's mint call to exist
// exactly once in the body of the function its first marker anchored, called by
// that function itself (see directCallOffsets).
func checkMintCall(root, rowID, path, fnMarker, mint string, sf *sourceFile, fn codeSite, errs *[]string) {
	decl, ok := fn.node.(*ast.FuncDecl)
	if !ok || decl.Body == nil {
		*errs = append(*errs, fmt.Sprintf(
			"ANCHOR CONTENT UNVERIFIED: row %q issued_credential first marker %q must be a `func` declaration with a body (it anchors the function that mints)",
			rowID, fnMarker))
		return
	}
	if strings.HasPrefix(mint, "func ") {
		*errs = append(*errs, fmt.Sprintf("ANCHOR CONTENT UNVERIFIED: row %q issued_credential mint marker %q must be a call, not a declaration", rowID, mint))
		return
	}
	// A mint site counts only when the anchored function ITSELF makes the call:
	// its innermost enclosing function node is decl. A call in a func literal
	// nested in the body is not, however much source it shares with the body: an
	// uncalled literal (`_ = func() { s.store.Create(...) }`) compiles and leaves
	// the function no longer minting (CHAOS-7245 r2). Reachability of the
	// literal is not judged (CHAOS-4780); a call in a literal is simply not the
	// function's own.
	direct := directCallOffsets(sf, decl)
	env := newConstEnv(sf.packageConsts(root, path), decl)
	var inside []codeSite
	nested, dead := 0, 0
	lo, hi := sf.offset(decl.Body.Lbrace), sf.offset(decl.Body.Rbrace)
	for _, s := range sf.sites(mint) {
		switch {
		case direct[s.off] && env.unreachable(sf, decl.Body, s.off):
			dead++
		case direct[s.off]:
			inside = append(inside, s)
		case s.off > lo && s.off < hi:
			nested++
		}
	}
	switch {
	case len(inside) == 0:
		why := "renamed, removed, or moved out of the function the row anchors"
		switch {
		case dead > 0:
			why = fmt.Sprintf("only made where no execution reaches it (%d call(s) in a branch a constant condition rules out, or after a statement that never falls through)", dead)
		case nested > 0:
			why = fmt.Sprintf("only made inside a nested func literal (%d call(s)), which is not the function's own call", nested)
		}
		*errs = append(*errs, fmt.Sprintf(
			"ANCHOR CONTENT MISMATCH: row %q issued_credential mint call %q is not called directly in the body of %s (%s:%d) -- the credential-minting call is %s",
			rowID, mint, decl.Name.Name, path, fn.line, why))
	case len(inside) > 1:
		*errs = append(*errs, fmt.Sprintf(
			"AMBIGUOUS ANCHOR MARKER: row %q issued_credential mint call %q is called %d times inside %s (%s:%d) -- use a longer, more specific mint marker",
			rowID, mint, len(inside), decl.Name.Name, path, fn.line))
	}
}

// enclosingDecl returns the function declaration whose body holds off.
func (sf *sourceFile) enclosingDecl(off int) *ast.FuncDecl {
	for _, d := range sf.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil && sf.offset(fd.Body.Lbrace) < off && off < sf.offset(fd.Body.Rbrace) {
			return fd
		}
	}
	return nil
}

// bindAnchor requires a resolved validator anchor to sit on its row's route
// (CHAOS-7280; see the doc comment's KNOWN LIMITS): a call marker in the body
// of a function on the route's handler path, on a path execution reaches; a
// `func` marker on a function the route's walk reaches. One of the
// marker's sites must qualify: rows that share a marker each bind their own.
func bindAnchor(root, rowID, label string, anchor map[string]any, v chainVerdict, cache sourceCache, errs *[]string) {
	path, _ := asCanonicalPath(anchor["path"])
	note, _ := asString(anchor["note"])
	marker, _ := anchorMarkers(note)
	sf := cache.load(root, path)
	isFunc := strings.HasPrefix(marker, "func ")
	var where []string
	for _, s := range sf.sites(marker) {
		var d *ast.FuncDecl
		if isFunc {
			d = s.node.(*ast.FuncDecl)
		} else {
			d = sf.enclosingDecl(s.off)
		}
		if d == nil {
			where = append(where, fmt.Sprintf("line %d, outside any function", s.line))
			continue
		}
		key := declKey{path, sf.offset(d.Pos())}
		if isFunc && v.Reach[key] {
			return
		}
		if !isFunc && v.Builders[key] && !newConstEnv(sf.packageConsts(root, path), d).unreachable(sf, d.Body, s.off) {
			return
		}
		where = append(where, fmt.Sprintf("%s (line %d)", d.Name.Name, s.line))
	}
	if isFunc {
		*errs = append(*errs, fmt.Sprintf(
			"ANCHOR OFF ROUTE: row %q %s marker %q declares %s in %s, which the walk of the row's route does not reach (%s) -- "+
				"the anchored validator exists, but this route does not use it",
			rowID, label, marker, strings.Join(where, ", "), path, v.describe()))
		return
	}
	*errs = append(*errs, fmt.Sprintf(
		"ANCHOR OFF ROUTE: row %q %s marker %q is called in %s of %s, not on a path execution reaches in a function on the route's handler path (%s) -- "+
			"a route's own call must sit in the function that registers, builds or wraps its handler",
		rowID, label, marker, strings.Join(where, ", "), path, v.describe()))
}

// --- constant conditions and unreachable statements (CHAOS-7280) ------------

// packageConsts returns the constant declarations of the package path belongs
// to (its directory's non-test Go files), by name. A name declared in two
// files (build-tag variants) maps to nil: its value is not known.
func (sf *sourceFile) packageConsts(root, path string) map[string]ast.Expr {
	if sf.consts != nil {
		return sf.consts
	}
	sf.consts = map[string]ast.Expr{}
	dir := filepath.Join(root, filepath.Dir(path))
	entries, _ := os.ReadDir(dir)
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, s := range gd.Specs {
				vs := s.(*ast.ValueSpec)
				for i, n := range vs.Names {
					var val ast.Expr
					if i < len(vs.Values) {
						val = vs.Values[i]
					}
					if _, dup := sf.consts[n.Name]; dup {
						val = nil
					}
					sf.consts[n.Name] = val
				}
			}
		}
	}
	return sf.consts
}

// constEnv folds the constant expressions of one function: its package's
// constants and its own, minus every name the function declares otherwise.
type constEnv struct {
	consts map[string]ast.Expr
	vars   map[string]bool
}

func newConstEnv(pkg map[string]ast.Expr, decl *ast.FuncDecl) constEnv {
	env := constEnv{consts: map[string]ast.Expr{}, vars: map[string]bool{}}
	for k, v := range pkg {
		env.consts[k] = v
	}
	fields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			for _, n := range f.Names {
				env.vars[n.Name] = true
			}
		}
	}
	fields(decl.Recv)
	fields(decl.Type.Params)
	fields(decl.Type.Results)
	idents := func(es ...ast.Expr) {
		for _, e := range es {
			if id, ok := e.(*ast.Ident); ok {
				env.vars[id.Name] = true
			}
		}
	}
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncType:
			fields(n.Params)
			fields(n.Results)
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				idents(n.Lhs...)
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				idents(n.Key, n.Value)
			}
		case *ast.GenDecl:
			for _, s := range n.Specs {
				vs, ok := s.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if n.Tok == token.CONST && i < len(vs.Values) {
						env.consts[name.Name] = vs.Values[i]
					} else {
						env.vars[name.Name] = true
					}
				}
			}
		}
		return true
	})
	return env
}

func numericValue(v constant.Value) bool {
	return v.Kind() == constant.Int || v.Kind() == constant.Float
}

// value folds e to a constant, or returns nil when it is not one this fold
// knows: literals, true/false, named constants, !, unary -/+, comparisons,
// +, - and * of numbers, + of strings, and && / || (a side that decides alone
// decides, whatever the other side is).
func (env constEnv) value(e ast.Expr, depth int) constant.Value {
	if depth > 8 {
		return nil
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		if v := constant.MakeFromLiteral(e.Value, e.Kind, 0); v.Kind() != constant.Unknown {
			return v
		}
	case *ast.ParenExpr:
		return env.value(e.X, depth)
	case *ast.Ident:
		if env.vars[e.Name] {
			return nil
		}
		if c, ok := env.consts[e.Name]; ok {
			if c == nil {
				return nil
			}
			return env.value(c, depth+1)
		}
		switch e.Name {
		case "true":
			return constant.MakeBool(true)
		case "false":
			return constant.MakeBool(false)
		}
	case *ast.UnaryExpr:
		v := env.value(e.X, depth)
		switch {
		case v == nil:
		case e.Op == token.NOT && v.Kind() == constant.Bool,
			(e.Op == token.SUB || e.Op == token.ADD) && numericValue(v):
			return constant.UnaryOp(e.Op, v, 0)
		}
	case *ast.BinaryExpr:
		l, r := env.value(e.X, depth), env.value(e.Y, depth)
		switch e.Op {
		case token.LAND, token.LOR:
			decides := e.Op == token.LOR
			known := 0
			for _, v := range []constant.Value{l, r} {
				if v == nil || v.Kind() != constant.Bool {
					continue
				}
				if constant.BoolVal(v) == decides {
					return constant.MakeBool(decides)
				}
				known++
			}
			if known == 2 {
				return constant.MakeBool(!decides)
			}
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			if l == nil || r == nil {
				return nil
			}
			ordered := e.Op != token.EQL && e.Op != token.NEQ
			switch {
			case numericValue(l) && numericValue(r),
				l.Kind() == constant.String && r.Kind() == constant.String,
				!ordered && l.Kind() == constant.Bool && r.Kind() == constant.Bool:
				return constant.MakeBool(constant.Compare(l, e.Op, r))
			}
		case token.ADD, token.SUB, token.MUL:
			if l == nil || r == nil {
				return nil
			}
			if numericValue(l) && numericValue(r) || e.Op == token.ADD && l.Kind() == constant.String && r.Kind() == constant.String {
				return constant.BinaryOp(l, e.Op, r)
			}
		}
	}
	return nil
}

// boolOf reports a condition's constant truth value, when it has one.
func (env constEnv) boolOf(e ast.Expr) (val, ok bool) {
	v := env.value(e, 0)
	if v == nil || v.Kind() != constant.Bool {
		return false, false
	}
	return constant.BoolVal(v), true
}

// leaves reports whether control never falls through s to the statement
// after it.
func (env constEnv) leaves(s ast.Stmt) bool {
	switch s := s.(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ExprStmt:
		call, ok := s.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		id, ok := call.Fun.(*ast.Ident)
		_, redeclared := env.consts["panic"]
		return ok && id.Name == "panic" && !env.vars["panic"] && !redeclared
	case *ast.BlockStmt:
		return env.leavesList(s.List)
	case *ast.LabeledStmt:
		return env.leaves(s.Stmt)
	case *ast.IfStmt:
		if b, ok := env.boolOf(s.Cond); ok {
			if b {
				return env.leaves(s.Body)
			}
			return s.Else != nil && env.leaves(s.Else)
		}
		return s.Else != nil && env.leaves(s.Body) && env.leaves(s.Else)
	}
	return false
}

// leavesList reports whether control never falls out of the end of list. A
// label makes what follows it reachable again (a goto may land there).
func (env constEnv) leavesList(list []ast.Stmt) bool {
	reachable := true
	for _, s := range list {
		if _, label := s.(*ast.LabeledStmt); label {
			reachable = true
		}
		if reachable && env.leaves(s) {
			reachable = false
		}
	}
	return !reachable
}

// unreachable reports whether no execution of body reaches offset off: it
// sits in a branch a constant condition rules out, in a tagless switch case
// whose expressions are all constant false (and that no fallthrough enters),
// or after a statement that never falls through, before the next label.
func (env constEnv) unreachable(sf *sourceFile, body *ast.BlockStmt, off int) bool {
	found := false
	in := func(n ast.Node) {
		if sf.offset(n.Pos()) <= off && off < sf.offset(n.End()) {
			found = true
		}
	}
	tail := func(list []ast.Stmt) {
		reachable := true
		for _, s := range list {
			if _, label := s.(*ast.LabeledStmt); label {
				reachable = true
			}
			if !reachable {
				in(s)
				continue
			}
			if env.leaves(s) {
				reachable = false
			}
		}
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch n := n.(type) {
		case *ast.IfStmt:
			if b, ok := env.boolOf(n.Cond); ok {
				if !b {
					in(n.Body)
				} else if n.Else != nil {
					in(n.Else)
				}
			}
		case *ast.ForStmt:
			if n.Cond != nil {
				if b, ok := env.boolOf(n.Cond); ok && !b {
					in(n.Body)
				}
			}
		case *ast.SwitchStmt:
			if n.Tag != nil {
				break
			}
			fellThrough := false
			for _, st := range n.Body.List {
				cc := st.(*ast.CaseClause)
				allFalse := len(cc.List) > 0
				for _, e := range cc.List {
					if b, ok := env.boolOf(e); !ok || b {
						allFalse = false
					}
				}
				if allFalse && !fellThrough {
					in(cc)
				}
				fellThrough = false
				if k := len(cc.Body); k > 0 {
					if br, ok := cc.Body[k-1].(*ast.BranchStmt); ok && br.Tok == token.FALLTHROUGH {
						fellThrough = true
					}
				}
			}
		case *ast.BlockStmt:
			tail(n.List)
		case *ast.CaseClause:
			tail(n.Body)
		case *ast.CommClause:
			tail(n.Body)
		}
		return true
	})
	return found
}

// anchorPathWithinRoot reports whether a repo-relative anchor path stays
// inside root once cleaned. Absolute paths are rejected outright; so is any
// path whose cleaned form starts with "..".
func anchorPathWithinRoot(root, path string) bool {
	if filepath.IsAbs(path) {
		return false
	}
	rel, err := filepath.Rel(root, filepath.Join(root, path))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// --- DISCLOSURE-HOLD reporting -- REPORT ONLY, never a check() error. -----
//
// Other lanes mark content that documents a currently-unfixed weakness with
// the literal string "DISCLOSURE-HOLD" (in a gaps entry, or elsewhere in a
// row's prose) so it can be found and withheld from a public push. A held
// row is a CORRECT row -- the marker records that publishing it is gated on
// a fix landing, not that the row is wrong. Failing on it would pressure
// someone into deleting the finding just to get green, so this never
// touches the errs slice; main() prints it as a separate, always-on report
// line regardless of pass/fail.

const disclosureHoldMarker = "DISCLOSURE-HOLD"

func rowContainsMarker(v any, marker string) bool {
	switch val := v.(type) {
	case string:
		return strings.Contains(val, marker)
	case map[string]any:
		for _, item := range val {
			if rowContainsMarker(item, marker) {
				return true
			}
		}
	case []any:
		for _, item := range val {
			if rowContainsMarker(item, marker) {
				return true
			}
		}
	}
	return false
}

// findDisclosureHoldRows returns every row id (sorted, for stable output)
// whose content -- recursively, any string field, gaps entries and any
// other prose alike -- contains the literal DISCLOSURE-HOLD marker.
func findDisclosureHoldRows(rows []any) []string {
	var held []string
	for _, raw := range rows {
		row := asObject(raw)
		if rowContainsMarker(row, disclosureHoldMarker) {
			id, _ := asString(row["id"])
			if id == "" {
				id = "<no id>"
			}
			held = append(held, id)
		}
	}
	sort.Strings(held)
	return held
}

func main() {
	root := flag.String("root", ".", "repository root")
	inventory := flag.String("inventory", "contracts/auth/v1/endpoint-profiles.acr.json", "inventory JSON path (relative to root)")
	schema := flag.String("schema", "", "endpoint-profile.schema.json path (owned by ops; must be supplied, see file doc comment)")
	credentialClasses := flag.String("credential-classes", "", "credential-classes.json path (owned by ops; must be supplied, see file doc comment)")
	credentialClassesSchema := flag.String("credential-classes-schema", "", "credential-classes.schema.json path (owned by ops; must be supplied, see file doc comment)")
	sidecarGuard := flag.String("sidecar-guard", "", "sidecar guard test table path (default: <root>/internal/sidecar/api_client_credential_class_guard_test.go)")
	discoverer := flag.String("discoverer", "", "path to discover_acr_routes.go (default: <root>/ci/discover_acr_routes.go)")
	flag.Parse()

	if *schema == "" || *credentialClasses == "" || *credentialClassesSchema == "" {
		fmt.Fprintln(os.Stderr, "checkendpointprofiles: -schema, -credential-classes and -credential-classes-schema are required (ops-owned files, not vendored into this repo -- see main.go doc comment)")
		os.Exit(2)
	}

	rootAbs, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkendpointprofiles:", err)
		os.Exit(1)
	}
	inventoryPath := *inventory
	if !filepath.IsAbs(inventoryPath) {
		inventoryPath = filepath.Join(rootAbs, inventoryPath)
	}
	discovererPath := *discoverer
	if discovererPath == "" {
		discovererPath = filepath.Join(rootAbs, "ci", "discover_acr_routes.go")
	}

	sidecarGuardPath := *sidecarGuard
	if sidecarGuardPath == "" {
		sidecarGuardPath = filepath.Join(rootAbs, "internal", "sidecar", "api_client_credential_class_guard_test.go")
	}

	errs, err := check(rootAbs, inventoryPath, *schema, *credentialClasses, *credentialClassesSchema, discovererPath, sidecarGuardPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkendpointprofiles:", err)
		os.Exit(1)
	}

	// DISCLOSURE-HOLD: report only, printed unconditionally (before the
	// pass/fail outcome so it isn't lost in a long failure listing), never
	// folded into errs -- see findDisclosureHoldRows's doc comment.
	inventoryJSON, err := loadJSON(inventoryPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkendpointprofiles:", err)
		os.Exit(1)
	}
	held := findDisclosureHoldRows(asArray(inventoryJSON["rows"]))
	if len(held) > 0 {
		fmt.Printf("DISCLOSURE-HOLD: %d row(s) marked: %s\n", len(held), strings.Join(held, ", "))
	} else {
		fmt.Println("DISCLOSURE-HOLD: 0 rows marked")
	}

	if len(errs) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d endpoint-profile violation(s):\n", len(errs))
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "  - %s\n", e)
		}
		os.Exit(1)
	}
	fmt.Println("OK: acr endpoint-profile inventory is consistent with discovery.")
}

// --- wrapper-chain reconciliation (route registration -> guard) -------------
//
// Each discovered registration is matched, by its evaluated mux pattern, to
// its mux.Handle/mux.HandleFunc call in the parsed source. The handler
// argument is walked through RESOLVED declarations only (methods of the
// registering receiver, functions of the same package, http.HandlerFunc
// conversions, nested call arguments), never by matching a wrapper's name.
//
// A GUARD is a call whose receiver type resolves (struct field type, import
// path) to the trust-root type guardTypeName in guardPkgSuffix, whose method
// returns http.Handler and rejects (its body reaches net/http's
// StatusUnauthorized or StatusForbidden, directly or through same-receiver
// calls). That one type is the only name this walk trusts.
//
// The walk is LEXICAL. It reports that a guard call sits in the chain; it does
// not prove control flow reaches it, that the scope it names is adequate, or
// that the call's result is the handler that is served. A callee the walk
// cannot resolve on the handler path, a depth cut, or a route with no matching
// registration is a GAP, never a pass.

const (
	guardTypeName   = "Authenticator"
	guardPkgSuffix  = "/internal/auth" // appended to the module path: the exact trust-root package
	wrapperChainTag = "wrapper-chain: "
	maxChainDepth   = 16
	maxScanDepth    = 16
)

type chainVerdict struct {
	Guards []string
	Chain  []string
	Gaps   []string
	// Builders are the declarations on the route's handler path: the function
	// that registers it and each builder or wrapper the walk resolves in a
	// handler position. Reach adds what the walk scans from them and the
	// methods of the guard's type each guard calls (bindAnchor).
	Builders map[declKey]bool
	Reach    map[declKey]bool
}

// declKey names a function declaration by its root-relative file and the
// offset of its `func` keyword.
type declKey struct {
	path string
	off  int
}

func (v chainVerdict) guarded() bool { return len(v.Guards) > 0 }

func (v chainVerdict) describe() string {
	switch {
	case v.guarded():
		return "guard " + strings.Join(v.Guards, " + ") + " via " + strings.Join(v.Chain, " -> ")
	case len(v.Gaps) > 0:
		return "gap " + strings.Join(v.Gaps, "; ")
	}
	return "no guard found via " + strings.Join(v.Chain, " -> ")
}

type chainFunc struct {
	decl *ast.FuncDecl
	file *ast.File
	pkg  *chainPkg
}

type chainPkg struct {
	path    string // import path
	fset    *token.FileSet
	files   []*ast.File
	funcs   map[string]chainFunc
	methods map[string]chainFunc // "Type.Method"
	consts  map[string]ast.Expr
	structs map[string]*ast.StructType
	ifaces  map[string]*ast.InterfaceType
	aliases map[string]ast.Expr // type A = T
}

func importPathOf(f *ast.File, alias string) string {
	for _, imp := range f.Imports {
		p := strings.Trim(imp.Path.Value, "\"")
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if name == alias {
			return p
		}
	}
	return ""
}

func moduleOf(root string) string {
	raw, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func loadChainPkg(root, importPath string) (*chainPkg, error) {
	dir := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(importPath, moduleOf(root)+"/")))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	p := &chainPkg{path: importPath, fset: token.NewFileSet(), funcs: map[string]chainFunc{}, methods: map[string]chainFunc{}, consts: map[string]ast.Expr{}, structs: map[string]*ast.StructType{}, ifaces: map[string]*ast.InterfaceType{}, aliases: map[string]ast.Expr{}}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(p.fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			return nil, err
		}
		p.files = append(p.files, f)
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				cf := chainFunc{d, f, p}
				if d.Recv == nil {
					p.funcs[d.Name.Name] = cf
				} else if t := recvTypeName(d); t != "" {
					p.methods[t+"."+d.Name.Name] = cf
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.ValueSpec:
						if d.Tok == token.CONST {
							for i, n := range s.Names {
								if i < len(s.Values) {
									p.consts[n.Name] = s.Values[i]
								}
							}
						}
					case *ast.TypeSpec:
						if st, ok := s.Type.(*ast.StructType); ok {
							p.structs[s.Name.Name] = st
						}
						if it, ok := s.Type.(*ast.InterfaceType); ok {
							p.ifaces[s.Name.Name] = it
						}
						if s.Assign.IsValid() {
							p.aliases[s.Name.Name] = s.Type
						}
					}
				}
			}
		}
	}
	return p, nil
}

func recvTypeName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) != 1 {
		return ""
	}
	t := d.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// evalPattern resolves a string expression made of literals, "+" and package
// constants.
func (p *chainPkg) evalPattern(e ast.Expr, depth int) (string, bool) {
	if depth > 4 {
		return "", false
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			return strings.Trim(e.Value, "\"`"), true
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			l, ok1 := p.evalPattern(e.X, depth+1)
			r, ok2 := p.evalPattern(e.Y, depth+1)
			return l + r, ok1 && ok2
		}
	case *ast.Ident:
		if v, ok := p.consts[e.Name]; ok {
			return p.evalPattern(v, depth+1)
		}
	case *ast.ParenExpr:
		return p.evalPattern(e.X, depth+1)
	}
	return "", false
}

type typeRef struct{ pkg, name string }

// chainCtx is one function activation: its receiver, parameter types and the
// caller's argument text bound to each parameter name.
type chainCtx struct {
	fn     chainFunc
	recv   string
	params map[string]ast.Expr
	env    map[string]string
	depth  *int
	locals map[string][]ast.Expr // every expression assigned to a name in the body (:=, =, var)
}

func newChainCtx(fn chainFunc, env map[string]string) chainCtx {
	c := chainCtx{fn: fn, params: map[string]ast.Expr{}, env: env, locals: map[string][]ast.Expr{}, depth: new(int)}
	if fn.decl.Body != nil {
		ast.Inspect(fn.decl.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				if n.Type.Params != nil {
					for _, f := range n.Type.Params.List {
						for _, nm := range f.Names {
							if _, have := c.params[nm.Name]; !have {
								c.params[nm.Name] = f.Type
							}
						}
					}
				}
			case *ast.AssignStmt:
				if (n.Tok == token.DEFINE || n.Tok == token.ASSIGN) && len(n.Lhs) == len(n.Rhs) {
					for i, l := range n.Lhs {
						if id, ok := l.(*ast.Ident); ok {
							c.locals[id.Name] = append(c.locals[id.Name], n.Rhs[i])
						}
					}
				}
			case *ast.ValueSpec:
				for i, nm := range n.Names {
					if i < len(n.Values) {
						c.locals[nm.Name] = append(c.locals[nm.Name], n.Values[i])
					} else if n.Type != nil {
						if _, have := c.params[nm.Name]; !have {
							c.params[nm.Name] = n.Type
						}
					}
				}
			}
			return true
		})
	}
	if fn.decl.Recv != nil && len(fn.decl.Recv.List) == 1 && len(fn.decl.Recv.List[0].Names) == 1 {
		c.recv = fn.decl.Recv.List[0].Names[0].Name
	}
	if fn.decl.Type.Params != nil {
		for _, f := range fn.decl.Type.Params.List {
			for _, n := range f.Names {
				c.params[n.Name] = f.Type
			}
		}
	}
	return c
}

type chainWalker struct {
	root         string
	api          *chainPkg
	pkgs         map[string]*chainPkg
	pkgErrs      map[string]error
	v            chainVerdict
	seen         map[*ast.FuncDecl]bool
	active       map[*ast.FuncDecl]bool
	cut          bool
	rejects      map[string]bool
	handlerNames map[string]bool
	localActive  map[localKey]bool
	guardSeen    map[*ast.FuncDecl]bool
}

// onPath records fn as reached by the route's walk; builder marks it on the
// handler path itself.
func (w *chainWalker) onPath(fn chainFunc, builder bool) {
	pos := fn.pkg.fset.Position(fn.decl.Pos())
	rel, err := filepath.Rel(w.root, pos.Filename)
	if err != nil {
		return
	}
	key := declKey{filepath.ToSlash(rel), pos.Offset}
	w.v.Reach[key] = true
	if builder {
		w.v.Builders[key] = true
	}
}

// guardReach records a guard method and every method of its type it calls,
// at any depth: the validators the guard dispatches to.
func (w *chainWalker) guardReach(m chainFunc) {
	if w.guardSeen[m.decl] || m.decl.Body == nil {
		return
	}
	w.guardSeen[m.decl] = true
	w.onPath(m, false)
	recv := ""
	if m.decl.Recv != nil && len(m.decl.Recv.List[0].Names) == 1 {
		recv = m.decl.Recv.List[0].Names[0].Name
	}
	ast.Inspect(m.decl.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if s, ok := call.Fun.(*ast.SelectorExpr); ok {
				if id, ok := s.X.(*ast.Ident); ok && id.Name == recv {
					if callee, ok := m.pkg.methods[recvTypeName(m.decl)+"."+s.Sel.Name]; ok {
						w.guardReach(callee)
					}
				}
			}
		}
		return true
	})
}

type localKey struct {
	decl *ast.FuncDecl
	name string
}

func (w *chainWalker) pkgFor(path string) *chainPkg {
	if path == w.api.path {
		return w.api
	}
	if p, ok := w.pkgs[path]; ok {
		return p
	}
	if _, bad := w.pkgErrs[path]; bad {
		return nil
	}
	p, err := loadChainPkg(w.root, path)
	if err != nil {
		w.pkgErrs[path] = err
		return nil
	}
	w.pkgs[path] = p
	return p
}

func (w *chainWalker) text(fn chainFunc, e ast.Expr, env map[string]string) string {
	if id, ok := e.(*ast.Ident); ok {
		if s, ok := env[id.Name]; ok {
			return s
		}
	}
	var b bytes.Buffer
	_ = printerFprint(&b, fn.pkg.fset, e)
	return b.String()
}

// typeOf resolves the static type of a receiver expression, only for the
// shapes this walk understands: the activation's receiver, a typed parameter,
// a field of such a value, or a local assigned from a constructor call.
func (w *chainWalker) typeOf(c chainCtx, e ast.Expr) (typeRef, bool) {
	switch e := e.(type) {
	case *ast.Ident:
		if e.Name == c.recv {
			return typeRef{c.fn.pkg.path, recvTypeName(c.fn.decl)}, true
		}
		if t, ok := c.params[e.Name]; ok {
			return w.typeFromExpr(c.fn, t)
		}
		if rhss, ok := c.locals[e.Name]; ok && len(rhss) > 0 && *c.depth < 6 {
			*c.depth++
			defer func() { *c.depth-- }()
			var first typeRef
			for i, rhs := range rhss {
				if id, isIdent := rhs.(*ast.Ident); isIdent && id.Name == e.Name {
					return typeRef{}, false
				}
				t, ok := w.typeOf(c, rhs)
				if !ok || (i > 0 && t != first) {
					return typeRef{}, false
				}
				first = t
			}
			return first, true
		}
	case *ast.ParenExpr:
		return w.typeOf(c, e.X)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return w.typeOf(c, e.X)
		}
	case *ast.CompositeLit:
		if e.Type != nil {
			return w.typeFromExpr(c.fn, e.Type)
		}
	case *ast.CallExpr:
		if _, ok := w.guardCall(c, e); ok {
			return typeRef{"net/http", "Handler"}, true
		}
		if callee, ok := w.resolveCallee(c, e.Fun); ok && w.returnsHandler(callee) {
			return typeRef{"net/http", "Handler"}, true
		}
	case *ast.SelectorExpr:
		base, ok := w.typeOf(c, e.X)
		if !ok {
			return typeRef{}, false
		}
		pkg := w.pkgFor(base.pkg)
		if pkg == nil {
			return typeRef{}, false
		}
		st := pkg.structs[base.name]
		if st == nil {
			return typeRef{}, false
		}
		for _, f := range st.Fields.List {
			for _, n := range f.Names {
				if n.Name == e.Sel.Name {
					owner := chainFunc{file: w.fileDeclaring(pkg, st), pkg: pkg}
					return w.typeFromExpr(owner, f.Type)
				}
			}
		}
	}
	return typeRef{}, false
}

func (w *chainWalker) fileDeclaring(p *chainPkg, st *ast.StructType) *ast.File {
	for _, f := range p.files {
		if f.FileStart <= st.Pos() && st.Pos() <= f.FileEnd {
			return f
		}
	}
	return nil
}

func (w *chainWalker) typeFromExpr(fn chainFunc, t ast.Expr) (typeRef, bool) {
	return w.typeFromExprD(fn, t, 0)
}

func (w *chainWalker) typeFromExprD(fn chainFunc, t ast.Expr, depth int) (typeRef, bool) {
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	switch t := t.(type) {
	case *ast.Ident:
		if target, ok := fn.pkg.aliases[t.Name]; ok && depth < 4 {
			return w.typeFromExprD(fn, target, depth+1)
		}
		return typeRef{fn.pkg.path, t.Name}, true
	case *ast.SelectorExpr:
		if id, ok := t.X.(*ast.Ident); ok && fn.file != nil {
			if p := importPathOf(fn.file, id.Name); p != "" {
				return typeRef{p, t.Sel.Name}, true
			}
		}
	}
	return typeRef{}, false
}

func (w *chainWalker) isNetHTTP(fn chainFunc, e ast.Expr, name string) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != name {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && importPathOf(fn.file, id.Name) == "net/http"
}

// httpTypeIs reports whether a type expression resolves, through aliases, to one
// of the named net/http types (a leading * is ignored).
func (w *chainWalker) httpTypeIs(fn chainFunc, t ast.Expr, names ...string) bool {
	if st, ok := t.(*ast.StarExpr); ok {
		t = st.X
	}
	ref, ok := w.typeFromExpr(fn, t)
	if !ok || ref.pkg != "net/http" {
		return false
	}
	for _, n := range names {
		if ref.name == n {
			return true
		}
	}
	return false
}

// exprHTTP reports whether an expression is, by established type or by an
// http.HandlerFunc conversion, one of the named net/http values.
func (w *chainWalker) exprHTTP(c chainCtx, e ast.Expr, names ...string) bool {
	if call, ok := e.(*ast.CallExpr); ok && w.isNetHTTP(c.fn, call.Fun, "HandlerFunc") {
		for _, n := range names {
			if n == "HandlerFunc" || n == "Handler" {
				return true
			}
		}
	}
	t, ok := w.typeOf(c, e)
	if !ok || t.pkg != "net/http" {
		return false
	}
	for _, n := range names {
		if t.name == n {
			return true
		}
	}
	return false
}

func (w *chainWalker) returnsHandler(fn chainFunc) bool {
	r := fn.decl.Type.Results
	return r != nil && len(r.List) == 1 && len(r.List[0].Names) <= 1 && w.httpTypeIs(fn, r.List[0].Type, "Handler")
}

// rejecting reports whether a guard-type method body reaches a 401/403 status
// constant, directly or through same-receiver calls (3 deep).
func (w *chainWalker) rejecting(m chainFunc, depth int) bool {
	key := fmt.Sprintf("%s.%s/%d", recvTypeName(m.decl), m.decl.Name.Name, depth)
	if v, ok := w.rejects[key]; ok {
		return v
	}
	found := false
	recv := ""
	if m.decl.Recv != nil && len(m.decl.Recv.List[0].Names) == 1 {
		recv = m.decl.Recv.List[0].Names[0].Name
	}
	ast.Inspect(m.decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if w.isNetHTTP(m, n, "StatusUnauthorized") || w.isNetHTTP(m, n, "StatusForbidden") {
				found = true
			}
		case *ast.CallExpr:
			if s, ok := n.Fun.(*ast.SelectorExpr); ok && depth < 3 {
				if id, ok := s.X.(*ast.Ident); ok && id.Name == recv {
					if callee, ok := m.pkg.methods[recvTypeName(m.decl)+"."+s.Sel.Name]; ok && w.rejecting(callee, depth+1) {
						found = true
					}
				}
			}
		}
		return !found
	})
	w.rejects[key] = found
	return found
}

// promotedGuard resolves a struct that embeds the guard type (directly or via
// an alias) to the guard type, since its methods are promoted.
func (w *chainWalker) promotedGuard(t typeRef) typeRef {
	p := w.pkgFor(t.pkg)
	if p == nil {
		return t
	}
	st := p.structs[t.name]
	if st == nil {
		return t
	}
	owner := chainFunc{file: w.fileOf(p, st), pkg: p}
	for _, f := range st.Fields.List {
		if len(f.Names) != 0 {
			continue
		}
		if et, ok := w.typeFromExpr(owner, f.Type); ok && et.name == guardTypeName && et.pkg == moduleOf(w.root)+guardPkgSuffix {
			return et
		}
	}
	return t
}

// guardCall reports whether call is a guard-primitive call and returns its
// display form (arguments with the caller's bindings substituted).
func (w *chainWalker) guardCall(c chainCtx, call *ast.CallExpr) (string, bool) {
	s, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	t, ok := w.typeOf(c, s.X)
	if ok {
		t = w.promotedGuard(t)
	}
	if !ok || t.name != guardTypeName || t.pkg != moduleOf(w.root)+guardPkgSuffix {
		return "", false
	}
	pkg := w.pkgFor(t.pkg)
	if pkg == nil {
		return "", false
	}
	m, ok := pkg.methods[t.name+"."+s.Sel.Name]
	if !ok || !w.returnsHandler(m) || !w.rejecting(m, 0) {
		return "", false
	}
	w.guardReach(m)
	var params []string
	for _, f := range m.decl.Type.Params.List {
		for _, n := range f.Names {
			params = append(params, n.Name)
		}
	}
	var parts []string
	for i, a := range call.Args {
		if i == len(call.Args)-1 {
			break // the wrapped handler
		}
		name := fmt.Sprintf("arg%d", i)
		if i < len(params) {
			name = params[i]
		}
		parts = append(parts, name+"="+w.text(c.fn, a, c.env))
	}
	return t.name + "." + s.Sel.Name + "(" + strings.Join(parts, ", ") + ")", true
}

func (w *chainWalker) addGuard(g string) {
	for _, have := range w.v.Guards {
		if have == g {
			return
		}
	}
	w.v.Guards = append(w.v.Guards, g)
}

func (w *chainWalker) gap(format string, args ...any) {
	w.v.Gaps = append(w.v.Gaps, fmt.Sprintf(format, args...))
}

// resolveCallee finds the declaration a call or reference names, for methods
// of the registering receiver and functions of the same package.
func (w *chainWalker) resolveCallee(c chainCtx, fun ast.Expr) (chainFunc, bool) {
	switch f := fun.(type) {
	case *ast.Ident:
		cf, ok := c.fn.pkg.funcs[f.Name]
		return cf, ok
	case *ast.SelectorExpr:
		if t, ok := w.typeOf(c, f.X); ok {
			if p := w.pkgFor(t.pkg); p != nil {
				cf, ok := p.methods[t.name+"."+f.Sel.Name]
				return cf, ok
			}
		}
	}
	return chainFunc{}, false
}

func bindArgs(c chainCtx, w *chainWalker, callee chainFunc, call *ast.CallExpr) map[string]string {
	env := map[string]string{}
	i := 0
	if callee.decl.Type.Params != nil {
		for _, f := range callee.decl.Type.Params.List {
			for _, n := range f.Names {
				if i < len(call.Args) {
					env[n.Name] = w.text(c.fn, call.Args[i], c.env)
				}
				i++
			}
		}
	}
	return env
}

// handlerExpr walks an expression on the handler path. strict marks a position
// that must be a handler (a registration's handler argument, a wrapper's
// return value): an unresolvable callee there is a gap.
func (w *chainWalker) handlerExpr(c chainCtx, e ast.Expr, strict bool, depth int) {
	if depth > maxChainDepth {
		w.gap("wrapper chain deeper than %d", maxChainDepth)
		return
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		w.handlerExpr(c, e.X, strict, depth)
	case *ast.FuncLit:
		w.scan(c, e.Body, depth)
	case *ast.CallExpr:
		if g, ok := w.guardCall(c, e); ok {
			w.addGuard(g)
			for i, a := range e.Args {
				w.handlerExpr(c, a, i == len(e.Args)-1, depth+1)
			}
			return
		}
		if w.isNetHTTP(c.fn, e.Fun, "HandlerFunc") && len(e.Args) == 1 {
			w.handlerExpr(c, e.Args[0], true, depth+1)
			return
		}
		callee, ok := w.resolveCallee(c, e.Fun)
		if !ok {
			if strict || w.looksLikeHandlerArg(c, e) {
				w.gap("unresolved callee %s", w.text(c.fn, e.Fun, nil))
			}
			return
		}
		w.v.Chain = append(w.v.Chain, callee.decl.Name.Name)
		w.onPath(callee, true)
		for i, a := range e.Args {
			pt := paramTypeAt(callee.decl, i)
			w.handlerExpr(c, a, pt != nil && w.httpTypeIs(callee, pt, "Handler", "HandlerFunc"), depth+1)
		}
		w.calleeBody(newChainCtx(callee, bindArgs(c, w, callee, e)), depth+1)
	case *ast.SelectorExpr, *ast.Ident:
		if id, ok := e.(*ast.Ident); ok {
			if rhss, isLocal := c.locals[id.Name]; isLocal {
				key := localKey{c.fn.decl, id.Name}
				if w.localActive[key] {
					return
				}
				w.localActive[key] = true
				defer delete(w.localActive, key)
				for _, rhs := range rhss {
					if rid, same := rhs.(*ast.Ident); same && rid.Name == id.Name {
						continue
					}
					w.handlerExpr(c, rhs, strict, depth+1)
				}
				return
			}
			if _, isParam := c.params[id.Name]; isParam {
				return // a wrapped handler: the caller walked this argument
			}
		}
		callee, ok := w.resolveCallee(c, e)
		if !ok {
			if strict {
				w.gap("unresolved handler %s", w.text(c.fn, e, nil))
			}
			return
		}
		w.v.Chain = append(w.v.Chain, callee.decl.Name.Name)
		w.onPath(callee, true)
		w.scan(newChainCtx(callee, nil), callee.decl.Body, depth+1)
	case *ast.CompositeLit, *ast.UnaryExpr:
		t, ok := w.typeOf(c, e)
		if !ok {
			if strict {
				w.gap("handler value of unestablished type %s", w.text(c.fn, e, nil))
			}
			return
		}
		p := w.pkgFor(t.pkg)
		if p == nil || p.methods[t.name+".ServeHTTP"].decl == nil {
			if strict {
				w.gap("handler value of type %s has no ServeHTTP declaration the walk can read", t.name)
			}
			return
		}
		w.v.Chain = append(w.v.Chain, t.name+".ServeHTTP")
		w.onPath(p.methods[t.name+".ServeHTTP"], true)
		w.scan(newChainCtx(p.methods[t.name+".ServeHTTP"], nil), p.methods[t.name+".ServeHTTP"].decl.Body, depth+1)
	default:
		if strict {
			w.gap("unsupported handler expression %T", e)
		}
	}
}

func paramTypeAt(d *ast.FuncDecl, i int) ast.Expr {
	n := 0
	if d.Type.Params == nil {
		return nil
	}
	for _, f := range d.Type.Params.List {
		cnt := len(f.Names)
		if cnt == 0 {
			cnt = 1
		}
		if i < n+cnt {
			return f.Type
		}
		n += cnt
	}
	return nil
}

// looksLikeHandlerArg: an unresolved call used as an ARGUMENT of a chain call
// is a gap only when it visibly carries a handler: one of its own arguments is
// a net/http HandlerFunc conversion, a func literal, or a call or reference
// the walk resolves. Anything else (constants, request classes) is data.
func (w *chainWalker) looksLikeHandlerArg(c chainCtx, call *ast.CallExpr) bool {
	if w.passesHTTPValue(c, call) {
		return true
	}
	for _, a := range call.Args {
		switch a := a.(type) {
		case *ast.FuncLit, *ast.IndexExpr:
			return true
		case *ast.CallExpr:
			if _, ok := w.resolveCallee(c, a.Fun); ok {
				return true
			}
		case *ast.SelectorExpr, *ast.Ident:
			if _, ok := w.resolveCallee(c, a); ok {
				return true
			}
		}
	}
	return false
}

// calleeBody walks a wrapper or builder body. A function that returns
// http.Handler is walked on its handler path (return values and assignments);
// any other function is scanned lexically for guard calls.
func (w *chainWalker) calleeBody(c chainCtx, depth int) {
	if w.active[c.fn.decl] {
		return // a cycle adds no guard the first visit has not found
	}
	w.active[c.fn.decl] = true
	defer delete(w.active, c.fn.decl)
	if !w.returnsHandler(c.fn) {
		w.scan(c, c.fn.decl.Body, depth)
		return
	}
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			w.scan(c, n.Body, depth)
			return false
		case *ast.ReturnStmt:
			for _, r := range n.Results {
				w.handlerExpr(c, r, true, depth+1)
			}
			return false
		case *ast.AssignStmt:
			for _, r := range n.Rhs {
				if call, ok := r.(*ast.CallExpr); ok {
					w.handlerExpr(c, call, false, depth+1)
				} else if fl, ok := r.(*ast.FuncLit); ok {
					w.scan(c, fl.Body, depth)
				}
			}
			return false
		case *ast.ValueSpec:
			for _, r := range n.Values {
				if call, ok := r.(*ast.CallExpr); ok {
					w.handlerExpr(c, call, false, depth+1)
				} else if fl, ok := r.(*ast.FuncLit); ok {
					w.scan(c, fl.Body, depth)
				}
			}
			return false
		}
		return true
	}
	ast.Inspect(c.fn.decl.Body, visit)
}

// interfaceWrapperCall reports a call whose receiver resolves to an interface
// type of this module with a method that returns http.Handler: the concrete
// wrapper behind it is not knowable from source, so it is a gap, never a pass.
func (w *chainWalker) interfaceWrapperCall(c chainCtx, call *ast.CallExpr) (string, bool) {
	s, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	t, ok := w.typeOf(c, s.X)
	if !ok {
		return "", false
	}
	pkg := w.pkgFor(t.pkg)
	if pkg == nil {
		return "", false
	}
	it := pkg.ifaces[t.name]
	if it == nil {
		return "", false
	}
	owner := chainFunc{file: w.fileOf(pkg, it), pkg: pkg}
	for _, m := range it.Methods.List {
		for _, n := range m.Names {
			ft, ok := m.Type.(*ast.FuncType)
			if n.Name == s.Sel.Name && ok && ft.Results != nil && len(ft.Results.List) == 1 && w.httpTypeIs(owner, ft.Results.List[0].Type, "Handler") {
				return t.name + "." + n.Name, true
			}
		}
	}
	return "", false
}

// handlerMethodNames is the set of method names, derived from the parsed
// declarations (never listed), that wrap or serve a handler: every method of the
// api and guard packages whose single result is http.Handler, plus ServeHTTP.
// A call of such a name on a receiver whose type the walk cannot establish
// could be the guard, so it is a gap: the walk's typed cases are the allow-list
// and everything else in a handler position fails closed.
func (w *chainWalker) handlerMethodNames() map[string]bool {
	if w.handlerNames != nil {
		return w.handlerNames
	}
	names := map[string]bool{"ServeHTTP": true}
	for _, path := range []string{w.api.path, moduleOf(w.root) + guardPkgSuffix} {
		p := w.pkgFor(path)
		if p == nil {
			continue
		}
		for key, m := range p.methods {
			if w.returnsHandler(m) {
				names[key[strings.Index(key, ".")+1:]] = true
			}
		}
	}
	w.handlerNames = names
	return names
}

func (w *chainWalker) isImportIdent(c chainCtx, id *ast.Ident) bool {
	if _, local := c.locals[id.Name]; local {
		return false
	}
	if _, param := c.params[id.Name]; param {
		return false
	}
	return importPathOf(c.fn.file, id.Name) != ""
}

// unestablishedWrapperCall reports (a) a handler-wrapper method name called on a
// receiver whose type is not established, including a local whose assignments
// type differently or not at all, and (b) a call into a package outside the
// module that is handed a net/http handler.
func (w *chainWalker) unestablishedWrapperCall(c chainCtx, call *ast.CallExpr) (string, bool) {
	s, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if id, ok := s.X.(*ast.Ident); ok && w.isImportIdent(c, id) {
		path := importPathOf(c.fn.file, id.Name)
		if path != "net/http" && !strings.HasPrefix(path, moduleOf(w.root)+"/") {
			for _, a := range call.Args {
				if w.exprHTTP(c, a, "Handler", "HandlerFunc") {
					return "handler passed to " + w.text(c.fn, call.Fun, nil) + " outside the module", true
				}
			}
		}
		return "", false
	}
	if !w.handlerMethodNames()[s.Sel.Name] {
		return "", false
	}
	if _, established := w.typeOf(c, s.X); established {
		return "", false
	}
	return "call of " + s.Sel.Name + " on a receiver of unestablished type " + w.text(c.fn, s.X, nil), true
}

// untypedHandlerCall reports a call in a handler body that invokes a value the
// walk cannot type, in a position where that value is a handler or a wrapper:
// ServeHTTP on a receiver of unknown type, a call of a function value (index
// element, call result, local variable), or a call of a function-typed
// parameter that takes or returns http.Handler. Such a value could be a guard,
// so it is a gap, never a pass.
func (w *chainWalker) untypedHandlerCall(c chainCtx, call *ast.CallExpr) (string, bool) {
	switch f := call.Fun.(type) {
	case *ast.ParenExpr, *ast.IndexExpr, *ast.CallExpr:
		if w.passesHTTPValue(c, call) {
			return "call of an untyped function value " + w.text(c.fn, call.Fun, nil), true
		}
	case *ast.Ident:
		if _, isFunc := c.fn.pkg.funcs[f.Name]; isFunc {
			return "", false
		}
		if rhss, ok := c.locals[f.Name]; ok {
			for _, rhs := range rhss {
				if _, lit := rhs.(*ast.FuncLit); !lit && w.passesHTTPValue(c, call) {
					return "call of a local function value " + f.Name, true
				}
			}
			return "", false
		}
		if t, ok := c.params[f.Name]; ok {
			if ft, ok := t.(*ast.FuncType); ok && w.funcTypeMentionsHandler(c.fn, ft) {
				return "call of a handler-typed function parameter " + f.Name, true
			}
		}
	case *ast.SelectorExpr:
		if f.Sel.Name != "ServeHTTP" {
			return "", false
		}
		if id, ok := f.X.(*ast.Ident); ok {
			if t, ok := c.params[id.Name]; ok {
				if w.isNetHTTP(c.fn, t, "Handler") || w.isNetHTTP(c.fn, t, "HandlerFunc") {
					return "", false
				}
			}
		}
		t, ok := w.typeOf(c, f.X)
		if !ok {
			return "ServeHTTP on a value of unknown type " + w.text(c.fn, f.X, nil), true
		}
		if t.pkg == "net/http" {
			return "", false
		}
		if p := w.pkgFor(t.pkg); p == nil || p.methods[t.name+".ServeHTTP"].decl == nil {
			return "ServeHTTP on " + t.name + ", which has no ServeHTTP declaration the walk can read", true
		}
	}
	return "", false
}

// passesHTTPValue: a call hands a net/http handler-side value (handler,
// response writer, request) to its callee, which makes the callee a handler or
// wrapper whatever it is called.
func (w *chainWalker) passesHTTPValue(c chainCtx, call *ast.CallExpr) bool {
	for _, a := range call.Args {
		if w.exprHTTP(c, a, "Handler", "HandlerFunc", "ResponseWriter", "Request") {
			return true
		}
	}
	return false
}

func (w *chainWalker) funcTypeMentionsHandler(fn chainFunc, ft *ast.FuncType) bool {
	for _, fl := range []*ast.FieldList{ft.Params, ft.Results} {
		if fl == nil {
			continue
		}
		for _, f := range fl.List {
			if w.httpTypeIs(fn, f.Type, "Handler", "HandlerFunc", "ResponseWriter", "Request") {
				return true
			}
		}
	}
	return false
}

func (w *chainWalker) fileOf(p *chainPkg, n ast.Node) *ast.File {
	for _, f := range p.files {
		if f.FileStart <= n.Pos() && n.Pos() <= f.FileEnd {
			return f
		}
	}
	return nil
}

// scan looks lexically for guard calls in a body and follows resolved calls.
func (w *chainWalker) scan(c chainCtx, body ast.Node, depth int) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if g, ok := w.guardCall(c, call); ok {
			w.addGuard(g)
			return true
		}
		if what, ok := w.interfaceWrapperCall(c, call); ok {
			w.gap("call through interface %s", what)
			return true
		}
		if what, ok := w.untypedHandlerCall(c, call); ok {
			w.gap("%s", what)
			return true
		}
		if what, ok := w.unestablishedWrapperCall(c, call); ok {
			w.gap("%s", what)
			return true
		}
		if callee, ok := w.resolveCallee(c, call.Fun); ok && callee.decl.Body != nil {
			if w.seen[callee.decl] {
				return true
			}
			if depth+1 > maxScanDepth {
				w.cut = true
				return true
			}
			w.seen[callee.decl] = true
			w.onPath(callee, false)
			w.scan(newChainCtx(callee, bindArgs(c, w, callee, call)), callee.decl.Body, depth+1)
		}
		return true
	})
}

// discoverChains returns the wrapper-chain verdict for each discovered route,
// keyed like the inventory. A route that cannot be matched to a parsed
// registration gets a gap verdict. A tree whose guard type cannot be resolved
// gives every route a gap verdict.
func discoverChains(root string, routes []discoveredRoute) map[routeKey]chainVerdict {
	out := map[routeKey]chainVerdict{}
	gapAll := func(format string, args ...any) map[routeKey]chainVerdict {
		for _, r := range routes {
			out[routeKey{r.File, r.Method, r.Path}] = chainVerdict{Gaps: []string{fmt.Sprintf(format, args...)}}
		}
		return out
	}
	module := moduleOf(root)
	if module == "" {
		return gapAll("cannot read the module path from go.mod")
	}
	apiPkg, err := loadChainPkg(root, module+"/internal/api")
	if err != nil {
		return gapAll("cannot parse internal/api: %v", err)
	}
	w0 := &chainWalker{root: root, api: apiPkg, pkgs: map[string]*chainPkg{}, pkgErrs: map[string]error{}, rejects: map[string]bool{}}
	if p := w0.pkgFor(module + guardPkgSuffix); p == nil {
		return gapAll("cannot parse the guard package %s%s: %v", module, guardPkgSuffix, w0.pkgErrs[module+guardPkgSuffix])
	}

	type registration struct {
		call *ast.CallExpr
		ctx  chainCtx
	}
	regs := map[string][]registration{}
	var decls []chainFunc
	for _, cf := range apiPkg.methods {
		decls = append(decls, cf)
	}
	for _, cf := range apiPkg.funcs {
		decls = append(decls, cf)
	}
	for _, cf := range decls {
		if cf.decl.Body == nil {
			continue
		}
		c := newChainCtx(cf, nil)
		ast.Inspect(cf.decl.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			s, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (s.Sel.Name != "Handle" && s.Sel.Name != "HandleFunc") {
				return true
			}
			if id, ok := s.X.(*ast.Ident); !ok || id.Name != "mux" {
				return true
			}
			if pat, ok := apiPkg.evalPattern(call.Args[0], 0); ok {
				regs[pat] = append(regs[pat], registration{call, c})
			}
			return true
		})
	}
	for _, r := range routes {
		key := routeKey{r.File, r.Method, r.Path}
		pat := r.Method + " " + r.Path
		if r.Method == "ANY" {
			pat = r.Path
		}
		found := regs[pat]
		if len(found) != 1 {
			out[key] = chainVerdict{Gaps: []string{fmt.Sprintf("%d parsed registrations match %q", len(found), pat)}}
			continue
		}
		w := &chainWalker{root: root, api: apiPkg, pkgs: w0.pkgs, pkgErrs: w0.pkgErrs, seen: map[*ast.FuncDecl]bool{}, active: map[*ast.FuncDecl]bool{}, localActive: map[localKey]bool{}, rejects: w0.rejects, guardSeen: map[*ast.FuncDecl]bool{}}
		w.v = chainVerdict{Builders: map[declKey]bool{}, Reach: map[declKey]bool{}}
		w.onPath(found[0].ctx.fn, true)
		w.handlerExpr(found[0].ctx, found[0].call.Args[1], true, 0)
		if w.cut {
			w.gap("scan depth cut at %d", maxScanDepth)
		}
		out[key] = w.v
	}
	return out
}

// chainHatch returns the reason of a `wrapper-chain: <reason>` gaps entry.
func chainHatch(row map[string]any) (string, bool) {
	for _, g := range asArray(row["gaps"]) {
		if s, ok := asString(g); ok {
			if reason, ok := strings.CutPrefix(s, wrapperChainTag); ok && strings.TrimSpace(reason) != "" {
				return strings.TrimSpace(reason), true
			}
		}
	}
	return "", false
}

// reconcileChain compares a row's claim with the wrapper-chain verdict.
func reconcileChain(id, classification string, row map[string]any, v chainVerdict, errs *[]string) {
	reason, hatch := chainHatch(row)
	disclosed := func() {
		fmt.Fprintf(os.Stderr, "WRAPPER-CHAIN GAP DISCLOSED: row %q: %s (%s)\n", id, v.describe(), reason)
	}
	if v.guarded() {
		if classification == "public" {
			*errs = append(*errs, fmt.Sprintf("CLASSIFICATION CONTRADICTS WRAPPER CHAIN: row %q is public but discovery found %s", id, v.describe()))
		}
		if row["primary_validator"] == nil {
			*errs = append(*errs, fmt.Sprintf("NULL PRIMARY VALIDATOR ON GUARDED ROW: row %q has primary_validator=null but discovery found %s", id, v.describe()))
		}
	}
	// A gap is a path the walk could not read, so it holds whatever else was
	// found: a guard on one path says nothing about the unread one.
	if len(v.Gaps) > 0 && classification != "public" {
		if hatch {
			disclosed()
		} else {
			*errs = append(*errs, fmt.Sprintf("UNRESOLVED WRAPPER CHAIN: row %q is protected and discovery could not resolve part of its chain: gaps %s; found %s (disclose with a gaps entry `%s<reason>` or resolve it)", id, strings.Join(v.Gaps, "; "), v.describe(), wrapperChainTag))
		}
		return
	}
	if len(v.Gaps) > 0 && classification == "public" && !v.guarded() {
		*errs = append(*errs, fmt.Sprintf("UNRESOLVED WRAPPER CHAIN: row %q is public and discovery could not rule out a guard: %s (a public row has no gaps escape; resolve the chain)", id, v.describe()))
		return
	}
	if !v.guarded() && classification == "protected" {
		if hatch {
			disclosed()
		} else {
			*errs = append(*errs, fmt.Sprintf("CLASSIFICATION CONTRADICTS WRAPPER CHAIN: row %q is protected but discovery found %s (disclose with a gaps entry `%s<reason>` if the protection is outside this chain)", id, v.describe(), wrapperChainTag))
		}
	}
}

func printerFprint(b *bytes.Buffer, fset *token.FileSet, e ast.Expr) error {
	return printer.Fprint(b, fset, e)
}
