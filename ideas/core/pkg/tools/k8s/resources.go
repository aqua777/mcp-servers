package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// tableAccept asks the API server for the server-side Table representation.
const tableAccept = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json;as=Table;v=v1beta1;g=meta.k8s.io,application/json"

// toAPIError converts a client error into an *APIError describing the failed
// request. Existing *APIError values pass through unchanged.
func toAPIError(ci ContextInfo, err error, verb, resource, namespace string) error {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return err
	}
	out := &APIError{Verb: verb, Resource: resource, Namespace: namespace, Context: ci.Name}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		st := status.Status()
		out.Reason, out.Message = string(st.Reason), st.Message
		return out
	}
	out.Message, out.Server = err.Error(), ci.Server
	out.Reason = "Unreachable"
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		out.Reason = "Timeout"
	}
	return out
}

// toObjectError is toAPIError for a request that names one object. A NotFound
// whose message does not mention the object is rewritten so it does, and one
// that does not mention the namespace gets it appended.
func toObjectError(ci ContextInfo, err error, verb, resource, namespace, name string) error {
	out := toAPIError(ci, err, verb, resource, namespace)
	var apiErr *APIError
	if name == "" || !errors.As(out, &apiErr) || apiErr.Reason != "NotFound" {
		return out
	}
	fixed := *apiErr
	if !strings.Contains(fixed.Message, name) {
		fixed.Message = fmt.Sprintf("%s %q not found", resource, name)
	}
	if inNamespace := fmt.Sprintf("namespace %q", namespace); namespace != "" && !strings.Contains(fixed.Message, inNamespace) {
		fixed.Message += " in " + inNamespace
	}
	return &fixed
}

// resolveNamespace returns the namespace a request targets: "" for
// cluster-scoped kinds and all-namespace requests, else the requested
// namespace or defaultNS.
// Errors: namespace combined with all_namespaces; a name combined with all_namespaces.
func resolveNamespace(req GetRequest, defaultNS string) (string, error) {
	if req.Namespace != "" && req.AllNamespaces {
		return "", errors.New("arguments \"namespace\" and \"all_namespaces\" are mutually exclusive")
	}
	if req.AllNamespaces && req.Name != "" {
		return "", errors.New("argument \"name\" cannot be combined with \"all_namespaces\"")
	}
	switch {
	case !req.Resource.Namespaced || req.AllNamespaces:
		return "", nil
	case req.Namespace != "":
		return req.Namespace, nil
	}
	return defaultNS, nil
}

// isNamespacesKind reports whether r is core/v1 namespaces.
func isNamespacesKind(r APIResource) bool {
	return r.Group == "" && r.Name == "namespaces"
}

// authorizeRequest applies the secret refusal, then resolves the target
// namespace and applies the namespace scoping rules. It never touches the network.
func (c *kubeCluster) authorizeRequest(req GetRequest) (string, error) {
	if isSecretResource(req.Resource) {
		return "", ErrSecretsRefused
	}
	return c.authorizeScope(req)
}

// authorizeScope resolves the target namespace of req and applies the namespace
// scoping rules. Only Resource.Namespaced and the namespace fields matter to
// tools that do not read a resolved kind.
func (c *kubeCluster) authorizeScope(req GetRequest) (string, error) {
	ns, err := resolveNamespace(req, c.Current().Namespace)
	if err != nil {
		return "", err
	}
	res := req.Resource
	if err := checkNamespaceScope(c.opts.AllowedNamespaces, ns, req.AllNamespaces, !res.Namespaced, isNamespacesKind(res)); err != nil {
		return "", err
	}
	return ns, nil
}

// resourcePath builds the absolute API path of a resource collection or object.
func resourcePath(r APIResource, namespace, name string) string {
	path := "/api/" + r.Version
	if r.Group != "" {
		path = "/apis/" + url.PathEscape(r.Group) + "/" + r.Version
	}
	if namespace != "" {
		path += "/namespaces/" + url.PathEscape(namespace)
	}
	path += "/" + r.Name
	if name != "" {
		path += "/" + url.PathEscape(name)
	}
	return path
}

// gvr returns the GroupVersionResource of r.
func gvr(r APIResource) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: r.Group, Version: r.Version, Resource: r.Name}
}

