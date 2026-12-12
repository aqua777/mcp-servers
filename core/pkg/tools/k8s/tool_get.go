package k8s

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
)

// GetInput is the input of the get tool.
type GetInput struct {
	Verbosity string `json:"verbosity" jsonschema:"Output detail: minimal, standard or full"`
	Resource  string `json:"resource" jsonschema:"Resource: plural, singular, kind, short name, or name.version.group"`
	// Name addresses one object (YAML output). Empty means list (TSV output).
	Name string `json:"name,omitempty" jsonschema:"Object name; omit to list"`
	// Namespace: see ValidateScope. Empty means not set.
	Namespace     string `json:"namespace,omitempty" jsonschema:"Namespace (required for namespaced resources unless allNamespaces is set; must be empty for cluster-scoped)"`
	AllNamespaces bool   `json:"allNamespaces,omitempty" jsonschema:"List across all namespaces (list only, namespaced resources)"`
	// LabelSelector and FieldSelector are passed to the API server verbatim
	// and are valid for lists only. Empty means no selector.
	LabelSelector string `json:"labelSelector,omitempty" jsonschema:"Label selector, e.g. app=web,tier!=db (list only)"`
	FieldSelector string `json:"fieldSelector,omitempty" jsonschema:"Field selector, e.g. status.phase=Running (list only)"`
	// Limit caps rows (list only). 0 means no caller limit; MaxListRows
	// always applies.
	Limit int64 `json:"limit,omitempty" jsonschema:"Max rows (list only), at most 1000; omit for no caller limit"`
}

// handleGet returns objects like kubectl get.
//
// Single object (Name set): Dynamic().Resource(gvr)[.Namespace(ns)].Get, then
// FormatObject at the requested verbosity (YAML).
//
// List (Name empty): Tables().List, then TableToTSV (includeNamespace =
// AllNamespaces). minimal uses only row metadata; standard uses Priority 0
// columns; full uses all columns. If the Table has more than MaxListRows rows
// or a Continue token, rows are cut to MaxListRows and a "# warning:
// truncated" block states how many rows were returned and that more exist.
// Secret list Tables expose counts/types only, never values.
//
// Raises:
//
//	ErrInvalidVerbosity: bad verbosity
//	ErrInvalidArgument: Resource empty; selectors with Name; Limit < 0 or > MaxListRows; Limit or AllNamespaces with Name
//	ErrUnknownResource / ErrAmbiguousResource: from ResolveResource
//	ErrScope: from ValidateScope
//	ErrTableUnsupported: list response is not a Table
//	error: API errors (NotFound for a named object, Forbidden, ...) wrapped
func (s *server) handleGet(ctx context.Context, _ *mcp.CallToolRequest, in GetInput) (*mcp.CallToolResult, any, error) {
	v, err := ParseVerbosity(in.Verbosity)
	if err != nil {
		return nil, nil, err
	}
	if err := validateGetInput(in); err != nil {
		return nil, nil, err
	}
	res, err := ResolveResource(s.cluster.Discovery(), in.Resource)
	if err != nil {
		return nil, nil, err
	}
	ns, err := ValidateScope(res, in.Namespace, in.AllNamespaces, in.Name != "")
	if err != nil {
		return nil, nil, err
	}
	if in.Name != "" {
		return s.getObject(ctx, res, ns, in.Name, v)
	}
	return s.getList(ctx, res, ns, in, v)
}

// validateGetInput rejects argument combinations that are invalid regardless
// of the resource.
func validateGetInput(in GetInput) error {
	if in.Limit < 0 || in.Limit > MaxListRows {
		return fmt.Errorf("%w: limit %d must be between 0 and %d", ErrInvalidArgument, in.Limit, MaxListRows)
	}
	if in.Name == "" {
		return nil
	}
	if in.Limit != 0 {
		return fmt.Errorf("%w: limit applies to lists only; omit name", ErrInvalidArgument)
	}
	if in.LabelSelector != "" || in.FieldSelector != "" {
		return fmt.Errorf("%w: labelSelector and fieldSelector apply to lists only; omit name", ErrInvalidArgument)
	}
	if in.AllNamespaces {
		return fmt.Errorf("%w: allNamespaces applies to lists only; omit name", ErrInvalidArgument)
	}
	return nil
}

// resourceClient returns the dynamic client for res, scoped to namespace when
// the resource is namespaced.
func resourceClient(dyn dynamic.Interface, res Resource, namespace string) dynamic.ResourceInterface {
	if res.Namespaced {
		return dyn.Resource(res.GVR).Namespace(namespace)
	}
	return dyn.Resource(res.GVR)
}

// fetchObject reads one object through the dynamic client.
func fetchObject(ctx context.Context, dyn dynamic.Interface, res Resource, namespace, name string) (*unstructured.Unstructured, error) {
	obj, err := resourceClient(dyn, res, namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("getting %s %q: %w", res.GVR.Resource, name, err)
	}
	return obj, nil
}

// getObject fetches one object and renders it as redacted YAML.
func (s *server) getObject(ctx context.Context, res Resource, namespace, name string, v Verbosity) (*mcp.CallToolResult, any, error) {
	obj, err := fetchObject(ctx, s.cluster.Dynamic(), res, namespace, name)
	if err != nil {
		return nil, nil, err
	}
	out, err := FormatObject(obj, v)
	if err != nil {
		return nil, nil, err
	}
	return textResult(out), nil, nil
}

// getList fetches the Table of a collection and renders it as TSV.
func (s *server) getList(ctx context.Context, res Resource, namespace string, in GetInput, v Verbosity) (*mcp.CallToolResult, any, error) {
	opts := metav1.ListOptions{LabelSelector: in.LabelSelector, FieldSelector: in.FieldSelector, Limit: in.Limit}
	table, err := s.cluster.Tables().List(ctx, res.GVR, namespace, opts)
	if err != nil {
		return nil, nil, err
	}
	if v == VerbosityStandard {
		if table, err = CollapseEventTable(table); err != nil {
			return nil, nil, err
		}
	}
	var warnings []string
	if w := truncateTable(table); w != "" {
		warnings = append(warnings, w)
	}
	tsv, err := TableToTSV(table, v, in.AllNamespaces)
	if err != nil {
		return nil, nil, err
	}
	out, err := tsv.Render()
	if err != nil {
		return nil, nil, err
	}
	return textResult(out, warnings...), nil, nil
}

// truncateTable cuts the Table rows to MaxListRows in place and returns the
// warning text when rows were cut or the server reports more rows
// (Continue); it returns "" otherwise.
func truncateTable(table *metav1.Table) string {
	cut := len(table.Rows) > MaxListRows
	if cut {
		table.Rows = table.Rows[:MaxListRows]
	}
	if !cut && table.Continue == "" {
		return ""
	}
	return fmt.Sprintf("truncated: returned %d rows; more rows exist; narrow with namespace, labelSelector or fieldSelector, or lower limit", len(table.Rows))
}
