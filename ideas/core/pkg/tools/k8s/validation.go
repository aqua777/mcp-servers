package k8s

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	formatText = "text"
	formatJSON = "json"

	defaultRequestTimeout = 30 * time.Second
	defaultTailLines      = int64(200)
	defaultMaxLogBytes    = 262144
	defaultMaxOutputBytes = 262144
	selectorLabel         = "label"
	selectorField         = "field"

	outputSummary = "summary"
	outputWide    = "wide"
	outputFull    = "full"

	groupByNone    = "none"
	groupByMessage = "message"

	defaultEventLimit = 100

	allowedContextsField   = "AllowedContexts"
	allowedNamespacesField = "AllowedNamespaces"
)

// isValidFormat reports whether v is an accepted explicit output format.
func isValidFormat(v string) bool {
	return v == formatText || v == formatJSON
}

// defaultFormat resolves the server-wide default format: OutputFormat, else
// compact text (the most token-efficient form, also in AIMode).
func defaultFormat(opts Options) string {
	if opts.OutputFormat == "" {
		return formatText
	}
	return opts.OutputFormat
}

// validateAllowlist rejects empty and duplicate entries.
func validateAllowlist(field string, values []string) error {
	seen := make(map[string]struct{}, len(values))
	for _, v := range values {
		if v == "" {
			return fmt.Errorf("%s contains an empty entry", field)
		}
		if _, dup := seen[v]; dup {
			return fmt.Errorf("%s contains duplicate entry %q", field, v)
		}
		seen[v] = struct{}{}
	}
	return nil
}

// validateLimits rejects negative limits and timeout.
func validateLimits(opts Options) error {
	switch {
	case opts.RequestTimeout < 0:
		return fmt.Errorf("RequestTimeout must not be negative, got %s", opts.RequestTimeout)
	case opts.DefaultTailLines < 0:
		return fmt.Errorf("DefaultTailLines must not be negative, got %d", opts.DefaultTailLines)
	case opts.MaxLogBytes < 0:
		return fmt.Errorf("MaxLogBytes must not be negative, got %d", opts.MaxLogBytes)
	case opts.MaxOutputBytes < 0:
		return fmt.Errorf("MaxOutputBytes must not be negative, got %d", opts.MaxOutputBytes)
	}
	return nil
}

// normalizeOptions validates opts and returns a copy with zero-valued limits
// replaced by the built-in values and OutputFormat resolved.
//
// Args:    opts: caller-supplied options.
// Returns: fully populated Options.
// Errors:  OutputFormat not in {"", "text", "json"}; any negative limit or
//
//	RequestTimeout; duplicate or empty entries in AllowedContexts or
//	AllowedNamespaces.
func normalizeOptions(opts Options) (Options, error) {
	if opts.OutputFormat != "" && !isValidFormat(opts.OutputFormat) {
		return Options{}, fmt.Errorf("invalid OutputFormat %q: must be %q or %q", opts.OutputFormat, formatText, formatJSON)
	}
	if err := validateLimits(opts); err != nil {
		return Options{}, err
	}
	if err := validateAllowlist(allowedContextsField, opts.AllowedContexts); err != nil {
		return Options{}, err
	}
	if err := validateAllowlist(allowedNamespacesField, opts.AllowedNamespaces); err != nil {
		return Options{}, err
	}
	out := opts
	out.OutputFormat = defaultFormat(opts)
	if out.RequestTimeout == 0 {
		out.RequestTimeout = defaultRequestTimeout
	}
	if out.DefaultTailLines == 0 {
		out.DefaultTailLines = defaultTailLines
	}
	if out.MaxLogBytes == 0 {
		out.MaxLogBytes = defaultMaxLogBytes
	}
	if out.MaxOutputBytes == 0 {
		out.MaxOutputBytes = defaultMaxOutputBytes
	}
	return out, nil
}

// checkNamespaceScope enforces --allowed-namespaces for a prospective request.
//
// Args:
//
//	allowed:          Options.AllowedNamespaces (empty = unrestricted, always nil).
//	namespace:        requested namespace ("" when none).
//	allNamespaces:    whether all namespaces were requested.
//	clusterScoped:    whether the target kind is cluster-scoped.
//	kindIsNamespaces: whether the target kind is core/v1 namespaces
//	                  (cluster-scoped but permitted, with result filtering).
//
// Returns: nil when permitted.
// Errors:  ErrScope-wrapped error describing which rule failed and listing the
//
//	allowed namespaces.
func checkNamespaceScope(allowed []string, namespace string, allNamespaces, clusterScoped, kindIsNamespaces bool) error {
	if len(allowed) == 0 || (clusterScoped && kindIsNamespaces) {
		return nil
	}
	list := strings.Join(allowed, ", ")
	switch {
	case clusterScoped:
		return fmt.Errorf("%w: cluster-scoped kinds are not readable; allowed namespaces: %s", ErrScope, list)
	case allNamespaces:
		return fmt.Errorf("%w: all_namespaces is not permitted; allowed namespaces: %s", ErrScope, list)
	case !slices.Contains(allowed, namespace):
		return fmt.Errorf("%w: namespace %q is not allowed; allowed namespaces: %s", ErrScope, namespace, list)
	}
	return nil
}

