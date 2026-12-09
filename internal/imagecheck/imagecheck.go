// Package imagecheck checks whether rendered container image references
// exist in their registries. It sends one manifest HEAD request per unique
// normalized reference and never pulls layers.
package imagecheck

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"
	"oras.land/oras-go/v2/registry"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/errcode"

	"github.com/sholdee/drydock/internal/diagnostic"
	"github.com/sholdee/drydock/internal/diff"
	"github.com/sholdee/drydock/internal/ociartifact"
)

// Status is the result of one image check.
type Status string

const (
	// StatusFound means the registry answered 200 for the manifest.
	StatusFound Status = "found"
	// StatusMissing means the registry answered 404.
	StatusMissing Status = "missing"
	// StatusDenied means the registry answered 401 or 403. Docker Hub and
	// GHCR give the same answer for a repository that does not exist and
	// for a private repository without credentials.
	StatusDenied Status = "denied"
	// StatusUnknown means the check did not get an answer: a network
	// error, a timeout, a rate limit, or another HTTP status.
	StatusUnknown Status = "unknown"
	// StatusInvalid means the string is not a valid image reference.
	StatusInvalid Status = "invalid"
	// StatusSkipped means the reference is not checked: it has no tag and
	// no digest and appears only outside Pod templates, so its controller
	// can supply the tag.
	StatusSkipped Status = "skipped"
)

// Diagnostic codes for image checks that did not find the image.
const (
	CodeMissing = "image.missing"
	CodeDenied  = "image.denied"
	CodeUnknown = "image.unknown"
	CodeInvalid = "image.invalid"
)

const diagnosticCategory = "image"

// DefaultTimeout bounds one image check, retries included.
const DefaultTimeout = 30 * time.Second

// manifestAccept lists the manifest media types that the kubelet's
// container runtimes accept, image indexes first.
var manifestAccept = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// Result is the check result for one rendered image reference.
type Result struct {
	Image   string `json:"image" yaml:"image"`
	Status  Status `json:"status" yaml:"status"`
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
}

// Options configures Check.
type Options struct {
	// Credentials supplies --registry-config and the --oci-* TLS flags.
	// Its Username/Password pair is ignored (see
	// ociartifact.Credentials.ImageRegistryClient).
	Credentials ociartifact.Credentials
	// Parallelism bounds concurrent checks. Values below 1 mean 1.
	Parallelism int
	// Timeout bounds each check. Zero means DefaultTimeout.
	Timeout time.Duration
}

// target is one registry manifest to check.
type target struct {
	registry   string
	repository string
	reference  string
}

func (t target) String() string {
	separator := ":"
	if strings.Contains(t.reference, ":") {
		separator = "@"
	}
	return t.registry + "/" + t.repository + separator + t.reference
}

// Check checks refs and returns one Result per ref, in the order of refs.
// The returned error is for setup failures only, such as an unreadable
// --registry-config or --oci-ca-file. A registry answer is never an error.
func Check(ctx context.Context, refs []diff.ImageRef, options Options) ([]Result, error) {
	results := make([]Result, len(refs))
	targets := map[target][]int{}
	order := []target{}
	for index, ref := range refs {
		results[index].Image = ref.Image
		tgt, status, message := classifyRef(ref)
		if status != "" {
			results[index].Status = status
			results[index].Message = message
			continue
		}
		if _, ok := targets[tgt]; !ok {
			order = append(order, tgt)
		}
		targets[tgt] = append(targets[tgt], index)
	}
	if len(order) == 0 {
		return results, nil
	}

	httpClient, credential, err := options.Credentials.ImageRegistryClient()
	if err != nil {
		return nil, err
	}
	client := &auth.Client{
		Client:     httpClient,
		Cache:      auth.NewCache(),
		Credential: credential,
	}
	client.SetUserAgent("drydock")
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	parallelism := max(options.Parallelism, 1)

	checked := make([]Result, len(order))
	semaphore := make(chan struct{}, parallelism)
	var wait sync.WaitGroup
	for index, tgt := range order {
		wait.Add(1)
		semaphore <- struct{}{}
		go func() {
			defer wait.Done()
			defer func() { <-semaphore }()
			checkCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			status, message := checkTarget(checkCtx, client, options.Credentials, tgt, timeout)
			checked[index] = Result{Status: status, Message: message}
		}()
	}
	wait.Wait()

	for index, tgt := range order {
		for _, refIndex := range targets[tgt] {
			results[refIndex].Status = checked[index].Status
			results[refIndex].Message = checked[index].Message
		}
	}
	return results, nil
}

// classifyRef parses ref with the kubelet's normalization: a missing
// registry is docker.io, a one-segment Docker Hub path gains library/, and
// a missing tag is latest. A digest wins over a tag, because the runtime
// pulls by digest. It returns a non-empty status when no request is needed.
func classifyRef(ref diff.ImageRef) (target, Status, string) {
	named, err := reference.ParseNormalizedNamed(ref.Image)
	if err != nil {
		return target{}, StatusInvalid, err.Error()
	}
	tagged, hasTag := named.(reference.Tagged)
	digested, hasDigest := named.(reference.Digested)
	if !ref.Workload && !hasTag && !hasDigest {
		return target{}, StatusSkipped, "no tag or digest outside a Pod template; the controller can supply the tag"
	}
	tgt := target{registry: reference.Domain(named), repository: reference.Path(named)}
	switch {
	case hasDigest:
		tgt.reference = digested.Digest().String()
	case hasTag:
		tgt.reference = tagged.Tag()
	default:
		tgt.reference = "latest"
	}
	return tgt, "", ""
}

