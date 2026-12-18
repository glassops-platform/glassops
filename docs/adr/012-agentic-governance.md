# ADR 012: Agentic Governance

**Status:** Proposed  
**Date:** 2026-12-16  
**Deciders:** Ryan Bumstead

---

## Context

AI coding agents now write changes to Salesforce projects. They open pull requests, push commits and run commands. Some act under their own identity, such as a GitHub App bot. Many act with a human's token or session, so their work carries that human's name.

The word "agent" means two things in GlassOps:

| Meaning | Example | Covered by |
|---|---|---|
| **Agent as artifact** | An Agentforce agent that GlassOps releases as a new version | v1.7.0 and [Release an agent](../guides/release-an-agent.md). Not this ADR |
| **Agent as actor** | A coding agent that authors a change, requests an operation or reads production | This ADR |

### What already holds for an agent actor

GlassOps already constrains an agent the way it constrains a person, as long as the agent cannot reach the credentials:

- `deploy` refuses to run without a signed PERMIT bound to the target, commit, plan, change set and config.
- `gate` fails closed. Missing evidence denies.
- The signing credential and target credentials live in a protected CI environment, not in pull request jobs. The signing credential is the HMAC key (`GLASSOPS_PERMIT_KEY`), or with `policy.permit.signing: sigstore` the OIDC token of the workflow that `policy.permit.identity` names.
- An operations PERMIT runs only commands declared in `glassops.yaml`, as an argument list with no shell, bound by hash and short lived.
- A read PERMIT proves its login cannot write before production is read.
- Rego rules can add denials and can never turn a deny into an allow ([ADR-003](003-additive-governance.md)).

### The gaps

1. **Authorship.** `separation_of_duties` compares the pull request author (`ci.pr_author`) with the CI actor (`ci.actor`). Its purpose is that two people stand behind a change. When an agent writes the change, that assumption breaks:
    - An agent working with Alice's token opens the pull request as Alice. Bob merges and deploys. The rule passes, though no human may have read the code.
    - An agent with its own bot identity opens the pull request. Alice, who asked for it, merges and deploys. The rule passes for the same reason.
2. **Approvals made with a token.** Label approval counts the person who added the label. An agent holding an approver's token can add the label. A required reviewer's token can also approve an environment through the API. GlassOps cannot tell either apart from the human acting.
3. **No agent facts.** The facts document has nothing about agent involvement, so Rego rules and `evidence rollup` cannot see it.
4. **Reachable credentials.** `doctor` warns when the HMAC key is set on a pull request run. That covers human pull requests but not every place an agent can start a job, and it says nothing about Sigstore, where there is no key to find.
5. **The policy is part of the change.** `gate` reads `glassops.yaml` and the Rego rules from the commit it decides on. A change that edits the policy, or the workflow that holds the signing identity, is judged by the policy in that same change. An agent that can edit those files can remove the rule meant to stop it.

---

## Decision

**An agent is governed by what it cannot reach, not by what it declares.** Detecting agents produces evidence. It is never the control.

### 1. The credential boundary is the primary control

The documentation states this as the contract for agent actors. An agent must never hold:

- the PERMIT signing credential, or the ability to start a job that has it. With HMAC signing that is `GLASSOPS_PERMIT_KEY`. With Sigstore it is the OIDC token of the signing workflow, so the agent must not be able to change that workflow on the ref its identity names, or start it there with inputs it chooses,
- target credentials for any tier other than `ephemeral`,
- a token that can approve an environment or add a configured approval label,
- the ability to change the policy without a human review. `glassops.yaml`, the Rego files and `.github/workflows/` need a required review from someone other than the change's author, for example through CODEOWNERS with "Require review from Code Owners" turned on.

`doctor` checks what it can see. It cannot see which GitHub environment a job runs in, so it decides by the run's event and actor. It reports an **error**, where today it warns, in these cases:

- the HMAC key or a governed target's credentials are set in a `pull_request` or `pull_request_target` run,
- any of them is set in a run whose actor is a configured agent identity,
- with Sigstore, the run's actor is a configured agent identity and the job can request an OIDC token.

`gate` adds the fact `change.policy_touched`, `true` when the change edits `glassops.yaml`, a configured Rego file or a file under `.github/workflows/`, so a project's own Rego rules can deny on it.

### 2. Agent provenance facts

`gate` adds these facts to `facts.json` and the PERMIT:

