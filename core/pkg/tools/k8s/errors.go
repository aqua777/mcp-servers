package k8s

import "errors"

// Sentinel errors. Handlers wrap them with fmt.Errorf("...: %w") so callers
// can use errors.Is. Kubernetes API errors (NotFound, Forbidden, ...) are
// wrapped unchanged and remain detectable with apierrors.Is*.
var (
	ErrKubeconfig         = errors.New("kubeconfig unusable")
	ErrContextNotFound    = errors.New("context not found")
	ErrInvalidVerbosity   = errors.New("invalid verbosity")
	ErrUnknownResource    = errors.New("unknown resource")
	ErrAmbiguousResource  = errors.New("ambiguous resource")
	ErrScope              = errors.New("invalid namespace scope")
	ErrInvalidArgument    = errors.New("invalid argument")
	ErrTableUnsupported   = errors.New("server did not return a Table")
	ErrMetricsUnavailable = errors.New("metrics.k8s.io is unavailable")
	ErrFieldNotFound      = errors.New("field not found")

	// ErrSummaryUnavailable marks every reason describe cannot build its
	// summary header: the Table fetch failed (including ErrTableUnsupported and
	// API errors), the Table has no rows, more than one row, a row for another
	// object, or a row shorter than its column list. Handlers convert it into a
	// warning block; it is never returned to the tool caller. Context
	// cancellation and deadline errors are never wrapped with it.
	ErrSummaryUnavailable = errors.New("summary unavailable")

	// ErrAllocatableUnavailable marks a failure to read node status.allocatable
	// for top percentages: the node list or get returned an API error (Forbidden,
	// NotFound, server errors). handleTop converts it into a warning block and
	// leaves the percentage cells empty; it is never returned to the tool caller.
	// Context cancellation and deadline errors, and unparsable quantities, are
	// never wrapped with it and still fail the call.
	ErrAllocatableUnavailable = errors.New("node allocatable unavailable")
)
