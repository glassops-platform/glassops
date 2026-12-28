# Deploy with GitHub

This guide sets up pull request checks and a deploy to production on GitHub. Two reusable workflows in this repository run the `glassops` container image for you. Your repository calls them with a few lines each. [`examples/consumer/`](https://github.com/glassops-platform/glassops/tree/main/examples/consumer) is the smallest working layout, and `glassops init` writes a similar `glassops.yaml` and workflow into your project. For what a PERMIT is, see [PERMIT and rules](../reference/permit-and-rules.md).

| Reusable workflow | Runs | Triggered by |
|---|---|---|
| `glassops-pr.yml` | `glassops run pr` | `pull_request` |
| `glassops-deploy.yml` | `glassops run deploy`, in a protected environment | a push to `main` |

The pipelines are the ones in your `glassops.yaml`. See [Run a pipeline](run-a-pipeline.md) for the defaults.

---

## Prerequisites

- A `glassops.yaml` with a Dev Hub target and a target named `prod` with tier `prod`, each with a login. See the [configuration reference](../reference/config.md) and [Authentication](../reference/cli.md#authentication).
- A GitHub environment named `glassops-deploy`. Give it required reviewers if you want an approval before the deploy job runs, and a deployment branch rule that allows `main` only. The run's approval is read as evidence for the separation of duties rule.
- The variables in the table below.
- A Salesforce connected app that allows the JWT bearer flow, for the logins. Salesforce describes it in [Authorize an org using the JWT bearer flow](https://developer.salesforce.com/docs/atlas.en-us.sfdx_dev.meta/sfdx_dev/sfdx_dev_auth_jwt_flow.htm). You get the consumer key (`SF_CLIENT_ID`) from the connected app, and you keep the private key that matches its certificate (`SF_JWT_KEY`).

| Variable | Used by | Where it lives |
|---|---|---|
| `SF_JWT_KEY` | The JWT login of every target: the private key, as PEM text | Repository secret |
| `SF_CLIENT_ID` | The JWT login of every target: the connected app's consumer key | Repository secret |
| `SF_USERNAME` | The Dev Hub target's login | Repository secret |
| `SF_DEVHUB_ORG_ID` | The Dev Hub target's `id`, which the [guard](../reference/cli.md#the-guard) checks the login against | Repository secret |
| `SF_PROD_USERNAME` | The `prod` target's login | Repository secret |
| `SF_PROD_ORG_ID` | The `prod` target's `id`, checked by the guard | Repository secret |
| `GLASSOPS_PERMIT_KEY` | `gate` signs the PERMIT with it, `deploy` verifies it. Make one with `openssl rand -base64 48`. It must decode to at least 32 bytes | Secret **of the `glassops-deploy` environment**, never of the repository |

The names are the ones in the `glassops.yaml` that `glassops init` writes. If your `auth` and `id` fields name other variables, use those names instead.

**The key must never be available to pull request jobs.** Anyone who can run a job with the key can sign an allow PERMIT. A secret held only in the `glassops-deploy` environment reaches only jobs that name that environment, and you control which branches may use it. `glassops doctor` fails when `GLASSOPS_PERMIT_KEY` is set on a `pull_request` or `pull_request_target` run. See [The credential contract](#the-credential-contract).

---

## Pull requests

Save this as `.github/workflows/pr.yml`:

```yaml
name: glassops pr

on:
  pull_request:

permissions:
  contents: read

jobs:
  glassops:
    uses: glassops-platform/glassops/.github/workflows/glassops-pr.yml@v1
    permissions:
      contents: read
      pull-requests: write
      security-events: write
    with:
      targets: devhub
    secrets:
      SF_JWT_KEY: ${{ secrets.SF_JWT_KEY }}
      SF_CLIENT_ID: ${{ secrets.SF_CLIENT_ID }}
      SF_USERNAME: ${{ secrets.SF_USERNAME }}
      SF_DEVHUB_ORG_ID: ${{ secrets.SF_DEVHUB_ORG_ID }}
      SF_PROD_USERNAME: ${{ secrets.SF_PROD_USERNAME }}
      SF_PROD_ORG_ID: ${{ secrets.SF_PROD_ORG_ID }}
```

**Permissions.** The calling job must grant `pull-requests: write`, because the workflow grants it to its job so that `glassops report` can post the [pull request comment](../reference/pr-comment-and-telemetry.md#permission). A called workflow cannot hold more than its caller grants, so a caller that grants less is refused when the run starts. A pull request from a fork gets a read-only token whatever the caller grants, so there the comment warns and is not posted, and the run is not affected.

The workflow checks out full history, runs `glassops run pr`, uploads the SARIF file to code scanning, and keeps the results as an artifact. It never receives the permit key.

| Input | Default | Meaning |
|---|---|---|
| `image` | `ghcr.io/glassops-platform/glassops:v1` | The container image. Pass the `glassops-analyzer` image when `analyze.enabled` is true |
| `targets` | | Space separated target names to log in to before the pipeline, so a bad login fails early |
| `upload-sarif` | `true` | Upload the SARIF file. Needs code scanning on the repository |
| `test-level` | | The test level for this run, one of the levels the config allows for the target's tier. Empty means the tier default. See [Choose the test level for a run](#choose-the-test-level-for-a-run) |

---

## Deploy

Save this as `.github/workflows/deploy.yml`:

```yaml
name: glassops deploy

on:
  push:
    branches: [main]

permissions:
  contents: read

jobs:
  glassops:
    uses: glassops-platform/glassops/.github/workflows/glassops-deploy.yml@v1
    permissions:
      contents: write
      actions: read
      issues: read
      pull-requests: read
      id-token: write
    with:
      environment: glassops-deploy
    secrets:
      GLASSOPS_PERMIT_KEY: ${{ secrets.GLASSOPS_PERMIT_KEY }}
      SF_JWT_KEY: ${{ secrets.SF_JWT_KEY }}
      SF_CLIENT_ID: ${{ secrets.SF_CLIENT_ID }}
      SF_USERNAME: ${{ secrets.SF_USERNAME }}
      SF_DEVHUB_ORG_ID: ${{ secrets.SF_DEVHUB_ORG_ID }}
      SF_PROD_USERNAME: ${{ secrets.SF_PROD_USERNAME }}
      SF_PROD_ORG_ID: ${{ secrets.SF_PROD_ORG_ID }}
```

`glassops-deploy.yml` takes the inputs `image`, `environment` (default `glassops-deploy`), `targets` and `test-level`, like the pull request workflow. It also takes the optional secret `GLASSOPS_TAG_PUSH_KEY`, the private key of a deploy key with write access. When it is set, the workflow pushes the deployed tag with that key, so a tag ruleset can let only that key through, see [the credential contract](#the-credential-contract). Without it the tag push uses the job's `GITHUB_TOKEN`.

**The permit key is passed by name.** The caller must list `GLASSOPS_PERMIT_KEY` under `secrets`, because a called workflow does not see environment secrets unless the caller passes them. The workflow declares the secret `required: true`, so a caller that omits it fails. The value lives only as a secret of the protected `glassops-deploy` environment. Do not add it as a repository secret. The deploy job runs in that environment, so the reviewers and branch rules you set there apply to it.

**Permissions.** The calling job needs these, because a called workflow cannot hold more than its caller grants:

| Permission | Why |
|---|---|
| `contents: write` | The runner pushes the `glassops/deployed/prod` tag |
| `actions: read` | `gate` reads this run's environment approvals, and when GitHub first saw a pull request's final head for a label rule |
| `pull-requests: read` | `gate` reads the pull request behind the commit, its author and labels, and with [`policy.agents.evidence`](../reference/config.md#policyagents) every pull request in the change and its commits |
| `issues: read` | `gate` reads who added an approval label and when |
| `id-token: write` | Sigstore keyless signing of the PERMIT, when `policy.permit.signing` is `sigstore`. The reusable workflow grants it to its job, so the caller must grant it too or GitHub refuses to start the run. HMAC signing does not use it |

### Choose the test level for a run

The `test-level` input of both workflows, and of the action, picks the test level for one run from the levels the config allows for the target's tier. It is passed to the container as `GLASSOPS_TEST_LEVEL`, the same as the global flag `--test-level`, and only when it is not empty. Empty means the tier default. A level the config does not allow for the tier is refused.

A manual run can offer the choice. This deploy workflow runs on a push and on a manual start, and the manual start asks for the level:

```yaml
name: glassops deploy

on:
  push:
    branches: [main]
  workflow_dispatch:
    inputs:
      test-level:
        description: The test level for this deploy
        type: choice
        options:
          - RunLocalTests
          - RunRelevantTests
        default: RunLocalTests

permissions:
  contents: read

jobs:
  glassops:
    uses: glassops-platform/glassops/.github/workflows/glassops-deploy.yml@v1
    permissions:
      contents: write
      actions: read
      issues: read
      pull-requests: read
      id-token: write
    with:
      environment: glassops-deploy
      test-level: ${{ inputs.test-level }}
    secrets:
      GLASSOPS_PERMIT_KEY: ${{ secrets.GLASSOPS_PERMIT_KEY }}
      # The other secrets, as in the deploy workflow above.
```

On a push, `inputs.test-level` is empty, so the tier default applies. The chosen level is bound into the PERMIT, so the rules and the deploy see the same level. The protected environment approval still gates the deploy, whichever level is chosen.

With the action, pass `test-level: RunRelevantTests` on the step, for example next to `command: run deploy`.

**A push trigger that filters by path.** When `policy.prior_policy` is on, a change that touches only policy files gets a PERMIT of kind `policy`, and its deploy moves the deployed tag with no metadata. If your push trigger has a `paths` filter, include your policy paths: the config file, the Rego files and every path in `policy.protected_paths`. Otherwise a policy-only change never starts the deploy, and the tag does not move. See [the policy PERMIT](../reference/permit-and-rules.md#policy-permit) for details.

### What the deploy job does

1. Checks out full history. A shallow clone is an error, never an empty plan.
2. Installs a `glassops` command on the runner that runs the image with `docker run --rm`, one container per command, with the workspace mounted at `/work`. The checkout, the tag push and the uploads run on the runner, not in the container.
3. Logs in to each target in `targets`, when set, with `glassops doctor --auth --target <name>`.
4. Runs `glassops run deploy`. With the default pipeline that is `plan --target prod`, `validate --target prod`, `gate --target prod`, `deploy --target prod`, `verify --target prod` and `report`.
5. **Pushes the deployed tag.** `deploy` moves the git tag `glassops/deployed/prod` in the checkout. The container has no git credentials, so the workflow sets `GLASSOPS_PUSH_TAG=false` and `deploy` does not push the tag. A runner step after the container exits pushes the `glassops/deployed/*` tags with the checkout's credentials. Without that tag, the next `plan` has no record of this deploy and starts from the merge base instead.
6. Runs `glassops report` (also after a failure), and uploads `.glassops/results/`, `plan.json`, `permit.json` and `.glassops/evidence/` as the `glassops-deploy-evidence` artifact. The evidence folder is there only when your deploy pipeline runs [`evidence pack`](publish-evidence.md).

One deploy runs at a time per environment. A queued deploy waits and is never cancelled.

### How the steps fit together

- **Plan.** With `--target prod` and no `--from`, `plan` starts from the `glassops/deployed/prod` tag. If that tag does not exist yet, this is the first deploy and the whole source is planned.
- **Validate.** A check-only validate against `prod`. It records which plan it validated, so `gate` can bind it into the PERMIT.
- **Gate.** Evaluates the rules and writes `.glassops/permit.json`. A deny exits 1, so the run stops here and the deploy never starts.
- **Deploy.** Verifies the PERMIT, then logs in and deploys. When the PERMIT holds a passed validation of this plan, it quick deploys it.
- **Report.** Runs after a failed step, writes the run summary and SARIF, and exits with the worst status of the results.

### Sign every PERMIT before production changes

A run that deploys and then runs an [operation](../reference/config.md#operations), such as a cache refresh, needs two PERMITs. Operations run on a Salesforce target. The exec provider cannot hand a session to an operation, so `op` refuses it. When the second is signed only after the deploy and signing fails, for example because the Sigstore transparency log is down, production has changed and the operation has not run. Sign both before the deploy instead. Then a run either holds every PERMIT before it changes anything, or it stops before the deploy.

1. Set `policy.operations.ttl` to at least `policy.permit_ttl` plus the time the deploy takes, such as `3h` with the default `permit_ttl` of `2h`. The operations PERMIT is signed before the deploy and used after it, and the deploy gate denies an operations PERMIT that expires before the deploy PERMIT.
2. In the deploy pipeline, gate the operation first and write its PERMIT apart from the deploy PERMIT. Then give it to the deploy gate with `--ops-permit`:

   ```yaml
   policy:
     operations:
       ttl: 3h

   pipelines:
     deploy:
       - plan --target prod
       - validate --target prod
       - gate --ops refresh-cache --permit .glassops/ops/refresh-cache.json
       - gate --target prod --ops-permit .glassops/ops/refresh-cache.json
       - deploy --target prod
       - verify --target prod
       - step: report
         when: always
   ```

   The deploy gate verifies the operations PERMIT and lists its Id in the deploy PERMIT's `ops_permits`. When the operations PERMIT is missing, does not verify or expires before the deploy PERMIT, the deploy PERMIT denies and the deploy never starts. Both gates write `.glassops/results/gate.json`, so the second replaces the first. The operations PERMIT keeps its own checks.
3. Upload `.glassops/ops/` with the job's other files. `glassops-deploy.yml` already does, in the artifact `glassops-deploy-evidence`. The artifact keeps the paths below `.glassops/`, so download it into `.glassops`. The later job of the same run checks out the same commit, because `op` checks the commit and the tree, and runs the operation with that PERMIT. It needs the key that verifies the PERMIT and the operation's login:

   ```yaml
     refresh-cache:
       needs: deploy
       runs-on: ubuntu-latest
       environment: glassops-deploy
       steps:
         - uses: actions/checkout@v7
         - uses: actions/download-artifact@v8
           with:
             name: glassops-deploy-evidence
             path: .glassops
         - uses: glassops-platform/glassops@v1
           with:
             command: op refresh-cache --permit .glassops/ops/refresh-cache.json
             env: |
               GLASSOPS_PERMIT_KEY
               SF_JWT_KEY
               SF_CLIENT_ID
           env:
             GLASSOPS_PERMIT_KEY: ${{ secrets.GLASSOPS_PERMIT_KEY }}
             SF_JWT_KEY: ${{ secrets.SF_JWT_KEY }}
             SF_CLIENT_ID: ${{ secrets.SF_CLIENT_ID }}
   ```

   With Sigstore signing, drop `GLASSOPS_PERMIT_KEY`. An empty plan skips every step after `plan`, the operations gate included, so a run with nothing to deploy signs no operations PERMIT. To skip the operation then, give its step `if: hashFiles('.glassops/ops/refresh-cache.json') != ''`, or run the operation in the same pipeline as shown below.

On GitHub Actions the operations PERMIT records its run, and `op` refuses it in any other run. A re-run of a failed job is the same run, so it uses the PERMIT the run already holds. An operation that runs in the same pipeline after the deploy names the file with `permit`, because `.glassops/permit.json` is the deploy PERMIT by then:

```yaml
      - step: exec
        op: refresh-cache
        permit: .glassops/ops/refresh-cache.json
```

Signing still needs the transparency log to answer at the start of the run. Set [`policy.permit.sign_wait`](../reference/sigstore-signing.md#waiting-for-the-log-to-come-back), such as `45m`, so each gate waits for the log to come back before it gives up. When signing fails, `gate.json` keeps what `cosign` printed in the `gate.sign_output` fact.

### Notes

- The references say `@v1`. `@v1` follows the latest 1.x release, and the `:v1` image tag moves with it. For a reproducible run, pin a release tag such as `@v1.11.0` or a commit SHA, and set the `image` input to a version tag such as `1.11.0` or to an image digest.
- Separation of duties needs the rule in `glassops.yaml`. When the person who merges is also the pull request author, the rule fails unless an approval satisfies it. Set `approval.environment: glassops-deploy` so an approval of the environment satisfies the rule. See [PERMIT and rules](../reference/permit-and-rules.md#separation_of_duties).
- The container runs as root, so files it writes under `.glassops/` are owned by root on the runner.
- `deploy` records its `tag` check as `skipped`, because the runner step pushes the tag. With an image older than v1.9.0 it also warns on every deploy that the tag was not pushed, and that warning is expected.

---

## The credential contract

A pull request can change the code that runs in its own job. So anything that job can read, the pull request author can read. These rules keep production credentials and policy files out of reach of an unreviewed change.

- **Keep deploy credentials and `GLASSOPS_PERMIT_KEY` out of pull request jobs where you can.** `glassops doctor` fails when the permit key is set in a pull request run. It also reports a secret that a non-ephemeral target's `auth` names (`key`, `url` or `token`) as `credentials.<target>`. The default `pr.yml` validates against production from a `pull_request` job, so there `doctor` only warns. A fork gets no secrets in `pull_request`.
- **Never put a deploy credential in a `pull_request_target` job.** That job runs with the base branch's secrets and can check out code nobody has reviewed. `doctor` fails on it. It also fails when such a job signs with Sigstore and can request an OIDC token, see [`pull_request_target`](../reference/sigstore-signing.md#pull_request_target).
- **Protect the files that decide policy.** These are `glassops.yaml`, the Rego files, `.github/workflows/` and CODEOWNERS, plus anything in [`policy.protected_paths`](../reference/config.md#policyprotected_paths). List them in CODEOWNERS and turn on branch protection with "Require review from Code Owners", so a change to them needs a review from the owner. `gate` reports a change to any of them as `change.policy_touched`, which a [Rego rule](../reference/rego-rules.md#the-policy-touched-facts) can act on.
- **Only the deploy job may write `glassops/deployed/*` tags.** `plan` starts from that tag, so a tag moved by anyone else changes what the next deploy covers. Restrict who can create and update those tags. With `policy.prior_policy` the tag also chooses which policy judges the next deploy, so a tag moved by anyone else changes the policy as well. Restrict it with a GitHub tag ruleset on `glassops/deployed/*`, and let only the credential the deploy job pushes with bypass it. In a repository owned by a personal account, GitHub does not accept the GitHub Actions app as a bypass actor, so a ruleset there also blocks a push with the job's `GITHUB_TOKEN`. Push the tag with a deploy key or a GitHub App token instead, and add that key or app to the bypass list. With the reusable `glassops-deploy.yml`, add a deploy key with write access, let deploy keys bypass the ruleset, and pass the key's private half as the secret `GLASSOPS_TAG_PUSH_KEY`. The workflow then pushes the tag with that key over SSH, and everything else in the job still uses `GITHUB_TOKEN`.
- **Check out full history and tags in the deploy job.** Use `fetch-depth: 0` and `fetch-tags: true` on `actions/checkout`. Without them `gate` cannot read the deployed tag or the history. With `policy.protected_paths` or `policy.prior_policy` set, it then denies with `evidence.policy`. A deployed tag that the remote has and the checkout lacks always denies.

```yaml
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0
          fetch-tags: true
```

---

## Other CI systems and single commands

`glassops` is one binary, so any CI can run `glassops run pr` and `glassops run deploy` with the same `glassops.yaml`. On GitHub, the `glassops-platform/glassops` action runs one command in the container, for steps that do not fit a pipeline. It is listed on the GitHub Marketplace as [GlassOps CLI](https://github.com/marketplace/actions/glassops-cli):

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

### Plugins across action steps

Each action step runs a new container. So that plugins from [`tools.sf.plugins`](../reference/config.md#tools) last, a step whose command is `setup` first copies the image's sf data folder to `$RUNNER_TEMP/glassops-sf/<image Id>`, mounts the copy over the data folder and installs into it. Every later step in the same job that runs the same image mounts the copy too, so it finds the plugins. Run `setup` as its own step before the steps that need the plugins:

```yaml
- uses: glassops-platform/glassops@v1
  with:
    command: setup
- uses: glassops-platform/glassops@v1
  with:
    command: op refresh-cache
    # ...
```

The runner empties `$RUNNER_TEMP` for every job, so nothing carries over to another job or another repository, also on a self-hosted runner. A job with no `setup` step copies nothing. A `setup` that runs inside `run`, as a pipeline step, keeps its plugins for that pipeline's later steps, because the pipeline runs in one container. It keeps them for later action steps only when an earlier `setup` step made the copy. The copy belongs to root, like the files under `.glassops/`. The image needs `SF_DATA_DIR` set, which the `glassops` image does. Any other image gets a warning and no copy.

The reusable workflows run each pipeline in one container, so they need none of this.

**Across jobs.** Each job installs its plugins again. To reuse them, cache the folder with `actions/cache` before the `setup` step. `setup` then finds every plugin at its version and installs nothing:

```yaml
- uses: actions/cache@v6
  with:
    path: ${{ runner.temp }}/glassops-sf
    key: glassops-sf-${{ runner.os }}-1.11.0-${{ hashFiles('glassops.yaml') }}
- uses: glassops-platform/glassops@v1.11.0
  with:
    command: setup
```

Put the image version or digest you pin in the key, so a new image starts a new cache. The folder inside is named after the image Id, so a cache from another image is never mounted, even under a stale key. A restored cache is plugin code that `sf` does not download and check again. GitHub keeps a cache that a pull request made away from other branches, so a pull request cannot change what `main` restores. For a plugin set that changes rarely, a [derived image](../reference/config.md#a-derived-image) carries the plugins under its own digest instead.
