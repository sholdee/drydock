package render

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sholdee/drydock/internal/cacheevent"
	"github.com/sholdee/drydock/internal/chart"
	"github.com/sholdee/drydock/internal/diagnostic"
	goyaml "go.yaml.in/yaml/v3"
	"sigs.k8s.io/kustomize/api/konfig"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/api/types"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	sigsyaml "sigs.k8s.io/yaml"
)

type KustomizeRenderer struct{}

func (KustomizeRenderer) Render(ctx context.Context, source ResolvedSource, opts RenderOptions) ([]Manifest, []diagnostic.Diagnostic, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if opts.KustomizeSpecError != nil {
		return nil, nil, opts.KustomizeSpecError
	}
	diags := sourceKustomizeDiagnostics(opts)
	buildSettings, err := kustomizeBuildSettingsFor(opts)
	if err != nil {
		return nil, nil, err
	}
	manifests, renderDiags, err := renderKustomizeBuild(ctx, source, opts, buildSettings)
	if err != nil {
		return nil, nil, err
	}
	diags = append(diags, renderDiags...)
	discarded, err := kustomizeOutputDiscarded(buildSettings)
	if err != nil {
		return nil, nil, err
	}
	if discarded {
		// kustomize builds first and then writes, so a build error still
		// fails the source.
		return nil, append(diags, kustomizeOutputDiscardedDiagnostic(buildSettings)), nil
	}
	return manifests, diags, nil
}

// renderKustomizeBuild runs the build of a source with its flags.
func renderKustomizeBuild(ctx context.Context, source ResolvedSource, opts RenderOptions, buildSettings kustomizeBuildSettings) ([]Manifest, []diagnostic.Diagnostic, error) {
	var diags []diagnostic.Diagnostic

	root, err := sourceRoot(source)
	if err != nil {
		return nil, nil, err
	}

	_, graph, err := collectKustomizeGraph(ctx, source.RepoRoot, root, kustomizeRenderWalk)
	if err != nil {
		return nil, nil, err
	}
	// Generator-bearing kustomizations always take the prepared-workspace
	// path: generator classification and ksops-compat emulation happen in
	// prepareKustomizationDir, so the plain path must be unreachable for them.
	if kustomizeGraphHasHelmCharts(graph) || hasAcquirableRemoteKustomizeGraphRefs(graph) || kustomizeGraphHasGenerators(graph) || needsKustomizeTransformerPrep(graph, opts, buildSettings) {
		manifests, renderDiags, err := renderKustomizeWithPreparedWorkspace(ctx, source, graph, opts, buildSettings)
		return manifests, append(diags, renderDiags...), err
	}
	if hasKustomizeSourceMutations(opts) {
		manifests, renderDiags, err := renderKustomizeWithPreparedWorkspace(ctx, source, graph, opts, buildSettings)
		return manifests, append(diags, renderDiags...), err
	}

	manifests, renderDiags, err := renderPlainKustomize(ctx, source, root, buildSettings, opts)
	return manifests, append(diags, renderDiags...), err
}

// KustomizationFileNames is the ordered list of kustomization file name
// variants that kustomize recognizes, in resolution precedence order.
// selectLocalRenderer in the app package uses this list for source-type
// classification; kustomize_input_digest uses it for the optional-variant
// digest paths. The two lists must stay identical — this export is the
// single source of truth.
var KustomizationFileNames = []string{"kustomization.yaml", "kustomization.yml", "Kustomization"}

// kustomizationFileNames is the package-internal alias retained for callers
// within this package.
var kustomizationFileNames = KustomizationFileNames

