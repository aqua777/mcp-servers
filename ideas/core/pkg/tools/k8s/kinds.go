package k8s

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
)

const (
	coreGroupAlias = "core"
	// metricsGroup is served by k8s_top, so it never takes part in kind
	// resolution (its "pods" would otherwise be ambiguous with core pods).
	metricsGroup = "metrics.k8s.io"
)

// discoveryCache memoizes the discovered resource kinds for one context.
// Partial results are returned but never cached, so a later call retries.
// A given partial-discovery failure is reported to callers of report once; the
// record is cleared when discovery succeeds completely.
type discoveryCache struct {
	client discovery.DiscoveryInterface

	mu        sync.Mutex
	resources []APIResource
	reported  string
}

// partialDiscoveryError lists the group versions whose discovery failed. It
// matches ErrPartialDiscovery.
type partialDiscoveryError struct {
	groupVersions []string
}

func (e *partialDiscoveryError) Error() string {
	return ErrPartialDiscovery.Error() + ": " + strings.Join(e.groupVersions, ", ")
}

// Is reports whether target is ErrPartialDiscovery.
func (e *partialDiscoveryError) Is(target error) bool { return target == ErrPartialDiscovery }

// warning is the one-line text shown to callers.
func (e *partialDiscoveryError) warning() string {
	return "discovery incomplete: " + strings.Join(e.groupVersions, ", ")
}

// partialWarning returns the one-line warning for err, or "" when err is not a
// partial-discovery error.
func partialWarning(err error) string {
	var pe *partialDiscoveryError
	if errors.As(err, &pe) {
		return pe.warning()
	}
	return ""
}

// report returns err unchanged unless it is a partial-discovery error already
// reported for the same group versions, in which case it returns nil.
func (d *discoveryCache) report(err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err == nil {
		d.reported = ""
		return nil
	}
	if !errors.Is(err, ErrPartialDiscovery) {
		return err
	}
	if d.reported == err.Error() {
		return nil
	}
	d.reported = err.Error()
	return err
}

// newDiscoveryCache returns an empty cache over client.
func newDiscoveryCache(client discovery.DiscoveryInterface) *discoveryCache {
	return &discoveryCache{client: client}
}

// get returns the cached resources, discovering them on first use. On partial
// discovery it returns the resources found together with an error wrapping
// ErrPartialDiscovery.
func (d *discoveryCache) get() ([]APIResource, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.resources != nil {
		return d.resources, nil
	}
	resources, err := fetchResources(d.client)
	if err != nil {
		return resources, err
	}
	d.resources = resources
	return resources, nil
}

// fetchResources discovers the preferred version of every resource.
func fetchResources(client discovery.DiscoveryInterface) ([]APIResource, error) {
	lists, err := discovery.ServerPreferredResources(client)
	resources := flattenResourceLists(lists)
	var failed *discovery.ErrGroupDiscoveryFailed
	if errors.As(err, &failed) {
		gvs := make([]string, 0, len(failed.Groups))
		for gv := range failed.Groups {
			gvs = append(gvs, gv.String())
		}
		sort.Strings(gvs)
		return resources, &partialDiscoveryError{groupVersions: gvs}
	}
	if err != nil {
		return nil, err
	}
	if resources == nil {
		resources = []APIResource{}
	}
	return resources, nil
}

