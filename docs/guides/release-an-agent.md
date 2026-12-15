# Release an agent as a new version

A classic Agentforce agent serves from one active version. A change deployed straight to that version changes what customers talk to at the moment the deploy lands, before anyone has tested it, and Salesforce refuses some of those changes with "Can't edit an active bot version". GlassOps can release an agent change as a new version instead. The new version is deployed inactive while the old one keeps serving. The agent's tests run against the new version. Only when they pass does one activation call switch the agent over.

This page covers the Salesforce provider and classic agents. An Agent Script agent, one with an `aiAuthoringBundles` folder or `agentDSLEnabled` set to true, is refused.

## Prerequisites

- The agent in source: its `bots/<Agent>` folder with the Bot file and exactly one `*.botVersion-meta.xml`, the planner bundle the version names, and the topics (`genAiPlugins`) and actions (`genAiFunctions`) the planner and topics name.
- The agent user's username. That user needs the `AgentforceServiceAgentUser` permission set. Without it, Salesforce refuses the Bot deploy with "User doesn't have access to agent".
- The deploy login can read `BotDefinition` and `BotVersion`, call the Connect REST API and run agent tests.
- `plan` runs with `--target`, and the target's login is available to `plan`.

## Installation

Nothing extra. GlassOps calls the activation and agent test endpoints through `sf api request rest`, which is in the GlassOps image.

## Usage

Name the agent under its target. The key is the agent's API name:

```yaml
targets:
  prod:
    id: $SF_PROD_ORG_ID
    tier: prod
    auth: { method: jwt, username: $SF_PROD_USERNAME, client_id: $SF_CLIENT_ID, key: $SF_JWT_KEY }
    agents:
      Shop_Agent: { user: $SHOP_AGENT_USER }
```

`user` is the agent user's username, or a `$VAR` that holds it. `release` is optional and `switch` is its only value.

Then run the usual steps with the same target:

```bash
glassops plan --target prod
glassops validate --target prod
glassops gate --target prod
glassops deploy --target prod
glassops verify --target prod
```

A plan for the agent must be made with `--target`. A plan made without it would deploy the change over the serving version, and `gate` denies it.

## What `plan` writes

`plan` finds each configured agent's components in the source. An agent is changed when any of them is in the change set. For a changed agent, `plan` logs in to the target, reads the agent's versions, and writes the next version into `.glassops/plan/agents/<Agent>/`:

| Component | In the plan's copy |
|---|---|
| Bot | The same file, with `botUser` set to a placeholder. The real username is filled in by `validate` and `deploy` and is in no plan file |
| BotVersion | `v<next>`, where next is one more than the highest version on the target. A `status` in the source file is set to `Inactive`, so the copy never arrives active |
| Planner, topics, actions | Copied under new API names: the source name without a trailing `_v<digits>`, then `_v<next>`. `Shop_Hours` and `Shop_Hours_v1` both become `Shop_Hours_v4` for version 4. Labels stay the same |
| Agent tests | Each `AiEvaluationDefinition` whose subject is the agent, with `subjectVersion` set to `v<next>` and the topic and action names in its `topic_sequence_match` and `action_sequence_match` expectations changed to the new names |

Two source names that would get the same new name, such as `Shop_Hours` and `Shop_Hours_v1`, stop `plan` with a message that names both. Every action is copied, not only the ones that changed. An action changed in place would change the serving version too, because both versions would use it.

The agent's components leave the main manifest. `plan.json` gets an `agents` list with, for each agent, `bot`, `target`, `from_version` (the active version, 0 for none), `to_version`, `release`, `user_sha256` (the SHA-256 of the username), `dir` and `tests`. A failed login or read stops `plan` and names the agent. The username is in no plan file and no PERMIT, but its SHA-256 is, so anyone who can guess the username can confirm it.

Warnings can come with it:

- An agent component in the change set that no configured agent uses deploys in place, as before. `plan` lists it.
- An agent component deleted from the source is not deleted from the target, because an older version may still use it. This holds on a target with agents even when no agent changed. `plan` lists it in the fact `agents.not_deleted`.
- An agent with no agent test in the source is switched to without a test. `plan` names it.

## What `validate` and `gate` check

