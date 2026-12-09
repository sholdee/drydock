package imagecheck

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sholdee/drydock/internal/diagnostic"
	"github.com/sholdee/drydock/internal/diff"
	"github.com/sholdee/drydock/internal/ociartifact"
	"github.com/sholdee/drydock/internal/ociartifact/ocitest"
)

const testDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

func workload(image string) diff.ImageRef { return diff.ImageRef{Image: image, Workload: true} }

func generic(image string) diff.ImageRef { return diff.ImageRef{Image: image} }

func checkOne(t *testing.T, ref diff.ImageRef, options Options) Result {
	t.Helper()
	results, err := Check(context.Background(), []diff.ImageRef{ref}, options)
	if err != nil {
		t.Fatalf("Check(%q) error = %v", ref.Image, err)
	}
	if len(results) != 1 {
		t.Fatalf("Check(%q) returned %d results, want 1", ref.Image, len(results))
	}
	return results[0]
}

func TestCheckAgainstRegistry(t *testing.T) {
	reg := ocitest.StartRegistry(t)
	digest := ocitest.PushPlainManifestsArtifact(t, reg, "team/app", "1.0.0", map[string]string{"a": "b"})
	ocitest.PushPlainManifestsArtifact(t, reg, "team/latest-only", "latest", map[string]string{"a": "b"})

	tests := []struct {
		name string
		ref  diff.ImageRef
		want Status
	}{
		{name: "tag found", ref: workload(reg.Host + "/team/app:1.0.0"), want: StatusFound},
		{name: "tag missing", ref: workload(reg.Host + "/team/app:9.9.9"), want: StatusMissing},
		{name: "repository missing", ref: workload(reg.Host + "/team/nope:1.0.0"), want: StatusMissing},
		{name: "digest found", ref: workload(reg.Host + "/team/app@" + digest), want: StatusFound},
		{name: "digest wins over a missing tag", ref: workload(reg.Host + "/team/app:9.9.9@" + digest), want: StatusFound},
		{name: "digest missing", ref: workload(reg.Host + "/team/app:1.0.0@" + testDigest), want: StatusMissing},
		{name: "workload without tag checks latest", ref: workload(reg.Host + "/team/latest-only"), want: StatusFound},
		{name: "workload without tag and no latest", ref: workload(reg.Host + "/team/app"), want: StatusMissing},
		{name: "generic field with tag is checked", ref: generic(reg.Host + "/team/app:9.9.9"), want: StatusMissing},
		{name: "generic field without tag is skipped", ref: generic(reg.Host + "/team/app"), want: StatusSkipped},
		{name: "invalid reference", ref: workload("Team/App:{{ .Values.tag }}"), want: StatusInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkOne(t, tt.ref, Options{})
			if got.Status != tt.want {
				t.Fatalf("status = %q (%s), want %q", got.Status, got.Message, tt.want)
			}
			if got.Image != tt.ref.Image {
				t.Fatalf("image = %q, want %q", got.Image, tt.ref.Image)
			}
		})
	}
}

