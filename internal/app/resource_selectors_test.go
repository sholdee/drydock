package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	argoappv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/sholdee/drydock/internal/config"
	"github.com/sholdee/drydock/internal/diagnostic"
	"github.com/sholdee/drydock/internal/project"
)

func writeResourceSelectorSettings(t *testing.T, root, extra, selectors string) {
	t.Helper()
	writeTestFile(t, filepath.Join(root, "settings", "argocd-cm.yaml"), `apiVersion: v1
kind: ConfigMap
metadata:
  name: argocd-cm
data:
`+extra+`  resource.selectors: |
`+selectors)
}

func resourceSelectorDiagnostics(diags []diagnostic.Diagnostic) []diagnostic.Diagnostic {
	var out []diagnostic.Diagnostic
	for _, diag := range diags {
		if diag.Code == diagnostic.CodeSettingsResourceSelectorMismatch {
			out = append(out, diag)
		}
	}
	return out
}

func TestOrchestratorBuildWarnsOnResourceSelectorMismatch(t *testing.T) {
	root := t.TempDir()
	writeBuildApplication(t, root, "demo", "demo-cm")
	writeResourceSelectorSettings(t, root, "", `    - kinds: ["ConfigMap"]
      selector: team=platform
`)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	// Argo CD v3.6.4 and later exclude a target that its selector does not
	// match (#31038). v3.6.3 kept it managed and OutOfSync.
	if len(result.Manifests) != 0 {
		t.Fatalf("Manifests = %#v, want the non-matching ConfigMap excluded", result.Manifests)
	}
	diags := resourceSelectorDiagnostics(result.Diagnostics)
	if len(diags) != 1 {
		t.Fatalf("selector diagnostics = %#v, want one", result.Diagnostics)
	}
	want := `Application argocd/demo: Resource /ConfigMap demo-cm does not match the resource selector "team=platform" in the settings and is excluded`
	if diags[0].Message != want || diags[0].Severity != diagnostic.SeverityWarning || diags[0].Category != "settings" {
		t.Fatalf("diagnostic = %#v, want message %q", diags[0], want)
	}
	if got := diagnostic.StableCode(diagnostic.Diagnostic{Category: "settings", Message: diags[0].Message}); got != diagnostic.CodeSettingsResourceSelectorMismatch {
		t.Fatalf("StableCode() = %q", got)
	}
	assertApplicationStatuses(t, result.Statuses, []ApplicationStatus{
		{Namespace: "argocd", Name: "demo", Status: ApplicationStatusPass},
	})
}

func TestOrchestratorBuildResourceSelectorMatchIsSilent(t *testing.T) {
	root := t.TempDir()
	writeBuildApplication(t, root, "demo", "demo-cm")
	// Label tracking puts the instance label on every rendered resource
	// before Argo CD compares it with the selector, so a selector on the
	// tracking label matches.
	writeResourceSelectorSettings(t, root, "  application.resourceTrackingMethod: label\n", `    - selector: app.kubernetes.io/instance
`)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if diags := resourceSelectorDiagnostics(result.Diagnostics); len(diags) != 0 {
		t.Fatalf("selector diagnostics = %#v, want none", diags)
	}
}

func TestOrchestratorBuildResourceSelectorSkipsExcludedResources(t *testing.T) {
	root := t.TempDir()
	writeBuildApplication(t, root, "demo", "demo-cm")
	writeResourceSelectorSettings(t, root, `  resource.exclusions: |
    - kinds: ["ConfigMap"]
`, `    - selector: team=platform
`)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if len(result.Manifests) != 0 {
		t.Fatalf("Manifests = %#v, want the excluded ConfigMap dropped", result.Manifests)
	}
	if diags := resourceSelectorDiagnostics(result.Diagnostics); len(diags) != 0 {
		t.Fatalf("selector diagnostics = %#v, want none for an excluded resource", diags)
	}
}

func writeResourceSelectorClusterSecret(t *testing.T, root, name, server string) {
	t.Helper()
	writeTestFile(t, filepath.Join(root, "settings", "cluster-"+name+".yaml"), `apiVersion: v1
kind: Secret
metadata:
  name: cluster-`+name+`
  namespace: argocd
  labels:
    argocd.argoproj.io/secret-type: cluster
stringData:
  name: `+name+`
  server: `+server+`
`)
}

