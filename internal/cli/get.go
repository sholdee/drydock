package cli

import (
	"context"
	"fmt"
	"sort"
	"strings"

	argoappv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/sholdee/drydock/internal/app"
	"github.com/sholdee/drydock/internal/diagnostic"
	"github.com/sholdee/drydock/internal/diff"
	cliformat "github.com/sholdee/drydock/internal/format"
	"github.com/sholdee/drydock/internal/imagecheck"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/labels"
)

func newGetCommand(info VersionInfo, deps Dependencies) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "get",
		Short: "List discovered Argo CD objects",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return fmt.Errorf("%s requires a subcommand", cmd.CommandPath())
		},
	}

	appsFlags := defaultCommonFlags()
	appsFlags.output = string(cliformat.OutputTable)
	appsFlags.parallelism = defaultRenderAppsParallelism()
	appsFlags.engineFingerprint = engineFingerprintFromVersionInfo(info)
	apps := &cobra.Command{
		Use:   "apps",
		Short: "List Applications",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			output, err := cliformat.ParseOutput(appsFlags.output)
			if err != nil {
				return err
			}
			selector, err := parseApplicationSelector(appsFlags.selector)
			if err != nil {
				return err
			}
			repoMaps, err := parseRepoMaps(appsFlags.repoMaps)
			if err != nil {
				return err
			}
			result, err := deps.Orchestrator.ListApplications(context.Background(), buildRequestFromFlags(cmd, appsFlags, repoMaps))
			if err != nil {
				if renderErr := renderDiagnostics(cmd.ErrOrStderr(), result.Diagnostics); renderErr != nil {
					return renderErr
				}
				return err
			}
			applications := filterApplicationsBySelector(result.Applications, selector)
			result.Diagnostics = append(result.Diagnostics, selectorNoMatchDiagnostics(selector, len(applications))...)
			if err := renderDiagnostics(cmd.ErrOrStderr(), result.Diagnostics); err != nil {
				return err
			}
			return renderGetApps(cmd, output, applications)
		},
	}
	bindCommonFlags(apps, &appsFlags)
	bindSelectorFlag(apps, &appsFlags)

	imagesFlags := defaultCommonFlags()
	imagesFlags.output = string(cliformat.OutputTable)
	imagesFlags.parallelism = defaultRenderAppsParallelism()
	imagesFlags.engineFingerprint = engineFingerprintFromVersionInfo(info)
	checkImages := false
	images := &cobra.Command{
		Use:   "images",
		Short: "List rendered image references",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			output, err := cliformat.ParseOutput(imagesFlags.output)
			if err != nil {
				return err
			}
			selector, err := parseApplicationSelector(imagesFlags.selector)
			if err != nil {
				return err
			}
			repoMaps, err := parseRepoMaps(imagesFlags.repoMaps)
			if err != nil {
				return err
			}
			buildRequest := buildRequestFromFlags(cmd, imagesFlags, repoMaps)
			if err := app.ValidateImageCheck(checkImages, buildRequest.Offline); err != nil {
				return err
			}
			buildResult, err := deps.Orchestrator.BuildSelection(context.Background(), buildRequest, func(apps []argoappv1.Application) []argoappv1.Application {
				return filterApplicationsBySelector(apps, selector)
			})
			if err == nil {
				buildResult.Diagnostics = append(buildResult.Diagnostics, selectorNoMatchDiagnostics(selector, len(buildResult.Applications))...)
			}
			if renderErr := renderDiagnostics(cmd.ErrOrStderr(), buildResult.Diagnostics); renderErr != nil {
				return renderErr
			}
			if err != nil {
				return err
			}
			refs := imageRefsFromBuild(buildResult)
			if !checkImages {
				return renderGetImages(cmd, output, refs, nil)
			}
			return checkAndRenderGetImages(cmd, output, refs, buildRequest)
		},
	}
	bindCommonFlags(images, &imagesFlags)
	bindSelectorFlag(images, &imagesFlags)
	bindCheckImagesFlag(images, &checkImages, "rendered image")

	cmd.AddCommand(apps, images)
	return cmd
}