// renderPlainKustomize runs krusty and reads its output as the Argo CD
// repo-server reads the output of kustomize build (util/kustomize/
// kustomize.go:419 at v3.6.1, then GenerateManifests). See
// DecodeGeneratedOutput. opts gives TrackManifest and KeepOutputLineBreak.
func renderPlainKustomize(ctx context.Context, source ResolvedSource, root string, settings kustomizeBuildSettings, opts RenderOptions) ([]Manifest, []diagnostic.Diagnostic, error) {
	manifestPath, err := validateKustomizeGraph(ctx, source.RepoRoot, root)
	if err != nil {
		return nil, nil, err
	}

	options := krusty.MakeDefaultOptions()
	options.LoadRestrictions = settings.LoadRestrictions
	// Without --reorder, the kustomize binary sorts in the legacy order
	// (getFlagReorderOutput). krusty.MakeDefaultOptions keeps the resource
	// order instead.
	options.Reorder = settings.Reorder
	options.AddManagedbyLabel = settings.AddManagedbyLabel
	kustomizer := krusty.MakeKustomizer(options)
	resMap, err := kustomizer.Run(filesys.MakeFsOnDisk(), root)
	if err != nil {
		return nil, nil, fmt.Errorf("kustomize build %s: %w", root, kustomizeDirectoryPluginError(err, opts, settings))
	}
	if err := setKustomizeManagedByLabel(resMap, root, settings); err != nil {
		return nil, nil, fmt.Errorf("kustomize build %s: %w", root, err)
	}

	rendered, err := resMap.AsYaml()
	if err != nil {
		return nil, nil, fmt.Errorf("kustomize build %s: serialize manifests: %w", root, err)
	}

	decode := DecodeGeneratedOutput
	if opts.KeepOutputLineBreak {
		decode = decodeGeneratedStream
	}
	out, err := decode(manifestPath, rendered, opts.TrackManifest)
	if err != nil {
		return nil, nil, err
	}
	return out, nil, nil
}

func kustomizeGraphHasHelmCharts(graph []kustomizeGraphNode) bool {
	for _, node := range graph {
		if len(node.Kustomization.HelmCharts) != 0 {
			return true
		}
	}
	return false
}

func hasAcquirableRemoteKustomizeGraphRefs(graph []kustomizeGraphNode) bool {
	for _, node := range graph {
		if slices.ContainsFunc(node.Kustomization.Resources, isAcquirableRemoteKustomizeResource) {
			return true
		}
		if slices.ContainsFunc(node.Kustomization.Components, isAcquirableRemoteKustomizeResource) {
			return true
		}
		if hasAcquirableRemoteKustomizePathRefs(node.Kustomization) {
			return true
		}
	}
	return false
}

//nolint:gocyclo // Mirrors Kustomize's path-bearing field surface explicitly.
func hasAcquirableRemoteKustomizePathRefs(kustomization types.Kustomization) bool {
	if isAcquirableRemoteKustomizePathRef(kustomization.OpenAPI["path"]) {
		return true
	}
	if slices.ContainsFunc(kustomization.Configurations, isAcquirableRemoteKustomizePathRef) {
		return true
	}
	if slices.ContainsFunc(kustomization.Generators, isAcquirableRemoteKustomizePathRef) {
		return true
	}
	if slices.ContainsFunc(kustomization.Transformers, isAcquirableRemoteKustomizePathRef) {
		return true
	}
	if slices.ContainsFunc(kustomization.Validators, isAcquirableRemoteKustomizePathRef) {
		return true
	}
	if slices.ContainsFunc(kustomization.Crds, isAcquirableRemoteKustomizePathRef) {
		return true
	}
	for _, replacement := range kustomization.Replacements {
		if isAcquirableRemoteKustomizePathRef(replacement.Path) {
			return true
		}
	}
	for _, patch := range kustomization.Patches {
		if isAcquirableRemoteKustomizePathRef(patch.Path) {
			return true
		}
	}

	for _, patch := range kustomization.PatchesJson6902 { //nolint:staticcheck // Kustomize still accepts patchesJson6902; scan it for remote refs.
		if isAcquirableRemoteKustomizePathRef(patch.Path) {
			return true
		}
	}

	for _, patch := range kustomization.PatchesStrategicMerge { //nolint:staticcheck // Kustomize still accepts patchesStrategicMerge; scan it for remote refs.
		ref := string(patch)
		if !isInlineStrategicMergePatch(ref) && isAcquirableRemoteKustomizePathRef(ref) {
			return true
		}
	}
	for _, generator := range kustomization.ConfigMapGenerator {
		if hasAcquirableRemoteGeneratorRefs(generator.KvPairSources) {
			return true
		}
	}
	for _, generator := range kustomization.SecretGenerator {
		if hasAcquirableRemoteGeneratorRefs(generator.KvPairSources) {
			return true
		}
	}
	return false
}

func hasAcquirableRemoteGeneratorRefs(sources types.KvPairSources) bool {
	for _, source := range sources.FileSources {
		if isAcquirableRemoteKustomizePathRef(generatorFileSourcePath(source)) {
			return true
		}
	}
	return slices.ContainsFunc(sources.EnvSources, isAcquirableRemoteKustomizePathRef)
}

