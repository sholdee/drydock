package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sholdee/drydock/internal/app"
	"github.com/sholdee/drydock/internal/diagnostic"
	"github.com/sholdee/drydock/internal/imagecheck"
	"github.com/sholdee/drydock/internal/ociartifact/ocitest"
)

// executeCLI runs the root command and returns its error instead of failing
// the test, for commands that exit nonzero on purpose.
func executeCLI(t *testing.T, args ...string) (cliCommandResult, error) {
	t.Helper()
	cmd := NewRootCommand(VersionInfo{})
	var stdout, stderr bytes.Buffer
	cmd.SetArgs(args)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	return cliCommandResult{Stdout: stdout.String(), Stderr: stderr.String()}, err
}

func assertExitCode(t *testing.T, err error, want int, result cliCommandResult) {
	t.Helper()
	var exit ExitError
	if !errors.As(err, &exit) || exit.Code != want {
		t.Fatalf("error = %v, want exit code %d\nstdout:\n%s\nstderr:\n%s", err, want, result.Stdout, result.Stderr)
	}
}

func TestGetImagesCheckImagesFound(t *testing.T) {
	reg := ocitest.StartRegistry(t)
	ocitest.PushPlainManifestsArtifact(t, reg, "team/app", "1.0.0", map[string]string{"a": "b"})
	root := t.TempDir()
	image := reg.Host + "/team/app:1.0.0"
	writeImageAppForCLI(t, root, image)

	result := runCLI(t, "get", "images", "--path", root, "--check-images", "-o", "json")
	var images []map[string]any
	if err := json.Unmarshal([]byte(result.Stdout), &images); err != nil {
		t.Fatalf("json.Unmarshal() error = %v\noutput:\n%s", err, result.Stdout)
	}
	if len(images) != 1 || images[0]["image"] != image || images[0]["status"] != "found" {
		t.Fatalf("images = %#v, want %s found", images, image)
	}
	if _, ok := images[0]["message"]; ok {
		t.Fatalf("images[0] = %#v, want no message for a found image", images[0])
	}
	assertStderrEmpty(t, result)
}

func TestGetImagesCheckImagesMissingExitsTwoAfterOutput(t *testing.T) {
	reg := ocitest.StartRegistry(t)
	root := t.TempDir()
	image := reg.Host + "/team/app:9.9.9"
	writeImageAppForCLI(t, root, image)

	result, err := executeCLI(t, "get", "images", "--path", root, "--check-images")
	assertExitCode(t, err, 2, result)
	for _, want := range []string{"IMAGE", "STATUS", image, "missing"} {
		if !strings.Contains(result.Stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, result.Stdout)
		}
	}
	if !strings.Contains(result.Stderr, imagecheck.CodeMissing) || !strings.Contains(result.Stderr, image) {
		t.Fatalf("stderr = %q, want an %s diagnostic for %s", result.Stderr, imagecheck.CodeMissing, image)
	}
}

func TestGetImagesWithoutCheckHasNoStatus(t *testing.T) {
	root := t.TempDir()
	writeImageAppForCLI(t, root, "ghcr.io/example/demo:v1")

	result := runCLI(t, "get", "images", "--path", root, "-o", "json")
	if strings.Contains(result.Stdout, "status") {
		t.Fatalf("stdout = %s, want no status without --check-images", result.Stdout)
	}
}

func TestCheckImagesRejectsOffline(t *testing.T) {
	root := t.TempDir()
	writeImageAppForCLI(t, root, "ghcr.io/example/demo:v1")
	for _, args := range [][]string{
		{"get", "images", "--path", root},
		{"diff", "images", "--path-orig", root, "--path", root},
	} {
		result, err := executeCLI(t, append(args, "--check-images", "--offline")...)
		if err == nil || !strings.Contains(err.Error(), "--check-images") || !strings.Contains(err.Error(), "--offline") {
			t.Fatalf("%v: error = %v, want a --check-images/--offline conflict\nstderr:\n%s", args, err, result.Stderr)
		}
	}
}

