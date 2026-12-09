package praction

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func runOutputs(t *testing.T, workDir string) map[string]string {
	t.Helper()
	outputs := map[string]string{}
	for line := range strings.SplitSeq(readFile(t, filepath.Join(filepath.Dir(workDir), "github-output")), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			outputs[key] = value
		}
	}
	return outputs
}

func runLog(t *testing.T, workDir string) string {
	t.Helper()
	return readFile(t, filepath.Join(filepath.Dir(workDir), "run-output.txt"))
}

// The check runs once per run: in the image comment's markdown run when the
// image comment is on, and in the gate run otherwise.
func TestRunPassesCheckImagesToExactlyOneImageDiffInvocation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	for _, tc := range []struct {
		commentMode string
		wantOutput  string
	}{
		{commentMode: "both", wantOutput: "-o markdown"},
		{commentMode: "images", wantOutput: "-o markdown"},
		{commentMode: "diff", wantOutput: "-o name"},
		{commentMode: "none", wantOutput: "-o name"},
	} {
		t.Run(tc.commentMode, func(t *testing.T) {
			workDir := runCommentScenario(t, commentScenario{
				commentMode: tc.commentMode,
				imageOutput: true,
				runTest:     true,
				checkImages: true,
			})

			var checked []string
			for line := range strings.SplitSeq(readFile(t, filepath.Join(workDir, "drydock-args.txt")), "\n") {
				if !strings.Contains(line, "--check-images") {
					continue
				}
				if !strings.Contains(line, "diff images") {
					t.Fatalf("--check-images passed to a non-image invocation: %q", line)
				}
				checked = append(checked, line)
			}
			if len(checked) != 1 || !strings.Contains(checked[0], tc.wantOutput) {
				t.Fatalf("invocations with --check-images = %q, want exactly one with %q", checked, tc.wantOutput)
			}
			outputs := runOutputs(t, workDir)
			if outputs["image-check-status"] != "passed" || outputs["failed"] != "false" {
				t.Fatalf("outputs = %v, want image-check-status=passed failed=false", outputs)
			}
		})
	}
}

func TestRunOmitsCheckImagesWhenInputFalse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	workDir := runCommentScenario(t, commentScenario{imageOutput: true})

	if args := readFile(t, filepath.Join(workDir, "drydock-args.txt")); strings.Contains(args, "--check-images") {
		t.Fatalf("drydock args contain --check-images with the input off:\n%s", args)
	}
	if got := runOutputs(t, workDir)["image-check-status"]; got != "off" {
		t.Fatalf("image-check-status = %q, want off", got)
	}
}

func TestRunMissingImageCommentsAndReportsFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	workDir := runCommentScenario(t, commentScenario{
		commentMode: "images",
		imageOutput: true,
		checkImages: true,
		imageCheck:  "missing",
	})

	outputs := runOutputs(t, workDir)
	for key, want := range map[string]string{
		"failed":             "true",
		"image-check-status": "failed",
		"images-comment":     "true",
		"has-images":         "true",
	} {
		if outputs[key] != want {
			t.Fatalf("output %s = %q, want %q (outputs %v)", key, outputs[key], want, outputs)
		}
	}
	comment := readFile(t, filepath.Join(workDir, "images-comment.md"))
	if !strings.Contains(comment, "| added | `example/app:v2` | missing |") {
		t.Fatalf("images comment = %q, want the missing status row", comment)
	}
	if log := runLog(t, workDir); !strings.Contains(log, "drydock image check failed.") {
		t.Fatalf("run log = %q, want the image check failure line", log)
	}
}

func TestRunMissingImageWithoutImageCommentFailsInGateRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	workDir := runCommentScenario(t, commentScenario{
		commentMode: "none",
		imageOutput: true,
		checkImages: true,
		imageCheck:  "missing",
	})

	outputs := runOutputs(t, workDir)
	if outputs["failed"] != "true" || outputs["image-check-status"] != "failed" {
		t.Fatalf("outputs = %v, want failed=true image-check-status=failed", outputs)
	}
	if log := runLog(t, workDir); !strings.Contains(log, "error image.missing") {
		t.Fatalf("run log = %q, want the image.missing diagnostic", log)
	}
}

func TestRunDeniedImageWarnsWithoutFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	workDir := runCommentScenario(t, commentScenario{
		commentMode: "none",
		imageOutput: true,
		checkImages: true,
		imageCheck:  "denied",
	})

	outputs := runOutputs(t, workDir)
	if outputs["failed"] != "false" || outputs["image-check-status"] != "passed" {
		t.Fatalf("outputs = %v, want failed=false image-check-status=passed", outputs)
	}
	if log := runLog(t, workDir); !strings.Contains(log, "warning image.denied") {
		t.Fatalf("run log = %q, want the image.denied warning", log)
	}
}

func TestRunDiffRenderErrorPostsFailureNote(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	workDir := runCommentScenario(t, commentScenario{
		commentMode:     "diff",
		commentEmpty:    true,
		githubEnv:       true,
		diffRenderError: true,
	})

	outputs := runOutputs(t, workDir)
	if outputs["failed"] != "true" || outputs["diff-comment"] != "true" {
		t.Fatalf("outputs = %v, want failed=true diff-comment=true", outputs)
	}
	comment := readFile(t, filepath.Join(workDir, "diff-comment.md"))
	if !strings.Contains(comment, "drydock could not produce this report. See the [workflow run log](https://github.example.test/example/repo/actions/runs/12345)") {
		t.Fatalf("diff comment = %q, want the failure note with the run link", comment)
	}
	if strings.Contains(comment, "No rendered manifest differences detected.") {
		t.Fatalf("diff comment = %q, must not claim an empty diff after a failure", comment)
	}
}