func isAcquirableRemoteKustomizePathRef(ref string) bool {
	_, _, ok, err := remoteRequestForKustomizeRef(ref)
	return err == nil && ok
}

func renderKustomizeHelmCharts(ctx context.Context, tempRepoRoot, tempSourceRoot, valueFilesBaseDir, namespaceFallback, chartHome string, graphIndex int, helmCharts []types.HelmChart, buildSettings kustomizeBuildSettings, opts RenderOptions) ([]string, error) {
	acquirer := opts.ChartAcquirer
	if acquirer == nil {
		acquirer = chart.DefaultAcquirer{}
	}

	// kustomize configures every generator of a kustomization before it
	// runs any (KustTarget.runGenerators, api/internal/target/kusttarget.go
	// at kustomize/api v0.21.3), so the argument checks of every entry come
	// before the chart and values errors of the first one.
	loader := kustomizeValuesFileLoader{repoRoot: tempRepoRoot, dir: tempSourceRoot, rootOnly: buildSettings.LoadRestrictions != types.LoadRestrictionsNone}
	capabilities, err := configureKustomizeHelmCharts(loader, buildSettings, helmCharts)
	if err != nil {
		return nil, err
	}
	generatedResources := make([]string, 0, len(helmCharts))
	for i, helmChart := range helmCharts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		baseName := safeGeneratedKustomizeHelmBaseName(helmChart.Name, helmChart.Version)
		generatedName := fmt.Sprintf("%03d-%03d-%s", graphIndex, i, baseName)
		chartRel, err := resolveKustomizeHelmChart(ctx, tempRepoRoot, tempSourceRoot, chartHome, generatedName, helmChart, opts, acquirer)
		if err != nil {
			return nil, err
		}
		if err := requireKustomizeHelmDefaultValuesFile(tempRepoRoot, chartRel, chartHome, helmChart); err != nil {
			return nil, err
		}
		if err := loader.checkValuesFile(helmChart, chartHome); err != nil {
			return nil, err
		}
		helmChart, err = literalKustomizeHelmValuesFiles(tempSourceRoot, helmChart)
		if err != nil {
			return nil, err
		}

		helmOpts, err := renderOptionsForKustomizeHelmChart(ctx, helmChart, *capabilities[i], tempRepoRoot, tempSourceRoot, chartRel, valueFilesBaseDir, namespaceFallback, generatedName, opts, acquirer)
		if err != nil {
			return nil, err
		}

		rendered, _, err := (HelmRenderer{}).Render(ctx, ResolvedSource{
			RepoRoot: tempRepoRoot,
			Path:     chartRel,
		}, helmOpts)
		if err != nil {
			return nil, err
		}
		if len(rendered) == 0 {
			continue
		}

		generatedResource := filepath.ToSlash(filepath.Join(".drydock", "helm", generatedName+".yaml"))
		if err := writeGeneratedHelmManifests(tempSourceRoot, generatedResource, rendered); err != nil {
			return nil, err
		}
		generatedResources = append(generatedResources, generatedResource)
	}
	return generatedResources, nil
}

func resolveKustomizeHelmChart(ctx context.Context, tempRepoRoot, tempSourceRoot, chartHome, generatedName string, helmChart types.HelmChart, opts RenderOptions, acquirer chart.Acquirer) (string, error) {
	if chartRel, ok, err := resolveLocalKustomizeHelmChart(tempRepoRoot, tempSourceRoot, chartHome, helmChart); ok || err != nil {
		return chartRel, err
	}
	if helmChart.Repo == "" {
		return "", fmt.Errorf("kustomize helm chart %q has no local chart and no repo", helmChart.Name)
	}

	request := chart.Request{
		Repository: helmChart.Repo,
		Name:       helmChart.Name,
		Version:    helmChart.Version,
		Kind:       ChartRepositoryKind(helmChart.Repo, opts.OCIChartRepositories),
	}
	result, err := acquirer.Acquire(ctx, request, chart.Options{
		CacheDir:       opts.ChartCacheDir,
		Offline:        opts.OfflineCharts,
		Refresh:        opts.RefreshCharts,
		MaxAge:         opts.ChartCacheMaxAge,
		ForbiddenRoots: append([]string(nil), opts.ChartForbiddenRoots...),
		Credentials:    opts.ChartCredentials,
	})
	if err != nil {
		recordChartCacheEvent(opts, request, err, chart.Result{})
		return "", fmt.Errorf("acquire kustomize helm chart %s: %s", helmChart.Name, redactKustomizeChartAcquireError(err, request.Repository, opts.ChartCredentials))
	}
	recordChartCacheEvent(opts, request, nil, result)

	chartRel := filepath.ToSlash(filepath.Join(".drydock", "charts", generatedName))
	chartDst, err := generatedKustomizeWorkspacePath(tempRepoRoot, chartRel)
	if err != nil {
		return "", err
	}
	if err := copyRegularTree(result.ChartDir, chartDst); err != nil {
		return "", fmt.Errorf("copy acquired helm chart %s: %w", helmChart.Name, err)
	}
	return chartRel, nil
}