| Fact | Meaning |
|---|---|
| `change.agent_authored` | `true` when the evidence shows agent involvement in the change |
| `change.agent_evidence` | `complete` when every source below was read, otherwise `incomplete` with the reason |
| `change.agent_commits` | How many commits in the change show agent involvement |
| `change.agent_identities` | The agent identities found |
| `change.agent_sources` | How each was found: `configured_identity`, `bot_account` or `commit_trailer` |

**Where the evidence comes from.** The facts are computed for a deploy PERMIT only. An operations or read PERMIT has no change, so it carries none of them.

- The change's commits are the git range the plan covers, from the target's deployed tag to the PERMIT's commit.
- Every pull request associated with a commit in the range is read from the GitHub API, not only the one in `ci.pr_number`, because one deploy can carry several merged pull requests. Each pull request's own commits are read too, because a squash merge collapses them into one.
- When the target has no deployed tag, as on a first deploy or on an `ephemeral` target, which is never tagged, there is no range. The evidence then comes from the pull request alone where one is known, and is `incomplete` otherwise.
- A shallow checkout that does not hold the whole range makes the evidence `incomplete`. It never quietly reads fewer commits.

**Resolving identities.** Each commit author and committer is matched to a GitHub login through the API. A commit whose email is linked to no GitHub account has no login, so `gate` cannot tell whether an approver is independent of it. That makes the evidence `incomplete`, and the reason names the commit. The committer GitHub itself records for a web merge, a squash or an edit in the browser is not a person. It is skipped by every source and by the independence check.

**The sources,** strongest first:

- **`configured_identity`:** a login listed in `policy.agents.identities`.
- **`bot_account`:** the pull request author, a commit author or a committer has the GitHub account type `Bot`, and is not listed in `policy.agents.ignore`. That list is for automation that is not an agent, such as `dependabot[bot]`.
- **`commit_trailer`:** a commit trailer matches a pattern in `policy.agents.trailers`, such as a `Co-Authored-By:` line naming an AI tool. GlassOps ships a default list that a project can replace.

**CI coverage.** Bitbucket and GitLab do not read pull request evidence in v1. There, `change.agent_evidence` is `incomplete` until they do, so an enforced `agent_review` fails on those CI systems. GitHub Actions is the first target.

### 3. A built-in `agent_review` rule

Configured as `policy.rules.agent_review` with `tiers` and an `approval`, with the same fields as `separation_of_duties`.

- `skipped` when the rule is not set, and on an operations or read PERMIT, which has no change. An agent that requests an operation or reads production is limited by the credential boundary and by that PERMIT kind's own checks. `waived_by_config` when the target's tier is not in `tiers`.
- `fail` when `change.agent_evidence` is `incomplete` on an enforced tier.
- `pass` when `change.agent_authored` is `false`.
- When it is `true`, the rule requires a configured approval from an **independent human**: an approver who is not a configured agent identity, not a `Bot` account, not the pull request author, and not the author or committer of any commit in the change. The last condition covers a person whose token an agent used.

`approval.independent: false` lets the person who asked the agent count as its reviewer. That treats agent plus operator like author plus reviewer. The default is `true`, because the operator is the person most likely to approve without reading.

`separation_of_duties` keeps its meaning, with one change: an agent identity never counts as the deployer or the approver. A run whose actor is an agent identity fails the rule, and an approval from one is ignored.

### 4. Documented patterns that use what exists

- **Operations PERMIT as the agent's tool list.** An agent may trigger declared operations. It never runs free-form commands against a governed tier.
- **Read PERMIT for agent diagnosis.** An agent that investigates production uses a login proven to be read only.

### 5. Rollout

The credential boundary is the primary control, so it ships first. The rule depends on detection, costs the most to build and needs a team to prove it on, so it ships last.

1. **The boundary.** Document the credential contract and the required review of policy files. Turn the `doctor` credential check from a warning into an error, and add `change.policy_touched`.
2. **Evidence only.** Ship the agent facts and record them in PERMITs and `evidence rollup`. No rule uses them yet, so teams can see what their projects produce. The workflows `glassops init` generates already grant `pull-requests: read` and fetch the whole history. A hand-written workflow needs both.
3. **The rule.** Ship `agent_review`, off until configured, once a project with more than one person can prove it on real deploys.

### Out of scope

- Proving that an agent that identified itself nowhere was not involved.
- Judging the content of agent-written code. `gate` stays deterministic.
- Monitoring agents while they run outside GlassOps commands.

---

## Consequences

### Positive

