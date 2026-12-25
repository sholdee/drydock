package app

import (
	"fmt"
	"strings"

	argoappv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/sholdee/drydock/internal/config"
	"github.com/sholdee/drydock/internal/diagnostic"
	"github.com/sholdee/drydock/internal/manifest"
	"github.com/sholdee/drydock/internal/project"
	"github.com/sholdee/drydock/internal/render"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// manifestObjectPtrs returns the non-nil object pointers backing a manifest slice
// WITHOUT copying. Safe for read-only registry construction, which completes
// before normalizeCRDScope mutates the objects in place. Prefer this over the
// DeepCopy-ing manifestObjects when no snapshot is needed.
func manifestObjectPtrs(manifests []render.Manifest) []*unstructured.Unstructured {
	objects := make([]*unstructured.Unstructured, 0, len(manifests))
	for _, item := range manifests {
		if item.Object == nil {
			continue
		}
		objects = append(objects, item.Object)
	}
	return objects
}

// normalizeCRDScope strips metadata.namespace from every manifest that is
// cluster-scoped per the registry (or a built-in cluster-scoped kind), mirroring
// Argo CD. It mutates the shared unstructured objects in place. When two stripped
// cluster-scoped resources collide on group/kind/name it warns rather than dropping.
// clusters maps an object to its Application's destination cluster key
// (destinationClusterKeys); only resources on the same cluster can collide.
// An object with no entry shares the empty key.
func normalizeCRDScope(manifests []render.Manifest, registry manifest.CRDScopeRegistry, clusters map[*unstructured.Unstructured]string) []diagnostic.Diagnostic {
	type clusterIdentity struct {
		cluster string
		id      manifest.Identity
	}
	var diags []diagnostic.Diagnostic
	seen := map[clusterIdentity]struct{}{}
	for _, item := range manifests {
		obj := item.Object
		if obj == nil {
			continue
		}
		if !registry.IsClusterScoped(obj.GroupVersionKind()) {
			continue
		}
		if obj.GetNamespace() != "" {
			obj.SetNamespace("")
		}
		id := manifest.IdentityOf(obj)
		key := clusterIdentity{cluster: clusters[obj], id: id}
		if _, ok := seen[key]; ok {
			diags = append(diags, diagnostic.Diagnostic{
				Code:     "build.crd-scope-collision",
				Severity: diagnostic.SeverityWarning,
				Category: "crd-scope",
				Message:  collisionMessage(id, key.cluster),
			})
			continue
		}
		seen[key] = struct{}{}
	}
	return diags
}

// destinationClusterKeys maps each rendered object to a key for its
// Application's destination cluster. Argo CD normalizes and compares target
// objects for one destination cluster at a time, so the same cluster-scoped
// name on two clusters is not a collision. The key is the server Argo CD
// resolves the destination to (project.ResolveDestinationServer). When
// drydock cannot resolve it offline, the key is the destination name, or the
// server when there is no name.
func destinationClusterKeys(applicationManifests []ApplicationManifest, settings config.ArgoSettings) map[*unstructured.Unstructured]string {
	keys := make(map[*unstructured.Unstructured]string, len(applicationManifests))
	byApplication := map[string]string{}
	for _, item := range applicationManifests {
		if item.Manifest.Object == nil {
			continue
		}
		appKey := applicationKey(item.Application)
		key, ok := byApplication[appKey]
		if !ok {
			key = destinationClusterKey(item.Application.Spec.Destination, settings)
			byApplication[appKey] = key
		}
		keys[item.Manifest.Object] = key
	}
	return keys
}

func destinationClusterKey(dest argoappv1.ApplicationDestination, settings config.ArgoSettings) string {
	if server, ok := project.ResolveDestinationServer(dest, settings); ok {
		return "server\x00" + server
	}
	if name := strings.TrimSpace(dest.Name); name != "" {
		return "name\x00" + name
	}
	return "server\x00" + project.NormalizeClusterServer(dest.Server)
}

// collisionMessage names the destination cluster, so the same collision on two
// clusters stays two lines after dedupeDiagnostics.
func collisionMessage(id manifest.Identity, cluster string) string {
	if _, display, ok := strings.Cut(cluster, "\x00"); ok && display != "" {
		return fmt.Sprintf("cluster-scoped resource %s appears more than once for destination cluster %s; both copies are retained", id.String(), display)
	}
	return fmt.Sprintf("cluster-scoped resource %s appears more than once; both copies are retained", id.String())
}
