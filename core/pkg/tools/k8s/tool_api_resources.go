package k8s

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
)

// APIResourcesInput is the input of the api_resources tool.
type APIResourcesInput struct {
	Verbosity string `json:"verbosity" jsonschema:"Output detail: minimal, standard or full"`
	// APIGroup filters by exact API group name (e.g. "apps"). Empty means no
	// group filter; the core group therefore cannot be selected by this filter.
	APIGroup string `json:"apiGroup,omitempty" jsonschema:"Only resources in this API group (e.g. apps); omit for all groups, including core (the core group cannot be selected)"`
	// Namespaced filters by scope; nil means no filter.
	Namespaced *bool `json:"namespaced,omitempty" jsonschema:"true: namespaced only; false: cluster-scoped only; omit for both"`
	// Verbs keeps resources supporting ALL listed verbs; empty means no filter.
	Verbs []string `json:"verbs,omitempty" jsonschema:"Only resources supporting all of these verbs (e.g. list, delete); entries must not be empty"`
}

// apiResourceRow describes one discovered resource.
type apiResourceRow struct {
	group        string
	groupVersion string
	resource     metav1.APIResource
}

// handleAPIResources lists API resources (kubectl api-resources) using
// Discovery().ServerPreferredResources(); subresources (names containing "/")
// are excluded. Rows are sorted by APIGROUP then NAME. TSV columns:
//
//	minimal:  NAME
//	standard: NAME, SHORTNAMES, APIVERSION, NAMESPACED, KIND
//	full:     NAME, SHORTNAMES, APIVERSION, NAMESPACED, KIND, VERBS, CATEGORIES
//
// SHORTNAMES, VERBS and CATEGORIES are comma-joined. Partial discovery
// failure (discovery.ErrGroupDiscoveryFailed) returns the rows from healthy
// groups plus a warning block naming the failed group/versions. When apiGroup
// is set and no row is left, a second warning block (apiGroupEmptyWarning)
// follows the discovery one.
//
// Raises:
//
//	ErrInvalidVerbosity: bad verbosity
//	ErrInvalidArgument: a Verbs entry is empty
//	error: discovery failed with no usable result (wrapped)
func (s *server) handleAPIResources(_ context.Context, _ *mcp.CallToolRequest, in APIResourcesInput) (*mcp.CallToolResult, any, error) {
	v, err := ParseVerbosity(in.Verbosity)
	if err != nil {
		return nil, nil, err
	}
	if err := validateVerbs(in.Verbs); err != nil {
		return nil, nil, err
	}
	lists, err := s.cluster.Discovery().ServerPreferredResources()
	var warnings []string
	if err != nil {
		if !discovery.IsGroupDiscoveryFailedError(err) || len(lists) == 0 {
			return nil, nil, fmt.Errorf("listing API resources: %w", err)
		}
		warnings = append(warnings, discoveryWarning(err))
	}
	rows := apiResourceRows(lists)
	rows = filterAPIResources(rows, in)
	if w := apiGroupEmptyWarning(in.APIGroup, len(rows)); w != "" {
		warnings = append(warnings, w)
	}
	out, err := apiResourcesTSV(rows, v).Render()
	if err != nil {
		return nil, nil, err
	}
	return textResult(out, warnings...), nil, nil
}

// validateVerbs rejects empty verb entries.
func validateVerbs(verbs []string) error {
	for i, verb := range verbs {
		if verb == "" {
			return fmt.Errorf("%w: verbs[%d] is empty", ErrInvalidArgument, i)
		}
	}
	return nil
}

// apiGroupEmptyWarning returns the warning for a call whose apiGroup filter
// left no row (matched is the row count after all filters), or "" when
// apiGroup is empty or matched > 0. For the core group it also explains that
// the group cannot be selected and that omitting apiGroup lists it.
func apiGroupEmptyWarning(apiGroup string, matched int) string {
	if apiGroup == "" || matched > 0 {
		return ""
	}
	msg := fmt.Sprintf("no resource matched apiGroup %q", apiGroup)
	if apiGroup == "core" {
		msg += ": the core group cannot be selected by apiGroup; omit apiGroup to list it"
	}
	return msg
}

