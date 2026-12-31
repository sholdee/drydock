# drydock Design

`drydock` is an independent Go CLI and embeddable library for Argo CD GitOps
repository analysis. It discovers Argo CD Applications, renders desired
manifests, validates renderability, inspects images and diagnostics, and
compares current and baseline desired state for pull request diffs.

The core design target is runtime-offline analysis: default workflows require
no running Kubernetes cluster, Argo CD instance, `kubectl`, `argocd`, Helm CLI,
Kustomize CLI, repo-server, or external render service. Declared Git, HTTP
Helm, OCI Helm, OCI artifact, and remote Kustomize sources may be fetched into
explicit drydock caches unless `--offline` is set. With the opt-in
`--check-images` flag, `get images` and `diff images` also send manifest
`HEAD` requests to container image registries. That check stores nothing and
cannot be combined with `--offline`.

## Runtime Boundary

drydock is not a live-cluster diff. It does not query Kubernetes or Argo CD,
run Argo CD controllers, or silently approximate live-only behavior. These are
intentional product boundaries:

- Kubernetes API defaulting and admission mutation.
- Argo CD server-side diff.
- Live server-side apply field ownership prediction.
- Live Argo CD Application health aggregation.
- Full Argo CD RBAC authorization.
- CLI config management plugin execution and repo-server sidecar discovery.
- Live provider APIs for ApplicationSet generators.

CI helper commands are the one sanctioned exception to the no-provider-API
rule. `drydock pr comment` posts or updates a sticky pull request comment
through the host SCM's GitHub-compatible issue-comment API (GitHub, Forgejo,
Gitea). Such commands never run on render, diff, test, get, or diag paths;
they take their target from explicit flags or the `GITHUB_API_URL` and
`GITHUB_REPOSITORY` variables CI runners export; they read the token from
`DRYDOCK_GITHUB_TOKEN` or `GITHUB_TOKEN` only, never from argv; they refuse
redirects and never print the token. Any further provider call still requires
a design update.

Future live-runtime work must remain explicitly opt-in and pass the design gate
in `docs/reports/live-integration-design-gate.md`.

## Argo CD As Semantic Reference

Argo CD is the semantic reference for generated desired manifests. drydock does
not treat Argo CD rendering behavior as trivial or static; it implements a
runtime-offline renderer so operators can get fast local and CI feedback
without standing up Argo CD for every render, test, diff, image, or diagnostic
command.

Compatibility work is validated against upstream Argo CD through the render
parity smoke. That smoke installs the pinned Argo CD version into an isolated
kind cluster, serves the fixture repository to Argo CD, renders the same inputs
with drydock, and compares the generated desired manifests. The smoke is
manual maintainer validation and a selective CI gate for render parity fixture
changes or semantic-rendering dependency changes. It is not a runtime
dependency for normal drydock commands.

The parity smoke is scoped to desired-state generation. Kubernetes API
defaulting, admission mutation, server-side diff, managed fields, health
aggregation, sync behavior, and controller state remain live-runtime
boundaries.

## Architecture

The production path is a native local engine using Argo CD API types and
selected reusable helpers where they are decoupled from live runtime services.
drydock owns discovery, source planning, cache use, rendering orchestration,
diagnostics, and output shaping.

{{< workflow name="architecture" >}}

Primary packages:

- `cmd/drydock`: Cobra CLI and exit-code handling.
- `pkg/drydock`: public embedding API.
- `internal/config`: Argo CD settings model and provenance.
- `internal/discovery`: repository scanning for Applications, ApplicationSets,
  settings, projects, repository metadata, and cluster metadata.
- `internal/appset`: deterministic local ApplicationSet expansion.
- `internal/source`, `internal/chart`, `internal/remote`,
  `internal/acquisition`: Git, Helm, remote Kustomize, cache, and credential
  plumbing.
- `internal/render`: Helm, Kustomize, directory, and plugin renderer
  interfaces.
- `internal/app`: Application normalization, source planning, `$ref`
  resolution, repeated-resource handling, and orchestration.
- `internal/change`: changed-file detection and Application input indexing.
- `internal/diff` and `internal/manifest`: manifest normalization, resource
  diffs, and image extraction.
