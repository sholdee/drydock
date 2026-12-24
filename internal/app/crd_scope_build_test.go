package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sholdee/drydock/internal/render"
)

// TestDiffCRDScopeNormalizedBothSides guards that a cluster-scoped CR
// (GatewayClass) whose CRD is present in the same build produces no
// spurious namespace-only diff when left and right trees are identical.
// This proves that CRD scope normalization runs on BOTH diff sides so
// the namespace strip is applied symmetrically and the identical trees
// produce an empty diff.
func TestDiffCRDScopeNormalizedBothSides(t *testing.T) {
	root := t.TempDir()
	left := filepath.Join(root, "left")
	right := filepath.Join(root, "right")
	writeGatewayClassFixture(t, left)
	writeGatewayClassFixture(t, right)

	result, err := Orchestrator{}.DiffApps(context.Background(), DiffRequest{
		LeftPath:    left,
		RightPath:   right,
		ChangedOnly: false,
		Unified:     3,
	})
	if err != nil {
		t.Fatalf("DiffApps() error = %v", err)
	}
	if len(result.Diagnostics) != 0 {
		t.Fatalf("len(Diagnostics) = %d, want none: %#v", len(result.Diagnostics), result.Diagnostics)
	}

	// Identical trees must produce zero diff results — in particular there
	// must be no namespace-only diff for the GatewayClass.
	for _, item := range result.Results {
		if item.Resource.Kind == "GatewayClass" {
			t.Fatalf("unexpected diff result for GatewayClass: %#v\nDiff:\n%s", item, item.Diff)
		}
	}

	// Additionally verify that normalization actually ran on both sides by
	// building each side independently and confirming the GatewayClass has
	// an empty namespace on both.
	for _, side := range []struct {
		name string
		path string
	}{
		{"left", left},
		{"right", right},
	} {
		buildResult, buildErr := Orchestrator{}.Build(context.Background(), BuildRequest{Path: side.path})
		if buildErr != nil {
			t.Fatalf("%s Build() error = %v", side.name, buildErr)
		}
		m, ok := findManifestByKindAndName(buildResult.Manifests, "GatewayClass", "cilium")
		if !ok {
			t.Fatalf("%s: GatewayClass/cilium not found in manifests: %#v", side.name, buildResult.Manifests)
		}
		if got := m.Object.GetNamespace(); got != "" {
			t.Fatalf("%s: GatewayClass namespace = %q, want empty (normalization must run on both diff sides)", side.name, got)
		}
	}
}

// findManifestByKindAndName returns the first manifest whose object has the
// given kind and name. Returns (zero, false) if not found.
func findManifestByKindAndName(manifests []render.Manifest, kind, name string) (render.Manifest, bool) {
	for _, m := range manifests {
		if m.Object == nil {
			continue
		}
		if m.Object.GetKind() == kind && m.Object.GetName() == name {
			return m, true
		}
	}
	return render.Manifest{}, false
}

// writeGatewayClassFixture writes an Application whose destination namespace is
// gateway-system, a GatewayClass CR (no namespace in source), and the
// corresponding CRD (spec.scope: Cluster).
func writeGatewayClassFixture(t *testing.T, root string) {
	t.Helper()
	writeTestFile(t, filepath.Join(root, "apps", "gateway.yaml"), `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: gateway
  namespace: argocd
spec:
  project: default
  source:
    repoURL: https://github.com/example/repo
    path: manifests/gateway
  destination:
    server: https://kubernetes.default.svc
    namespace: gateway-system
`)
	writeTestFile(t, filepath.Join(root, "manifests", "gateway", "crd.yaml"), `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: gatewayclasses.gateway.networking.k8s.io
spec:
  group: gateway.networking.k8s.io
  names:
    kind: GatewayClass
    plural: gatewayclasses
  scope: Cluster
  versions:
    - name: v1
      served: true
      storage: true
`)
	writeTestFile(t, filepath.Join(root, "manifests", "gateway", "gatewayclass.yaml"), `apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata:
  name: cilium
`)
}

