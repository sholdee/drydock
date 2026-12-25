---
title: CLI Reference
aliases:
  - /docs/usage/
---

Use this page for command behavior that is too detailed for the quickstart.
For task-oriented examples, start with [Getting started](/getting-started/),
[Local diffs](/workflows/local-diffs/), or [GitHub Actions](/workflows/github-actions/).

## Command Map

| Goal | Command |
| --- | --- |
| List discovered Applications | `drydock get apps --path .` |
| List rendered image references | `drydock get images --path . -o name` |
| Build manifests | `drydock build apps --path .` |
| Render-test Applications | `drydock test apps --path .` |
| Compare rendered manifests | `drydock diff apps --repo . --ref HEAD --ref-orig main` |
| Compare rendered images | `drydock diff images --repo . --ref HEAD --ref-orig main` |
| Inspect diagnostics | `drydock diag --path .` |
| Inspect cache roots and entries | `drydock cache path`, `drydock cache list -o json` |
| Scaffold plugin policy | `drydock plugin-policy init --path .` |
| Check plugin policy readiness | `drydock plugin-policy doctor --path .` |
| Post or update a sticky pull request comment | `drydock pr comment --number 12 --message-id 12/drydock-diff --body-file comment.md` |

All render-backed commands are runtime-offline: they do not contact live Argo
CD or Kubernetes. Declared Git, HTTP Helm, OCI Helm, OCI artifact, and remote
Kustomize sources may still be fetched into explicit drydock caches unless
`--offline` is set. This includes the Git LFS objects of a repository whose
Secret sets `enableLfs`.

## Discovery Commands

List discovered `Application` CRs, supported generated `ApplicationSet`
Applications, and rendered child Applications from app-of-apps bootstrap
sources:

```bash
drydock get apps --path .
```

