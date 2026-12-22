# Rego rules

> **Opt-in, since v1.1.0.** Without `policy.rego` in `glassops.yaml`, `gate` runs only its built-in rules. See [what is in which release](releases-and-licenses.md#what-is-in-which-release).

The built-in rules in [PERMIT and rules](permit-and-rules.md#the-v1-rules) cover the common cases. When you need a rule of your own, `gate` can run [Rego](https://www.openpolicyagent.org/docs/latest/policy-language/) policies after them. A Rego rule can only add a denial. It can never turn a failed built-in rule into a pass.

GlassOps does not evaluate Rego itself. It runs the separate program `opa`, which is in both GlassOps images (see [Releases, images and licenses](releases-and-licenses.md#tools-in-the-images)). A working example with tests is in [`examples/rego`](https://github.com/glassops-platform/glassops/tree/main/examples/rego).

---

## Turn it on

List the Rego files in `glassops.yaml`. Relative paths are resolved against the project directory.

```yaml
policy:
  rego:
    files: [policy/deploy.rego]
```

`gate` then runs this for the target it checks, after the built-in rules:

```bash
opa eval --format json --input <facts file> --data policy/deploy.rego data.glassops.deny
```

An ephemeral target gets the automatic PERMIT and its rules are not run, so Rego is not run for it either.

---

## What your policy sees

The input is the facts document that `gate` builds and also writes to `.glassops/facts.json`:

```json
{
  "schema": "glassops.facts/v1",
  "facts": { "target.tier": "prod", "salesforce.profiles": ["Admin"] }
}
```

These are the same facts the built-in rules read, such as `target.tier`, `target.kind` (with `target.kind_source` set to `declared` when `gate --no-connect` took the kind from the config), `ci.event`, `ci.actor`, `ci.labels`, `ci.labels_after_head`, `change.destructive_count` and the component lists the provider records, such as `salesforce.apex_classes`, `salesforce.permission_sets` and `salesforce.profiles`. Run `gate` once and read `.glassops/facts.json` to see what your project produces.

The facts come from `gate` alone. A result file or a change set file cannot add a `ci.`, `target.`, `change.` or `gate.` fact, so a policy can trust them.

### The policy touched facts

For a deploy PERMIT on a target that is not ephemeral, `gate` reads git and sets these facts. They say whether the deploy changes a policy file, see [`policy.protected_paths`](config.md#policyprotected_paths).

| Fact | Meaning |
|---|---|
| `change.policy_touched` | `true` when the deploy changes a protected path, or when the target has no deployed tag |
| `change.policy_touched_files` | The files that matched, sorted, at most 100 |
| `change.policy_touched_count` | The true number of files that matched |
| `change.policy_base` | The commit the target's deployed tag pointed at. Absent when there is no tag |

**These facts may be absent.** Operations PERMITs, read PERMITs and ephemeral targets never get them. A deploy does not get them when `gate` cannot read the git history. A rule that reads `input.facts["change.policy_touched"]` is then undefined, and an undefined condition does not deny. Write the rule so that absence is handled. This one denies a prod deploy that touches policy files unless the project's own label is on the pull request, and denies when the fact is missing:

```rego
package glassops

import rego.v1

policy_reviewed if "policy-reviewed" in input.facts["ci.labels"]

deny contains {"rule": "policy_change", "detail": "the deploy changes policy files and has no policy-reviewed label"} if {
	input.facts["target.tier"] == "prod"
	input.facts["change.policy_touched"] == true
	not policy_reviewed
}

deny contains {"rule": "policy_unknown", "detail": "gate could not tell whether the deploy changes policy files"} if {
	input.facts["target.tier"] == "prod"
	not input.facts["change.policy_touched"] == true
	not input.facts["change.policy_touched"] == false
}
```

### The prior policy facts

With [`policy.prior_policy`](config.md#policyprior_policy), `gate` also sets these facts for every deploy PERMIT on a target that is not ephemeral.

| Fact | Meaning |
|---|---|
| `gate.prior_policy` | `off` when neither config turns it on, `none` when there is no deployed tag, `not_needed` when the tag exists and no protected path changed, `evaluated` when the tag's policy was read and run, `unavailable` when it could not be read or prepared. `unavailable` always comes with a deny |
| `gate.prior_policy_commit` | The full SHA the tag pointed at. Set with `evaluated` and `unavailable` |
| `gate.prior_policy_config_sha256` | The sha256 of the config file at the tag, hashed as the PERMIT's `config_sha256` is, so it matches the PERMIT of the deploy that moved the tag. Set when that file was read |

**These facts are absent** for operations PERMITs, read PERMITs and ephemeral targets. The Rego files named by the config at the tag run from a temporary directory that holds only the listed files.

The `policy-reviewed` label is only an example. Use whatever your project accepts as a review. `ci.labels` holds every label on the pull request, including one added before its final commit. `ci.labels_after_head` holds only labels added after it, but only for the labels the built-in label rules count. A label is weak evidence, so pair it with CODEOWNERS and branch protection, see [The credential contract](../guides/deploy-with-github.md#the-credential-contract).

---

### The agent facts

With [`policy.agents.evidence`](config.md#policyagents) on, `gate` sets these facts for a deploy or policy PERMIT on a target that is not ephemeral.

| Fact | Meaning |
|---|---|
| `change.agent_authored` | `true` when a commit or a pull request shows a coding agent. With `incomplete` evidence, `false` means only that none was found in what `gate` read |
| `change.agent_evidence` | `complete` or `incomplete` |
| `change.agent_reasons` | Why the evidence is incomplete, see [the reasons](permit-and-rules.md#agent-provenance). Empty when it is complete |
| `change.agent_commits` | How many commits show an agent. A squash commit and the commits it folds all count |
| `change.agent_commits_scanned` | How many commits `gate` read |
| `change.agent_pull_requests` | The numbers of the pull requests it read, at most 50 |
| `change.agent_identities` | The logins and trailer values found, at most 50 |
| `change.agent_sources` | How they were found: `configured_identity`, `bot_account` or `commit_trailer` |

**These facts are absent** when the setting is off, and for operations PERMITs, read PERMITs and ephemeral targets. No built-in rule reads them.

This rule asks for a label on a `prod` deploy that shows an agent, or whose evidence is not complete. It reads the evidence first, so an absent fact denies too. It is [`examples/rego/agent-evidence.rego`](https://github.com/glassops-platform/glassops/blob/main/examples/rego/agent-evidence.rego), with its tests next to it:

```rego
package glassops

import rego.v1

people_only if {
	input.facts["change.agent_evidence"] == "complete"
	input.facts["change.agent_authored"] == false
}

deny contains {"rule": "agent_change_needs_label", "detail": "a change with agent work, or with incomplete evidence, needs the agent-reviewed label on prod"} if {
	input.facts["target.tier"] == "prod"
	input.facts["permit.kind"] == "deploy"
	not people_only
	not "agent-reviewed" in object.get(input.facts, "ci.labels", [])
}
```

Do not build your only control on these facts. An agent that hides leaves `change.agent_authored` at `false` with `complete` evidence. What an agent can reach decides what it can do, see [The credential contract](../guides/deploy-with-github.md#the-credential-contract).

### The permit kind

Every PERMIT carries `permit.kind` in the facts. It is `deploy`, `operations`, `read` or `policy`. A rule written for deploys should say so, because a [policy PERMIT](permit-and-rules.md#policy-permit) is judged by the same Rego files. This rule denies the tag move outright:

```rego
package glassops

import rego.v1

deny contains {"rule": "no_policy_move", "detail": "policy-only changes do not move the tag here"} if {
	input.facts["permit.kind"] == "policy"
}
```

The other facts of a policy PERMIT are `gate.kind` (`policy`), `plan.policy_only` and `gate.prior_policy`. A policy PERMIT has no plan, so rules that read `salesforce.*` facts or `change.destructive_count` see nothing.

### The test level facts

| Fact | Meaning |
|---|---|
| `permit.test_level` | The test level bound into the PERMIT, such as `RunLocalTests` |
| `permit.test_level_source` | `default` when the first level of the tier's list was used, `argument` when `--test-level` or `GLASSOPS_TEST_LEVEL` picked it |

GlassOps has no built-in rule on the level. This rule denies `RunRelevantTests` on tier `prod` unless the pull request has the label `relevant-tests-ok`:

```rego
package glassops

import rego.v1

deny contains {"rule": "relevant_tests_need_label", "detail": "RunRelevantTests on prod needs the relevant-tests-ok label"} if {
	input.facts["target.tier"] == "prod"
	input.facts["permit.test_level"] == "RunRelevantTests"
	not "relevant-tests-ok" in input.facts["ci.labels"]
}
```

`ci.labels` holds every label, including one added before the final commit, see the note on labels above. A label is weak evidence, so pair it with an environment approval.

---

## Write a rule

Declare `package glassops` and add entries to the `deny` set. Each entry is an object with a `rule` name and a `detail` text.

```rego
package glassops

import rego.v1

deny contains {"rule": "protected_profile", "detail": "the plan changes the Admin profile"} if {
	input.facts["target.tier"] == "prod"
	"Admin" in input.facts["salesforce.profiles"]
}
```

Each entry becomes a failed check named `rego.<rule>` in the PERMIT, and any entry denies the deploy. `gate` exits 1 for a denial. When the set is empty, the PERMIT gets one passing check named `rego`, whose detail names the files and the first 12 characters of a SHA-256 over their names and contents. That records which policy was in force.

A rule name starts with a letter or digit and holds only letters, digits, `_`, `.` and `-`, up to 100 characters. A detail is cut at 500 bytes, and email addresses in it are masked.

To name the recorded decision behind a rule, add `rego.<rule>` to [`policy.decisions`](config.md#policydecisions). The denied check then has it as its `decision`. The key `rego` covers the passing `rego` check and every rule without its own key.

---

## It fails closed

Rego never fails open. When `policy.rego` is set and any of these happens, `gate` still signs and writes a PERMIT, the PERMIT denies, and `gate` exits 2:

- `opa` is not on `PATH`.
- A file is missing or cannot be read.
- `opa` reports an error or runs longer than 2 minutes.
- `data.glassops.deny` is undefined or is not a set. A file with the wrong package name leaves it undefined, so it fails instead of passing quietly.
- An entry has no valid `rule`.

---

## Check it before `gate`

`glassops doctor` checks, when `policy.rego` is set, that `opa` is installed (`tool.opa`) and that the files load and define `data.glassops.deny` as a set (`policy.rego`).

To try your rules over made-up facts, run `opa` yourself. Name the files, because passing a whole folder also loads the sample inputs as data:

```bash
opa test examples/rego/deploy.rego examples/rego/deploy_test.rego
opa eval --format json --input examples/rego/facts-deny.json --data examples/rego/deploy.rego data.glassops.deny
opa eval --format json --input examples/rego/facts-pass.json --data examples/rego/deploy.rego data.glassops.deny
```

---

## Tested here, and not

- The evaluator is covered by unit tests with a fake `opa`. The example policy and its tests also run against a real `opa` 1.22.0, the version in the images, in a test that runs when `opa` is on `PATH`.
- A full `gate` run in a workflow on GitHub has not been proven yet.