// Argo CD matches rule cluster globs against the destination server it
// resolves a destination name to, never against the name itself.
func TestOrchestratorBuildResourceSelectorClusterRule(t *testing.T) {
	root := t.TempDir()
	writeBuildApplicationWithDestination(t, root, "prod", "prod-cm", "prod-west")
	writeBuildApplicationWithDestination(t, root, "dev", "dev-cm", "dev")
	writeResourceSelectorClusterSecret(t, root, "prod-west", "https://prod-west.example.com")
	writeResourceSelectorClusterSecret(t, root, "dev", "https://dev.example.com")
	writeResourceSelectorSettings(t, root, "", `    - clusters: ["https://prod-*"]
      selector: team=platform
`)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if len(result.Manifests) != 1 || result.Manifests[0].Object.GetName() != "dev-cm" {
		t.Fatalf("Manifests = %#v, want only the dev ConfigMap kept", result.Manifests)
	}
	diags := resourceSelectorDiagnostics(result.Diagnostics)
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "argocd/prod: Resource /ConfigMap prod-cm") {
		t.Fatalf("selector diagnostics = %#v, want one for the prod Application", diags)
	}
}

func TestOrchestratorBuildResourceSelectorClusterRuleResolvesInCluster(t *testing.T) {
	tests := []struct {
		name      string
		clusters  string
		wantDiags int
	}{
		{name: "server glob matches the implicit in-cluster server", clusters: `["https://kubernetes.default.svc"]`, wantDiags: 1},
		{name: "name glob does not match", clusters: `["in-*"]`, wantDiags: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeBuildApplication(t, root, "demo", "demo-cm")
			writeResourceSelectorSettings(t, root, "", `    - clusters: `+tt.clusters+`
      selector: team=platform
`)

			result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root, Strict: true})
			if got := len(resourceSelectorDiagnostics(result.Diagnostics)); got != tt.wantDiags {
				t.Fatalf("selector diagnostics = %#v, want %d", result.Diagnostics, tt.wantDiags)
			}
			if (err != nil) != (tt.wantDiags > 0) {
				t.Fatalf("Build() error = %v, want strict failure only with a selector warning", err)
			}
		})
	}
}

