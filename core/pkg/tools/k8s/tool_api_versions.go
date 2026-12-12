package k8s

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// coreGroupVersion is the legacy core group-version, listed first.
const coreGroupVersion = "v1"

// APIVersionsInput is the input of the api_versions tool.
type APIVersionsInput struct {
	// Verbosity: minimal | standard | full. Required.
	Verbosity string `json:"verbosity" jsonschema:"Output detail: minimal, standard or full"`
}

// groupVersionRow describes one served group/version.
type groupVersionRow struct {
	groupVersion string
	group        string
	version      string
	preferred    bool
}

// handleAPIVersions lists the group/versions served by the cluster
// (kubectl api-versions). Output is TSV sorted ascending ("v1" first, then
// lexicographic):
//
//	minimal:  GROUPVERSION
//	standard: GROUPVERSION, PREFERRED   (true when it is the group's preferred version)
//	full:     GROUPVERSION, GROUP, VERSION, PREFERRED
//
// It uses Discovery().ServerGroups() only (no per-group calls), so aggregated
// API failures cannot affect it.
//
// Raises:
//
//	ErrInvalidVerbosity: bad verbosity
//	error: discovery call failed (wrapped)
func (s *server) handleAPIVersions(_ context.Context, _ *mcp.CallToolRequest, in APIVersionsInput) (*mcp.CallToolResult, any, error) {
	v, err := ParseVerbosity(in.Verbosity)
	if err != nil {
		return nil, nil, err
	}
	groups, err := s.cluster.Discovery().ServerGroups()
	if err != nil {
		return nil, nil, fmt.Errorf("listing API groups: %w", err)
	}
	out, err := groupVersionTSV(groupVersionRows(groups), v).Render()
	if err != nil {
		return nil, nil, err
	}
	return textResult(out), nil, nil
}

// groupVersionRows flattens a group list into rows sorted with the core
// "v1" first, then lexicographically by group/version.
func groupVersionRows(list *metav1.APIGroupList) []groupVersionRow {
	var rows []groupVersionRow
	for _, g := range list.Groups {
		for _, gv := range g.Versions {
			rows = append(rows, groupVersionRow{
				groupVersion: gv.GroupVersion,
				group:        g.Name,
				version:      gv.Version,
				preferred:    gv.GroupVersion == g.PreferredVersion.GroupVersion,
			})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i].groupVersion, rows[j].groupVersion
		if (a == coreGroupVersion) != (b == coreGroupVersion) {
			return a == coreGroupVersion
		}
		return a < b
	})
	return rows
}

// groupVersionHeader returns the TSV columns for verbosity v.
func groupVersionHeader(v Verbosity) []string {
	switch v {
	case VerbosityMinimal:
		return []string{"GROUPVERSION"}
	case VerbosityStandard:
		return []string{"GROUPVERSION", "PREFERRED"}
	default:
		return []string{"GROUPVERSION", "GROUP", "VERSION", "PREFERRED"}
	}
}

// cells returns the TSV cells of the row for verbosity v, matching
// groupVersionHeader.
func (r groupVersionRow) cells(v Verbosity) []string {
	preferred := strconv.FormatBool(r.preferred)
	switch v {
	case VerbosityMinimal:
		return []string{r.groupVersion}
	case VerbosityStandard:
		return []string{r.groupVersion, preferred}
	default:
		return []string{r.groupVersion, r.group, r.version, preferred}
	}
}

// groupVersionTSV builds the TSV with the columns for verbosity v.
func groupVersionTSV(rows []groupVersionRow, v Verbosity) TSV {
	t := TSV{Columns: groupVersionHeader(v), Rows: make([][]string, 0, len(rows))}
	for _, r := range rows {
		t.Rows = append(t.Rows, r.cells(v))
	}
	return t
}