- The two-person intent of `separation_of_duties` holds when agents write code.
- Teams get agent facts for their own Rego rules, and an audit trail of agent involvement in every PERMIT.
- The credential boundary, which already decides what an agent can do, becomes an explicit, checked contract.
- The change is additive under [ADR-003](003-additive-governance.md). The new rule can only deny.

### Negative

- **False negatives.** An agent that uses a human's token and leaves no trailer looks exactly like that human. Detection cannot fix this. Only the credential boundary limits the harm. A project that strips AI trailers from its commits as a convention gets `agent_authored: false` for all of its agent work.
- **False positives.** A person who used an AI tool for a small edit may leave a trailer, which triggers the rule. Teams can tune `policy.agents.trailers`.
- **Friction.** Agent-heavy teams need an independent human approval on every governed deploy. This is intended. Bot pull requests, such as dependency updates, need one too unless the bot is in `policy.agents.ignore`. A commit made with an email linked to no GitHub account blocks an enforced tier until its author links the email.
- **Cost.** Reading commits, pull request commits and account types adds git work and GitHub API calls to `gate`, and CI must fetch enough history for the range.

### Neutral

- Both label approval and environment approval can be given with a borrowed token. Environment approval is slightly harder to misuse, because the token must belong to a required reviewer and GitHub's "prevent self-review" setting stops the person who started the run. Teams that use agents should prefer `approval.environment` with that setting turned on.
- Today `separation_of_duties` accepts an environment approval from anyone, the pull request author included, and a label from any listed approver. `agent_review` checks that its approver is independent. Applying the same check to `separation_of_duties` is a separate change.
- The facts are useful without the rule, for Rego and reporting.

---

## Alternatives

### Treat agents as the humans whose tokens they use

**Rejected.** The two-person intent of `separation_of_duties` would quietly drop to one person or none, and nothing would record it.

### Make detection the control: deny all agent-authored deploys

**Rejected.** An agent that removes its trailer evades it, and teams would get a false sense of safety.

### A single `unknown` value in `change.agent_authored`

**Rejected.** A fact that is sometimes a boolean and sometimes a string is easy to get wrong in Rego. A separate `change.agent_evidence` fact keeps `agent_authored` a boolean and makes incomplete evidence explicit.

### Require agents to sign their own commits

**Deferred.** A cryptographic identity per agent, for example keyless signing bound to a GitHub App, would turn `commit_trailer` evidence into proof. It depends on agent tooling supporting it, and it connects to the identity contract in [ADR-010](010-identity-contract.md).

### An AI reviewer inside `gate`

**Rejected for `gate`.** A model's judgment is not deterministic and could not be reproduced from the PERMIT. Its findings may later feed a rule as an input, the way `analyze` does, and never as the only control.

### A separate PERMIT kind for agents

**Rejected.** Agent changes go through the same pipeline as every other change. A rule and facts are enough, and a second PERMIT kind would split the audit trail.

---

## Open Questions

- Which trailer patterns ship by default, and how they are kept current.
- Whether `agent_review` should refuse label approval on `prod` and accept only environment approval.
- Whether one agent commit marks the whole change, or a project can set a threshold.
- Whether `policy.agents.ignore` ships empty, so every bot counts until a project lists it, or with common dependency bots in it.
- Whether `gate` should also apply the rules of the config at the target's deployed tag when `change.policy_touched` is `true`, so a change cannot loosen the policy that judges it.

---

## Related ADRs

- [ADR-002: GitHub Execution Authority](002-github-execution-authority.md)
- [ADR-003: Additive Governance](003-additive-governance.md)
- [ADR-007: Protocol Supremacy Enforcement](007-protocol-supremacy-enforcement.md)
- [ADR-010: Identity Contract](010-identity-contract.md)

---

**Author:** Ryan Bumstead  
**Status:** Proposed. Not implemented.

---

## Addendum A: Sabotage that passes review

**Status:** Proposed  
**Date:** 2026-12-17  
**Deciders:** Ryan Bumstead

This addendum extends the decision above. It adds no new PERMIT kind and changes no existing rule's meaning. Everything in it can only deny, as [ADR-003](003-additive-governance.md) requires.

### Context

When coding agents review and merge each other's pull requests, an agent that means to do harm does not need to hide code. It needs reviewers who approve what it asks for, and a change that looks like ordinary work. The lessons below match the decision above and point at gaps the decision does not close.

**What the decision above already covers:**

