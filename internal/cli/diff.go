package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/sholdee/drydock/internal/app"
	cliformat "github.com/sholdee/drydock/internal/format"
	"github.com/sholdee/drydock/internal/imagecheck"
	"github.com/sholdee/drydock/internal/report"
	"github.com/sholdee/drydock/internal/report/diffhtml"
	"github.com/sholdee/drydock/internal/report/dyffreport"
	"github.com/sholdee/drydock/internal/source"
	"github.com/spf13/cobra"
)

const (
	diffColorAuto   = "auto"
	diffColorAlways = "always"
	diffColorNever  = "never"
)

func newDiffCommand(info VersionInfo, deps Dependencies) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "diff",
		Short: "Diff rendered desired manifests",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return fmt.Errorf("%s requires a subcommand", cmd.CommandPath())
		},
	}

	cmd.AddCommand(newDiffAppsCommand(info, deps), newDiffAppCommand(info, deps), newDiffImagesCommand(info, deps))
	return cmd
}

func newDiffAppsCommand(info VersionInfo, deps Dependencies) *cobra.Command {
	appsFlags := defaultCommonFlags()
	appsFlags.parallelism = defaultRenderAppsParallelism()
	appsFlags.engineFingerprint = engineFingerprintFromVersionInfo(info)
	appsColor := diffColorAuto
	appsMarkdownMaxBytes := report.DefaultMaxBytes
	appsMarkdownDiagnostics := string(report.DiagnosticsModeAll)
	appsMarkdownDiffStyle := string(report.DiffStyleUnified)
	appsForceOpenDetails := false
	appsRawOutputFile := ""
	appsHTMLOutputFile := ""
	apps := &cobra.Command{
		Use:   "apps",
		Short: "Diff all Applications",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			output, err := parseDiffOutput(appsFlags.output, "diff apps")
			if err != nil {
				return err
			}
			markdownDiagnostics, err := parseDiffMarkdownFlags(output, appsMarkdownMaxBytes, appsMarkdownDiagnostics)
			if err != nil {
				return err
			}
			markdownDiffStyle, err := parseDiffMarkdownStyle(output, appsMarkdownDiffStyle)
			if err != nil {
				return err
			}
			colorMode, err := parseDiffColorMode(appsColor)
			if err != nil {
				return err
			}
			request, err := diffRequestWithSelector(cmd, appsFlags)
			if err != nil {
				return err
			}
			result, err := deps.Orchestrator.DiffApps(context.Background(), request)
			diagnosticColor := deps.isTerminal(cmd.ErrOrStderr())
			if err != nil {
				if renderErr := renderDiagnosticsWithColor(cmd.ErrOrStderr(), result.Diagnostics, diagnosticColor); renderErr != nil {
					return renderErr
				}
				return err
			}
			diffColor := (output == diffOutputUnified || output == diffOutputDyff) && shouldColorDiffOutput(colorMode, deps, cmd.OutOrStdout())
			return renderDiffResult(cmd, result, !appsFlags.exitCode, output, diffColor, diagnosticColor, appsRawOutputFile, appsHTMLOutputFile, appsMarkdownMaxBytes, markdownDiagnostics, markdownDiffStyle, appsForceOpenDetails)
		},
	}
	bindCommonFlags(apps, &appsFlags)
	bindSelectorFlag(apps, &appsFlags)
	bindDiffPathFlag(apps, &appsFlags)
	bindChangedOnlyFlags(apps, &appsFlags)
	bindDiffExitFlag(apps, &appsFlags)
	bindDiffFormattingFlags(apps, &appsFlags)
	bindDiffRefFlags(apps, &appsFlags)
	bindChangedOnlyPathFilterFlags(apps, &appsFlags)
	bindShowIgnoredFieldsFlag(apps, &appsFlags)
	bindDiffColorFlag(apps, &appsColor)
	bindDiffReportFileFlags(apps, &appsMarkdownMaxBytes, &appsMarkdownDiagnostics, &appsMarkdownDiffStyle, &appsForceOpenDetails, &appsRawOutputFile, &appsHTMLOutputFile)

	return apps
}

