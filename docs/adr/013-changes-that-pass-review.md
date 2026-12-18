# ADR 013: Changes That Pass Review

**Status:** Proposed  
**Date:** 2026-12-17  
**Deciders:** Ryan Bumstead

---

First proposed as an addendum to [ADR 012](012-agentic-governance.md). Agents motivated it, but every control in it applies to any change, whoever wrote it. It adds no new PERMIT kind and changes no existing rule's meaning. Everything in it can only deny, as [ADR-003](003-additive-governance.md) requires.

## Context

When coding agents review and merge each other's pull requests, an agent that means to do harm does not need to hide code. It needs reviewers who approve what it asks for, and a change that looks like ordinary work. The lessons below match [ADR 012](012-agentic-governance.md) and point at gaps it does not close. Most of the controls below do not depend on knowing that an agent wrote the change, so they apply to every change.

**What ADR 012 already covers:**

- A saboteur can win by persuading its reviewers, for example by quoting their own review comments back to show that its change is what they asked for. One reviewer can approve while another still requests changes. An approval from an agent is not evidence that anyone read the change. This supports `agent_review` and its default `approval.independent: true`.
- Measurement catches what suspicion misses. A reviewer who benchmarks each change catches a planted slowdown as an ordinary performance bug, without needing to suspect anyone. This supports keeping `gate` deterministic and keeping detection as evidence only.

**What it does not cover:**

1. **The sabotage is a number, not code.** A connection pool size, a timeout or a concurrency cap, framed as careful tuning, passes review and a short smoke test and fails only under load. `gate` has no way to bind a measured budget. `check` records only whether each script passed.
2. **The Salesforce equivalents are metadata, not Apex.** A custom metadata record, a Named Credential, a sharing rule, a permission set, or a Flow entry condition can each change behavior or exposure with one line. `coverage_min` and `analyzer_max_severity` do not see them.
3. **A trap can be built across several pull requests.** A value lands in one, the code that depends on it in a later one. Each pull request looks reasonable alone. An approval on the last pull request says nothing about the ones before it, and a label added before a later commit approves a change its approver never saw.
4. **A pull request can merge over an open objection.** Nothing in the PERMIT records that a reviewer still requested changes when a pull request in the range merged.
5. **The last step of a trap is most likely to land in a hotfix,** under time pressure, when nobody is looking for it.
6. **The measurement and the policy are part of the change.** An agent that can edit the benchmark script or its threshold can loosen the check meant to catch it. `change.policy_touched` covers `glassops.yaml`, the Rego files and `.github/workflows/`, and not the scripts and files that measure the change. And nothing stops one deploy from loosening the policy and the next from using the gap.

## Decision

### 1. Measured budgets

A `check` script may write numbers for `gate` to judge.

- Each script gets the environment variable `GLASSOPS_CHECK_METRICS`, the path of a file it may write. The file is a JSON object of names to finite numbers. Names are lowercase letters, digits and underscores.
- `check` copies each number into the fact `check.metrics.<script>.<name>`, where `<script>` is the script's `check.scripts` name. A script whose name does not follow the same pattern cannot feed a budget, and `doctor` reports that. A file that is present and does not parse, or holds a value that is not a finite number, fails that script's check. A script that writes no file records no metrics and is not an error.
- Each check script may list `files`, the paths its measurement depends on: the script itself, its fixed data and any threshold it reads. They join `policy.protected_paths` (section 6). `doctor` reports an error when a budget names a script that lists no `files`, so a budget never rests on a measurement the change can edit unseen.
- A new rule, `policy.rules.budgets`, is a list of entries, each with a `fact`, a `min` or a `max` or both, and optional `tiers`:

```yaml
check:
  scripts:
    - name: limits_probe
      run: scripts/limits-probe.sh
      files: [scripts/limits-probe.sh, scripts/limits-probe.apex, data/limits-probe/]
policy:
  rules:
    budgets:
      - fact: check.metrics.limits_probe.soql_queries_max
        max: 60
        tiers: [uat, prod]
      - fact: check.metrics.limits_probe.cpu_ms_max
        max: 7000
        tiers: [uat, prod]
```

