package k8s

import (
	"fmt"
	"time"
)

const (
	formatText = "text"
	formatJSON = "json"

	defaultRequestTimeout  = 30 * time.Second
	defaultTailLines       = int64(200)
	defaultMaxLogBytes     = 262144
	defaultMaxOutputBytes  = 262144
	allowedContextsField   = "AllowedContexts"
	allowedNamespacesField = "AllowedNamespaces"
)

// isValidFormat reports whether v is an accepted explicit output format.
func isValidFormat(v string) bool {
	return v == formatText || v == formatJSON
}

// defaultFormat resolves the server-wide default format: AIMode forces JSON,
// otherwise OutputFormat, otherwise text.
func defaultFormat(opts Options) string {
	if opts.AIMode {
		return formatJSON
	}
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
