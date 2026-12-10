package devhealthsource

import (
	"context"
	"sort"
	"time"

	"github.com/full-chaos/dev-health-acr/internal/contextfabric"
	contractsv1 "github.com/full-chaos/dev-health-acr/internal/contracts/v1"
)

const itemBoundCutMessage = "devhealthsource page cut at the projection batch item bounds"

// logItemBoundCut reports a page judgePage cut; path is paged, overlap,
// dimension or reconcile:<pass>.
func (p sourcePlan) logItemBoundCut(ctx context.Context, orgID, path string, read, kept []candidate) {
	if p.logger == nil {
		return
	}
	p.logger.WarnContext(ctx, itemBoundCutMessage,
		"source", contextfabric.SanitizeLogAttr(p.source), "org_id", contextfabric.SanitizeLogAttr(redactOrg(orgID)),
		"path", contextfabric.SanitizeLogAttr(path), "rows_read", sourceRows(read), "rows_kept", sourceRows(kept))
}

// itemTally counts the items of one kind set against the v1 batch item bounds.
type itemTally struct{ entities, relationships, episodes, tombstones int }

func (t *itemTally) add(c candidate) {
	switch {
	case c.entity != nil:
		t.entities++
	case c.relationship != nil:
		t.relationships++
	case c.episode != nil:
		t.episodes++
	case c.tombstone != nil:
		t.tombstones++
	}
}

func (t itemTally) plus(o itemTally) itemTally {
	return itemTally{t.entities + o.entities, t.relationships + o.relationships, t.episodes + o.episodes, t.tombstones + o.tombstones}
}

func (t itemTally) fits() bool {
	return t.entities <= contractsv1.ContextFabricProjectionBatchMaxEntities &&
		t.relationships <= contractsv1.ContextFabricProjectionBatchMaxRelationships &&
		t.episodes <= contractsv1.ContextFabricProjectionBatchMaxEpisodes &&
		t.tombstones <= contractsv1.ContextFabricProjectionBatchMaxTombstones
}

// pageRowID is a row's place in the keyset. Rows of two tables can share it;
// no cursor can move between them, so they are one row here.
type pageRowID struct {
	at  time.Time
	key string
}

func rowIDOf(c candidate) pageRowID { return pageRowID{at: c.position().UTC(), key: c.sortKey} }

type judgedObservation struct {
	o   quarantineObservation
	row pageRowID
	// perPage marks an ignore count, which partition reports for the page.
	perPage bool
}

// judgePage normalizes and quarantines a sorted page as one judgement, as
// every batch path did before the item bound cut, and returns the page with
// the items it projects.
//
// A row whose items, judged as a page of its own, pass a bound cannot be cut,
// so all its items are quarantined as a contract bound violation (the
// endpoint and orphan sweeps follow them); the row stays in the page and the
// cursor moves past it. The row alone decides, never the page: a row is over
// on every page that reads it or on none, so a page before a cut and the page
// after it agree on it.
//
// A page with no such row whose surviving items fit one batch is returned
// whole, with the same items and the same observations as before. Otherwise,
// if the page passes a bound, it is cut after the last whole row whose items,
// added to the rows before it, fit, and at which canEnd (nil: any row) lets
// the page end. The rows after the cut are read again by the next page. If no
// such row exists, the page is returned whole and stays over the bound.
//
// The cut never judges the prefix alone: an item before the cut keeps the
// verdict of the whole page it was read with (an edge to an endpoint that is
// quarantined after the cut is dropped). Each observation is reported for the
// page whose rows carry it, so a row read again after the cut is counted once.
func judgePage(page []candidate, canEnd func(candidate) bool, normalize func(normalizationObservation), observe func(quarantineObservation)) (kept, items []candidate) {
	var normalized [][]normalizationObservation
	if normalize != nil {
		normalized = make([][]normalizationObservation, len(page))
	}
	for i := range page {
		var collect func(normalizationObservation)
		if normalize != nil {
			collect = func(o normalizationObservation) { normalized[i] = append(normalized[i], o) }
		}
		normalizeCandidates(page[i:i+1], collect)
	}
	// Sorted, so one row's candidates are contiguous.
	group := map[pageRowID]int{}
	var groupEnd []int
	for i, c := range page {
		id := rowIDOf(c)
		if _, seen := group[id]; !seen {
			group[id] = len(groupEnd)
			groupEnd = append(groupEnd, 0)
		}
		groupEnd[group[id]] = i + 1
	}
	over := map[int]bool{}
	for g, start := 0, 0; g < len(groupEnd); start, g = groupEnd[g], g+1 {
		var alone itemTally
		for _, c := range partitionCandidates(page[start:groupEnd[g]], nil, nil) {
			alone.add(c)
		}
		over[g] = !alone.fits()
	}
	overBound := func(c candidate) bool { return over[group[rowIDOf(c)]] }
	var judged []judgedObservation
	collect := func(o quarantineObservation, c *candidate) {
		if c == nil {
			judged = append(judged, judgedObservation{o: o, perPage: true})
			return
		}
		judged = append(judged, judgedObservation{o: o, row: rowIDOf(*c)})
	}
	swept := sweepCandidates(page, overBound, collect)
	var duplicates []judgedObservation
	items = dropDuplicateIdentities(append(make([]candidate, 0, len(swept)), swept...), func(o quarantineObservation, c *candidate) {
		duplicates = append(duplicates, judgedObservation{o: o, row: rowIDOf(*c)})
	})
	tallies, total := make([]itemTally, len(groupEnd)), itemTally{}
	for _, c := range items {
		tallies[group[rowIDOf(c)]].add(c)
		total.add(c)
	}
	end, endGroup := len(page), len(groupEnd)
	if !total.fits() {
		var run itemTally
		for g := range groupEnd {
			if run = run.plus(tallies[g]); !run.fits() {
				break
			}
			if canEnd == nil || canEnd(page[groupEnd[g]-1]) {
				end, endGroup = groupEnd[g], g+1
			}
		}
	}
	whole := end == len(page)
	var prefix []candidate
	if whole {
		judged = append(judged, duplicates...)
	} else {
		// CHAOS-4891: duplicates are resolved among the rows this batch consumes.
		for _, c := range swept {
			if group[rowIDOf(c)] < endGroup {
				prefix = append(prefix, c)
			}
		}
		prefix = dropDuplicateIdentities(prefix, func(o quarantineObservation, c *candidate) {
			judged = append(judged, judgedObservation{o: o, row: rowIDOf(*c)})
		})
	}
	for i := 0; i < end && normalize != nil; i++ {
		for _, o := range normalized[i] {
			normalize(o)
		}
	}
	if observe != nil {
		counted := false
		for _, j := range judged {
			switch {
			case whole:
				observe(j.o)
			case j.perPage:
				if !counted {
					observeIgnored(page[:end], observe)
					counted = true
				}
			case group[j.row] < endGroup:
				observe(j.o)
			}
		}
	}
	if whole {
		return page, items
	}
	return page[:end], prefix
}

// observeIgnored reports the ignore counts of rows, as partition reports them
// for a page.
func observeIgnored(rows []candidate, observe func(quarantineObservation)) {
	ignored := map[string]int{}
	for _, c := range rows {
		if c.ignoredType != "" {
			ignored[c.ignoredType]++
		}
	}
	types := make([]string, 0, len(ignored))
	for t := range ignored {
		types = append(types, t)
	}
	sort.Strings(types)
	for _, t := range types {
		observe(quarantineObservation{Kind: "relationship", Detail: t, IgnoredCount: ignored[t]})
	}
}