func newDiffAppCommand(info VersionInfo, deps Dependencies) *cobra.Command {
	appFlags := defaultCommonFlags()
	appFlags.parallelism = defaultRenderAppsParallelism()
	appFlags.engineFingerprint = engineFingerprintFromVersionInfo(info)
	appColor := diffColorAuto
	appMarkdownMaxBytes := report.DefaultMaxBytes
	appMarkdownDiagnostics := string(report.DiagnosticsModeAll)
	appMarkdownDiffStyle := string(report.DiffStyleUnified)
	appForceOpenDetails := false
	appRawOutputFile := ""
	appHTMLOutputFile := ""
	appCmd := &cobra.Command{
		Use:   "app NAME",
		Short: "Diff one Application",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			output, err := parseDiffOutput(appFlags.output, "diff app")
			if err != nil {
				return err
			}
			markdownDiagnostics, err := parseDiffMarkdownFlags(output, appMarkdownMaxBytes, appMarkdownDiagnostics)
			if err != nil {
				return err
			}
			markdownDiffStyle, err := parseDiffMarkdownStyle(output, appMarkdownDiffStyle)
			if err != nil {
				return err
			}
			colorMode, err := parseDiffColorMode(appColor)
			if err != nil {
				return err
			}
			repoMaps, err := parseRepoMaps(appFlags.repoMaps)
			if err != nil {
				return err
			}
			result, err := deps.Orchestrator.DiffApp(context.Background(), app.DiffAppRequest{
				Name:        args[0],
				DiffRequest: diffRequestFromFlags(cmd, appFlags, repoMaps),
			})
			diagnosticColor := deps.isTerminal(cmd.ErrOrStderr())
			if err != nil {
				if renderErr := renderDiagnosticsWithColor(cmd.ErrOrStderr(), result.Diagnostics, diagnosticColor); renderErr != nil {
					return renderErr
				}
				return err
			}
			diffColor := (output == diffOutputUnified || output == diffOutputDyff) && shouldColorDiffOutput(colorMode, deps, cmd.OutOrStdout())
			return renderDiffResult(cmd, result, !appFlags.exitCode, output, diffColor, diagnosticColor, appRawOutputFile, appHTMLOutputFile, appMarkdownMaxBytes, markdownDiagnostics, markdownDiffStyle, appForceOpenDetails)
		},
	}
	bindCommonFlags(appCmd, &appFlags)
	bindIgnoredSelectorFlag(appCmd, &appFlags)
	bindDiffPathFlag(appCmd, &appFlags)
	bindChangedOnlyFlags(appCmd, &appFlags)
	bindDiffExitFlag(appCmd, &appFlags)
	bindDiffFormattingFlags(appCmd, &appFlags)
	bindDiffRefFlags(appCmd, &appFlags)
	bindShowIgnoredFieldsFlag(appCmd, &appFlags)
	bindDiffColorFlag(appCmd, &appColor)
	bindDiffReportFileFlags(appCmd, &appMarkdownMaxBytes, &appMarkdownDiagnostics, &appMarkdownDiffStyle, &appForceOpenDetails, &appRawOutputFile, &appHTMLOutputFile)

	return appCmd
}

func newDiffImagesCommand(info VersionInfo, deps Dependencies) *cobra.Command {
	imagesFlags := defaultCommonFlags()
	imagesFlags.parallelism = defaultRenderAppsParallelism()
	imagesFlags.engineFingerprint = engineFingerprintFromVersionInfo(info)
	imagesColor := diffColorAuto
	imagesMarkdownMaxBytes := report.DefaultMaxBytes
	imagesMarkdownDiagnostics := string(report.DiagnosticsModeAll)
	checkImages := false
	images := &cobra.Command{
		Use:   "images",
		Short: "Diff rendered image references",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			output, err := parseImageDiffOutput(imagesFlags.output)
			if err != nil {
				return err
			}
			markdownDiagnostics, err := parseDiffMarkdownFlags(output, imagesMarkdownMaxBytes, imagesMarkdownDiagnostics)
			if err != nil {
				return err
			}
			colorMode, err := parseDiffColorMode(imagesColor)
			if err != nil {
				return err
			}
			request, err := diffRequestWithSelector(cmd, imagesFlags)
			if err != nil {
				return err
			}
			request.CheckImages = checkImages
			result, err := deps.Orchestrator.DiffImages(context.Background(), request)
			diagnosticColor := deps.isTerminal(cmd.ErrOrStderr())
			if err != nil {
				if renderErr := renderDiagnosticsWithColor(cmd.ErrOrStderr(), result.Diagnostics, diagnosticColor); renderErr != nil {
					return renderErr
				}
				return err
			}
			diffColor := output == diffOutputUnified && shouldColorDiffOutput(colorMode, deps, cmd.OutOrStdout())
			return renderImageDiffResult(cmd, result, !imagesFlags.exitCode, output, diffColor, diagnosticColor, imagesMarkdownMaxBytes, markdownDiagnostics)
		},
	}
	bindCommonFlags(images, &imagesFlags)
	bindSelectorFlag(images, &imagesFlags)
	bindDiffPathFlag(images, &imagesFlags)
	bindChangedOnlyFlags(images, &imagesFlags)
	bindDiffExitFlag(images, &imagesFlags)
	bindDiffFormattingFlags(images, &imagesFlags)
	bindDiffRefFlags(images, &imagesFlags)
	bindChangedOnlyPathFilterFlags(images, &imagesFlags)
	bindDiffColorFlag(images, &imagesColor)
	bindDiffMarkdownMaxBytesFlag(images, &imagesMarkdownMaxBytes)
	bindDiffMarkdownDiagnosticsFlag(images, &imagesMarkdownDiagnostics)
	bindCheckImagesFlag(images, &checkImages, "added image")

	return images
}