func redactKustomizeChartAcquireError(err error, repository string, credentials chart.ChartCredentials) string {
	if err == nil {
		return ""
	}
	return cacheevent.RedactEventError(
		err.Error(),
		cacheevent.RedactTarget(repository),
		[]string{repository},
		chartSensitiveValues(credentials)...,
	)
}

func resolveLocalKustomizeHelmChart(repoRoot, kustomizationDir, chartHome string, helmChart types.HelmChart) (string, bool, error) {
	path := localKustomizeHelmChartPath(kustomizationDir, chartHome, helmChart)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	if !info.IsDir() {
		return "", false, nil
	}
	rel, err := relativeManifestPath(repoRoot, path)
	if err != nil {
		return "", false, err
	}
	return rel, true, nil
}

func localKustomizeHelmChartPath(kustomizationDir, chartHome string, helmChart types.HelmChart) string {
	chartPath := filepath.FromSlash(helmChart.Name)
	if helmChart.Repo != "" && helmChart.Version != "" {
		chartPath = filepath.Join(filepath.FromSlash(helmChart.Name+"-"+helmChart.Version), filepath.FromSlash(helmChart.Name))
	}
	return filepath.Join(kustomizationDir, filepath.FromSlash(chartHome), chartPath)
}

func renderOptionsForKustomizeHelmChart(ctx context.Context, helmChart types.HelmChart, capabilities kustomizeHelmCapabilities, tempRepoRoot, tempSourceRoot, chartRel, valueFilesBaseDir, namespaceFallback, generatedName string, opts RenderOptions, acquirer chart.Acquirer) (RenderOptions, error) {
	valueFiles := make([]string, 0, 1+len(helmChart.AdditionalValuesFiles))
	valuesObject := cloneValues(helmChart.ValuesInline)
	valuesMergeMode := helmChart.ValuesMerge
	if helmChart.ValuesFile != "" {
		valueFiles = append(valueFiles, helmChart.ValuesFile)
	}
	valueFiles = append(valueFiles, helmChart.AdditionalValuesFiles...)
	if len(helmChart.ValuesInline) != 0 {
		generatedValuesFile, err := writeKustomizeHelmGeneratedValuesFile(ctx, tempRepoRoot, tempSourceRoot, chartRel, valueFilesBaseDir, generatedName, helmChart, opts)
		if err != nil {
			return RenderOptions{}, err
		}
		valueFiles = append([]string{generatedValuesFile}, helmChart.AdditionalValuesFiles...)
		valuesObject = nil
		valuesMergeMode = ""
	}

	namespace := helmChart.Namespace
	if namespace == "" {
		namespace = namespaceFallback
	}

	if err := checkKustomizeHelmWrapperArgs(helmChart, namespace, capabilities); err != nil {
		return RenderOptions{}, err
	}

	return RenderOptions{
		AppName:                helmChart.Name,
		ReleaseName:            helmChart.ReleaseName,
		Namespace:              namespace,
		HelmDefaultNamespace:   opts.HelmDefaultNamespace,
		KubeVersion:            capabilities.KubeVersion,
		APIVersions:            append([]string(nil), capabilities.APIVersions...),
		ValueFiles:             valueFiles,
		ValueFilesBaseDir:      valueFilesBaseDir,
		ValueFilesBoundaryRoot: ".",
		// kustomize loads valuesFile and additionalValuesFiles as written
		// (HelmChartInflationGenerator), and Argo CD does not substitute
		// the build environment into a kustomization, so the inner Helm
		// render gets no build environment.
		LiteralValueFilePaths:        true,
		ValuesObject:                 valuesObject,
		ValuesMergeMode:              valuesMergeMode,
		HelmValueFileSchemes:         append([]string(nil), opts.HelmValueFileSchemes...),
		HelmValueFileSchemesSet:      opts.HelmValueFileSchemesSet,
		EnableAVPCompat:              opts.EnableAVPCompat,
		QuietAVPCompat:               opts.QuietAVPCompat,
		ChartCacheDir:                opts.ChartCacheDir,
		OfflineCharts:                opts.OfflineCharts,
		RefreshCharts:                opts.RefreshCharts,
		ChartCacheMaxAge:             opts.ChartCacheMaxAge,
		ChartForbiddenRoots:          append([]string(nil), opts.ChartForbiddenRoots...),
		ChartCredentials:             opts.ChartCredentials,
		ChartAcquirer:                acquirer,
		HelmChartLoadCache:           opts.HelmChartLoadCache,
		RemoteResourceAcquirer:       opts.RemoteResourceAcquirer,
		RemoteResourceCacheDir:       opts.RemoteResourceCacheDir,
		OfflineRemoteResources:       opts.OfflineRemoteResources,
		RefreshRemoteResources:       opts.RefreshRemoteResources,
		RemoteResourceForbiddenRoots: append([]string(nil), opts.RemoteResourceForbiddenRoots...),
		RemoteResourceCredentials:    opts.RemoteResourceCredentials,
		RemoteResourceGitCredentials: opts.RemoteResourceGitCredentials,
		CacheEventRecorder:           opts.CacheEventRecorder,
		AcquisitionCollector:         opts.AcquisitionCollector,
		IncludeCRDs:                  helmChart.IncludeCRDs,
		IncludeCRDsSet:               true,
		SkipHooks:                    helmChart.SkipHooks,
		SkipTests:                    helmChart.SkipTests,
		helmOutputForKustomize:       true,
	}, nil
}