func TestResourceSelectorDestinationServer(t *testing.T) {
	settings := config.DefaultSettings()
	settings.Clusters["https://prod.example.com"] = config.ClusterSettings{Name: "prod", Server: "https://prod.example.com"}
	settings.Clusters["https://dup-a.example.com"] = config.ClusterSettings{Name: "dup", Server: "https://dup-a.example.com"}
	settings.Clusters["https://dup-b.example.com"] = config.ClusterSettings{Name: "dup", Server: "https://dup-b.example.com"}
	settings.Clusters["https://local.example.com"] = config.ClusterSettings{Name: "in-cluster", Server: "https://local.example.com"}
	noInCluster := config.DefaultSettings()
	disabled := config.DefaultSettings()
	disabled.InClusterEnabled = config.Value[bool]{Value: false}
	disabled.Clusters["https://prod.example.com"] = config.ClusterSettings{Name: "prod", Server: "https://prod.example.com"}
	disabled.Clusters["https://kubernetes.default.svc"] = config.ClusterSettings{Name: "local", Server: "https://kubernetes.default.svc"}
	localSecret := config.DefaultSettings()
	localSecret.Clusters["https://kubernetes.default.svc"] = config.ClusterSettings{Name: "local", Server: "https://kubernetes.default.svc"}

	tests := []struct {
		name       string
		dest       argoappv1.ApplicationDestination
		settings   config.ArgoSettings
		wantServer string
		wantOK     bool
	}{
		{name: "server trims trailing slash", dest: argoappv1.ApplicationDestination{Server: "https://other.example.com/"}, settings: settings, wantServer: "https://other.example.com", wantOK: true},
		{name: "name resolves through cluster Secret", dest: argoappv1.ApplicationDestination{Name: "prod"}, settings: settings, wantServer: "https://prod.example.com", wantOK: true},
		{name: "in-cluster Secret wins over the implicit server", dest: argoappv1.ApplicationDestination{Name: "in-cluster"}, settings: settings, wantServer: "https://local.example.com", wantOK: true},
		{name: "implicit in-cluster", dest: argoappv1.ApplicationDestination{Name: "in-cluster"}, settings: noInCluster, wantServer: "https://kubernetes.default.svc", wantOK: true},
		{name: "unknown name", dest: argoappv1.ApplicationDestination{Name: "missing"}, settings: settings},
		{name: "ambiguous name", dest: argoappv1.ApplicationDestination{Name: "dup"}, settings: settings},
		{name: "both name and server", dest: argoappv1.ApplicationDestination{Name: "prod", Server: "https://prod.example.com"}, settings: settings},
		{name: "neither", settings: settings},
		{name: "name is trimmed", dest: argoappv1.ApplicationDestination{Name: " prod "}, settings: settings, wantServer: "https://prod.example.com", wantOK: true},
		{name: "in-cluster resolves through a Secret at its address", dest: argoappv1.ApplicationDestination{Name: "in-cluster"}, settings: localSecret, wantServer: "https://kubernetes.default.svc", wantOK: true},
		// Argo CD fails GetDestinationCluster before GetLabelSelector.
		{name: "in-cluster disabled, implicit name", dest: argoappv1.ApplicationDestination{Name: "in-cluster"}, settings: disabled},
		{name: "in-cluster disabled, server", dest: argoappv1.ApplicationDestination{Server: "https://kubernetes.default.svc/"}, settings: disabled},
		{name: "in-cluster disabled, Secret name at its address", dest: argoappv1.ApplicationDestination{Name: "local"}, settings: disabled},
		{name: "in-cluster disabled, other cluster", dest: argoappv1.ApplicationDestination{Name: "prod"}, settings: disabled, wantServer: "https://prod.example.com", wantOK: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, ok := project.ResolveDestinationServer(tt.dest, tt.settings)
			if server != tt.wantServer || ok != tt.wantOK {
				t.Fatalf("ResolveDestinationServer() = %q, %v; want %q, %v", server, ok, tt.wantServer, tt.wantOK)
			}
		})
	}
}

// A destination name that no cluster Secret in the repository declares can
// still resolve live, so its server is unknown. Argo CD ANDs every matching
// selector, so drydock excludes the resource only when the rules that match
// every server already reject it, as DropUnresolved does for
// resource.exclusions. When the answer depends on the server, the resource
// stays.
func TestOrchestratorBuildResourceSelectorUndeclaredDestinationName(t *testing.T) {
	for _, tc := range []struct {
		name      string
		selectors string
		excluded  bool
		selector  string
	}{
		{
			name:      "rule for every cluster excludes",
			selectors: "    - selector: team=platform\n",
			excluded:  true,
			selector:  "team=platform",
		},
		{
			name:      "star cluster glob excludes",
			selectors: "    - clusters: [\"*\"]\n      selector: team=platform\n",
			excluded:  true,
			selector:  "team=platform",
		},
		{
			name:      "cluster glob that depends on the server keeps",
			selectors: "    - clusters: [\"https://prod-*\"]\n      selector: team=platform\n",
		},
		{
			name:      "matching sure rule with a server-dependent rule keeps",
			selectors: "    - selector: \"!team\"\n    - clusters: [\"https://prod-*\"]\n      selector: team=platform\n",
		},
		{
			name:      "failing sure rule excludes whatever the other rules say",
			selectors: "    - selector: team=platform\n    - clusters: [\"https://prod-*\"]\n      selector: \"!team\"\n",
			excluded:  true,
			selector:  "team=platform",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeBuildApplicationWithDestination(t, root, "demo", "demo-cm", "unknown-cluster")
			writeResourceSelectorSettings(t, root, "", tc.selectors)

			result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
			if err != nil {
				t.Fatalf("Build() error = %v", err)
			}
			diags := resourceSelectorDiagnostics(result.Diagnostics)
			if !tc.excluded {
				if len(diags) != 0 || len(result.Manifests) != 1 {
					t.Fatalf("diagnostics = %#v, manifests = %d, want the ConfigMap kept with no selector warning", diags, len(result.Manifests))
				}
				return
			}
			if len(result.Manifests) != 0 {
				t.Fatalf("Manifests = %#v, want the ConfigMap excluded", result.Manifests)
			}
			want := `Resource /ConfigMap demo-cm does not match the resource selector "` + tc.selector + `" in the settings and is excluded`
			if len(diags) != 1 || !strings.Contains(diags[0].Message, want) {
				t.Fatalf("selector diagnostics = %#v, want one containing %q", diags, want)
			}
		})
	}
}

