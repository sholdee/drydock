---
title: Pull Request Checks
---

## Use The PR Action

```yaml
name: drydock

on:
  pull_request:
    branches: [main]

permissions:
  contents: read
  pull-requests: write

jobs:
  drydock:
    runs-on: ubuntu-latest
    steps:
      - uses: sholdee/drydock/pr-action@main
        with:
          version: vX.Y.Z
          comment-mode: both
          skip-secrets: "true"
```

## Own The Commands

```yaml
- uses: actions/checkout@v6
  with:
    fetch-depth: 0
    # drydock never needs the job token; keep it out of .git/config.
    persist-credentials: false
- uses: sholdee/drydock/setup-action@main
  with:
    version: vX.Y.Z
- run: drydock test apps --path .
- run: >-
    drydock diff apps --repo . --ref HEAD
    --ref-orig origin/${{ github.base_ref }}
- run: >-
    drydock diff images --repo . --ref HEAD
    --ref-orig origin/${{ github.base_ref }} -o markdown
```

## Tighten The Gate

```yaml
with:
  strict: "true"
  strict-changed-only: "true"
  fail-on-diff: "true"
```

To fail a pull request that adds an image that was never pushed, add
`--check-images` to the image diff. This step uses
`--registry-config` for private registries:

```yaml
- run: >-
    drydock diff images --repo . --ref HEAD --ref-orig origin/main
    --check-images --registry-config "$HOME/.docker/config.json"
    --exit-code=false
```

Use `pr-action` for the standard render test, manifest diff, image diff,
artifacts, source cache, and sticky comments. Use `setup-action` when workflow
YAML should own every drydock command.

Full inputs, outputs, permissions, and token behavior are in the
[GitHub Actions guide](/workflows/github-actions/).
