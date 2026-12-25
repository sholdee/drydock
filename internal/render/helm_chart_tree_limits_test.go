package render

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"helm.sh/helm/v4/pkg/chart/loader/archive"
)

// These tests pin limits that Helm v4.3.3, the Helm of the Argo CD v3.6.7
// image, adds to chart loading. drydock reaches them through loader.Load
// when it renders a local chart. Helm v4.3.2 loads each chart below.

// writeChartTreeArchive writes a gzipped subchart archive at path. It holds
// the chart name with one template of templateSize bytes, and dirEntries
// directory entries.
func writeChartTreeArchive(t *testing.T, path, name string, templateSize, dirEntries int) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(header *tar.Header, data []byte) {
		if err := tw.WriteHeader(header); err != nil {
			t.Fatalf("WriteHeader(%s) error = %v", header.Name, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("Write(%s) error = %v", header.Name, err)
		}
	}
	chartYAML := []byte("apiVersion: v2\nname: " + name + "\nversion: 0.1.0\n")
	write(&tar.Header{Name: name + "/Chart.yaml", Mode: 0o644, Size: int64(len(chartYAML))}, chartYAML)
	if templateSize > 0 {
		template := []byte("# " + strings.Repeat("x", templateSize-3) + "\n")
		write(&tar.Header{Name: name + "/templates/padding.yaml", Mode: 0o644, Size: int64(len(template))}, template)
	}
	for i := range dirEntries {
		write(&tar.Header{Name: fmt.Sprintf("%s/d%06d/", name, i), Mode: 0o755, Typeflag: tar.TypeDir}, nil)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close() error = %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip Close() error = %v", err)
	}
	writeFile(t, path, buf.String())
}

func renderChartTree(t *testing.T, root string) error {
	t.Helper()
	_, _, err := (HelmRenderer{}).Render(context.Background(), ResolvedSource{RepoRoot: root, Path: "parent"}, RenderOptions{AppName: "demo"})
	return err
}

func writeChartTreeParent(t *testing.T, root string) {
	t.Helper()
	writeFile(t, filepath.Join(root, "parent", "Chart.yaml"), "apiVersion: v2\nname: parent\nversion: 0.1.0\n")
	writeFile(t, filepath.Join(root, "parent", "templates", "configmap.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: demo\n")
}

// Helm v4.3.3 charges a chart directory and every subchart archive under it
// against one MaxDecompressedChartSize budget (GHSA-h9jf). Helm v4.3.2 gave
// each subchart archive its own budget, so two archives that each fit the
// limit loaded although together they did not.
//
// The test lowers the package limit so that the tree stays small. It
// restores the limit when it ends and must not run in parallel.
func TestHelmRendererChargesSubchartArchivesToOneChartBudget(t *testing.T) {
	const limit = 64 * 1024
	previous := archive.MaxDecompressedChartSize
	archive.MaxDecompressedChartSize = limit
	t.Cleanup(func() { archive.MaxDecompressedChartSize = previous })

	root := t.TempDir()
	writeChartTreeParent(t, root)
	// Each archive holds about 40 KiB, under the limit alone and over it
	// together. The archives compress to a few hundred bytes, so the
	// directory walk charges little for them.
	writeChartTreeArchive(t, filepath.Join(root, "parent", "charts", "sub-a-0.1.0.tgz"), "sub-a", 40*1024, 0)
	writeChartTreeArchive(t, filepath.Join(root, "parent", "charts", "sub-b-0.1.0.tgz"), "sub-b", 40*1024, 0)

	err := renderChartTree(t, root)
	want := fmt.Sprintf("chart exceeds maximum decompressed size of %d bytes", limit)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Render() error = %v, want %q", err, want)
	}
}

// Helm v4.3.3 refuses a subchart nested more than 30 levels deep
// (archive.MaxChartDependencyDepth, GHSA-h9jf). Helm v4.3.2 had no limit.
func TestHelmRendererRefusesSubchartsNestedTooDeep(t *testing.T) {
	root := t.TempDir()
	writeChartTreeParent(t, root)
	dir := filepath.Join(root, "parent")
	for level := 1; level <= 31; level++ {
		dir = filepath.Join(dir, "charts", fmt.Sprintf("c%d", level))
		writeFile(t, filepath.Join(dir, "Chart.yaml"), fmt.Sprintf("apiVersion: v2\nname: c%d\nversion: 0.1.0\n", level))
	}

	err := renderChartTree(t, root)
	if want := "chart dependency depth exceeds the maximum of 30"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Render() error = %v, want %q", err, want)
	}

	// 30 levels still load.
	if err := renderChartTreeWithDepth(t, 30); err != nil {
		t.Fatalf("Render() error = %v, want 30 levels to load", err)
	}
}

func renderChartTreeWithDepth(t *testing.T, depth int) error {
	t.Helper()
	root := t.TempDir()
	writeChartTreeParent(t, root)
	dir := filepath.Join(root, "parent")
	for level := 1; level <= depth; level++ {
		dir = filepath.Join(dir, "charts", fmt.Sprintf("c%d", level))
		writeFile(t, filepath.Join(dir, "Chart.yaml"), fmt.Sprintf("apiVersion: v2\nname: c%d\nversion: 0.1.0\n", level))
	}
	return renderChartTree(t, root)
}

// Helm v4.3.3 refuses a subchart archive with more than 50,000 tar entries
// (archive.MaxChartTarEntryCount, part of GHSA-57p9). Directory entries
// count too. Helm v4.3.2 had no limit. drydock does not count the entries
// of a chart archive that it fetches itself; this limit applies to the
// archives under charts/ that Helm opens.
func TestHelmRendererRefusesSubchartArchiveWithTooManyEntries(t *testing.T) {
	root := t.TempDir()
	writeChartTreeParent(t, root)
	// Chart.yaml and 50,000 directories are 50,001 entries.
	writeChartTreeArchive(t, filepath.Join(root, "parent", "charts", "sub-0.1.0.tgz"), "sub", 0, 50_000)

	err := renderChartTree(t, root)
	if want := "chart contains more than 50000 tar entries"; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Render() error = %v, want %q", err, want)
	}
}