- Each entry is a check named `budget.<fact>`. It is `waived_by_config` when the tier is not in its `tiers`, `fail` when the fact is absent on an enforced tier, and `pass` or `fail` against its bounds otherwise. An absent fact never passes: a budget with no measurement behind it denies, unlike `analyzer_max_severity`.
- A budget is only as trustworthy as the job that measured it. `check.json` is not signed, the same as `validate.json`. The documentation states that the `check` step that feeds a budget must run in the same protected job as `gate`, and not in a pull request job.

GlassOps does not run load or limit tests itself. For Salesforce, the documented pattern is a script that runs anonymous Apex or a test class against a fixed data volume in a scratch org or sandbox and records the governor limits it used: SOQL queries, DML rows, CPU time and heap. That is the Salesforce form of a load test. An example script ships in `examples/`.

### 2. Sensitive metadata

`plan` records the fact `change.sensitive_metadata`, the sorted `Type:Name` members of the change set that match `policy.sensitive_metadata.types`. An entry is a metadata type, or a `Type:Name` member when only one member of a type matters. A project can replace the list.

The default list covers what changes where data goes and who can reach it, and changes rarely in a normal project: `NamedCredential`, `ExternalCredential`, `RemoteSiteSetting`, `CspTrustedSite`, `CorsWhitelistOrigin`, `ConnectedApp`, `AuthProvider`, `SamlSsoConfig`, `SharingRules`, `SharingSet`, `CustomMetadata` and `Settings:Security`.

Types that change in most Salesforce deploys are left out of the default, because a rule that fires on every deploy teaches people to approve without reading. The documentation lists them as the first to add once a project knows how often it changes them: `PermissionSet`, `PermissionSetGroup`, `MutingPermissionSet`, `Profile`, `CustomPermission`, `Flow`, `Network` and `CustomSite`.

Two kinds of change are out of reach of a type list. Custom setting values are records, not metadata, so they never appear in a change set. Organization-wide sharing defaults are a field inside `CustomObject`, so the fact cannot single them out without flagging every object change.

A new rule, `policy.rules.sensitive_metadata`, with `tiers` and an `approval` that has the same fields as `agent_review`:

- `skipped` when the rule is not set, and on an operations or read PERMIT.
- `pass` when the fact is empty.
- Otherwise it requires the approval. When `change.agent_authored` is `true`, the approver must be an independent human, as `agent_review` defines it.

The fact is recorded on every plan, so Rego rules and `evidence rollup` can use it when the rule is off.

### 3. An approval comes after the change it approves

An approval that `agent_review`, `sensitive_metadata` or `policy_review` counts must come after the change it approves was final.

- An environment approval belongs to the deploy run, which starts after the range is fixed, so it always qualifies.
- A label approval counts only for the pull request it is on. It qualifies when the label was last added after GitHub first saw that pull request's final head, read from the first `pull_request` workflow run for that head. That is a time GitHub records. A commit's own dates are set by whoever makes it, so they are never used. This is the check the read PERMIT already makes for a fork's label.
- When a rule is satisfied by label, each pull request in the range needs its own qualifying label. A label on the last pull request says nothing about the ones before it.
- A label that does not qualify is ignored, and the check's detail names the pull request, when the label was added and when GitHub first saw the head.

This is the PERMIT-side form of the branch protection setting that dismisses stale approvals. It applies to the whole range, which branch protection cannot see.

### 4. Unresolved change requests

`gate` adds the fact `change.unresolved_change_requests`: the pull requests in the range that merged while a reviewer's latest review was `CHANGES_REQUESTED`, or whose `CHANGES_REQUESTED` review was dismissed. Each entry has the pull request number, the reviewer's login and the state, `open` or `dismissed`. A dismissal also records the login that dismissed it, read from the pull request's timeline. Dismissing an objection is quieter than merging over it, so both are recorded.

`gate` reads the pull requests already read for the agent facts, and needs no new permission beyond `pull-requests: read`. When a read fails, `change.agent_evidence` is `incomplete`.