// bindCheckImagesFlag binds --check-images. scope names what is checked.
func bindCheckImagesFlag(cmd *cobra.Command, checkImages *bool, scope string) {
	cmd.Flags().BoolVar(checkImages, "check-images", *checkImages,
		"check that each "+scope+" exists in its registry with a manifest HEAD request; missing images fail the run (needs network, so not with --offline; credentials come only from --registry-config, never --oci-username/--oci-password)")
}

type imageDiffOutput struct {
	Added     []string `json:"added" yaml:"added"`
	Removed   []string `json:"removed" yaml:"removed"`
	Unchanged []string `json:"unchanged" yaml:"unchanged"`
	// Checks is present only with --check-images.
	Checks *[]imagecheck.Result `json:"checks,omitempty" yaml:"checks,omitempty"`
}

func diffRequestFromFlags(cmd *cobra.Command, flags commonFlags, repoMaps []source.RepoMap) app.DiffRequest {
	return requestOptionsFromFlags(commandAwareFlags(cmd, flags), repoMaps).Diff()
}

// diffRequestWithSelector is diffRequestFromFlags for the fleet diff
// commands: it also parses -l/--selector into DiffRequest.LabelSelector, so
// the diff renders only the selected Applications on each side.
func diffRequestWithSelector(cmd *cobra.Command, flags commonFlags) (app.DiffRequest, error) {
	selector, err := parseApplicationSelector(flags.selector)
	if err != nil {
		return app.DiffRequest{}, err
	}
	repoMaps, err := parseRepoMaps(flags.repoMaps)
	if err != nil {
		return app.DiffRequest{}, err
	}
	request := diffRequestFromFlags(cmd, flags, repoMaps)
	request.LabelSelector = selector
	return request, nil
}

func bindDiffColorFlag(cmd *cobra.Command, colorMode *string) {
	cmd.Flags().StringVar(colorMode, "color", *colorMode, "color diff output: auto, always, or never")
}

func bindDiffReportFileFlags(cmd *cobra.Command, markdownMaxBytes *int, markdownDiagnostics, markdownDiffStyle *string, forceOpenDetails *bool, rawOutputFile, htmlOutputFile *string) {
	bindDiffMarkdownMaxBytesFlag(cmd, markdownMaxBytes)
	bindDiffMarkdownDiagnosticsFlag(cmd, markdownDiagnostics)
	cmd.Flags().StringVar(markdownDiffStyle, "markdown-diff-style", *markdownDiffStyle,
		"markdown report diff body style: unified (unified diff) or dyff (dyff GitHub-style report); raw and HTML report files stay unified")
	cmd.Flags().BoolVar(forceOpenDetails, "force-open-details", *forceOpenDetails, "open every application diff block; without this flag a single application is open and several stay collapsed")
	cmd.Flags().StringVar(rawOutputFile, "raw-output-file", *rawOutputFile, "write full uncolored unified diff output to this file")
	cmd.Flags().StringVar(htmlOutputFile, "html-output-file", *htmlOutputFile, "write full static HTML diff report to this file")
}

func bindDiffMarkdownMaxBytesFlag(cmd *cobra.Command, markdownMaxBytes *int) {
	cmd.Flags().IntVar(markdownMaxBytes, "markdown-max-bytes", *markdownMaxBytes,
		fmt.Sprintf("maximum markdown output bytes; 0 disables the limit, positive values must be at least %d", report.MinPositiveMaxByte))
}

func bindDiffMarkdownDiagnosticsFlag(cmd *cobra.Command, markdownDiagnostics *string) {
	cmd.Flags().StringVar(markdownDiagnostics, "markdown-diagnostics", *markdownDiagnostics,
		"markdown report diagnostics detail: all (errors open, warnings collapsed), errors, or none")
}