// checkKustomizeHelmWrapperArgs runs the checks of the helm wrapper that
// Argo CD v3.6.7 puts ahead of helm for kustomize build
// (util/kustomize/helmwrapper.go, GHSA-43vj-mr2c-f2gw) on the helm template
// call of one helmCharts entry. kustomize makes that call after it pulls the
// chart and writes the values, and helm checks the release name only after
// it loads the chart. The wrapper refuses a post-renderer flag anywhere in
// the arguments (types.HelmChart.AsHelmArgs), and then a release name that
// starts with '-' or holds a character other than a-z, 0-9, '.', and '-'.
// The value files and the chart are absolute paths there, so they never
// look like a flag. namespace is the namespace kustomize passes as
// --namespace: an empty helmCharts namespace inherits the kustomization
// namespace (kustomize api internal/target/kusttarget_configplugin.go), so
// the entry's own field is not enough.
func checkKustomizeHelmWrapperArgs(helmChart types.HelmChart, namespace string, capabilities kustomizeHelmCapabilities) error {
	values := append([]string{helmChart.ReleaseName, namespace, capabilities.KubeVersion}, capabilities.APIVersions...)
	if slices.ContainsFunc(values, isHelmPostRendererFlag) {
		return errors.New("helm wrapper: refusing post-renderer flag from kustomize helm chart inflation (see GHSA-43vj-mr2c-f2gw)")
	}
	if name := helmChart.ReleaseName; name != "" && (strings.HasPrefix(name, "-") || strings.ContainsFunc(name, notHelmWrapperReleaseNameRune)) {
		return errors.New("helm wrapper: refusing invalid helm release name from kustomize helm chart inflation (see GHSA-43vj-mr2c-f2gw)")
	}
	return nil
}

func isHelmPostRendererFlag(arg string) bool {
	for _, flag := range []string{"--post-renderer", "--post-renderer-args"} {
		if arg == flag || strings.HasPrefix(arg, flag+"=") {
			return true
		}
	}
	return false
}

func notHelmWrapperReleaseNameRune(r rune) bool {
	return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-'
}