func TestOrchestratorBuildStrictFailsResourceSelectorMismatch(t *testing.T) {
	root := t.TempDir()
	writeBuildApplication(t, root, "demo", "demo-cm")
	writeResourceSelectorSettings(t, root, "", `    - selector: team=platform
`)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root, Strict: true})
	if err == nil {
		t.Fatal("Build() error = nil, want strict failure")
	}
	diags := resourceSelectorDiagnostics(result.Diagnostics)
	if len(diags) != 1 || diags[0].Severity != diagnostic.SeverityError {
		t.Fatalf("selector diagnostics = %#v, want one error under --strict", diags)
	}
	assertApplicationStatuses(t, result.Statuses, []ApplicationStatus{
		{Namespace: "argocd", Name: "demo", Status: ApplicationStatusFail},
	})
}

func TestOrchestratorBuildInvalidResourceSelectorFailsSettings(t *testing.T) {
	root := t.TempDir()
	writeBuildApplication(t, root, "demo", "demo-cm")
	writeResourceSelectorSettings(t, root, "", `    - selector: "tier in (backend"
`)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err == nil {
		t.Fatal("Build() error = nil, want settings failure")
	}
	found := false
	for _, diag := range diagnostic.WithStableCodes(result.Diagnostics) {
		if diag.Code == diagnostic.CodeSettingsResourceSelectorInvalid && diag.Severity == diagnostic.SeverityError {
			found = true
		}
	}
	if !found {
		t.Fatalf("diagnostics = %#v, want %s error", result.Diagnostics, diagnostic.CodeSettingsResourceSelectorInvalid)
	}
}

// Argo CD removes a target that its selector does not match before it
// checks the AppProject (controller/state.go CompareAppState at v3.6.7), so
// a project that denies the resource does not report it.
func TestOrchestratorBuildResourceSelectorExclusionSkipsProjectPolicy(t *testing.T) {
	for _, tt := range []struct {
		name      string
		selector  string
		wantDeny  bool
		wantKinds int
	}{
		{name: "excluded resource is not checked", selector: "team=platform", wantDeny: false, wantKinds: 0},
		{name: "matching resource is checked", selector: "!team", wantDeny: true, wantKinds: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeBuildApplication(t, root, "demo", "demo-cm")
			writeTestFile(t, filepath.Join(root, "projects", "default.yaml"), `apiVersion: argoproj.io/v1alpha1
kind: AppProject
metadata:
  name: default
  namespace: argocd
spec:
  sourceRepos: ["*"]
  destinations:
    - name: "*"
      server: "*"
      namespace: "*"
  namespaceResourceBlacklist:
    - group: ""
      kind: ConfigMap
`)
			writeResourceSelectorSettings(t, root, "", `    - kinds: ["ConfigMap"]
      selector: `+tt.selector+`
`)

			result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
			if err != nil {
				t.Fatalf("Build() error = %v", err)
			}
			denied := false
			for _, diag := range diagnostic.WithStableCodes(result.Diagnostics) {
				if diag.Code == diagnostic.CodeProjectResourceDenied {
					denied = true
				}
			}
			if denied != tt.wantDeny {
				t.Fatalf("diagnostics = %#v, want project resource denial %t", result.Diagnostics, tt.wantDeny)
			}
			if got := len(resourceSelectorDiagnostics(result.Diagnostics)); got != 1-tt.wantKinds {
				t.Fatalf("selector diagnostics = %#v, want %d", result.Diagnostics, 1-tt.wantKinds)
			}
		})
	}
}