// parseDiffMarkdownStyle validates the markdown-only diff style flag; like the
// other markdown flags it is ignored for non-markdown outputs.
func parseDiffMarkdownStyle(output, value string) (report.DiffStyle, error) {
	if output != diffOutputMarkdown {
		return report.DiffStyleUnified, nil
	}
	return report.ParseDiffStyle(value)
}

// parseDiffMarkdownFlags validates the markdown-only flags and returns the
// parsed diagnostics mode; non-markdown outputs skip validation and get the
// default mode because the report is never rendered.
func parseDiffMarkdownFlags(output string, markdownMaxBytes int, markdownDiagnostics string) (report.DiagnosticsMode, error) {
	if output != diffOutputMarkdown {
		return report.DiagnosticsModeAll, nil
	}
	if markdownMaxBytes < 0 {
		return "", fmt.Errorf("markdown max bytes must be greater than or equal to zero")
	}
	if markdownMaxBytes > 0 && markdownMaxBytes < report.MinPositiveMaxByte {
		return "", fmt.Errorf("markdown max bytes must be zero or at least %d", report.MinPositiveMaxByte)
	}
	return report.ParseDiagnosticsMode(markdownDiagnostics)
}

func parseDiffColorMode(value string) (string, error) {
	mode := strings.TrimSpace(value)
	if mode == "" {
		return diffColorAuto, nil
	}
	switch mode {
	case diffColorAuto, diffColorAlways, diffColorNever:
		return mode, nil
	default:
		return "", fmt.Errorf("color must be auto, always, or never, got %q", value)
	}
}

func shouldColorDiffOutput(mode string, deps Dependencies, w io.Writer) bool {
	switch mode {
	case diffColorAlways:
		return true
	case diffColorNever:
		return false
	default:
		return deps.isTerminal(w)
	}
}

func renderDiffResult(cmd *cobra.Command, result app.DiffResult, disableDiffExitCode bool, output string, diffColor, diagnosticColor bool, rawOutputFile, htmlOutputFile string, markdownMaxBytes int, markdownDiagnostics report.DiagnosticsMode, markdownDiffStyle report.DiffStyle, forceOpenDetails bool) error {
	if err := writeDiffSideOutputs(cmd.ErrOrStderr(), result, output, diagnosticColor, rawOutputFile, htmlOutputFile); err != nil {
		return err
	}
	if err := writeDiffCommandOutput(cmd.OutOrStdout(), result, output, diffColor, markdownMaxBytes, markdownDiagnostics, markdownDiffStyle, forceOpenDetails); err != nil {
		return err
	}
	return diffResultExitError(result, disableDiffExitCode)
}

func writeDiffSideOutputs(stderr io.Writer, result app.DiffResult, output string, diagnosticColor bool, rawOutputFile, htmlOutputFile string) error {
	if output != diffOutputMarkdown {
		if err := renderDiagnosticsWithColor(stderr, result.Diagnostics, diagnosticColor); err != nil {
			return err
		}
	}
	if rawOutputFile != "" {
		if err := os.WriteFile(rawOutputFile, []byte(report.RawUnifiedDiff(result.Results)), 0o644); err != nil {
			return fmt.Errorf("write raw diff output: %w", err)
		}
	}
	if htmlOutputFile != "" {
		if err := writeHTMLDiffOutput(htmlOutputFile, result); err != nil {
			return err
		}
	}
	return nil
}

func writeDiffCommandOutput(w io.Writer, result app.DiffResult, output string, diffColor bool, markdownMaxBytes int, markdownDiagnostics report.DiagnosticsMode, markdownDiffStyle report.DiffStyle, forceOpenDetails bool) error {
	switch output {
	case diffOutputUnified:
		return writeUnifiedDiffOutput(w, result, diffColor)
	case diffOutputDyff:
		return dyffreport.Write(w, result.Results, diffColor)
	case diffOutputMarkdown:
		_, err := report.WriteDiffMarkdown(w, result, report.MarkdownOptions{MaxBytes: markdownMaxBytes, Diagnostics: markdownDiagnostics, DiffStyle: markdownDiffStyle, ForceOpenDetails: forceOpenDetails})
		return err
	case string(cliformat.OutputJSON), string(cliformat.OutputYAML):
		return writeStructuredOutput(w, output, result.Results)
	default:
		return fmt.Errorf("unsupported output %q for diff", output)
	}
}