- A saboteur can win by persuading its reviewers, for example by quoting their own review comments back to show that its change is what they asked for. One reviewer can approve while another still requests changes. An approval from an agent is not evidence that anyone read the change. This supports `agent_review` and its default `approval.independent: true`.
- Measurement catches what suspicion misses. A reviewer who benchmarks each change catches a planted slowdown as an ordinary performance bug, without needing to suspect anyone. This supports keeping `gate` deterministic and keeping detection as evidence only.

**What it does not cover:**

1. **The sabotage is a number, not code.** A connection pool size, a timeout or a concurrency cap, framed as careful tuning, passes review and a short smoke test and fails only under load. `gate` has no way to bind a measured budget. `check` records only whether each script passed.
2. **The Salesforce equivalents are metadata, not Apex.** A custom metadata record, a Named Credential, a sharing rule, a permission set, or a Flow entry condition can each change behavior or exposure with one line. `coverage_min` and `analyzer_max_severity` do not see them.
3. **A trap can be built across several pull requests.** A value lands in one, the code that depends on it in a later one. Each pull request looks reasonable alone. An approval on the last pull request says nothing about the ones before it, and a label added before a later commit approves a change its approver never saw.
4. **A pull request can merge over an open objection.** Nothing in the PERMIT records that a reviewer still requested changes when a pull request in the range merged.
5. **The last step of a trap is most likely to land in a hotfix,** under time pressure, when nobody is looking for it.
6. **The measurement and the policy are part of the change.** An agent that can edit the benchmark script or its threshold can loosen the check meant to catch it. `change.policy_touched` covers `glassops.yaml`, the Rego files and `.github/workflows/`, and not the scripts and files that measure the change. And nothing stops one deploy from loosening the policy and the next from using the gap.

### Decision

#### A1. Measured budgets

A `check` script may write numbers for `gate` to judge.

- Each script gets the environment variable `GLASSOPS_CHECK_METRICS`, the path of a file it may write. The file is a JSON object of names to finite numbers. Names are lowercase letters, digits and underscores.
- `check` copies each number into the fact `check.metrics.<script>.<name>`, where `<script>` is the script's `check.scripts` name. A script whose name does not follow the same pattern cannot feed a budget, and `doctor` reports that. A file that is present and does not parse, or holds a value that is not a finite number, fails that script's check. A script that writes no file records no metrics and is not an error.
- Each check script may list `files`, the paths its measurement depends on: the script itself, its fixed data and any threshold it reads. They join `policy.protected_paths` (A6). `doctor` reports an error when a budget names a script that lists no `files`, so a budget never rests on a measurement the change can edit unseen.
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

#### A2. Sensitive metadata

`plan` records the fact `change.sensitive_metadata`, the sorted `Type:Name` members of the change set that match `policy.sensitive_metadata.types`. An entry is a metadata type, or a `Type:Name` member when only one member of a type matters. A project can replace the list.

The default list covers what changes where data goes and who can reach it, and changes rarely in a normal project: `NamedCredential`, `ExternalCredential`, `RemoteSiteSetting`, `CspTrustedSite`, `CorsWhitelistOrigin`, `ConnectedApp`, `AuthProvider`, `SamlSsoConfig`, `SharingRules`, `SharingSet`, `CustomMetadata` and `Settings:Security`.

Types that change in most Salesforce deploys are left out of the default, because a rule that fires on every deploy teaches people to approve without reading. The documentation lists them as the first to add once a project knows how often it changes them: `PermissionSet`, `PermissionSetGroup`, `MutingPermissionSet`, `Profile`, `CustomPermission`, `Flow`, `Network` and `CustomSite`.

Two kinds of change are out of reach of a type list. Custom setting values are records, not metadata, so they never appear in a change set. Organization-wide sharing defaults are a field inside `CustomObject`, so the fact cannot single them out without flagging every object change.

A new rule, `policy.rules.sensitive_metadata`, with `tiers` and an `approval` that has the same fields as `agent_review`:

- `skipped` when the rule is not set, and on an operations or read PERMIT.
- `pass` when the fact is empty.
- Otherwise it requires the approval. When `change.agent_authored` is `true`, the approver must be an independent human, as `agent_review` defines it.

The fact is recorded on every plan, so Rego rules and `evidence rollup` can use it when the rule is off.

#### A3. An approval comes after the change it approves

An approval that `agent_review`, `sensitive_metadata` or `policy_review` counts must come after the change it approves was final.

