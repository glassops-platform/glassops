# GlassOps™

[![Docs Governance & Build](https://github.com/glassops-platform/glassops/actions/workflows/docs-governance-deploy.yml/badge.svg)](https://github.com/glassops-platform/glassops/actions/workflows/docs-governance-deploy.yml)
[![Pages Deployment](https://github.com/glassops-platform/glassops/actions/workflows/pages/pages-build-deployment/badge.svg)](https://github.com/glassops-platform/glassops/actions/workflows/pages/pages-build-deployment)
[![Release](https://img.shields.io/github/v/release/glassops-platform/glassops)](https://github.com/glassops-platform/glassops/releases/latest)
[![GitHub Marketplace](https://img.shields.io/badge/Marketplace-GlassOps%20CLI-blue?logo=github)](https://github.com/marketplace/actions/glassops-cli)

> **Governance-first Salesforce DevOps.**

## Status

GlassOps is a CI-agnostic command line tool that acts as the CI/CD layer for Salesforce delivery, with other platforms possible later. It is written in Go and ships as release binaries, a container image and a GitHub Action. The action is listed on the GitHub Marketplace as [GlassOps CLI](https://github.com/marketplace/actions/glassops-cli) and runs one `glassops` command in the container. The CLI replaced the older GitHub Action runtime that this repository once held.

The current release is v1.11.0. With `gate --read --default-branch`, a site or report built from the default branch can read production under a read PERMIT, with the same proof that its login cannot write and the same signed results that a pull request read has. A dropped connection while GlassOps reads the result of a validate or a deploy no longer ends the run. v1.10.0 let `policy.decisions` name the recorded decision behind a policy rule, such as an ADR number, and `gate` writes it on the rule's check in the signed PERMIT. With `policy.agents` on, which is not the default, `gate` also signs into the PERMIT the signs of coding agents it found in the change. That is evidence, and it never changes a verdict. `gate --ops` accepted an operation that runs as a read-only login, by guarding the org through the login's inspector. v1.9.0 let a change that touches only policy files move the target's deployed tag: with `policy.prior_policy` on, `gate` judges it by the old and the new policy and issues a policy PERMIT, and `deploy` moves the tag with no org login. The config could now list the test levels each tier allows, and `--test-level` picked one of them for a run, bound into the PERMIT. `glassops test --level` was held to the same list. A workflow that pushes the deployed tag itself could set `--push-tag=false` and get no warning. v1.8.0 made a deploy gate know when a change touches the files that decide policy. It reads `change.policy_touched` and related facts from git, `policy.protected_paths` adds your own files to that set, and with `policy.prior_policy` on, a change to a policy file must also pass the policy at the target's deployed tag. On GitHub, a deploy gate denies when the remote has the target's deployed tag and the checkout does not. `doctor` checks the credential contract for pull request jobs. A label approval for `separation_of_duties` or `destructive_needs_label` counts only when it was added after the last push. The images moved to Salesforce CLI 2.162.7, and every sf plugin in them is installed from a committed lockfile. v1.7.1 fixed the image, which since v1.6.1 held newer dependencies of the Salesforce CLI than its release pins. JWT logins then came out DPoP bound, and an exec step that called `sf api request rest` after one could fail with "Session expired or invalid". v1.7.0 released a classic Salesforce agent as a new version: the new version is deployed inactive, the agent's tests run against it, and only when they pass does the agent switch over. A read operation now signs a statement of the files it wrote, with the same identity as its PERMIT, and `glassops evidence verify-results` checks those files in a later job. `glassops evidence rollup` counts what a set of PERMITs decided, and the GitHub action keeps the sf plugins that `setup` installs for later steps in the job. v1.6.1 moved the image to Alpine 3.25 and Node 26, the active Node LTS. v1.6.0 added the read PERMIT: a trusted job reads production for a pull request as a login that an inspector login proved cannot write. A run can sign the PERMIT for an operation such as a cache refresh before its deploy, so it holds every PERMIT before production changes. When Sigstore signing fails, `gate` records why and can wait for the transparency log to come back. Operations log in as their own named login. v1.5.0 added `glassops evidence pack`, which copies a governed run's PERMIT and step results into one folder with an index, so anyone can check a Sigstore PERMIT with `cosign` alone. v1.4.0 added governed operations: commands declared in `glassops.yaml` that run against a target under their own PERMIT from `gate --ops`, with values bound at gate and run as an argument list with no shell, plus `glassops op`, `glassops setup` and named logins on one target. v1.2.0 let each target choose a full or delta plan, ran pipeline exec steps logged in to a target under the PERMIT, and denied a PERMIT after a failed validate on production. v1.1.0 added opt-in Sigstore signing, Rego rules, a pull request comment and OpenTelemetry export. v1.0.0 was the first final release. All releases are on the [releases page](https://github.com/glassops-platform/glassops/releases). GlassOps has deployed a real Salesforce project to production through its full deploy pipeline: plan, validate, gate, deploy, verify and report, in a protected GitHub environment. [What is in which release](docs/reference/releases-and-licenses.md#what-is-in-which-release) lists every command and feature with the release that first has it.

---

## What Exists Today

### The `glassops` CLI

The CLI lives at the repository root (`cmd/`, `internal/`, `schemas/`). Each step is its own command, and `glassops run` runs a whole pipeline of them. Salesforce is the built-in provider, and provider `exec` runs your own commands for any other deploy tool. The CI layers are GitHub Actions, Bitbucket Pipelines and GitLab CI. The last two have not run on a real runner yet.

| Command | What it does |
|---|---|
| `init` | Detects the provider and CI system, then writes `glassops.yaml` and a CI file |
| `doctor` | Checks the config, tools, git checkout and environment variables. With `--auth` it also logs in to targets |
| `describe` | Logs in to a target, runs the org Id guard and records what the target reports |
| `plan` | Works out the change set between two git refs |
| `validate` | Runs a check-only validate of the change set. On a scratch org it first seeds what a destructive change needs |
| `gate` | Evaluates the policy rules for a target into a signed PERMIT |
| `permit verify` | Checks that a PERMIT is signed, unexpired and bound to this target, commit, plan and config |
| `deploy` | Deploys the change set, only under a valid PERMIT, then moves the deployed tag |
| `verify` | After a deploy, checks that the target holds what the plan says |
| `report` | Summarises every result as markdown and SARIF |
| `evidence pack` | Copies the PERMIT and every step result into one folder with an index, for archiving or publishing |
| `evidence rollup` | Counts what a set of PERMITs decided, per rule, kind and tier, across many runs |
| `evidence verify-results` | Checks a read operation's signed results statement and the files in its output folder |
| `env create`, `env delete`, `env sweep` | Create, delete and sweep ephemeral scratch orgs that later steps use |
| `test` | Runs Apex tests with coverage on a target and writes JUnit XML |
| `check` | Runs your own project scripts |
| `analyze` | Runs the Code Analyzer and records violation counts. Needs `analyze.enabled: true` and the `glassops-analyzer` image |
| `run` | Runs a named pipeline from `glassops.yaml`, such as the default `pr` and `deploy` |

Commands exit 0 on pass, 1 on a failed check and 2 on a tool error, and every command except `report`, `evidence pack`, `evidence rollup` and `evidence verify-results` writes a result file to `.glassops/results/`. See the [CLI reference](docs/reference/cli.md), the [configuration reference](docs/reference/config.md), [PERMIT and rules](docs/reference/permit-and-rules.md), [Run a pipeline](docs/guides/run-a-pipeline.md) and the [GitHub deploy guide](docs/guides/deploy-with-github.md).

---

## Learn More

- **Architecture overview:** [`overview.md`](docs/architecture/overview.md)
- **CLI reference:** [`cli.md`](docs/reference/cli.md)
- **Configuration reference:** [`config.md`](docs/reference/config.md)
- **PERMIT and rules:** [`permit-and-rules.md`](docs/reference/permit-and-rules.md)
- **Run a pipeline:** [`run-a-pipeline.md`](docs/guides/run-a-pipeline.md)
- **Deploy with GitHub:** [`deploy-with-github.md`](docs/guides/deploy-with-github.md)
- **Bitbucket and GitLab:** [`other-ci.md`](docs/guides/other-ci.md)
- **Scratch org definitions and settings:** [`scratch-org-settings.md`](docs/guides/scratch-org-settings.md)
- **Release an Agentforce agent as a new version:** [`release-an-agent.md`](docs/guides/release-an-agent.md)
- **Publish governance evidence:** [`publish-evidence.md`](docs/guides/publish-evidence.md)
- **The exec provider:** [`exec-provider.md`](docs/reference/exec-provider.md)
- **Sigstore signing (opt-in):** [`sigstore-signing.md`](docs/reference/sigstore-signing.md)
- **Rego rules (opt-in):** [`rego-rules.md`](docs/reference/rego-rules.md)
- **Pull request comment and OpenTelemetry export (opt-in):** [`pr-comment-and-telemetry.md`](docs/reference/pr-comment-and-telemetry.md)
- **Verify, coverage and YAML settings:** [`verify-and-coverage-settings.md`](docs/reference/verify-and-coverage-settings.md)
- **Releases, images and licenses:** [`releases-and-licenses.md`](docs/reference/releases-and-licenses.md)
- **Design history (direction and earlier designs, not current functionality):** the [vision](https://github.com/glassops-platform/glassops/blob/main/docs/vision.md), the [white paper](https://github.com/glassops-platform/glassops/blob/main/docs/whitepaper.md) and the [ADRs](https://github.com/glassops-platform/glassops/blob/main/docs/adr/README.md) are kept in the repository and are not part of the docs site

---

## Who This Is For

Teams that:

- Already use (or want to use) **GitHub Actions**
- Care about **auditability and compliance**
- Prefer **transparent systems over black boxes**

---

## Quick Start

### On GitHub

[`examples/consumer/`](examples/consumer/) is the smallest working layout. It holds a `glassops.yaml` and two short workflows that call the reusable workflows `glassops-pr.yml` and `glassops-deploy.yml` from this repository. The deploy caller passes `GLASSOPS_PERMIT_KEY` by name, and the value lives only as a secret of the protected `glassops-deploy` environment. See the [GitHub deploy guide](docs/guides/deploy-with-github.md). Or run `glassops init` in a Salesforce DX project to generate a similar setup.

For a step that does not fit a pipeline, the [GlassOps CLI action](https://github.com/marketplace/actions/glassops-cli) runs one command in the container:

```yaml
- uses: glassops-platform/glassops@v1
  with:
    command: doctor --auth --target prod
    env: |
      SF_JWT_KEY
      SF_CLIENT_ID
  env:
    SF_JWT_KEY: ${{ secrets.SF_JWT_KEY }}
    SF_CLIENT_ID: ${{ secrets.SF_CLIENT_ID }}
```

| Input | Meaning |
|---|---|
| `command` | Required. The `glassops` arguments, such as `run pr` or `gate --target prod`. Split on spaces, with no shell quoting |
| `image` | The container image to run. Empty means `ghcr.io/glassops-platform/glassops` at the tag the action was referenced by, or `latest` when the reference is a branch or a commit |
| `env` | Names of environment variables to pass through to the container, one per line. Set the values with `env` on the step |
| `github-token` | Passed to the container as `GITHUB_TOKEN`. Empty passes none. `gate` needs it |
| `working-directory` | The directory `glassops` runs in, relative to the workspace. The default is `.` |
| `test-level` | The test level for this run, one of the levels the config allows for the target's tier, such as `RunLocalTests` or `RunRelevantTests`. Empty means the tier default |

A step whose command is `setup` keeps the sf plugins it installs for the later action steps of the same job. See [Plugins across action steps](docs/guides/deploy-with-github.md#plugins-across-action-steps).

The `exit-code` output is the exit code of `glassops`: 0 on pass, 1 on a failed policy or check, 2 on a tool error and 3 when a read operation was not started because the API reserve was reached. `@v1` follows the latest 1.x release. For a reproducible run, pin a release tag such as `@v1.11.0` or a commit SHA, and set `image` to a version tag such as `1.11.0` or to an image digest.

### On any other CI, or on your machine

The image to use is `ghcr.io/glassops-platform/glassops:v1`, which follows the latest 1.x release. For a reproducible run, use `ghcr.io/glassops-platform/glassops:1.11.0` or pin the image by digest. Binaries for Linux, macOS and Windows are on the [releases page](https://github.com/glassops-platform/glassops/releases). To build from a checkout instead, run `go build -o glassops ./cmd/glassops` for the CLI or `docker build -t glassops .` for the container image.

---

## Contributing

- Report bugs or suggest features
- Improve the Go CLI
- See [`CONTRIBUTING.md`](CONTRIBUTING.md) for details.

---

## License

- **Code:** Apache 2.0. See [LICENSE](LICENSE)
- **Documentation:** Creative Commons Attribution 4.0 International. See [docs/LICENSE](docs/LICENSE)

---

## Contact

- **Issues:** [GitHub Issues](https://github.com/glassops-platform/glassops/issues)
- **Author:** Ryan Bumstead ([@rdbumstead](https://github.com/rdbumstead))
- **Maintainer:** Ryan Bumstead ([@rdbumstead](https://github.com/rdbumstead))
