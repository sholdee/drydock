package chart

import (
	"context"
	"errors"
	"fmt"
	"go.yaml.in/yaml/v3"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// repositoryIndex is a chart repository index. Entries holds every entry as
// written, in index order, which Kustomize helmCharts lookups and the
// repo-server's own index read (versions.MaxVersion) use. helm holds the
// index as helm loads it (loadHelmIndex), or helmErr when helm fails to.
type repositoryIndex struct {
	Entries map[string][]repositoryChartVersion `yaml:"entries"`
	helm    map[string][]repositoryChartVersion
	helmErr error
}

// helmEntries returns the entries of the chart name as helm loads the
// index.
func (index repositoryIndex) helmEntries(name string) ([]repositoryChartVersion, error) {
	if index.helmErr != nil {
		return nil, fmt.Errorf("load chart repository index: %w", index.helmErr)
	}
	return index.helm[name], nil
}

type repositoryChartVersion struct {
	Version string   `yaml:"version"`
	URLs    []string `yaml:"urls"`
}

// maxHelmIndexSize is repo.MaxIndexGetSize (helm v4.3.3
// pkg/repo/v1/chartrepo.go:50-61): the most bytes that helm reads from a
// repository index.yaml. maxHelmArchiveSize is
// getter.DefaultMaxHTTPResponseSize (helm v4.3.3 pkg/getter/getter.go:
// 210-215): the most bytes that helm reads from a chart archive. A value of
// 0 or less turns a limit off. Tests lower them.
var (
	maxHelmIndexSize   int64 = 100 * 1024 * 1024
	maxHelmArchiveSize int64 = 1024 * 1024 * 1024
)

// readLimitedBody reads body as the helm HTTP getter does with
// WithMaxResponseBodySize (helm v4.3.3 pkg/getter/httpgetter.go:103-113):
// a body over limit bytes fails with helm's error text, which names
// redactedURL. A body of exactly limit bytes passes.
func readLimitedBody(body io.Reader, limit int64, redactedURL string) ([]byte, error) {
	if limit <= 0 {
		return io.ReadAll(body)
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response body from %s exceeds maximum allowed size of %d bytes", redactedURL, limit)
	}
	return data, nil
}

// fetchHTTPIndex fetches the index of the HTTP chart repository of request.
// drydock reads the index once for the repo-server's own index read and for
// helm's. Argo CD runs helm on the index after its own read on every path
// (`helm pull --repo`, or `helm repo add` and `helm dependency build`), so
// helm's limits apply to the one read, and a limit error fails the request
// under every version policy.
func (acquirer DefaultAcquirer) fetchHTTPIndex(ctx context.Context, request Request, opts Options) (repositoryIndex, error) {
	client := acquirer.Client
	if client == nil {
		client = http.DefaultClient
	}
	credentials := opts.Credentials
	repository, err := NormalizeRepository(request.Repository, request.Kind)
	if err != nil {
		return repositoryIndex{}, err
	}
	indexURL, err := repositoryIndexURL(repository)
	if err != nil {
		return repositoryIndex{}, err
	}
	redactedIndexURL := redactedFetchURL(indexURL, false)
	indexRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, indexURL, nil)
	if err != nil {
		return repositoryIndex{}, fmt.Errorf("create chart repository index request %s: %s", redactedIndexURL, redactedFetchError(err, indexURL, false))
	}
	applyChartAuth(indexRequest, credentials)
	indexResponse, err := client.Do(indexRequest)
	if err != nil {
		return repositoryIndex{}, fmt.Errorf("fetch chart repository index %s: %s", redactedIndexURL, redactedChartCredentialError(redactedFetchError(err, indexURL, false), credentials))
	}
	defer func() { _ = indexResponse.Body.Close() }()
	if indexResponse.StatusCode != http.StatusOK {
		return repositoryIndex{}, fmt.Errorf("fetch chart repository index %s: HTTP %s", redactedIndexURL, indexResponse.Status)
	}
	data, err := readLimitedBody(indexResponse.Body, maxHelmIndexSize, redactedIndexURL)
	if err != nil {
		return repositoryIndex{}, fmt.Errorf("read chart repository index %s: %s", redactedIndexURL, redactedFetchError(err, indexURL, false))
	}
	var index repositoryIndex
	if err := yaml.Unmarshal(data, &index); err != nil {
		return repositoryIndex{}, fmt.Errorf("decode chart repository index %s: %w", redactedIndexURL, err)
	}
	index.helm, index.helmErr = loadHelmIndex(data, redactedFetchURL(repository, false))
	if _, ok := errors.AsType[*helmIndexEntriesError](index.helmErr); ok {
		return repositoryIndex{}, fmt.Errorf("load chart repository index: %w", index.helmErr)
	}
	return index, nil
}

