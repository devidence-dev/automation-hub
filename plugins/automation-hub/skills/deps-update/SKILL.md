---
name: deps-update
description: "Apply a YAML update report (sections `images`, `dependencies`, `charts` and `infra`, the automation-hub/Renovate dependency-report format) to the local devidence-dev repos in one pass: Docker images, dependencies (Go via go get, Python via uv, npm/bun, workflows) charts and infra tool versions, using docker run. It applies every safe update, leaves majors and breaking changes untouched, and ends with a summary table. Use when the user pastes a YAML with `scanned_at` and any of `images:`, `dependencies:`, `charts:` or `infra:`, or asks to update dependencies/images from the report."
---

# deps-update

Apply the update report to `${DEPS_UPDATE_REPOS_ROOT:-$HOME/repositories}/<repo>`. Local changes only: **never** `git commit` or `git push`. You may run `git add` and show the diff.

## Input

Pasted YAML or a file path:

```yaml
scanned_at: "..."
images:
  - repo: "devidence-dev/<repo>"
    fork: false
    files:
      - path: "<path inside the repo>"
        updates:
          - { name, current, new, type: major|minor|patch }
dependencies:  # same shape
charts:        # same shape
infra:         # same shape
```

Any section may be missing. Process them in this order, in one pass and without stopping: images first, because the dependency containers use the versions they leave in the repo.

## Preparation

1. Map `devidence-dev/<repo>` to `${DEPS_UPDATE_REPOS_ROOT:-$HOME/repositories}/<repo>`. If it does not exist, record it as skipped and continue. Do not clone.
2. `fork: true`: skip the repo and record it.
3. Per repo: `git status --short`. If a file to edit already has uncommitted changes, do not edit it: record its updates as skipped with that reason.
4. Resolve duplicates of the same `name` in one file (e.g. node major + minor) with the **Version selection** rules before editing.

## Version selection

Do not stop to ask. Every update that is not applied goes in the final table with its reason.

- **patch / minor**: apply directly.
- **`0.y` minor** (`0.12.x` to `0.13.x`): semver allows breaking changes here. Apply it and keep it only if the validation of its ecosystem passes (see **Failed validation**).
- **major**: never apply. Record it as skipped with a one-line breaking-change risk. If a minor/patch alternative exists for the same `name`, apply that instead.
  - A Go major (`v1` to `v2`) changes the module path (`.../v2`) and imports: say so in the risk.
- **Breaking change outside a major**: if the report or the release notes you consulted state one, treat the update as a major.
- **node**: stay on the current major and take its newest minor/patch among the report's options. A new major is skipped like any other; say in the risk whether it is already LTS, per `https://nodejs.org/dist/index.json` (field `lts` not `false`).
- **Consistency**: the same tool must end at the same version across the whole repo (e.g. node in `Dockerfile`, `.nvmrc` and `package.json` `engines`; `oven/bun` in `Dockerfile` and `.devcontainer`), even if one report section lists it and another does not. If one occurrence is skipped, leave every occurrence at its current version.

## Failed validation

The files of an update are clean before this run (see **Preparation**), so a failure can be undone with `git restore` on the files this run edited in that ecosystem. Retry the updates one by one, keep those that pass, and record the others as failed with the decisive error line.

## Images

Edit only the version text, keeping the existing format:

- **Dockerfile** `FROM img:<ver><suffix>`: change only the version, keep the suffix (`-alpine`, `-slim-trixie`) and `AS <stage>`. If there is an `@sha256:...`, resolve the new digest with `docker buildx imagetools inspect img:<tag>` and replace it.
- **devcontainer.json**: `image` same as Dockerfile. `features` (`ghcr.io/devcontainers/features/x:<ver>`): change the tag.
- **k8s/helm YAML** (`values.yaml`, manifests): change `tag:` or `image: img:<ver>`, keeping the `v` prefix if present.

Run `docker build` of a modified Dockerfile only if the user asks.

## Dependencies and charts

All tools run in a container, never locally. Base for all:

```bash
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD":/app -w /app <image> <cmd>
```

Use as `<image>` the version left in the repo's Dockerfile by the image updates (golang, node, bun, python). If the repo has no Dockerfile with that image, use the version from the `go` directive / `.nvmrc` / `requires-python`.

### Go (`go.mod`)