func TestDiffImagesCheckImagesChecksAddedImagesOnly(t *testing.T) {
	reg := ocitest.StartRegistry(t)
	ocitest.PushPlainManifestsArtifact(t, reg, "team/app", "1.0.0", map[string]string{"a": "b"})
	root := t.TempDir()
	left := filepath.Join(root, "left")
	right := filepath.Join(root, "right")
	// The removed image does not exist either; only the added one is checked.
	writeImageAppForCLI(t, left, reg.Host+"/team/app:0.0.1")
	writeImageAppForCLI(t, right, reg.Host+"/team/app:1.0.0")

	result := runCLI(t, "diff", "images", "--path-orig", left, "--path", right, "--check-images", "--exit-code=false", "-o", "json")
	var payload struct {
		Added  []string            `json:"added"`
		Checks []imagecheck.Result `json:"checks"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &payload); err != nil {
		t.Fatalf("json.Unmarshal() error = %v\noutput:\n%s", err, result.Stdout)
	}
	want := []imagecheck.Result{{Image: reg.Host + "/team/app:1.0.0", Status: imagecheck.StatusFound}}
	if len(payload.Checks) != 1 || payload.Checks[0] != want[0] {
		t.Fatalf("checks = %#v, want %#v", payload.Checks, want)
	}
	assertStderrEmpty(t, result)
}

func TestDiffImagesCheckImagesMissingExitsTwo(t *testing.T) {
	reg := ocitest.StartRegistry(t)
	root := t.TempDir()
	left := filepath.Join(root, "left")
	right := filepath.Join(root, "right")
	image := reg.Host + "/team/app:2.0.0"
	writeImageAppForCLI(t, left, reg.Host+"/team/app:1.0.0")
	writeImageAppForCLI(t, right, image)

	result, err := executeCLI(t, "diff", "images", "--path-orig", left, "--path", right, "--check-images", "-o", "markdown")
	assertExitCode(t, err, 2, result)
	for _, want := range []string{"| Change | Image | Status |", "| added | `" + image + "` | missing |", "| removed | `" + reg.Host + "/team/app:1.0.0` |  |", "not found in its registry: HTTP 404"} {
		if !strings.Contains(result.Stdout, want) {
			t.Fatalf("stdout missing %q:\n%s", want, result.Stdout)
		}
	}
}

func TestDiffImagesJSONOmitsChecksWithoutFlag(t *testing.T) {
	recorder := &recordingCLIOrchestrator{diffImagesResult: app.ImageDiffResult{Added: []string{"example/app:v2"}}}
	result := runCLIWithDependencies(t, Dependencies{Orchestrator: recorder}, "diff", "images", "--path-orig", "left", "--path", "right", "-o", "json", "--exit-code=false")
	if strings.Contains(result.Stdout, "checks") {
		t.Fatalf("stdout = %s, want no checks key", result.Stdout)
	}
}

func TestDiffImagesJSONKeepsEmptyChecksWhenCheckRan(t *testing.T) {
	recorder := &recordingCLIOrchestrator{diffImagesResult: app.ImageDiffResult{Checks: []imagecheck.Result{}}}
	result := runCLIWithDependencies(t, Dependencies{Orchestrator: recorder}, "diff", "images", "--path-orig", "left", "--path", "right", "--check-images", "-o", "json")
	if !strings.Contains(result.Stdout, `"checks": []`) {
		t.Fatalf("stdout = %s, want an empty checks list", result.Stdout)
	}
}

func TestDiffImagesCheckWarningsDoNotFail(t *testing.T) {
	recorder := &recordingCLIOrchestrator{diffImagesResult: app.ImageDiffResult{
		Added:  []string{"example/app:v2"},
		Checks: []imagecheck.Result{{Image: "example/app:v2", Status: imagecheck.StatusDenied}},
		Diagnostics: []diagnostic.Diagnostic{{
			Code: imagecheck.CodeDenied, Severity: diagnostic.SeverityWarning, Category: "image", Message: "image example/app:v2 access denied",
		}},
	}}
	result := runCLIWithDependencies(t, Dependencies{Orchestrator: recorder}, "diff", "images", "--path-orig", "left", "--path", "right", "--check-images", "--exit-code=false")
	if !strings.Contains(result.Stderr, imagecheck.CodeDenied) {
		t.Fatalf("stderr = %q, want the denied warning", result.Stderr)
	}
	if !recorder.diffImagesRequests[0].CheckImages {
		t.Fatal("DiffImages request has CheckImages false, want true")
	}
}