- `internal/diagnostic`: stable diagnostics, provenance, and strict-mode
  escalation.

The repo-server wrapper approach is not the default architecture. Argo CD
repo-server internals can be compatibility references or test oracles, but the
runtime path must stay a self-contained Go binary.

## Settings Model

Runtime settings are normalized into `ArgoSettings`. Every discovered value
carries provenance so diagnostics can explain where behavior came from.

Provider precedence:

1. Explicit CLI flags such as `--argocd-cm`, `--argocd-values`,
   `--repo-secret`, and `--kustomize-build-option`.
2. Rendered Argo CD ConfigMap candidates, especially `argocd-cm`. Some
   repositories install Argo CD from a Helm chart. Fleet discovery then
   renders that install for its settings. It reads the rendered
   `argocd-cm`, `argocd-cmd-params-cm`, and `argocd-cmp-cm`. Helm merges
   all values of the release and the chart defaults, so these ConfigMaps
   hold what the cluster gets. A values file or a committed settings
   ConfigMap that the render reads is then not a candidate of its own.
3. Argo CD Helm values candidates, including `configs.cm`, for values files
   that no rendered install reads. drydock reads each such file on its own,
   without the chart defaults.
4. Repository Secrets labeled
   `argocd.argoproj.io/secret-type: repository`, using only non-sensitive
   metadata.
5. Built-in Argo CD defaults.

Rendering and diff-affecting settings are enforced. Resource action Lua is
parsed as metadata only. Custom health Lua is validated offline during render
tests against rendered desired manifests; it is not live Argo CD health
aggregation.

## Discovery And ApplicationSets

Discovery scans the selected repository tree for direct `Application` CRs,
supported generated `ApplicationSet` Applications, Argo CD settings,
AppProjects, repository metadata, and cluster Secret metadata. Generated and
direct Applications share the same downstream planning, rendering, test, and
diff path.

Fleet discovery renders Applications in rounds until the discovered objects
and the settings stop changing. At the start of each round, drydock renders
the Applications that install Argo CD from a Helm chart, for their settings
ConfigMaps only. An install renders the `argo-cd` chart, or its Helm values
set Argo CD settings, and its destination is this cluster. An Application
that installs Argo CD on another cluster is not an install. An install that
the frontier already renders for discovery is not rendered settings-only.
drydock finds the values files of an install with the resolution helpers of
the renderer: globs, build environment variables, `$ref` roots, the merged
`.argocd-source.yaml` overrides, and subchart values.

drydock repeats the settings-only renders until the settings no longer
change how these installs render. These renders are keyed without tracking
settings and resource customizations, because neither changes the data of a
settings ConfigMap. Then the frontier renders the round with the settled
settings. The final render renders each install again as a normal
Application, with the final settings. The two renders have different keys,
so a run renders such an install twice, and the settings-only render runs
before the frontier. If an install fails to render, drydock reports a
`settings` warning, and the values files of that install stay settings
sources of their own unless another rendered install read them.

A `--discover-kustomize` path names the Argo CD install of this cluster.
Its rendered settings ConfigMaps replace the
values files and settings ConfigMap files that its render reads, also when
no Application installs Argo CD.

Repeatable `--discover-ignore` repository-relative globs (same doublestar
semantics as `--changed-only-ignore`) exclude matching files from this scan
before decoding, including files named by explicit app manifest paths. The
flag scopes to top-level repository discovery only; it does not filter
ApplicationSet Git generator file matching, Helm value files, Kustomize
inputs, changed-path selection, or rendered fleet discovery. Fatal discovery
decode errors carry a remediation hint naming the flag. Undecodable candidate
files still fail loudly by default so corrupted real manifests are not
silently skipped.

