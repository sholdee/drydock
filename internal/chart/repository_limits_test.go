package chart

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// setLimit lowers a helm read limit for one test.
func setLimit[T any](t *testing.T, limit *T, value T) {
	t.Helper()
	old := *limit
	*limit = value
	t.Cleanup(func() { *limit = old })
}

// limitsIndex has three chart versions in two charts, one of them a null
// entry that helm drops after it counts the entries.
const limitsIndex = `apiVersion: v1
entries:
  demo:
    - name: demo
      version: 1.2.3
      urls:
        - demo-1.2.3.tgz
    - null
  other:
    - name: other
      version: 1.0.0
      urls:
        - other-1.0.0.tgz
`

// limitsServer serves index and the demo 1.2.3 archive, and counts the
// archive requests.
func limitsServer(t *testing.T, index string, archive []byte, archiveRequests *int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.yaml":
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write([]byte(index))
		case "/demo-1.2.3.tgz":
			*archiveRequests++
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func limitsArchive(t *testing.T) []byte {
	t.Helper()
	return chartArchive(t, "demo", map[string]string{
		"Chart.yaml": "apiVersion: v2\nname: demo\nversion: 1.2.3\n",
	})
}

// helm v4.3.3 loadIndex fails an index with more chart versions than
// repo.MaxIndexEntries. It counts every version of every chart, null
// entries too.
func TestDefaultAcquirerFailsIndexOverHelmEntryLimit(t *testing.T) {
	archiveRequests := 0
	server := limitsServer(t, limitsIndex, limitsArchive(t), &archiveRequests)
	request := Request{Repository: server.URL, Name: "demo", Version: "1.2.3", Kind: RepositoryHTTP, VersionPolicy: VersionArgoTargetRevision}
	acquirer := DefaultAcquirer{Client: server.Client()}

	setLimit(t, &maxHelmIndexEntries, 2)
	_, err := acquirer.Acquire(context.Background(), request, Options{CacheDir: t.TempDir()})
	want := "load chart repository index: repository index from " + server.URL + " contains 3 chart entries, exceeding the maximum of 2"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Acquire() error = %v, want %q", err, want)
	}
	if archiveRequests != 0 {
		t.Fatalf("archive requests = %d, want 0", archiveRequests)
	}

	setLimit(t, &maxHelmIndexEntries, 3)
	if _, err := acquirer.Acquire(context.Background(), request, Options{CacheDir: t.TempDir()}); err != nil {
		t.Fatalf("Acquire() at the entry limit error = %v, want nil", err)
	}
}

// Kustomize helmCharts inflation runs `helm pull --repo`, so the entry
// limit fails a request under VersionAsWritten too, which otherwise reads
// the index entries as written.
func TestDefaultAcquirerKustomizeRequestFailsOverHelmEntryLimit(t *testing.T) {
	archiveRequests := 0
	server := limitsServer(t, limitsIndex, limitsArchive(t), &archiveRequests)
	request := Request{Repository: server.URL, Name: "demo", Version: "1.2.3", Kind: RepositoryHTTP, VersionPolicy: VersionAsWritten}

	setLimit(t, &maxHelmIndexEntries, 2)
	_, err := (DefaultAcquirer{Client: server.Client()}).Acquire(context.Background(), request, Options{CacheDir: t.TempDir()})
	want := "repository index from " + server.URL + " contains 3 chart entries, exceeding the maximum of 2"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Acquire() error = %v, want %q", err, want)
	}
	if archiveRequests != 0 {
		t.Fatalf("archive requests = %d, want 0", archiveRequests)
	}
}

// helm v4.3.3 reads at most repo.MaxIndexGetSize bytes of index.yaml.
func TestDefaultAcquirerFailsIndexOverHelmSizeLimit(t *testing.T) {
	archiveRequests := 0
	server := limitsServer(t, limitsIndex, limitsArchive(t), &archiveRequests)
	request := Request{Repository: server.URL, Name: "demo", Version: "1.2.3", Kind: RepositoryHTTP}
	acquirer := DefaultAcquirer{Client: server.Client()}

	limit := int64(len(limitsIndex)) - 1
	setLimit(t, &maxHelmIndexSize, limit)
	_, err := acquirer.Acquire(context.Background(), request, Options{CacheDir: t.TempDir()})
	want := "response body from " + server.URL + "/index.yaml exceeds maximum allowed size of " + itoa(limit) + " bytes"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Acquire() error = %v, want %q", err, want)
	}
	if archiveRequests != 0 {
		t.Fatalf("archive requests = %d, want 0", archiveRequests)
	}

	setLimit(t, &maxHelmIndexSize, int64(len(limitsIndex)))
	if _, err := acquirer.Acquire(context.Background(), request, Options{CacheDir: t.TempDir()}); err != nil {
		t.Fatalf("Acquire() at the size limit error = %v, want nil", err)
	}
}

// helm v4.3.3 reads at most getter.DefaultMaxHTTPResponseSize bytes of a
// chart archive.
func TestDefaultAcquirerFailsArchiveOverHelmSizeLimit(t *testing.T) {
	archive := limitsArchive(t)
	archiveRequests := 0
	server := limitsServer(t, limitsIndex, archive, &archiveRequests)
	request := Request{Repository: server.URL, Name: "demo", Version: "1.2.3", Kind: RepositoryHTTP}
	acquirer := DefaultAcquirer{Client: server.Client()}

	limit := int64(len(archive)) - 1
	setLimit(t, &maxHelmArchiveSize, limit)
	_, err := acquirer.Acquire(context.Background(), request, Options{CacheDir: t.TempDir()})
	want := "read chart archive " + server.URL + "/demo-1.2.3.tgz: response body from " + server.URL + "/demo-1.2.3.tgz exceeds maximum allowed size of " + itoa(limit) + " bytes"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Acquire() error = %v, want %q", err, want)
	}

	setLimit(t, &maxHelmArchiveSize, int64(len(archive)))
	if _, err := acquirer.Acquire(context.Background(), request, Options{CacheDir: t.TempDir()}); err != nil {
		t.Fatalf("Acquire() at the size limit error = %v, want nil", err)
	}
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
