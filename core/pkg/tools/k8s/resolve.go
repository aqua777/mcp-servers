package k8s

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/restmapper"
)

// Resource is a discovery-resolved resource.
type Resource struct {
	GVR        schema.GroupVersionResource
	GVK        schema.GroupVersionKind
	Namespaced bool
}

// ResolveResource resolves a user-supplied resource argument against live
// discovery (no cache across calls, so CRDs installed after startup resolve).
//
// Accepted forms (case-insensitive): plural ("pods"), singular ("pod"), kind
// ("Pod"), short name ("po", from discovery ShortNames), and qualified
// "resource.version.group" / "resource.group" (e.g. "deployments.apps",
// "certificates.v1.cert-manager.io"). The core group is qualified as
// "resource.version." (e.g. "events.v1."). Resolution uses the client-go
// restmapper (NewDiscoveryRESTMapper + NewShortcutExpander); the preferred
// version is used when no version is given. Subresources are never resolved.
//
// Args:
//
//	d: discovery client
//	arg: resource argument; must be non-empty after trimming
//
// Returns:
//
//	the Resource
//
// Raises:
//
//	ErrInvalidArgument: arg empty or contains "/"
//	ErrUnknownResource: no resource, kind, or short name matches
//	ErrAmbiguousResource: matches resources in several non-core groups and none in the core group
//	error: discovery failed outright (wrapped); partial group failures are
//	  tolerated only when the requested resource resolves from healthy groups
func ResolveResource(d discovery.DiscoveryInterface, arg string) (Resource, error) {
	name := strings.ToLower(strings.TrimSpace(arg))
	if name == "" {
		return Resource{}, fmt.Errorf("%w: resource must not be empty", ErrInvalidArgument)
	}
	if strings.Contains(name, "/") {
		return Resource{}, fmt.Errorf("%w: resource %q must not contain \"/\"; subresources are not supported", ErrInvalidArgument, arg)
	}
	groups, err := restmapper.GetAPIGroupResources(d)
	if err != nil {
		return Resource{}, fmt.Errorf("discovering API resources: %w", err)
	}
	mapper := restmapper.NewShortcutExpander(restmapper.NewDiscoveryRESTMapper(groups), d, nil)
	return resolveWithMapper(mapper, name)
}

// resolveWithMapper tries each interpretation of the lower-cased argument in
// turn and returns the first that matches.
func resolveWithMapper(mapper meta.RESTMapper, name string) (Resource, error) {
	for _, candidate := range resourceCandidates(name) {
		gvr, err := lookupGVR(mapper, candidate)
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return Resource{}, err
		}
		return describeResource(mapper, gvr)
	}
	return Resource{}, fmt.Errorf("%w: %q; run api_resources to list the available resources", ErrUnknownResource, name)
}

// resourceCandidates lists the partially specified resources an argument can
// denote: "a.b.c" is either resource a, version b, group c, or resource a in
// group "b.c".
func resourceCandidates(name string) []schema.GroupVersionResource {
	gvr, gr := schema.ParseResourceArg(name)
	var out []schema.GroupVersionResource
	if gvr != nil {
		out = append(out, *gvr)
	}
	return append(out, gr.WithVersion(""))
}

// lookupGVR finds the single group/version/resource a candidate denotes. When
// an unversioned candidate matches several groups, the core group wins (as in
// kubectl, where core resources take discovery priority over metrics.k8s.io
// pods or events.k8s.io events).
//
// Raises:
//
//	ErrAmbiguousResource: the candidate matches several non-core groups and no core resource
//	error: a meta no-match error when nothing matches
func lookupGVR(mapper meta.RESTMapper, candidate schema.GroupVersionResource) (schema.GroupVersionResource, error) {
	matches, err := mapper.ResourcesFor(candidate)
	if err != nil {
		return schema.GroupVersionResource{}, err
	}
	if candidate.Version != "" {
		return exactMatch(matches, candidate)
	}
	if len(distinctGroups(matches)) > 1 {
		if core, ok := coreMatch(matches); ok {
			return core, nil
		}
		return schema.GroupVersionResource{}, ambiguousError(candidate.Resource, matches)
	}
	return mapper.ResourceFor(candidate)
}

// coreMatch returns the first match in the core group.
func coreMatch(matches []schema.GroupVersionResource) (schema.GroupVersionResource, bool) {
	for _, m := range matches {
		if m.Group == "" {
			return m, true
		}
	}
	return schema.GroupVersionResource{}, false
}

