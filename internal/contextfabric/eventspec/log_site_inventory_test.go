package eventspec

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// logSiteInventoryFile is the checked-in inventory of every direct log call in
// the non-test sources of the context fabric tree. One row is one call site
// group: the file, the enclosing function, the logging method and the message
// (or, for a message that is not a constant, its source). A row states the
// declared event the message is, or why the line is not one. It lists sites
// only; the shape of a declared line stays in the event's declaration.
const logSiteInventoryFile = "testdata/log_site_inventory.tsv"

// Inventory classes. A declared row names the event ids its message belongs to;
// every other class carries the owning package and a reason.
const (
	inventoryClassDeclared = "declared"
	// inventoryClassOperational: the line reports what a reader, worker or
	// store did (a read, a retry, a page, a build step), not an engine
	// decision; the scope ruling of the certification lists these in the
	// inventory rather than declaring them.
	inventoryClassOperational = "operational"
	// inventoryClassUncertifiedDecision: a decision line added after the
	// certification groups were drawn; declaring it is filed separately.
	inventoryClassUncertifiedDecision = "uncertified_decision"
	// inventoryClassDynamic: the message is not a constant the scan can read.
	inventoryClassDynamic = "dynamic"
	// inventoryClassUnclassified is what the writer gives a new row; the
	// guard refuses it until a person classifies the row.
	inventoryClassUnclassified = "unclassified"
)

const inventoryHeader = "path\tfunc\tmethod\tcount\tmessage\tclass\tevents\towner\treason"

type inventoryRow struct {
	Path, Func, Method string
	Count              int
	Message            string
	Class              string
	Events             string
	Owner              string
	Reason             string
}

func (r inventoryRow) key() string {
	return r.Path + "\x00" + r.Func + "\x00" + r.Method + "\x00" + r.Message
}

func (r inventoryRow) line() string {
	return strings.Join([]string{r.Path, r.Func, r.Method, strconv.Itoa(r.Count), r.Message, r.Class, r.Events, r.Owner, r.Reason}, "\t")
}

// trackerIDPattern matches an issue tracker id some older messages carry; the
// inventory writes it masked, so the file names no tracker id.
var trackerIDPattern = regexp.MustCompile(`\b[A-Z]{2,}-[0-9]+\b`)

// siteMessage is the message column of a site: the message, or the source of
// a message argument the scan cannot read, with tracker ids masked.
func siteMessage(site logSite) string {
	if site.Dynamic {
		return "<" + site.Expr + ">"
	}
	return trackerIDPattern.ReplaceAllString(site.Msg, "<id>")
}

// ownerPackage is the package directory a site belongs to.
func ownerPackage(sitePath string) string {
	dir := path.Dir(sitePath)
	if dir == "." {
		return "contextfabric"
	}
	return dir
}

// eventIDsByMessage maps each declared message to the sorted ids of the events
// that carry it.
func eventIDsByMessage() map[string]string {
	ids := map[string][]string{}
	for _, event := range All {
		ids[event.Msg] = append(ids[event.Msg], event.ID)
	}
	out := make(map[string]string, len(ids))
	for msg, list := range ids {
		sort.Strings(list)
		out[msg] = strings.Join(list, ",")
	}
	return out
}

// scannedInventory groups the scanned sites into rows. A declared message is
// classified from the declarations; every other row takes its class from the
// existing inventory, or is unclassified.
func scannedInventory(t *testing.T, existing map[string]inventoryRow) []inventoryRow {
	t.Helper()
	declared := eventIDsByMessage()
	rows := map[string]*inventoryRow{}
	var order []string
	for _, site := range scanLogSites(t, contextFabricRoot) {
		row := inventoryRow{Path: site.Path, Func: site.Func, Method: site.Method, Message: siteMessage(site)}
		if strings.ContainsAny(row.Message, "\t\n") {
			t.Fatalf("%s: the message carries a tab or a newline; the inventory cannot hold it", site)
		}
		if found, ok := rows[row.key()]; ok {
			found.Count++
			continue
		}
		row.Count = 1
		switch ids, ok := declared[site.Msg]; {
		case !site.Dynamic && ok:
			row.Class, row.Events, row.Owner = inventoryClassDeclared, ids, ownerPackage(site.Path)
		default:
			if previous, ok := existing[row.key()]; ok && previous.Class != inventoryClassDeclared {
				row.Class, row.Owner, row.Reason = previous.Class, previous.Owner, previous.Reason
			} else {
				row.Class, row.Owner = inventoryClassUnclassified, ownerPackage(site.Path)
			}
		}
		rows[row.key()] = &row
		order = append(order, row.key())
	}
	out := make([]inventoryRow, 0, len(order))
	for _, key := range order {
		out = append(out, *rows[key])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].line() < out[j].line() })
	return out
}