func renderGetApps(cmd *cobra.Command, output cliformat.Output, applications []argoappv1.Application) error {
	projections := applicationProjections(applications)
	switch output {
	case cliformat.OutputTable:
		return cliformat.Table(cmd.OutOrStdout(), []cliformat.Column{
			{Header: "NAMESPACE", Key: "namespace"},
			{Header: "NAME", Key: "name"},
			{Header: "PROJECT", Key: "project"},
			{Header: "DESTINATION", Key: "destination"},
			{Header: "SOURCES", Key: "sources"},
		}, applicationTableRows(projections))
	case cliformat.OutputName:
		return cliformat.Name(cmd.OutOrStdout(), applicationNames(applications))
	case cliformat.OutputJSON:
		return cliformat.JSON(cmd.OutOrStdout(), projections)
	case cliformat.OutputYAML:
		return cliformat.YAMLMulti(cmd.OutOrStdout(), anySlice(projections))
	default:
		return fmt.Errorf("unsupported output %q", output)
	}
}

// checkAndRenderGetImages runs --check-images for get images: diagnostics
// go to stderr, the list with statuses to stdout, and an image check error
// exits 2 after the list is printed.
func checkAndRenderGetImages(cmd *cobra.Command, output cliformat.Output, refs []diff.ImageRef, buildRequest app.BuildRequest) error {
	checks, err := imagecheck.Check(context.Background(), refs, imagecheck.Options{
		Credentials: buildRequest.OCICredentials,
		Parallelism: buildRequest.Parallelism,
	})
	if err != nil {
		return err
	}
	checkDiagnostics := imagecheck.Diagnostics(checks, buildRequest.Strict)
	if err := renderDiagnostics(cmd.ErrOrStderr(), checkDiagnostics); err != nil {
		return err
	}
	if err := renderGetImages(cmd, output, refs, checks); err != nil {
		return err
	}
	if imagecheck.Failed(checkDiagnostics) {
		return ExitError{Code: 2}
	}
	return nil
}

// renderGetImages prints the image list. checks, when not nil, holds one
// check result per ref and adds a STATUS column and status/message fields.
func renderGetImages(cmd *cobra.Command, output cliformat.Output, refs []diff.ImageRef, checks []imagecheck.Result) error {
	images := make([]string, 0, len(refs))
	for _, ref := range refs {
		images = append(images, ref.Image)
	}
	switch output {
	case cliformat.OutputTable:
		columns := []cliformat.Column{{Header: "IMAGE", Key: "image"}}
		if checks != nil {
			columns = append(columns, cliformat.Column{Header: "STATUS", Key: "status"})
		}
		return cliformat.Table(cmd.OutOrStdout(), columns, imageTableRows(images, checks))
	case cliformat.OutputName:
		return cliformat.Name(cmd.OutOrStdout(), images)
	case cliformat.OutputJSON:
		return cliformat.JSON(cmd.OutOrStdout(), imageProjections(images, checks))
	case cliformat.OutputYAML:
		return cliformat.YAMLMulti(cmd.OutOrStdout(), anySlice(imageProjections(images, checks)))
	default:
		return fmt.Errorf("unsupported output %q", output)
	}
}

func parseApplicationSelector(raw string) (labels.Selector, error) {
	if strings.TrimSpace(raw) == "" {
		return labels.Everything(), nil
	}
	selector, err := labels.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid selector %q: %w", raw, err)
	}
	return selector, nil
}

func filterApplicationsBySelector(applications []argoappv1.Application, selector labels.Selector) []argoappv1.Application {
	if selector == nil {
		selector = labels.Everything()
	}
	filtered := make([]argoappv1.Application, 0, len(applications))
	for _, application := range applications {
		if selector.Matches(labels.Set(application.Labels)) {
			filtered = append(filtered, application)
		}
	}
	return sortApplications(filtered)
}

// applicationSelectorFunc returns the app.ApplicationSelector that keeps the
// Applications whose metadata labels match selector, or nil when selector
// selects every Application.
func applicationSelectorFunc(selector labels.Selector) app.ApplicationSelector {
	if selector == nil || selector.Empty() {
		return nil
	}
	return func(applications []argoappv1.Application) []argoappv1.Application {
		return filterApplicationsBySelector(applications, selector)
	}
}

// selectorNoMatchDiagnostics returns the selector.no-match warning when
// selector narrows the Applications and selected, the number of
// Applications it kept, is zero. Without the warning, an empty result would
// look like an empty repository or, for a diff, like no change.
func selectorNoMatchDiagnostics(selector labels.Selector, selected int) []diagnostic.Diagnostic {
	if selector == nil || selector.Empty() || selected > 0 {
		return nil
	}
	return []diagnostic.Diagnostic{app.SelectorNoMatchDiagnostic(selector)}
}

func sortApplications(applications []argoappv1.Application) []argoappv1.Application {
	out := append([]argoappv1.Application(nil), applications...)
	sort.Slice(out, func(i, j int) bool {
		left := qualifiedApplicationName(out[i])
		right := qualifiedApplicationName(out[j])
		return left < right
	})
	return out
}

