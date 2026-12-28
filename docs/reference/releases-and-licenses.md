# Releases, images and licenses

This page describes how a GlassOps release is cut, which image tags exist, and how the license scan and the third party notices work.

## What is in which release

v1.0.0 is the first final release, v1.0.1, v1.0.2, v1.6.1 and v1.7.1 are patch releases, and v1.1.0, v1.2.0, v1.4.0, v1.5.0, v1.6.0, v1.7.0, v1.8.0, v1.9.0 and v1.10.0 are minor releases. There is no v1.3.0. The earlier tags v0.3.0, v0.4.0, v1.0.0-rc.1, v1.0.0-rc.2, v1.0.0-rc.3, v1.1.0-rc.1, v1.2.0-rc.1, v1.2.0-rc.2, v1.3.0-rc.1, v1.4.0-rc.1, v1.5.0-rc.1, v1.5.0-rc.2, v1.6.0-rc.1, v1.6.0-rc.2, v1.6.0-rc.3, v1.6.0-rc.4, v1.6.0-rc.5, v1.6.0-rc.6, v1.6.0-rc.7, v1.6.0-rc.8, v1.7.0-rc.1, v1.7.1-rc.1, v1.8.0-rc.1, v1.8.0-rc.2, v1.9.0-rc.1, v1.9.0-rc.2, v1.9.0-rc.3, v1.10.0-rc.1, v1.10.0-rc.2, v1.10.0-rc.3, v1.11.0-rc.1 and v1.11.0-rc.2 are prereleases, listed on the [releases page](https://github.com/glassops-platform/glassops/releases). This table says which tag first has each command or feature, so you can tell what an older pinned version lacks. Everything in it is in v1.10.0, except the rows for a v1.11.0 prerelease. v1.6.1 adds no feature: it moves the image to Alpine 3.25 and Node 26. v1.0.2 is a fix release on the 1.0 line, and what it first has is in v1.10.0 too. The rows for v1.3.0-rc.1 first reached a final release in v1.4.0.

The 1.0 line is frozen. v1.0.2 is its last release, and fixes go to the newest minor release only. If you pin a 1.0 version, move to v1.10.0 or `@v1`.

| Command or feature | First release |
|---|---|
| `init`, `doctor`, `describe`, `plan`, `validate` | v0.3.0 |
| `gate`, `permit verify`, `deploy`, `report` | v0.3.0 |
| `env create`, `env delete`, `env sweep` | v0.4.0 |
| `test`, `check`, `analyze` and the `glassops-analyzer` image | v0.4.0 |
| `run` and the default `pr` and `deploy` pipelines | v0.4.0 |
| The reusable GitHub workflows and the consumer example | v0.4.0 |
| `verify`, and `verify` in the default `deploy` pipeline | v1.0.0-rc.1 |
| Provider `exec` and the engine result schema | v1.0.0-rc.1 |
| The Bitbucket and GitLab CI layers | v1.0.0-rc.1 |
| `env create` applying definition `settings` | v1.0.0-rc.1 |
| `test.coverage.class_scope` | v1.0.0-rc.1 |
| The hardened PERMIT: `change_set_sha256`, the lifetime and key checks, `gate --deploy-command` | v1.0.0-rc.1 |
| `deploy` refusing a tree that is not the PERMIT commit, the window cap on `expires_at`, and `--resume` limits | v1.0.0-rc.1 |
| The YAML limits on `glassops.yaml` | v1.0.0-rc.1 |
| The license scan, `THIRD_PARTY_NOTICES` and the release tag rules below | v1.0.0-rc.1 |
| `permit verify --deploy-command`, a PERMIT ending when a blackout for its tier begins, and the change set hash that `validate` records | v1.0.0-rc.2 |
| `RunRelevantTests`: `verify` passes a change set with no Apex that ran no tests, and `gate` does not bind such a validation for a quick deploy | v1.0.0-rc.2 |
| Test classes decided by the `@IsTest` annotation, and Apex interfaces and enums exempt from `coverage_min` | v1.0.0-rc.3 |
| `verify` matching GlobalValueSet members that a deploy reports with a `__gvs` suffix | v1.0.0-rc.3 |
| `RunRelevantTests` accepted as a `test_level` in `glassops.yaml`. Before this, the config check refused it | v1.0.1 |
| `validate` waiting for the final status when the Salesforce CLI stops watching a validate that is still running | v1.0.1 |
| A login that fails with `fetch failed`, a connection failure, is retried like the other network errors | v1.0.1 |
| [Sigstore signing](sigstore-signing.md) of PERMITs, with `policy.permit` | v1.1.0-rc.1 |
| [Opt-in Rego rules](rego-rules.md), with `policy.rego` | v1.1.0-rc.1 |
| [The pull request comment](pr-comment-and-telemetry.md#pull-request-comment), with `report --pr-comment` and `report.pr_comment` | v1.1.0-rc.1 |
| [OpenTelemetry export](pr-comment-and-telemetry.md#opentelemetry-export), with `telemetry.otlp` | v1.1.0-rc.1 |
| `cosign` and `opa` in both images | v1.1.0-rc.1 |
| The reusable workflows asking for `id-token: write` (deploy) and `pull-requests: write` (PR), which the calling job [must grant](../guides/deploy-with-github.md) | v1.1.0-rc.1 |
| [`validate_passed`](permit-and-rules.md#validate_passed): `gate` denies the PERMIT when the validate of this plan for this target did not pass, on `prod` by default | v1.0.2 |
| `coverage_min` reading `skipped` when the change set has no Apex class with coverage to measure | v1.0.2 |
| [`targets.<name>.plan.scope`](config.md#targets) and `plan --scope`, to plan the whole source or a delta per target, and `doctor` printing each target's plan scope | v1.2.0-rc.1 |
| `plan --target` accepting a name that is only under `environments` | v1.2.0-rc.1 |
| `deploy` leaving `glassops/deployed/<target>` alone for a tier `ephemeral` target | v1.2.0-rc.1 |
| [Exec steps with a target](cli.md#glassops-run): a pipeline exec step that runs logged in to a target, bound by the PERMIT with `gate --exec-command` | v1.2.0-rc.2 |
| The session's access token revoked at the target when an exec step with a target ends | v1.2.0-rc.2 |
| [The ephemeral automatic PERMIT](permit-and-rules.md#the-ephemeral-automatic-permit) only for tier `ephemeral`. A `drill` or `uat` target on a scratch org runs every rule of its tier | v1.3.0-rc.1 |
| The signed [`validate_result`](permit-and-rules.md#what-a-permit-is) in the PERMIT, naming the validate that stood behind the decision | v1.3.0-rc.1 |
| Named logins on one target, `targets.<name>.logins` and [`login`](config.md#targets) on an exec step or operation, with `doctor --auth` checking each one against the target's org Id | v1.3.0-rc.1 |
| The [Dev Hub reserve](cli.md#glassops-env-create) check in `env create`, set with `environments.<name>.reserve.api_requests` | v1.3.0-rc.1 |
| [Operations](config.md#operations): the `operations` block, [`policy.operations`](config.md#policyoperations), [`gate --ops`](permit-and-rules.md#operations-permit), `op` on exec steps, and `deploy` refusing an operations PERMIT | v1.3.0-rc.1 |
| `permit.kind` in the facts document, `deploy` or `operations`, for [Rego rules](rego-rules.md) | v1.3.0-rc.1 |
| `policy.operations.identity` and `issuer`, so operations signed with Sigstore in their own workflow verify | v1.3.0-rc.1 |
| `gate` refusing to sign with Sigstore when its own signature would not verify against the configured identity, issuer and repository | v1.3.0-rc.1 |
| The Salesforce community plugin (`sf community publish`) installed in the `glassops` image, so an exec step never installs it on first use | v1.3.0-rc.1 |
| [Operation params](config.md#operation-params): a list `run` that runs with no shell, `params` with `enum`, `pattern`, `file` and `default`, and `gate --ops --param` | v1.4.0-rc.1 |
| `operation_params` in the [PERMIT](permit-and-rules.md#param-values), the `argv:v1` digest of a list `run`, the `permit.params.<operation>.<param>` facts, and the values in the PR comment and `permit verify` | v1.4.0-rc.1 |
| [`glassops op`](cli.md#glassops-op), to run one operation that `gate --ops` has already allowed | v1.4.0-rc.1 |
| [`tools.sf.plugins`](config.md#tools) at exact versions, [`glassops setup`](cli.md#glassops-setup) to install them, `doctor` reporting their versions, and steps with a target refusing when one is missing | v1.4.0-rc.1 |
| `GLASSOPS_PERMIT_KEY`, `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` [removed](config.md#tools) from every sf command GlassOps runs, every exec step with a target and every plugin install | v1.4.0-rc.1 |
| [`targets.<name>.kind`](config.md#targets), checked by the guard, and `kind_source: declared` in the PERMIT target and the `target.kind_source` fact when `gate --no-connect` records a kind from the config | v1.5.0-rc.1 |
| [`glassops evidence pack`](cli.md#glassops-evidence-pack), its `index.json` ([`schemas/evidence-index.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/evidence-index.json)), the signed payload and bundle of a Sigstore PERMIT as files, and `.glassops/evidence/` in the `glassops-deploy.yml` artifact, which now sets `include-hidden-files` so the hidden `.glassops/` folder is uploaded. See [Publish governance evidence](../guides/publish-evidence.md) | v1.5.0-rc.2 |
| `GITHUB_RUN_ATTEMPT` passed into the container by the action, the reusable workflows and the workflow [`glassops init`](cli.md#glassops-init) writes, so a re-run packs its evidence into its own folder | v1.5.0-rc.2 |
| A person's environment approval of a run of `schedule_ok` operations recorded as `approver` in the operations PERMIT's [`separation_of_duties`](permit-and-rules.md#operations-permit) block, as evidence that is never required | v1.5.0-rc.2 |
| The [read PERMIT](permit-and-rules.md#read-permit): `gate --read`, `operations.<name>.read`, `read_only` logins with an inspector, `reserve`, `policy.reads`, `data` params, `permit verify --pr`, and exit code 3 for a reached API reserve | v1.6.0-rc.1 |
| `read_only.code` refusing a managed Apex class or Visualforce page whose source is hidden, listed or not | v1.6.0-rc.2 |
| `gate --ops` logging in as the operations' named login instead of the target's default login, `login` in the [operations PERMIT](permit-and-rules.md#operations-permit), the `ops.login` fact, and operations with different logins refused at gate | v1.6.0-rc.3 |
| [`analyze.config_file` and `analyze.target`](config.md#analyze), passed to the Code Analyzer as `--config-file` and `--target`, and `analyze` exiting 2 when an analyzer engine did not run | v1.6.0-rc.3 |
| The event payload file (`GITHUB_EVENT_PATH`) mounted read only into the container by the action, the reusable workflows and the workflow [`glassops init`](cli.md#glassops-init) writes, so `gate --read` can read the `workflow_run` and `gate --ops` the default branch | v1.6.0-rc.4 |
| The `gate.sign_output` fact, the masked end of `cosign`'s error output when Sigstore signing fails, and the `gate.sign_probe` fact, one read of the public Rekor log right after | v1.6.0-rc.5 |
| `run` in the [operations PERMIT](permit-and-rules.md#operations-permit) on GitHub Actions, refused by an operation step in another run, `glassops op --permit`, `permit` on an op step, and `gate --ops-permit` with `ops_permits` in the deploy PERMIT | v1.6.0-rc.5 |
| Behaviour change: `validate --fallback-target` falls back only when the target is not configured. A target that exists, such as a scratch environment with an `env.json`, and fails to log in now exits 2 and is not replaced by the fallback | v1.6.0-rc.6 |
| [`policy.permit.sign_wait`](sigstore-signing.md#waiting-for-the-log-to-come-back), which makes `gate` try again for up to that long when `cosign sign-blob` fails, and the `gate.sign_tries`, `gate.sign_failures` and `gate.sign_lifetime_left` facts | v1.6.0-rc.6 |
| Behaviour change: `gate` reads `results/analyze.json`, `test.json` and `check.json` as well as plan and validate, so `analyzer_max_severity` and the org-wide `coverage_min.org` check now deny on what `glassops analyze` and `glassops test` found. Up to v1.6.0-rc.6 both were always skipped | v1.6.0-rc.7 |
| A [read-only login](cli.md#the-guard) guarded through its inspector: its org Id comes from its own login and its kind from the inspector, so a least-privilege read login without View Setup can pass the guard. `glassops op` checks the pull request again before any login | v1.6.0-rc.8 |
| A classic Salesforce agent released as a new version, see [Release an agent](../guides/release-an-agent.md): `plan --target` writes the next inactive version, `validate` and `gate` check it, and `deploy` deploys it, runs the agent tests on the new version and switches the active version only when they pass. Exit code 6 means an agent may be left with no active version | v1.7.0-rc.1 |
| The facts `test.setup_ran` and `test.methods_ran` of [`glassops test`](cli.md#glassops-test), which count Apex `@TestSetup` methods apart from test methods. `test.ran` is unchanged | v1.7.0-rc.1 |
| [`glassops evidence rollup`](cli.md#glassops-evidence-rollup), which counts what a set of PERMITs decided per rule, kind and tier, and its JSON ([`schemas/evidence-rollup.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/evidence-rollup.json)) | v1.7.0-rc.1 |
| The GitHub action keeps the sf plugins that `glassops setup` installs for later action steps in the same job, through a copy under `RUNNER_TEMP`, see [plugins across action steps](../guides/deploy-with-github.md#plugins-across-action-steps) | v1.7.0-rc.1 |
| Fix: a just-in-time sf plugin that sf has not installed yet no longer counts as installed, so `setup` installs it and [`doctor`](cli.md#glassops-doctor), exec steps with a target, op steps and `glassops op` no longer pass it while sf would still download it on first use, see [`tools`](config.md#tools) | v1.7.0-rc.1 |
| A signed [results statement](permit-and-rules.md#results-statement) for a read operation: `glassops op` gives the command a fresh output folder (`GLASSOPS_OP_OUTPUT` or `{output}`), and after exit 0 signs a list of its files with the read PERMIT's Sigstore identity. [`glassops evidence verify-results`](cli.md#glassops-evidence-verify-results) checks the statement and the folder, and `evidence pack` copies the statement and its bundle. Behaviour change: the step that runs a read operation now needs the OIDC request variables, as the `gate --read` step does, or it exits 2 after the command, and it exits 2 before the command when an earlier run's output folder, statement or bundle is in the results folder, or when it cannot read the `workflow_run` event file (a hand-written `docker run` must mount it, as for `gate --read`) | v1.7.0-rc.1 |
| Fix: the image holds the Salesforce CLI with exactly the dependencies its release pins, and the image build fails when they differ. Images v1.6.1 to v1.7.0 held newer ones, with which a JWT login came out DPoP bound. An exec step or `glassops op` that called `sf api request rest` after such a login could fail with "Session expired or invalid", and the token revoke after the step answered HTTP 400 | v1.7.1 |
| Changed: a label approval for [`separation_of_duties`](permit-and-rules.md#separation_of_duties) and the label of [`destructive_needs_label`](permit-and-rules.md#destructive_needs_label) count only when added after GitHub first saw the pull request's final head, see [labels count only after the last push](permit-and-rules.md#labels-count-only-after-the-last-push). The fact `ci.labels_after_head` lists them. The deploy job needs `actions: read` | v1.8.0-rc.1 |
| The sf plugins in both images are installed from committed lockfiles, and the image build fails when an installed plugin dependency differs from them | v1.8.0-rc.1 |
| The images move to Salesforce CLI 2.162.7, plugin-community 4.0.31 and, in `glassops-analyzer`, Code Analyzer 5.17.0. The sf package is checked against a pinned integrity value before it is installed, and the image build fails when the installed sf differs from its release | v1.8.0-rc.1 |
| The facts `change.policy_touched`, `change.policy_touched_files`, `change.policy_touched_count` and `change.policy_base`, which `gate` reads from git for a deploy, see [the policy touched facts](rego-rules.md#the-policy-touched-facts). [`policy.protected_paths`](config.md#policyprotected_paths) adds files, directories and globs to the protected set. With it set, a deploy gate that cannot read the git history denies with `evidence.policy` and exits 2. `gate.` joins the facts only `gate` sets | v1.8.0-rc.1 |
| Changed: [`doctor`](cli.md#glassops-doctor) fails, and exits 1, when `GLASSOPS_PERMIT_KEY` is set in a pull request run. It used to warn. New checks: `credentials.<target>` (fails in `pull_request_target`, warns in `pull_request`), `permit.oidc`, `policy.paths` and `policy.history`, see [the credential contract](../guides/deploy-with-github.md#the-credential-contract) | v1.8.0-rc.1 |
| [`policy.prior_policy`](config.md#policyprior_policy): when a deploy changes a policy file, `gate` also judges it by the policy at the target's deployed tag and denies if either policy denies, see [Policy at the deployed tag](permit-and-rules.md#policy-at-the-deployed-tag). Its denials are named `prior.<rule>`, the other results fold into the check `policy.prior`, and a tag policy that cannot be read denies with `evidence.policy.prior`. The facts `gate.prior_policy`, `gate.prior_policy_commit` and `gate.prior_policy_config_sha256` record what was evaluated, see [the prior policy facts](rego-rules.md#the-prior-policy-facts) | v1.8.0-rc.2 |
| Changed: on GitHub, a deploy gate denies with `evidence.policy` and exits 2 when the remote has the target's deployed tag and the checkout does not, whatever the config sets. In v1.8.0-rc.1 it denied only with `policy.protected_paths` set. Check out with `fetch-depth: 0` and `fetch-tags: true`, see [`glassops gate`](cli.md#glassops-gate) | v1.8.0-rc.2 |
| The reusable `glassops-deploy.yml` takes the optional secret `GLASSOPS_TAG_PUSH_KEY` and pushes the deployed tag with that deploy key over SSH, so a tag ruleset can let only that key through, see [the credential contract](../guides/deploy-with-github.md#the-credential-contract) | v1.8.0 |
| The [policy PERMIT](permit-and-rules.md#policy-permit): with `policy.prior_policy` on, a change that touches policy files and no metadata gets a PERMIT of kind `policy` from `gate`, judged by the current policy and the policy at the deployed tag. `deploy` with it moves `glassops/deployed/<target>` to the commit with no org login, and `verify` skips it. A deployed tag that is not an ancestor of the commit is denied by the check `policy.move`. `plan` sets the hint `plan.policy_only`, so `glassops run deploy` runs `gate` and `deploy` for such a change, and `deploy` records `deploy.policy_move` | v1.9.0-rc.1 |
| [A test level per run](permit-and-rules.md#test-level): [`salesforce.test_level`](config.md#salesforce) and [`test.level`](config.md#test) take a list of levels per tier, the first being the default, and the global flag `--test-level` or `GLASSOPS_TEST_LEVEL` picks one from the list for one run. A level not in the list exits 2 before any login. `gate` binds the level into the PERMIT field `test_level`, `deploy` and `verify` use it, and the facts `permit.test_level`, `permit.test_level_source`, `validate.test_level_source` and `test.level_source` record it | v1.9.0-rc.1 |
| The `test-level` input of the action and of both reusable workflows, passed to the container as `GLASSOPS_TEST_LEVEL`, see [Choose the test level for a run](../guides/deploy-with-github.md#choose-the-test-level-for-a-run) | v1.9.0-rc.1 |
| Changed: `glassops test --level` is held to the tier's [`test.level`](config.md#test) list, like `--test-level`, and a level that is not on it exits 2 before any login. It used to take any level. A tier with no list still does | v1.9.0-rc.3 |
| [`deploy --push-tag=false`](cli.md#glassops-deploy), or `GLASSOPS_PUSH_TAG=false`, for a workflow that pushes the deployed tag in a later step: the tag moves in the checkout and nothing warns. The reusable `glassops-deploy.yml` sets it. The warning after a failed push now says that the tag did move in the checkout | v1.9.0-rc.3 |
| The fact `test.org_coverage_precise`, the org's coverage with one decimal, see [`glassops test`](cli.md#glassops-test) | v1.9.0-rc.3 |
| [`policy.decisions`](config.md#policydecisions), which names the recorded decision behind a rule. `gate` writes it as `decision` on the rule's check in the PERMIT, the summary and the SARIF report show it, and `glassops evidence rollup` counts it. A reader older than v1.10 refuses a PERMIT that carries one | v1.10.0-rc.1 |
| Changed: a null mapping key in `glassops.yaml`, such as `null:` or `~:`, is a config error. It used to be dropped with its value and no message | v1.10.0-rc.1 |
| [`policy.agents`](config.md#policyagents), off by default. With `evidence: true`, `gate` reads the change's commits and pull requests for signs of coding agents, sets the [`change.agent_*` facts](rego-rules.md#the-agent-facts) and signs them into the PERMIT as [`provenance`](permit-and-rules.md#agent-provenance). It never changes an outcome. `glassops evidence rollup` counts it under the new optional key `agents`. A reader older than v1.10 refuses a PERMIT that carries it | v1.10.0-rc.2 |
| [`glassops doctor`](cli.md#glassops-doctor) fails with `agent.actor` when a login in `policy.agents.identities` started a run that holds a signing credential or the credentials of a target that is not ephemeral | v1.10.0-rc.2 |
| Changed: [`gate --ops`](cli.md#glassops-gate) guards a [read-only login](config.md#targets) through its inspector, as `op` does, and records the inspector's guard as the check `guard.inspector`. The step needs the inspector's credentials too. It used to deny a read-only login that cannot read the org's own record | v1.10.0-rc.3 |
| [`gate --read --default-branch`](permit-and-rules.md#a-read-for-the-default-branch), a read PERMIT for a build of the default branch with no pull request, for read operations with `schedule_ok: true`. The PERMIT carries `default_branch` and `run`, and its results statement is `glassops.op-results/v2`. A reader older than v1.11 refuses both. `permit verify` and `evidence verify-results` take `--default-branch`, and [Rego rules](rego-rules.md) see `read.for` | v1.11.0-rc.1 |
| The [evidence index](cli.md#glassops-evidence-pack) schema listing `run_id` under `read.pull_request`, which the index already held | v1.11.0-rc.1 |
| Fix: `validate`, `deploy` and `verify` read a result again when the connection drops while `sf project deploy report` runs. One dropped read used to end the run with exit 2, although the org was still working or had already succeeded. A validate that is still running after the wait is now an error, not a failed validate | v1.11.0-rc.2 |
| Fix: the temporary source of scratch org settings, seeds and agent releases no longer picks up the checkout's `.forceignore` when the temporary directory is inside the checkout. The settings deploy then sent nothing, and an agent release could leave the agent out with no message. An agent that converts to no components now stops `validate` and `deploy` | v1.11.0-rc.2 |

## Release tags

A release starts when a tag such as `v1.2.3` is pushed. The release workflow only starts for tags that begin like `v1.2.3`. `scripts/release/tags.sh` accepts `vMAJOR.MINOR.PATCH` with an optional suffix such as `-rc1`, and exits 2 for anything else, such as `v1.2.3.4`, so the plan job fails and nothing is published. It decides what a tag publishes, and `scripts/release/test-tags.sh` tests those rules.

| Tag | Kind | Image tags | GitHub release | Git tag moved |
|---|---|---|---|---|
| `v1.2.3-rc1` | prerelease | `1.2.3-rc1`, `v1.2.3-rc1` | marked as a prerelease | none |
| `v0.4.0` | prerelease, because the major version is 0 | `0.4.0`, `v0.4.0` | marked as a prerelease | none |
| `v1.2.3` | final | `1.2.3`, `v1.2.3`, `v1`, `latest` | a draft you publish yourself | `v1` moves to the release commit |
| `v1.0.2` after `v1.1.0` | final, on an older line | `1.0.2`, `v1.0.2` | a draft you publish yourself, not marked latest | none |

Details:

- The binaries go to a draft GitHub release. Publishing it stays a deliberate step.
- The images `ghcr.io/glassops-platform/glassops` and `ghcr.io/glassops-platform/glassops-analyzer` are built for `linux/amd64` and `linux/arm64`. Since v1.9.0-rc.2 each architecture builds on a runner of its own kind, not under emulation, and one tag holds both.
- The moving tags `v1` and `latest` change only on a final release, so a prerelease never becomes what `@v1` runs.
- They also never move back. `v1` moves only for the highest final version of major 1, and `latest` only for the highest final version of all, so a fix released on an older line, such as `v1.0.2` after `v1.1.0`, leaves both where they are. The plan job reads the repository's tags to decide.
- The `v1` git tag moves last, after both images and the binaries exist. A caller of `@v1` never gets a workflow whose image is missing.
- The images carry the OCI labels `source`, `version`, `revision` and `licenses`.

### Which image a workflow runs

The reusable workflows and the `glassops-platform/glassops` action choose their default image from the tag they were called at. A call to `@v1` runs the image of the current `v1.x.y` release, and `@v1.2.3` runs the image of `v1.2.3`. When the reference is a branch or a commit, the image is `latest`. Pass the `image` input to override this. For a run you must reproduce exactly, pin a full version or an image digest.

The action is listed on the GitHub Marketplace as [GlassOps CLI](https://github.com/marketplace/actions/glassops-cli). The listing was first published with v1.5.0.

### Tools in the images

Both images, built from this repository, hold two more programs that GlassOps runs as separate commands:

| Program | Version | Used for |
|---|---|---|
| `cosign` | v2.5.3 | [Sigstore signing](sigstore-signing.md) of PERMITs, when `policy.permit.signing` is `sigstore` |
| `opa` | 1.22.0, the static build | [Rego rules](rego-rules.md), when `policy.rego` is set |

Both are Apache-2.0 programs copied from their official images, which are pinned by digest in the Dockerfiles. They are not linked into `glassops`, and they do nothing unless you turn those features on. They are listed in `THIRD_PARTY_NOTICES` like every other package in the images. The image `ghcr.io/glassops-platform/glassops:0.4.0` does not hold them.

## License scan

Every pull request, every push to `main` and every release runs the License Scan workflow. It builds both images, writes a software bill of materials for each with syft, and fails when an image holds a package under the AGPL, GPL or LGPL that the allowlist does not list. The release workflow publishes no image unless the scan passes.

How a package is judged:

- The scan reads the license expression each package declares.
- In `A OR B`, one free side is enough, because the user may choose it. In `A AND B`, both sides must be free.
- An allowlist line is `type:name-glob = license text`. It matches only a package whose declared expression equals the text. A package whose license changes comes back into the report.
- AGPL can never be allowlisted.

The allowlist is [`scripts/notices/allowlist.txt`](https://github.com/glassops-platform/glassops/blob/main/scripts/notices/allowlist.txt). It lists the Java runtime of the analyzer image (GPLv2 with the Classpath Exception), and the Alpine base layer packages that the images contain and that GlassOps runs as separate programs, such as `git`, `busybox` and `coreutils`. They are not linked into `glassops`. The list is reviewed whenever the base image changes.

The scan is an ordinary check and not a required one. Making it required is a branch protection setting.

Run it yourself against an image you built:

```bash
scripts/notices/sbom.sh glassops:local glassops.sbom.json
python3 scripts/notices/licenses.py check glassops.sbom.json --allow scripts/notices/allowlist.txt
```

The second command exits 1 when it finds a package the allowlist does not cover.

## Third party notices

[`THIRD_PARTY_NOTICES`](https://github.com/glassops-platform/glassops/blob/main/THIRD_PARTY_NOTICES) lists the packages in both images with their licenses. The same scan workflow checks that the file still matches what the images contain, and fails when a package was added or removed and the file was not regenerated.

The notices and the project license are inside the images at `/usr/share/doc/glassops/`, and the release archives include `THIRD_PARTY_NOTICES` next to `LICENSE` and `README.md`:

```bash
docker run --rm --entrypoint cat ghcr.io/glassops-platform/glassops:v1 /usr/share/doc/glassops/THIRD_PARTY_NOTICES
```

## Tested here, and not

The tag rules, the license check and the planted-package test run in the workflow `license-scan.yml`. Pushing a real release tag has not happened with these rules yet, so the sequence of the release workflow on GitHub is untested on a real tag.