func readInventory(t *testing.T) []inventoryRow {
	t.Helper()
	raw, err := os.ReadFile(logSiteInventoryFile)
	if err != nil {
		t.Fatalf("read %s: %v (write it with ACR_WRITE_LOG_SITE_INVENTORY=1)", logSiteInventoryFile, err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var rows []inventoryRow
	first := true
	for scanner.Scan() {
		if first {
			if scanner.Text() != inventoryHeader {
				t.Fatalf("%s: header = %q, want %q", logSiteInventoryFile, scanner.Text(), inventoryHeader)
			}
			first = false
			continue
		}
		cells := strings.Split(scanner.Text(), "\t")
		if len(cells) != 9 {
			t.Fatalf("%s: row %q has %d cells, want 9", logSiteInventoryFile, scanner.Text(), len(cells))
		}
		count, err := strconv.Atoi(cells[3])
		if err != nil {
			t.Fatalf("%s: row %q: count: %v", logSiteInventoryFile, scanner.Text(), err)
		}
		rows = append(rows, inventoryRow{Path: cells[0], Func: cells[1], Method: cells[2], Count: count, Message: cells[4],
			Class: cells[5], Events: cells[6], Owner: cells[7], Reason: cells[8]})
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("%s: %v", logSiteInventoryFile, err)
	}
	return rows
}

func renderInventory(rows []inventoryRow) []byte {
	var b bytes.Buffer
	b.WriteString(inventoryHeader + "\n")
	for _, row := range rows {
		b.WriteString(row.line() + "\n")
	}
	return b.Bytes()
}

// TestEverySlogSiteIsDeclaredOrInventoried requires the checked-in inventory to
// be exactly the scan of the context fabric tree: every direct log call is a
// row, every row is a call that exists, a declared row names the events its
// message belongs to, and every other row is classified with its owning
// package and a reason. A new line is therefore either a declared event or a
// reviewed inventory row; there is no third way for a line to reach the logs.
// ACR_WRITE_LOG_SITE_INVENTORY=1 rewrites the file from the scan, keeping the
// classification of every row that still exists and leaving a new row
// unclassified, which this test refuses.
func TestEverySlogSiteIsDeclaredOrInventoried(t *testing.T) {
	existing := map[string]inventoryRow{}
	if _, err := os.Stat(logSiteInventoryFile); err == nil {
		for _, row := range readInventory(t) {
			existing[row.key()] = row
		}
	}
	scanned := scannedInventory(t, existing)
	if os.Getenv("ACR_WRITE_LOG_SITE_INVENTORY") == "1" {
		if err := os.MkdirAll(path.Dir(logSiteInventoryFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(logSiteInventoryFile, renderInventory(scanned), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	committed := readInventory(t)
	if got, want := renderInventory(committed), renderInventory(scanned); !bytes.Equal(got, want) {
		t.Errorf("%s is not the scan of the tree: %s", logSiteInventoryFile, inventoryDiff(committed, scanned))
	}
	sites := len(scanLogSites(t, contextFabricRoot))
	total := 0
	for _, row := range committed {
		total += row.Count
		switch row.Class {
		case inventoryClassDeclared:
			if row.Events == "" || row.Reason != "" {
				t.Errorf("declared row %q must name its events and carry no reason", row.Message)
			}
		case inventoryClassOperational, inventoryClassUncertifiedDecision, inventoryClassDynamic:
			if row.Events != "" || row.Owner == "" || len(strings.Fields(row.Reason)) < 3 {
				t.Errorf("%s row %s %s %q needs its owning package and a reason, and names no event", row.Class, row.Path, row.Func, row.Message)
			}
			if row.Class == inventoryClassDynamic && !strings.HasPrefix(row.Message, "<") {
				t.Errorf("dynamic row %s %s %q has a constant message", row.Path, row.Func, row.Message)
			}
		default:
			t.Errorf("row %s %s %q is %q: classify it as declared, operational, uncertified_decision or dynamic", row.Path, row.Func, row.Message, row.Class)
		}
	}
	if total != sites {
		t.Errorf("the inventory counts %d sites, the scan finds %d", total, sites)
	}
}

// inventoryDiff names the rows one side has and the other lacks.
func inventoryDiff(committed, scanned []inventoryRow) string {
	inCommitted := map[string]bool{}
	for _, row := range committed {
		inCommitted[row.line()] = true
	}
	inScanned := map[string]bool{}
	for _, row := range scanned {
		inScanned[row.line()] = true
	}
	var b strings.Builder
	for _, row := range scanned {
		if !inCommitted[row.line()] {
			fmt.Fprintf(&b, "\n  missing: %s", row.line())
		}
	}
	for _, row := range committed {
		if !inScanned[row.line()] {
			fmt.Fprintf(&b, "\n  stale:   %s", row.line())
		}
	}
	return b.String()
}

// TestTheInventoryGuardRefusesAnUnlistedSite is the control: a scan with one
// more site than the inventory differs from it, and an unclassified row is
// refused.
func TestTheInventoryGuardRefusesAnUnlistedSite(t *testing.T) {
	committed := readInventory(t)
	if len(committed) == 0 {
		t.Fatal("the inventory is empty")
	}
	extra := append([]inventoryRow{{Path: "probe.go", Func: "probe", Method: "InfoContext", Count: 1, Message: "probe line", Class: inventoryClassUnclassified, Owner: "contextfabric"}}, committed...)
	if bytes.Equal(renderInventory(committed), renderInventory(extra)) {
		t.Fatal("an added site does not change the rendered inventory")
	}
	if diff := inventoryDiff(committed, extra); !strings.Contains(diff, "missing: probe.go") {
		t.Fatalf("the diff does not name the unlisted site: %s", diff)
	}
}