func checkTarget(ctx context.Context, client *auth.Client, credentials ociartifact.Credentials, tgt target, timeout time.Duration) (Status, string) {
	status, message, retryWithGet := request(ctx, client, credentials, tgt, http.MethodHead, timeout)
	if retryWithGet {
		status, message, _ = request(ctx, client, credentials, tgt, http.MethodGet, timeout)
	}
	return status, message
}

// request sends one manifest request. It reports retryWithGet when a HEAD
// request was refused with 405, which a few registries answer for HEAD.
func request(ctx context.Context, client *auth.Client, credentials ociartifact.Credentials, tgt target, method string, timeout time.Duration) (Status, string, bool) {
	host := tgt.registry
	if host == "docker.io" {
		// Docker Hub serves the registry API on registry-1.docker.io. The
		// credential lookup maps this host to the key that docker login
		// writes (https://index.docker.io/v1/).
		host = "registry-1.docker.io"
	}
	scheme := "https"
	if credentials.ImageRegistryPlainHTTP(host) {
		scheme = "http"
	}
	url := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", scheme, host, tgt.repository, tgt.reference)
	ctx = auth.AppendRepositoryScope(ctx, registryReference(host, tgt), auth.ActionPull)
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return StatusUnknown, err.Error(), false
	}
	req.Header.Set("Accept", manifestAccept)
	resp, err := client.Do(req)
	if err != nil {
		return errorStatus(ctx, err, timeout)
	}
	defer resp.Body.Close()
	if method == http.MethodGet {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<20))
	}
	return statusFromCode(resp.StatusCode, method)
}

func registryReference(host string, tgt target) registry.Reference {
	return registry.Reference{Registry: host, Repository: tgt.repository, Reference: tgt.reference}
}

func statusFromCode(code int, method string) (Status, string, bool) {
	switch {
	case code == http.StatusOK:
		return StatusFound, "", false
	case code == http.StatusNotFound:
		return StatusMissing, fmt.Sprintf("HTTP %d", code), false
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return StatusDenied, fmt.Sprintf("HTTP %d; the image does not exist, or it needs credentials from --registry-config", code), false
	case code == http.StatusMethodNotAllowed && method == http.MethodHead:
		return "", "", true
	case code == http.StatusTooManyRequests:
		return StatusUnknown, fmt.Sprintf("HTTP %d; the registry rate-limited the check", code), false
	default:
		return StatusUnknown, fmt.Sprintf("HTTP %d", code), false
	}
}

// errorStatus classifies a request error. A token endpoint refusal from the
// auth client arrives as an errcode.ErrorResponse; its text can hold
// registry-written detail, so only the status code and error codes are
// kept.
func errorStatus(ctx context.Context, err error, timeout time.Duration) (Status, string, bool) {
	if response, ok := errors.AsType[*errcode.ErrorResponse](err); ok {
		status, message, _ := statusFromCode(response.StatusCode, http.MethodGet)
		if status == StatusFound {
			status, message = StatusUnknown, fmt.Sprintf("HTTP %d", response.StatusCode)
		}
		if codes := errorCodes(response.Errors); codes != "" {
			message += " (" + codes + ")"
		}
		return status, "token request: " + message, false
	}
	if errors.Is(err, auth.ErrBasicCredentialNotFound) {
		// The registry asked for Basic auth and --registry-config has no
		// entry for it: the same answer as an anonymous 401.
		status, message, _ := statusFromCode(http.StatusUnauthorized, http.MethodGet)
		return status, message, false
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return StatusUnknown, fmt.Sprintf("timed out after %s", timeout), false
	}
	if ctx.Err() != nil {
		return StatusUnknown, ctx.Err().Error(), false
	}
	return StatusUnknown, err.Error(), false
}

func errorCodes(errs errcode.Errors) string {
	codes := make([]string, 0, len(errs))
	for _, e := range errs {
		if e.Code != "" {
			codes = append(codes, e.Code)
		}
	}
	return strings.Join(codes, ", ")
}

// Diagnostics returns one diagnostic for each result that is not found or
// skipped. missing and invalid are errors. denied and unknown are warnings,
// and strict makes them errors. Results are reported once per image.
func Diagnostics(results []Result, strict bool) []diagnostic.Diagnostic {
	out := []diagnostic.Diagnostic{}
	seen := map[string]bool{}
	for _, result := range results {
		if seen[result.Image] {
			continue
		}
		seen[result.Image] = true
		var code, text string
		severity := diagnostic.SeverityWarning
		switch result.Status {
		case StatusMissing:
			code, text, severity = CodeMissing, "not found in its registry", diagnostic.SeverityError
		case StatusInvalid:
			code, text, severity = CodeInvalid, "is not a valid image reference", diagnostic.SeverityError
		case StatusDenied:
			code, text = CodeDenied, "access denied by its registry"
		case StatusUnknown:
			code, text = CodeUnknown, "could not be checked"
		case StatusFound, StatusSkipped:
			continue
		}
		if strict {
			severity = diagnostic.SeverityError
		}
		message := fmt.Sprintf("image %s %s", result.Image, text)
		if result.Message != "" {
			message += ": " + result.Message
		}
		out = append(out, diagnostic.Diagnostic{
			Code:     code,
			Severity: severity,
			Category: diagnosticCategory,
			Message:  message,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Failed reports whether diags hold an image check error. The CLI exits 2
// on it after it prints the image list.
func Failed(diags []diagnostic.Diagnostic) bool {
	for _, diag := range diags {
		if diag.Category == diagnosticCategory && diag.Severity == diagnostic.SeverityError {
			return true
		}
	}
	return false
}