func writeUnifiedDiffOutput(w io.Writer, result app.DiffResult, diffColor bool) error {
	for _, item := range result.Results {
		if _, err := fmt.Fprint(w, colorizeUnifiedDiff(item.Diff, diffColor)); err != nil {
			return err
		}
	}
	return nil
}

func diffResultExitError(result app.DiffResult, disableDiffExitCode bool) error {
	code := exitCode(nil, disableDiffExitCode, len(result.Results) > 0)
	if code != 0 {
		return ExitError{Code: code}
	}
	return nil
}

func writeHTMLDiffOutput(path string, result app.DiffResult) error {
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("write HTML diff output: %w", err)
	}
	if err := diffhtml.Write(file, result, diffhtml.Options{}); err != nil {
		_ = file.Close()
		return fmt.Errorf("write HTML diff output: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("write HTML diff output: %w", err)
	}
	return nil
}

func renderImageDiffResult(cmd *cobra.Command, result app.ImageDiffResult, disableDiffExitCode bool, output string, diffColor, diagnosticColor bool, markdownMaxBytes int, markdownDiagnostics report.DiagnosticsMode) error {
	if output != diffOutputMarkdown {
		if err := renderDiagnosticsWithColor(cmd.ErrOrStderr(), result.Diagnostics, diagnosticColor); err != nil {
			return err
		}
	}
	if err := writeImageDiffOutput(cmd.OutOrStdout(), result, output, diffColor, markdownMaxBytes, markdownDiagnostics); err != nil {
		return err
	}
	code := exitCode(nil, disableDiffExitCode, len(result.Added) > 0 || len(result.Removed) > 0)
	if imagecheck.Failed(result.Diagnostics) {
		code = 2
	}
	if code != 0 {
		return ExitError{Code: code}
	}
	return nil
}

func writeImageDiffOutput(w io.Writer, result app.ImageDiffResult, output string, diffColor bool, markdownMaxBytes int, markdownDiagnostics report.DiagnosticsMode) error {
	switch output {
	case diffOutputUnified:
		return writeUnifiedImageDiff(w, result, diffColor)
	case string(cliformat.OutputJSON), string(cliformat.OutputYAML):
		payload := imageDiffOutput{
			Added:     cloneStringSlice(result.Added),
			Removed:   cloneStringSlice(result.Removed),
			Unchanged: cloneStringSlice(result.Unchanged),
		}
		if result.Checks != nil {
			checks := slices.Clone(result.Checks)
			payload.Checks = &checks
		}
		return writeStructuredOutput(w, output, payload)
	case string(cliformat.OutputName):
		return cliformat.Name(w, result.Added)
	case diffOutputMarkdown:
		_, err := report.WriteImageDiffMarkdown(w, result, report.MarkdownOptions{MaxBytes: markdownMaxBytes, Diagnostics: markdownDiagnostics})
		return err
	default:
		return fmt.Errorf("unsupported output %q for diff images", output)
	}
}

func writeUnifiedImageDiff(w io.Writer, result app.ImageDiffResult, color bool) error {
	for _, image := range result.Removed {
		if _, err := fmt.Fprint(w, colorizeDiffLine(fmt.Sprintf("- %s\n", image), color)); err != nil {
			return err
		}
	}
	for _, image := range result.Added {
		if _, err := fmt.Fprint(w, colorizeDiffLine(fmt.Sprintf("+ %s\n", image), color)); err != nil {
			return err
		}
	}
	return nil
}

func colorizeUnifiedDiff(text string, color bool) string {
	if !color || text == "" {
		return text
	}
	var builder strings.Builder
	builder.Grow(len(text))
	for _, line := range strings.SplitAfter(text, "\n") {
		builder.WriteString(colorizeDiffLine(line, true))
	}
	return builder.String()
}

func colorizeDiffLine(line string, color bool) string {
	if !color || line == "" {
		return line
	}
	body := line
	trailingNewline := ""
	if before, ok := strings.CutSuffix(body, "\n"); ok {
		body = before
		trailingNewline = "\n"
	}
	if body == "" {
		return line
	}
	switch {
	case strings.HasPrefix(body, "--- "), strings.HasPrefix(body, "-"):
		return "\x1b[31m" + body + "\x1b[0m" + trailingNewline
	case strings.HasPrefix(body, "+++ "), strings.HasPrefix(body, "+"):
		return "\x1b[32m" + body + "\x1b[0m" + trailingNewline
	case strings.HasPrefix(body, "@@"):
		return "\x1b[36m" + body + "\x1b[0m" + trailingNewline
	default:
		return line
	}
}

func cloneStringSlice(values []string) []string {
	return append([]string{}, values...)
}