// Table fetches one object or a list in server-side Table form.
func (c *kubeCluster) Table(ctx context.Context, req GetRequest) (*Table, error) {
	ns, err := c.authorizeRequest(req)
	if err != nil {
		return nil, err
	}
	cs := c.current()
	r := cs.typed.CoreV1().RESTClient().Get().AbsPath(resourcePath(req.Resource, ns, req.Name)).
		SetHeader("Accept", tableAccept)
	for key, value := range tableParams(req) {
		r = r.Param(key, value)
	}
	raw, err := r.Do(ctx).Raw()
	if err != nil {
		return nil, toObjectError(cs.info, err, getVerb(req), req.Resource.Name, ns, req.Name)
	}
	var mt metav1.Table
	if err := json.Unmarshal(raw, &mt); err != nil {
		return nil, fmt.Errorf("decoding table response: %w", err)
	}
	table := convertTable(&mt)
	if isNamespacesKind(req.Resource) {
		table.Rows = filterRowsByName(table.Rows, c.opts.AllowedNamespaces)
	}
	return table, nil
}

// getVerb names the API verb used by req for error reporting.
func getVerb(req GetRequest) string {
	if req.Name == "" {
		return "list"
	}
	return "get"
}

// tableParams returns the query parameters for a Table request.
func tableParams(req GetRequest) map[string]string {
	params := map[string]string{}
	if req.Name != "" {
		return params
	}
	if req.LabelSelector != "" {
		params["labelSelector"] = req.LabelSelector
	}
	if req.FieldSelector != "" {
		params["fieldSelector"] = req.FieldSelector
	}
	if req.Limit > 0 {
		params["limit"] = strconv.FormatInt(req.Limit, 10)
	}
	if req.Continue != "" {
		params["continue"] = req.Continue
	}
	return params
}

// convertTable converts the wire Table into the package Table.
func convertTable(mt *metav1.Table) *Table {
	t := &Table{Continue: mt.Continue, RemainingItem: mt.RemainingItemCount}
	for _, col := range mt.ColumnDefinitions {
		t.Columns = append(t.Columns, TableColumn{Name: col.Name, Type: col.Type, Priority: col.Priority})
	}
	for _, row := range mt.Rows {
		t.Rows = append(t.Rows, convertRow(row))
	}
	return t
}

// convertRow converts one wire row, reading identity from its metadata.
func convertRow(row metav1.TableRow) TableRow {
	out := TableRow{Cells: row.Cells}
	if len(row.Object.Raw) == 0 {
		return out
	}
	var meta metav1.PartialObjectMetadata
	if err := json.Unmarshal(row.Object.Raw, &meta); err != nil {
		return out
	}
	out.Namespace, out.Name, out.UID = meta.Namespace, meta.Name, string(meta.UID)
	for _, o := range meta.OwnerReferences {
		out.Owners = append(out.Owners, OwnerRef{Kind: o.Kind, Name: o.Name, UID: string(o.UID)})
	}
	return out
}

// filterRowsByName keeps rows whose Name is in allowed (empty = keep all).
func filterRowsByName(rows []TableRow, allowed []string) []TableRow {
	if len(allowed) == 0 {
		return rows
	}
	var out []TableRow
	for _, row := range rows {
		if slices.Contains(allowed, row.Name) {
			out = append(out, row)
		}
	}
	return out
}

// Object fetches one object with managedFields and last-applied-configuration
// stripped.
func (c *kubeCluster) Object(ctx context.Context, req GetRequest) (*unstructured.Unstructured, error) {
	if req.Name == "" {
		return nil, errors.New("argument \"name\" is required to fetch a single object")
	}
	ns, err := c.authorizeRequest(req)
	if err != nil {
		return nil, err
	}
	cs := c.current()
	ri := cs.dynamic.Resource(gvr(req.Resource))
	var obj *unstructured.Unstructured
	if ns != "" {
		obj, err = ri.Namespace(ns).Get(ctx, req.Name, metav1.GetOptions{})
	} else {
		obj, err = ri.Get(ctx, req.Name, metav1.GetOptions{})
	}
	if err != nil {
		return nil, toObjectError(cs.info, err, "get", req.Resource.Name, ns, req.Name)
	}
	return cleanObject(obj), nil
}