// TestOrchestratorBuildNormalizesClusterScopedCRNamespace verifies that the
// build pipeline strips the destination namespace from a cluster-scoped custom
// resource when its CRD (spec.scope: Cluster) is present in the same build.
func TestOrchestratorBuildNormalizesClusterScopedCRNamespace(t *testing.T) {
	root := t.TempDir()
	writeGatewayClassFixture(t, root)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	m, ok := findManifestByKindAndName(result.Manifests, "GatewayClass", "cilium")
	if !ok {
		t.Fatalf("Manifests = %#v, want GatewayClass/cilium", result.Manifests)
	}
	if got := m.Object.GetNamespace(); got != "" {
		t.Fatalf("GatewayClass namespace = %q, want empty (cluster-scoped normalization)", got)
	}
}

// TestOrchestratorBuildDisabledCRDScopeSkipsNormalization verifies that when
// CRDScopeOptions.Disabled is true, the namespace strip is skipped and the
// CR retains the destination namespace Argo CD would have stamped onto it.
func TestOrchestratorBuildDisabledCRDScopeSkipsNormalization(t *testing.T) {
	root := t.TempDir()
	writeGatewayClassFixture(t, root)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{
		Path:     root,
		Disabled: true,
	})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}

	m, ok := findManifestByKindAndName(result.Manifests, "GatewayClass", "cilium")
	if !ok {
		t.Fatalf("Manifests = %#v, want GatewayClass/cilium", result.Manifests)
	}
	if got := m.Object.GetNamespace(); got != "gateway-system" {
		t.Fatalf("GatewayClass namespace = %q, want gateway-system (normalization disabled)", got)
	}
}

// writeSharedClusterResourceFixture writes one Application per destination,
// each rendering the same CRD and ClusterRoleBinding (issue #609).
func writeSharedClusterResourceFixture(t *testing.T, root string, destinations map[string]string) {
	t.Helper()
	for name, destination := range destinations {
		writeTestFile(t, filepath.Join(root, "apps", name+".yaml"), `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: `+name+`
  namespace: argocd
spec:
  project: default
  source:
    repoURL: https://github.com/example/repo
    path: manifests/velero
  destination:
    `+destination+`
    namespace: velero
`)
	}
	writeTestFile(t, filepath.Join(root, "manifests", "velero", "crd.yaml"), `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: backups.velero.io
spec:
  group: velero.io
  names:
    kind: Backup
    plural: backups
  scope: Namespaced
  versions:
    - name: v1
      served: true
      storage: true
`)
	writeTestFile(t, filepath.Join(root, "manifests", "velero", "crb.yaml"), `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: velero-server
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: cluster-admin
subjects:
  - kind: ServiceAccount
    name: velero
    namespace: velero
`)
}

func crdScopeCollisionMessages(t *testing.T, root string) []string {
	t.Helper()
	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	var messages []string
	for _, diag := range result.Diagnostics {
		if diag.Code == "build.crd-scope-collision" {
			messages = append(messages, diag.Message)
		}
	}
	return messages
}

func TestOrchestratorBuildCRDScopeCollisionPerDestinationCluster(t *testing.T) {
	tests := []struct {
		name         string
		destinations map[string]string
		want         int
		wantCluster  string
	}{
		{
			name: "different servers",
			destinations: map[string]string{
				"velero-a": "server: https://cluster-a.example.com",
				"velero-b": "server: https://cluster-b.example.com",
			},
			want: 0,
		},
		{
			name: "different unresolved names",
			destinations: map[string]string{
				"velero-a": "name: cluster-a",
				"velero-b": "name: cluster-b",
			},
			want: 0,
		},
		{
			name: "same server",
			destinations: map[string]string{
				"velero-a": "server: https://cluster-a.example.com",
				"velero-b": "server: https://cluster-a.example.com/",
			},
			want:        2,
			wantCluster: "for destination cluster https://cluster-a.example.com;",
		},
		{
			name: "same unresolved name",
			destinations: map[string]string{
				"velero-a": "name: cluster-a",
				"velero-b": "name: cluster-a",
			},
			want:        2,
			wantCluster: "for destination cluster cluster-a;",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeSharedClusterResourceFixture(t, root, tt.destinations)
			messages := crdScopeCollisionMessages(t, root)
			if len(messages) != tt.want {
				t.Fatalf("build.crd-scope-collision messages = %q, want %d", messages, tt.want)
			}
			for _, message := range messages {
				if !strings.Contains(message, tt.wantCluster) {
					t.Fatalf("message = %q, want it to contain %q", message, tt.wantCluster)
				}
			}
		})
	}
}