// fetchHTTPChart fetches the chart archive of request from its HTTP chart
// repository. index is the repository index when the caller already
// fetched it, or nil.
func (acquirer DefaultAcquirer) fetchHTTPChart(ctx context.Context, request Request, opts Options, index *repositoryIndex) ([]byte, error) {
	client := acquirer.Client
	if client == nil {
		client = http.DefaultClient
	}
	credentials := opts.Credentials
	repository, err := NormalizeRepository(request.Repository, request.Kind)
	if err != nil {
		return nil, err
	}
	if index == nil {
		fetched, err := acquirer.fetchHTTPIndex(ctx, request, opts)
		if err != nil {
			return nil, err
		}
		index = &fetched
	}

	chartURL, err := findChartURL(repository, request, *index)
	if err != nil {
		return nil, err
	}
	redactedChartURL := redactedFetchURL(chartURL, true)
	archiveRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, chartURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create chart archive request %s: %s", redactedChartURL, redactedFetchError(err, chartURL, true))
	}
	if shouldPassChartCredentialsToArchive(repository, chartURL, opts.PassCredentials) {
		applyChartAuth(archiveRequest, credentials)
	}
	archiveResponse, err := client.Do(archiveRequest)
	if err != nil {
		return nil, fmt.Errorf("fetch chart archive %s: %s", redactedChartURL, redactedChartCredentialError(redactedFetchError(err, chartURL, true), credentials))
	}
	defer func() { _ = archiveResponse.Body.Close() }()
	if archiveResponse.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch chart archive %s: HTTP %s", redactedChartURL, archiveResponse.Status)
	}
	data, err := readLimitedBody(archiveResponse.Body, maxHelmArchiveSize, redactedChartURL)
	if err != nil {
		return nil, fmt.Errorf("read chart archive %s: %s", redactedChartURL, redactedFetchError(err, chartURL, true))
	}
	return data, nil
}

func applyChartAuth(request *http.Request, credentials ChartCredentials) {
	if strings.TrimSpace(credentials.BearerToken) != "" {
		request.Header.Set("Authorization", "Bearer "+credentials.BearerToken)
		return
	}
	if strings.TrimSpace(credentials.Username) != "" || credentials.Password != "" {
		request.SetBasicAuth(credentials.Username, credentials.Password)
	}
}

func shouldPassChartCredentialsToArchive(repository, archiveURL string, passCredentials bool) bool {
	if passCredentials {
		return true
	}
	repositoryURL, err := url.Parse(repository)
	if err != nil {
		return false
	}
	parsedArchiveURL, err := url.Parse(archiveURL)
	if err != nil {
		return false
	}
	return strings.EqualFold(repositoryURL.Host, parsedArchiveURL.Host)
}

func repositoryIndexURL(repository string) (string, error) {
	parsed, err := url.Parse(repository)
	if err != nil {
		return "", err
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/index.yaml"
	return parsed.String(), nil
}

// findChartURL returns the archive URL of the index entry that request
// names: under VersionAsWritten the entry with the version as written or
// without a leading "v", and under the other policies the entry that helm
// pull takes (helmIndexGet).
func findChartURL(repository string, request Request, index repositoryIndex) (string, error) {
	entry, err := findChartVersion(request, index)
	if err != nil {
		return "", err
	}
	if len(entry.URLs) == 0 {
		return "", fmt.Errorf("chart %s version %s has no archive URLs", request.Name, entry.Version)
	}
	archiveURL, err := url.Parse(entry.URLs[0])
	if err != nil {
		return "", fmt.Errorf("parse chart archive URL %q: %w", entry.URLs[0], err)
	}
	if archiveURL.IsAbs() {
		if archiveURL.Scheme != "http" && archiveURL.Scheme != "https" {
			return "", fmt.Errorf("absolute chart URL %s must use http or https", redactedFetchURL(archiveURL.String(), true))
		}
		return archiveURL.String(), nil
	}
	base, err := url.Parse(repository)
	if err != nil {
		return "", err
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/"
	return base.ResolveReference(archiveURL).String(), nil
}

func findChartVersion(request Request, index repositoryIndex) (repositoryChartVersion, error) {
	versions := index.Entries[request.Name]
	if request.VersionPolicy != VersionAsWritten {
		helmVersions, err := index.helmEntries(request.Name)
		if err != nil {
			return repositoryChartVersion{}, err
		}
		versions = helmVersions
	}
	if request.VersionPolicy == VersionHelmLocked {
		return helmFindVersionedEntry(versions, request.Name, strings.TrimSpace(request.Version))
	}
	if request.VersionPolicy != VersionAsWritten {
		entry, err := helmIndexGet(versions, request.Name, strings.TrimSpace(request.Version))
		if errors.Is(err, errChartVersionNotFound) {
			return repositoryChartVersion{}, fmt.Errorf("chart %s version %s not found in repository index", request.Name, request.Version)
		}
		return entry, err
	}
	for _, candidate := range chartVersionCandidates(request.Version) {
		for _, version := range versions {
			if version.Version == candidate {
				return version, nil
			}
		}
	}
	return repositoryChartVersion{}, fmt.Errorf("chart %s version %s not found in repository index", request.Name, request.Version)
}

func chartVersionCandidates(version string) []string {
	version = strings.TrimSpace(version)
	if len(version) > 1 && (version[0] == 'v' || version[0] == 'V') && version[1] >= '0' && version[1] <= '9' {
		return []string{version, version[1:]}
	}
	return []string{version}
}
