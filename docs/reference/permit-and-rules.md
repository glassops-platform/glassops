# PERMIT and Rules

A PERMIT is a signed file that records one decision: whether one plan may be deployed to one target. `glassops gate` makes the decision and writes the PERMIT. `glassops deploy` and `glassops permit verify` refuse to go on unless the PERMIT is genuine, still valid and about the thing being deployed. This page describes the PERMIT, the rules that feed it, and the evidence `gate` reads. The commands are in the [CLI reference](cli.md).

---

## What a PERMIT is

The PERMIT is JSON in `.glassops/permit.json`, with the schema name `glassops.permit/v1`. It holds:

| Field | Meaning |
|---|---|
| `id` | A random identifier, in hex |
| `kind` | Optional. Absent means a deploy PERMIT, as every PERMIT before v1.3 was. `operations` means an [operations PERMIT](#operations-permit), made by `gate --ops`, which can never authorize a deploy. `read` means a [read PERMIT](#read-permit), made by `gate --read`, which can authorize a read operation and nothing else. `policy` means a [policy PERMIT](#policy-permit), which can authorize only a move of the deployed tag. A reader older than v1.3 refuses a PERMIT that carries it |
| `allow` | `true` or `false`. A deny is recorded as a PERMIT too |
| `issued_at`, `expires_at` | When it was made and when it stops being valid. The lifetime is `policy.permit_ttl`, or less when the target's tier has deploy windows: the PERMIT then expires when the window that held the gate's clock closes, or when a blackout that covers the tier next begins |
| `target` | The target `name`, `tier`, `id` and `kind`. The Id and kind are what the login reported, unless `--no-connect` was used. Then `kind` is the kind the config requires, from the tier or `targets.<name>.kind`, and `kind_source` is `declared`. `kind_source` is absent when the guard observed the kind or the kind is `unknown`. A reader older than the release that added it refuses a PERMIT that carries it |
| `commit` | The commit the CI reported |
| `plan_sha256` | The hash of the plan files |
| `config_sha256` | The hash of `glassops.yaml` |
| `change_set_sha256` | The hash of `plan_sha256` and the change set fields that say how the plan files are used: `provider`, `dir`, `manifest`, the `destructive` list in order, `empty` and `full`, and `agents` when the plan releases any |
| `deploy_command_sha256` | Provider exec only, when `gate` ran with `--deploy-command`. The SHA-256 of the command as a JSON array of strings. The command text is never stored |
| `exec_commands_sha256` | Only when `gate` ran with `--exec-command` or `--ops`. The sorted SHA-256 of each exec step command that may run logged in to the target. A run text is hashed as a one element JSON array of strings. An operation whose `run` is a list is hashed as `argv:v1`, a newline, then the argument list its values make as a JSON array, so the two kinds of digest can never be equal. The text is never stored |
| `operations` | Only for an operations PERMIT. The sorted names of the operations it was issued for. It is evidence, and the signature covers it. The command hashes above are what bind |
| `operation_params` | Only for an operations PERMIT whose operations take [params](config.md#operation-params). For each operation, the value `gate` bound for each param: `{"publish-site": {"site": "Portfolio"}}`. A `file` param records `{"value": "scripts/apex/x.apex", "blob": "<sha>"}`, the file's git blob at the commit. The run takes its values from here and nowhere else. A `data` param records `{"value": "artifacts/reads.json", "sha256": "<hash of the file's bytes>"}`, and a command that has one is hashed as `argv:v2`, which adds the hash of each data file. A reader older than v1.4 refuses a PERMIT that carries it |
| `login` | Only for an operations PERMIT whose operations run as a [named login](config.md#targets). The login's name, which `gate --ops` logged in as. An operation runs under the PERMIT only when it runs as this login. Absent for the target's default login. A reader older than v1.6.0-rc.3 refuses a PERMIT that carries it |
| `default_branch` | Only for a read PERMIT made [for the default branch](#a-read-for-the-default-branch), in place of `pull_request`. The branch `name` and the `event` that started the run. `run` is then always set. A reader older than v1.11 refuses a PERMIT that carries it |
| `run` | Only for an operations PERMIT, or a read PERMIT for the default branch, made on GitHub Actions. The `ci`, `repository` and `id` of the run it was made in. `op` refuses the PERMIT in any other run. Re-running a failed job of the same run still works |
| `pull_request` | Only for a read PERMIT. The pull request `number`, its `head_sha`, whether it is from a `fork`, the fork `label` found, and the `run_id` of the workflow run that started the trusted job. See [Read PERMIT](#read-permit) |
| `read_only` | Only for a read PERMIT. The proof for the one login: `login`, `writable_objects`, `system_permissions` and `code`, the Apex classes and pages it can run with the SHA-256 of each body |
| `reserve` | Only for a read PERMIT on a target or login with a reserve. The daily API requests `remaining`, the `max`, and the `floor` that had to stay left |
| `test_level` | The test level this PERMIT is for, for a deploy PERMIT of a Salesforce target. It is the level `gate` resolved for the tier, either the first level of the tier's list or the one `--test-level` picked. `deploy` and `verify` use it, see [Test level](#test-level). |
| `validation` | Optional. The deploy Id of a passed check-only validation, its test level and `passed` |
| `validate_result` | Optional. Present whenever `gate` read `results/validate.json` in this run, whatever it said. It holds the validate `deploy_id`, its `status` as written, its `test_level`, the `target` name in the result, its `plan_sha256`, and `matches`, which is true when that target and plan are this PERMIT's target and plan. It holds no token, user name or URL. It is signed with the rest of the PERMIT. A `gate` older than v1.3 never writes it, and a reader older than v1.3 refuses a PERMIT that carries it |
| `agents` | Optional. The agents the plan releases as a new version, copied from the plan: `bot`, `target`, `from_version`, `to_version`, `release`, `user_sha256`, `dir` and `tests`. `deploy` switches only these. The change set hash covers them too. `user_sha256` is a plain SHA-256 of the agent user's username, so it confirms a guessed username. A reader older than v1.7 refuses a PERMIT that carries it. See [Release an agent as a new version](../guides/release-an-agent.md) |
| `provenance` | Optional. What `gate` found of coding agents in the change, for a deploy or policy PERMIT with [`policy.agents.evidence`](config.md#policyagents) on. A reader older than v1.10 refuses a PERMIT that carries it. See [Agent provenance](#agent-provenance) |
| `separation_of_duties` | How the separation of duties rule was met. See below |
| `checks` | Every rule result, each with its rule name, outcome and detail, and `decision` when [`policy.decisions`](config.md#policydecisions) names one for the rule. A reader older than v1.10 refuses a PERMIT that carries a `decision` |
| `signature` | The algorithm, the key id and the signature value |

A PERMIT binds to a specific target, commit, plan, change set and config. Change any of them after `gate` ran and the PERMIT no longer matches. A PERMIT with no `change_set_sha256` was written by an older `gate` and is refused with a message saying so. Run `gate` again.

---

## The signing key

By default the PERMIT is signed with HMAC-SHA256, as described here. On GitHub Actions you can sign keyless with Sigstore instead, which needs no key. See [Sigstore signing](sigstore-signing.md). The rest of this section is about the HMAC key.

The key comes from the environment variable `GLASSOPS_PERMIT_KEY`, which holds base64 text that decodes to at least 32 bytes with at least 8 different byte values. Standard base64 is accepted with or without padding. A shorter key, or a placeholder such as one character repeated, is refused, and the error never contains the key. One way to make a key:

```bash
openssl rand -base64 48
```

The `key_id` in the signature is the first eight hex characters of the SHA-256 of the key. It names the key without revealing it. `permit verify` and `deploy` refuse a PERMIT whose `key_id` differs from their own key's, with the message that it was signed with a different key.

The signature covers the whole PERMIT, with the signature value left out: keys sorted, no extra whitespace, times in UTC. The signature value must be standard padded base64, exactly as `gate` writes it. A PERMIT file with a field the format does not know, or with trailing data, is refused as unreadable, because such a field would not be covered by the signature.

**The key must never be available to pull request jobs.** Anyone who can run a job with the key can sign an allow. Put it in a protected CI environment that only the deploy job uses. `glassops doctor` fails, and exits 1, when `GLASSOPS_PERMIT_KEY` is set on a `pull_request` or `pull_request_target` run. See [Deploy with GitHub](../guides/deploy-with-github.md).

---

## What `gate` does

`gate` always writes a signed PERMIT, including when policy denies the deploy. The deny is part of the record. Before it does anything else, it deletes any PERMIT already at the output path, so a stale allow can never stand in for the current run.

Two things stop it before a PERMIT is written, and both exit 2: `GLASSOPS_PERMIT_KEY` is missing or unusable, and the plan file or the target cannot be found. Everything after that still produces a signed PERMIT.

The checks in the PERMIT come in this order: the `guard` check, the `validation.bound` check, the rule results, the `agents.*` checks when the target has agents or the plan releases any, then any `evidence.*` failures. The `agents.*` checks run on every tier, `ephemeral` included, and are listed in [Release an agent as a new version](../guides/release-an-agent.md#what-validate-and-gate-check). The guard is the org Id and tier check described in the [CLI reference](cli.md#the-guard). With `--no-connect` it does not run, the PERMIT records the configured Id and the kind the tier requires, and the `guard` check is `skipped`.

`gate` also writes the facts it evaluated to `.glassops/facts.json`.

### Fail closed

Missing evidence is never a pass.

- A rule that needs a fact that is not there fails, or says so in its detail.
- A tool or infrastructure problem while gathering evidence adds a failing `evidence.<name>` check. The PERMIT denies, is still signed and written, and `gate` exits 2 instead of 1. Examples: the guard refusing the target, a GitHub API call that fails, a result file that exists but cannot be read, a missing commit or plan hash, and plan files that no longer match the plan hash.
- `evidence.policy` is added when `gate` cannot read the git history that `policy.protected_paths` or `policy.prior_policy` needs: a shallow clone, a missing tag commit, a git error, a config at the deployed tag that does not parse when `policy.prior_policy` does not apply, or, on GitHub, a remote that has the deployed tag when the checkout does not. It is added only when `policy.protected_paths` is set or `policy.prior_policy` is `true`, except that on GitHub a remote that has the deployed tag when the checkout does not always adds it. Without either, `gate` adds a `policy.history` check with status `skipped`, and the deploy is not denied for that. In both cases the `change.policy_*` facts are not set. See [`glassops gate`](cli.md#glassops-gate).
- `evidence.policy.prior` is added when `policy.prior_policy` applies and the policy at the deployed tag cannot be read or prepared, and when the change moves the config file and the tag holds no config `gate` can find. A config at the tag that does not parse gives this failure, not `evidence.policy`, when `policy.prior_policy` is `true` in the current config or in the config at the tag, or when that config is not readable YAML. See [Policy at the deployed tag](#policy-at-the-deployed-tag).
- A rule set with no rules is a defect, never a pass. So is a rule source that returns no results.
- Optional [Rego rules](rego-rules.md) run after the built-in rules and can only add denials. If `opa` or a policy file cannot be used, the PERMIT denies and `gate` exits 2.
- Only the outcomes `pass`, `skipped`, `waived_by_config` and `satisfied_by_approval` allow. Any other outcome denies, including a misspelled or empty one.
- `gate` owns the facts under `change.`, `ci.`, `target.` and `gate.`. The change set file and earlier result files can never set them. From the earlier results in the results directory, `gate` reads only facts under `validate.`, `plan.`, `analyze.`, `test.`, `check.` and the provider's own prefix, such as `salesforce.`. `change.destructive_count` is the larger of the provider's count and the number of destructive manifests.

### The ephemeral automatic PERMIT

A target of tier `ephemeral` whose login the guard accepted as a scratch org gets an automatic PERMIT. Only the org Id guard applies. The rules are not run, no GitHub API call is made, and the PERMIT carries an `ephemeral` check and a `not_applicable` separation of duties record. The tier decides, not the kind of org. A target of any other tier, such as `drill` or `uat`, gets every rule of its tier, the blackout cap on its expiry and the GitHub evidence, even when its org is a scratch org. The org kind is still recorded in the PERMIT's `target.kind` and in the `target.kind` fact. A target that names no tier but is listed under `environments` counts as tier `ephemeral`. The guard refuses a tier `ephemeral` target that is not a scratch org. The automatic PERMIT is issued only when the guard really ran and passed, so `--no-connect` on an ephemeral target runs the full rule set instead. The result fact `gate.ephemeral` says which happened.

---

## What `permit verify` and `deploy` check

Both use the same verification, in this order. The first failure is the one reported.

`permit verify`, before the PERMIT checks:

1. The key. A missing or unusable key is an error (exit 2) before anything else is read.
2. The config, the target, the change set and the commit. A problem reading any of them is an error (exit 2).
3. The PERMIT file. A missing file is an error (exit 2). A file that is not a readable PERMIT is a failure (exit 1).
4. The plan files. If the files under `.glassops/plan/` no longer hash to the change set's `plan_sha256`, the plan was edited after `plan` and the check fails (exit 1).

`deploy`, before the PERMIT checks, reads the target, the change set, the config hash and the commit, then checks the plan files the same way. In `deploy` every refusal is exit 2, because nothing may touch the target. The login comes after verification.

The PERMIT checks, shared by both. Before all of them, a PERMIT whose `kind` is `operations` is refused by name, so `deploy` stops with a message that says it is an operations PERMIT, before any login. A `kind` that is not `deploy` or `operations` is refused too. `permit verify` prints the kind, as the check and the fact `permit.kind`.

1. It is signed and has a `change_set_sha256`.
2. The signature: the algorithm is `HMAC-SHA256`, the key id matches, and the value verifies. With [Sigstore signing](sigstore-signing.md) the algorithm is `sigstore-bundle` and `cosign` checks the certificate identity, the issuer and the repository instead of a key id.
3. The schema is `glassops.permit/v1`.
4. `allow` is true.
5. It has not expired.
6. Its lifetime is sound: `issued_at` is set and not more than 5 minutes ahead of this clock, `expires_at` is after `issued_at`, and the lifetime is no longer than `policy.permit_ttl`.
7. The target name matches.
8. The target Id matches. Ids compare on their canonical form, so a 15 and an 18 character form of one Id are equal.
9. The commit matches.
10. The plan hash matches.
11. The config hash matches.
12. The change set hash matches.
13. For `deploy -- <command>` or `permit verify --deploy-command <command>` with provider exec, the PERMIT binds that exact command. A PERMIT with no `deploy_command_sha256`, or a different one, is refused.
14. For a pipeline exec step with a `target` on any tier but `ephemeral`, the PERMIT lists that step's command in `exec_commands_sha256`. A PERMIT that does not is refused, and the step logs in to nothing.

Checking the signature first means a forged or damaged PERMIT is rejected before any of its contents are trusted. `deploy` additionally compares the PERMIT against the deployed commit, which is the CI's commit, or `git rev-parse HEAD` when the CI reports none.

After the PERMIT verifies and before it logs in, `deploy` checks the working tree. `git rev-parse HEAD` must be the PERMIT's commit, and `git status --porcelain --untracked-files=no` must be empty, so no tracked file is modified or staged. Untracked files, such as `.glassops` itself, are not looked at. The refusal is exit 2 and names the commit and up to 10 modified paths, never file contents. When git is missing or the directory is not a repository, `deploy` refuses too.

`deploy --resume <job>` is accepted only when `.glassops/results/deploy.json` names that job, the same PERMIT Id and target, and records `deploy.timed_out` as true. Anything else is exit 2.

---

## Policy at the deployed tag

By default a change is judged only by the policy it carries, so a pull request can loosen a rule and pass under the loosened rule. With [`policy.prior_policy`](config.md#policyprior_policy) set to `true`, `gate` also judges the deploy by the policy that the target's deployed tag holds.

### When it runs

Only for a deploy PERMIT on a target that is not ephemeral, when `change.policy_touched` is `true`, the target has a `glassops/deployed/<target>` tag, and `policy.prior_policy` is `true` in the current config or in the config at the tag. Operations PERMITs and read PERMITs never run it. Every deploy PERMIT on a target that is not ephemeral records the fact `gate.prior_policy`, see [the facts](rego-rules.md#the-prior-policy-facts).

### What is read at the tag

`gate` reads the SHA the tag points at once, and reads only these files at that SHA:

- the config file, at the same repository path. When the change moved the config file to another path, `gate` reads `glassops.yaml` in the project dir at the tag instead. When the tag holds neither, `gate` cannot tell which policy the last deploy ran under, and denies with `evidence.policy.prior` whatever `policy.prior_policy` says. Keep the config file at its path, or have an admin move the tag.
- every `policy.rego.files` entry named by the config at the tag. They are written to a fresh temporary directory with the same layout and evaluated there.

Nothing else is read from the tag.

### The prior view

The prior view is the tag's whole `policy` block plus two fields from outside it, `analyze.max_severity` and `test.coverage.org_min`, because `analyzer_max_severity` and `coverage_min` read them. Targets, tools, pipelines and operations come from the change only.

### How results are named

The prior policy runs every built-in rule and every Rego file over the same facts as the current policy, and runs `validate_passed` too. Each denying result becomes a check named `prior.<rule>`, and a Rego result becomes `prior.rego.<name>`. All results that do not deny fold into one check `policy.prior`. It names the short tag SHA, the start of the config's sha256, the Rego digest when Rego ran and how many rules ran. It also notes when the tag's commit is not an ancestor of the deploy commit, which is not an error. Any prior denial denies the PERMIT. Rego can still only add denials.

### Labels and expiry

`gate` reads label approvals for the union of the approval labels that the current config and the config at the tag name. Renaming the label does not fail the old policy only because its label was never read. The PERMIT expiry cap is the earliest of both configs' PERMIT TTLs, window ends and next blackouts.

### Failures

| Case | Result |
|---|---|
| History needed and unreadable: a shallow clone, a missing tag commit or a git error | `evidence.policy`, deny, exit 2. `gate.prior_policy` is `unavailable` when `policy.prior_policy` is on in the current config |
| On GitHub, the remote has the deployed tag and the checkout does not | `evidence.policy`, deny, exit 2, whatever the config sets |
| The change moves the config file, and the tag holds neither the new path nor `glassops.yaml` | `evidence.policy.prior`, deny, exit 2, whatever `policy.prior_policy` says |
| History not needed (neither `policy.protected_paths` nor `policy.prior_policy`) and unreadable | The `policy.history` check with status `skipped`, as before |
| A Rego path at the tag that is absolute or leaves the project dir, a Rego file missing at the tag, two Rego files that differ only in case, or a config at the tag that does not parse while `policy.prior_policy` is `true` in either config or the config is not readable YAML | `evidence.policy.prior`, deny, exit 2, `gate.prior_policy` is `unavailable` |
| A config at the tag that does not parse, with `policy.prior_policy` off in the current config and not set in that config | `evidence.policy` with `policy.protected_paths` set, otherwise the `policy.history` check with status `skipped`. `gate.prior_policy` is `off` |
| The evaluator fails, for example `opa` is missing | Deny, `gate` exits 2 |
| The tag is an annotated tag | Works. `gate` reads the commit it points at |
| The tag's commit is not an ancestor of the deploy commit | Not an error. It is noted in `policy.prior` |
| The tag moves during the run | Changes nothing, because the SHA is read once |

### Loosening a rule on purpose

With `policy.prior_policy` on, a looser rule takes one deploy of its own, and `gate` has no override for it.

1. Merge the change that loosens the rule, for example a lower `coverage_min`, a removed blackout or a wider allowlist. The change is judged by its own policy and by the policy at the tag, so it must also pass the old rule. A change that only loosens a rule usually passes, because it holds nothing the old rule denies. When the change touches policy files and no metadata, `gate` issues a [policy PERMIT](#policy-permit), and `deploy` with it moves the tag to the commit. A change that carries metadata too gets a deploy PERMIT, and the tag moves when that deploy succeeds. For example, `coverage_min` is skipped when the change set has no Apex class.
2. From the next deploy on, the policy at the tag is the looser one, and it applies.

Turning `policy.prior_policy` off works the same way. The change that sets it to `false` is judged once by the policy at the tag, and the next deploy runs with it off. When the config at the tag has it on, a policy-only change that turns it off still gets a policy PERMIT and moves the tag, so the next deploy runs with it off.

Without `policy.prior_policy`, in the current config and at the tag, nothing changes. A change set that is empty ends with status `empty` before the tag moves, so a commit that changes only the policy does not move it. The tag matters only when the prior policy is read, so there is nothing to gain from moving it.

A caller that filters its push trigger by path must include the policy paths, which are the config file, the Rego files and `policy.protected_paths`. Otherwise a commit that changes only policy starts no run and the tag does not move.

Every deploy PERMIT that runs the policy at the tag records `gate.prior_policy` as `evaluated`, the tag's commit in `gate.prior_policy_commit`, the hash of the tag's config in `gate.prior_policy_config_sha256`, and the check `policy.prior` or the denials `prior.<rule>`. A loosening needs no extra approval from GlassOps. The approvals your policy already asks for, such as a protected environment, still apply.

### Going back to an older release

An older GlassOps refuses a config with a setting it does not know, such as `policy.decisions` or `policy.agents` before v1.10. With `policy.prior_policy` on it also reads the config at the deployed tag, so it denies every deploy with `evidence.policy.prior` while that config still has the setting. Turning `policy.prior_policy` off in the same change does not help, because the config at the tag has it on. Go back with two changes:

1. Stay on the newer release and merge a change that only removes the setting. It gets a [policy PERMIT](#policy-permit), and `deploy` moves the tag.
2. When the tag has moved, merge the change that pins the older release.

With `policy.protected_paths` set and `policy.prior_policy` off, the older release denies too, with `evidence.policy`. There is no policy PERMIT then, so the tag moves only when the first change also deploys metadata. When neither config sets either key, one change can remove the setting and pin the older release.

### The tag is a trust root

With `policy.prior_policy` on, the tag chooses which policy judges the next deploy. Moving the tag to another commit changes that policy without a deploy. Deleting it makes the next deploy a first deploy: `plan` plans the whole source, `gate.prior_policy` is `none`, and no earlier policy is evaluated. A Rego rule can deny a production deploy when `gate.prior_policy` is `none` if you never expect another first deploy there. Only the deploy job may write `glassops/deployed/*`. Use a GitHub tag ruleset that restricts both updates and deletions to enforce it. In a repository owned by a personal account, the ruleset cannot exempt the job's `GITHUB_TOKEN`, so the deploy job must push the tag with a deploy key or a GitHub App token. The reusable `glassops-deploy.yml` pushes it with the deploy key in the secret `GLASSOPS_TAG_PUSH_KEY`, see [the credential contract](../guides/deploy-with-github.md#the-credential-contract).

---

## Operations PERMIT

Some production commands are not a deploy and have no plan: a heartbeat query, a cache refresh, a failure event written after a smoke test. `glassops gate --ops <name>[,<name>]` issues a PERMIT of kind `operations` for them. The operations are declared under `operations` in `glassops.yaml`, see [Operations](config.md#operations). The config is bound by `config_sha256`, so the commands are part of what was reviewed.

An operations PERMIT differs from a deploy PERMIT in these ways:

| | Deploy PERMIT | Operations PERMIT |
|---|---|---|
| `kind` | absent | `operations` |
| `plan_sha256`, `change_set_sha256` | the plan and change set hashes | empty |
| `exec_commands_sha256` | the commands named with `--exec-command`, if any | the SHA-256 of each named operation's `run` text, or of the argument list a list `run` makes with its values |
| `operations` | absent | the operation names |
| `operation_params` | absent | the value of each param, and the blob of each `file` param |
| `login` | absent | the operations' named login, absent for the default login |
| `run` | absent | on GitHub Actions, the run it was made in: `ci` (`github`), `repository` and `id` (`GITHUB_RUN_ID`). Absent anywhere else |
| `ops_permits` | the operations PERMITs given with `gate --ops-permit`: each one's `id`, `operations` and `sha256`, the SHA-256 of the bytes its signature covers | absent |
| Lifetime | `policy.permit_ttl` | `policy.operations.ttl`, default 15 minutes |
| Signing | `policy.permit.signing`, `identity`, `issuer` | `policy.operations.signing`, `identity` and `issuer` where set, else the `policy.permit` values. The repository is shared |
| Run from | any ref | the default branch only |
| Approval | separation of duties, as configured | a `schedule_ok` operation is approved by the reviewed config. Any other operation needs the approval a deploy needs |

What `gate --ops` checks, in the PERMIT's `checks`:

- `guard`: the org Id and tier guard on the operations' one target, logged in as the operations' one login, the login `op` runs them as. That is the named login the operations' `login` names, and the target's default login when they name none. A named login's check detail starts with `login <name>:`. A read-only login is guarded [through its inspector](cli.md#the-guard), and the inspector's own guard is the check `guard.inspector`. The PERMIT holds no read-only proof and no reserve reading for it, because only a [read PERMIT](#read-permit) does. Before v1.6.0-rc.3 the guard logged in with the default login.
- `default_branch`: the run's ref is the repository's default branch. See [`glassops gate`](cli.md#glassops-gate) for where the default branch comes from. A pull request, a tag or any other branch is denied, so a branch cannot add an operation and run it.
- `tree`: git `HEAD` is the run's commit and no tracked file is modified, the check `deploy` makes. The script a command runs is then the reviewed one.
- `config_commit`: `glassops.yaml` is committed. The commit that last changed it is recorded.
- `blackout`, unless `policy.operations.blackout` is `false`. `window`, only when `policy.operations.window` is `true`. Each is recorded as skipped, with the reason, when it does not apply. The PERMIT also expires at a blackout start, and at a window end when the window rule applies, when either is before `policy.operations.ttl`.
- `separation_of_duties`: for operations that are all `schedule_ok`, a pass whose mechanism is `config_commit`. The PERMIT's `separation_of_duties` block has `mode` `reviewed_config` and the mechanism `config_commit:<sha>`. On GitHub, a run that is not a `schedule` run also reads who approved it in a protected environment, the same read a deploy makes, which needs `actions: read`. When an approved review is found, in the environment `approval.environment` names when it is set, its login goes into the block as `approver` and the check's detail says so. It is evidence only and never required, so the reviewed config is still the approval. A read that fails warns and never denies. Otherwise the configured rule applies, as it does to a deploy.
- `plan_not_empty`, `coverage_min`, `destructive_needs_label`, `analyzer_max_severity` and `validate_passed` are skipped with the detail `operations PERMIT, no plan`.
- `command.<operation>`: one pass per operation whose `run` is a list, whose detail is the exact argument list and the values, such as `runs ["sf","community","publish","--name","Portfolio","--json"] as an argument list, with no shell, with site="Portfolio"`.

An operations PERMIT can never authorize a deploy. `deploy`, and an exec step that carries its own `run`, refuse it by name before any login. A deploy PERMIT cannot authorize an operation either. The `permit verify` command checks an operations PERMIT without a plan. It checks the signature, expiry, a lifetime of at most `policy.operations.ttl`, the target, the commit and the config hash, and that each operation the PERMIT lists is still declared on this target with the command the PERMIT binds and the login the PERMIT records. Because the commands are bound by hash, a PERMIT for one operation does not serve another operation with a different command, and an edited `run` no longer matches.

An operation step and `glassops op` check the run before any login. A PERMIT that records a run is refused in another run and outside a GitHub Actions run, and a PERMIT that records none is refused inside one. The attempt is not part of the run, so a re-run of a failed job uses the PERMIT its run already holds. `permit verify` checks the run too when it runs in a GitHub Actions run, and outside one it reports the run as the `permit.run` fact without checking it. A deploy gate given `--ops-permit` checks each operations PERMIT the same way an operation step would, at the deploy's commit and config. Outside a GitHub Actions run it does not check the run, and says so in the check's detail. It refuses one that expires before the deploy PERMIT, and lists it in `ops_permits` before it signs. A run that could not sign one never reaches the deploy. `ops_permits` is evidence of which operations PERMITs stood behind the deploy. An operation step does not require that its PERMIT is one a deploy PERMIT listed. See [Sign every PERMIT before production changes](../guides/deploy-with-github.md#sign-every-permit-before-production-changes).

A PERMIT with a `kind` field cannot be read by a `glassops` older than v1.3, which refuses fields it does not know. A PERMIT with `run` or `ops_permits` cannot be read by one older than v1.6.0-rc.5. Update the verifying side first.

### Param values

An operation whose `run` is a list can take [params](config.md#operation-params). The values are bound at gate: `gate --ops publish-site --param site=Portfolio` checks each value against its limits before any rule runs, records it in `operation_params`, and binds the digest of the argument list the values make. A bad or missing value stops `gate` with exit 2 and no PERMIT. A `file` value must be tracked in git at the commit and unchanged in the working tree, and the PERMIT records its blob.

The operation step and `glassops op` read the values from the PERMIT only. They rebuild the argument list from the config and those values, check that its digest is bound, check each `file` blob at `HEAD` and in the working tree, and run the program with no shell. A value edited in the PERMIT file fails the signature. A value that no longer fits its limits, or a changed template, no longer gives the bound digest. A new value needs a new gate. The PR comment from [`report`](pr-comment-and-telemetry.md#pull-request-comment) and the `permit verify` output show the values, so whoever approves sees the exact command.

An HMAC key held by a scheduled job is a bigger exposure than one held by a deploy job behind an environment approval. Sigstore keyless signing ties the signature to the workflow's identity, so a PERMIT made by a fork or another workflow fails verification. Set `policy.operations.signing: sigstore` to require it for operations, see [Sigstore signing](sigstore-signing.md). With it set, an HMAC PERMIT is refused on its algorithm. When the scheduled job is a different workflow from the deploy, also set `policy.operations.identity` to that workflow, see [`policy.operations`](config.md#policyoperations).

Rego rules see `permit.kind` in the facts, `deploy` or `operations`, `ops.login` when the operations run as a named login, and one `permit.params.<operation>.<param>` fact per bound value, so a team can write rules of its own for operations and their values.

---

## Policy PERMIT

With `policy.prior_policy` on, a change that touches policy files and no metadata would otherwise never move `glassops/deployed/<target>`: its plan is empty, so `plan_not_empty` fails it and `deploy` ends as `empty` before the tag moves. `gate` issues a PERMIT of kind `policy` for it instead. It is judged by the current policy and by the policy at the deployed tag, and `deploy` with it moves the tag and nothing else. See [Loosening a rule on purpose](#loosening-a-rule-on-purpose).

`gate` issues it only when all of these hold. It reads each from git, never from the plan file:

- `policy.prior_policy` is on, in the current config or in the config at the deployed tag.
- The plan is empty.
- The target has a deployed tag, and the tag's commit is an ancestor of the commit. When it is not, the check `policy.move` denies.
- `change.policy_touched` is `true`.

When one of these does not hold, the PERMIT is a deploy PERMIT as before, and an empty plan is denied by `plan_not_empty`.

A policy PERMIT differs from a deploy PERMIT in these ways:

| | Deploy PERMIT | Policy PERMIT |
|---|---|---|
| `kind` | absent | `policy` |
| `plan_sha256`, `change_set_sha256` | the plan and change set hashes | the hashes of the empty plan and change set |
| `validation`, `agents`, `ops_permits` | when they apply | absent |
| Lifetime | `policy.permit_ttl`, or less at a window end or blackout | the same |
| Signing | `policy.permit.signing`, `identity`, `issuer` | the same |
| Judged by | the current policy, and the policy at the tag when `prior_policy` is on | both, always |
| Approval | separation of duties, as configured | the same |
| Authorizes | a deploy | a move of the deployed tag. It carries no metadata |

What `gate` checks, in the PERMIT's `checks`, for the current policy and again for the policy at the tag as `prior.<rule>`:

- `guard`, `window`, `blackout` and `separation_of_duties`, as for a deploy PERMIT.
- `policy.move`: the tag's commit is an ancestor of the commit.
- `plan_not_empty`, `coverage_min`, `destructive_needs_label`, `analyzer_max_severity` and `validate_passed` are skipped with the detail `a policy PERMIT carries no metadata`.
- Every Rego file, with `permit.kind` set to `policy`. A rule that denies on it blocks the move, see [Rego rules](rego-rules.md#the-permit-kind).

The facts are `gate.kind` (`policy`) and `plan.policy_only` (a hint, see [`glassops plan`](cli.md#glassops-plan)). With `policy.prior_policy` on, `gate.prior_policy` is recorded as for a deploy PERMIT.

`deploy` given a policy PERMIT verifies it (commit, plan, config and expiry), checks that git `HEAD` is the PERMIT's commit and no tracked file is modified, logs in to nothing and deploys nothing. Then it moves `glassops/deployed/<target>` to the commit and pushes it. A tag it cannot move in the checkout fails the step. A failed push is a warning, as for a metadata deploy, because a container with no git credentials cannot push and the runner pushes the tag after the step, as `glassops-deploy.yml` does. Until the tag is pushed, the next deploy is still judged by the policy at the old tag. It records the fact `deploy.policy_move` as `true`. `verify` skips a policy PERMIT, because nothing was deployed. A policy PERMIT can never authorize a deploy: a metadata `deploy` run and `op` refuse it by name.

A change that carries metadata and policy files gets a deploy PERMIT, as before. The tag then moves when that deploy succeeds.

A policy PERMIT does not review the policy change. The same two policies judge it with the same rules a deploy would meet, so a move is no weaker than the deploy that carried the change before. The approvals your policy already asks for, such as a protected environment, still apply.

---

## Read PERMIT

A read PERMIT lets a trusted workflow run a read-only command against production for one pull request. The usual case is a pull request check that exports live data from production to compare it with a branch. The check must be able to read production, and the pull request's code must not be able to write to it. `glassops gate --read <name>[,<name>] --pr <n> --pr-head <sha>` issues a PERMIT of kind `read`. The operations are declared with `read: true`, see [Read operations](config.md#read-operations-and-read-only-logins).

A build of the default branch can have one too, with no pull request. See [A read for the default branch](#a-read-for-the-default-branch). The rest of this section is about a pull request, and says where the two differ.

The pattern is a trusted reader. The workflow that holds the credentials runs on `workflow_run`, so it runs the default branch's code and not the pull request's. It checks out the pull request's files as data and never runs them. A fork's pull request is read only after a maintainer puts the label `glassops:read` (or `policy.reads.fork_label`) on it, and the label is read again at gate. The job needs `actions: read`, `issues: read` and `pull-requests: read`. After a maintainer labels a fork's pull request, the maintainer runs the trusted job again.

A read PERMIT differs from an operations PERMIT in these ways:

| | Operations PERMIT | Read PERMIT |
|---|---|---|
| `kind` | `operations` | `read` |
| Signing | `policy.operations.signing` | Sigstore only. With HMAC configured, `gate --read` exits 2 and writes no PERMIT |
| Lifetime | `policy.operations.ttl`, default 15 minutes | `policy.reads.ttl`, default 10 minutes, from 1 minute to 24 hours |
| `pull_request` | absent | `number`, `head_sha`, `fork` and `label`. A read for the default branch has `default_branch` and `run` instead |
| `read_only` | absent | The proof for one login: `login`, `writable_objects`, `system_permissions` and `code` with the SHA-256 of each class and page body |
| `reserve` | absent | `remaining`, `max` and `floor` of the daily API requests, when a reserve is configured |
| `operation_params` | the value, and the blob of a `file` param | also `{value, sha256}` for a `data` param, the hash of the file's bytes |
| Approval | reviewed config, or the approval a deploy needs | always the reviewed config |
| One PERMIT is for | any operations on one target and one login | one target and one login, and one pull request or one run on the default branch |

What `gate --read` checks, in the PERMIT's `checks`:

- `guard` and `guard.inspector`: the org Id and tier guard, for the read login and for its inspector. Both log in as named logins, never the default login. The inspector passes the full guard first. The read login's org Id comes from its own login and its kind from the inspector, because a least-privilege read login often cannot read the org's own record (see [the guard](cli.md#the-guard)).
- `default_branch`, `tree` and `config_commit`, as for an operations PERMIT. The default branch is the branch whose code runs, so a pull request cannot change the commands.
- `pull_request`, for a read for a pull request: the job must be one that a `workflow_run` event started, and `gate --read` reads that event's payload, which GitHub wrote. `--pr` and `--pr-head` usually come from an artifact the pull request's own workflow made, so they are checked against the event, and a mismatch is a deny. The event's `event` must be `pull_request`. Its `head_sha` must be `--pr-head`. Its `head_repository` must be the head repository the API gives for pull request `--pr`. When the event lists pull requests, as it does for a pull request from the same repository, `--pr` must be one of them. A fork's event lists none, so the head repository and head commit carry the binding there. The run id goes into the PERMIT's `pull_request` block as `run_id`. Then the pull request, read from the API, must be open with head `--pr-head`. For a fork, the newest `labeled` event for the label must come after the time GitHub first created a `pull_request` workflow run for this head. That time is set by GitHub, not by the commit's author. A label added for an earlier head is therefore not enough, because a push after it makes a later head. A head with no such run, or an answer that cannot be read, is a deny. `op` makes the same check of the pull request again just before it runs the command, and stops with exit 2 and the `pull_request` check when the pull request is closed, has moved, or for a fork has lost its label.
- `read_event`, for a read for the default branch, in place of `pull_request`. See [A read for the default branch](#a-read-for-the-default-branch).
- `read_only.objects`, `read_only.system` and `read_only.code`: the proof described below.
- `reserve`: the daily API requests left are at least the configured floor. See [`reserve`](config.md#read-operations-and-read-only-logins).
- `blackout`, and `separation_of_duties` with the mode `reviewed_config`.
- The plan rules (`plan_not_empty`, `coverage_min`, `destructive_needs_label`, `analyzer_max_severity` and `validate_passed`) are skipped with the detail `read PERMIT, no plan`.

### A read for the default branch

A site or report built from the default branch often reads production too, and no pull request is involved. `glassops gate --read <name> --default-branch` issues a read PERMIT for that run. The login gets the same proof, the reserve is read the same way, and `op` signs the same kind of results statement.

What differs:

- **It is asked for by name.** Leaving out `--pr` never means the default branch. With neither, `gate` exits 2.
- **Each operation needs [`schedule_ok: true`](config.md#operations)**, because nobody approves the read when it runs. An operation without it can still be read for a pull request.
- **A `push`, a `schedule` or a `workflow_dispatch` must have started the run.** The `read_event` check denies any other event. The ref alone does not settle this, because GitHub also runs jobs on the default branch for `workflow_run`, `pull_request_target`, `repository_dispatch`, issues and comments, and someone outside the repository can cause some of those. A workflow called with `workflow_call` has the event of the run that called it.
- **It works on GitHub Actions only.** On any other CI `read_event` denies.
- **The PERMIT is good for one run.** It records the run, and `op` refuses it in another.
- **It needs fewer permissions**: `contents: read` and `id-token: write`. It reads nothing from the GitHub API.

Anyone who can put a commit on the default branch can change what is read, as with an operations PERMIT, so protect that branch. Re-running an old run uses the config and the code of that run's commit, which the PERMIT records.

#### Building an older commit

A build sometimes needs an older commit of the default branch, for example while a newer Salesforce change waits for its deploy. Split the work, so no build code runs with the login:

1. **Plan**, with no login. Check out the commit to build, and write the list of reads to a file.
2. **Read**. Check out the run's own commit, then run `gate --read --default-branch` with the list as a [data param](#data-params), and `op`. The `tree` check needs the run's own commit here.
3. **Build**, with no login. Check out the commit to build, run [`glassops evidence verify-results --default-branch`](cli.md#glassops-evidence-verify-results), and build from the files.

To record which commit was built, give the operation a second param with the pattern `[0-9a-f]{40}`. The PERMIT and the results statement then both hold it.

### The read-only proof

A login is read only when it cannot change production by any route. `gate --read` does not take the config's word for it. It asks the target.

A least-privilege read login, such as a user on an integration license, usually cannot read its own permissions, and cannot read the API limits either, because both need View Setup. So each read-only login names a second login, the inspector, with `read_only.inspector`. The inspector holds View Setup. GlassOps uses it only for its own queries about the read login and for the reserve reading. No operation, pipeline step or exec step may use it, and a config that does is refused. Both logins are guarded, the inspector first. The read login is never asked to read the org's own record, which needs View Setup too.

The proof has three parts, each a check in the PERMIT:

- `read_only.objects`: the permission sets of the login (a profile's own set, any permission set, and the sets inside any permission set group) grant no create, edit, delete or modify-all on any object, apart from the objects `read_only.allow_write` names. Explicit grants are the rule. Describe flags are not, because many platform objects every user can write (chatter, files, preferences) show as writable for every login, so a rule built on them would refuse every login.
- `read_only.system`: API access is on, and none of these system permissions is: ModifyAllData, ModifyMetadata, AuthorApex, CustomizeApplication, ManageUsers, ManageProfilesPermissionsets, AssignPermissionSets, ManageInternalUsers, ResetPasswords, ManageRoles, ManageSharing, InstallPackaging, ImportCustomObjects, RunFlow, ManageDataIntegrations, TransferAnyEntity, ManageCustomPermissions, EditReadonlyFields, ManageAuthProviders, ManageRemoteAccess, ManageEncryptionKeys, ManageCertificates, ManageNamedCredentials and ManageExternalConnections. The inspector first describes `PermissionSet` and asks only for the permissions the org has, because a permission the org lacks cannot be held. The first six and API access must exist, or the proof fails closed. RunFlow is refused because a user with it can start an autolaunched flow that runs in system mode, and that flow can write when the user cannot.
- `read_only.code`: the Apex classes, Visualforce pages and flows the login can run are exactly the ones `read_only.apex`, `read_only.pages` and `read_only.flows` list. Apex runs in system mode, so a user with no write permission can still write through a class it is allowed to run. The check hashes the raw body of each class and page, and the PERMIT records the hashes. A flow has no body to hash, so the PERMIT records its active version Id in the same field, and a version activated after gate changes it. A class, page or flow that is not listed, or a listed one that changed, is a deny. A class whose body comes back empty or not at all, or that the inspector cannot see, fails closed. So does managed code whose source is hidden from the org: a class or page whose body is `(hidden)`, or a class whose length without comments is -1. That body is a placeholder or a stub, not the code that runs, and its hash would not change when the package is upgraded. Listing it does not help, so remove its access from the read login. An answer that is not complete, or a permission set the query did not return, fails closed too.

The proof does not cover objects every user can write, such as Chatter, files, preferences and share rows. They are outside what it shows, and the pass detail of `read_only.objects` says so.

`glassops op` repeats the proof as the inspector just before it runs the command, and stops with exit 2 when it differs from the one in the PERMIT, for example when a listed class was edited after gate.

### Data params

A param with `data: true` takes a file of at most `max_bytes` that holds JSON. The value is the file's path, and the PERMIT records `{value, sha256}`. The hash is part of the bound command digest, so a file edited after gate no longer matches. `op` and `permit verify` hash the file again. The file must be a regular file inside the project, and a link is refused. At `op` the file is opened once, copied into a private directory, and the copy is hashed. The command is given the copy's path in place of the original, and the directory is removed afterwards, so a file swapped after the check cannot reach the command. `evidence pack` copies each data file next to the PERMIT as `data.<operation>.<param>`.

### Using and verifying a read PERMIT

A read PERMIT can authorize a read operation and nothing else. `deploy`, an exec step that carries its own `run`, `gate --ops` and an operation that is not a read operation each refuse it by name, and an operations or deploy PERMIT cannot run a read operation. `permit verify` checks a read PERMIT without a plan, and `permit verify --pr <n>` also requires the pull request number. `permit verify --default-branch` requires a PERMIT for the default branch made in this GitHub Actions run, and exits 2 where the run is not known. Without the flag, such a PERMIT must still be this run's own on GitHub Actions, and anywhere else a `permit.run` check with status `skipped` says the run was not checked. Sigstore verification pins the workflow identity, so a PERMIT made by another workflow fails.

Rego rules see `permit.kind` as `read`, and the facts `ops.names`, `read.login`, `read.for` (`pull_request` or `default_branch`), `read.pr.number`, `read.pr.fork`, `read.objects_writable`, `read.code` (a list such as `apex:SiteExportResource`) and `read.reserve_left`. A read for the default branch has no `read.pr.number` and no `read.pr.fork`, so a rule that needs one should check `read.for` first. Its event is in `ci.event`.

An operation stopped because the API reserve was reached exits with code 3, a refusal to start, and still writes its result file.

### Results statement

A read PERMIT binds what is asked of production, not what comes back. So when a read operation's command exits 0, `glassops op` writes a results statement and signs it with the same Sigstore identity as the read PERMIT, in the same step. A later job can then show that the files it holds are the files the PERMITted read wrote, and check them with [`glassops evidence verify-results`](cli.md#glassops-evidence-verify-results).

The command writes into a fresh folder, `op.<name>.out` in the results directory, that it finds as `GLASSOPS_OP_OUTPUT` or as `{output}` in its `run`. Once the command has exited and its token is revoked, `op` lists every file in the folder, once. On Linux and macOS it first kills the command's process group. A process that escapes the group, or one the command left running on Windows, can still write to the folder later, and `verify-results` then shows the change. The statement, `op.<name>.results.json`, holds:

| Field | Meaning |
|---|---|
| `operation`, `glassops_version` | The operation and the GlassOps version that ran it |
| `permit` | The read PERMIT's `id`, `kind`, and `sha256`, the SHA-256 of the bytes its signature covers. Through it the statement binds everything the PERMIT binds |
| `request` | `argv_sha256`, the command digest the PERMIT binds, and `params`, each param's value with its `blob` or `sha256` as the PERMIT records it, so a reader can match a request file directly |
| `target` | The target `name`, its org `id` from the PERMIT, which the guard checked the login against, and the `login` name from `glassops.yaml`. Never the login's username |
| `pull_request` | The `number` and `head_sha` the PERMIT is for, the `run_id` of the pull request's workflow run that requested the read, which the PERMIT binds, and its `run_attempt`, from the `workflow_run` event GitHub wrote for the job. The PERMIT does not bind the attempt. Absent for a read for the default branch |
| `default_branch` | For a read for the default branch, in place of `pull_request`. The branch `name`, the `commit` the PERMIT binds and the `event` that started the run. `run` is then always set |
| `run` | The run the read itself ran in: `ci`, `repository`, `id` and `attempt` |
| `started_at`, `finished_at`, `exit_code` | When the command ran, and its exit code, always 0 |
| `files` | Every file in the output folder: `path` (with `/`), `sha256` and `size`, sorted by path |

Its `schema` is `glassops.op-results/v1` for a pull request and `glassops.op-results/v2` for the default branch, so a GlassOps older than v1.11 refuses the second by name.

The file holds exactly the signed bytes, as JSON with sorted keys and no spaces, and is described by [`schemas/op-results.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/op-results.json). The bundle is `op.<name>.results.sigstore.json`, and `cosign verify-blob` checks it like a PERMIT's. Only the statement's hash and the signing certificate go to the public log.

The statement does not cover files the command writes outside the folder, and it does not show that what production returned was right. It shows which bytes the PERMITted read left behind. A link, device, pipe or socket in the folder, a file name that is not UTF-8, or more than 10,000 files, stops signing. A command that exits with any other code gets no statement, and a statement or bundle the command wrote itself is removed.

---

## Test level

Each tier lists the levels a run may use. The first is the default. `--test-level`, or the variable `GLASSOPS_TEST_LEVEL`, picks another level from the list for one run, see [Global flags](cli.md#global-flags). `gate` binds the chosen level into the PERMIT field `test_level`, and Rego sees it as `permit.test_level`, with `permit.test_level_source` set to `default` or `argument`.

- A validation binds only when it ran at the PERMIT's level. A `validate.json` whose `validate.test_level` differs is not bound, and `deploy` runs a full deploy at the PERMIT's level.
- `deploy` and `verify` use the PERMIT's level. A `deploy --test-level` that differs from it exits 2 before any login.
- A level that is not in the tier's list exits 2 before any login, in every command.

GlassOps has no built-in rule on the level. A Rego rule decides, see [Rego rules](rego-rules.md#the-test-level-facts).

---

## Validation binding and quick deploy

`gate` can bind a check-only validation into the PERMIT, so `deploy` can quick deploy it instead of deploying again. It binds the validation only when all of these hold for `.glassops/results/validate.json`:

- The result passed.
- It is for the same target name.
- It ran at the PERMIT's test level (`validate.test_level`).
- It was a check-only run with a deploy Id.
- It records the plan hash it validated (`validate.plan_sha256`) and that hash equals the current plan.
- It records the change set hash it validated (`validate.change_set_sha256`, the same hash as the PERMIT's `change_set_sha256`) and that hash equals the current change set. A validate result written before this fact existed has none, so it is not bound. Run `validate` again.
- It did not record that no tests ran. A validation with `salesforce.tests_total` 0 is not bound, because the target refuses to quick deploy it.

The PERMIT then carries `validation` with the deploy Id and the recorded test level. The `validation.bound` check says whether it was bound and why not. It never denies. Without a bound validation, `deploy` runs a full deploy.

How `deploy` uses it depends on `salesforce.deploy.quick` in `glassops.yaml`:

| Value | Behaviour |
|---|---|
| `prefer` (default) | Quick deploy the bound validation. If the target refuses it, fall back to a full deploy and record `salesforce.quick_refused` |
| `require` | Quick deploy only. With no passed validation in the PERMIT, `deploy` fails with exit 1 before any login. If the target refuses the quick deploy, no full deploy runs |
| `off` | Always run a full deploy |

The target refuses a quick deploy when the validation was never run, was already deployed, or is more than ten days old. It also refused one in testing when another deploy reached the target after the validation, so run any other deploy to the same target after `deploy`, not between `validate` and `deploy`.

At `RunRelevantTests`, Salesforce picks the tests from the Apex in the change set. A change set with no Apex class or trigger runs no tests, so its validation is not bound and `deploy` runs a full deploy. Do not combine `RunRelevantTests` with `quick: require`, or every change set with no Apex fails at `deploy`.

---

## The v1 rules

`gate` runs these seven rules, in this order. Every rule runs, so the PERMIT lists every reason for a deny. Only a `fail` outcome denies. The outcomes are `pass`, `fail`, `skipped`, `waived_by_config` and `satisfied_by_approval`.

| Rule | Outcomes |
|---|---|
| `plan_not_empty` | `fail` if the plan has no changes, or the facts do not say. Otherwise `pass` |
| `window.<tier>` | See below |
| `blackout` | See below |
| `coverage_min` | See below |
| `destructive_needs_label` | See below |
| `separation_of_duties` | See below |
| `analyzer_max_severity` | See below |

`gate` then checks [`validate_passed`](#validate_passed) on its own.

### `window.<tier>`

Named after the target's tier, such as `window.prod`. Configured as `policy.windows.<tier>`, a list of weekly windows with `days`, `from`, `to` and `tz`.

- `skipped` when no window is configured for the tier.
- `pass` when now is inside any window for the tier.
- `fail` when now is outside every window, or a window cannot be used (an unknown time zone or a bad clock).
- `fail`, under the plain name `window`, when the tier is unknown and any window is configured anywhere.

Times are wall clock times in the window's zone, so the window moves with daylight saving time. A window is `from` up to but not including `to`. A window whose `to` is earlier than its `from` runs past midnight and belongs to the day it starts on. A window where `from` equals `to` never matches.

### `blackout`

Configured as `policy.blackouts`, a list with `from` and `to` dates (`YYYY-MM-DD`), optional `tiers` and an optional `reason`. Dates are compared in UTC, because a blackout has no time zone, and both ends are included.

- `skipped` when no blackouts are configured.
- `fail` when today (UTC) falls in a blackout that covers the target's tier. An empty `tiers` list covers every tier. When the tier is not known, every blackout in range counts.

The rule refuses a gate that runs inside a blackout. `gate` also ends the PERMIT when the next blackout for the tier begins, so a PERMIT issued earlier expires before it and is refused inside it. `deploy` does not look at blackouts itself, because the config is bound into the PERMIT by hash and the expiry is checked at deploy.
- `pass` otherwise.

### `coverage_min`

Configured as `policy.rules.coverage_min`, a whole number from 0 to 100.

- `skipped` when it is not set.
- `fail` when the plan facts do not list the changed Apex classes.
- Otherwise it checks each changed Apex class against the per class coverage facts from the validate result. A class below the minimum fails. A class with no coverage fact fails too, unless it is a test class. Salesforce reports no coverage for test classes. `plan` reads each changed class file and records the ones annotated `@IsTest` (any case, with or without arguments) in the fact `salesforce.apex_test_classes`. Those are treated as test classes whatever their names, and the detail says how many and why. A `@IsTest` method inside a normal class does not make the class a test class. An Apex `interface` or `enum` has no executable lines, so Salesforce lists no coverage for it. `plan` also records the changed classes whose top level type is an `interface` or `enum` in the fact `salesforce.apex_nonexecutable_types`. Those are not measured, and the detail gives their count. An abstract class is a class and is still measured, and so is a class that implements an interface or holds an inner interface. A type in that fact that does have a coverage entry is still held to the minimum. A plan file written before these facts existed has neither, and then a name ending in `Test` or `_Test` marks a test class and an interface with no coverage fails as before.
- `skipped` when the change set has no Apex class with coverage to measure, such as a change with no Apex or only test classes. A rule that measured nothing never reads as a pass.
- `pass` when every measured class is at or above the minimum.
- With `test.coverage.org_min` also set, `gate` adds the check `coverage_min.org` when `results/test.json` holds `test.org_coverage` from tests run against the gate's target. It fails when the org-wide figure is below `org_min`. Up to v1.6.0-rc.6 `gate` did not read `test.json`, so this check never ran.

### `validate_passed`

Configured as `policy.rules.validate_passed` with `tiers`. It covers `[prod]` when it is not set, and an empty `tiers` list switches it off. It is checked by `gate` itself, after the rules above, and does not run for an ephemeral target.

- `skipped` when the target's tier is not covered, when this run has no validate result, or when the validate result is for another target or another plan.
- `fail` when the validate of this plan for this target did not pass. A failed validate then denies the PERMIT, so no deploy starts after a red validate.
- `pass` when it passed.

The rule reads the validate result file, which is not signed, only to deny. It can never allow a deploy that another rule denies.

### `destructive_needs_label`

Configured as `policy.rules.destructive_needs_label` with a `label` and optional `tiers`. An empty `tiers` list covers every tier.

- `skipped` when it is not set, or the target's tier is not covered.
- `fail` when the tier is unknown, or the facts do not say how many destructive changes the plan has.
- `pass` when the plan has no destructive changes.
- With destructive changes: `fail` when no pull request was found, the pull request lacks the label, or the label was not added after the pull request's final head (see [Labels count only after the last push](#labels-count-only-after-the-last-push)). `pass` when it has the label and it was added after the final head.

This rule has unit tests but has not yet run against a real repository.

### `separation_of_duties`

Configured as `policy.rules.separation_of_duties` with `tiers` and an optional `approval`. It makes sure the person who deploys is not the author of the change.

- `skipped` when the rule is not set.
- `waived_by_config` when the target's tier is not in `tiers`. **An empty `tiers` list turns the rule off everywhere**, because every tier is then outside the list.
- Enforced when the tier is in `tiers`. The author is the pull request author and the deployer is the CI actor, compared without regard to case.
    - With no `approval` configured, it `pass`es when both are known and differ, and `fail`s when either is unknown or they are the same.
    - With an `approval` configured, it `pass`es when they differ. When they are the same or unknown, it looks for a configured approval and gives `satisfied_by_approval`, or `fail` when none is found.

Two kinds of approval can satisfy the rule:

| Mechanism | Configured as | Counts when |
|---|---|---|
| `environment` | `approval.environment` | The run has an approved review for that environment |
| `label` | `approval.label` and `approval.approvers` | The pull request has the label, the person who last added it is one of the approvers, and they added it after the pull request's final head (see below) |

A label approver may be the pull request author. The explicit approval by a listed approver is the control.

In `ci.approvals`, a label approval has the `state` `approved` when its label was added after the final head, `stale` when it was added for an earlier head, and `unverified` when GitHub's answers do not show both times or could not be read. `at` is when the label was added. Only `approved` satisfies the rule, and a `fail` names the times.

Label approval has unit tests but has not yet run against a real repository. Environment approval has run on a real project.

### Labels count only after the last push

A label stands for a person who read the change. A push after the label makes a change they never saw. So `separation_of_duties` and `destructive_needs_label` count a label only when it was last added after GitHub first saw the pull request's final head. That time is when GitHub first created a `pull_request` workflow run of this repository for the head. GitHub sets it, so the commit's author cannot change it, and a commit's own dates are never used. This is the same check the [read PERMIT](#read-permit) makes for a fork's label.

- A label added before the last push does not count. Add it again after the push.
- A head with no `pull_request` workflow run in this repository cannot be shown to come before the label, so the label does not count. Run at least one workflow on `pull_request`.
- A label added when the pull request is opened can come a few seconds before GitHub creates the first run, and then it does not count either. Add the label after the first checks start.
- A read that fails, for example without `actions: read`, is an `evidence.ci.*` failure, so `gate` denies.

`gate` records the labels that a rule counts and that were added after the final head in the fact `ci.labels_after_head`. It checks only the labels configured for these two rules.

The PERMIT's `separation_of_duties` block records the result. Its `mode` is `enforced`, `waived_by_config`, `satisfied_by_approval` or `not_applicable` (the rule is off, or the PERMIT is an ephemeral automatic one), or `reviewed_config` for an [operations PERMIT](#operations-permit) of `schedule_ok` operations. It also holds the author, the deployer and, for an approval, the mechanism and approver. A `reviewed_config` block can also name an approver, a person who approved the run although nothing required it.

### `analyzer_max_severity`

Configured as `policy.rules.analyzer_max_severity`, a whole number from 1 to 5, where 1 is the worst.

- `skipped` when it is not set.
- `skipped` when there are no analyze facts, because `glassops analyze` did not run. `gate` reads them from `results/analyze.json`. Up to v1.6.0-rc.6 it did not read that file, so the rule was always skipped. This is the one place a missing fact does not fail: a limit with no analysis behind it is not enforced until analysis exists.
- `fail` when the facts show any violations at the configured severity or worse.
- `pass` otherwise.

---

### The decision behind a rule

[`policy.decisions`](config.md#policydecisions) names the recorded decision behind a rule. The reference then shows in these places:

- `decision` on the rule's check in the PERMIT, under the PERMIT's signature, and in `gate.json`
- a Decision column in the run summary's rule table, when at least one check has a reference
- the message of a denied rule in the SARIF report
- `references` in [`glassops evidence rollup`](cli.md#glassops-evidence-rollup), which counts the PERMITs under each reference

A reference never changes an outcome. With [`policy.prior_policy`](#policy-at-the-deployed-tag) on, a `prior.<rule>` denial has the reference from the config at the deployed tag, because that policy denied.

**Use one release for the whole pipeline.** A GlassOps older than v1.10 refuses a config that has `policy.decisions`, and a PERMIT that carries a reference. A PERMIT made with no `policy.decisions` has no such field. To go back to an older release, see [Going back to an older release](#going-back-to-an-older-release).

## Agent provenance

With [`policy.agents.evidence`](config.md#policyagents) on, `gate` reads the change for signs of coding agents and signs what it found into the PERMIT:

```json
"provenance": {
  "agent_authored": true,
  "evidence": "complete",
  "reasons": [],
  "commits": 2,
  "commits_scanned": 14,
  "pull_requests": [123],
  "identities": ["Claude <noreply@anthropic.com>"],
  "sources": ["commit_trailer"]
}
```

Rego sees the same values as the [agent facts](rego-rules.md#the-agent-facts), and [`glassops evidence rollup`](cli.md#glassops-evidence-rollup) counts them.

**What it reads.** The change is every commit from the target's deployed tag to the PERMIT's commit, and every pull request those commits came from. Each pull request's own commits are read too, so a squash merge does not hide a trailer. On a pull request run, the change is that pull request. Deploying the commit that is already deployed is no change, so the evidence is `complete` with no commits read.

**What counts as an agent:**

- `configured_identity`: the author of a pull request or a commit, or a commit's committer, is a login in `policy.agents.identities`.
- `bot_account`: one of those accounts is a bot on GitHub and is not in `policy.agents.ignore`.
- `commit_trailer`: a trailer of a commit message matches a pattern in `policy.agents.trailers`. The trailers are the `Key: value` lines that end the last paragraph. Another line, such as `Fixes #12`, may come before them but not after them. The line that `git cherry-pick -x` adds may come after them.

The account GitHub uses for a merge made on the web is not a person and never counts.

**It never decides.** `gate` adds one check, `agent.evidence`, and its outcome is always `skipped`. A read that fails makes the evidence `incomplete` and changes neither the verdict nor the exit code. The reasons are:

| Reason | Meaning |
|---|---|
| `no_deployed_tag` | The target has no deployed tag, so only this commit and its pull requests were read |
| `tag_not_ancestor` | The commit does not come from the deployed one, as when an older commit is deployed again, so the change also undoes commits that were not read |
| `shallow_clone` | The checkout does not hold the whole history. Use `fetch-depth: 0` |
| `range_unreadable` | Git could not list the commits |
| `ci_not_supported` | The CI is not GitHub, so only the trailers in git were read |
| `no_api_token` | No `GITHUB_TOKEN`, so only the trailers in git were read |
| `api_forbidden` | GitHub refused a read. The job most likely lacks `pull-requests: read` or `contents: read`, and the check names the one that the read needs |
| `rate_limited` | GitHub refused a read because of a rate limit. `gate` does not wait or try again |
| `api_error` | Another API failure, or the reads took longer than 60 seconds |
| `too_many_commits` | More than 500 commits, or a pull request with 250 or more, which is where GitHub stops listing them |
| `too_many_pull_requests` | More than 100 pull requests or merges |
| `unlinked_commit:<sha>` | GitHub links the commit's author or committer to no account. The first 5 are named |
| `unlinked_pull_request:<number>` | The pull request's author has no account any more |
| `unread_trailers:<sha>` | The last paragraph of the commit's message is longer than 64 KB, and only the end of it was read |
| `unresolved_commit:<sha>` | GitHub did not list the commit, so its accounts are unknown |
| `internal_error` | A defect in GlassOps. Please report it |

**What it cannot see:**

- An agent that works with a person's account and leaves no trailer looks like that person. A project that strips these trailers from its commits gets `false` for that work.
- An agent's trailer with other text after it in the same paragraph is read as part of that text and does not count.
- A commit's email decides which account GitHub links it to, and anyone can write any email. A commit made with a person's email counts as that person's.
- A person can paste an agent's trailer into a commit.

The signature proves what `gate` saw. It does not prove who wrote the change.

**Use one release for the whole pipeline.** A GlassOps older than v1.10 refuses a config that has `policy.agents`, and a PERMIT that carries `provenance`. A PERMIT made with the setting off has no such field. To go back to an older release, see [Going back to an older release](#going-back-to-an-older-release).

## Configuration example

```yaml
version: 1
provider: salesforce
targets:
  prod:
    id: 00D000000000000
    tier: prod
    branch: main
    auth: { method: jwt, username: $SF_PROD_USERNAME, client_id: $SF_CLIENT_ID, key: $SF_JWT_KEY }
policy:
  permit_ttl: 2h
  windows:
    prod:
      - { days: [tue, thu], from: "18:00", to: "22:00", tz: America/Chicago }
  blackouts:
    - { from: "2026-12-20", to: "2027-01-03", tiers: [prod], reason: holiday freeze }
  rules:
    coverage_min: 85
    destructive_needs_label:
      label: destructive-ok
      tiers: [prod]
    separation_of_duties:
      tiers: [prod]
      approval:
        environment: glassops-deploy
    analyzer_max_severity: 2
salesforce:
  test_level:
    prod: RunLocalTests
  deploy:
    quick: prefer
```

`permit_ttl` is a duration from 5 minutes to 24 hours. The default is 2 hours.

---

## Evidence `gate` reads from GitHub

Some rules need facts that only GitHub knows. When the CI is GitHub and a token is available in `GITHUB_TOKEN` or `GH_TOKEN`, `gate` reads them through the GitHub API. Without a token it reads nothing, the facts stay absent, and the rules that need them fail. The ephemeral automatic PERMIT makes no API calls. `GITHUB_API_URL` overrides the API address.

| Read | Used for | Token permission |
|---|---|---|
| `GET /repos/{repo}/pulls/{number}` on a `pull_request` run | Pull request author and labels | `pull-requests: read` |
| `GET /repos/{repo}/commits/{sha}/pulls` on a push | The merged pull request for the commit, its author and labels | `pull-requests: read` |
| `GET /repos/{repo}/actions/runs/{run_id}/approvals` | Environment approvals for this run | `actions: read` |
| `GET /repos/{repo}/issues/{number}/events` | Who last added a label that `separation_of_duties` or `destructive_needs_label` counts, and when, only when the pull request has that label | `issues: read` |
| `GET /repos/{repo}/pulls/{number}` when the pull request has such a label | The pull request's final head | `pull-requests: read` |
| `GET /repos/{repo}/actions/runs?event=pull_request&head_sha={sha}` when the pull request has such a label | When GitHub first saw the final head | `actions: read` |
| `GET /repos/{repo}/commits/{sha}/pulls`, `GET /repos/{repo}/pulls/{number}` and `GET /repos/{repo}/pulls/{number}/commits`, with [`policy.agents.evidence`](config.md#policyagents) on | Every pull request in the change, its author and its commits, for [agent provenance](#agent-provenance) | `pull-requests: read` |
| `GET /repos/{repo}/commits?sha={sha}`, with `policy.agents.evidence` on | The accounts of commits that no pull request lists, such as a squash commit | `contents: read` |

On a push, the actor is `GITHUB_ACTOR`, the person who pushed or merged. A push that was not merged from a pull request has no author, and a rule that needs one fails. A call that fails adds an `evidence.ci.*` failure, so `gate` denies and exits 2. The reads for agent provenance are the exception: when one fails, the provenance says `incomplete` and nothing is denied.

The job also needs `contents: write` for `deploy`, because it pushes the `glassops/deployed/<target>` tag. Without it the deploy still succeeds and only the tag push warns.
