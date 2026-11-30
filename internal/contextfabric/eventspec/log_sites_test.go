package eventspec

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// logSite is one direct log call in a non-test source file of the context
// fabric tree: where it is, the method it calls, and its message when the
// message is a string constant the scan can read.
type logSite struct {
	// Path is the file relative to the context fabric root, slash separated.
	Path   string
	Line   int
	Method string
	// Func is the name of the function or method the call sits in.
	Func string
	// Expr is the source of the message argument.
	Expr string
	// Msg is the resolved message; empty when Dynamic.
	Msg     string
	Dynamic bool
}

func (s logSite) String() string {
	return s.Path + ":" + strconv.Itoa(s.Line) + " " + s.Method + " " + strconv.Quote(s.Msg)
}

// logMethodMessageArg maps every slog logging method to the index of its
// message argument.
var logMethodMessageArg = map[string]int{
	"Debug": 0, "Info": 0, "Warn": 0, "Error": 0,
	"DebugContext": 1, "InfoContext": 1, "WarnContext": 1, "ErrorContext": 1,
	"Log": 2, "LogAttrs": 2,
}

// contextFabricRoot is the context fabric tree, relative to this package.
const contextFabricRoot = ".."

// scanLogSites parses every non-test Go file under root and returns each call
// of a logging method that carries a message argument, in path and line order.
// A message is resolved when it is a string literal, a concatenation of them,
// a string constant or variable of any scanned package, or the Msg of a
// declared event named through this package.
func scanLogSites(t *testing.T, root string) []logSite {
	t.Helper()
	fset := token.NewFileSet()
	type parsed struct {
		rel string
		pkg string
		f   *ast.File
	}
	var files []parsed
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, parsed{rel: filepath.ToSlash(rel), pkg: f.Name.Name, f: f})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}

	values := map[string]string{}
	for _, event := range All {
		values["eventspec."+goVarName(event)+".Msg"] = event.Msg
	}
	for round := 0; round < 4; round++ {
		for _, file := range files {
			for _, decl := range file.f.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || (gen.Tok != token.CONST && gen.Tok != token.VAR) {
					continue
				}
				for _, spec := range gen.Specs {
					valueSpec := spec.(*ast.ValueSpec)
					for i, name := range valueSpec.Names {
						if i >= len(valueSpec.Values) {
							continue
						}
						if v, ok := resolveLogString(file.pkg, valueSpec.Values[i], values); ok {
							values[file.pkg+"."+name.Name] = v
						}
					}
				}
			}
		}
	}

	var sites []logSite
	for _, file := range files {
		enclosing := ""
		ast.Inspect(file.f, func(n ast.Node) bool {
			if fn, ok := n.(*ast.FuncDecl); ok {
				enclosing = fn.Name.Name
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			index, ok := logMethodMessageArg[sel.Sel.Name]
			if !ok || len(call.Args) <= index {
				return true
			}
			site := logSite{Path: file.rel, Line: fset.Position(call.Pos()).Line, Method: sel.Sel.Name, Func: enclosing, Expr: types.ExprString(call.Args[index])}
			if msg, ok := resolveLogString(file.pkg, call.Args[index], values); ok {
				site.Msg = msg
			} else {
				site.Dynamic = true
			}
			sites = append(sites, site)
			return true
		})
	}
	sort.Slice(sites, func(i, j int) bool {
		if sites[i].Path != sites[j].Path {
			return sites[i].Path < sites[j].Path
		}
		return sites[i].Line < sites[j].Line
	})
	return sites
}

func resolveLogString(pkg string, expr ast.Expr, values map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		v, ok := values[pkg+"."+e.Name]
		return v, ok
	case *ast.SelectorExpr:
		switch x := e.X.(type) {
		case *ast.Ident:
			v, ok := values[x.Name+"."+e.Sel.Name]
			return v, ok
		case *ast.SelectorExpr:
			if base, ok := x.X.(*ast.Ident); ok {
				v, ok := values[base.Name+"."+x.Sel.Name+"."+e.Sel.Name]
				return v, ok
			}
		}
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, okLeft := resolveLogString(pkg, e.X, values)
		right, okRight := resolveLogString(pkg, e.Y, values)
		return left + right, okLeft && okRight
	case *ast.ParenExpr:
		return resolveLogString(pkg, e.X, values)
	}
	return "", false
}

// declaredMessages is the set of messages of every declared event.
func declaredMessages() map[string]bool {
	declared := make(map[string]bool, len(All))
	for _, event := range All {
		declared[event.Msg] = true
	}
	return declared
}

// undeclaredSitesUnder returns every scanned site under dir whose message is
// dynamic or is not the message of a declared event.
func undeclaredSitesUnder(t *testing.T, dir string) []logSite {
	t.Helper()
	declared := declaredMessages()
	var out []logSite
	for _, site := range scanLogSites(t, contextFabricRoot) {
		if !strings.HasPrefix(site.Path, dir+"/") {
			continue
		}
		if site.Dynamic || !declared[site.Msg] {
			out = append(out, site)
		}
	}
	return out
}

// TestEveryGraphrankLogLineIsADeclaredEvent requires every log call in the
// graphrank package to write the message of a declared event.
func TestEveryGraphrankLogLineIsADeclaredEvent(t *testing.T) {
	t.Parallel()
	sites := undeclaredSitesUnder(t, "graphrank")
	for _, site := range sites {
		t.Errorf("graphrank log line is not a declared event: %s", site)
	}
}