func TestCheckRegistryConfigCredentials(t *testing.T) {
	reg := ocitest.StartRegistry(t)
	ocitest.PushPlainManifestsArtifact(t, reg, "private/app", "1.0.0", map[string]string{"a": "b"})
	reg.EnableBasicAuth("robot", "s3cret")
	ref := workload(reg.Host + "/private/app:1.0.0")

	if got := checkOne(t, ref, Options{}); got.Status != StatusDenied {
		t.Fatalf("anonymous status = %q (%s), want denied", got.Status, got.Message)
	}

	// The global --oci-username/--oci-password pair is never sent to image
	// registries.
	pair := Options{Credentials: ociartifact.Credentials{Username: "robot", Password: "s3cret"}}
	if got := checkOne(t, ref, pair); got.Status != StatusDenied {
		t.Fatalf("username/password status = %q (%s), want denied", got.Status, got.Message)
	}

	config := filepath.Join(t.TempDir(), "config.json")
	auth := base64.StdEncoding.EncodeToString([]byte("robot:s3cret"))
	if err := os.WriteFile(config, []byte(`{"auths":{"`+reg.Host+`":{"auth":"`+auth+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	withConfig := Options{Credentials: ociartifact.Credentials{RegistryConfig: config}}
	got := checkOne(t, ref, withConfig)
	if got.Status != StatusFound {
		t.Fatalf("registry config status = %q (%s), want found", got.Status, got.Message)
	}
}

func TestCheckRegistryConfigMissingFileFailsSetup(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.json")
	_, err := Check(context.Background(), []diff.ImageRef{workload("127.0.0.1:1/a:b")}, Options{Credentials: ociartifact.Credentials{RegistryConfig: missing}})
	if err == nil || !strings.Contains(err.Error(), "--registry-config") {
		t.Fatalf("error = %v, want a --registry-config error", err)
	}
}

func TestCheckNoRequestNeededSkipsSetup(t *testing.T) {
	// A broken --registry-config does not matter when nothing is sent.
	missing := filepath.Join(t.TempDir(), "nope.json")
	results, err := Check(context.Background(), []diff.ImageRef{generic("example.com/a"), workload("team/App:1")}, Options{Credentials: ociartifact.Credentials{RegistryConfig: missing}})
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if results[0].Status != StatusSkipped || results[1].Status != StatusInvalid {
		t.Fatalf("results = %+v, want skipped then invalid", results)
	}
}

func TestCheckTLSRegistryWithCAFile(t *testing.T) {
	reg := ocitest.StartTLSRegistry(t)
	ocitest.PushPlainManifestsArtifact(t, reg, "team/app", "1.0.0", map[string]string{"a": "b"})
	got := checkOne(t, workload(reg.Host+"/team/app:1.0.0"), Options{Credentials: ociartifact.Credentials{CAFile: reg.CAFilePath(t)}})
	if got.Status != StatusFound {
		t.Fatalf("status = %q (%s), want found", got.Status, got.Message)
	}
}

// fakeRegistry answers manifest requests with a fixed status and counts
// them by method.
type fakeRegistry struct {
	mu       sync.Mutex
	requests map[string]int
	paths    []string
}

func startFakeRegistry(t *testing.T, handle func(w http.ResponseWriter, r *http.Request)) (*fakeRegistry, string) {
	t.Helper()
	fake := &fakeRegistry{requests: map[string]int{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		fake.mu.Lock()
		fake.requests[r.Method]++
		fake.paths = append(fake.paths, r.URL.Path)
		fake.mu.Unlock()
		handle(w, r)
	}))
	t.Cleanup(server.Close)
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return fake, parsed.Host
}

func TestCheckStatusCodes(t *testing.T) {
	tests := []struct {
		code int
		want Status
	}{
		{code: http.StatusUnauthorized, want: StatusDenied},
		{code: http.StatusForbidden, want: StatusDenied},
		{code: http.StatusTeapot, want: StatusUnknown},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.code), func(t *testing.T) {
			_, host := startFakeRegistry(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.code)
			})
			got := checkOne(t, workload(host+"/team/app:1"), Options{})
			if got.Status != tt.want {
				t.Fatalf("status = %q (%s), want %q", got.Status, got.Message, tt.want)
			}
		})
	}
}

func TestStatusFromCode(t *testing.T) {
	tests := []struct {
		code   int
		method string
		want   Status
		retry  bool
	}{
		{code: 200, method: http.MethodHead, want: StatusFound},
		{code: 404, method: http.MethodHead, want: StatusMissing},
		{code: 401, method: http.MethodHead, want: StatusDenied},
		{code: 403, method: http.MethodHead, want: StatusDenied},
		{code: 429, method: http.MethodHead, want: StatusUnknown},
		{code: 503, method: http.MethodHead, want: StatusUnknown},
		{code: 405, method: http.MethodHead, retry: true},
		{code: 405, method: http.MethodGet, want: StatusUnknown},
	}
	for _, tt := range tests {
		status, message, retry := statusFromCode(tt.code, tt.method)
		if status != tt.want || retry != tt.retry {
			t.Errorf("statusFromCode(%d, %s) = %q, %v; want %q, %v", tt.code, tt.method, status, retry, tt.want, tt.retry)
		}
		if tt.code == 429 && !strings.Contains(message, "rate-limited") {
			t.Errorf("429 message = %q, want a rate-limit hint", message)
		}
	}
}