func TestRunImageRenderErrorPostsFailureNoteWithoutCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	workDir := runCommentScenario(t, commentScenario{
		commentMode:      "images",
		commentEmpty:     true,
		checkImages:      true,
		imageRenderError: true,
	})

	outputs := runOutputs(t, workDir)
	for key, want := range map[string]string{
		"failed":             "true",
		"image-check-status": "not-run",
		"images-comment":     "true",
	} {
		if outputs[key] != want {
			t.Fatalf("output %s = %q, want %q (outputs %v)", key, outputs[key], want, outputs)
		}
	}
	comment := readFile(t, filepath.Join(workDir, "images-comment.md"))
	if !strings.Contains(comment, "## drydock image diff") || !strings.Contains(comment, "drydock could not produce this report.") {
		t.Fatalf("images comment = %q, want the failure note", comment)
	}
	if args := readFile(t, filepath.Join(workDir, "drydock-args.txt")); strings.Count(args, "diff images") != 1 {
		t.Fatalf("the markdown image run must not start after the gate failed:\n%s", args)
	}
}

// pr comment cannot delete a comment, so a failure must not start a new
// comment: a note on a PR that later passes with no differences would never
// be replaced.
func TestRunFailureWithoutDifferencesStartsNoComment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	workDir := runCommentScenario(t, commentScenario{
		commentMode:      "both",
		diffRenderError:  true,
		imageRenderError: true,
		checkImages:      true,
	})

	outputs := runOutputs(t, workDir)
	for key, want := range map[string]string{
		"failed":             "true",
		"diff-comment":       "false",
		"images-comment":     "false",
		"image-check-status": "not-run",
	} {
		if outputs[key] != want {
			t.Fatalf("output %s = %q, want %q (outputs %v)", key, outputs[key], want, outputs)
		}
	}
}

func TestRunRejectsCheckImagesInputConflicts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{
			name: "offline",
			env:  []string{"DRYDOCK_INPUT_OFFLINE=true"},
			want: "check-images needs registry access and cannot be used with offline.",
		},
		{
			name: "no image diff",
			env:  []string{"DRYDOCK_INPUT_RUN_IMAGE_DIFF=false"},
			want: "check-images needs run-image-diff to be true.",
		},
		{
			name: "not a bool",
			env:  []string{"DRYDOCK_INPUT_CHECK_IMAGES=yes"},
			want: "check-images must be true or false, got 'yes'.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			workDir := filepath.Join(tmp, "work")
			outputPath := filepath.Join(tmp, "github-output")
			writeExecutable(t, filepath.Join(tmp, "drydock"), `#!/usr/bin/env bash
echo "drydock must not run" >&2
exit 2
`)
			env := setEnv(defaultRunEnv(tmp, workDir, outputPath), "DRYDOCK_INPUT_CHECK_IMAGES", "true")
			for _, entry := range tc.env {
				key, value, _ := strings.Cut(entry, "=")
				env = setEnv(env, key, value)
			}
			cmd := exec.Command("bash", "run.sh")
			cmd.Dir = "."
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("run.sh error = nil, want the %s rejection\n%s", tc.name, out)
			}
			if !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "drydock must not run") {
				t.Fatalf("run.sh output = %q, want only %q", out, tc.want)
			}
		})
	}
}

// Every failure kind follows the same contract: run.sh exits 0, records
// failed=true, and still writes the comments, so the action's last step fails
// the job after the comments post.
func TestRunFailuresStillWriteCommentsAndReportFailed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell action tests require bash")
	}

	for _, tc := range []struct {
		name     string
		scenario commentScenario
		comments []string
	}{
		{
			name:     "render test failure",
			scenario: commentScenario{runTest: true, testFails: true, diffOutput: true, imageOutput: true},
			comments: []string{"diff-comment.md", "images-comment.md"},
		},
		{
			name:     "fail-on-diff",
			scenario: commentScenario{failOnDiff: true, diffOutput: true},
			comments: []string{"diff-comment.md"},
		},
		{
			name:     "fail-on-image-diff",
			scenario: commentScenario{failOnImageDiff: true, imageOutput: true},
			comments: []string{"images-comment.md"},
		},
		{
			name:     "missing image with diff comments only",
			scenario: commentScenario{commentMode: "diff", diffOutput: true, imageOutput: true, checkImages: true, imageCheck: "missing"},
			comments: []string{"diff-comment.md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workDir := runCommentScenario(t, tc.scenario)
			if got := runOutputs(t, workDir)["failed"]; got != "true" {
				t.Fatalf("failed output = %q, want true", got)
			}
			for _, comment := range tc.comments {
				if body := readFile(t, filepath.Join(workDir, comment)); !strings.HasPrefix(body, "## drydock") {
					t.Fatalf("%s = %q, want a drydock comment", comment, body)
				}
			}
		})
	}
}