`validate` resolves each agent's user and refuses a username whose SHA-256 is not the plan's. It refuses a target other than the one `plan` read, because the version numbers hold only there. It then validates the change set and the agent copies together. The agent tests are left out, because they name the new version and Salesforce refuses a test whose version is not on the target yet.

`gate` copies the plan's `agents` list into the PERMIT and adds these checks:

| Check | Denies when |
|---|---|
| `agents.plan` | The change set changes a configured agent in place, or deletes an agent component, because the plan was not made with `--target` or the config changed since |
| `agents.target` | The plan releases an agent on another target |
| `agents.user` | The agent's user is not configured, its variable is not set, or its SHA-256 is not the plan's |
| `agents.version` | The active version on the target is not the plan's `from_version`, or a version at or above `to_version` exists. Someone changed the agent after `plan`. With `--no-connect` this check is skipped and `deploy` reads the versions again |

## What `deploy` does

`deploy` requires the PERMIT's `agents` to equal the plan's. Before it deploys anything, it reads each agent's versions again and refuses with exit 2 when the active version is not the plan's `from_version` or a version at or above `to_version` exists, so it never overwrites a version someone else made. After the deploy passes, for each agent in turn:

1. It reads the agent's versions. The new version must be there and inactive, and the version that was active at `plan` must still be active.
2. It deploys the agent's tests on their own, with no Apex tests run, now that the new version is there.
3. It runs the agent's tests against the new version. A test that fails, cannot run or cannot be deployed stops here. The old version keeps serving and nothing was switched.
4. It activates the new version with one call to `/connect/bot-versions/<Id>/activation`.
5. It reads the versions again until the new version is active.

When the switch fails, `deploy` makes the old version active again if no version is active. When it cannot read which version is active, it does not guess: it exits 6 so a person checks. When an agent does not switch, `deploy` stops there, and later agents stay deployed and inactive, each with a `skipped` check. The tag `glassops/deployed/<target>` moves only after every agent reads active, so after any failure the next plan includes the agent change again.

| Exit | When |
|---|---|
| `0` | Every agent switched |
| `1` | A test failed, or the switch failed and the old version serves |
| `6` | The switch failed and the old version could not be made active again, or the active version could not be read. The agent may have no active version. A person must act |

The facts `deploy.agent.<Agent>.switched`, `tests_run`, `tests_failed` and `tests_deploy_id` record the outcome.

`verify` adds the agent copies, except the tests, to the members it checks. The check `verify.agents` passes when each agent's active version is its `to_version` and the deploy of its tests succeeded and lists every test. That deploy is not counted in `verify.foreign_deploys`.

## Rolling back

The old version stays on the target, so a rollback is one activation call. Find the version's Id:

```bash
sf data query --target-org prod --query "SELECT Id, VersionNumber, Status FROM BotVersion WHERE BotDefinition.DeveloperName = 'Shop_Agent'"
```

Then activate it:

```bash
sf api request rest "services/data/v66.0/connect/bot-versions/<Id>/activation" --method POST --body '{"status":"Active"}' --target-org prod
```

Then plan and deploy the source you want serving, so the source and the target agree again.

## Limits

- Apex classes, flows and prompt templates behind an action are not versioned. They go live when the deploy lands, for every version of the agent, the serving one included. Release a change to them as you would any Apex or flow change.
- A full plan includes every agent component, so it makes a new version of every configured agent each time.
- Old versions stay on the target. GlassOps deletes none. In a scratch org 40 versions of one agent deployed without a limit, and a Salesforce release note from 2024 gives 20 versions per agent. Check the limit in your own org.
- New sessions pick up the switched version within about a minute. Sessions already open keep the version they started with.
- A release deploys the agent's tests under their own names, pointed at the new version. After a rollback they still point at the newer version.
- Agent tests compare exact names, and `bot_response_rating` is judged by a model, so a test can fail on a reworded answer.

## What was tested

The plan copy, the merged metadata folder, the switch and its failure handling are covered by unit tests with a fake `sf`. The way the platform behaves, including versions deployed inactive, agent tests on an inactive version, the activation call and how long the switch takes, was measured in scratch orgs before the build. The built image then ran `plan`, `validate`, `gate`, `deploy` and `verify` in a scratch org for two releases in a row, v1 to v2 and v2 to v3, each switching in about 2.3 seconds. A third release with a failing agent test left the old version serving and exited 1, and running that deploy again was refused before anything was deployed.