// TestTheLogSiteScanFindsTheDeclaredGraphrankLines is the control for the
// guard above: the scan finds graphrank lines, and it reads the message of a
// line whose event is declared.
func TestTheLogSiteScanFindsTheDeclaredGraphrankLines(t *testing.T) {
	t.Parallel()
	found := 0
	for _, site := range scanLogSites(t, contextFabricRoot) {
		if strings.HasPrefix(site.Path, "graphrank/") && site.Msg == AnchorSlotDisplaced.Msg {
			found++
		}
	}
	if found == 0 {
		t.Fatalf("the scan found no graphrank line with the message %q; the guard cannot see the package", AnchorSlotDisplaced.Msg)
	}
}

// TestEveryModelRuntimeResolverLogLineIsADeclaredEvent requires every log call
// in the model runtime resolver to write the message of a declared event.
func TestEveryModelRuntimeResolverLogLineIsADeclaredEvent(t *testing.T) {
	t.Parallel()
	for _, site := range undeclaredSitesUnder(t, "modelruntimeresolver") {
		t.Errorf("modelruntimeresolver log line is not a declared event: %s", site)
	}
}

// TestTheRejectedInterpretDrawLineIsADeclaredEvent requires the per-draw
// interpretation rejection line of the model runtime to be a declared event.
func TestTheRejectedInterpretDrawLineIsADeclaredEvent(t *testing.T) {
	t.Parallel()
	const msg = "context fabric interpret draw rejected"
	declared := declaredMessages()
	found := 0
	for _, site := range scanLogSites(t, contextFabricRoot) {
		if strings.HasPrefix(site.Path, "genkitruntime/") && site.Msg == msg {
			found++
			if !declared[site.Msg] {
				t.Errorf("genkitruntime log line is not a declared event: %s", site)
			}
		}
	}
	if found == 0 {
		t.Fatalf("the scan found no genkitruntime line with the message %q", msg)
	}
}

// TestTheGroupReadLeverAndOfferPhrasingLinesAreDeclaredEvents requires every
// log call of the group read, budget lever and fact retention sink methods and
// of the offer phraser to write the message of a declared event.
func TestTheGroupReadLeverAndOfferPhrasingLinesAreDeclaredEvents(t *testing.T) {
	t.Parallel()
	sinkMethods := map[string]bool{
		"RecordCohortGroupRead": true, "RecordPlanGroupAxisCollapsed": true, "RecordGroupReadCoverageState": true,
		"RecordCohortMemberAllowance": true, "RecordFactRowTruncation": true, "RecordClaimDepthNarrowing": true,
		"RecordPathDrop": true, "RecordMemberCut": true, "RecordFactRetention": true,
	}
	declared := declaredMessages()
	found := 0
	for _, site := range scanLogSites(t, contextFabricRoot) {
		inScope := (site.Path == "telemetry.go" && sinkMethods[site.Func]) || site.Path == "chaos4171_offer_phrasing.go"
		if !inScope {
			continue
		}
		found++
		if site.Dynamic || !declared[site.Msg] {
			t.Errorf("log line is not a declared event: %s (in %s)", site, site.Func)
		}
	}
	if found != len(sinkMethods)+2 {
		t.Fatalf("the scan found %d lines in the group read, lever, retention and offer phrasing producers, want %d", found, len(sinkMethods)+2)
	}
}

// uncertifiedDecisionRows returns the inventory rows owned by owner that are
// still classed uncertified_decision, and how many of its rows are declared.
func uncertifiedDecisionRows(t *testing.T, owner string) (uncertified []inventoryRow, declared int) {
	t.Helper()
	for _, row := range readInventory(t) {
		if row.Owner != owner {
			continue
		}
		switch row.Class {
		case inventoryClassUncertifiedDecision:
			uncertified = append(uncertified, row)
		case inventoryClassDeclared:
			declared++
		}
	}
	return uncertified, declared
}

// TestEveryFalkorgraphDecisionLineIsADeclaredEvent requires every graph read
// decision line of falkorgraph to be a declared event: no inventory row the
// package owns stays uncertified. The inventory guard keeps the file equal to
// the scan, so a row leaves that class only when its message is declared.
func TestEveryFalkorgraphDecisionLineIsADeclaredEvent(t *testing.T) {
	t.Parallel()
	uncertified, declared := uncertifiedDecisionRows(t, "falkorgraph")
	for _, row := range uncertified {
		t.Errorf("falkorgraph decision line is not a declared event: %s %s %s %q", row.Path, row.Func, row.Method, row.Message)
	}
	if declared == 0 {
		t.Fatal("the inventory has no declared falkorgraph row; the guard cannot see the package")
	}
}

// TestEveryGenkitruntimeDecisionLineIsADeclaredEvent requires every model call
// decision line of genkitruntime to be a declared event: no inventory row the
// package owns stays uncertified.
func TestEveryGenkitruntimeDecisionLineIsADeclaredEvent(t *testing.T) {
	t.Parallel()
	uncertified, declared := uncertifiedDecisionRows(t, "genkitruntime")
	for _, row := range uncertified {
		t.Errorf("genkitruntime decision line is not a declared event: %s %s %s %q", row.Path, row.Func, row.Method, row.Message)
	}
	if declared == 0 {
		t.Fatal("the inventory has no declared genkitruntime row; the guard cannot see the package")
	}
}

// TestEveryEngineDecisionLineIsADeclaredEvent requires every engine decision
// line of the contextfabric package to be a declared event: no inventory row
// the package owns stays uncertified.
func TestEveryEngineDecisionLineIsADeclaredEvent(t *testing.T) {
	t.Parallel()
	uncertified, declared := uncertifiedDecisionRows(t, "contextfabric")
	for _, row := range uncertified {
		t.Errorf("contextfabric decision line is not a declared event: %s %s %s %q", row.Path, row.Func, row.Method, row.Message)
	}
	if declared == 0 {
		t.Fatal("the inventory has no declared contextfabric row; the guard cannot see the package")
	}
}
