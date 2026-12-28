# CLI Reference

`glassops` is one Go binary that runs each delivery step as its own command. The goal is a governed pipeline that runs the same way in any CI system or on a laptop. Salesforce is the first provider.

---

## Commands

| Command | What it does |
|---|---|
| `glassops init` | Detects the provider and the CI system, then writes `glassops.yaml` and a CI file |
| `glassops doctor` | Checks the config, the tools, the git checkout and the environment variables the config names. With `--auth` it also logs in to targets |
| `glassops describe` | Logs in to one target, runs the guard, and records what the target reports about itself |
| `glassops plan` | Works out what changed between two git refs and writes the manifests and a change set |
| `glassops validate` | Runs a check-only validate of the change set against a target |
| `glassops gate` | Evaluates the policy rules for a target and writes a signed PERMIT |
| `glassops permit verify` | Checks that a PERMIT is signed, unexpired and bound to this target, commit, plan and config |
| `glassops deploy` | Deploys the change set to a target, only under a valid PERMIT |
| `glassops verify` | After a deploy, checks that the target holds what the plan says |
| `glassops report` | Summarises every result for the CI and writes SARIF |
| `glassops evidence pack` | Copies the PERMIT and every step result into one folder with an index, for archiving or publishing |
| `glassops evidence rollup` | Counts what a set of PERMITs decided, per rule, kind and tier, across many runs |
| `glassops evidence verify-results` | Checks a read operation's signed results statement and the files in its output folder |
| `glassops env create` | Creates the ephemeral environment (a scratch org) that later steps use |
| `glassops env delete` | Deletes that environment |
| `glassops env sweep` | Deletes old environments that a cancelled run left behind |
| `glassops test` | Runs Apex tests with coverage on a target and writes JUnit XML |
| `glassops run` | Runs a whole pipeline from `glassops.yaml` |
| `glassops check` | Runs your own project scripts |
| `glassops analyze` | Runs the Code Analyzer and records the violation counts |
| `glassops op` | Runs one operation that `gate --ops` has already allowed |
| `glassops setup` | Installs the sf plugins `tools.sf.plugins` lists, with no login |

### `glassops init`

- Detects a Salesforce project from `sfdx-project.json`.
- Detects the CI system from the project files (`.github`, `bitbucket-pipelines.yml`, `.gitlab-ci.yml`, `azure-pipelines.yml`) or from the environment it runs in.
- Writes `glassops.yaml` with commented stub targets and the default `pr` and `deploy` pipelines.
- For GitHub, also writes `.github/workflows/glassops.yml`, which runs `glassops doctor` on full git history. Other CI systems are detected but get no CI file yet.
- Never overwrites a file unless you pass `--force`.
- Does not touch `.gitignore`. Add `.glassops/` to it yourself. That directory holds the plan, the PERMIT, the results and the deployed-tag bookkeeping, and none of it belongs in git. Run `git status` after your first command to see it appear.

### `glassops doctor`

Runs these checks and fails if any of them fails:

- `glassops.yaml`, when present, against the schema and its rules. Without the file, the defaults are used.
- The provider: the config and the project files must agree.
- The tools: `git` always, plus `sf` and the `sfdx-git-delta` plugin for Salesforce projects. Versions are recorded.
- The test levels: `doctor` lists the levels each tier allows, and which is the default.
- The sf plugins under [`tools.sf.plugins`](config.md#tools), only when the config lists any: one `plugin.<name>` check each, which fails when the plugin is missing or at another version than the config's. The installed versions are the fact `tools.sf.plugins`. Run [`glassops setup`](#glassops-setup) to install them.
- The analyzer, only when `analyze.enabled` is `true`: Java 11 or newer and the Code Analyzer plugin (`tool.java` and `tool.code-analyzer`). Both are in the `glassops-analyzer` image.
- Opt-in features, only when you turn them on: `cosign` and the signing identity, issuer and repository for [Sigstore signing](sigstore-signing.md), and `opa` and the policy files for [Rego rules](rego-rules.md).
- The checkout: a shallow clone fails, because it would make every change set empty. On GitHub, use `actions/checkout` with `fetch-depth: 0`.
- The environment: every `$VAR` the config names must be set. Only presence is checked. Values are never printed or stored.
- The PERMIT key: on a `pull_request` or `pull_request_target` run, `GLASSOPS_PERMIT_KEY` must not be set. If it is, `doctor` adds a failing `permit.key` check and a CI error annotation, and the command exits 1. Earlier releases only warned. Only presence is checked. See [PERMIT and rules](permit-and-rules.md#the-signing-key).
- Credentials in a pull request run: for each target that is not ephemeral, `credentials.<target>` reports a secret that the target's `auth` names (`key`, `url` or `token`, also under named logins) when it is set. In a `pull_request_target` run the check fails, because that job runs with the base branch's secrets and can check out code nobody has reviewed. In a `pull_request` run it is a warning, because a fork gets no secrets there and the default pull request pipeline validates against production from that job. Keep the credential out of pull request jobs where you can. Only variable names are reported, never values.
- Sigstore in `pull_request_target`: `permit.oidc` fails when a `pull_request_target` run signs with Sigstore and both `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` are set. See [Sigstore signing](sigstore-signing.md#pull_request_target).
- Agents and credentials: when a login in [`policy.agents.identities`](config.md#policyagents) started the run, or re-ran it, `agent.actor` fails if the run holds `GLASSOPS_PERMIT_KEY`, an OIDC token request while a PERMIT is signed with Sigstore, or a secret that the `auth` of a target that is not ephemeral names. It is checked on every event and not only on pull requests. Only presence is checked. `agent.evidence` is a warning when `policy.agents.ignore` or `policy.agents.trailers` is set and `policy.agents.evidence` is not.
- Policy paths: `policy.paths` is a warning for a Rego file that is absolute, leaves the project dir or does not exist in the checkout, and for a `policy.protected_paths` entry that matches no tracked file, which is probably a typo.
- History: on a `push` run with `policy.protected_paths` set or `policy.prior_policy: true`, `policy.history` is a warning when the clone is shallow, because `gate` would deny with `evidence.policy`.

### `glassops doctor --auth`

Adds a login to each target in the config, or only the one named by `--target`, and runs the [guard](#the-guard) on it. A target with [named logins](config.md#targets) gets one more check for each, named `auth.<target>.<login>`, with the same login and guard run against the same org Id as the target. A login that fails or reaches another org is an error. Without `--auth`, `doctor` never logs in. The environment check covers every `$VAR` the config names. With `--auth --target`, it covers only that target's variables, so a target that does not exist yet, such as a scratch org that a later step creates, does not fail the check.

| Flag | Meaning |
|---|---|
| `--auth` | Also log in to targets and run the guard |
| `--target` | With `--auth`, check only this target |

### `glassops describe`

Logs in to one target, runs the guard, and writes what the target reports about itself to `.glassops/results/describe.json`. A guard mismatch exits 2 before anything else runs.

| Flag | Meaning |
|---|---|
| `--target` | Target name from `glassops.yaml` (required) |

### `glassops plan`

Works out the change set between two git refs. It writes the provider's manifests to `.glassops/plan/` and the change set to `.glassops/plan.json`. For Salesforce, `sfdx-git-delta` works out the delta and the project's `.forceignore` applies. A shallow clone is an error, never an empty plan. For Salesforce, `plan` also reads the checked out source of each changed Apex class and records the classes annotated `@IsTest` in the fact `salesforce.apex_test_classes`, and the classes whose top level type is an `interface` or `enum`, which have no executable lines and no coverage, in the fact `salesforce.apex_nonexecutable_types`. The check looks at the annotations before the first `class` keyword, after it strips comments and strings. It is not an Apex parser, and a class it cannot read is treated as a normal class. With a full scope, `plan` lists the whole source instead, and it reads no git history. See the plan scope below.

| Flag | Default | Meaning |
|---|---|---|
| `--from` | `auto` | Base git ref, or `auto` |
| `--to` | `auto` | Head git ref, or `auto` (`HEAD`) |
| `--target` | | Target the plan is for, used by `--from auto` and the plan scope. A name under `targets` or `environments` |
| `--scope` | | `full` or `delta`. Overrides the config for this run |

With `--from auto`, a pull request uses the merge base with its base branch. With `--target`, `auto` uses the git tag `glassops/deployed/<target>`, then the merge base with the target's branch. Without either, pass `--from`.

On a laptop, outside a pull request, there is no base: `--from auto` without `--target` stops with "--from auto needs a target or a pull request base branch. Pass --from." For a first run, name the base yourself:

```bash
glassops plan --from HEAD~1
```

First deploy rule: with `--target` and `--from auto`, a target that has no `glassops/deployed/<target>` tag has never received a deploy from glassops. `plan` then plans the whole source instead of a delta, prints a notice, and records the facts `plan.first_deploy` and `plan.from_source: first-deploy`. A shallow clone is still an error.

Agents: with `--target`, a target that has [`agents`](config.md#targets) gets each changed agent written as a new version under `.glassops/plan/agents/`, and `plan` logs in to the target to read the agent's versions. See [Release an agent as a new version](../guides/release-an-agent.md).

`plan` records the fact `plan.policy_only`, a hint: `true` when the plan is empty, `policy.prior_policy` is on and git shows protected paths changed since the deployed tag. `gate` does not trust it.

Plan scope: `full` plans the whole source and `delta` plans what changed. `plan` takes the first of these that is set: `--scope`, then [`targets.<target>.plan.scope`](config.md#targets) for the `--target` given, then `salesforce.delta.enabled`, then `delta`. A full scope never looks up a tag or a merge base, so a shallow clone does not matter. A delta scope still follows the first deploy rule. Use `scope: full` on a scratch org target, where a delta would fail on components the empty org does not have, and keep production on `delta`. `plan` records the facts `plan.scope` and `plan.scope_source`, and `doctor` prints the scope every target gets.

### `glassops validate`

Logs in to the target, runs the guard, and runs a check-only validate of the change set in `.glassops/plan.json`. It never deploys. See [Validate is check-only](#validate-is-check-only).

| Flag | Default | Meaning |
|---|---|---|
| `--target` | | Target name from `glassops.yaml` (required) |
| `--fallback-target` | | Target to use when `--target` is not configured. Not used when `--target` exists but its login fails |
| `--plan` | `<dir>/.glassops/plan.json` | Change set file |
| `--check-only` | `true` | Always true. `false` is refused |

A target counts as not configured when it is missing from `glassops.yaml` or when its `id` variable is not set, for example because the scratch org was never created. A target that exists but cannot log in, such as a scratch environment whose `env.json` is present, never falls back: `validate` exits 2 and names the target, so a broken scratch org is not hidden behind the fallback. A guard mismatch never falls back either. The test level is the first level of `salesforce.test_level` for the tier of the target used, then of its `default` entry, then the Salesforce CLI's own default, unless `--test-level` picks another level from that list. An empty change set ends with status `empty` and no login. When the Salesforce CLI stops watching a validate that is still running, for example because its wait ran out, `validate` waits on `sf project deploy report` until the org gives the final status, so a validate still in progress is never read as a failure. A change set that releases agents is validated only on the target `plan` read the agents' versions from, with each agent's user filled in from the config. The agent tests are not in the validate, because they name a version the target does not have yet. `deploy` sends them after the deploy. `validate` records the facts `validate.test_level_source` (`default` or `argument`), `validate.plan_sha256`, `validate.change_set_sha256` (the hash a PERMIT binds the change set by) and `validate.test_level`, which `gate` uses to decide whether a deploy may reuse the validation. See [validation binding](permit-and-rules.md#validation-binding-and-quick-deploy).

### `glassops gate`

Reads the change set, the earlier results in the results directory and the CI context. It builds the facts for one target, runs the policy rules over them, and writes a signed PERMIT to `.glassops/permit.json`. It writes the PERMIT whether the answer is allow or deny, and it deletes any PERMIT already at that path first, so an old allow never survives a failed run. Unless `--no-connect` is set, it logs in to the target and runs the [guard](#the-guard). The rules, the PERMIT and the evidence `gate` reads are described in [PERMIT and rules](permit-and-rules.md).

**Earlier results.** `gate` reads `plan.json`, `validate.json`, `analyze.json`, `test.json` and `check.json` from the results directory when they exist. From `analyze.json`, `test.json` and `check.json` it copies only that step's own facts, such as `analyze.sev1` or `test.org_coverage`, so they cannot change a fact that `plan` or `validate` recorded. It reads `test.json` only when the tests ran against the gate's target, because coverage from another org says nothing about this one, and records a skipped file in the fact `gate.ignored_results`. A result file that exists but cannot be read denies the PERMIT. Up to v1.6.0-rc.6, `gate` read only `plan.json` and `validate.json`, so `analyzer_max_severity` was always skipped after `glassops analyze`, and the org-wide coverage check never ran.

**Policy facts.** For a deploy PERMIT on a target that is not ephemeral, `gate` asks git whether the deploy changes a policy file. It reads git itself and never the plan file, so a plan cannot hide a change. The facts are `change.policy_touched`, `change.policy_touched_files` (sorted, at most 100), `change.policy_touched_count` (the true number) and `change.policy_base` (the commit the target's `glassops/deployed/<target>` tag points at, absent when there is no tag). The files that count are the config file, `policy.rego.files`, `.github/workflows/`, the CODEOWNERS files and [`policy.protected_paths`](config.md#policyprotected_paths). With no deployed tag, `change.policy_touched` is `true` and the files list holds the protected files at the commit. Operations PERMITs, read PERMITs and ephemeral targets get none of these facts. The facts can also be absent when `gate` cannot read the history, so a [Rego rule](rego-rules.md#the-policy-touched-facts) must handle absence.

`gate` cannot read the history in a shallow clone, when the tag's commit is missing, when git fails, when the config at the tag does not parse, or, on GitHub, when the remote has the deployed tag and the checkout does not. With `policy.protected_paths` set or `policy.prior_policy: true`, `gate` then denies with the evidence failure `evidence.policy` and exits 2. On GitHub, a deployed tag that the remote has and the checkout does not always denies with `evidence.policy`, whatever the config sets, because the checkout is incomplete. When the config at the tag does not parse and `policy.prior_policy` is `true` in the current config or in that config, or that config is not readable YAML, the failure is `evidence.policy.prior` instead. Without either key, `gate` adds a check `policy.history` with status `skipped`, sets no `change.policy_*` fact and carries on. On GitHub, check out with `fetch-depth: 0` and `fetch-tags: true`.

**Policy PERMIT.** With `policy.prior_policy` on, in the current config or in the config at the tag, when the plan is empty, the target has a deployed tag whose commit is an ancestor of the commit, and `change.policy_touched` is `true`, `gate` issues a PERMIT of kind `policy` instead of a deploy PERMIT. It is judged by the current policy and the policy at the tag. `window`, `blackout` and `separation_of_duties` run. `plan_not_empty`, `coverage_min`, `destructive_needs_label`, `analyzer_max_severity` and `validate_passed` are skipped with the detail `a policy PERMIT carries no metadata`. A tag whose commit is not an ancestor is denied by the check `policy.move`. Rego sees `permit.kind` as `policy` and can deny it. The result facts include `gate.kind` (`policy`). Without `policy.prior_policy`, an empty plan is denied by `plan_not_empty`, as before. See [Policy PERMIT](permit-and-rules.md#policy-permit).

**Agent evidence.** With [`policy.agents.evidence`](config.md#policyagents) on, for a deploy or policy PERMIT on a target that is not ephemeral, `gate` reads the change's commits and pull requests for signs of coding agents. It sets the `change.agent_*` facts, the PERMIT field `provenance`, the fact `gate.agent_evidence` in `gate.json` (`complete` or `incomplete`) and a check `agent.evidence` that is always `skipped`. None of it changes the verdict or the exit code. A deploy of one pull request takes 3 more GitHub API requests. Each further pull request takes 2 more. See [Agent provenance](permit-and-rules.md#agent-provenance).

**Test level.** `gate` resolves the target's test level, the first level of the tier's list or the one `--test-level` picks, and binds it into the PERMIT field `test_level`. It sets the Rego facts `permit.test_level` and `permit.test_level_source`. A validation binds only when it ran at that level. See [Test level](permit-and-rules.md#test-level).

**Policy at the deployed tag.** With [`policy.prior_policy`](config.md#policyprior_policy) on, in the current config or in the config at the tag, a deploy PERMIT on a target that is not ephemeral that changes a policy file is also judged by the policy at the deployed tag. `gate` sets the fact `gate.prior_policy` for every such deploy PERMIT, in `facts.json` and in `gate.json`. The values are `off`, `none` (no deployed tag), `not_needed` (no protected path changed), `evaluated` and `unavailable`. With `evaluated` or `unavailable` it also records `gate.prior_policy_commit` and, when the config file at the tag was read, `gate.prior_policy_config_sha256`. Each denying prior result becomes a check named `prior.<rule>`, and the rest fold into one check `policy.prior`. When the tag's policy cannot be read or prepared, `gate` denies with the evidence failure `evidence.policy.prior` and exits 2. Details are in [Policy at the deployed tag](permit-and-rules.md#policy-at-the-deployed-tag).

| Flag | Default | Meaning |
|---|---|---|
| `--target` | | Target name from `glassops.yaml`. Required unless `--ops` is given |
| `--ops` | | Operation names from `operations` in `glassops.yaml`, comma separated or repeated. Makes an [operations PERMIT](permit-and-rules.md#operations-permit) with no plan. See below |
| `--param` | | With `--ops` only. A value for an [operation param](config.md#operation-params), as `<operation>.<param>=<value>`, or `<param>=<value>` when `--ops` names one operation. Repeat it for each param. The PERMIT records the value |
| `--plan` | `<dir>/.glassops/plan.json` | Change set file |
| `--permit` | `<dir>/.glassops/permit.json` | Where the PERMIT is written |
| `--no-connect` | `false` | Do not log in. The PERMIT records the configured Id and the kind the guard would require, from the tier or from [`targets.<name>.kind`](config.md#targets), with `kind_source` set to `declared`. With neither, the kind is `unknown`. The `guard` check is `skipped` |
| `--deploy-command` | | Provider `exec` only. The command `deploy --` will run, as a JSON array of strings, such as `'["./deploy.sh","--prod"]'`. The PERMIT binds its SHA-256, never the text. With any other provider it is an error |
| `--exec-command` | | The `run` text of a pipeline exec step that may run logged in to this target, exactly as written. Repeat it for each step. The PERMIT binds the SHA-256 of each, never the text. See [exec steps with a target](#glassops-run) |
| `--ops-permit` | | Not with `--ops` or `--read`. An [operations PERMIT](permit-and-rules.md#operations-permit) file that `gate --ops` wrote earlier in the run. Repeat it for each. Each is verified and the deploy PERMIT lists it in `ops_permits`. A missing or failing one, or one that expires before the deploy PERMIT, denies. See [Sign every PERMIT before production changes](../guides/deploy-with-github.md#sign-every-permit-before-production-changes) |

When the target's tier has deploy windows and the gate's clock is inside one, the PERMIT expires when that window closes, if that is before `policy.permit_ttl`. Windows that overlap or touch extend it. With no window for the tier, or a clock outside them, the PERMIT keeps the full TTL, and the window rule decides.

A blackout shortens the PERMIT too. When a blackout that covers the target's tier has not ended by today (UTC), the PERMIT expires when it begins, at 00:00 UTC on its first day, if that is before the TTL and before any window end. A PERMIT issued before a blackout can never be valid inside it. An ephemeral target is not checked against blackouts, so its PERMIT is not shortened. `deploy` needs no separate blackout check, because the config is bound by hash and the expiry is checked at deploy.

**`gate --ops`.** A mode of `gate` for production commands that are not a deploy, such as a heartbeat query or a cache refresh. `glassops gate --ops heartbeat,unfreeze-owner` issues one PERMIT, of kind `operations`, for the named operations. It needs no plan, and the PERMIT binds the SHA-256 of each operation's `run` text in `exec_commands_sha256`. The operations must be declared under `operations` in the `glassops.yaml` at the commit being run, and must all be on one target and run as one login: the same named `login`, or none, which is the target's default login. Operations on different targets or with different logins are exit 2 and write no PERMIT. `--target` is optional with `--ops`, and when given it must be that target. `--ops` cannot be combined with `--plan`, `--deploy-command` or `--exec-command`. It logs in to the target as the operations' login, the one `op` runs them as, and runs the [guard](#the-guard), unless `--no-connect` is set. A [read-only login](config.md#targets) is guarded [through its inspector](#the-guard), as `op` guards it, so the step needs the inspector's credentials too. The read-only proof and the `reserve` are not checked here, because only a [read PERMIT](permit-and-rules.md#read-permit) carries them. The PERMIT records a named login in `login`, and the facts carry it as `ops.login`. Before v1.6.0-rc.3, `gate --ops` logged in with the target's default login whatever login the operations name. Then:

1. The run must be on the default branch. On GitHub Actions the default branch is `repository.default_branch` in the event payload file (`GITHUB_EVENT_PATH`), which needs no API call. On GitLab it is `CI_DEFAULT_BRANCH`. Anywhere else, or when the CI reports none, it is `policy.operations.branch`, which defaults to `main`. A pull request, a tag or another branch is denied.
2. Git `HEAD` must be the run's commit and no tracked file may be modified, the same tree check `deploy` makes. `glassops.yaml` must be committed.
3. The rules `plan_not_empty`, `coverage_min`, `destructive_needs_label`, `analyzer_max_severity` and `validate_passed` are recorded as skipped with the detail `operations PERMIT, no plan`. The `blackout` rule runs unless `policy.operations.blackout` is `false`. The `window` rule runs only when `policy.operations.window` is `true`.
4. Separation of duties. When every named operation has `schedule_ok: true`, the reviewed config on the default branch is the approval. The PERMIT records `separation_of_duties.mode` as `reviewed_config`, with the mechanism `config_commit:<sha>`, the commit that last changed `glassops.yaml`. An operation without `schedule_ok` needs the same approval evidence a deploy needs, so `policy.rules.separation_of_duties` applies to it.
5. The PERMIT lives `policy.operations.ttl` (default 15 minutes), shortened to a blackout start when the blackout rule applies and to the window end when the window rule applies. It is signed with `policy.operations.signing` when that is set, else with `policy.permit.signing`.
6. On GitHub Actions the PERMIT records the run in `run`: the repository and `GITHUB_RUN_ID`. An operation step and [`glassops op`](#glassops-op) refuse it in any other run. The run attempt is not recorded, so re-running a failed job of the same run still uses it. Off GitHub Actions there is no `run`.

**Params.** An operation whose `run` is a list may take [params](config.md#operation-params). `gate --ops publish-site --param publish-site.site=Portfolio` gives one value, and `--param site=Portfolio` is the same when `--ops` names one operation. A param with no `--param` takes its `default`. Before any rule runs or any login, each value is checked against its limits, and a `file` value must be a file tracked in git at the run's commit whose working copy is that blob. A bad or missing value, an unknown param, a value for a string `run` and a value given twice are exit 2 and write no PERMIT. The PERMIT records each value under `operation_params`, with the blob of a file value, and binds the argument list the values make. Its checks hold one `command.<operation>` result per list `run` that shows that argument list, so the PERMIT, `permit verify` and the [report](#glassops-report) show exactly what will run.

A target of tier `ephemeral` is refused, because operations are for long lived orgs. A name that is not declared, operations on different targets and a flag that belongs to a plan based gate are exit 2 and write no PERMIT. A run off the default branch, a modified tree, a blackout or a failed guard write a signed PERMIT that denies, with exit 1. `deploy` refuses an operations PERMIT by name before it logs in. See [Operations PERMIT](permit-and-rules.md#operations-permit).

Needs `GLASSOPS_PERMIT_KEY`, unless `policy.permit.signing` is `sigstore`. Then it needs a GitHub Actions job with `id-token: write` and `cosign` instead, see [Sigstore signing](sigstore-signing.md). With `policy.rego` set it also runs your [Rego rules](rego-rules.md) with `opa`. Reads `.glassops/plan.json`, `.glassops/results/plan.json` and `.glassops/results/validate.json` when they exist, and the CI context. Writes `.glassops/permit.json`, `.glassops/facts.json` and `.glassops/results/gate.json`.

| Exit | When |
|---|---|
| `0` | The PERMIT allows the deploy |
| `1` | Policy denies the deploy. The signed PERMIT is still written |
| `2` | `GLASSOPS_PERMIT_KEY` is missing or unusable, the plan file is missing or unreadable, the target is not in the config, or evidence could not be gathered, which includes `evidence.policy` and `evidence.policy.prior`. A missing key, plan or target writes no PERMIT. Evidence that could not be gathered writes a signed PERMIT that denies. With `--ops`, an operation that is not declared, operations on different targets, a tier `ephemeral` target, a plan flag and a bad or missing `--param` value also exit 2 and write no PERMIT. `--param` without `--ops` exits 2 |

Result facts: `gate.allow`, `gate.ephemeral`, `gate.permit_id`, `gate.expires_at`, `gate.expires_at_window_end` (true when the window end set the expiry), `gate.kind` (`policy` for a policy PERMIT, `operations` with `--ops`), `gate.expires_at_blackout_start` (true when a blackout start set the expiry), `gate.deploy_command_sha256` when `--deploy-command` was given, and `gate.exec_commands_sha256` when `--exec-command` or `--ops` was given. When signing fails in `cosign`, `gate.sign_output` holds the end of what `cosign` wrote to its error output, up to 4 KB, with certificates, tokens and email addresses masked, and `gate.sign_probe` holds what one read of the public Rekor log saw right after (see [Sigstore signing](sigstore-signing.md#when-signing-fails)). With `policy.permit.sign_wait` set there are also `gate.sign_tries`, `gate.sign_failures` (one entry per failed try) and, when a later try passed, `gate.sign_lifetime_left`. With `--ops-permit` there is also `gate.ops_permits`, the Ids of the operations PERMITs the deploy PERMIT lists. With `--ops` there are also `gate.kind` (`operations`), `gate.operations`, `gate.run` when the PERMIT records a run, `ops.login` when the operations run as a named login, and, when any operation takes params, `gate.operation_params` (the values by operation and param). The facts document carries `permit.kind` (`deploy` or `operations`) and one `permit.params.<operation>.<param>` fact per value, which a [Rego rule](rego-rules.md) can read.

**`gate --read`.** A mode of `gate` that issues a [read PERMIT](permit-and-rules.md#read-permit) for read-only operations, for a trusted workflow that checks a pull request against production, or for a build of the default branch. `glassops gate --read site-export --pr 12 --pr-head <sha> --param reads=artifacts/reads.json` needs a Sigstore policy: with HMAC configured it exits 2 and writes no PERMIT. The operations must be declared with `read: true`, on one target and one login, and `--target` is optional. It cannot be combined with `--ops`, `--plan`, `--deploy-command` or `--exec-command`, and `--no-connect` and an `ephemeral` target are refused, because the proof needs the org.

| Flag | Meaning |
|---|---|
| `--read` | The read operations to authorize, comma separated |
| `--pr` | The pull request number. Required with `--read`, unless `--default-branch` is given |
| `--pr-head` | The head commit of the pull request that the caller checked. Required with `--pr`, and the pull request's head at gate must be this commit |
| `--default-branch` | Make the PERMIT for this run on the default branch and not for a pull request. It cannot be combined with `--pr` or `--pr-head`, not even with an empty value |
| `--param` | A value for a param, as for `--ops`. A `data` param takes the path of the file |

With `--default-branch`, each operation needs `schedule_ok: true`, and a `push`, a `schedule` or a `workflow_dispatch` must have started the run. Any other event is exit 1, with the PERMIT written and `allow` false. See [A read for the default branch](permit-and-rules.md#a-read-for-the-default-branch).

With `--pr` it runs only in a job that a `workflow_run` event started, and checks `--pr` and `--pr-head` against that event, see [`pull_request`](permit-and-rules.md#read-permit).

Both kinds log in as the login's inspector and then as the operation's login, and run the guard on both (the read login [through its inspector](#the-guard)). With `--pr`, `gate` then reads the pull request from the CI's API (a fork's pull request needs the fork label, added after its head first appeared, and the job needs `actions: read`, `issues: read` and `pull-requests: read`). Both kinds then read the proof about the login as the inspector, and the API reserve. A login that is not proven read only, a pull request that is closed or has moved, or a reserve that is reached is exit 1, with the PERMIT written and `allow` false. A usage error, a missing Sigstore policy or a read that fails is exit 2.

### `glassops permit verify`

Checks a PERMIT without logging in to the target, so any deploy tool can honour it. It checks the key, the signature, that the PERMIT allows, that it has not expired, that its lifetime is sound, and that it matches the target, the commit, the plan, the change set and the config. The order is in [PERMIT and rules](permit-and-rules.md#what-permit-verify-and-deploy-check).

| Flag | Default | Meaning |
|---|---|---|
| `--target` | | Target name from `glassops.yaml` (required) |
| `--permit` | `<dir>/.glassops/permit.json` | PERMIT file |
| `--plan` | `<dir>/.glassops/plan.json` | Change set file |
| `--deploy-command` | | Provider `exec` only. The command `deploy --` is about to run, as the same JSON array of strings `gate --deploy-command` takes. The PERMIT must bind exactly this command. With any other provider it is an error |
| `--pr` | | For a read PERMIT only. The pull request number the PERMIT must be for. It is an error for any other PERMIT |
| `--default-branch` | `false` | For a read PERMIT only. The PERMIT must be [for the default branch](permit-and-rules.md#a-read-for-the-default-branch), and made in this GitHub Actions run. Where the run is not known it exits 2. It cannot be combined with `--pr` |

Without `--deploy-command` the command is not checked, as `deploy` without `--` does not check it. With it, a PERMIT that binds no command, or another one, fails (exit 1).

Needs `GLASSOPS_PERMIT_KEY`, unless `policy.permit.signing` is `sigstore`. Then it needs `cosign` and a pinned repository instead, see [Sigstore signing](sigstore-signing.md). Reads the PERMIT, the change set, the plan files under `.glassops/plan/`, `glassops.yaml` and the CI commit. Writes `.glassops/results/permit-verify.json`.

| Exit | When |
|---|---|
| `0` | The PERMIT holds |
| `1` | The PERMIT does not hold: bad signature, denied, expired, a different target, commit, plan, config, change set or deploy command, a file that is not a readable PERMIT, or plan files changed after `plan` |
| `2` | The key is missing or unusable, or the PERMIT file, the change set, the config or the commit cannot be read or found, or `--deploy-command` is not a JSON array of at least one string or is used with a provider other than exec |

Result facts: `permit.key_id`, `permit.id` and `permit.expires_at`.

For an operations PERMIT it reads no plan. It checks that each operation the PERMIT lists is still declared on this target, and rebuilds each command from the config and the values the PERMIT records, so a changed template or a value that no longer fits its limits fails. The `permit` check shows each operation's values and argument list, and the fact `permit.params` holds the values.

### `glassops deploy`

Verifies the PERMIT before it logs in. Then it runs the [guard](#the-guard) and deploys the change set in `.glassops/plan.json`. When the PERMIT holds a validated deploy Id, it quick deploys that validation. See [validation binding](permit-and-rules.md#validation-binding-and-quick-deploy). Success is read from the target's result body. After a successful deploy it moves the git tag `glassops/deployed/<target>` to the deployed commit and pushes it. The tag is lightweight. A failed move or push is a warning, because the deploy has already happened: the `tag` check is `skipped`, `deploy.tag_pushed` is `false`, and the CI gets a warning annotation that says whether the tag moved in the checkout. A checkout with no remote called `origin` gets that warning too, never a failure. A target of tier `ephemeral` keeps no tag, because its org does not outlive the run. `deploy` then moves and pushes nothing, the `tag` check is `skipped` with no warning, and `deploy.tag_pushed` is `false`.

**The local tag stays.** The tag is moved in your checkout before the push, so it stays there when the push fails. A rerun of `plan --target <target>` then starts from the deployed commit and finds nothing to deploy. If the push did not happen and you want the plan to start from the old base again, delete the local tag:

```bash
git tag -d glassops/deployed/prod
```

A change set that releases agents switches each agent to its new version after the deploy passes and before the tag moves, once the agent's tests, deployed on their own after the deploy, pass on the new version. It stops at the first agent that does not switch, and later agents stay deployed and inactive. See [Release an agent as a new version](../guides/release-an-agent.md#what-deploy-does).

A deploy the target reports as failed lists one problem line per component failure, per test failure and, when the status is not Succeeded, per coverage warning.

**When a later step pushes the tag.** A container often has no git credentials, and a tag ruleset may let only one deploy key through, so the workflow pushes the tag after `deploy`. Set `--push-tag=false`, or `GLASSOPS_PUSH_TAG=false` for a whole pipeline. `deploy` then moves the tag in the checkout only, the `tag` check is `skipped` with no warning, `deploy.tag` names the tag and `deploy.tag_pushed` is `false`. The later step must push it, or the next plan does not start from this deploy. `glassops-deploy.yml` does this for you.

**With a policy PERMIT.** Given a PERMIT of kind `policy`, `deploy` verifies it, checks the tree, logs in to nothing, deploys nothing, then moves the tag `glassops/deployed/<target>` to the commit and pushes it. A tag it cannot move in the checkout fails the step, because moving the tag is the whole deploy. A failed push is a warning, as for a metadata deploy, so a runner that pushes the tag after the step still completes the move. `--push-tag=false` works here too. It records the fact `deploy.policy_move` as `true`. See [Policy PERMIT](permit-and-rules.md#policy-permit). A metadata deploy refuses a policy PERMIT, and `verify` skips one.

**Test level.** `deploy` uses the PERMIT's test level. A `--test-level` that differs from it exits 2 before any login.

| Flag | Default | Meaning |
|---|---|---|
| `--target` | | Target name from `glassops.yaml` (required) |
| `--plan` | `<dir>/.glassops/plan.json` | Change set file |
| `--permit` | `<dir>/.glassops/permit.json` | PERMIT file |
| `--wait` | the provider's | How long to wait for the deploy, such as `30m`. The Salesforce provider waits 60 minutes |
| `--resume` | | Job Id of an earlier deploy to wait on again. Skips quick deploy. Accepted only when `.glassops/results/deploy.json` records that job timing out under the same PERMIT and target |
| `--push-tag` | `GLASSOPS_PUSH_TAG`, else `true` | Push the deployed tag. `false` moves it in the checkout only, for a workflow that pushes it in a later step |

With provider `exec`, a command after `--` runs instead of `exec.deploy`: `glassops deploy --target prod -- ./ci/deploy.sh`. See [the exec provider](exec-provider.md#deploying). A command after `--` with any other provider is an error.

Needs `GLASSOPS_PERMIT_KEY` and a git checkout. The deployed commit is the CI's commit, or `git rev-parse HEAD` when the CI reports none. It must be the commit the PERMIT names. After the PERMIT verifies and before the login, `git rev-parse HEAD` must also be that commit and no tracked file may be modified or staged. Untracked files are allowed. With provider `exec`, a command after `--` runs only when the PERMIT binds exactly that command, from `gate --deploy-command`. An empty change set under a valid PERMIT ends with status `empty` and no login.

| Exit | When |
|---|---|
| `0` | The deploy succeeded, or the change set was empty |
| `1` | The deploy ran and the target reported failures, an agent test failed or an agent switch failed with the earlier version still serving, a policy PERMIT's tag could not be moved in the checkout, or `salesforce.deploy.quick` is `require` and the PERMIT holds no passed validation to quick deploy |
| `2` | The PERMIT is missing, unreadable, denied, expired or does not match, or does not name the plan's agent releases, `--test-level` differs from the PERMIT's level or is not in the tier's list, `GLASSOPS_PUSH_TAG` is not a boolean, an agent user is not set, an agent's versions on the target changed since `plan` (nothing is deployed), the plan files changed, the working tree is not the PERMIT's commit or git cannot tell, `--resume` names a job the last deploy did not time out on, login or the guard failed, or the deploy did not finish within `--wait`. A timeout keeps the job Id and prints the `--resume` command, and does not move the tag |
| `6` | An agent switch failed and the agent's earlier version could not be made active again, or its active version could not be read, so the agent may have no active version |

Result facts: `deploy.permit_id`, `deploy.plan_sha256`, `deploy.test_level`, `deploy.quick_mode`, `deploy.id`, `deploy.quick`, `deploy.timed_out`, `deploy.commit`, `deploy.tag` and `deploy.tag_pushed`, plus the provider's own facts. `deploy.plan_sha256` is the plan the deploy sent. `deploy.test_level` is the level the deploy was sent with, or for a quick deploy the level of the validation it reused.

### `glassops verify`

Runs after `deploy` and checks that the target holds what the plan says. It never deploys. It is the last step of the default `deploy` pipeline, before `report`.

Before it logs in, `verify` reads the deploy result and the change set. It stops with an error when the deploy result is for another target or provider, did not pass, did not finish (a timeout), or has no deploy Id, because there is no finished deploy to check. It checks that the plan files still match the plan digest. `deploy` always records `deploy.plan_sha256` and `deploy.test_level`, so `verify` always ties the plan to the deploy: the recorded digest must equal the plan's digest, and the fact `verify.plan_bound_to_deploy` is `true`. It is `false` only for a deploy result `deploy` did not write. An empty deploy ends `verify` with status `empty` and no login. Then it logs in, runs the [guard](#the-guard), and the provider runs these checks:

| Check | Passes when |
|---|---|
| `verify.status` | The target's deploy record says the deploy succeeded. A failed deploy lists the coverage warnings the report holds |
| `verify.check_only` | The deploy was not a check-only run, so it changed something |
| `verify.members` | Every component in the plan, and every destructive member, is in the deploy's component successes. Counts are recorded as facts and never compared, because the target's counts expand and vary |
| `verify.tests` | Apex tests ran when the test level needs them. A quick deploy and an empty test level skip this check. At `RunRelevantTests`, a plan with no Apex class or trigger may run no tests, and the check is skipped then |
| `verify.flows` | Every Flow in the plan whose source says Active runs as its latest version in the target, and when the deploy changed it, that version was modified after the deploy started. A Flow whose source says Draft is not checked |
| `verify.foreign_deploys` | No other deploy that is not check-only was created in the target between the deploy's start and now. Fails or warns according to the setting |
| `verify.agents` | Each agent the plan released has its new version active, and the deploy of its agent tests succeeded and lists every test. Only present when the plan releases an agent. The members check covers the agent copies too, except the tests, and `verify.foreign_deploys` does not count the test deploys |
| `verify.smoke` | The `verify.smoke` command exits 0. Skipped when it is not set |

Anything the provider cannot read, such as a query that fails, is an error and never a pass. A warning is a passing check whose detail starts with `warning:`. It adds a CI warning annotation and its name to the fact `verify.warnings`. The smoke command runs even when an earlier check failed, but not after the provider returned an error.

Settings `verify.smoke`, `verify.foreign_deploys` and `verify.flows` are in [Verify, coverage and YAML settings](verify-and-coverage-settings.md). With provider `exec`, the provider runs `exec.verify` instead of the checks above. See [the exec provider](exec-provider.md).

| Flag | Default | Meaning |
|---|---|---|
| `--target` | | Target name from `glassops.yaml` (required) |
| `--plan` | `<dir>/.glassops/plan.json` | Change set file |
| `--deploy-result` | `<results-dir>/deploy.json` | Deploy result to verify |

Reads the deploy result, the change set and the plan files. Writes `.glassops/results/verify.json`.

| Exit | When |
|---|---|
| `0` | Every check passed. Warnings still exit 0 |
| `1` | A check failed |
| `2` | A tool error: the deploy result or the change set cannot be read or does not match, login or the guard failed, or the provider could not read the target |

Result facts: `verify.passed`, `verify.deploy_id`, `verify.deploy_quick`, `verify.commit`, `verify.permit_id`, `verify.plan_sha256`, `verify.plan_bound_to_deploy`, `verify.warnings` and `verify.smoke_exit_code`, plus the provider's own facts.

### `glassops report`

Reads every result in the results directory. It writes a markdown summary to the CI's run summary, and with `--summary` also to a file. It writes SARIF to `--sarif` for policy denials found in the PERMIT and for failed checks in the `validate` and `deploy` results. SARIF files already in the results directory, such as Code Analyzer's, are merged into the output. The SARIF file it writes is skipped when it reads the directory again. `report` writes no result file of its own.

| Flag | Default | Meaning |
|---|---|---|
| `--sarif` | `<dir>/.glassops/report.sarif` | SARIF file to write |
| `--summary` | | Also write the markdown summary to this file |
| `--pr-comment` | `false` | On a GitHub pull request run, also post the summary as one pull request comment, created the first time and updated after. `report.pr_comment: true` does the same. A failed post only warns. See [Pull request comment](pr-comment-and-telemetry.md#pull-request-comment) |

`report` exits with the worst status among the results: `0` when all pass, `1` when any failed, `2` when any errored. That lets a CI run it after a failed step with `if: always()` and still fail the job. It also exits `2` when there are no results or one cannot be read.

### `glassops evidence pack`

Copies the run's evidence into one folder: the PERMIT byte for byte, every step result in the results directory, and an `index.json` that names each file with its size and sha256. A Sigstore PERMIT also gets `permit.payload.json`, the exact bytes the signature covers, and `permit.sigstore.json`, its cosign bundle, so anyone can check it with `cosign verify-blob`. Run it with `when: always`, because a deny is evidence too. See [Publish governance evidence](../guides/publish-evidence.md) for the folder, the index and an upload recipe.

| Flag | Default | Meaning |
|---|---|---|
| `--out` | `<dir>/.glassops/evidence/<run>` | Evidence folder. It must not exist or must be empty |
| `--run` | The CI run id, with `-<attempt>` for a second or later GitHub attempt, or `local-<UTC time>` | Run name in the index and the default folder. It starts with a letter or digit, holds only letters, digits, dot, dash and underscore, and is at most 128 characters |
| `--permit` | `<dir>/.glassops/permit.json` | PERMIT file. A missing file means the run wrote no PERMIT, and the decision is `none`. Every `gate` writes the default file, so a pipeline with two `gate` steps packs the last one unless each gets its own pack |

For a read PERMIT it also copies each `data` param file as `data.<operation>.<param>` when its SHA-256 still matches the PERMIT, and the index has a `read` block with the pull request, the login and the proof summary. A data file that is missing or differs is left out and listed under `skipped`. A read operation's [results statement](permit-and-rules.md#results-statement) `op.<name>.results.json` and its bundle `op.<name>.results.sigstore.json` are copied with the kinds `read-results` and `read-results-bundle`. The output folder itself is not copied, because it holds what was read from production. It reads only the results directory and the PERMIT. It never logs in and needs no key. A PERMIT that cannot be read, is for another commit, or was issued before the run's first step started is left out and listed under `skipped` in the index, and the step results are still packed. So is any JSON file in the results directory that is not a step result, and each one gets a warning annotation. SARIF and JUnit files are not copied. The folder is written in a working folder beside it and renamed at the end, so it appears whole or not at all. An exec command's own result file is left out without a warning, as `report` does. `evidence pack` writes no result file of its own. On GitHub it sets the step output `evidence` to the folder.

| Exit | When |
|---|---|
| `0` | The folder is written, whatever the run decided |
| `2` | There is no step result and no readable PERMIT, the folder already holds files, the run name is not allowed, or a file cannot be written |

### `glassops evidence rollup`

Counts what a set of PERMITs decided, so you can see how often each rule ran and denied across many runs. Give it one or more folders or files:

```sh
glassops evidence rollup .glassops/evidence
glassops evidence rollup downloaded-release --since 2026-12-01 --json
```

In a folder it reads every `permit.json`, as `evidence pack` writes, and every file whose name ends in `-permit.json`, as the [release upload recipe](../guides/publish-evidence.md#publish-to-a-github-release) names them. It looks in every folder below, except `.git`. A file you name is read whatever its name. `permit.payload.json` holds the same PERMIT again, so a folder's copy is not read.

It counts:

- the PERMITs and the first and last `issued_at`
- allow and deny, in all and by kind (`deploy`, `operations`, `read`, `policy`) and by target tier. A PERMIT with no kind is a deploy PERMIT, and one with no tier counts under `unknown`
- the signing method, `HMAC-SHA256` or `sigstore-bundle`
- for each rule in the PERMITs' `checks`, how many PERMITs list it and how many results were `pass`, `fail`, `skipped`, `waived_by_config`, `satisfied_by_approval` or anything else. A rule a PERMIT does not list is not counted for that PERMIT, so a rule added later shows fewer PERMITs
- for each rule, how many PERMITs list it under each [decision reference](permit-and-rules.md#the-decision-behind-a-rule), as `references` in the JSON and a last column in the text. A PERMIT with no reference for the rule adds nothing there, so the counts can be lower than the rule's PERMITs. The text has no such column when no PERMIT has a reference
- what the deploy and policy PERMITs recorded about coding agents, as `agents` in the JSON: how many have [provenance](permit-and-rules.md#agent-provenance) and how many do not, how many are complete and incomplete, how many show an agent, how many show none with incomplete evidence, and the counts by source, by reason and by identity, for the 20 most frequent identities. Both forms leave this out when no PERMIT has provenance

**It checks no signature.** The text says so, and the JSON has `signatures_checked: false`. A changed file is counted as it reads. To check a PERMIT, use [`glassops permit verify`](#glassops-permit-verify), or `cosign` for a [Sigstore PERMIT](../guides/publish-evidence.md#check-a-sigstore-permit-without-glassops).

The same PERMIT id in two files with the same bytes is counted once. With different bytes it is also counted once, from the first file in path order, and listed under `conflicts`. A file that is not a readable PERMIT, or is larger than 16 MiB, is listed under `skipped` with the reason. It reads only, so it needs no config and no key, never logs in and writes no result file.

| Flag | Default | Meaning |
|---|---|---|
| `--since` | | Count only PERMITs issued at or after this time. A date such as `2026-12-01` means midnight UTC. An RFC 3339 time such as `2026-12-01T09:00:00Z` is taken as written |
| `--until` | | Count only PERMITs issued before this time, in the same forms. `--until 2026-12-10` stops at the end of 9 December UTC |
| `--json` | `false` | Print JSON instead of text, as described by [`schemas/evidence-rollup.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/evidence-rollup.json) |

A PERMIT outside the range is counted in `outside_range` only.

| Exit | When |
|---|---|
| `0` | At least one file held a readable PERMIT, even when none was in the range |
| `2` | No file held a readable PERMIT, a path does not exist, or `--since` or `--until` cannot be read or `--since` is not before `--until` |

### `glassops evidence verify-results`

Checks the [results statement](permit-and-rules.md#results-statement) that `glassops op` signed for a read operation, and the folder of files it describes. Run it in the job that uses what the read returned, from a checkout of the default branch so `glassops.yaml` is the reviewed one:

```sh
glassops evidence verify-results downloaded/op.site-read.results.json \
  --permit downloaded/permit.json --pr 290 --pr-head "$HEAD_SHA"
```

It checks, and prints a line for each:

1. **signature**: the bundle is a Sigstore signature over the statement's exact bytes, by the identity that signs read PERMITs (`policy.reads.identity`, or `policy.permit.identity`), from the configured issuer, in the pinned repository. This is the same check [`permit verify`](#glassops-permit-verify) makes of a read PERMIT
2. **statement**: the file is a `glassops.op-results/v1` or `v2` statement in the canonical form `op` writes, for an operation name, a read PERMIT and exit code 0
3. **files**: every file in the output folder is in the statement with the same SHA-256 and size, every file in the statement is in the folder, and the folder holds nothing else. A link or a special file in the folder is an error
4. **permit**, with `--permit`: the statement names that PERMIT, by id and by the SHA-256 of the bytes its signature covers. It does not check the PERMIT's own signature. Use `permit verify` for that
5. **pull_request**, with `--pr` or `--pr-head`: the statement is for that pull request number and head commit
6. **default_branch**, with `--default-branch`: the statement is of a read [for the default branch](permit-and-rules.md#a-read-for-the-default-branch), and it came from the GitHub Actions run the check happens in. Where that run is not known, such as on a laptop or in a container that was not given `GITHUB_ACTIONS`, `GITHUB_REPOSITORY` and `GITHUB_RUN_ID`, it exits 2 and does not pass

With none of `--pr`, `--pr-head` and `--default-branch` it prints an `info` line that says what the read was for, and does not check it. Give the one you expect, so a preview's results are never taken for the default branch's.

A flag given an empty value, such as `--pr-head "$HEAD_SHA"` with the variable unset, is refused with exit 2 and never read as a check left off. After it passes, read anything else you need, such as the requesting run's `run_id` and `run_attempt`, from the statement itself. It needs `policy.permit.signing: sigstore` and `cosign` on the PATH. It never logs in and writes no result file.

| Flag | Default | Meaning |
|---|---|---|
| `--bundle` | The statement's name with `.sigstore.json` in place of `.json` | The signature bundle |
| `--output` | `op.<name>.out` next to the statement | The output folder to compare |
| `--permit` | | A PERMIT file the statement must name |
| `--pr` | | The pull request number the statement must be for |
| `--pr-head` | | The pull request head commit the statement must be for |
| `--default-branch` | `false` | The statement must be of a read for the default branch, and from this GitHub Actions run |

| Exit | When |
|---|---|
| `0` | Every check passed |
| `1` | The signature, the statement, the files, the PERMIT or the pull request does not match |
| `2` | A file or the folder cannot be read, or the config is not set up for Sigstore |

### `glassops env create`

Creates the ephemeral environment named under `environments` in `glassops.yaml`, from its Dev Hub target, for later steps to use. It logs in to the hub and runs the [guard](#the-guard) on it. The default pr pipeline runs it before `validate`.

For Salesforce it does not run `sf org create scratch`. It creates a `ScratchOrgInfo` record in the Dev Hub (a signup), polls until the record is `Active` for up to 15 minutes, and exchanges the record's auth code for a login. A signup refused for capacity or a transient error is retried up to three times. A signup that is still not active after 15 minutes is not retried, because it could still become active. The scratch definition file (`environments.<target>.definition`) supports the keys `edition`, `features`, `hasSampleData`, `language`, `country`, `description`, `release` and `sourceOrg`. Any other key, including `settings`, is an error, so an org is never created without something the file asks for. `orgName` is replaced by the environment name.

| Flag | Default | Meaning |
|---|---|---|
| `--target` | `ephemeral` | Environment name from the `environments` section |
| `--name` | `<prefix>-<repo>-<pr or branch>-<run>` | Environment name. The prefix is `environments.<target>.prefix`, default `glassops`. Outside CI the repo is the project directory and the run is a UTC timestamp |
| `--ttl-days` | `environments.<target>.ttl_days`, else `1` | Days the environment lives |
| `--shape` | `environments.<target>.shape` | Source org Id for an org shape. A `$VAR` is read from the environment |
| `--env-file` | `<dir>/.glassops/env/<target>/env.json` | Where to write `env.json` |

**How later steps use the org.** `env create` writes `env.json` and a login file. `env.json` records the environment name, Id, expiry and the path of the login file, and holds no secret. The login file holds an `sfdx-url` login, is readable only by the current user, and lives in the operating system's temporary directory. When each command runs in its own container, set `TMPDIR` to a mount they share. A folder inside the checkout works, such as one under `.glassops`. Up to v1.11.0-rc.1 it had to be outside the checkout, because `sf` then applied the checkout's `.forceignore` to the temporary source and could skip it. A later command that resolves a target named under `environments`, such as `validate --target ephemeral`, finds `env.json` and logs in with that file instead of the `$VAR` settings. With no `env.json`, the target falls back to its `targets` entry, and `--fallback-target` applies if that is not configured. Once `env.json` exists the target is configured, so a failed login to it stops `validate` with exit 2 and does not use the fallback. An `env.json` that records a failed create (`ready: false`) counts as not configured. On GitHub, `env create` also sets the step outputs `env_id`, `env_file` and `auth_file`.

**Dev Hub reserve.** When `environments.<target>.reserve` is set, `env create` reads the hub's limits once, after the login and the guard and before it creates anything. For Salesforce that is one `sf org list limits` call, which counts as one API request. It refuses, and creates nothing, when `DailyApiRequests` remaining is below the reserve, when `DailyScratchOrgs` or `ActiveScratchOrgs` has none left, or when the hub refuses the read because its daily API cap is spent. The refusal is the check `reserve`, with status `fail`, and the result facts `env.reserve.api_remaining`, `env.reserve.api_max`, `env.reserve.api_reserve`, `env.reserve.scratch_daily_remaining`, `env.reserve.scratch_daily_max`, `env.reserve.scratch_active_remaining` and `env.reserve.scratch_active_max`. They are counts only. A limits read that fails for another reason, or whose answer lacks one of the three figures, is an error and never a pass. Without `reserve`, `env create` makes no limits call.

`env create` refuses to run when `env.json` already exists, so run `env delete` first. If the create fails after the signup was requested, `env.json` is still written so `env delete` can remove the org.

Writes `.glassops/results/env-create.json` with the facts `env.file`, `env.id`, `env.record_id`, `env.name`, `env.auth_file` and `env.expires_at`, plus the provider's own.

| Exit | When |
|---|---|
| `0` | The environment is active |
| `1` | The Dev Hub reserve is reached (the `reserve` check failed), so nothing was created |
| `2` | `environments.<target>` is not configured, `env.json` already exists, the hub login or guard failed, the limits could not be read, or the signup failed or timed out |

### `glassops env delete`

Deletes the environment from its hub. It reads `env.json`, or finds the environment by `--name`. With neither, nothing is recorded to delete: the `delete` check is `skipped` and the command exits 0. Deleting an environment that is already gone passes. After a delete from `env.json`, it removes the login file and `env.json`, so later steps fall back to the config. The default pr pipeline runs it with `when: always`.

| Flag | Default | Meaning |
|---|---|---|
| `--target` | `ephemeral` | Environment name from the `environments` section |
| `--name` | the one `env create` made | Delete by name instead of from `env.json` |
| `--env-file` | `<dir>/.glassops/env/<target>/env.json` | `env.json` to read |

Writes `.glassops/results/env-delete.json`. Exit `0` when the environment is deleted, already gone, or nothing is recorded. Exit `2` when the config, the hub login or `env.json` (for another target or hub) is wrong, or the delete fails.

### `glassops env sweep`

Deletes every environment on the hub whose name starts with `<prefix>-` and that is older than `--max-age`, and lists what it deleted. It never matches the bare prefix. Run it on a schedule to remove environments that a cancelled run left behind.

| Flag | Default | Meaning |
|---|---|---|
| `--target` | `ephemeral` | Environment name from the `environments` section, which supplies the hub and the prefix |
| `--max-age` | `environments.<target>.ttl_days` as a duration | Delete environments older than this, such as `24h`. Must be above zero |

Writes `.glassops/results/env-sweep.json` with the facts `env.prefix`, `env.max_age`, `env.deleted` and `env.deleted_count`. Exit `0` when the sweep finished, `2` when the config, the hub login or a delete failed.

### `glassops test`

Logs in to the target, runs the guard, and runs the target's Apex tests with code coverage. It never deploys. It writes JUnit XML and checks the result against `test.coverage`.

| Flag | Default | Meaning |
|---|---|---|
| `--target` | | Target name from `glassops.yaml` (required) |
| `--level` | the first level of `test.level` for the target's tier, then of `test.level.default` | Test level, such as `RunLocalTests`. It must be on the tier's `test.level` list, and a level that is not exits 2 before any login. A tier with no list takes any level. The global `--test-level` picks one from the same list, `--level` wins when both are given, and `test` records `test.level_source` |
| `--tests` | | Comma separated tests to run, for a level that names them |
| `--wait` | the provider's | How long to wait for the run, such as `30m` |
| `--resume` | | Run Id of an earlier run to wait on again, instead of starting a new one |
| `--junit` | `<results-dir>/test.junit.xml` | JUnit XML file to write |

**Coverage.** Percentages are rounded down, so a rounded-up value never passes a minimum. Both settings are optional:

- `test.coverage.org_min` compares against the org-wide coverage that `sf` reports. That figure counts every class in the org, so it catches classes that no test touches.
- `test.coverage.class_min` compares each class that the test run reports. `test` sees per-class coverage only for the classes in that report, so a class that no test ran against can be missing from it. Set `org_min` as well to catch those.

If a minimum is set and its figure is not reported, that is a failure, never a pass. A run that does not finish within `--wait` fails and names the run Id, and `--resume` waits on it again.

**No tests found.** When `sf` reports that no Apex tests were found, `test` records the fact `test.none_found`. It fails when `org_min` or `class_min` is set, because coverage cannot be checked. When neither is set, the status is `empty`, the `tests` check is `skipped`, and it exits 0.

Writes `.glassops/results/test.json` and the JUnit file (listed as an artifact). Facts: `test.ran`, `test.setup_ran`, `test.methods_ran`, `test.failed`, `test.finished`, `test.run_id`, `test.org_coverage` (a whole percent, absent when unknown), `test.org_coverage_precise` (see below), `test.coverage.<Class>.percent` and `target.source`. `test.ran` counts every result sf reports, `@TestSetup` methods included. `test.setup_ran` counts the setup methods and `test.methods_ran` the rest, which are the test methods the JUnit file lists. `test.org_coverage_precise` is the org's coverage with one decimal, rounded down, such as `99.1`. `test` works it out from the covered and uncovered lines of every class and trigger in the org, because `sf` reports only a whole percent. It is absent when those lines cannot be read. The coverage checks use `test.org_coverage`.

| Exit | When |
|---|---|
| `0` | The tests passed and every set minimum is met, or no tests were found and no minimum is set |
| `1` | A test failed, the run did not finish, coverage is below a minimum or was not reported, or no tests ran while a minimum is set |
| `2` | The target could not be resolved, the test level is not on the tier's list, the login or guard failed, or the tests could not be run |

### `glassops run`

Runs the steps of one pipeline from `glassops.yaml`, in order, in one process. See [Run a pipeline](../guides/run-a-pipeline.md) for the default pipelines.

```bash
glassops run pr
glassops run deploy --dry-run
```

| Flag | Default | Meaning |
|---|---|---|
| `--dry-run` | `false` | Print the steps and the global flags each one gets. Runs nothing and removes nothing |

A step is a glassops command line such as `validate --target prod`, or a map with `step`, `when` and, for an `exec` step, `run` (with optional `target` and `login`) or `op`.

**When a step runs.** `when` decides what happens after an earlier step failed.

| `when` | The step runs |
|---|---|
| `success` (the default) | Only when no earlier step failed |
| `failure` | Only when an earlier step failed |
| `always` | Every time, including after a failure or a cancel |

A step has failed when its exit code is not 0. After a `plan` step that exits 0, `run` reads `.glassops/plan.json`. An empty plan skips every later step that is not `when: always`, with the reason "the plan is empty". The exception is an empty plan with the hint `plan.policy_only`, which `plan` sets when protected paths changed since the deployed tag and `policy.prior_policy` is on. `glassops run deploy` then runs `gate` and `deploy` and skips the rest, so a policy-only change can get a [policy PERMIT](permit-and-rules.md#policy-permit). `gate` recomputes the conditions, so the hint only decides whether to try. `run` passes `--test-level` to every step. A plan that cannot be read is an error (exit 2), and later `success` steps are skipped, so it is never read as an empty plan. A cancel (Ctrl+C or SIGTERM) stops the current step and skips the rest except `when: always` steps, which still run with up to 2 minutes each. A cancelled run exits at least 2.

**Exec steps.** A step named `exec` runs its `run` command with `sh -c` in the project directory. The command inherits the environment and gets `GLASSOPS_RESULTS_DIR`, the absolute path of the results directory. Its output goes straight to the run's output. A zero exit passes and any other exit is a fail (exit 1). A command that cannot start, is stopped by a signal or is cancelled is an error (exit 2). Each exec step writes `exec.<n>.json`, where `n` counts exec steps from 1, with one `command` check and the facts `exec.run`, `exec.index` and `exec.exit_code`.

**Exec steps with a target.** An exec step with `target` runs its command logged in to that target, so a project script can use the Salesforce CLI against the org without its own login. In order, the step:

1. On any tier but `ephemeral`, checks before any login that `.glassops/permit.json` allows this target, commit, plan and config, and binds the step's command. `gate` binds it with `--exec-command` followed by the step's `run` text exactly as written. It also checks that the working tree is the PERMIT's commit with no tracked file modified, so a script the command runs is the one the PERMIT was issued for. A pull request run has no PERMIT key, so it cannot run such a step against production. A tier `ephemeral` target needs only the guard.
2. Logs in, runs the [guard](#the-guard), and runs the command with the session's environment. For Salesforce that is `HOME` and `USERPROFILE` set to the session's private directory and `SF_TARGET_ORG` set to its login, so `sf data query --query ...` runs against the target. The token itself is never put in the environment, and `GLASSOPS_PERMIT_KEY` is removed from it. So are `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN`, because with [Sigstore signing](sigstore-signing.md) they let a job request the token that signs a PERMIT, so the command could otherwise sign its own.
3. Masks login material in the command's output, such as a session Id or an auth URL, one line at a time.
4. On Linux and macOS, runs the command in its own process group and kills the group when the command ends, so nothing it started keeps the login.
5. Revokes the session's access token at the target, so a copy the command made stops working, then removes the session's directory. For Salesforce it uses the OAuth revoke endpoint. That ends the access token only, so the login the session came from works for the next step. A revoke that fails is a warning, not a failure, because the command has already run and the token still expires on its own.

An exec step can also set `login` to one of the [named logins](config.md#targets) of its target, for a project that signs in to one org as more than one user. Step 2 then logs in with that login's `auth` instead of the target's own, and everything else is the same: the guard checks the target's own org Id, the PERMIT check and the output masking do not change, and the PERMIT binds the choice through the config hash.

The result `exec.<n>.json` also has the checks `permit`, `tree`, `guard` and `revoke`, and the facts `exec.target`, `exec.tier`, `exec.session`, `exec.permit_id` and `exec.token_revoked`. A step with `login` also has the fact `exec.login`, the login's name. It is absent for the default login, and never holds a user name, key, token or URL. A refusal is an error (exit 2) and runs nothing. A provider that cannot hand out a session, such as `exec`, refuses a step with a target.

**Operation steps.** An exec step with `op: <name>` runs an [operation](config.md#operations) declared under `operations` in `glassops.yaml`. [`glassops op`](#glassops-op) runs one the same way, outside a pipeline. The step takes `target`, `run` and `login` from the operation, so it cannot set them itself, and it runs through the same session path as an exec step with a target (login, guard, masking, process group, token revoke, session directory removed). Its permit check differs from a plain exec step:

1. Before any login, it reads `.glassops/permit.json` and requires an [operations PERMIT](permit-and-rules.md#operations-permit) made by [`gate --ops`](#glassops-gate) that lists this operation and the SHA-256 of its `run` text, for this target, commit, config and the operation's login, and not expired. The PERMIT is checked with `policy.operations.signing` when that is set, else `policy.permit.signing`, and its lifetime may not exceed `policy.operations.ttl`. It reads no plan, so a pipeline made only of operations needs no `plan` step and runs with no plan file.
2. It checks that the working tree is the PERMIT's commit with no tracked file modified, as a plain exec step does.
3. An operation on a target of tier `ephemeral` is refused, because `gate --ops` issues no PERMIT for that tier.
4. For a list `run`, it takes the param values from the PERMIT only, never from a flag or the environment. It rebuilds the argument list from the config and those values, checks that the PERMIT binds its digest, and checks that each `file` value at `HEAD`, and in the working tree, is the blob the PERMIT records. It then runs the program directly with that argument list and no shell, with the same session environment, masking, process group kill and revoke as any step with a target. A string `run` still runs with `sh -c`.
5. When [`tools.sf.plugins`](config.md#tools) lists plugins, each must be installed at its version, or the step refuses with a hint to run `glassops setup`. Any exec step with a target makes the same check.

A step is refused, as an error (exit 2) that runs nothing and logs in nowhere, when there is no PERMIT, the PERMIT is a deploy PERMIT, its signature, target, commit, config hash, operation name, login or command digest do not match, it has expired, or the tree check fails. An operation name that is not declared fails when the config loads. A plain exec step with `run` and `target` keeps its rules above and refuses an operations PERMIT by name. The result `exec.<n>.json` has the same checks and facts as an exec step with a target, plus the facts `exec.op` (the operation's name) and `exec.permit_kind` (`operations`). `exec.run` holds the operation's command for a string `run`. A list `run` has `exec.argv` (the argument list it ran) and `exec.argv_sha256` (the digest the PERMIT binds) instead, and an operation with params has `op.params`, the values from the PERMIT. A file param adds a `files` check. With `--dry-run` the step prints as `exec: operation <name>` with the command or the argument list template, the target and the login.

**Global flags.** Every glassops step receives this run's `--dir`, `--config`, `--results-dir` and `--ci`, so all steps read one project and write to one results directory.

**Stale results.** Before the first step, a real run removes `run.json` and every top-level `*.json` file in the results directory whose `schema` is `glassops.result/v1`. It does not recurse and keeps every other file, such as SARIF and JUnit files. This stops an earlier run from reading as evidence for this one. The count is the fact `run.stale_removed`. A removal failure exits 2 before any step runs.

**Exit code.** The worst exit code of all steps. Code 6, an agent left with no active version, ranks above all. Any other code that is not 0 or 1 ranks as 2.

Writes `.glassops/results/run.json` with the facts `run.pipeline`, `run.steps` (index, step, `when`, argv, result, exit code, duration, skip reason), `run.exit_code`, `run.empty_plan`, `run.cancelled` and `run.stale_removed`, and one check per step. A pipeline that is not in the config, or a step that does not parse, exits 2 before anything runs.

With `telemetry.otlp.endpoint` set, `run` sends the finished run to an OpenTelemetry collector as trace spans after it writes the record. A failed export only warns. See [OpenTelemetry export](pr-comment-and-telemetry.md#opentelemetry-export).

### `glassops op`

Runs one operation that [`gate --ops`](#glassops-gate) has already allowed, the same way an [operation step](#glassops-run) in a pipeline does, for a job that runs a single operation without a pipeline. It needs a provider that can hand a session to the operation, which today is Salesforce. With the exec provider it exits 2.

```bash
glassops gate --ops publish-site --param site=Portfolio
glassops op publish-site
```

It never gates. It refuses with exit 2, before reading anything else, when there is no PERMIT at `--permit`, which defaults to `<dir>/.glassops/permit.json`. Then it makes every check an operation step makes, in the same order and before any login: the operations PERMIT, the tree, any `file` param blob and the configured plugins. In a GitHub Actions run the PERMIT must have been made in the same run, see [`gate --ops`](#glassops-gate). The values of a list `run` come only from the PERMIT, so `op` has no `--param` flag. It runs the command with the session, masks the output, kills the process group and revokes the token.

Besides the global flags `--dir`, `--config`, `--results-dir` and `--ci`, it takes only `--permit`, the PERMIT file to read, such as one `gate --ops --permit` wrote earlier in the run. It writes `.glassops/results/op.<name>.json` with the same checks and facts as an operation step, including `op.params`.

| Exit | When |
|---|---|
| `0` | The command exited 0 |
| `1` | The command exited with any other code |
| `2` | There is no PERMIT, a check refused, or the command could not start, was stopped or was cancelled. For a read operation, also when the command exited 0 and its results statement could not be signed |
| `3` | A read operation only. The API reserve was reached, so the command did not start. The result file is still written |

A read operation needs a [read PERMIT](permit-and-rules.md#read-permit) made by [`gate --read`](#glassops-gate), and refuses an operations PERMIT by name. Before any login it checks the pull request again. Then it logs in as the inspector and as the read login, runs the guard on both (the read login [through its inspector](#the-guard)), repeats the read-only proof as the inspector and stops with exit 2 when it differs from the PERMIT's, for example when a listed Apex class changed since gate. It then reads the API reserve as the inspector. A data param file is copied to a private directory, and the command gets the copy. Its result holds the checks `read_only` and `reserve`. The inspector never runs the command.

A read operation also gets an output folder and a signed [results statement](permit-and-rules.md#results-statement). Before the command runs, `op` makes the empty folder `op.<name>.out` in the results directory, and stops with exit 2 when that folder, `op.<name>.results.json` or `op.<name>.results.sigstore.json` already exists, so nothing an earlier run left can pass for this run's. The command finds the folder in the variable `GLASSOPS_OP_OUTPUT`, or as `{output}` in a list `run`, such as `"{output}/results.json"`. When the command exits 0, `op` lists every file in the folder with its SHA-256 and size and signs the list with the read PERMIT's Sigstore identity. It writes `op.<name>.results.json` and its bundle `op.<name>.results.sigstore.json` in the results directory and adds the check `results` and the facts `op.results_sha256`, `op.results_files` and `op.results_bytes`. A command that exits with any other code gets no statement, and the check is `skipped`. When the folder cannot be listed or signing fails, the check is an error and `op` exits 2 although the command passed, and nothing vouches for the files. Whenever no statement is signed, no statement or bundle is left in the results directory. [`policy.permit.sign_wait`](sigstore-signing.md#waiting-for-the-log-to-come-back) applies to this signing too. The `op` step needs the OIDC request variables, as `gate --read` does, see [Read PERMITs](sigstore-signing.md#read-permits).

Before the command runs, a read operation under a PERMIT for the default branch checks that this job is in the run the PERMIT records and that the same event started it. One for a pull request also reads the `workflow_run` event that started the job, from the file `GITHUB_EVENT_PATH` names, because the statement records the attempt of the pull request's run. It stops with exit 2 and the check `results` when it cannot read the event, or when the event's run is not the one the PERMIT names. The action, the reusable workflows and the workflow [`glassops init`](#glassops-init) writes mount the event file read only into the container. A step that runs the image with its own `docker run` must do the same, with `-e GITHUB_EVENT_NAME -e GITHUB_EVENT_PATH -v "$GITHUB_EVENT_PATH:$GITHUB_EVENT_PATH:ro"`, as for `gate --read`.

### `glassops setup`

Installs each sf plugin under [`tools.sf.plugins`](config.md#tools) at its exact version, with `sf plugins install <name>@<version>`. A plugin already at that version is left as it is, so a second run installs nothing. It also runs as a pipeline step, written `setup`.

`setup` never logs in and holds no session. The install runs without `GLASSOPS_PERMIT_KEY`, `ACTIONS_ID_TOKEN_REQUEST_URL`, `ACTIONS_ID_TOKEN_REQUEST_TOKEN` and any variable the config names as a `$VAR`, because a plugin install runs code from a package registry. sf asks before it installs a plugin that is not digitally signed. `setup` answers yes only for an entry with `unsigned: true`, so an unsigned plugin without it fails to install. After installing, it reads the installed versions back.

It needs provider `salesforce`. With no plugins listed it passes with a skipped `plugins` check. It writes `.glassops/results/setup.json` with one `plugin.<name>` check each and the fact `setup.plugins` (the versions sf lists).

| Exit | When |
|---|---|
| `0` | Every listed plugin is installed at its version |
| `2` | The config does not load, the provider cannot install plugins, or a plugin could not be installed at its version |

### `glassops check`

Runs your own project scripts, such as lint or unit test commands, and records the outcome. It does not replace those tools.

Scripts come from `check.scripts` in `glassops.yaml`, a list of `name` and `run` entries. Each runs with `sh -c` in the project directory, in order, and every script runs even after an earlier one failed. A script's output goes to the log and never into the result.

| Flag | Default | Meaning |
|---|---|---|
| `--script` | | Run only the script with this name. An unknown name is an error |

Writes `.glassops/results/check.json` with one check per script named `script.<name>` and the facts `check.scripts`, `check.passed` and `check.failed`. With no scripts configured the status is `empty` and the exit code is 0.

| Exit | When |
|---|---|
| `0` | Every script exited 0, or none are configured |
| `1` | A script exited non-zero |
| `2` | `sh` could not start, or `--script` names no entry |

### `glassops analyze`

Runs the Salesforce Code Analyzer over the project and records how many violations it found. It runs only when `analyze.enabled: true` is set in `glassops.yaml`. Without that, it records a `skipped` check, the status `empty`, and exits 0.

The analyzer needs Java 11 or newer and the Code Analyzer plugin of the Salesforce CLI. The standard `glassops` image has neither, so run `analyze` in the separate `glassops-analyzer` image, which adds them. `glassops doctor` checks for Java and the plugin when `analyze.enabled` is true. Only the Salesforce provider is supported.

| Flag | Default | Meaning |
|---|---|---|
| `--rule-selector` | `analyze.rule_selector`, else `Recommended` | Rules to run |
| `--sarif` | `<results-dir>/analyze.sarif` | SARIF file to write |

The analyzer scans the project with the rules `--rule-selector` picks. [`analyze.config_file`](config.md#analyze) passes a Code Analyzer configuration file, and `analyze.target` limits the scan to the files, folders or globs it lists.

`analyze` does not decide what is too severe. It exits 0 whatever it found, so long as the analyzer ran. The `gate` rule `analyzer_max_severity` reads the counts and decides. It writes `.glassops/results/analyze.json` with the facts `analyze.rule_selector`, `analyze.total` and `analyze.sev1` to `analyze.sev5`, plus `analyze.config_file` and `analyze.target` when they are set. An engine that cannot start or fails while it runs, for example PMD with a custom ruleset it cannot find, does not make the Salesforce CLI fail. Code Analyzer reports it as a severity 1 violation named `UninstantiableEngineError` or `UnexpectedEngineError`, and the counts then cover only the engines that ran. `analyze` treats either one as an error and exits 2, with the engine and its message in the check. The counts stay in the result. The SARIF file and the analyzer's own JSON (`.glassops/analyze/code-analyzer.json`, beside the results directory) are listed as artifacts, and `report` merges the SARIF file into its output.

| Exit | When |
|---|---|
| `0` | The analyzer ran, or `analyze` is off |
| `2` | The analyzer could not run, an engine did not run, `analyze.config_file` is not a file, its output could not be read, or the provider is not Salesforce |

### The smart seed

A destructive change, such as a deleted field, cannot be validated on a fresh scratch org, because the component it deletes was never there. When `validate` runs against a scratch org and the change set has destructive members, it first deploys the base state they need. The base ref is the plan's `from` ref. `salesforce.ephemeral.seed` chooses how:

| Mode | What it deploys |
|---|---|
| `minimal` (the default) | Only the destructive members, from the base ref, plus the parent object of any child component (field, record type, validation rule and similar) whose parent is a custom object (`__c`, `__mdt` or `__e`) |
| `full` | The whole source at the base ref |
| `off` | Nothing. The destructive change is validated against the org as it is |

If a minimal seed fails because something else is missing (an error such as `Entity 'Widget__c' not found`), the seed falls back to the full seed, records `validate.seed.fallback: true` and raises a CI warning. A failed seed stops `validate` before it runs. The seed applies to scratch targets only. `validate` records `validate.seed.mode`, `validate.seed.fallback` and `validate.seed.members`.

---

## Authentication

Each target names its login under `auth`. There are three methods, and every secret value is a `$VAR` that names an environment variable. Values stay in your CI's secret store and never go in the file.

| Method | Fields | Notes |
|---|---|---|
| `jwt` | `username`, `client_id`, `key`, optional `instance_url` | `key` is a `$VAR` that holds the private key as PEM text. A value that is not PEM text is read as the path of a key file |
| `sfdx-url` | `url` | `url` is a `$VAR` that holds a `force://` auth URL |
| `access-token` | `token`, `instance_url` | `token` is a `$VAR` that holds an access token |

```yaml
targets:
  devhub:
    id: $SF_DEVHUB_ORG_ID
    tier: devhub
    auth: { method: jwt, username: $SF_USERNAME, client_id: $SF_CLIENT_ID, key: $SF_JWT_KEY }
  ephemeral:
    id: $SF_EPHEMERAL_ORG_ID
    tier: ephemeral
    auth: { method: sfdx-url, url: $SF_EPHEMERAL_AUTH_URL }
```

### Isolated Salesforce CLI state

Every command that talks to an org runs the Salesforce CLI with its own temporary home directory (`HOME` and `USERPROFILE`). It never reads or writes the Salesforce CLI logins you have on your machine. The temporary directory, and any key file written into it, is removed when the command ends, including when it is stopped with Ctrl+C or SIGTERM. Logins are retried only on network and server errors, never on a bad key, an unknown user or an expired token. Reading the result of a validate or a deploy with `sf project deploy report` is retried on the same errors, up to 5 tries over about 30 seconds. The validate or the deploy itself is never started again.

### The guard

Before any step does anything to a target, the guard compares the org the login reached with the target in the config. A mismatch exits 2.

- The Id is compared on its first 15 characters, case-sensitively, so a 15 and an 18 character form of one Id match.
- A target with no Id configured fails, because it cannot be checked.
- Tier `prod` and tier `devhub` need a production org.
- Tier `ephemeral` needs a scratch org.
- Every other tier checks the Id only.
- A [read-only login](config.md#targets) is guarded through its inspector. A least-privilege read login often cannot read the org's own record, so it is never asked to. The inspector logs in first and passes the full guard. Then the read login's org Id comes from its own login, its kind is the one the inspector reported, and the guard checks both as above. A read login on another org than its inspector is a mismatch. When the inspector fails, the read login does not log in.

### What is never logged

Results, step outputs, CI annotations and error messages never contain the org's company name, tokens, private keys, auth URLs or full usernames. Usernames are masked to their first character and domain, such as `u***@example.com`. Email-shaped text in a tool's error message is masked the same way.

### Validate is check-only

`validate` is check-only by construction. It only ever runs `sf project deploy validate`, never a deploy, and `--check-only=false` is refused. After the run it reads the full result with `sf project deploy report` and exits 2 if the target reports anything other than a check-only run. Keep a Dev Hub for managing scratch orgs, and validate against a scratch org or a sandbox.

---

## Global flags

| Flag | Default | Meaning |
|---|---|---|
| `--dir` | `.` | Project root |
| `--config` | `<dir>/glassops.yaml` | Config file |
| `--results-dir` | `<dir>/.glassops/results` | Where results are written |
| `--ci` | `auto` | CI system: `auto`, `github`, `bitbucket`, `gitlab` or `local`. See [Bitbucket and GitLab](../guides/other-ci.md) |
| `--test-level` | the tier's first level | Environment variable `GLASSOPS_TEST_LEVEL`. Picks a test level from the list [`salesforce.test_level`](config.md#salesforce) or `test.level` gives the target's tier, for this run only. A level not in the list exits 2 before any login. `glassops run` passes it to every step. `validate` records it as `validate.test_level_source` and `test` as `test.level_source`, each `default` or `argument`. `gate` binds it into the PERMIT, and `deploy` and `verify` use the PERMIT's level, so a `deploy --test-level` that differs from it exits 2. See [Test level](permit-and-rules.md#test-level) |

---

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Pass |
| `1` | A policy or check failed. The tool itself worked |
| `2` | A tool or infrastructure error stopped the command, or the command line was invalid |
| `3` | A read operation was not started because the API reserve was reached. A pipeline run ranks it as 2 |
| `6` | `deploy` switched an agent, the switch failed, and the earlier version could not be made active again. The agent may have no active version and a person must act. It outranks every other code |

A tool error is printed to stderr as `glassops: <message>` on one line. A line break inside the message is replaced, so output that a CI runner scans for commands cannot start a new line.

---

## Results

Every command writes `.glassops/results/<step>.json` in one envelope, described by [`schemas/result.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/result.json):

```json
{
  "schema": "glassops.result/v1",
  "step": "doctor",
  "status": "pass",
  "started": "2026-10-26T12:00:00Z",
  "ended": "2026-10-26T12:00:02Z",
  "provider": "salesforce",
  "checks": [{ "name": "tool.sf", "status": "pass", "detail": "2.162.7" }],
  "facts": { "tools.sf": "2.162.7" },
  "artifacts": [],
  "errors": []
}
```

`status` is one of `pass`, `fail`, `error`, `skipped` or `empty`.

On GitHub, each command also sets the step outputs `status` and `result` (the result file path), adds an error annotation for each failed check, and writes a table to the job summary.

---

## Configuration

`glassops.yaml` is optional. Every key, with an example, is in the [configuration reference](config.md). The schema is [`schemas/config.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/config.json).

---

## End-to-end check

The workflow [`cli-e2e.yml`](https://github.com/glassops-platform/glassops/blob/main/.github/workflows/cli-e2e.yml) creates a scratch org in a Dev Hub, runs `doctor --auth`, `plan` and `validate` against it, and deletes the org. It runs on demand and on pushes to `main`, and it skips with a notice when the Salesforce secrets are not set. The scripts are in [`scripts/e2e`](https://github.com/glassops-platform/glassops/tree/main/scripts/e2e).

---

## Install

Every release is on the [releases page](https://github.com/glassops-platform/glassops/releases). [Releases, images and licenses](releases-and-licenses.md#what-is-in-which-release) says which release first has each command and feature.

| Route | What you get | What you need |
|---|---|---|
| Published image `ghcr.io/glassops-platform/glassops:v1`, or `1.10.0` for a fixed release | The release binary with Node 26, the Salesforce CLI and `sfdx-git-delta` | Docker |
| `go build -o glassops ./cmd/glassops` | The current binary | Go 1.27.5 or later, and the host tools below |
| `docker build -t glassops .` | The current binary in an image with the tools, plus `cosign` and `opa` | Docker. Add `docker build -f Dockerfile.analyzer -t glassops-analyzer .` for `analyze` |

A built Linux binary also runs inside the published image. Mount it over the image's own:

```bash
docker run --rm -v "$PWD:/work" -w /work -v "$PWD/glassops:/usr/local/bin/glassops"   ghcr.io/glassops-platform/glassops:1.10.0 doctor
```

**Host prerequisites for `go build`.** `git` always. For a Salesforce project also the Salesforce CLI `sf` and its `sfdx-git-delta` plugin:

```bash
sf plugins install sfdx-git-delta
```

Provider `exec` needs only `git` and `sh`. `./glassops doctor` checks the tools and says which one is missing. Release tags, image tags, the license scan and the third party notices are described in [Releases, images and licenses](releases-and-licenses.md).