Repeatable `--discover-manifest` names an operator-supplied YAML file of
`Application` and/or `ApplicationSet` documents (multi-document allowed) that
lives outside the repository, for example an ApplicationSet kept in another
repository whose manifests live in the repository under diff. It is an explicit
input like `--repo-map` and `--appset-provider-fixture`: absolute or
working-directory-relative, never resolved under a diff side's snapshot. The
file is loaded once and merged into discovery on every side, so a ref diff sees
the same objects on both sides while ref snapshots stay pure commit trees and
the dirty checkout is never read. A missing path, a path with `..` components,
a symlink, a non-regular file, or any document that is not an Argo CD
`Application` or `ApplicationSet` is an error. The file itself is not a
digested input path, so it owns no repository path for changed-only selection;
the render cache still keys each Application on its name, namespace, and full
spec, so a file change that alters a generated Application's spec re-renders
it. A generated Application owns its source paths in the repository under diff
as usual, and sources naming that repository still render from each side's tree
through self-repository resolution and the per-side `--repo-map` rewrite.

ApplicationSet support is deterministic. Git directories and files, OCI
directories and files, list, matrix, merge, and fixture-backed provider
generators are documented in `site/content/docs/applicationsets.md`. The OCI
generator is the only one that reaches the network; it pulls the artifact
through the same cache, authentication, and `--offline` rules as OCI sources.

Unsupported generators or unsupported fields produce diagnostics. Non-strict
commands keep supported Applications where possible; `--strict` promotes those
diagnostics to errors.

Template and `templatePatch` execution errors are scoped to the failing
ApplicationSet as warning diagnostics, and that ApplicationSet contributes
zero generated Applications, matching the Argo CD controller's `ErrorOccurred`
condition scoping. Generator `values` and matrix/merge interpolation template
errors are scoped the same way. Other generator evaluation errors, such as
source acquisition or IO failures, remain fatal to the run.

## Source Planning And Acquisition

Applications follow Argo CD source precedence:

- `spec.sources` wins when non-empty.
- `spec.source` is used otherwise.

Each source renders independently in source array order. Ref-only sources
render no manifests. `$ref/...` Helm value files resolve from the referenced
source root, not from the referenced source `path`. If one source or several
sources emit the same resource identity inside one Application, the last copy
wins and a repeated-resource diagnostic is emitted. Hooks take part in this check, and
the kept copy decides whether the resource is a hook, as in the Argo CD
controller.

Repository resolution and cache behavior are documented in
`site/content/concepts/source-acquisition.md`. Important invariants:

- `--repo-map URL=PATH` wins over local source fallback and network fetching.
- `--resolve-git-sources` skips the existing-path fallback. Fleet discovery
  then considers external Git paths and local Helm charts whose templates
  can generate Applications without a literal kind in the checkout.
- PR diff roots are authoritative for mapped repositories. During diffs, a
  `--repo-map` entry pointing at the checkout under diff is rewritten to each
  side's tree so one mapped worktree never serves both sides.
- On all render surfaces, a source naming the local checkout at `""`/`HEAD`,
  a diffed ref name (diffs only), or the repository's default-branch name
  resolves to the local tree — during diffs, the active side tree.
  Full-commit-SHA revisions, tags, and unrelated branches still acquire
  remotely. Default-branch names come from remote HEAD symrefs only
  (symref-or-nothing; no `init.defaultBranch` or checked-out-HEAD fallback).
  Consequences: uncommitted working-tree edits flow into self-`$repo` value
  files on build/test surfaces, and a self-repository source whose `path`
  exists on the remote tip but was deleted locally fails path-not-found
  instead of rendering remote content. Detection does not walk up from a
  `--path` subdirectory to the enclosing `.git`; run from the checkout root
  or use `--repo-map`. Fork-shaped near misses (same host and repository
  name, different owner) warn with `source.self-repo-near-miss` and keep
  remote acquisition; the warning is advisory only and exempt from `--strict`
  escalation and failure.
- Unmapped external Git repositories fetch into the Git cache by default and
  require cache hits or repo maps under `--offline`.
- Credential use is non-interactive and redacted. Credentials are explicit,
  with one OpenSSH-style exception: when no `--git-ssh-key-file` is given, SSH
  identities are resolved from the agent (`SSH_AUTH_SOCK`), `~/.ssh/config`
  `IdentityFile` entries, and the default `~/.ssh/id_*` files, and host keys
  are always verified against known_hosts. Ambient Git credential helpers,
  ambient Helm registry config, Docker config, the OS keychain, and Argo CD
  repository state are never read; an explicit `--registry-config` file is,
  including the credential helpers it names.