```bash
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOMODCACHE=/tmp/gomod \
  -v "$PWD":/app -w /app golang:<ver>-alpine \
  sh -c 'go get <mod>@<new> [<mod>@<new> ...] && go mod tidy && go build ./...'
```

- One single call with all of the repo's modules.
- Exact version from the report (`go get mod@ver`), not bare `go get -u`: `-u` also bumps transitive deps outside the report.
- Do not touch the `go` directive or `toolchain` unless the report asks for it.

### Python (`pyproject.toml`)

- Dependency with a range (e.g. `uv_build>=0.12.0,<0.13.0`): move the range to the new version keeping its shape (`>=0.13.7,<0.14.0`).
- Then regenerate the lock:

```bash
docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e UV_CACHE_DIR=/tmp/uv \
  -v "$PWD":/app -w /app ghcr.io/astral-sh/uv:<ver>-debian-slim \
  uv lock --upgrade-package <name>
```

- `<ver>`: the uv/uv_build version from the report, or the repo's.
- `[build-system]` entries are not in `uv.lock`; for those, editing the range is enough.

### Node / Bun (`package.json`)

- Edit the version in `package.json` keeping the prefix (`^`, `~`, exact). `engines.node` and `.nvmrc` follow the node rule (keep the `v` in `.nvmrc` if present).
- Regenerate the lock based on which file exists:
  - `bun.lock`: `oven/bun:<ver>` with `bun install --ignore-scripts`
  - `package-lock.json`: `node:<ver>-alpine` with `npm install --ignore-scripts`

### Text edits only

- **Reusable workflows / actions** (`uses: owner/repo/...@<ref>`): respect the ref style. If it is floating (`@v1`) and the update is a minor/patch of the same major, nothing changes: record it as "already covered". If it is a major, the majors rule applies and the ref stays as it is.
- **ArgoCD/Helm** (`targetRevision`, chart `version`): change the value keeping the quotes. Entries of the `charts:` section use this rule: in the file at `path`, change `targetRevision` only in the source block whose `chart:` equals `name`, because one file can hold several sources, keeping the quotes; the majors rule applies.

## Infra

Entries of the `infra:` section are versions pinned by hand. The majors rule applies.

- **Ansible variables** (`k3s_version`, `argocd_cli_version`, `kubectl_version`, `helm_version`): edit only the value in the file at `path`, keeping the `v` prefix and the `+k3sN` suffix. Do not run a playbook.
- **Argo CD** (`homelab`): the CLI (`argocd_cli_version`) and the server (the `install.yaml` URL in `kubernetes/bootstrap/argocd/kustomization.yaml`) must end at the same version, even if the report lists only one.
- **`openwrt_version`, `haos_version`**: edit the value and keep the quotes. It only affects a new VM; in the note, say that the running VM is upgraded separately.
- **`actions/runner`**: do not edit the `values.yaml` tag, the image for it does not exist yet. Record it as skipped with the note "run the github-runner build-and-deploy workflow with `runner_version=<new>`".

## Wrap-up

1. `git add` the touched files per repo (no commit).
2. End with one summary table, one row per update of the report, sorted by repo and then file:

   | Repo | File | Name | Current → New | Type | Status | Note |
   |---|---|---|---|---|---|---|

   - `Status` is `Applied`, `Skipped`, `Failed` or `Covered` (already covered by a floating tag).
   - `Note` is empty for `Applied`. Otherwise it holds the reason: major with its one-line risk, breaking change, fork, missing repo, uncommitted changes, or the decisive error line.
   - Below the table, give the count per status.
3. Remind the user that commit/push is theirs to do.
4. For each repo with applied updates, read its `Makefile` (and README) for the targets that apply what changed, and list the exact commands for the user to run after commit and push. Never run them. If a change has no target, say so; do not invent one. Known cases in `homelab`:

   | Changed | Commands |
   |---|---|
   | `k3s_version` | `make backup-data NODE=geekom`, then `make upgrade-k3s NODE=geekom` |
   | `helm_version` | `make upgrade-helm NODE=geekom` |
   | `argocd_cli_version` | `make upgrade-argo-cli NODE=geekom` |
   | Argo CD server manifest | `KUBECONFIG=kubeconfig kubectl apply --server-side --force-conflicts -k kubernetes/bootstrap/argocd/` |