func applicationProjections(applications []argoappv1.Application) []map[string]any {
	sorted := sortApplications(applications)
	out := make([]map[string]any, 0, len(sorted))
	for _, application := range sorted {
		out = append(out, map[string]any{
			"namespace": application.Namespace,
			"name":      application.Name,
			"project":   application.Spec.GetProject(),
			"destination": map[string]string{
				"name":      application.Spec.Destination.Name,
				"server":    application.Spec.Destination.Server,
				"namespace": application.Spec.Destination.Namespace,
			},
			"sources": sourceSummary(application),
		})
	}
	return out
}

func applicationTableRows(applications []map[string]any) []map[string]string {
	rows := make([]map[string]string, 0, len(applications))
	for _, application := range applications {
		rows = append(rows, map[string]string{
			"namespace":   stringValue(application["namespace"]),
			"name":        stringValue(application["name"]),
			"project":     stringValue(application["project"]),
			"destination": destinationTableValue(application["destination"]),
			"sources":     sourcesTableValue(application["sources"]),
		})
	}
	return rows
}

func applicationNames(applications []argoappv1.Application) []string {
	sorted := sortApplications(applications)
	names := make([]string, 0, len(sorted))
	for _, application := range sorted {
		names = append(names, qualifiedApplicationName(application))
	}
	return names
}

func qualifiedApplicationName(application argoappv1.Application) string {
	if application.Namespace == "" {
		return application.Name
	}
	return application.Namespace + "/" + application.Name
}

func sourceSummary(application argoappv1.Application) []map[string]string {
	sources := applicationSources(application)
	out := make([]map[string]string, 0, len(sources))
	for _, source := range sources {
		summary := map[string]string{
			"repoURL":        source.RepoURL,
			"targetRevision": source.TargetRevision,
		}
		if source.Path != "" {
			summary["path"] = source.Path
		}
		if source.Chart != "" {
			summary["chart"] = source.Chart
		}
		if source.Ref != "" {
			summary["ref"] = source.Ref
		}
		out = append(out, summary)
	}
	return out
}

// applicationSources returns the sources that Argo CD compares
// (ApplicationSpec.GetSources): the sync source alone for an Application
// with spec.sourceHydrator, else spec.sources, else spec.source.
func applicationSources(application argoappv1.Application) []argoappv1.ApplicationSource {
	return append([]argoappv1.ApplicationSource(nil), application.Spec.GetSources()...)
}

func destinationTableValue(value any) string {
	destination, ok := value.(map[string]string)
	if !ok {
		return ""
	}
	target := destination["name"]
	if target == "" {
		target = destination["server"]
	}
	if namespace := destination["namespace"]; namespace != "" {
		if target == "" {
			return namespace
		}
		return target + "/" + namespace
	}
	return target
}

func sourcesTableValue(value any) string {
	sources, ok := value.([]map[string]string)
	if !ok {
		return ""
	}
	parts := make([]string, 0, len(sources))
	for _, source := range sources {
		part := source["path"]
		if part == "" {
			part = source["chart"]
		}
		if part == "" {
			part = source["ref"]
		}
		if revision := source["targetRevision"]; revision != "" {
			part += "@" + revision
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ",")
}

func stringValue(value any) string {
	out, _ := value.(string)
	return out
}

func imageProjections(images []string, checks []imagecheck.Result) []map[string]any {
	out := make([]map[string]any, 0, len(images))
	for index, image := range images {
		projection := map[string]any{"image": image}
		if checks != nil {
			projection["status"] = string(checks[index].Status)
			if checks[index].Message != "" {
				projection["message"] = checks[index].Message
			}
		}
		out = append(out, projection)
	}
	return out
}

func imageTableRows(images []string, checks []imagecheck.Result) []map[string]string {
	rows := make([]map[string]string, 0, len(images))
	for index, image := range images {
		row := map[string]string{"image": image}
		if checks != nil {
			row["status"] = string(checks[index].Status)
		}
		rows = append(rows, row)
	}
	return rows
}

func imageRefsFromBuild(result app.BuildResult) []diff.ImageRef {
	docs := make([]diff.Document, 0, len(result.Manifests))
	for _, manifest := range result.Manifests {
		if manifest.Object == nil {
			continue
		}
		body, err := cliformat.MarshalYAML(manifest.Object.Object)
		if err != nil {
			continue
		}
		docs = append(docs, diff.Document{Body: string(body)})
	}
	return diff.ExtractImageRefs(docs)
}

func anySlice[T any](values []T) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}