// validateName checks value as a DNS-1123 subdomain (names, namespaces).
// Errors: error naming the argument field when empty or invalid.
func validateName(field, value string) error {
	if value == "" {
		return fmt.Errorf("argument %q is required", field)
	}
	if problems := validation.IsDNS1123Subdomain(value); len(problems) > 0 {
		return fmt.Errorf("argument %q is invalid: %s", field, strings.Join(problems, "; "))
	}
	return nil
}

// validateSelector parses value with the Kubernetes label or field selector
// parser (kind is "label" or "field"). Empty is valid.
// Errors: error carrying the parser message.
func validateSelector(kind, value string) error {
	if value == "" {
		return nil
	}
	var err error
	if kind == selectorField {
		_, err = fields.ParseSelector(value)
	} else {
		_, err = labels.Parse(value)
	}
	if err != nil {
		return fmt.Errorf("invalid %s selector %q: %w", kind, value, err)
	}
	return nil
}

// validateOptionalName validates value only when it is non-empty.
func validateOptionalName(field, value string) error {
	if value == "" {
		return nil
	}
	return validateName(field, value)
}

// validateGetArgs applies the per-call argument rules of k8s_get_resources.
// Errors: first violated rule, naming the argument.
func validateGetArgs(kind string, req GetRequest, output string, problemsOnly bool) (err error) {
	defer func() { err = invalidArgument(err) }()
	if err := requireArg("kind", kind); err != nil {
		return err
	}
	if err := validateOptionalName("name", req.Name); err != nil {
		return err
	}
	if err := validateOptionalName("namespace", req.Namespace); err != nil {
		return err
	}
	if err := validateSelector(selectorLabel, req.LabelSelector); err != nil {
		return err
	}
	if err := validateSelector(selectorField, req.FieldSelector); err != nil {
		return err
	}
	if min := minGetLimit(problemsOnly); req.Limit < min {
		if problemsOnly {
			return fmt.Errorf("argument %q must be %d or greater, got %d", "limit", min, req.Limit)
		}
		return fmt.Errorf("argument %q must not be negative, got %d", "limit", req.Limit)
	}
	if output != "" && output != outputSummary && output != outputWide && output != outputFull {
		return fmt.Errorf("invalid output %q: must be %q, %q or %q", output, outputSummary, outputWide, outputFull)
	}
	if problemsOnly {
		return validateProblemsOnly(req, output)
	}
	return nil
}

// minGetLimit is the smallest limit k8s_get_resources accepts: -1 (all rows)
// with problems_only, else 0.
func minGetLimit(problemsOnly bool) int64 {
	if problemsOnly {
		return -1
	}
	return 0
}

// validateProblemsOnly rejects the arguments that problems_only cannot honour.
func validateProblemsOnly(req GetRequest, output string) error {
	switch {
	case req.Name != "":
		return errors.New("argument \"problems_only\" cannot be combined with \"name\"")
	case req.Continue != "":
		return errors.New("argument \"problems_only\" cannot be combined with \"continue\"")
	case output == outputFull:
		return errors.New("argument \"problems_only\" cannot be combined with \"output\"=\"full\"")
	}
	return nil
}

// requirePodsKind rejects a problems_only request whose kind is not core pods.
func requirePodsKind(r APIResource) error {
	if r.Group != "" || r.Name != "pods" {
		return invalidArgument(fmt.Errorf("argument \"problems_only\" requires kind pods, got %s", r.Name))
	}
	return nil
}

// validateDescribeOutput checks the output argument of k8s_describe.
func validateDescribeOutput(output string) (err error) {
	defer func() { err = invalidArgument(err) }()
	if output != "" && output != outputSummary && output != outputFull {
		return fmt.Errorf("invalid output %q: must be %q or %q", output, outputSummary, outputFull)
	}
	return nil
}

// validateDescribeArgs checks the k8s_describe arguments.
func validateDescribeArgs(a describeArgs) error {
	if err := validateObjectArgs(a.Kind, a.Name, a.Namespace); err != nil {
		return err
	}
	if err := validateDescribeOutput(a.Output); err != nil {
		return err
	}
	if a.NodePods < noNodePodsLimit {
		return invalidArgument(fmt.Errorf("argument %q must be %d or greater, got %d", "node_pods", noNodePodsLimit, a.NodePods))
	}
	return nil
}

const (
	targetPods  = "pods"
	targetNodes = "nodes"
)

