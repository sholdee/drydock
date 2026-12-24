package render

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sholdee/drydock/internal/chart"
)

// recordingChartAcquirer records each chart request and fails it.
type recordingChartAcquirer struct {
	requests []chart.Request
}

func (a *recordingChartAcquirer) Acquire(_ context.Context, request chart.Request, _ chart.Options) (chart.Result, error) {
	a.requests = append(a.requests, request)
	return chart.Result{}, errors.New("recorded")
}

// The Argo CD v3.6.7 helm wrapper also refuses a post-renderer flag in the
// helm pull call of kustomize (util/kustomize/helmwrapper.go,
// GHSA-43vj-mr2c-f2gw), so a flag in the repo or version of a helmCharts
// entry fails there with the wrapper error. drydock runs no helm process:
// checkKustomizeHelmWrapperArgs covers only the helm template arguments,
// and the flag reaches only the chart.Request of the chart acquirer. These
// tests record the errors that come back today, so a change is visible.
func TestKustomizeHelmChartsPostRendererFlagInRepoOrVersion(t *testing.T) {
	const wrapperErr = "helm wrapper: refusing post-renderer flag"

	t.Run("flag reaches only the chart request", func(t *testing.T) {
		for _, entry := range []struct {
			repo, version string
			kind          chart.RepositoryKind
		}{
			// A repo with no scheme is a bare OCI repository.
			{repo: "--post-renderer", version: "1.0.0", kind: chart.RepositoryOCI},
			{repo: "https://charts.example.invalid", version: "--post-renderer=/bin/sh", kind: chart.RepositoryHTTP},
		} {
			acquirer := &recordingChartAcquirer{}
			_, err := renderReleaseProbeKustomize(t, "helmCharts:\n  - name: remote\n    repo: "+entry.repo+"\n    version: "+entry.version+"\n", RenderOptions{ChartAcquirer: acquirer}, nil)
			if err == nil || err.Error() != "acquire kustomize helm chart remote: recorded" {
				t.Fatalf("Render() error = %v, want the acquirer error", err)
			}
			want := chart.Request{Repository: entry.repo, Name: "remote", Version: entry.version, Kind: entry.kind}
			if len(acquirer.requests) != 1 || acquirer.requests[0] != want {
				t.Fatalf("chart requests = %#v, want %#v", acquirer.requests, want)
			}
		}
	})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  remote:\n    - name: remote\n      version: 1.0.0\n      urls: [remote-1.0.0.tgz]\n"))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	for _, tc := range []struct {
		name    string
		entry   string
		offline bool
		want    string
	}{
		{
			name:    "repo, offline",
			entry:   "    repo: --post-renderer\n    version: 1.0.0\n",
			offline: true,
			want:    "acquire kustomize helm chart remote: offline cache miss for chart remote 1.0.0",
		},
		{
			name:  "version, HTTP repository",
			entry: "    repo: " + server.URL + "\n    version: --post-renderer\n",
			want:  "acquire kustomize helm chart remote: chart remote version --post-renderer not found in repository index",
		},
		{
			// The tag check fails before any connection.
			name:  "version, OCI repository",
			entry: "    repo: oci://127.0.0.1:1/charts\n    version: --post-renderer=/bin/sh\n",
			want:  `acquire kustomize helm chart remote: pull OCI chart oci://127.0.0.1:1/charts/remote:--post-renderer=/bin/sh: invalid reference: invalid tag "--post-renderer=/bin/sh"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := RenderOptions{ChartCacheDir: t.TempDir(), OfflineCharts: tc.offline}
			_, err := renderReleaseProbeKustomize(t, "helmCharts:\n  - name: remote\n"+tc.entry, opts, nil)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Render() error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), wrapperErr) {
				t.Fatalf("Render() error = %v, want an acquisition error, not the wrapper error", err)
			}
		})
	}

	// kustomize pulls nothing when the chart is already under
	// <chartHome>/<name>-<version>/<name>
	// (HelmChartInflationGeneratorPlugin.Generate and absChartHome at
	// kustomize/api v0.21.3), so the version never reaches a helm call. drydock
	// also acquires nothing and renders the entry.
	t.Run("local chart named with the version", func(t *testing.T) {
		root := t.TempDir()
		writeReleaseProbeChart(t, filepath.Join(root, "app", "charts", "probe---post-renderer", "probe"), "")
		writeFile(t, filepath.Join(root, "app", "kustomization.yaml"), "helmCharts:\n  - name: probe\n    releaseName: probe\n    repo: https://charts.example.invalid\n    version: --post-renderer\n")
		acquirer := &recordingChartAcquirer{}
		manifests, _, err := (KustomizeRenderer{}).Render(context.Background(), ResolvedSource{RepoRoot: root, Path: "app"}, RenderOptions{ChartAcquirer: acquirer})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if len(acquirer.requests) != 0 {
			t.Fatalf("chart requests = %#v, want none", acquirer.requests)
		}
		assertConfigMapData(t, manifests, "release", "probe")
	})
}
