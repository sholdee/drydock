package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func TestBuildAppsRendersRepoMappedGitSource(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	writeExternalCLIApplication(t, root, "https://github.com/example/external", "manifests/external")
	writeCLITestFile(t, filepath.Join(external, "manifests", "external", "cm.yaml"), `apiVersion: v1
kind: ConfigMap
metadata:
  name: external
data:
  source: repo-map
`)

	cmd := NewRootCommand(VersionInfo{})
	cmd.SetArgs([]string{"build", "apps", "--path", root, "--repo-map", "https://github.com/example/external.git=" + external})
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(stdout.String(), "source: repo-map") {
		t.Fatalf("stdout missing mapped manifest:\n%s", stdout.String())
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestDiagUsesRepoMappedGitSource(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	writeExternalCLIApplication(t, root, "https://github.com/example/external", "manifests/external")
	writeCLITestFile(t, filepath.Join(external, "manifests", "external", "cm.yaml"), `apiVersion: v1
kind: ConfigMap
metadata:
  name: external
data:
  source: repo-map
`)

	cmd := NewRootCommand(VersionInfo{})
	cmd.SetArgs([]string{"diag", "--path", root, "--repo-map", "https://github.com/example/external.git=" + external})
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got, want := stdout.String(), "No diagnostics found.\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestBuildAppsFetchesGitSourceByDefault(t *testing.T) {
	root := t.TempDir()
	cacheDir := t.TempDir()
	remote := createCLIGitRepository(t)
	writeCLIGitFile(t, remote, "manifests/external/cm.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: external
data:
  source: fetched
`)
	writeExternalCLIApplication(t, root, "file://"+filepath.ToSlash(remote), "manifests/external")

	cmd := NewRootCommand(VersionInfo{})
	cmd.SetArgs([]string{"build", "apps", "--path", root, "--git-cache-dir", cacheDir})
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "source: fetched") {
		t.Fatalf("stdout missing fetched manifest:\n%s", stdout.String())
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestDiagFetchesGitSourceByDefault(t *testing.T) {
	root := t.TempDir()
	cacheDir := t.TempDir()
	remote := createCLIGitRepository(t)
	writeCLIGitFile(t, remote, "manifests/external/cm.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: external
data:
  source: fetched
`)
	writeExternalCLIApplication(t, root, "file://"+filepath.ToSlash(remote), "manifests/external")

	cmd := NewRootCommand(VersionInfo{})
	cmd.SetArgs([]string{"diag", "--path", root, "--git-cache-dir", cacheDir})
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if got, want := stdout.String(), "No diagnostics found.\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if stderr.String() != "" {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

// A parent chart in another repository renders the same child at two
// revisions. Only the child's ConfigMap should survive --skip-kind Application.
func TestResolveGitSourcesDiffsRenderedChild(t *testing.T) {
	for _, path := range []string{".", "bundle"} {
		t.Run(path, func(t *testing.T) {
			repo := createCLIGitRepository(t)
			url := "file://" + filepath.ToSlash(repo)
			writeCLIGitFile(t, repo, filepath.Join(path, "Chart.yaml"), "apiVersion: v2\nname: parent\nversion: 0.1.0\n")
			writeCLIGitFile(t, repo, filepath.Join(path, "templates/child.yaml"), `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: child
  namespace: argocd
spec:
  source:
    repoURL: `+url+`
    targetRevision: {{ .Values.revision | quote }}
    path: manifests
  destination:
    name: in-cluster
    namespace: default
`)
			tree := func(value string) string {
				sha := writeCLIGitFile(t, repo, "manifests/cm.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: child-config
data:
  version: `+value+"\n")
				root := t.TempDir()
				writeCLITestFile(t, filepath.Join(root, "parent.yaml"), `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: parent
  namespace: argocd
spec:
  source:
    repoURL: `+url+`
    targetRevision: `+sha+`
    path: `+path+`
    helm:
      values: |
        revision: "`+sha+`"
  destination:
    name: in-cluster
    namespace: argocd
`)
				return root
			}
			base, head := tree("before"), tree("after")
			cache := t.TempDir()
			result := runCLI(t, "diff", "apps", "--path-orig", base, "--path", head,
				"--git-cache-dir", cache, "--resolve-git-sources", "--skip-kind", "Application",
				"--exit-code=false", "--color", "never")
			assertStdoutContainsAll(t, result, "argocd/child", "child-config", "version: before", "version: after")
			result = runCLI(t, "get", "apps", "--path", head, "--git-cache-dir", cache,
				"--resolve-git-sources", "--offline", "-o", "name")
			assertStdoutContainsAll(t, result, "argocd/parent", "argocd/child")
		})
	}
}

func TestResolveGitSourcesLocalFallbackAndMapping(t *testing.T) {
	root, mapped := t.TempDir(), t.TempDir()
	const url = "https://example.invalid/other.git"
	writeExternalCLIApplication(t, root, url, "manifests")
	for dir, value := range map[string]string{root: "checkout", mapped: "mapped"} {
		writeCLITestFile(t, filepath.Join(dir, "manifests/cm.yaml"),
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: "+value+"\n")
	}
	args := make([]string, 0, 10)
	args = append(args, "build", "apps", "--path", root, "--git-cache-dir", t.TempDir(), "--offline")
	assertStdoutContainsAll(t, runCLI(t, args...), "name: checkout")
	args = append(args, "--resolve-git-sources")
	result, err := runCLIAllowError(t, args...)
	if err == nil {
		t.Fatal("expected an offline cache miss for the external repository")
	}
	assertStderrContains(t, result, "offline cache miss")
	result = runCLI(t, append(args, "--repo-map", url+"="+mapped)...)
	assertStdoutContainsAll(t, result, "name: mapped")
	assertStdoutExcludesAll(t, result, "name: checkout")
}

func TestResolveGitSourcesDiscoversHelmInclude(t *testing.T) {
	root := initSelfRepoCLICheckout(t)
	const url = "https://github.com/example/repo.git"
	writeExternalCLIApplication(t, root, url, "chart")
	writeCLITestFile(t, filepath.Join(root, "chart/Chart.yaml"), "apiVersion: v2\nname: bootstrap\nversion: 0.1.0\n")
	writeCLITestFile(t, filepath.Join(root, "chart/templates/apps.yaml"), `{{ include "child" . }}`)
	writeCLITestFile(t, filepath.Join(root, "chart/templates/_child.tpl"), `{{ define "child" }}
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: from-include
  namespace: argocd
spec:
  source:
    repoURL: `+url+`
    path: manifests
  destination:
    name: in-cluster
    namespace: default
{{ end }}`)
	args := make([]string, 0, 10)
	args = append(args, "get", "apps", "--path", root, "--resolve-git-sources", "--offline", "-o", "name")
	assertStdoutContainsAll(t, runCLI(t, args...), "argocd/from-include")
	assertStdoutExcludesAll(t, runCLI(t, append(args, "--discovery-mode", "static")...), "argocd/from-include")
}

func writeExternalCLIApplication(t *testing.T, root, repoURL, sourcePath string) {
	t.Helper()
	writeCLITestFile(t, filepath.Join(root, "apps", "external.yaml"), `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: external
  namespace: argocd
spec:
  source:
    repoURL: `+repoURL+`
    targetRevision: HEAD
    path: `+sourcePath+`
  destination:
    name: in-cluster
    namespace: default
`)
}

func createCLIGitRepository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if _, err := git.PlainInit(root, false); err != nil {
		t.Fatalf("PlainInit() error = %v", err)
	}
	return root
}

func writeCLIGitFile(t *testing.T, root, name, content string) string {
	t.Helper()
	repo, err := git.PlainOpen(root)
	if err != nil {
		t.Fatalf("PlainOpen() error = %v", err)
	}
	worktree, err := repo.Worktree()
	if err != nil {
		t.Fatalf("Worktree() error = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := worktree.Add(name); err != nil {
		t.Fatalf("Worktree.Add() error = %v", err)
	}
	commit, err := worktree.Commit("add "+name, &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Unix(1, 0),
		},
	})
	if err != nil {
		t.Fatalf("Worktree.Commit() error = %v", err)
	}
	return commit.String()
}