// ObjectList fetches a list with each item cleaned like Object. Selectors,
// limit and continue are honoured; the continue token is returned. For
// namespaces, items outside AllowedNamespaces are dropped.
func (c *kubeCluster) ObjectList(ctx context.Context, req GetRequest) (*unstructured.UnstructuredList, error) {
	ns, err := c.authorizeRequest(req)
	if err != nil {
		return nil, err
	}
	cs := c.current()
	ri := cs.dynamic.Resource(gvr(req.Resource))
	opts := metav1.ListOptions{
		LabelSelector: req.LabelSelector, FieldSelector: req.FieldSelector,
		Limit: req.Limit, Continue: req.Continue,
	}
	var list *unstructured.UnstructuredList
	if ns != "" {
		list, err = ri.Namespace(ns).List(ctx, opts)
	} else {
		list, err = ri.List(ctx, opts)
	}
	if err != nil {
		return nil, toAPIError(cs.info, err, "list", req.Resource.Name, ns)
	}
	items := make([]unstructured.Unstructured, 0, len(list.Items))
	for i := range list.Items {
		if isNamespacesKind(req.Resource) && len(c.opts.AllowedNamespaces) > 0 &&
			!slices.Contains(c.opts.AllowedNamespaces, list.Items[i].GetName()) {
			continue
		}
		items = append(items, *cleanObject(&list.Items[i]))
	}
	list.Items = items
	return list, nil
}

// getResourcesArgs are the k8s_get_resources tool arguments.
type getResourcesArgs struct {
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	Namespace     string `json:"namespace"`
	AllNamespaces bool   `json:"all_namespaces"`
	LabelSelector string `json:"label_selector"`
	FieldSelector string `json:"field_selector"`
	Limit         int64  `json:"limit"`
	Continue      string `json:"continue"`
	Output        string `json:"output"`
	Format        string `json:"format"`
	ProblemsOnly  bool   `json:"problems_only"`
}

// request builds the GetRequest (without Resource) from the arguments.
func (a getResourcesArgs) request() GetRequest {
	return GetRequest{
		Name: a.Name, Namespace: a.Namespace, AllNamespaces: a.AllNamespaces,
		LabelSelector: a.LabelSelector, FieldSelector: a.FieldSelector,
		Limit: a.Limit, Continue: a.Continue,
	}
}

func (ks *k8sServer) handleGetResources(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args getResourcesArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	greq := args.request()
	if err := validateGetArgs(args.Kind, greq, args.Output, args.ProblemsOnly); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	format, err := ks.fmt.resolveFormat(args.Format)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	greq.Resource, err = ks.cluster.ResolveKind(ctx, args.Kind)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	ns, err := resolveNamespace(greq, cur.Namespace)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	var text string
	var data any
	if args.ProblemsOnly {
		if err := requirePodsKind(greq.Resource); err != nil {
			return ks.fmt.fail(cur, err), nil
		}
		text, data, err = ks.fetchProblems(ctx, args.Kind, greq, int(args.Limit), time.Now())
	} else {
		text, data, err = ks.fetch(ctx, greq, args.Output)
	}
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	res, err := ks.fmt.ok(format, cur, ns, text, data)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	return res, nil
}

// fetch reads the requested resources and returns the text rendering and the
// structured data for JSON output. The full-list path includes a continue token.
func (ks *k8sServer) fetch(ctx context.Context, req GetRequest, output string) (string, any, error) {
	if output == outputFull && req.Name == "" {
		list, err := ks.cluster.ObjectList(ctx, req)
		if err != nil {
			return "", nil, err
		}
		items := make([]any, len(list.Items))
		for i := range list.Items {
			items[i] = list.Items[i].Object
		}
		data := map[string]any{"items": items}
		if token := list.GetContinue(); token != "" {
			data["continue"] = token
		}
		text := toYAML(data)
		if token := list.GetContinue(); token != "" {
			text = "continue: " + token + "\n" + text
		}
		return text, data, nil
	}
	if output == outputFull {
		obj, err := ks.cluster.Object(ctx, req)
		if err != nil {
			return "", nil, err
		}
		return toYAML(obj.Object), obj.Object, nil
	}
	table, err := ks.cluster.Table(ctx, req)
	if err != nil {
		return "", nil, err
	}
	return renderTable(table, output == outputWide), table, nil
}
