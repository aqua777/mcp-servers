package k8s

// Output limits. These are hard limits, not defaults.
const (
	// MaxListRows bounds rows returned by get/top lists. Exceeding it adds a
	// "# warning: truncated ..." block; a get Limit above it is rejected.
	MaxListRows = 1000
	// MaxLogBytes bounds log output.
	MaxLogBytes = 1 << 20
	// MaxDescribeEvents bounds events embedded by describe (most recent kept).
	MaxDescribeEvents = 100
	// MaxExplainDepth bounds recursive schema expansion (explain, full).
	MaxExplainDepth = 10
)
