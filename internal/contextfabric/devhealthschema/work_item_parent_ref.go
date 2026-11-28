package devhealthschema

import "strings"

// WorkItemParentRefSQL is the id a work item row names as its parent: its
// parent_id, or its epic_id when parent_id is empty. One row names one parent;
// when a writer fills both, the parent_id wins. alias is the table alias of the
// work_items row, or empty for an unqualified column list.
func WorkItemParentRefSQL(alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	return "if(" + prefix + "parent_id != '', " + prefix + "parent_id, " + prefix + "epic_id)"
}

// qualifiedParentPrefixes are the integration prefixes of a work item's parent
// id (WorkItemParentRefSQL) whose key is unique in the provider's own
// namespace: "linear:<IDENT>" (ops providers/linear/normalize.py:370),
// "jira:<KEY>" (ops providersync/jira_work_items_rows.go:814, and the Epic
// Link in jiraIssueSource.EpicID) and "gitlab:<group path>:epic:<iid>" (ops
// providers/gitlab/normalize.py:749-752, build_epic_id_for_issue; the group
// path is part of the key, so the id names one epic and a bare iid never
// matches). A parent id with one of these prefixes names its parent org-wide:
// one candidate is the parent, several are no parent. Any other shape (no
// known prefix, bare digits) is a per-container number and resolves in the
// child's own repository only. A prefix is added here only when a writer of
// the parent reference exists for it. The graph producer (devhealthsource)
// and the source-row resolver (sourcerow) both read this one list.
var qualifiedParentPrefixes = []string{"linear:", "jira:", "gitlab:"}

// QualifiedParentPrefixes returns the qualified parent id prefixes.
func QualifiedParentPrefixes() []string {
	return append([]string(nil), qualifiedParentPrefixes...)
}

// QualifiedParentKey reports whether a parent id carries a qualified prefix
// and a key after it: such an id names its parent org-wide, and two or more
// work items holding it name no parent.
func QualifiedParentKey(parentID string) bool {
	for _, prefix := range qualifiedParentPrefixes {
		if strings.HasPrefix(parentID, prefix) && len(parentID) > len(prefix) {
			return true
		}
	}
	return false
}