// flattenResourceLists converts discovery lists into a sorted APIResource
// slice, skipping subresources.
func flattenResourceLists(lists []*metav1.APIResourceList) []APIResource {
	var out []APIResource
	for _, list := range lists {
		if list == nil {
			continue
		}
		gv, err := schema.ParseGroupVersion(list.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range list.APIResources {
			if strings.Contains(r.Name, "/") {
				continue
			}
			out = append(out, toAPIResource(gv, r))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// toAPIResource converts one discovery entry; entries that carry their own
// group/version override the list's.
func toAPIResource(gv schema.GroupVersion, r metav1.APIResource) APIResource {
	group, version := gv.Group, gv.Version
	if r.Group != "" {
		group = r.Group
	}
	if r.Version != "" {
		version = r.Version
	}
	return APIResource{
		Group: group, Version: version, Name: r.Name, Kind: r.Kind,
		ShortNames: r.ShortNames, Namespaced: r.Namespaced, Verbs: r.Verbs,
	}
}

// normalizeGroup maps the "core" alias to the empty core group name.
func normalizeGroup(group string) string {
	if group == coreGroupAlias {
		return ""
	}
	return group
}

// filterResources applies f to all.
func filterResources(all []APIResource, f APIResourceFilter) []APIResource {
	out := make([]APIResource, 0, len(all))
	for _, r := range all {
		if f.Group != "" && r.Group != normalizeGroup(f.Group) {
			continue
		}
		if f.Namespaced != nil && r.Namespaced != *f.Namespaced {
			continue
		}
		out = append(out, r)
	}
	return out
}

// isSecretKind reports whether kind names core/v1 secrets, so the request can
// be refused before any API call.
func isSecretKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "secret", "secrets":
		return true
	}
	return false
}

// resourceMatchesName reports whether r is called name (lower case) by its
// plural, kind or a short name.
func resourceMatchesName(r APIResource, name string) bool {
	return strings.ToLower(r.Name) == name || strings.ToLower(r.Kind) == name ||
		slices.ContainsFunc(r.ShortNames, func(s string) bool { return strings.ToLower(s) == name })
}

// splitKind splits "resource.group" into its parts; group is "" when kind has
// no dot.
func splitKind(kind string) (name, group string, qualified bool) {
	name, group, qualified = strings.Cut(kind, ".")
	return name, normalizeGroup(group), qualified
}

// matchKind returns every resource in all that kind refers to. Unqualified
// kinds ignore the metrics group.
func matchKind(all []APIResource, kind string) []APIResource {
	k := strings.ToLower(strings.TrimSpace(kind))
	name, group, qualified := splitKind(k)
	var out []APIResource
	for _, r := range all {
		switch {
		case qualified && r.Group == group && resourceMatchesName(r, name):
			out = append(out, r)
		case !qualified && r.Group != metricsGroup && resourceMatchesName(r, k):
			out = append(out, r)
		}
	}
	return out
}

// qualifiedName renders a resource as "name.group" ("name" for core).
func qualifiedName(r APIResource) string {
	if r.Group == "" {
		return r.Name
	}
	return r.Name + "." + r.Group
}

// describeCandidates lists resources as "name.group (group/version)".
func describeCandidates(rs []APIResource) string {
	parts := make([]string, len(rs))
	for i, r := range rs {
		gv := schema.GroupVersion{Group: r.Group, Version: r.Version}.String()
		parts[i] = fmt.Sprintf("%s (%s)", qualifiedName(r), gv)
	}
	return strings.Join(parts, ", ")
}

// selectKind picks the unique resource among matches for kind.
// Errors: no match, ambiguous match, ErrSecretsRefused.
func selectKind(kind string, matches []APIResource) (APIResource, error) {
	switch len(matches) {
	case 0:
		return APIResource{}, fmt.Errorf("unknown kind %q; use k8s_api_resources to list available kinds", kind)
	case 1:
		if isSecretResource(matches[0]) {
			return APIResource{}, ErrSecretsRefused
		}
		return matches[0], nil
	}
	return APIResource{}, fmt.Errorf("kind %q is ambiguous: matches %s; qualify it as resource.group", kind, describeCandidates(matches))
}

// APIResources lists discoverable resource kinds, optionally filtered. A
// partial-discovery error is returned only the first time a given failure is
// seen; later calls return the resources alone until discovery changes.
func (c *kubeCluster) APIResources(ctx context.Context, f APIResourceFilter) ([]APIResource, error) {
	return c.discover(ctx, f, true)
}

// discover lists resources like APIResources; quiet suppresses an already
// reported partial-discovery error.
func (c *kubeCluster) discover(ctx context.Context, f APIResourceFilter, quiet bool) ([]APIResource, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cs := c.current()
	all, err := cs.kinds.get()
	if err != nil && !errors.Is(err, ErrPartialDiscovery) {
		return nil, toAPIError(cs.info, err, "get", "apiresources", "")
	}
	if quiet {
		err = cs.kinds.report(err)
	}
	return filterResources(all, f), err
}

// ResolveKind maps a user-supplied kind to a unique resource. Secrets are
// refused before any API call is made.
func (c *kubeCluster) ResolveKind(ctx context.Context, kind string) (APIResource, error) {
	if isSecretKind(kind) {
		return APIResource{}, ErrSecretsRefused
	}
	all, err := c.discover(ctx, APIResourceFilter{}, false)
	if err != nil && !errors.Is(err, ErrPartialDiscovery) {
		return APIResource{}, err
	}
	res, selErr := selectKind(kind, matchKind(all, kind))
	if selErr != nil && err != nil {
		return APIResource{}, fmt.Errorf("%w (%v)", selErr, err)
	}
	return res, selErr
}

// apiResourcesArgs are the k8s_api_resources tool arguments.
type apiResourcesArgs struct {
	APIGroup     string `json:"api_group"`
	Namespaced   *bool  `json:"namespaced"`
	NameContains string `json:"name_contains"`
	Format       string `json:"format"`
}

// filterByName keeps resources whose plural name, kind or a short name contains
// sub (case-insensitive). An empty sub keeps everything.
func filterByName(resources []APIResource, sub string) []APIResource {
	if sub == "" {
		return resources
	}
	sub = strings.ToLower(sub)
	var out []APIResource
	for _, r := range resources {
		if strings.Contains(strings.ToLower(r.Name), sub) || strings.Contains(strings.ToLower(r.Kind), sub) ||
			slices.ContainsFunc(r.ShortNames, func(s string) bool { return strings.Contains(strings.ToLower(s), sub) }) {
			out = append(out, r)
		}
	}
	return out
}

// apiResourcesData is the JSON payload of k8s_api_resources.
type apiResourcesData struct {
	Resources []APIResource `json:"resources"`
	Warning   string        `json:"warning,omitempty"`
}

func (ks *k8sServer) handleAPIResources(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cur := ks.cluster.Current()
	var args apiResourcesArgs
	if err := decodeArgs(req.Params.Arguments, &args); err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	format, err := ks.fmt.resolveFormat(args.Format)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	resources, err := ks.cluster.APIResources(ctx, APIResourceFilter{Group: args.APIGroup, Namespaced: args.Namespaced})
	resources = filterByName(resources, args.NameContains)
	data := apiResourcesData{Resources: resources}
	if errors.Is(err, ErrPartialDiscovery) {
		data.Warning = partialWarning(err)
	} else if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	text := renderAPIResourcesFor(resources, args)
	if data.Warning != "" {
		text += "\n" + data.Warning
	}
	res, err := ks.fmt.ok(format, cur, "", text, data)
	if err != nil {
		return ks.fmt.fail(cur, err), nil
	}
	return res, nil
}

// renderAPIResourcesFor picks the overview for an unfiltered listing and the
// full grouped listing when api_group or name_contains narrows it.
func renderAPIResourcesFor(resources []APIResource, args apiResourcesArgs) string {
	if args.APIGroup != "" || args.NameContains != "" {
		return renderAPIResources(resources)
	}
	return renderAPIResourcesOverview(resources)
}

// collapseThreshold is the most kinds one (apiVersion, scope) line shows by
// default; larger lines are replaced by a count line.
const collapseThreshold = 8

// apiResourceGroup is one output line of renderAPIResources.
type apiResourceGroup struct {
	group, version string
	namespaced     bool
	entries        []string
}

// scopeLabel names a resource scope in the listing.
func scopeLabel(namespaced bool) string {
	if namespaced {
		return "namespaced"
	}
	return "cluster"
}

// resourceEntry renders "name (short1,short2)" or just "name".
func resourceEntry(r APIResource) string {
	if len(r.ShortNames) == 0 {
		return r.Name
	}
	return r.Name + " (" + strings.Join(r.ShortNames, ",") + ")"
}

// groupAPIResources buckets resources by apiVersion and scope, core first and
// then alphabetically by group, version and scope.
func groupAPIResources(resources []APIResource) []*apiResourceGroup {
	type key struct {
		group, version string
		namespaced     bool
	}
	index := map[key]*apiResourceGroup{}
	var groups []*apiResourceGroup
	for _, r := range resources {
		k := key{r.Group, r.Version, r.Namespaced}
		g, ok := index[k]
		if !ok {
			g = &apiResourceGroup{group: r.Group, version: r.Version, namespaced: r.Namespaced}
			index[k] = g
			groups = append(groups, g)
		}
		g.entries = append(g.entries, resourceEntry(r))
	}
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if (a.group == "") != (b.group == "") {
			return a.group == ""
		}
		if a.group != b.group {
			return a.group < b.group
		}
		if a.version != b.version {
			return a.version < b.version
		}
		return !a.namespaced && b.namespaced
	})
	return groups
}