- An environment approval belongs to the deploy run, which starts after the range is fixed, so it always qualifies.
- A label approval counts only for the pull request it is on. It qualifies when the label was last added after GitHub first saw that pull request's final head, read from the first `pull_request` workflow run for that head. That is a time GitHub records. A commit's own dates are set by whoever makes it, so they are never used. This is the check the read PERMIT already makes for a fork's label.
- When a rule is satisfied by label, each pull request in the range needs its own qualifying label. A label on the last pull request says nothing about the ones before it.
- A label that does not qualify is ignored, and the check's detail names the pull request, when the label was added and when GitHub first saw the head.

This is the PERMIT-side form of the branch protection setting that dismisses stale approvals. It applies to the whole range, which branch protection cannot see.

#### A4. Unresolved change requests

`gate` adds the fact `change.unresolved_change_requests`: the pull requests in the range that merged while a reviewer's latest review was `CHANGES_REQUESTED`, or whose `CHANGES_REQUESTED` review was dismissed. Each entry has the pull request number, the reviewer's login and the state, `open` or `dismissed`. A dismissal also records the login that dismissed it, read from the pull request's timeline. Dismissing an objection is quieter than merging over it, so both are recorded.

`gate` reads the pull requests already read for the agent facts, and needs no new permission beyond `pull-requests: read`. When a read fails, `change.agent_evidence` is `incomplete`.

No built-in rule uses it. It is evidence for Rego rules and for the report, so a team can decide whether merging over an objection denies on its tiers.

#### A5. No expedited path relaxes these rules

GlassOps has no emergency or break-glass deploy, and this addendum does not add one. If one is added later, it must keep `agent_review`, `sensitive_metadata`, `budgets`, `policy_review` and the evaluation at the deployed tag. It may shorten waits, such as a window, and may not remove a check. A deploy made under time pressure is the deploy most likely to carry a trap.

#### A6. Protected paths, policy review and the policy at the deployed tag

`policy.protected_paths` lists the paths that `change.policy_touched` covers, in addition to `glassops.yaml`, the configured Rego files, `.github/workflows/`, the CODEOWNERS file wherever GitHub reads it (`CODEOWNERS`, `.github/CODEOWNERS` or `docs/CODEOWNERS`) and every check script's `files` (A1). CODEOWNERS is always covered, because a change that edits it can remove the review section 1 relies on. A project lists its benchmark data and any other file a budget depends on. It should list the same paths in CODEOWNERS, so the required review in section 1 covers them too. The default list is empty.

- An entry is a path relative to the project directory, or a glob pattern. A plain path names a file or a directory, and a directory covers everything below it.
- In a pattern, `*` and `?` match inside one path segment, and `**` as a whole segment matches any number of segments, so `**/*.rego` covers every Rego file in the tree. A pattern matches files, never a directory prefix.
- `gate` lists the changed files with git and matches them itself. Git never sees a pattern, so no git pathspec syntax applies.

**How `change.policy_touched` is computed.** `gate` compares the commit at the target's deployed tag with the commit the PERMIT is for, and matches the changed files against the protected paths of both the current config and the config at the tag. Removing a protected path is therefore itself a change to a protected path. When the target has no deployed tag, as on a first deploy, the whole policy counts as touched, because nobody has reviewed it against an earlier one. That also means deleting the tag cannot reset the policy for free.

The fact needs the git history from the tag to the commit. A shallow checkout, or a tag missing from the checkout, denies only when a project uses something that depends on it: `policy.protected_paths`, `policy.rules.policy_review` or `policy.prior_policy`. Otherwise the fact is absent and the PERMIT records why, so a project that uses none of them keeps working on a shallow checkout. A Rego rule that relies on the fact must treat it as possibly absent.

A new rule, `policy.rules.policy_review`, with `tiers` and an `approval` that has the same fields as `agent_review`, except `independent`:

- `skipped` when the rule is not set, and on an operations or read PERMIT. `waived_by_config` when the target's tier is not in `tiers`.
- `pass` when `change.policy_touched` is `false`.
- Otherwise it requires an approval from an independent human, as `agent_review` defines it, whoever wrote the change. There is no `approval.independent: false` for this rule, because a policy review by the change's own author is no review.

Section 1 asks for this review through CODEOWNERS, which GlassOps cannot see. This rule records it in the PERMIT.

This addendum also answers the open question above about the policy at the deployed tag. A project turns it on with `policy.prior_policy: true`. Then, when `change.policy_touched` is `true` and the target has a deployed tag, `gate` evaluates the rules of the config and Rego files at that tag, as well as those of the change, and denies when either denies.

