package graphrank

import "github.com/full-chaos/dev-health-acr/internal/contextfabric/eventspec"

// ComparisonKindBasis names why an admitted comparison has the operand kinds
// it resolves under. Closed vocabulary; it is the comparison policy line's
// kind_basis field.
type ComparisonKindBasis string

const (
	// ComparisonKindBasisNone: the comparison is not resolved per operand.
	ComparisonKindBasisNone ComparisonKindBasis = eventspec.ComparisonKindBasisNone
	// ComparisonKindBasisStated: every operand stated its kind.
	ComparisonKindBasisStated ComparisonKindBasis = eventspec.ComparisonKindBasisStated
	// ComparisonKindBasisExactLabel: the kind was resolved from unique exact
	// full-label matches (chaos12600_exact_label_kind.go).
	ComparisonKindBasisExactLabel ComparisonKindBasis = eventspec.ComparisonKindBasisExactLabel
)

// ExactLabelKindRefusal names why the exact-label kind was NOT resolved for a
// bare-name pair. Closed vocabulary; empty when it was resolved or not tried.
type ExactLabelKindRefusal string

const (
	ExactLabelKindRefusalNoCensus     ExactLabelKindRefusal = eventspec.ExactLabelKindRefusalNoCensus
	ExactLabelKindRefusalCensusFailed ExactLabelKindRefusal = eventspec.ExactLabelKindRefusalCensusFailed
	ExactLabelKindRefusalTruncated    ExactLabelKindRefusal = eventspec.ExactLabelKindRefusalTruncated
	ExactLabelKindRefusalSideNoMatch  ExactLabelKindRefusal = eventspec.ExactLabelKindRefusalSideNoMatch
	ExactLabelKindRefusalSideSeveral  ExactLabelKindRefusal = eventspec.ExactLabelKindRefusalSideSeveral
	ExactLabelKindRefusalMixedKinds   ExactLabelKindRefusal = eventspec.ExactLabelKindRefusalMixedKinds
)
