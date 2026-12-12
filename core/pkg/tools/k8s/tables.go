package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
)

// tableAccept requests the server-side Table representation.
const tableAccept = "application/json;as=Table;g=meta.k8s.io;v=v1"

// restTableClient is the REST-backed TableClient.
type restTableClient struct{ client rest.Interface }

// newTableClient builds a TableClient from a REST config. The config is
// copied; the caller's value is not modified.
func newTableClient(cfg *rest.Config) (TableClient, error) {
	c := rest.CopyConfig(cfg)
	c.NegotiatedSerializer = scheme.Codecs.WithoutConversion()
	client, err := rest.UnversionedRESTClientFor(c)
	if err != nil {
		return nil, fmt.Errorf("building table client: %w", err)
	}
	return &restTableClient{client: client}, nil
}

// List implements TableClient. Only the selectors and the limit of opts are
// forwarded; includeObject=Metadata is always requested so rows carry
// PartialObjectMetadata.
func (c *restTableClient) List(ctx context.Context, gvr schema.GroupVersionResource, namespace string, opts metav1.ListOptions) (*metav1.Table, error) {
	req := c.client.Get().
		AbsPath(apiPrefix(gvr.GroupVersion())...).
		Resource(gvr.Resource).
		SetHeader("Accept", tableAccept).
		Param("includeObject", string(metav1.IncludeMetadata))
	if namespace != "" {
		req = req.Namespace(namespace)
	}
	if opts.LabelSelector != "" {
		req = req.Param("labelSelector", opts.LabelSelector)
	}
	if opts.FieldSelector != "" {
		req = req.Param("fieldSelector", opts.FieldSelector)
	}
	if opts.Limit > 0 {
		req = req.Param("limit", strconv.FormatInt(opts.Limit, 10))
	}
	body, err := req.DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", gvr.String(), err)
	}
	return decodeTable(body)
}

// apiPrefix returns the absolute path segments of a group/version: "api/v1"
// for the core group, "apis/<group>/<version>" otherwise.
func apiPrefix(gv schema.GroupVersion) []string {
	if gv.Group == "" {
		return []string{"api", gv.Version}
	}
	return []string{"apis", gv.Group, gv.Version}
}

// decodeTable parses a response body as a Table.
//
// Raises:
//
//	ErrTableUnsupported: the body is not JSON or its kind is not "Table"
func decodeTable(body []byte) (*metav1.Table, error) {
	var table metav1.Table
	if err := json.Unmarshal(body, &table); err != nil {
		return nil, fmt.Errorf("%w: undecodable response: %w", ErrTableUnsupported, err)
	}
	if table.Kind != "Table" {
		return nil, fmt.Errorf("%w: got kind %q", ErrTableUnsupported, table.Kind)
	}
	return &table, nil
}