`get apps` defaults to table output and supports `-o table`, `-o name`,
`-o json`, and `-o yaml`. Use `-l` or `--selector` to list only some
Applications (see [Select Applications by label](#select-applications-by-label)):

```bash
drydock get apps --path . -l 'env in (prod,stage),tier!=test'
```

List rendered image references from Applications:

```bash
drydock get images --path . -o name
```

`get images` uses the same output formats as `get apps`. Diagnostics are
printed to stderr for both commands.

### Check that images exist

Add `--check-images` to `get images` or `diff images` to make sure that each
image exists in its registry. `get images` checks every rendered image.
`diff images` checks only the added images, because those are the images that
the change brings in. drydock sends one manifest `HEAD` request for each
unique image and does not pull layers.

```bash
drydock diff images --repo . --ref HEAD --ref-orig origin/main --check-images
```

drydock reads an image reference the same way as the kubelet. A reference
without a registry uses `docker.io`, and a reference without a tag uses
`latest`. If a reference has a digest, drydock checks the digest and not the
tag.

Each image gets one of these statuses:

| Status | Meaning | Diagnostic |
| --- | --- | --- |
| `found` | The registry has the manifest. | None |
| `missing` | The registry answered 404. | `image.missing` error |
| `invalid` | The string is not a valid image reference. | `image.invalid` error |
| `denied` | The registry answered 401 or 403. | `image.denied` warning |
| `unknown` | The check got no answer, for example a timeout, a network error, or a rate limit. | `image.unknown` warning |
| `skipped` | The image was not checked. | None |

A `denied` answer can mean that the image does not exist. Docker Hub and
GHCR give the same answer for a missing repository and for a private
repository without credentials. `--strict` makes `denied` and `unknown`
errors.

The `skipped` status is for a reference that has no tag and no digest and
that appears only outside a Pod template, for example in a custom resource.
The controller of that resource can add the tag from another field, so
drydock does not guess `latest`. drydock checks a reference in a custom
resource when it has a tag or a digest.

An error makes the command exit with code `2` after it prints the image list.
Warnings do not change the exit code.

The check needs network access, so `--check-images` with `--offline` is an
error. Each check stops after 30 seconds. Checks run in parallel, up to the
`--parallelism` value.

Registry credentials come only from `--registry-config`, per registry host.
drydock never sends `--oci-username` and `--oci-password` to image
registries, because a run contacts many public registries. The `--oci-*` TLS
flags apply, and `--oci-ca-file` is added to the system trust pool. drydock
does not read `~/.docker/config.json` unless you pass it as
`--registry-config`.

By default, fleet commands recursively render discovered Applications to find
additional Argo CD `Application`, `ApplicationSet`, `AppProject`, and settings
objects in their desired output. Discovery stops when it converges, with a
default maximum depth of `4`.

Use `--discovery-mode static` to disable recursive rendered fleet discovery.
Committed `ApplicationSet` objects still expand through supported offline
generators. Use `--max-discovery-depth 0` to keep normal static discovery and
explicit `--discover-kustomize` rendering while disabling recursive rendered
fleet discovery.

Static committed objects take precedence over default rendered fleet objects
with the same API version, kind, namespace, and name. Rendered duplicates emit
diagnostics instead of silently replacing committed intent.

For repositories that commit Argo CD bootstrap inputs as Kustomize bases or
overlays, add one or more local Kustomize discovery entrypoints:

```bash
drydock get apps --path . --discover-kustomize argocd/overlays/prod
drydock test apps --path . --discover-kustomize clusters/prod/argocd
```

Fleet discovery renders the Application that installs Argo CD on this cluster
from a Helm chart, to read the Argo CD settings. So `build`, `test`, `diff`,
`get apps`, changed-only diffs, and `diag` with `--render`, `--cache-events`,
or `--plugin-executions` need the chart of that install, also when a change
does not touch it. Plain `diag` uses static discovery and does not render the
install. With `--offline`, the chart must be in
the chart cache. If drydock cannot render the install, it reports a
`settings.install-render-failed` warning and reads the values files of the
install on their own. `--strict` fails on this warning. If an install counts
only without the settings that it renders, so the settings never settle,
drydock keeps the settings of that install and reports a
`settings.installs-unsettled` warning. `--strict` fails on this warning too.

A `--discover-kustomize` path also counts as the Argo CD install of this
cluster. If its render holds `argocd-cm`, `argocd-cmd-params-cm`, or
`argocd-cmp-cm`, drydock reads the Argo CD settings from them. The Helm values files and settings ConfigMap files that the render
reads are then not settings sources of their own, also when no Application
installs Argo CD.

The path is relative to `--path`, must not escape through `..`, and must not
include symlinked path components. Explicitly rendered Kustomize objects take
precedence over committed duplicates with the same identity.

When an `ApplicationSet` lives in a different repository from the manifests it
renders, pass its file with repeatable `--discover-manifest`. The path may be
absolute and outside the repository; on a diff, the same file feeds both sides:

```bash
drydock diff apps --repo . --ref-orig origin/main --ref HEAD \
  --discover-manifest=/tmp/platform/appsets/manifests.yaml
```

Every command with path discovery accepts the flag: `build`, `get`, `test`,
`diff`, and `diag`. A relative path resolves against the current working
directory, unlike `--discover-kustomize`, which is relative to `--path`. The
file must hold only Argo CD `Application` or `ApplicationSet` documents, must
not contain `..` path components, and must not be a symlink. It is not read from
either ref snapshot and is never a changed path of the diff.

### Argo CD namespace

Argo CD builds the instance name of an Application from the namespace where
Argo CD runs. The instance name is the bare name for an Application in that
namespace, and `<namespace>_<name>` for any other Application. It sets
`ARGOCD_APP_NAME`, the `.argocd-source-<app>.yaml` file name, and resource
tracking. Argo CD learns the namespace from its own pod, so drydock cannot
always read it from the repository. Pass it with `--argocd-namespace`:

```bash
drydock diff apps --repo . --ref-orig origin/main --ref HEAD \
  --argocd-namespace gitops
```

Every command with path discovery accepts the flag: `build`, `get`, `test`,
`diff`, and `diag`. A diff uses the value on both sides. Without the flag,
drydock uses the namespace that every `argocd-cmd-params-cm` on this cluster
names in its `metadata.namespace`. If the ConfigMaps name no namespace,
drydock uses `argocd`. If they name several namespaces, drydock uses `argocd`
and warns with `settings.controller-namespace-ambiguous` when `argocd` is
one of them, or with `settings.controller-namespace-unconfirmed` when it is
not. The unconfirmed warning also appears when the flag names a namespace
that no `argocd-cmd-params-cm` names. `--strict` fails on the unconfirmed
warning only.

With the flag, drydock also skips `argocd-cm`, `argocd-cmd-params-cm`,
`argocd-cmp-cm`, repository and cluster Secrets, and AppProjects that are in
another namespace, because Argo CD reads them only in its own namespace. Each
skipped object gets a `discovery.outside-controller-namespace` warning.
A committed object is in each namespace where an Application puts it: the
kustomization namespace, else its own namespace, else the destination
namespace. drydock keeps it when one of these is the flag namespace, and
never skips an object that has no namespace after it lands. A file that
does not parse in a skipped namespace gives only the skip warning. Without the flag, drydock
skips none of these objects, with one exception from earlier releases. The
settings ConfigMaps that an Argo CD install on this cluster renders count
only in the controller namespace. A ConfigMap of the install without a
namespace lands in the destination namespace of the install. An
`argocd-cmd-params-cm` whose Argo CD would not reconcile any Application
that puts it on this cluster belongs to another Argo CD, such as a tenant
one. This holds for a Helm install, a plain Kustomize or directory source,
and a committed file. Such a ConfigMap names no namespace, and the
`argocd-cm`, `argocd-cmd-params-cm`, and `argocd-cmp-cm` ConfigMaps of that
install do not count. Its repository and cluster Secrets still count without
the flag.

If a rendered install names the namespace only after other Applications
rendered, drydock runs discovery once more with that namespace. See
[compatibility](/compatibility/) for the full rule.

For repositories that also commit non-deployable YAML, such as unrendered
chart templates that fail strict decoding, exclude those files from discovery
with repeatable `--discover-ignore` globs:

```bash
drydock get apps --path . --discover-ignore 'templates/**'
drydock test apps --path . --discover-ignore 'charts/**/templates/**'
```

Patterns are repository-relative, slash-normalized doublestar globs with the
same syntax as `--changed-only-ignore`. Matching happens before any decoding,
and ignored files are skipped even when named by explicit app manifest paths.
The flag only affects top-level repository discovery of static manifests; it
does not filter ApplicationSet Git generator file matching, Helm value files,
Kustomize inputs, changed-path selection, or rendered fleet discovery.

For generated ApplicationSet behavior, see [ApplicationSets](/docs/applicationsets/).
For repository shapes, see [Repository topologies](/concepts/topologies/).

### Select Applications by label

`-l` or `--selector` takes a Kubernetes label selector and matches it against
`Application.metadata.labels`. The commands that run on many Applications
use it:

| Command | What the selector limits |
| --- | --- |
| `get apps` | The Applications that are listed. |
| `get images` | The Applications that are rendered for the image list. |
| `build apps` | The Applications that are rendered and printed. |
| `test apps` | The Applications that are tested. |
| `diff apps`, `diff images` | The Applications that are rendered and compared on both sides. |
| `diag` | The Applications that are validated against their AppProjects and, with `--render`, rendered. Without `--render`, diag uses static discovery, so it does not see child Applications that only rendering finds. |
| `plugin-policy init`, `plugin-policy doctor` | The Applications that are analyzed for plugin use. |

drydock still discovers every Application, because discovery must read the
whole repository. A command that renders then renders only the selected
Applications. `diag`
also reports discovery, settings, and plugin policy diagnostics, because these
belong to the repository and not to one Application.

`build app`, `test app`, and `diff app` name one Application, so a selector
has nothing to choose. They still accept `-l` so that old scripts keep
working, but they ignore it and print a deprecation notice. The flag does not
show in their help.

In a diff, an Application that exists on only one side matches with its
labels on that side. An Application that exists on both sides matches when
its labels on either side match, and it is then compared on both sides. So a
selected Application shows its added and removed resources, and a label change
does not split it into an added and a removed Application. With changed-only
selection, which is the default, drydock diffs an Application only when the
selector selects it and the change reaches it.

When the selector matches no discovered Application, the command still
succeeds with an empty result and reports a `selector.no-match` warning with
its other diagnostics: on stderr, or in the markdown or structured report when
diagnostics go there. The warning tells an empty result from a selector apart
from an empty repository. `test apps` then prints
`No Applications matched the selector.` A static `diag` run adds to the
warning that `--render` also finds the child Applications that rendering
discovers.

The warning is strict-exempt: `--strict` does not turn it into an error or
fail the run, because an empty selection is a valid answer to the selector.

A changed-only diff with no changed path returns before it discovers any
Application, so it reports no `selector.no-match` warning. With a selector,
the changed-only warnings that render every Application, such as
`diff.changed-only-settings`, say `rendering all selected Applications`,
because drydock renders only the selected ones.

A child Application that drydock finds by rendering its parent has the
tracking metadata that Argo CD sets on it, from the tracking settings of the
repository. Under label tracking, the child has the label
`app.kubernetes.io/instance` (or the configured
`application.instanceLabelKey`) with the parent name, and `-l` can select on
it. A selector does not add the children of a selected parent: each child
must match on its own labels. When the repository also commits the child
manifest as a static file, the static copy wins over the rendered one, so
labels that only the parent's render adds do not count. Hide the static copy
with `--discover-ignore` to select on the rendered labels.

## Build Commands

Build every discovered Application:

```bash
drydock build apps --path .
```

Build exactly one Application by `metadata.name`:

```bash
drydock build app renovate --path .
```

Use `NAMESPACE/NAME` when a name appears in multiple namespaces:

```bash
drydock build app argocd/my-app --path .
```

`build app` errors when no discovered Application matches. The unqualified
`NAME` form must identify exactly one Application.

`build` prints a `---` separated YAML document stream by default. Use `-o json`
for one `v1` `List` document whose `items` hold the rendered objects; both
formats keep diagnostics on stderr, and any other format is rejected before an
Application renders.

When one selected Application fails to render, embedding callers receive
partial results containing successful manifests, diagnostics, and
per-Application statuses. CLI `build` commands keep stdout parseable:
diagnostics go to stderr, and invalid partial manifest streams are not mixed
into stdout.

Use `--parallelism N` on render-backed commands to render up to `N`
Applications concurrently. Multi-Application `test` and `diff` commands default
to bounded host CPU parallelism; single-Application commands default to `1`.
Parallel rendering preserves selected Application order for manifests,
statuses, diagnostics, cache events, and structured output.

Rendering supports directory sources, directory Jsonnet, Kustomize sources,
local Helm charts, Kustomize `helmCharts`, remote Kustomize HTTP(S) files and
Git refs, Argo CD chart-only remote Helm sources (HTTP(S) and schemeless
Helm-OCI repositories with `chart:`), and first-class OCI artifact sources
(every `repoURL: oci://...`).
By default, Git sources use the local `--path` tree when the source path
exists there. Use [`--resolve-git-sources`](/concepts/source-acquisition/#resolving-git-paths-by-revision)
to resolve Git paths by repository and revision, including during fleet
discovery. Use `--repo-map URL=PATH` to force a repository URL to a local
checkout even with this flag.

OCI artifact sources resolve digest, exact-tag, or semver-constraint
revisions against the registry, cache the pulled image under the OCI cache
root (`--oci-cache-dir PATH` overrides it), and render the extracted content
at the source `path` (default `.`), applying the `helm` block when the
content is a chart. `spec.source.chart` is ignored on `oci://` sources, as in
Argo CD's OCI-before-Helm dispatch, and reported once per source as the
advisory `source.oci-chart-ignored` warning, which `--strict` does not
escalate; `chart:` plus `path:` is valid. OCI sources cannot be `$ref`
value-file sources. Private registries authenticate through
`--registry-config` (per registry host) or the
`--oci-username`/`--oci-password` override. See
[Source acquisition](/concepts/source-acquisition/#oci-artifact-sources) for
revision, cache, credential, and offline details.

Capability-gated charts can render optional resources only when a Kubernetes
version or API version is available. drydock derives a default Kubernetes
version from its embedded Helm libraries, so the default already
tracks a real cluster version. Use `--kube-version` to set the version of
the destination cluster. A per-app `kubeVersion` wins over it, as in Argo CD.
drydock checks a chart `kubeVersion` constraint only against an explicit
version. Use repeatable
`--api-versions` to give the API versions of the destination cluster for
capability-gated rendering. The values are deduped and sorted. An app with
per-app `apiVersions` uses only those, as Argo CD does
(`GetAPIVersionsOrDefault`). Values accept the `group/version` form (`monitoring.coreos.com/v1`) or the
full `group/version/Kind` form (`monitoring.coreos.com/v1/ServiceMonitor`); many
charts check the `group/version/Kind` form against `.Capabilities.APIVersions`,
so pass that form when a gated resource still does not render. Both flags are
common render flags, available on the render-backed commands (`build`, `test`,
`diff`, and `get`, in their `app`/`apps` forms). See
[Troubleshooting renders](/cookbook/troubleshooting-renders/) for examples.

Application sources that explicitly name the `argocd-vault-plugin` plugin use
native AVP compatibility by default. The same native path is used for
discovered CMP aliases whose generate command safely normalizes to
`argocd-vault-plugin generate .`. drydock renders the source through its native
renderers, then replaces supported AVP placeholders with deterministic redacted
values. Use `--enable-avp-compat` to force the same placeholder redaction for
ordinary native-rendered sources that are not modeled as plugin sources.

AVP compatibility does not execute the AVP binary, a config-management plugin
command, a shell, the Helm CLI, or the Kustomize CLI. For trusted
command-backed plugins, use [Plugin policy](/plugin-policy/) with
`engine: exec` or `engine: container` and `--enable-plugins`.

Repositories using [KSOPS](https://github.com/viaduct-ai/kustomize-sops) can
use `--enable-ksops-compat` to render `apiVersion: viaduct.ai/v1 / kind: ksops`
kustomize generators as deterministic placeholder manifests without decryption.
Secret structure and key names are preserved; encrypted values are replaced by
a deterministic placeholder (`drydock-ksops-redacted-<12hex>`), with Secret
`data:`/`binaryData:` and ConfigMap `binaryData:` values encoded as valid
base64 (plain elsewhere). No decryption key, network call, or exec is
involved. Pair with `--skip-secrets` to suppress placeholder Secrets from diff
output. When drydock finds an `argocd-cm`, a KSOPS generator also needs
`--enable-alpha-plugins` in `kustomize.buildOptions`, as in kustomize, and a
KSOPS exec function needs `--enable-exec` too. Without that flag, kustomize
skips the function, and drydock adds only the configuration of the
generator, which kustomize drops at the end of the build, with a warning.

```bash
drydock diff apps --repo . --ref HEAD --ref-orig origin/main --enable-ksops-compat --skip-secrets
```

Value-only sops rotations (changing only the ciphertext without renaming keys)
render identically under `--enable-ksops-compat` because the placeholder
derives from key identity, not ciphertext. "No diff" does not mean "no change"
for rotated secrets.

Repositories tagged with `argocd` or `gitops` are not always Argo CD
Application fleet repositories. `drydock test apps` reports zero Applications
when no `Application` or supported `ApplicationSet` objects are discovered.

For acquisition, cache, auth, and remote source details, see
[Source acquisition](/concepts/source-acquisition/).

## Plugin Policy Onboarding

`drydock plugin-policy init` statically inspects Applications, supported static
ApplicationSet inputs, readable Argo CD CMP settings, and sidecar image
candidates. It disables plugin policy loading for the inspection and does not
render Applications or run plugin commands.

When trusted CMP evidence is clear, `init` can scaffold native policy entries:
AVP CMP aliases become `engine: avp-compat`, and compatible `kustomize build`
CMPs become `engine: native-kustomize`. Other plugins use the fallback
scaffold engine.

For repositories whose Applications are visible only after plugin-rendered
bootstrap, start from the matching plugin policy example or existing CMP
policy, then use `plugin-policy doctor` to check readiness.

By default, `init` writes YAML to stdout:

```bash
drydock plugin-policy init --path .
```

Use `--write` for `.drydock/plugins.yaml`, or `--output` for another
repository-relative policy path. Existing files require `--overwrite`.

```bash
drydock plugin-policy init --path . --write
drydock plugin-policy init --path . --output .drydock/plugins.container.yaml
```

Generated YAML includes the `yaml-language-server` schema modeline. The
fallback scaffold engine is `container`; pass `--engine exec` explicitly for
host-process policy. An explicit `--engine` overrides native engine
suggestions. Digest-pinned sidecar images may be inferred. Tag-only image
candidates remain placeholders unless `--allow-mutable-image-tags` is passed.

`drydock plugin-policy doctor` reports onboarding readiness and gate failures
without executing plugins:

```bash
drydock plugin-policy doctor --path .
drydock plugin-policy doctor --path . --plugin-policy-ref main --enable-plugins -o json
```

Default missing `.drydock/plugins.yaml` is reported as readiness `FAIL`; an
explicit missing `--plugin-policy-path` is a command error. `-o json` provides
deterministic `status` and issue `code` fields. `--strict` exits nonzero on
readiness `FAIL` after rendering the report.

Readiness statuses are `PASS`, `WARN`, and `FAIL`. Issues can also carry
`INFO`, which is reported but never changes readiness; an explicit
`allowMutableImageTag: true` is reported that way.

## Render Tests

Test every discovered Application without printing manifest bodies:

```bash
drydock test apps --path .
```

Test exactly one Application:

```bash
drydock test app renovate --path .
drydock test app argocd/my-app --path .
```

Default text output prints one status line per selected Application:

```text
PASS renovate
FAIL argocd/broken Application argocd/broken source[0] path="..." ...
SKIPPED argocd/skipped unsupported ApplicationSet generator ...
```

When `test apps` discovers no Applications, text output prints
`No Applications discovered.` and structured JSON output prints `[]`. When
`-l` matches no Application, text output prints
`No Applications matched the selector.` instead.

Status values are:

| Status | Meaning |
| --- | --- |
| `PASS` | The Application rendered successfully. |
| `FAIL` | Rendering, planning, or runtime validation failed. |
| `SKIPPED` | Discovery or expansion preconditions prevented safe rendering. |

`test apps` and `test app` return exit code `0` only when every selected
Application passes. Any `FAIL`, `SKIPPED`, or runtime failure returns exit code
`2`.

`drydock test apps` and `drydock test app` validate configured custom Argo CD
health Lua by default. Validation is offline and runs against rendered desired
manifests, not live Argo CD Application health aggregation. Use
`--skip-lua-health` to isolate render failures or benchmark render-only
behavior:

```bash
drydock test apps --path . --skip-lua-health
```

When `test apps` writes text output to a terminal, statuses stream as each
Application completes. Status labels are colored, a single stderr progress
counter updates in place when stderr is also a terminal, and a final summary is
printed after the status lines. Redirected text output stays plain and
buffered.

Structured status output is available with `-o json` and `-o yaml`:

```bash
drydock test apps --path . -o json
drydock test apps --path . -o yaml
```

For stdout, stderr, and format rules, see [Output controls](/workflows/output/).

## Diagnostics

Run repository diagnostics without printing rendered manifests:

```bash
drydock diag --path .
```

By default, `diag` uses static repository discovery, ApplicationSet expansion,
and settings metadata without rendering Applications, and validates the
discovered Applications against local `AppProject` manifests (source
repositories, destinations, and source namespaces). It prints diagnostics to
stderr and returns an error when runtime failures or error-severity diagnostics
are found. Use `--strict` to promote warnings to errors.

Text diagnostics are printed as `<severity> <code>: <message>`, followed by
the source path and pointer when known, for example
`warning appset.unsupported-generator: …`. The code is the same stable `code`
that `-o json`, `-o yaml`, and markdown reports carry.

`diag` refuses broad roots such as the filesystem root or the current user's
home directory. Run it from the GitOps repository root or pass `--path` to that
repository.

Use `--render` when the diagnostic report should include render-backed
diagnostics. `--cache-events` and `--plugin-executions` also opt into the
render-backed path so source-acquisition and plugin execution metadata reflect
Application rendering.

Use `-l` to validate and render only some Applications, for example
`drydock diag --path . --render -l team=payments`. Discovery, settings, and
plugin policy diagnostics are still reported for the whole repository.

Structured diagnostic output can include a redacted settings summary:

```bash
drydock diag --path . --settings -o json
drydock diag --path . --settings -o yaml
```

The settings summary is CLI-only. It reports parsed resource-customization
metadata such as action names, `useOpenLibs`, and SHA-256 hashes for
health/action Lua. It does not print raw Lua bodies, embedded secret-looking
strings, or live-cluster state.

When local `AppProject` manifests are present, `build`, `test`, `diff`, `diag`,
and the Go API report source repository, destination, and source namespace
validation diagnostics from those manifests. `diag --render` adds the
render-backed rendered-resource allow/deny policy diagnostics.

Project diagnostics default to `--project-diagnostics=actionable`. In this
mode, drydock keeps known local denials visible, including missing projects,
denied source repositories, denied destinations, denied source namespaces, and
denied rendered resources. AppProject diagnostics that cannot be conclusively
enforced offline are hidden by default. That includes `project.unresolved`:
when the repository declares no AppProject, an Application naming one
validates against the permissive implicit `default` project, and this
diagnostic records that so `all` mode can show it.

Use `--project-diagnostics=all` for full AppProject audit output during
compatibility investigations, or `--project-diagnostics=off` to suppress
AppProject diagnostics entirely.

RBAC roles and policies are parsed and reported as metadata only when full
project diagnostics are enabled; Argo CD authorization is not simulated. Sync
windows, orphaned-resource tracking, source signature verification, and
destination service account impersonation are runtime-bound and are not
evaluated offline.

Repository credential matching diagnostics use discovered repository Secret
metadata only and never read secret credential fields. Cluster Secret
diagnostics likewise use only `name`, `server`, `namespaces`,
`clusterResources`, and `project` metadata; credential/config fields are not
decoded, retained, or printed.

For stable diagnostic codes in CI, use rendered structured diagnostics:

```bash
drydock diag --path . --render -o json
```

`argocd-cmd-params-cm` settings are parsed as runtime-boundary metadata when
they imply live repo-server, controller, or ApplicationSet controller behavior.
They may produce diagnostics and settings summaries, but they do not mutate
drydock render behavior. There are seven exceptions:

- `reposerver.max.combined.directory.manifests.size`: drydock applies it as
  the limit on the combined file size of one directory source, with the
  repo-server default `10M` when it is not set.
- `reposerver.allow.oob.symlinks`: unless it is `true`, a source fails when
  the tree it renders from holds an out-of-bounds symlink, as in Argo CD.
  The repo-server reads `true` and `false` in any case, and any other value
  as `false`.
- `applicationsetcontroller.enable.progressive.syncs`: unless it is `true`,
  drydock ignores RollingSync strategies, as Argo CD does. When it is `true`,
  an ApplicationSet with an empty RollingSync steps list generates no
  Applications, and drydock checks the other steps. The ApplicationSet
  controller reads the value as the repo-server reads the key above. See
  [RollingSync Strategy](/docs/applicationsets/#rollingsync-strategy).
- `applicationsetcontroller.enable.new.git.file.globbing`: unless it is
  `true`, the Git files generator matches its patterns as `git ls-files`
  pathspecs. When it is `true`, it matches them as doublestar globs.
- `reposerver.include.hidden.directories`: when it is `true`, the Git and
  OCI directory generators also list hidden directories. See
  [Git Generators](/docs/applicationsets/#git-generators).
- `reposerver.enable.git.submodule`: unless it is `false`, a fetched Git
  source and a `--ref` snapshot hold the content of their submodules, as
  the repo-server checkout does. See
  [Git submodules and Git LFS](/compatibility/#git-submodules-and-git-lfs).
- `applicationsetcontroller.enable.git.submodule`: unless it is `false`,
  the Git generators see submodule content. Both keys read `false` in any
  case as off, and any other value as on.

drydock also applies two keys to diffs:

- `controller.ignore.normalizer.jq.timeout`: the time one jq ignore-rule
  deletion may run before drydock skips it, as the Argo CD controller does.
  drydock reads it as the controller does: a duration such as `1500ms` or
  `2d`. An empty, zero, negative or unparseable value means 1 second.
- `controller.diff.server.side`: when it is `true`, drydock compares every
  Application with the rules of server-side diff, as the Argo CD controller
  does. An Application with the `ServerSideDiff=false` compare option still
  uses the client-side diff. The controller reads `true` in any case as on,
  and any other value, such as `1` or `yes`, as off. See
  [Local Diffs](/workflows/local-diffs/).

The repository can install Argo CD from the argo-cd Helm chart. Then drydock
reads these keys from the rendered `argocd-cmd-params-cm`, which the chart
makes from `configs.params`. When the render reads a committed values file
or settings ConfigMap, the rendered ConfigMap replaces it. Otherwise two
`argocd-cmd-params-cm` objects with the same name and namespace follow the
discovery precedence in [Discovery Commands](#discovery-commands): one wins,
and a copy that differs gives a `discovery.duplicate` warning.

## Cache Commands

Print resolved cache roots:

```bash
drydock cache path
```

List recognized Git, chart, remote Kustomize, OCI artifact, and render output
cache entries:

```bash
drydock cache list
drydock cache list --source chart -o json
drydock cache list --source oci -o json
```

`--source` accepts `git`, `chart`, `remote`, `render`, or `oci`. OCI artifact
entries list with source `oci` and kind `image`, keyed by repository URL and
resolved digest.

The Git LFS objects that drydock downloads are in the `lfs` directory of the
Git cache root that `drydock cache path` prints. `drydock cache list` shows
each object as a `git` entry of kind `lfs`, keyed by its SHA-256, with its
size and last use. `cache prune` removes objects by last use or by size,
and `cache delete --source git` removes them. See
[Git LFS](/concepts/source-acquisition/#git-lfs).

Report stale entries without deleting them:

```bash
drydock cache prune --older-than 720h --dry-run
drydock cache prune --max-size 4Gi --dry-run
```

Delete a specific entry or all selected entries:

```bash
drydock cache delete --source git --key HASH --yes
drydock cache delete --source remote --all --dry-run
```

`cache prune` and `cache delete` require `--yes` for non-dry-run deletion.
Dry-runs never require confirmation and leave cache files in place.

Cache lifecycle commands are local filesystem operations only. They do not
render Applications, clone or fetch Git repositories, fetch Helm charts, fetch
remote Kustomize resources, or read credential flags. They operate only on
recognized drydock Git, chart, remote-resource, OCI artifact, and render
output cache entry roots and reject cache roots that resolve inside the
current working
directory, selected repository roots, Git repository trees, or
symlink-resolved equivalents. Render output entries are selected with
`--source render` and `--render-cache-dir`; plugin cache mount roots remain
excluded (policy-managed).

For cache boundaries, offline behavior, and credentials, see
[Source acquisition](/concepts/source-acquisition/).

## CI Helper Commands

`drydock pr comment` posts or updates a single sticky pull request comment on
the host SCM. It is the one drydock command that calls a provider API; render,
diff, test, get, and diag paths never do.

```bash
drydock pr comment \
  --number 12 \
  --message-id 12/drydock-diff \
  --body-file comment.md
```

| Flag | Default | Behavior |
| --- | --- | --- |
| `--api-url` | `$GITHUB_API_URL`, else `https://api.github.com` | API base URL |
| `--repository` | `$GITHUB_REPOSITORY` | Target repository as `owner/name` |
| `--number` | required | Pull request number |
| `--message-id` | required | Sticky comment identity |
| `--body-file` | required | Comment body file; `-` reads standard input |
| `--token-env` | `DRYDOCK_GITHUB_TOKEN` | Environment variable holding the token |
| `--timeout` | `30s` | Overall request timeout |

The token is read from the environment only, never from a flag value or any
other argument. By default the command reads `DRYDOCK_GITHUB_TOKEN` and falls
back to `GITHUB_TOKEN` when it is empty. Passing `--token-env` names the one
variable to read and disables that fallback, so a misspelled or unset variable
fails loudly instead of sending a GitHub-issued token to whatever `--api-url`
names. When no token is found the command fails without printing any value.
Tokens are redacted from error messages, and redirects are refused so a token
never travels to another host.

Stickiness comes from a hidden marker that the command writes as the first
line of the body:

```html
<!-- add-pr-comment:12/drydock-diff -->
```

The command lists existing pull request comments, updates the first one whose
body contains that marker regardless of author, and creates a new comment
otherwise. The marker is byte-identical to the one written by
`mshick/add-pr-comment`, so comments created by that action before drydock
took over commenting keep being updated in place. Success prints one line,
`created <url>` or `updated <url>`. Any failure exits with code 2.

Because the issue-comment API is the same on GitHub, Forgejo, and Gitea, the
command works on all three. Forgejo and Gitea Actions runners export
`GITHUB_API_URL`, `GITHUB_REPOSITORY`, and `GITHUB_TOKEN`, so no extra flags
are needed there; on Forgejo the token needs `write:issue`.