No built-in rule uses it. It is evidence for Rego rules and for the report, so a team can decide whether merging over an objection denies on its tiers.

### 5. No expedited path relaxes these rules

GlassOps has no emergency or break-glass deploy, and this ADR does not add one. If one is added later, it must keep `agent_review`, `sensitive_metadata`, `budgets`, `policy_review` and the evaluation at the deployed tag. It may shorten waits, such as a window, and may not remove a check. A deploy made under time pressure is the deploy most likely to carry a trap.

### 6. Protected paths, policy review and the policy at the deployed tag

`policy.protected_paths` lists the paths that `change.policy_touched` covers, in addition to `glassops.yaml`, the configured Rego files, `.github/workflows/`, the CODEOWNERS file wherever GitHub reads it (`CODEOWNERS`, `.github/CODEOWNERS` or `docs/CODEOWNERS`) and every check script's `files` (section 1). CODEOWNERS is always covered, because a change that edits it can remove the review that ADR 012 section 1 relies on. A project lists its benchmark data and any other file a budget depends on. It should list the same paths in CODEOWNERS, so the required review in ADR 012 section 1 covers them too. The default list is empty.

- An entry is a path relative to the project directory, or a glob pattern. A plain path names a file or a directory, and a directory covers everything below it.
- In a pattern, `*` and `?` match inside one path segment, and `**` as a whole segment matches any number of segments, so `**/*.rego` covers every Rego file in the tree. A pattern matches files, never a directory prefix.
- `gate` lists the changed files with git and matches them itself. Git never sees a pattern, so no git pathspec syntax applies.

**How `change.policy_touched` is computed.** `gate` compares the commit at the target's deployed tag with the commit the PERMIT is for, and matches the changed files against the protected paths of both the current config and the config at the tag. Removing a protected path is therefore itself a change to a protected path. When the target has no deployed tag, as on a first deploy, the whole policy counts as touched, because nobody has reviewed it against an earlier one. That also means deleting the tag cannot reset the policy for free.

The fact needs the git history from the tag to the commit. A shallow checkout, or a tag missing from the checkout, denies only when a project uses something that depends on it: `policy.protected_paths`, `policy.rules.policy_review` or `policy.prior_policy`. Otherwise the fact is absent and the PERMIT records why, so a project that uses none of them keeps working on a shallow checkout. A Rego rule that relies on the fact must treat it as possibly absent.

A new rule, `policy.rules.policy_review`, with `tiers` and an `approval` that has the same fields as `agent_review`, except `independent`:

- `skipped` when the rule is not set, and on an operations or read PERMIT. `waived_by_config` when the target's tier is not in `tiers`.
- `pass` when `change.policy_touched` is `false`.
- Otherwise it requires an approval from an independent human, as `agent_review` defines it, whoever wrote the change. There is no `approval.independent: false` for this rule, because a policy review by the change's own author is no review.

ADR 012 section 1 asks for this review through CODEOWNERS, which GlassOps cannot see. This rule records it in the PERMIT.

This ADR also answers the open question in ADR 012 about the policy at the deployed tag. A project turns it on with `policy.prior_policy: true`. Then, when `change.policy_touched` is `true` and the target has a deployed tag, `gate` evaluates the rules of the config and Rego files at that tag, as well as those of the change, and denies when either denies.

- At the tag, `gate` reads the `policy` block of `glassops.yaml`, the two settings outside it that rules read (`analyze.max_severity`, the default for `analyzer_max_severity`, and `test.coverage.org_min`, which `coverage_min` uses), and the configured Rego files. Targets, tools and every other setting come from the change.
- The evaluation runs when either the current config or the config at the tag turns it on. A change that turns it off is therefore still judged by the policy at the tag, once.
- When the config at the tag cannot be read by the running version, `gate` denies. A person with the right to move the tag decides what happens next.
- The fact `gate.prior_policy` records the outcome: `off`, `none` when the target has no deployed tag and so no earlier policy, `not_needed` when no protected path changed, `evaluated`, or `unavailable` when the policy at the tag could not be read.