- Caches must stay outside selected repository trees and symlink-resolved
  equivalents.

## Rendering

All renderers implement an internal renderer interface and return manifests,
diagnostics, and errors without writing generated output into the source tree.

A prepared Kustomize workspace is a temporary copy of the source tree. It holds
most files as hard links to the repository, to the Git cache, or to a
`--repo-map` folder. A hard link shares its data with the original file, so a
write in place changes the original. Each write in place goes through
`writeWorkspaceFile`, which first removes the workspace path and then creates a
new file. Each copy step writes a temporary file and renames it over the
destination. A copy step never writes under a workspace folder that is a
symlink, and it never copies a repository path that goes through a symlinked
folder. The workspace also copies each kustomization file that drydock
rewrites. drydock finds these files, and the folders that it already copied, by
the file on disk, not by the path text. A case-insensitive file system gives
one file more than one name.

Supported render paths:

- Directory manifests.
- Kustomize sources using Go libraries and supported Argo CD build options.
- Local Helm charts.
- Kustomize `helmCharts` through the shared Helm library path.
- Remote Helm chart sources from HTTP(S) and OCI repositories.
- First-class OCI artifact sources (every `repoURL: oci://...`, following
  Argo CD's OCI-before-Helm dispatch): revision resolved to a digest,
  artifact content pulled into the digest-keyed OCI cache,
  `.argocd-source*.yaml` merged at the content path, and `path` (default
  `.`) rendered through the normal directory, Kustomize, or Helm pipeline.
  `spec.source.chart` never participates; a source that sets it warns with
  `source.oci-chart-ignored` and renders the artifact anyway; the warning is
  advisory only and exempt from `--strict` escalation and failure, because
  Argo CD renders the shape silently.
- Remote Kustomize HTTP(S) files and Git refs.
- Discovered Argo CD CMP definitions that normalize to a safe `kustomize
  build` command, interpreted through drydock's native Kustomize renderer.
- Native AVP compatibility for explicit `argocd-vault-plugin` sources and
  discovered simple AVP CMP aliases, trusted plugin policy entries for native
  plugin overrides, explicitly enabled exec/container CMP compatibility, and
  plugin-rendered bootstrap discovery. Policy provenance, schema, supported
  engines, and command security controls are owned by
  `site/content/docs/plugin-policy/`.
- Deterministic in-process plugin renderers supplied by embedding callers.

The default CLI and default Go client fail closed for other config management
plugin sources unless an embedding caller injects a plugin renderer or the
caller explicitly enables trusted command-backed policy.

## Diff Semantics

Manifest diffs are desired-vs-desired. They answer: "What rendered desired
manifests changed between the baseline tree and current tree?"

Diff behavior:

- Render both sides with the same planning and settings model.
- Apply Argo CD `ignoreDifferences`, known type fields, resource exclusions,
  inclusions, and supported compare options where possible without live state.
- Hide common Helm chart/version label noise and pod-template `checksum/*`
  annotations by default.
- Preserve the ability to show drydock-default ignored fields with
  `--show-ignored-fields`.
- Treat server-side diff/apply settings as diagnostics, not executable live
  behavior.
- Resolve `--ref` and `--ref-orig` through temporary local snapshots without
  shelling out to `git` or mutating the operator checkout.

Changed-only mode is on by default for multi-Application PR diffs. It indexes
Application manifest files and source paths, plus the local Kustomize input
graph of every source that renders from the tree under diff, including
components and patch files added through `spec.source.kustomize` (the same refs
the persistent render cache digests). Plugin sources walk the graph too when
their path holds a kustomization; explicit Helm and Directory sources do not. A
Helm source also owns each `helm.valueFiles` and `helm.fileParameters[].path`
entry it resolves outside `spec.source.path`, bound to the repository root; a
glob value file owns its static leading directory instead of the expanded
matches; file parameters never glob. Entries that use environment substitution
(`$`) own nothing. A `$ref` value file or file parameter owns its resolved path
when the ref root is the local tree: a self-repository ref, an empty `repoURL`,
a ref `--repo-map`ped to the repository root, or one sharing the repository and
revision of a source whose path is in the checkout. A ref drydock fetches,
including a pinned commit SHA or OCI, owns nothing. An Application rendered by a
parent Application (app-of-apps, including Applications generated by an
ApplicationSet the parent renders) is selected whenever its parent is,
transitively, so any change the parent owns selects every child it renders. An
Application declared by a `--discover-kustomize` directory or a policy-bootstrap
entrypoint also owns that directory's Kustomize graph. Individual refs the
digest walk rejects drop out of ownership, and an Application whose graph cannot
be read keeps only its `spec.source.path` ownership. A change that only a
dropped ref or an unread graph reaches stays unowned; a change another
Application's graph also reaches selects just that Application. An exec or
container plugin can read any file, so its inputs are declared instead: an
Application's `argocd.argoproj.io/manifest-generate-paths` annotation adds
ownership with Argo CD's syntax (`;`-separated paths relative to each source's
path, `.` for the path itself, or relative to the repository root with a
leading `/`; `path.Match` globs whose `*` never crosses a `/`). A relative entry
needs a source with a local path (chart-only and OCI sources keep only absolute
entries), and an entry that resolves to the repository root or escapes it owns
nothing. Declared paths are selection-only and never key the persistent render
cache. Selection is
unioned across both diff sides by Application identity, because a deleted file
is only in the left tree's graph. If every changed path can be mapped, only
affected Applications render. If any path is unowned, non-strict mode warns and
renders all Applications (`diff.changed-only-incomplete`);
`--strict-changed-only` fails instead.