// exactMatch selects the match of a fully qualified candidate. An empty group
// in a fully qualified candidate means the core group, not "any group".
//
// Raises:
//
//	error: a meta no-match error when no match has the candidate's group
func exactMatch(matches []schema.GroupVersionResource, candidate schema.GroupVersionResource) (schema.GroupVersionResource, error) {
	for _, m := range matches {
		if m.Group == candidate.Group {
			return m, nil
		}
	}
	return schema.GroupVersionResource{}, &meta.NoResourceMatchError{PartialResource: candidate}
}

// distinctGroups returns the unique API groups of the matches in order of
// first appearance.
func distinctGroups(matches []schema.GroupVersionResource) []string {
	seen := map[string]bool{}
	var groups []string
	for _, m := range matches {
		if !seen[m.Group] {
			seen[m.Group] = true
			groups = append(groups, m.Group)
		}
	}
	return groups
}

// ambiguousError builds the ErrAmbiguousResource error with one qualified
// spelling per matching group.
func ambiguousError(resource string, matches []schema.GroupVersionResource) error {
	var hints []string
	seen := map[string]bool{}
	for _, m := range matches {
		hint := qualifiedName(m)
		if !seen[m.Group] {
			seen[m.Group] = true
			hints = append(hints, hint)
		}
	}
	return fmt.Errorf("%w: %q matches resources in several API groups; qualify it as one of: %s",
		ErrAmbiguousResource, resource, strings.Join(hints, ", "))
}

// qualifiedName spells a resource so ResolveResource selects exactly it:
// "resource.group", or "resource.version." for the core group.
func qualifiedName(gvr schema.GroupVersionResource) string {
	if gvr.Group == "" {
		return gvr.Resource + "." + gvr.Version + "."
	}
	return gvr.Resource + "." + gvr.Group
}

// describeResource completes a resolved GVR with its kind and scope.
func describeResource(mapper meta.RESTMapper, gvr schema.GroupVersionResource) (Resource, error) {
	gvk, err := mapper.KindFor(gvr)
	if err != nil {
		return Resource{}, fmt.Errorf("resolving kind of %s: %w", gvr.String(), err)
	}
	mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return Resource{}, fmt.Errorf("resolving scope of %s: %w", gvr.String(), err)
	}
	return Resource{
		GVR:        gvr,
		GVK:        gvk,
		Namespaced: mapping.Scope.Name() == meta.RESTScopeNameNamespace,
	}, nil
}

// ValidateScope enforces the namespace rules; the kubeconfig namespace is
// never consulted.
//
//	namespaced resource, get-one / describe / logs:  namespace required, allNamespaces must be false
//	namespaced resource, list:                       exactly one of namespace (non-empty) or allNamespaces=true
//	cluster-scoped resource:                         namespace must be empty and allNamespaces false
//
// Args:
//
//	r: resolved resource
//	namespace: namespace argument ("" = not set)
//	allNamespaces: all-namespaces flag
//	named: true when a single object is addressed (name given)
//
// Returns:
//
//	the effective namespace to send to the API ("" for cluster-wide lists and
//	cluster-scoped resources)
//
// Raises:
//
//	ErrScope: any violation of the rules above (message states the resource
//	  scope and which argument to supply or remove)
func ValidateScope(r Resource, namespace string, allNamespaces bool, named bool) (string, error) {
	res := r.GVR.Resource
	if !r.Namespaced {
		if namespace != "" || allNamespaces {
			return "", fmt.Errorf("%w: %s is cluster-scoped; remove namespace and allNamespaces", ErrScope, res)
		}
		return "", nil
	}
	switch {
	case named && allNamespaces:
		return "", fmt.Errorf("%w: %s is namespaced; a named object needs namespace, not allNamespaces", ErrScope, res)
	case named && namespace == "":
		return "", fmt.Errorf("%w: %s is namespaced; supply namespace", ErrScope, res)
	case named:
		return namespace, nil
	case allNamespaces && namespace != "":
		return "", fmt.Errorf("%w: %s is namespaced; supply either namespace or allNamespaces=true, not both", ErrScope, res)
	case allNamespaces:
		return "", nil
	case namespace == "":
		return "", fmt.Errorf("%w: %s is namespaced; supply namespace or allNamespaces=true", ErrScope, res)
	}
	return namespace, nil
}