// discoveryWarning describes the failed group/versions of a partial discovery
// error, sorted for stable output.
func discoveryWarning(err error) string {
	var gdf *discovery.ErrGroupDiscoveryFailed
	if !errors.As(err, &gdf) {
		return err.Error()
	}
	failed := make([]string, 0, len(gdf.Groups))
	for gv, gerr := range gdf.Groups {
		failed = append(failed, fmt.Sprintf("%s: %v", gv, gerr))
	}
	sort.Strings(failed)
	return "discovery failed for some groups: " + strings.Join(failed, "; ")
}

// apiResourceRows flattens resource lists into rows, dropping subresources
// and sorting by group then name.
func apiResourceRows(lists []*metav1.APIResourceList) []apiResourceRow {
	var rows []apiResourceRow
	for _, list := range lists {
		if list == nil {
			continue
		}
		gv, perr := schema.ParseGroupVersion(list.GroupVersion)
		if perr != nil {
			continue
		}
		for _, r := range list.APIResources {
			if strings.Contains(r.Name, "/") {
				continue
			}
			rows = append(rows, apiResourceRow{group: gv.Group, groupVersion: list.GroupVersion, resource: r})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].group != rows[j].group {
			return rows[i].group < rows[j].group
		}
		return rows[i].resource.Name < rows[j].resource.Name
	})
	return rows
}

// filterAPIResources applies the apiGroup, namespaced and verbs filters.
func filterAPIResources(rows []apiResourceRow, in APIResourcesInput) []apiResourceRow {
	var kept []apiResourceRow
	for _, r := range rows {
		if in.APIGroup != "" && r.group != in.APIGroup {
			continue
		}
		if in.Namespaced != nil && r.resource.Namespaced != *in.Namespaced {
			continue
		}
		if !supportsAllVerbs(r.resource.Verbs, in.Verbs) {
			continue
		}
		kept = append(kept, r)
	}
	return kept
}

// supportsAllVerbs reports whether have contains every verb in want.
func supportsAllVerbs(have, want []string) bool {
	set := make(map[string]struct{}, len(have))
	for _, h := range have {
		set[h] = struct{}{}
	}
	for _, w := range want {
		if _, ok := set[w]; !ok {
			return false
		}
	}
	return true
}

// apiResourcesTSV builds the TSV with the columns for verbosity v.
func apiResourcesTSV(rows []apiResourceRow, v Verbosity) TSV {
	t := TSV{Columns: apiResourcesHeader(v), Rows: make([][]string, 0, len(rows))}
	for _, r := range rows {
		t.Rows = append(t.Rows, r.cells(v))
	}
	return t
}

// apiResourcesHeader returns the TSV columns for verbosity v.
func apiResourcesHeader(v Verbosity) []string {
	switch v {
	case VerbosityMinimal:
		return []string{"NAME"}
	case VerbosityStandard:
		return []string{"NAME", "SHORTNAMES", "APIVERSION", "NAMESPACED", "KIND"}
	default:
		return []string{"NAME", "SHORTNAMES", "APIVERSION", "NAMESPACED", "KIND", "VERBS", "CATEGORIES"}
	}
}

// cells returns the TSV cells of the row for verbosity v, matching
// apiResourcesHeader.
func (r apiResourceRow) cells(v Verbosity) []string {
	res := r.resource
	if v == VerbosityMinimal {
		return []string{res.Name}
	}
	cells := []string{
		res.Name,
		strings.Join(res.ShortNames, ","),
		r.groupVersion,
		strconv.FormatBool(res.Namespaced),
		res.Kind,
	}
	if v == VerbosityFull {
		cells = append(cells, strings.Join(res.Verbs, ","), strings.Join(res.Categories, ","))
	}
	return cells
}