// validateKustomizeHelmChartArgs runs the checks of
// HelmChartInflationGeneratorPlugin.validateArgs
// (api/internal/builtins/HelmChartInflationGenerator.go:100-150 at
// kustomize/api v0.21.3), in its order. kustomize passes the release name
// and the chart name to helm as arguments, so it rejects a value that helm
// would read as a flag. It loads each local additionalValuesFiles entry as
// a file name, and it checks valuesMerge.
func validateKustomizeHelmChartArgs(loader kustomizeValuesFileLoader, helmChart types.HelmChart) error {
	if helmChart.Name == "" {
		return fmt.Errorf("chart name cannot be empty")
	}
	if strings.HasPrefix(helmChart.ReleaseName, "-") {
		return fmt.Errorf("releaseName must not start with '-', got %q", helmChart.ReleaseName)
	}
	if strings.HasPrefix(helmChart.Name, "-") {
		return fmt.Errorf("chart name must not start with '-', got %q", helmChart.Name)
	}
	for _, file := range helmChart.AdditionalValuesFiles {
		if err := loader.check(file); err != nil {
			return fmt.Errorf("could not load additionalValuesFile: %w", err)
		}
	}
	switch helmChart.ValuesMerge {
	case "", "merge", "override", "replace":
		return nil
	}
	return fmt.Errorf("valuesMerge must be one of [merge override replace]")
}

// requireKustomizeHelmDefaultValuesFile fails a helmCharts entry without
// valuesFile whose chart has no values.yaml, unless kustomize does not read
// that file. kustomize sets valuesFile to the values.yaml of the chart and
// loads it before it runs helm: through copyValuesFile without
// valuesInline, and through replaceValuesInline with valuesInline unless
// valuesMerge is replace (HelmChartInflationGeneratorPlugin.Generate and
// createNewMergedValuesFile). The file loader then fails on the missing
// file. The error names the file under the chart home, as kustomize does.
func requireKustomizeHelmDefaultValuesFile(tempRepoRoot, chartRel, chartHome string, helmChart types.HelmChart) error {
	if helmChart.ValuesFile != "" {
		return nil
	}
	if len(helmChart.ValuesInline) != 0 && helmChart.ValuesMerge == "replace" {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(tempRepoRoot, filepath.FromSlash(chartRel), "values.yaml")); err == nil || !os.IsNotExist(err) {
		return err
	}
	display := filepath.ToSlash(filepath.Join(localKustomizeHelmChartPath("", chartHome, helmChart), "values.yaml"))
	return fmt.Errorf("kustomize helm chart %q: values file %q: %w", helmChart.Name, display, os.ErrNotExist)
}

// literalKustomizeHelmValuesFiles keeps glob characters in the local
// valuesFile and additionalValuesFiles of a helmCharts entry as written.
// kustomize loads each path as a file name and expands no glob
// (HelmChartInflationGeneratorPlugin.validateArgs and copyValuesFile). The
// Helm value file loader expands globs, so a path with glob characters is
// escaped to match only itself, and a missing file fails here.
func literalKustomizeHelmValuesFiles(kustomizationDir string, helmChart types.HelmChart) (types.HelmChart, error) {
	literal := func(file string) (string, error) {
		if !hasHelmValueGlob(file) || isRemoteHelmValueFile(file) {
			return file, nil
		}
		if _, err := os.Lstat(filepath.Join(kustomizationDir, filepath.FromSlash(file))); err != nil {
			if os.IsNotExist(err) {
				return "", fmt.Errorf("read helm value file %q: %w", file, os.ErrNotExist)
			}
			return "", err
		}
		return escapeHelmValueGlob(file), nil
	}
	var err error
	// With valuesInline and valuesMerge replace, kustomize writes the inline
	// values to its own values file and never loads valuesFile
	// (createNewMergedValuesFile).
	if len(helmChart.ValuesInline) == 0 || helmChart.ValuesMerge != "replace" {
		if helmChart.ValuesFile, err = literal(helmChart.ValuesFile); err != nil {
			return helmChart, err
		}
	}
	if len(helmChart.AdditionalValuesFiles) == 0 {
		return helmChart, nil
	}
	files := make([]string, 0, len(helmChart.AdditionalValuesFiles))
	for _, file := range helmChart.AdditionalValuesFiles {
		escaped, err := literal(file)
		if err != nil {
			return helmChart, err
		}
		files = append(files, escaped)
	}
	helmChart.AdditionalValuesFiles = files
	return helmChart, nil
}