An Argo CD settings change that a render or a diff reads (an argocd-cm setting
drydock reads, a CMP definition, or the set of repositories that enable OCI)
also renders every Application, regardless of whether the settings file itself
is owned or excluded by `--changed-only-ignore`, as long as another changed path
survives the filters: the guard compares settings signatures from both sides
before path ownership is evaluated. This render-all carries diagnostic
`diff.changed-only-settings` (warning) and is exempt from
`--strict-changed-only` and `--strict`, because rendering everything is the
complete answer, not an ownership gap. A repository or cluster Secret change
reaches only project validation, so it instead selects the Applications
validation matches it to (a source `repoURL`, a destination name or server, or
every member of the project of a project-scoped cluster or deny-pattern
repository, and every Application for a deny pattern scoped to `default`,
which the implicit default project applies to all of them), with diagnostic
`diff.changed-only-settings-scoped` (warning, equally exempt), and settings
only diag reads, such as action Lua and `ignoreResourceUpdates`, select
nothing; neither class excuses an unowned changed path, which still falls back
to `diff.changed-only-incomplete` and fails `--strict-changed-only`.

A changed AppProject (added, removed, or with a different namespace or spec,
looked up by name as project validation looks it up) selects every Application
in that project on both sides: validation reads it even though no render does,
and this selection adds no diagnostic of its own. Declaring the first
AppProject or removing the last renders every Application instead: with no
AppProject, every Application validates against the implicit `default`
project, whatever project it names. This render-all carries diagnostic
`diff.changed-only-projects` (warning) and is exempt from
`--strict-changed-only` and `--strict`, for the same reason as
`diff.changed-only-settings`: rendering everything is the complete answer, not
an ownership gap. `--project-diagnostics off` skips both forms of selection.