// A hook is a target object too, so a selector mismatch excludes it, and
// the hook gets the same warning.
func TestOrchestratorBuildResourceSelectorExcludesHook(t *testing.T) {
	root := t.TempDir()
	writeBuildApplication(t, root, "demo", "demo-cm")
	writeTestFile(t, filepath.Join(root, "manifests", "demo", "hook.yaml"), `apiVersion: batch/v1
kind: Job
metadata:
  name: demo-hook
  annotations:
    argocd.argoproj.io/hook: PreSync
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: hook
          image: busybox
`)
	writeResourceSelectorSettings(t, root, "", `    - kinds: ["Job"]
      selector: team=platform
`)

	result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	diags := resourceSelectorDiagnostics(result.Diagnostics)
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "Resource batch/Job demo-hook does not match") || !strings.HasSuffix(diags[0].Message, "and is excluded") {
		t.Fatalf("selector diagnostics = %#v, want one for the hook", diags)
	}
	if len(result.Manifests) != 1 || result.Manifests[0].Object.GetName() != "demo-cm" {
		t.Fatalf("Manifests = %#v, want only the ConfigMap", result.Manifests)
	}
}

// An excluded hook is not checked against the AppProject either, and a hook
// that its selector matches still is.
func TestOrchestratorBuildResourceSelectorExcludedHookSkipsProjectPolicy(t *testing.T) {
	for _, tt := range []struct {
		name     string
		selector string
		wantDeny bool
	}{
		{name: "excluded hook is not checked", selector: "team=platform", wantDeny: false},
		{name: "matching hook is checked", selector: "!team", wantDeny: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeBuildApplication(t, root, "demo", "demo-cm")
			writeTestFile(t, filepath.Join(root, "manifests", "demo", "hook.yaml"), `apiVersion: batch/v1
kind: Job
metadata:
  name: demo-hook
  annotations:
    argocd.argoproj.io/hook: PreSync
spec:
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: hook
          image: busybox
`)
			writeTestFile(t, filepath.Join(root, "projects", "default.yaml"), `apiVersion: argoproj.io/v1alpha1
kind: AppProject
metadata:
  name: default
  namespace: argocd
spec:
  sourceRepos: ["*"]
  destinations:
    - name: "*"
      server: "*"
      namespace: "*"
  namespaceResourceBlacklist:
    - group: batch
      kind: Job
`)
			writeResourceSelectorSettings(t, root, "", `    - kinds: ["Job"]
      selector: `+tt.selector+`
`)

			result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
			if err != nil {
				t.Fatalf("Build() error = %v", err)
			}
			denied := false
			for _, diag := range diagnostic.WithStableCodes(result.Diagnostics) {
				if diag.Code == diagnostic.CodeProjectResourceDenied && strings.Contains(diag.Message, "demo-hook") {
					denied = true
				}
			}
			if denied != tt.wantDeny {
				t.Fatalf("diagnostics = %#v, want a project denial for the hook %t", result.Diagnostics, tt.wantDeny)
			}
		})
	}
}

// Argo CD v3.6.4 and later give a resource.exclusions drop and a
// resource.selectors mismatch the same ExcludedResourceWarning condition
// type (controller/state.go:809-827 at v3.6.7). drydock keeps them apart on
// purpose: it warns on a selector exclusion, so --strict fails the
// Application, and it drops an excluded resource with no diagnostic, so
// --strict passes. Both cases drop the resource from the output.
func TestOrchestratorBuildStrictSelectorExclusionFailsButResourceExclusionPasses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		settings   string
		wantErr    bool
		wantStatus string
		wantDiags  int
	}{
		{
			name:       "resource.selectors mismatch",
			settings:   "  resource.selectors: |\n    - kinds: [\"ConfigMap\"]\n      selector: team=platform\n",
			wantErr:    true,
			wantStatus: ApplicationStatusFail,
			wantDiags:  1,
		},
		{
			name:       "resource.exclusions drop",
			settings:   "  resource.exclusions: |\n    - kinds: [\"ConfigMap\"]\n",
			wantStatus: ApplicationStatusPass,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeBuildApplication(t, root, "demo", "demo-cm")
			writeTestFile(t, filepath.Join(root, "settings", "argocd-cm.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: argocd-cm\ndata:\n"+tc.settings)

			result, err := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root, Strict: true})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Build() error = %v, want error %t", err, tc.wantErr)
			}
			if len(result.Manifests) != 0 {
				t.Fatalf("Manifests = %#v, want the ConfigMap dropped", result.Manifests)
			}
			diags := resourceSelectorDiagnostics(result.Diagnostics)
			if len(diags) != tc.wantDiags {
				t.Fatalf("selector diagnostics = %#v, want %d", result.Diagnostics, tc.wantDiags)
			}
			for _, diag := range diags {
				if diag.Severity != diagnostic.SeverityError {
					t.Fatalf("selector diagnostic = %#v, want an error under --strict", diag)
				}
			}
			for _, diag := range result.Diagnostics {
				if diag.Severity == diagnostic.SeverityError && diag.Code != diagnostic.CodeSettingsResourceSelectorMismatch {
					t.Fatalf("diagnostics = %#v, want no other error", result.Diagnostics)
				}
			}
			assertApplicationStatuses(t, result.Statuses, []ApplicationStatus{
				{Namespace: "argocd", Name: "demo", Status: tc.wantStatus},
			})
		})
	}
}