// parseSince parses a Go duration or an RFC 3339 timestamp.
//
// Returns: exactly one of (*time.Duration, *time.Time) non-nil.
// Errors:  value matches neither form, or a duration is not positive.
func parseSince(value string) (*time.Duration, *time.Time, error) {
	if d, err := time.ParseDuration(value); err == nil {
		if d <= 0 {
			return nil, nil, fmt.Errorf("invalid since %q: duration must be positive", value)
		}
		return &d, nil, nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return nil, &t, nil
	}
	return nil, nil, fmt.Errorf("invalid since %q: use a duration such as 90s or 5m, or an RFC 3339 timestamp", value)
}

// validateObjectArgs applies the rules shared by k8s_describe and
// k8s_rollout_status: kind and name are required, namespace is optional.
func validateObjectArgs(kind, name, namespace string) (err error) {
	defer func() { err = invalidArgument(err) }()
	if err := requireArg("kind", kind); err != nil {
		return err
	}
	if err := validateName("name", name); err != nil {
		return err
	}
	return validateOptionalName("namespace", namespace)
}

// validateLogsArgs applies the argument rules of k8s_get_logs: exactly one of
// pod, workload and label_selector selects the targets; max_line_bytes may be
// -1 (no limit) but not lower.
func validateLogsArgs(a logsArgs) (err error) {
	defer func() { err = invalidArgument(err) }()
	selected := 0
	for _, v := range []string{a.Pod, a.Workload, a.LabelSelector} {
		if v != "" {
			selected++
		}
	}
	if selected != 1 {
		return errors.New("exactly one of \"pod\", \"workload\" and \"label_selector\" is required")
	}
	if a.Pod != "" {
		if err := validateName("pod", a.Pod); err != nil {
			return err
		}
	}
	if a.Workload != "" {
		if kind, name, ok := strings.Cut(a.Workload, "/"); !ok || kind == "" || validateName("workload", name) != nil {
			return fmt.Errorf("invalid workload %q: use kind/name, e.g. deployment/web", a.Workload)
		}
	}
	if a.LabelSelector != "" {
		if err := validateSelector(selectorLabel, a.LabelSelector); err != nil {
			return err
		}
	}
	if err := validateOptionalName("namespace", a.Namespace); err != nil {
		return err
	}
	if err := validateOptionalName("container", a.Container); err != nil {
		return err
	}
	if a.AllContainers && a.Container != "" {
		return errors.New("arguments \"all_containers\" and \"container\" are mutually exclusive")
	}
	if a.TailLines < 0 {
		return fmt.Errorf("argument %q must not be negative, got %d", "tail_lines", a.TailLines)
	}
	if a.MaxLineBytes < noLineLimit {
		return fmt.Errorf("argument %q must be %d or greater, got %d", "max_line_bytes", noLineLimit, a.MaxLineBytes)
	}
	if a.MaxPods < 0 || a.MaxPods > maxLogPods {
		return fmt.Errorf("argument %q must be between 0 and %d, got %d", "max_pods", maxLogPods, a.MaxPods)
	}
	if a.Grep != "" {
		if _, err := compileGrep(a.Grep, a.IgnoreCase); err != nil {
			return err
		}
	}
	return nil
}

// validateEventsArgs applies the argument rules of k8s_get_events.
func validateEventsArgs(a eventsArgs) (err error) {
	defer func() { err = invalidArgument(err) }()
	if err := validateOptionalName("namespace", a.Namespace); err != nil {
		return err
	}
	if (a.ObjectKind == "") != (a.ObjectName == "") {
		return errors.New("arguments \"object_kind\" and \"object_name\" must be given together")
	}
	if a.Limit < 0 {
		return fmt.Errorf("argument %q must not be negative, got %d", "limit", a.Limit)
	}
	if a.GroupBy != "" && a.GroupBy != groupByNone && a.GroupBy != groupByMessage {
		return fmt.Errorf("invalid group_by %q: must be %q or %q", a.GroupBy, groupByNone, groupByMessage)
	}
	return validateOptionalName("object_name", a.ObjectName)
}

// validateTopArgs applies the argument rules of k8s_top.
func validateTopArgs(a topArgs) (err error) {
	defer func() { err = invalidArgument(err) }()
	if a.Target != targetPods && a.Target != targetNodes {
		return fmt.Errorf("invalid target %q: must be %q or %q", a.Target, targetPods, targetNodes)
	}
	if err := validateOptionalName("namespace", a.Namespace); err != nil {
		return err
	}
	switch a.SortBy {
	case "", sortByCPU, sortByMemory, sortByName:
	case sortByPressure:
		if a.Target != targetNodes {
			return fmt.Errorf("sort_by %q applies to target %q only", sortByPressure, targetNodes)
		}
	default:
		return fmt.Errorf("invalid sort_by %q: must be %q, %q, %q or %q", a.SortBy, sortByCPU, sortByMemory, sortByPressure, sortByName)
	}
	if a.Limit < noTopLimit {
		return fmt.Errorf("argument %q must be %d or greater, got %d", "limit", noTopLimit, a.Limit)
	}
	return validateSelector(selectorLabel, a.LabelSelector)
}
