package drydock

import (
	"context"
	"strings"
	"testing"

	"github.com/sholdee/drydock/internal/ociartifact/ocitest"
)

func TestDiffImagesCheckImages(t *testing.T) {
	reg := ocitest.StartRegistry(t)
	ocitest.PushPlainManifestsArtifact(t, reg, "team/app", "1.0.0", map[string]string{"a": "b"})
	left, right := writeImageDiffTrees(t, reg.Host+"/team/app:0.1.0", reg.Host+"/team/app:2.0.0")

	result, err := DiffImages(context.Background(), Config{
		PathOrig:    left,
		Path:        right,
		ChangedOnly: new(false),
		CheckImages: true,
	})
	if err != nil {
		t.Fatalf("DiffImages() error = %v, want a failed check to leave the diff valid", err)
	}
	want := ImageCheck{Image: reg.Host + "/team/app:2.0.0", Status: ImageCheckMissing, Message: "HTTP 404"}
	if len(result.Checks) != 1 || result.Checks[0] != want {
		t.Fatalf("Checks = %#v, want [%#v]", result.Checks, want)
	}
	found := false
	for _, diag := range result.Diagnostics {
		if diag.Code == "image.missing" && diag.Severity == "error" && strings.Contains(diag.Message, want.Image) {
			found = true
		}
	}
	if !found {
		t.Fatalf("Diagnostics = %#v, want an image.missing error", result.Diagnostics)
	}
}

func TestDiffImagesWithoutCheckImagesHasNilChecks(t *testing.T) {
	left, right := writeImageDiffTrees(t, "repo/demo:v1", "repo/demo:v2")
	result, err := DiffImages(context.Background(), Config{PathOrig: left, Path: right, ChangedOnly: new(false)})
	if err != nil {
		t.Fatalf("DiffImages() error = %v", err)
	}
	if result.Checks != nil {
		t.Fatalf("Checks = %#v, want nil", result.Checks)
	}
}

func TestDiffImagesCheckImagesRejectsOffline(t *testing.T) {
	left, right := writeImageDiffTrees(t, "repo/demo:v1", "repo/demo:v2")
	_, err := DiffImages(context.Background(), Config{PathOrig: left, Path: right, ChangedOnly: new(false), CheckImages: true, Offline: true})
	if err == nil || !strings.Contains(err.Error(), "--offline") {
		t.Fatalf("DiffImages() error = %v, want an offline conflict", err)
	}
}