func TestCheckFallsBackToGetWhenHeadIsRefused(t *testing.T) {
	fake, host := startFakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_, _ = w.Write([]byte("{}"))
	})
	got := checkOne(t, workload(host+"/team/app:1"), Options{})
	if got.Status != StatusFound {
		t.Fatalf("status = %q (%s), want found", got.Status, got.Message)
	}
	if fake.requests[http.MethodHead] != 1 || fake.requests[http.MethodGet] != 1 {
		t.Fatalf("requests = %v, want one HEAD and one GET", fake.requests)
	}
}

func TestCheckDeduplicatesNormalizedReferences(t *testing.T) {
	fake, host := startFakeRegistry(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	refs := []diff.ImageRef{
		workload(host + "/team/app"),
		workload(host + "/team/app:latest"),
		generic(host + "/team/app:latest"),
		workload(host + "/team/other:1"),
	}
	results, err := Check(context.Background(), refs, Options{Parallelism: 4})
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	for index, result := range results {
		if result.Status != StatusFound || result.Image != refs[index].Image {
			t.Fatalf("results[%d] = %+v, want found for %q", index, result, refs[index].Image)
		}
	}
	if fake.requests[http.MethodHead] != 2 {
		t.Fatalf("HEAD requests = %d (%v), want 2", fake.requests[http.MethodHead], fake.paths)
	}
}

func TestCheckTimeout(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	_, host := startFakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	got := checkOne(t, workload(host+"/team/app:1"), Options{Timeout: 50 * time.Millisecond})
	if got.Status != StatusUnknown || !strings.Contains(got.Message, "timed out") {
		t.Fatalf("result = %+v, want unknown with a timeout message", got)
	}
}

func TestDiagnostics(t *testing.T) {
	results := []Result{
		{Image: "a:1", Status: StatusFound},
		{Image: "b:1", Status: StatusMissing, Message: "HTTP 404"},
		{Image: "b:1", Status: StatusMissing, Message: "HTTP 404"},
		{Image: "c:1", Status: StatusDenied, Message: "HTTP 401"},
		{Image: "d:1", Status: StatusUnknown, Message: "timed out after 30s"},
		{Image: "BAD", Status: StatusInvalid, Message: "bad"},
		{Image: "e", Status: StatusSkipped},
	}
	diags := Diagnostics(results, false)
	want := []struct {
		code     string
		severity diagnostic.Severity
	}{
		{CodeMissing, diagnostic.SeverityError},
		{CodeDenied, diagnostic.SeverityWarning},
		{CodeUnknown, diagnostic.SeverityWarning},
		{CodeInvalid, diagnostic.SeverityError},
	}
	if len(diags) != len(want) {
		t.Fatalf("diagnostics = %+v, want %d", diags, len(want))
	}
	for index, w := range want {
		if diags[index].Code != w.code || diags[index].Severity != w.severity || diags[index].Category != "image" {
			t.Errorf("diags[%d] = %+v, want %s %s", index, diags[index], w.code, w.severity)
		}
	}
	if !strings.Contains(diags[0].Message, "b:1") || !strings.Contains(diags[0].Message, "HTTP 404") {
		t.Errorf("missing message = %q", diags[0].Message)
	}
	if !Failed(diags) {
		t.Error("Failed() = false, want true")
	}

	strict := Diagnostics(results, true)
	for _, diag := range strict {
		if diag.Severity != diagnostic.SeverityError {
			t.Errorf("strict %s severity = %s, want error", diag.Code, diag.Severity)
		}
	}

	warnings := Diagnostics([]Result{{Image: "c:1", Status: StatusDenied}}, false)
	if Failed(warnings) {
		t.Error("Failed() on warnings = true, want false")
	}
	if Diagnostics([]Result{{Image: "a", Status: StatusFound}}, true) != nil {
		t.Error("Diagnostics() for found images is not nil")
	}
}