// renderAPIResources renders the full grouped listing, one line per apiVersion
// and scope ("apps/v1 namespaced: deployments (deploy), ..."), used when
// api_group or name_contains is given so that everything that matches is
// visible.
func renderAPIResources(resources []APIResource) string {
	if len(resources) == 0 {
		return "no resources"
	}
	return strings.Join(groupLines(resources, false), "\n")
}

// renderAPIResourcesOverview renders the default listing: kinds that are not
// Readable are omitted, lines with more than collapseThreshold kinds become
// "<apiVersion> <scope>: <N> kinds; api_group=<group> lists them", and a final
// line states how many unreadable kinds were hidden when there are any.
func renderAPIResourcesOverview(resources []APIResource) string {
	if len(resources) == 0 {
		return "no resources"
	}
	var readable []APIResource
	for _, r := range resources {
		if r.Readable() {
			readable = append(readable, r)
		}
	}
	lines := groupLines(readable, true)
	if hidden := len(resources) - len(readable); hidden > 0 {
		noun := "kinds"
		if hidden == 1 {
			noun = "kind"
		}
		lines = append(lines, fmt.Sprintf("%d unreadable %s hidden (no get/list); api_group or name_contains lists them", hidden, noun))
	}
	return strings.Join(lines, "\n")
}

// groupLines renders one line per apiVersion and scope; with collapse set,
// non-core lines with more than collapseThreshold kinds become a count line;
// the core group (pods, services, ...) is always listed in full.
func groupLines(resources []APIResource, collapse bool) []string {
	var lines []string
	for _, g := range groupAPIResources(resources) {
		gv := schema.GroupVersion{Group: g.group, Version: g.version}.String()
		if collapse && g.group != "" && len(g.entries) > collapseThreshold {
			lines = append(lines, fmt.Sprintf("%s %s: %d kinds; api_group=%s lists them", gv, scopeLabel(g.namespaced), len(g.entries), groupArg(g.group)))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s %s: %s", gv, scopeLabel(g.namespaced), strings.Join(g.entries, ", ")))
	}
	return lines
}

// groupArg is the api_group value that selects group; the core group is "core".
func groupArg(group string) string {
	if group == "" {
		return "core"
	}
	return group
}