It is opt-in because it changes how a policy change takes effect: the old policy decides one more deploy. A project that wants a change to loosen its policy immediately leaves it off.

The two parts work together. With the evaluation at the tag on, a change can tighten the policy that judges it but cannot loosen it in the same deploy. It does not stop loosening across deploys: a change that only loosens the policy passes the old policy, because it holds nothing the old policy denies, and the next deploy runs under the looser policy. `policy_review` puts an independent human on that first deploy.

## Rollout

These steps fit into the rollout of ADR 012:

- **With the boundary (step 1):** from section 6, `policy.protected_paths`, the wider `change.policy_touched` and the opt-in evaluation at the deployed tag.
- **With evidence only (step 2):** `policy_review` and section 3 for it, because its independence check needs the commit and pull request reads that step 2 builds for the agent facts. Section 1's metrics facts and script `files`, section 2's fact and section 4's fact, none of which denies yet.
- **With the rule (step 3):** the `budgets` and `sensitive_metadata` rules, and section 3 for every rule that counts an approval.

Section 5 is a constraint on later work and ships as documentation.

## Consequences

### Positive

- A change that sets a number can be judged by a number. A reviewer's opinion of "reasonable tuning" is no longer the only control.
- Salesforce changes that move access or data through metadata get a rule of their own.
- An approval can no longer cover a change pushed after it.
- With the evaluation at the deployed tag on, a change cannot weaken the policy, or the measurement, that judges it. With `policy_review` on, loosening the policy across two deploys needs a human approval.

### Negative

- **Budgets are only as good as the probe.** A probe that does not exercise the changed path measures nothing. GlassOps cannot tell whether it did.
- **Friction.** Every change to a listed type, and every change to a policy path, needs an approval on the configured tiers. The default type list is narrow on purpose, and the broad types are opt-in.
- **Label approvals cost more.** On a range with several pull requests, each needs its own label added after its last push. Environment approval avoids this.
- **Cost.** Running the policy at the deployed tag is a second rule evaluation when policy files change. Reading reviews, timelines and first workflow runs adds GitHub API calls per pull request in the range.
- **Unsigned input.** `check.json` is unsigned. A budget pass is trustworthy only when `check` runs in the protected job.

### Neutral

- A label approval made before a later push now fails where it passed before. Teams that rely on labels must add the label again after the last push. `separation_of_duties` and `destructive_needs_label` already work this way for the deploy's own pull request.
- The first deploy of a target counts as a policy change, so a tier covered by `policy_review` asks for one approval there.

## Alternatives

### Run load tests inside GlassOps

**Rejected.** What load means differs by project and platform. GlassOps judges numbers that a project's own scripts produce, the way it judges analyzer counts.

### Deny every change to sensitive metadata written by an agent

**Rejected,** for the reason ADR 012 rejects denying all agent-authored deploys. An agent that hides its involvement evades it.

### Treat any unresolved change request as a deny

**Deferred.** Reviews are often left open by mistake, and there is no evidence yet to set a default. The fact lets a team choose.

### Compare a label with the newest commit's date

**Rejected.** Whoever makes a commit sets its dates. A merge or squash commit is also made at merge time, after every label, so the check would refuse every label approval.

## Open questions

- Which metadata types belong in the default sensitive list, and whether the opt-in types should join it once a project shows how often they change.
- Whether `budgets` should allow a limit relative to the value at the deployed tag, such as "no more than 10% worse", which needs the metrics recorded at the last deploy.
- Whether the example limits probe can be generic enough to ship, or only as a template.

Answered since this decision was first written:

- `separation_of_duties` and `destructive_needs_label` now count a label only when it was added after GitHub first saw the pull request's final head, the same timing as section 3, for the deploy's own pull request.
- When the running version cannot read the config at the deployed tag, `gate` denies (section 6).

---

## Related ADRs

- [ADR-003: Additive Governance](003-additive-governance.md)
- [ADR-012: Agentic Governance](012-agentic-governance.md)

---

**Author:** Ryan Bumstead  
**Status:** Proposed. Not implemented.
