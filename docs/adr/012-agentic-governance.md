# ADR 012: Agentic Governance

**Status:** Proposed. Rollout steps 1 and 2 are built, step 3 is not  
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

`gate` adds the fact `change.policy_touched`, `true` when the change edits `glassops.yaml`, a configured Rego file or a file under `.github/workflows/`, so a project's own Rego rules can deny on it. [ADR 013](013-changes-that-pass-review.md) widens it to the CODEOWNERS files and a project's own protected paths.

### 2. Agent provenance facts

`gate` adds these facts to `facts.json` and the PERMIT:

| Fact | Meaning |
|---|---|
| `change.agent_authored` | `true` when the evidence shows agent involvement in the change |
| `change.agent_evidence` | `complete` when every source below was read, otherwise `incomplete` with the reason |
| `change.agent_commits` | How many commits in the change show agent involvement |
| `change.agent_identities` | The agent identities found |
| `change.agent_sources` | How each was found: `configured_identity`, `bot_account` or `commit_trailer` |
| `change.agent_reasons` | Why the evidence is incomplete, as a list of codes |
| `change.agent_commits_scanned` | How many commits were read |
| `change.agent_pull_requests` | The pull requests that were read |

They are off until a project sets `policy.agents.evidence: true`, because they cost API requests and a PERMIT that carries them is refused by an older GlassOps. The PERMIT holds them in its own field, `provenance`, because a PERMIT carries no other facts.

**Where the evidence comes from.** The facts are computed for a deploy PERMIT and for a policy PERMIT, which moves the deployed tag for a change to policy files. An operations or read PERMIT has no change, so it carries none of them.

- The change's commits are the git range the plan covers, from the target's deployed tag to the PERMIT's commit.
- Every pull request associated with a commit in the range is read from the GitHub API, not only the one in `ci.pr_number`, because one deploy can carry several merged pull requests. Each pull request's own commits are read too, because a squash merge collapses them into one.
- When the target has no deployed tag, as on a first deploy, there is no range. The evidence then comes from the commit and its pull requests alone, and is `incomplete`.
- An `ephemeral` target gets none of these facts. Its PERMIT is automatic, and no policy fact is computed for it.
- On a pull request run the change is that pull request, so only it is read.
- When the commit does not come from the deployed one, as when an older commit is deployed again, the deploy also undoes commits outside the range. The evidence is `incomplete`.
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
- When it is `true`, the rule requires a configured approval from an **independent human**: an approver who is not a configured agent identity, not a `Bot` account, not the pull request author, and not the author or committer of any commit in the change. The last condition covers a person whose token an agent used. The `policy_review` rule in [ADR 013](013-changes-that-pass-review.md) uses the same definition.

`approval.independent: false` lets the person who asked the agent count as its reviewer. That treats agent plus operator like author plus reviewer. The default is `true`, because the operator is the person most likely to approve without reading.

`separation_of_duties` keeps its meaning, with one change: an agent identity never counts as the deployer or the approver. A run whose actor is an agent identity fails the rule, and an approval from one is ignored.

### 4. Documented patterns that use what exists

- **Operations PERMIT as the agent's tool list.** An agent may trigger declared operations. It never runs free-form commands against a governed tier.
- **Read PERMIT for agent diagnosis.** An agent that investigates production uses a login proven to be read only.

### 5. Rollout

The credential boundary is the primary control, so it ships first. The rule depends on detection, costs the most to build and needs a team to prove it on, so it ships last.

1. **The boundary.** Document the credential contract and the required review of policy files. Turn the `doctor` credential check from a warning into an error, and add `change.policy_touched`.
2. **Evidence only.** Built for v1.10, together with the `doctor` checks of section 1 that need the configured agent identities. Ship the agent facts and record them in PERMITs and `evidence rollup`. No rule uses them yet, so teams can see what their projects produce. The workflows `glassops init` generates already grant `pull-requests: read` and fetch the whole history. A hand-written workflow needs both.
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

- Whether `agent_review` should refuse label approval on `prod` and accept only environment approval.
- Whether one agent commit marks the whole change, or a project can set a threshold.

Answered when step 2 was built:

- **Which trailer patterns ship by default, and how they are kept current.** A short list of the `Co-Authored-By` lines that coding tools write today, matched on the tool's address. Each has a test with a real example. A project replaces the list with `policy.agents.trailers`. A new default ships in a minor release and is named in its notes, because it changes what a project's own rules see.
- **Whether `policy.agents.ignore` ships empty.** It ships with five dependency and CI bots. Without them, most deploys of a project that uses Dependabot would read as agent work and hide the rest. A project replaces the list, and an empty list ignores none.

Answered in [ADR 013](013-changes-that-pass-review.md): whether `gate` should also apply the rules of the config at the target's deployed tag when `change.policy_touched` is `true`. It does, when a project turns it on.

---

## Related ADRs

- [ADR-002: GitHub Execution Authority](002-github-execution-authority.md)
- [ADR-003: Additive Governance](003-additive-governance.md)
- [ADR-007: Protocol Supremacy Enforcement](007-protocol-supremacy-enforcement.md)
- [ADR-010: Identity Contract](010-identity-contract.md)
- [ADR-013: Changes That Pass Review](013-changes-that-pass-review.md)

---

**Author:** Ryan Bumstead  
**Status:** Proposed. Steps 1 and 2 of the rollout are implemented. The `agent_review` rule is not.
