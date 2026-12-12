package k8s

import (
	"fmt"
	"strings"
)

// Verbosity selects how much detail a tool returns.
//
//	minimal  identifying data only (TSV: [NAMESPACE,] NAME; YAML: apiVersion,
//	         kind, metadata.name, metadata.namespace)
//	standard kubectl-default-like columns (TSV: Table columns with Priority 0)
//	         / object without metadata.managedFields and without the
//	         last-applied-configuration annotation
//	full     everything (TSV: all Table columns, like kubectl -o wide)
//	         / complete object including managedFields
type Verbosity string

const (
	VerbosityMinimal  Verbosity = "minimal"
	VerbosityStandard Verbosity = "standard"
	VerbosityFull     Verbosity = "full"
)

// validVerbosities lists the accepted values in ascending detail order. It is
// the single source for ParseVerbosity and its error text; the verbosity
// property description of every tool is checked against it by test.
var validVerbosities = []Verbosity{VerbosityMinimal, VerbosityStandard, VerbosityFull}

// ParseVerbosity converts a tool argument to a Verbosity.
//
// The value must match exactly: no trimming, no case folding.
//
// Raises:
//
//	ErrInvalidVerbosity: s is empty or not one of minimal|standard|full; the
//	  message lists the valid values
func ParseVerbosity(s string) (Verbosity, error) {
	for _, v := range validVerbosities {
		if Verbosity(s) == v {
			return v, nil
		}
	}
	names := make([]string, len(validVerbosities))
	for i, v := range validVerbosities {
		names[i] = string(v)
	}
	return "", fmt.Errorf("%w: %q; valid values: %s", ErrInvalidVerbosity, s, strings.Join(names, ", "))
}