// escapeHelmValueGlob escapes the glob characters of file, so the doublestar
// glob of the Helm value file loader matches only the file itself.
func escapeHelmValueGlob(file string) string {
	var b strings.Builder
	for _, r := range file {
		switch r {
		case '*', '?', '[', ']', '{', '}', '\\':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func writeKustomizeHelmGeneratedValuesFile(ctx context.Context, tempRepoRoot, tempSourceRoot, chartRel, valueFilesBaseDir, generatedName string, helmChart types.HelmChart, opts RenderOptions) (string, error) {
	// kustomize reads valuesFile as written here too
	// (HelmChartInflationGeneratorPlugin.replaceValuesInline), so the
	// Argo CD build environment of the source never reaches the path.
	opts.ArgoEnv = nil
	opts.LiteralValueFilePaths = true
	primaryValues := map[string]any{}
	loadPrimaryValues, err := shouldLoadHelmValueFiles(helmChart.ValuesMerge, helmChart.ValuesInline)
	if err != nil {
		return "", err
	}
	if loadPrimaryValues {
		valueFilesBase := valueFilesBaseDir
		valueFile := helmChart.ValuesFile
		if valueFile == "" {
			// requireKustomizeHelmDefaultValuesFile made sure that the
			// chart has a values.yaml.
			valueFilesBase = chartRel
			valueFile = "values.yaml"
		}
		valueFilesBoundary := "."
		if valueFilesBase == chartRel {
			valueFilesBoundary = chartRel
		}
		primaryValues, err = loadHelmValueFilesWith(ctx, tempRepoRoot, valueFilesBase, valueFilesBoundary, nil, []string{valueFile}, false, opts, parseKustomizeHelmValueFile)
		if err != nil {
			return "", err
		}
	}
	values, err := mergeHelmValues(primaryValues, cloneValues(helmChart.ValuesInline), helmChart.ValuesMerge)
	if err != nil {
		return "", err
	}

	generatedRel := filepath.ToSlash(filepath.Join(".drydock", "values", generatedName+".yaml"))
	// yaml.v3 can emit a mismatched |N on nested multiline scalars.
	data, err := sigsyaml.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("encode generated helm values %s: %w", generatedRel, err)
	}
	// writeGeneratedKustomizeWorkspaceFile rejects pre-existing paths with an
	// O_EXCL create: workspace files are hard links to the original repository
	// tree, so a plain O_TRUNC write here could write through a repo-committed
	// collision. Do not revert to os.WriteFile.
	if err := writeGeneratedKustomizeWorkspaceFile(tempSourceRoot, generatedRel, data); err != nil {
		return "", fmt.Errorf("write generated helm values %s: %w", generatedRel, err)
	}
	return generatedRel, nil
}

// parseKustomizeHelmValueFile decodes the helmCharts valuesFile that
// kustomize merges with valuesInline
// (HelmChartInflationGeneratorPlugin.replaceValuesInline). kustomize reads it
// through kyaml (yaml.v3: YAML 1.2, so yes/no stay strings) and marshals the
// merged map into the values file helm reads, so this read must not use Helm's
// decoder (parseHelmValueFile); the generated file itself is read as helm
// reads it.
func parseKustomizeHelmValueFile(display string, data []byte) (map[string]any, error) {
	values := map[string]any{}
	if err := goyaml.Unmarshal(data, &values); err != nil {
		return nil, fmt.Errorf("helm value file %q must be a YAML mapping: %w", display, err)
	}
	if values == nil {
		values = map[string]any{}
	}
	return values, nil
}

// ParseKustomizeHelmValuesFile reads the data of a helmCharts valuesFile as
// kustomize reads it before it merges valuesInline
// (parseKustomizeHelmValueFile).
func ParseKustomizeHelmValuesFile(display string, data []byte) (map[string]any, error) {
	return parseKustomizeHelmValueFile(display, data)
}

func safeGeneratedKustomizeHelmBaseName(name, version string) string {
	joined := strings.Trim(strings.TrimSpace(name)+"-"+strings.TrimSpace(version), "-")
	if joined == "" {
		joined = "chart"
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", ":", "_")
	return replacer.Replace(joined)
}

func kustomizationChartHome(kustomization types.Kustomization) string {
	if kustomization.HelmGlobals != nil && kustomization.HelmGlobals.ChartHome != "" {
		return kustomization.HelmGlobals.ChartHome
	}
	return types.HelmDefaultHome
}

func writeGeneratedHelmManifests(root, rel string, manifests []Manifest) error {
	var buffer bytes.Buffer
	for _, m := range manifests {
		if m.Object == nil {
			continue
		}
		// Mark drydock-pre-rendered helm manifests as helm-generated so kustomize's
		// NamespaceTransformer skips them — matching the native HelmChartInflationGenerator,
		// which preserves resources' explicit namespaces (e.g. chart RBAC pinned to
		// kube-system) instead of rewriting them to the kustomization namespace. kustomize
		// strips this build annotation from final output (resource.BuildAnnotations), and
		// ApplyDestinationNamespace still defaults namespace-less resources downstream.
		obj := m.Object.DeepCopy()
		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[konfig.HelmGeneratedAnnotation] = "true"
		obj.SetAnnotations(annotations)
		// yaml.v3 can emit a mismatched |N on nested multiline scalars.
		data, err := sigsyaml.Marshal(obj.Object)
		if err != nil {
			return fmt.Errorf("encode generated helm manifest: %w", err)
		}
		if _, err := buffer.WriteString("---\n"); err != nil {
			return err
		}
		if _, err := buffer.Write(data); err != nil {
			return err
		}
	}
	// writeGeneratedKustomizeWorkspaceFile rejects pre-existing paths with an
	// O_EXCL create: workspace files are hard links to the original repository
	// tree, so a plain O_TRUNC write here could write through a repo-committed
	// collision. Do not revert to os.WriteFile.
	if err := writeGeneratedKustomizeWorkspaceFile(root, rel, buffer.Bytes()); err != nil {
		return fmt.Errorf("write generated helm manifests %s: %w", rel, err)
	}
	return nil
}

// kustomizeValuesFileLoader checks a local helmCharts values file as the
// kustomize file loader loads it (fileLoader.Load and
// RestrictionRootOnly, api/internal/loader/fileloader.go:320-332 and
// loadrestrictions.go:15-30 at kustomize/api v0.21.3). Under the default
// LoadRestrictionsRootOnly a file outside the kustomization directory
// fails, unless kustomize.buildOptions sets --load-restrictor
// LoadRestrictionsNone. A directory fails, and so does a missing file. The
// texts are kustomize's, with paths relative to the repository root
// instead of absolute.
type kustomizeValuesFileLoader struct {
	repoRoot string
	dir      string
	rootOnly bool
}

func (l kustomizeValuesFileLoader) display(path string) string {
	if rel, err := filepath.Rel(l.repoRoot, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

func (l kustomizeValuesFileLoader) check(file string) error {
	if file == "" || isRemoteHelmValueFile(file) {
		return nil
	}
	target := filepath.Clean(filepath.Join(l.dir, filepath.FromSlash(file)))
	info, err := os.Stat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("read helm value file %q: %w", file, os.ErrNotExist)
		}
		return err
	}
	// RestrictionRootOnly checks for a directory before it checks the root
	// (loadrestrictions.go:20-27).
	if info.IsDir() {
		return fmt.Errorf("'%s' must resolve to a file", l.display(target))
	}
	return l.checkRoot(target)
}

// checkRoot fails a path outside the kustomization directory under
// LoadRestrictionsRootOnly.
func (l kustomizeValuesFileLoader) checkRoot(target string) error {
	if !l.rootOnly {
		return nil
	}
	if rel, err := filepath.Rel(l.dir, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("security; file '%s' is not in or below '%s'", l.display(target), l.display(l.dir))
	}
	return nil
}

// checkValuesFile checks valuesFile when kustomize loads it: unless the
// entry has valuesInline with valuesMerge replace
// (HelmChartInflationGeneratorPlugin.Generate).
//
// Without valuesFile, kustomize loads <chartHome>/<name>/values.yaml
// (validateArgs, HelmChartInflationGenerator.go:119), also through the
// restriction, so a chartHome outside the kustomization directory fails.
// requireKustomizeHelmDefaultValuesFile already failed a missing file.
func (l kustomizeValuesFileLoader) checkValuesFile(helmChart types.HelmChart, chartHome string) error {
	if len(helmChart.ValuesInline) != 0 && helmChart.ValuesMerge == "replace" {
		return nil
	}
	if helmChart.ValuesFile == "" {
		return l.checkRoot(filepath.Join(l.dir, localKustomizeHelmChartPath("", chartHome, helmChart), "values.yaml"))
	}
	if hasHelmValueGlob(helmChart.ValuesFile) {
		// literalKustomizeHelmValuesFiles reports a missing file name with
		// glob characters.
		if _, err := os.Lstat(filepath.Join(l.dir, filepath.FromSlash(helmChart.ValuesFile))); os.IsNotExist(err) {
			return nil
		}
	}
	return l.check(helmChart.ValuesFile)
}
