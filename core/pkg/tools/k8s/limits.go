package k8s

// Output limits. These are hard limits, not defaults.
const (
	// MaxListRows bounds rows returned by get/top lists. Exceeding it adds a
	// "# warning: truncated ..." block; a get Limit above it is rejected.
	MaxListRows = 1000
	// MaxTopPods bounds the pods returned by a top pods list in any scope.
	// Exceeding it adds a "# warning: truncated ..." block. A hard limit, not a
	// default: a top limit above it is rejected. Node lists are bounded by
	// MaxListRows.
	MaxTopPods = 100
	// MaxLogBytes bounds log output.
	MaxLogBytes = 1 << 20
	// MaxDescribeEvents bounds events embedded by describe (most recent kept).
	MaxDescribeEvents = 100
	// MaxExplainDepth bounds recursive schema expansion (explain, full).
	MaxExplainDepth = 10
	// MaxDescribeDepth is the deepest nesting level (counted in map keys from
	// the root, lists adding none) at which describe at standard still expands
	// a map or list; anything deeper is replaced by an "<N fields>" or
	// "<N items>" placeholder. A hard limit, not a default.
	MaxDescribeDepth = 3
)