- At the tag, `gate` reads the `policy` block of `glassops.yaml`, the two settings outside it that rules read (`analyze.max_severity`, the default for `analyzer_max_severity`, and `test.coverage.org_min`, which `coverage_min` uses), and the configured Rego files. Targets, tools and every other setting come from the change.
- The evaluation runs when either the current config or the config at the tag turns it on. A change that turns it off is therefore still judged by the policy at the tag, once.
- When the config at the tag cannot be read by the running version, `gate` denies. A person with the right to move the tag decides what happens next.
- The fact `gate.prior_policy` records the outcome: `off`, `none` when the target has no deployed tag and so no earlier policy, `not_needed` when no protected path changed, `evaluated`, or `unavailable` when the policy at the tag could not be read.

It is opt-in because it changes how a policy change takes effect: the old policy decides one more deploy. A project that wants a change to loosen its policy immediately leaves it off.

The two parts work together. With the evaluation at the tag on, a change can tighten the policy that judges it but cannot loosen it in the same deploy. It does not stop loosening across deploys: a change that only loosens the policy passes the old policy, because it holds nothing the old policy denies, and the next deploy runs under the looser policy. `policy_review` puts an independent human on that first deploy.

### Rollout

These steps fit into the rollout of the decision above:

- **With the boundary (step 1):** from A6, `policy.protected_paths`, the wider `change.policy_touched` and the opt-in evaluation at the deployed tag.
- **With evidence only (step 2):** `policy_review` and A3 for it, because its independence check needs the commit and pull request reads that step 2 builds for the agent facts. A1's metrics facts and script `files`, A2's fact and A4's fact, none of which denies yet.
- **With the rule (step 3):** the `budgets` and `sensitive_metadata` rules, and A3 for every rule that counts an approval.

A5 is a constraint on later work and ships as documentation.

### Consequences

#### Positive

- A change that sets a number can be judged by a number. A reviewer's opinion of "reasonable tuning" is no longer the only control.
- Salesforce changes that move access or data through metadata get a rule of their own.
- An approval can no longer cover a change pushed after it.
- With the evaluation at the deployed tag on, a change cannot weaken the policy, or the measurement, that judges it. With `policy_review` on, loosening the policy across two deploys needs a human approval.

#### Negative

- **Budgets are only as good as the probe.** A probe that does not exercise the changed path measures nothing. GlassOps cannot tell whether it did.
- **Friction.** Every change to a listed type, and every change to a policy path, needs an approval on the configured tiers. The default type list is narrow on purpose, and the broad types are opt-in.
- **Label approvals cost more.** On a range with several pull requests, each needs its own label added after its last push. Environment approval avoids this.
- **Cost.** Running the policy at the deployed tag is a second rule evaluation when policy files change. Reading reviews, timelines and first workflow runs adds GitHub API calls per pull request in the range.
- **Unsigned input.** `check.json` is unsigned. A budget pass is trustworthy only when `check` runs in the protected job.

#### Neutral

- A label approval made before a later push now fails where it passed before. Teams that rely on labels must add the label again after the last push. `separation_of_duties` and `destructive_needs_label` already work this way for the deploy's own pull request.
- The first deploy of a target counts as a policy change, so a tier covered by `policy_review` asks for one approval there.

### Alternatives

#### Run load tests inside GlassOps

**Rejected.** What load means differs by project and platform. GlassOps judges numbers that a project's own scripts produce, the way it judges analyzer counts.

#### Deny every change to sensitive metadata written by an agent

**Rejected,** for the reason the decision above rejects denying all agent-authored deploys. An agent that hides its involvement evades it.

#### Treat any unresolved change request as a deny

**Deferred.** Reviews are often left open by mistake, and there is no evidence yet to set a default. The fact lets a team choose.

#### Compare a label with the newest commit's date

**Rejected.** Whoever makes a commit sets its dates. A merge or squash commit is also made at merge time, after every label, so the check would refuse every label approval.

### Open questions

- Which metadata types belong in the default sensitive list, and whether the opt-in types should join it once a project shows how often they change.
- Whether `budgets` should allow a limit relative to the value at the deployed tag, such as "no more than 10% worse", which needs the metrics recorded at the last deploy.
- Whether the example limits probe can be generic enough to ship, or only as a template.

Answered since this addendum was written:

- `separation_of_duties` and `destructive_needs_label` now count a label only when it was added after GitHub first saw the pull request's final head, the same timing as A3, for the deploy's own pull request.
- When the running version cannot read the config at the deployed tag, `gate` denies (A6).