// When Argo CD cannot resolve the destination cluster, CompareAppState
// returns before it builds the target state (controller/state.go:722-725 at
// v3.6.7), so it applies no resource.selectors rule and sets no
// ExcludedResourceWarning. These cases fail in Argo CD whatever cluster
// Secrets exist only in the live cluster: a name that two cluster Secrets
// share (util/argo/argo.go:1167-1168), a destination with both a name and a
// server (argo.go:1153-1154), and the in-cluster cluster that
// cluster.inClusterEnabled "false" disables (util/db/cluster.go:252-258).
// drydock then applies no selector: the resource stays in the output and no
// selector warning is reported.
func TestOrchestratorBuildResourceSelectorSkipsDestinationArgoCDCannotResolve(t *testing.T) {
	for _, tc := range []struct {
		name        string
		destination string
		extra       string
		secrets     [][2]string
	}{
		{
			name:        "name shared by two cluster Secrets",
			destination: "    name: shared\n",
			secrets:     [][2]string{{"shared", "https://shared-a.example.com"}, {"shared", "https://shared-b.example.com"}},
		},
		{
			name:        "both name and server",
			destination: "    name: prod\n    server: https://prod.example.com\n",
			secrets:     [][2]string{{"prod", "https://prod.example.com"}},
		},
		{
			name:        "in-cluster disabled",
			destination: "    name: in-cluster\n",
			extra:       "  cluster.inClusterEnabled: \"false\"\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, filepath.Join(root, "apps", "demo.yaml"), `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: demo
  namespace: argocd
spec:
  source:
    repoURL: https://github.com/example/repo
    path: manifests/demo
    targetRevision: main
  destination:
`+tc.destination+`    namespace: default
`)
			writeTestFile(t, filepath.Join(root, "manifests", "demo", "cm.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo-cm\ndata:\n  key: value\n")
			for i, secret := range tc.secrets {
				writeTestFile(t, filepath.Join(root, "settings", fmt.Sprintf("cluster-%d.yaml", i)), `apiVersion: v1
kind: Secret
metadata:
  name: cluster-`+fmt.Sprint(i)+`
  namespace: argocd
  labels:
    argocd.argoproj.io/secret-type: cluster
stringData:
  name: `+secret[0]+`
  server: `+secret[1]+`
`)
			}
			// The rule has no clusters field, so it applies to every cluster
			// that Argo CD could resolve.
			writeResourceSelectorSettings(t, root, tc.extra, `    - kinds: ["ConfigMap"]
      selector: team=platform
`)

			result, _ := Orchestrator{}.Build(context.Background(), BuildRequest{Path: root})
			if diags := resourceSelectorDiagnostics(result.Diagnostics); len(diags) != 0 {
				t.Fatalf("selector diagnostics = %#v, want none", diags)
			}
			if len(result.Manifests) != 1 || result.Manifests[0].Object.GetName() != "demo-cm" {
				t.Fatalf("Manifests = %#v, want the ConfigMap kept", result.Manifests)
			}
		})
	}
}