An out-of-bounds symlink (absolute, or leaving the tree at any step) anywhere
in the tree under diff fails every Application that renders from it, unless
`reposerver.allow.oob.symlinks` is true, whichever path holds it. When the
first such symlink differs between the two sides, every Application renders,
with diagnostic `diff.changed-only-symlinks` (warning, exempt for the same
reason). Each directory source that renders from the tree also owns the paths
that the symlinks under its path and Jsonnet libraries reach
(`render.DirectorySymlinkInputPaths`), the files its Jsonnet files import
(`render.DirectoryJsonnetImportPaths`), and, for a source with a Jsonnet file,
each library path and the symlinks on the way to it
(`render.DirectoryJsonnetLibInputs`), and the persistent render cache
digest of a directory source holds them as optional paths. The import scan
also follows the imports in `extVars` and `tlas` values with `code: true`,
after the same env substitution as the render, in every pass: the render
substitutes the values once more for each Jsonnet file that it evaluates,
as Argo CD does (`render.JsonnetCodeValuePasses`).
Such code has no file, so its imports resolve against the source path and
the libraries only, as in the renderer's importer. The digest scan uses the
build environment of the render. Changed-only selection does not know the
revision of the render, so a source whose code names an
`ARGOCD_APP_REVISION` variable in an import path is selected on every
change, with `diff.changed-only-jsonnet-scan`. If drydock cannot walk a tree for
the verdict, every Application renders with the same diagnostic, and each
source then fails on its own. One verdict memo serves the whole run. The persistent key of a
source that renders from the provider root also carries the first
out-of-bounds symlink of the root.

When the two sides render different commits, every Application whose spec
reads `ARGOCD_APP_REVISION`, `ARGOCD_APP_REVISION_SHORT`, or
`ARGOCD_APP_REVISION_SHORT_8` (`sourceReadsAppRevision`, applied to the spec
and to each local source merged with its `.argocd-source` overrides on that
side), and every Application with a config management plugin source that
the run renders with a command (`pluginRunsWithBuildEnv`: an injected
renderer, or a trusted exec or container policy with `--enable-plugins`,
asked through `planPolicyPluginRender` as the renderer asks), is selected
with its rendered descendants (`withAppRevisionSelection`), with
diagnostic `diff.changed-only-app-revision` (warning, exempt like
`diff.changed-only-settings-scoped`). Plugin sources count only here: they
never persist, so they never reach the persistent key, which uses
`sourceReadsAppRevision` alone.

A label selector (`-l`, `DiffRequest.LabelSelector`) narrows the selection
after the changed-only selection: an Application renders only when it is both
changed and selected. Labels are read on both sides, and an Application that
exists on both sides is kept on both when either side matches. Under a
selector, the render-all warnings above say `rendering all selected
Applications`. A selector that matches no Application gives the warning
`selector.no-match`, which is exempt from `--strict` (strictExemptDiagnostic),
because an empty selection is the answer the user asked for. A changed-only
diff with no changed path returns before discovery and gives no such warning.

Operators can scope the changed path set with explicit include and ignore
globs before ownership is evaluated. Include globs define the considered path
universe; ignore globs remove paths from that universe and take precedence. If
no paths remain after filtering, no Applications render and the diff is empty.
This is intentionally CLI/API/action-provided policy, not an automatically
loaded ignore file, so hidden repository policy cannot silently change local
diff semantics.

Argo CD permits overlapping Applications, so drydock keeps every affected
Application instead of collapsing ownership to one most-specific owner.

## Output And Diagnostics

Structured outputs keep stdout machine-parseable. Diagnostics and failure
summaries go to stderr unless status text is the primary output.

Exit codes:

- `0`: success and no diff for diff-style commands.
- `1`: success with a diff for diff-style commands.
- `2`: tool, configuration, discovery, or render error.

Diagnostics are provenance-based and redact secrets. Repository Secrets only
contribute non-sensitive metadata. Required diagnostic surfaces include
settings provenance, conflicting settings candidates, unsupported
ApplicationSet behavior, unsupported source types, offline runtime limitations,
repeated resources, unowned changed files, strict-mode escalations, source
repository checks, destination checks, and cache acquisition events.

## Public API

`pkg/drydock` exposes Application listing, rendering, manifest diffs, image
diffs, source acquisition hooks, plugin renderer hooks, stable diagnostics, and
partial build results. Public APIs must not expose `internal/...` types.

Embedding callers can inject deterministic Git, chart, remote-resource, and
plugin renderers for tests or controlled environments. The package-level API
uses the same default network, cache, and runtime-boundary behavior as the CLI.

## Versioning

The module pins Argo CD dependencies deliberately. Argo CD upgrades are explicit
PRs with compatibility test updates and `docs/compatibility.md` updates.

`drydock version` prints the drydock version, embedded Argo CD dependency
versions, and Go version. Release binaries receive their version from release
build metadata.
