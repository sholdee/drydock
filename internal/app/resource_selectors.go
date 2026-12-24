package app

import (
	"fmt"

	argoappv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/sholdee/drydock/internal/config"
	"github.com/sholdee/drydock/internal/diagnostic"
	"github.com/sholdee/drydock/internal/manifest"
	"github.com/sholdee/drydock/internal/project"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// settingsTargetFilter is the target object filter of Argo CD
// CompareAppState (controller/state.go at v3.6.7) for one Application. A
// rendered resource or hook that argocd-cm resource.exclusions and
// resource.inclusions drop is excluded first. Otherwise, when its labels do
// not match the resource.selectors selector for its group, kind, and
// cluster, Argo CD v3.6.4 and later exclude it too (#31038): Argo CD never
// watches such an object, so it is removed from the target state, gets an
// ExcludedResourceWarning condition, and is not checked against the
// AppProject. Argo CD v3.6.3 kept it managed and OutOfSync. drydock drops it
// from the render and diff output and reports a warning that embeds the
// condition text.
//
// Argo CD matches the rule cluster globs against the resolved destination
// server (GetLabelSelector(..., destCluster.Server)), so the destination is
// resolved first (project.ResolveDestinationServer). A name that no
// discovered cluster Secret declares may still resolve live, so its server
// is unknown: the filter then excludes a resource only when every possible
// server excludes it (SelectorMismatchUnresolved). When Argo CD would fail
// the comparison before it matches selectors (an ambiguous name, both name
// and server, a disabled in-cluster cluster), no selector is applied and no
// selector warning is reported.
type settingsTargetFilter struct {
	application argoappv1.Application
	drop        func(manifest.Identity) bool
	filter      manifest.SettingsResourceFilter
	// server is the resolved destination server when resolved is true.
	// unknownServer is true for a destination name that may resolve live.
	// Selectors apply only in these two cases.
	server        string
	resolved      bool
	unknownServer bool

	diagnostics []diagnostic.Diagnostic
}

func newSettingsTargetFilter(application argoappv1.Application, filter manifest.SettingsResourceFilter, settings config.ArgoSettings) *settingsTargetFilter {
	out := &settingsTargetFilter{
		application: application,
		drop:        settingsFilterDrop(application, filter, settings),
		filter:      filter,
	}
	if len(filter.Selectors) > 0 {
		out.server, out.resolved = project.ResolveDestinationServer(application.Spec.Destination, settings)
		out.unknownServer = !out.resolved && project.DestinationNameUndeclared(application.Spec.Destination, settings)
	}
	return out
}

// excluded reports whether Argo CD removes obj from the target state, and
// records a selector warning when a resource.selectors mismatch removes it.
func (f *settingsTargetFilter) excluded(obj *unstructured.Unstructured) bool {
	if f.drop(manifest.IdentityOf(obj)) {
		return true
	}
	var selector string
	var mismatch bool
	switch {
	case f.resolved:
		selector, mismatch = f.filter.SelectorMismatch(obj, f.server)
	case f.unknownServer:
		selector, mismatch = f.filter.SelectorMismatchUnresolved(obj)
	}
	if !mismatch {
		return false
	}
	gvk := obj.GroupVersionKind()
	f.diagnostics = append(f.diagnostics, diagnostic.Diagnostic{
		Code:     diagnostic.CodeSettingsResourceSelectorMismatch,
		Severity: diagnostic.SeverityWarning,
		Category: "settings",
		Message: fmt.Sprintf("Application %s: Resource %s/%s %s does not match the resource selector %q in the settings and is excluded",
			applicationName(f.application), gvk.Group, gvk.Kind, obj.GetName(), selector),
	})
	return true
}
