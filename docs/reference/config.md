# Configuration reference

`glassops.yaml` is optional. Without it, the commands use their defaults and the default [pipelines](../guides/run-a-pipeline.md#the-default-pipelines). The schema is [`schemas/config.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/config.json). It rejects keys it does not know, so a typo is an error. `glassops doctor` validates the file.

Secrets are never written in the file. A secret field names an environment variable with a `$VAR` value, and the value stays in your CI's secret store.

Beyond the schema, these rules are checked:

- Org Ids look like Salesforce org Ids, unless written as a `$VAR`.
- No two targets share an org Id.
- At most one target has tier `prod`.
- Every policy window names a time zone that exists, and its `from` and `to` differ.
- Every blackout has valid dates and ends on or after its start date.
- `policy.permit_ttl` is a duration from 5 minutes to 24 hours.
- `policy.permit.sign_wait`, when set, is `0` or a duration with a unit up to 2 hours.
- A separation of duties approval sets `environment` or `label`, and a `label` needs `approvers`.
- Every `environments.<name>.devhub` names a configured target.
- No pipeline step is empty.
- With provider `exec`, `exec.paths` lists at least one path.
- With `policy.permit.signing: sigstore`, both `identity` and `issuer` are set, and `repository` (when set) is `owner/name`.
- Every `telemetry.otlp.headers` value is a whole `$VAR` reference.
- An operation's `params` need its `run` written as a list. Every `{name}` placeholder in the list is declared under `params`, every param is used, and each param has at least one limit. A `pattern` compiles as RE2, and a `default` passes its own limits. See [Operation params](#operation-params).
- Every `tools.sf.plugins` entry is an npm package name with one exact version, such as `2.0.1`. A range is refused.
- The file stays inside the [YAML limits](verify-and-coverage-settings.md#yaml-limits): an alias that refers to itself is refused, and so are files nested deeper than 64 levels or expanding past 100000 values.

Names (targets, tiers, environments, pipelines) are lowercase letters, digits, `_` and `-`, starting with a letter.

## Top-level keys

| Key | Required | What it holds |
|---|---|---|
| `version` | yes | The schema version. Always `1` |
| `provider` | no | `salesforce` or `exec`. Detected from the project files when absent, except `exec`, which is never detected |
| `targets` | no | Orgs that changes go to, with their login |
| `policy` | no | Deploy windows, blackouts and the rules `gate` evaluates |
| `operations` | no | Named production commands that are not a deploy, run under an [operations PERMIT](permit-and-rules.md#operations-permit). See [`operations`](#operations) |
| `salesforce` | no | Salesforce provider settings |
| `environments` | no | Ephemeral environments that `env create` makes |
| `test` | no | Test levels and coverage minimums for `test` |
| `check` | no | Project scripts that `check` runs |
| `analyze` | no | Code Analyzer settings |
| `verify` | no | Settings for `verify`. See [Verify, coverage and YAML settings](verify-and-coverage-settings.md) |
| `exec` | no | The commands provider `exec` runs. See [The exec provider](exec-provider.md) |
| `telemetry` | no | Opt-in export of run spans to an OpenTelemetry collector. See [Pull request comment and OpenTelemetry export](pr-comment-and-telemetry.md#opentelemetry-export) |
| `report` | no | Settings for `report`. See [Pull request comment and OpenTelemetry export](pr-comment-and-telemetry.md#pull-request-comment) |
| `pipelines` | no | Named lists of steps for `run` |
| `tools` | no | sf plugins at exact versions that `glassops setup` installs. See [`tools`](#tools) |

### `version` and `provider`

```yaml
version: 1
provider: salesforce
```

### `targets`

One entry per org. The key is the target name that `--target` takes.

| Field | Meaning |
|---|---|
| `id` | What the login must land on (the [guard](cli.md#the-guard)), or a `$VAR` holding it. For Salesforce it is an org Id, 15 or 18 characters. For provider `exec` it is a plain Id that your `exec.describe` prints: letters, digits and `. _ : / -`, starting with a letter or digit, compared exactly |
| `tier` | A name that policy windows, rules and test levels key on. `prod`, `devhub` and `ephemeral` have fixed meaning in the guard |
| `kind` | Optional. `production`, `sandbox` or `scratch`, the kind of org this target must be. The guard refuses a login to an org of another kind, and `gate --no-connect` records it in the PERMIT as a declared kind. `prod` and `devhub` already need `production` and `ephemeral` already needs `scratch`, so on those tiers `kind` may only repeat that. Use it on a tier of your own, such as a `drill` target on a scratch org |
| `branch` | The git branch that deploys to this target. `plan --from auto` uses its merge base when the target has no deployed tag |
| `auth` | The login. See [Authentication](cli.md#authentication) |
| `logins` | Extra named logins to the same org, a map of name to an `auth` block. `auth` stays the default login. A name is a lower case letter, then lower case letters, digits, `_` or `-`. See below |
| `reserve` | Optional. The floor of daily API requests that must stay left for a read operation, `api_requests` as a share or a count. See [read operations](#read-operations-and-read-only-logins) |
| `plan.scope` | `full` or `delta`, for `plan --target` with this target. It wins over `salesforce.delta.enabled`. See [plan scope](cli.md#glassops-plan) |
| `agents` | Salesforce only. Classic Agentforce agents released as a new version, a map of the agent's API name to `user` (the agent user's username, or a `$VAR` that holds it, required) and `release` (`switch`, the only value). See [Release an agent as a new version](../guides/release-an-agent.md) |

A name under `environments` can also have an entry here, to set its `tier` or `plan.scope`. Its org Id and login still come from `env create`.

```yaml
targets:
  ephemeral:
    plan: { scope: full }
  devhub:
    id: $SF_DEVHUB_ORG_ID
    tier: devhub
    auth: { method: jwt, username: $SF_USERNAME, client_id: $SF_CLIENT_ID, key: $SF_JWT_KEY }
  prod:
    id: $SF_PROD_ORG_ID
    tier: prod
    branch: main
    auth: { method: jwt, username: $SF_PROD_USERNAME, client_id: $SF_CLIENT_ID, key: $SF_JWT_KEY }
```

**Named logins.** Two targets cannot share an org Id, so a project that signs in to one org as several users, such as a deploy user, a site build user and an integration user, defines the extra users under `logins` on that one target. An [exec step](cli.md#glassops-run) picks one with `login`. Each login takes the same fields as `auth`, and `$VAR` references are resolved when it logs in. Every login runs the [guard](cli.md#the-guard) against the target's own org Id, so a login that reaches another org is refused. `glassops doctor --auth` checks each one. The choice of login is part of `glassops.yaml`, so a PERMIT, which binds the config hash, binds it too.

```yaml
targets:
  prod:
    id: $SF_PROD_ORG_ID
    tier: prod
    auth: { method: jwt, username: $SF_DEPLOY_USER, client_id: $SF_CLIENT_ID, key: $SF_JWT_KEY }
    logins:
      site-build:
        { method: jwt, username: $SF_SITE_USER, client_id: $SF_CLIENT_ID, key: $SF_SITE_KEY }
      integration: { method: sfdx-url, url: $SF_INTEGRATION_URL }
```

A login is defined only under `targets`. A name that is only under `environments` has no `logins`, because its login comes from `env create`.

### `policy`

What `gate` evaluates. The rules are described in [PERMIT and rules](permit-and-rules.md#the-v1-rules).

| Field | Meaning |
|---|---|
| `windows` | Per tier, a list of allowed deploy windows: `days`, `from`, `to` (24 hour `HH:MM`) and `tz` (an IANA zone) |
| `blackouts` | Date ranges (`from`, `to`, optional `tiers` and `reason`) when no deploy is allowed |
| `rules` | `coverage_min`, `analyzer_max_severity`, `separation_of_duties`, `destructive_needs_label`, `validate_passed` (default `{ tiers: [prod] }`, `{ tiers: [] }` to switch it off) |
| `permit_ttl` | How long a PERMIT stays valid, from `5m` to `24h`. The default is `2h` |
| `permit` | How PERMITs are signed: `signing` (`hmac`, the default, or `sigstore`), and for `sigstore` the `identity`, `issuer` and `repository`. `sign_wait`, a duration up to `2h`, makes `gate` try again when `cosign sign-blob` fails, see [When signing fails](sigstore-signing.md#when-signing-fails). See [Sigstore signing](sigstore-signing.md). Operations PERMITs share its `identity`, `issuer`, `repository` and `sign_wait` |
| `operations` | Settings for [operations PERMITs](#policyoperations) |
| `rego` | `files`, a list of Rego policy files that `gate` runs after the built-in rules. See [Rego rules](rego-rules.md) |
| `protected_paths` | Files, directories and globs that count as policy, see [`policy.protected_paths`](#policyprotected_paths) |
| `prior_policy` | Also judge a policy change by the policy at the deployed tag, see [`policy.prior_policy`](#policyprior_policy). Default `false` |
| `decisions` | The recorded decision behind a rule, such as `coverage_min: ADR-044`, see [`policy.decisions`](#policydecisions) |
| `agents` | Which accounts and commit trailers are coding agents, and whether `gate` records them, see [`policy.agents`](#policyagents) |
| `actors` | Accepted by the schema. No command reads it yet |

```yaml
policy:
  permit_ttl: 2h
  windows:
    prod: [{ days: [tue, thu], from: "18:00", to: "22:00", tz: America/Chicago }]
  blackouts:
    - { from: "2026-12-20", to: "2027-01-03", tiers: [prod], reason: holiday freeze }
  rules:
    coverage_min: 75
    analyzer_max_severity: 2
    destructive_needs_label: { label: destructive-ok, tiers: [prod] }
    separation_of_duties:
      tiers: [prod]
      approval: { environment: glassops-deploy }
```

#### `policy.protected_paths`

Paths that count as policy files. `gate` sets `change.policy_touched` to `true` when a deploy changes one of them, and a [Rego rule](rego-rules.md#the-policy-touched-facts) can then ask for more. The default is empty.

These are always protected, whatever you list:

- the config file
- every file in `policy.rego.files`
- `.github/workflows/` and everything under it
- `CODEOWNERS`, `.github/CODEOWNERS` and `docs/CODEOWNERS`

`policy.protected_paths` adds your own. Entries are relative to the project dir.

```yaml
policy:
  protected_paths:
    - scripts/benchmarks
    - config/sharing-defaults.json
    - "force-app/**/sharingRules/*.xml"
    - "**/*.rego"
```

- A plain entry is a file or a directory. A directory matches itself and everything under it, on a path boundary. `scripts/bench` does not match `scripts/benchmarks/run.sh`.
- A glob entry holds `*`, `?` or `**`. `*` matches any run of characters inside one path segment. `?` matches one character inside a segment. `**` is allowed only as a whole segment and matches zero or more segments.
- A glob matches files only, never a directory prefix. `scripts/*` covers `scripts/run.sh` and not `scripts/sub/run.sh`. Write `scripts/**` for the whole tree.
- Matching is case sensitive.
- Refused: an empty entry, an absolute path, `.` or `..`, a backslash, a colon, a leading `-`, a path that is not clean (so no trailing slash), a leading `!`, any of `[`, `]`, `{` and `}`, `**` inside a segment such as `a**b`, and an entry listed twice. `config.Check` and `glassops doctor` report each one as `policy.protected_paths[i]: <reason>`.

The set is read from the current config. When a change edits the config file, `gate` also reads the config at the target's deployed tag and uses both. Removing a Rego file or a protected path from the config is then a change to a protected path.

`policy.protected_paths` and `policy.prior_policy` both need the git history. When `gate` cannot read it, it denies with the evidence failure `evidence.policy`. See [`glassops gate`](cli.md#glassops-gate).

#### `policy.prior_policy`

A bool, `false` by default. When `true`, a deploy that changes a policy file is also judged by the policy that the target's deployed tag holds, so a change cannot loosen the rules and pass under its own new rules. The deploy has to satisfy the policy in the change and the policy at `glassops/deployed/<target>`. Any denial from either one denies.

```yaml
policy:
  prior_policy: true
  protected_paths:
    - scripts/benchmarks
```

- It is opt in. With the default, `gate` reads nothing from the tag for policy.
- It runs for a deploy PERMIT on a target that is not ephemeral, when `change.policy_touched` is `true` and the target has a deployed tag. It does not run for operations PERMITs, read PERMITs or ephemeral targets.
- It runs when the key is `true` in the current config or in the config at the tag. The change that turns it off is therefore judged once by the old policy.
- A looser rule applies from the deploy after the one that brings it. The change that loosens it must pass the old rule too, and when it touches no metadata it gets a [policy PERMIT](permit-and-rules.md#policy-permit) and moves the tag by itself. See [Loosening a rule on purpose](permit-and-rules.md#loosening-a-rule-on-purpose).
- It needs the git history, like [`policy.protected_paths`](#policyprotected_paths). When `gate` cannot read the history, it denies with the evidence failure `evidence.policy`.

See [Policy at the deployed tag](permit-and-rules.md#policy-at-the-deployed-tag) for what is read at the tag and how the results are named.

#### `policy.decisions`

Names the recorded decision behind a rule, such as an architecture decision record. `gate` copies the reference onto the rule's check in the PERMIT, so a reader sees why the rule is what it is.

```yaml
policy:
  rules:
    coverage_min: 80
  decisions:
    coverage_min: ADR-044
    window.prod: ADR-051
    rego.protected_profile: ADR-060
```

- **A key is a check name.** It starts with `plan_not_empty`, `window`, `blackout`, `coverage_min`, `destructive_needs_label`, `separation_of_duties`, `analyzer_max_severity`, `validate_passed` or `rego`. Any other name is a config error.
- **The most specific key wins.** `window` covers every `window.<tier>` check, and `window.prod` replaces it for that tier. `rego` covers every `rego.<rule>` in the same way.
- **A value is one short reference**, 1 to 32 letters, digits and `.` `_` `#` `-`, starting with a letter or digit. A URL, a path or a sentence is a config error. PERMITs are often published, so a value with a long run of letters and digits, as an org Id, a hash or most tokens have, is an error too, and the error does not repeat it. That check catches a wrong paste. It is not a secret scanner.
- **It is a label only.** It never changes an outcome. GlassOps does not look the document up, and does not check that it exists.

A check that is not a policy rule, such as `guard`, has no reference. See [The decision behind a rule](permit-and-rules.md#the-decision-behind-a-rule) for where the reference shows, and for what an older GlassOps does with such a PERMIT.

#### `policy.agents`

Records signs of coding agents in a change. With `evidence: true`, `gate` reads the change's commits and pull requests, sets the [agent facts](rego-rules.md#the-agent-facts) and writes them into the PERMIT as `provenance`. It is evidence and not a control. It never changes an outcome, and it cannot see an agent that uses a person's account and leaves no trailer. See [Agent provenance](permit-and-rules.md#agent-provenance).

```yaml
policy:
  agents:
    evidence: true
    identities: [our-agent, "our-agent[bot]"]
```

| Field | Default | Meaning |
|---|---|---|
| `evidence` | `false` | Read the change and record what it shows |
| `identities` | none | GitHub logins that are agents, at most 100. `doctor` also uses this list, whether or not `evidence` is on: it fails when a run that one of them started holds a signing credential or the credentials of a target that is not ephemeral, see [`glassops doctor`](cli.md#glassops-doctor) |
| `ignore` | the list below | Bot logins that are not agents, at most 100. A login that is also in `identities` is an agent |
| `trailers` | the list below | Regular expressions that mark a commit trailer as an agent's, at most 50. Each is matched against the whole trailer, `Key: value`, and ignores case. See [what counts as a trailer](permit-and-rules.md#agent-provenance) |

Logins are compared without case. A bot's login ends in `[bot]`, except `Copilot`.

**The built-in `ignore` list** is `dependabot[bot]`, `renovate[bot]`, `github-actions[bot]`, `pre-commit-ci[bot]` and `github-merge-queue[bot]`.

**The built-in `trailers` list** matches the `Co-Authored-By` line that Claude, GitHub Copilot, Cursor, OpenAI Codex, Amp, Devin and OpenCode write. It matches the tool's address and not the name before it, so a person called Claude is not an agent.

Setting `ignore` or `trailers` replaces its built-in list, and `[]` means none. To add a trailer of your own, list the built-in ones you want to keep as well:

```yaml
policy:
  agents:
    evidence: true
    trailers:
      - '^Co-Authored-By:.*<noreply@anthropic\.com>$'
      - '^Assisted-by:'
```

The value of a matching trailer goes into the PERMIT, and PERMITs are often published. Write patterns that match a tool's address, not a person's.

#### `policy.operations`

These apply only to an operations PERMIT, made by [`gate --ops`](cli.md#glassops-gate). The calendar itself stays in `windows` and `blackouts`, and these switches say whether it applies to operations. The Sigstore `repository` always comes from `policy.permit`.

| Key | Default | Meaning |
|---|---|---|
| `ttl` | `15m` | How long an operations PERMIT stays valid, a Go duration from `1m` to `24h`. It is still cut short by a blackout start, and by a window end when `window` is on. When a run signs its operations PERMITs before its deploy, set it to at least `policy.permit_ttl` plus the deploy's length, see [Sign every PERMIT before production changes](../guides/deploy-with-github.md#sign-every-permit-before-production-changes) |
| `signing` | the value of `policy.permit.signing` | `hmac` or `sigstore`. `sigstore` makes operations require a Sigstore signature, and needs an identity and an issuer, here or under `policy.permit`. An HMAC PERMIT is then refused. Deploys keep using `policy.permit.signing` |
| `identity` | the value of `policy.permit.identity` | The certificate identity a Sigstore operations PERMIT must carry. Set it when operations are signed in a different workflow from deploys, such as a scheduled workflow, because one identity names one workflow. Refused when operations are signed with HMAC |
| `issuer` | the value of `policy.permit.issuer` | The OIDC issuer for `identity`. Refused when operations are signed with HMAC |
| `branch` | `main` | The branch an operations run must be on, used only when the CI does not report the repository's default branch. GitHub Actions and GitLab report it |
| `window` | `false` | Whether the `window` rule applies to operations. A heartbeat at 3am is normal, so it does not by default |
| `blackout` | `true` | Whether the `blackout` rule applies to operations. A freeze should stop writes |

```yaml
policy:
  permit:
    signing: sigstore
    identity: https://github.com/glassops-platform/glassops/.github/workflows/glassops-deploy.yml@refs/tags/v1
    issuer: https://token.actions.githubusercontent.com
    repository: acme/app
  operations:
    ttl: 10m
    identity: https://github.com/acme/app/.github/workflows/keepalive.yml@refs/heads/main
    blackout: true
```

Here deploys run in the GlassOps reusable workflow and operations run in the project's own scheduled workflow, so each kind names its own identity. Both are pinned to `acme/app`.

### `operations`

Named commands for a long lived target that are not part of a deploy, such as a heartbeat query or a cache refresh. Each is declared once, so `config_sha256` binds its command and the change that added it went through the repository's normal review. [`gate --ops`](cli.md#glassops-gate) issues the PERMIT for them, and an exec step names one with `op`. Names follow the same rule as every other name: lowercase letters, digits, `_` and `-`, starting with a letter. An operation runs on a Salesforce target. The exec provider can sign an operations PERMIT, but it cannot hand a session to an operation, so the step and `glassops op` refuse it.

| Field | Required | Meaning |
|---|---|---|
| `target` | yes | A name under `targets`. A name that is only under `environments` is refused, because an operation is for a long lived org. A target of tier `ephemeral` is refused by `gate --ops` |
| `run` | yes | A string is a shell command, run with `sh -c`. A list is the program and its arguments, run with no shell. The PERMIT binds its SHA-256, never the text |
| `params` | no | The values a list `run` takes. See [Operation params](#operation-params) |
| `login` | no | One of the target's [named logins](#targets). It must be defined under `targets.<target>.logins`. `gate --ops` and `op` both log in as it. Operations gated together must share one login |
| `writes` | no | `true` when the command may change records. It is evidence only, because GlassOps cannot see what a command does to the org |
| `schedule_ok` | no | `true` when the operation may run with no person approving at run time, such as from a cron job. The reviewed config on the default branch is its approval. A [read operation](#read-operations-and-read-only-logins) needs it for a read [for the default branch](permit-and-rules.md#a-read-for-the-default-branch), and not for a read for a pull request |

```yaml
operations:
  heartbeat:
    target: prod
    run: node scripts/heartbeat.js
    writes: true
    schedule_ok: true
  refresh-docs-cache:
    target: prod
    run: sf apex run --target-org glassops-target --file scripts/refresh-docs-cache.apex --json
    login: integration
    writes: true
pipelines:
  keepalive:
    - gate --ops heartbeat
    - step: exec
      op: heartbeat
```

The config check refuses an operation with no `run` or `target`, a `target` that is not a configured target, a `login` the target does not define, and a step that names an operation that is not declared.

#### Operation params

A list `run` may take values that change from run to run, such as which site to publish or which Apex file to run. Each value is given to [`gate --ops`](cli.md#glassops-gate) with `--param`, checked against its limits, and recorded in the signed PERMIT. The op step and [`glassops op`](cli.md#glassops-op) take the values only from the PERMIT, so the run is exactly the command that was approved. A new value needs a new gate.

```yaml
operations:
  publish-site:
    target: prod
    run: [sf, community, publish, --name, "{site}", --json]
    params:
      site: { enum: [Portfolio] }
    writes: true
  run-apex:
    target: prod
    login: integration
    run: [sf, apex, run, --file, "{script}", --json]
    params:
      script: { file: true, pattern: '^scripts/apex/[a-z0-9-]+\.apex$' }
    writes: true
```

```bash
glassops gate --ops publish-site --param publish-site.site=Portfolio
glassops op publish-site
```

A placeholder is `{name}` inside a list element. It may be the whole element or part of one, such as `--name={site}`. Either way the element stays one argument, whatever the value holds, and no shell reads it. Write `{{` and `}}` for a literal `{` and `}`. Every placeholder must be declared under `params`, and every declared param must be used. A string `run` takes no params, so use the list form for a command with values. Pipes, redirects and `&&` belong in a committed script that takes the values as its arguments.

Each param sets at least one limit:

| Field | Meaning |
|---|---|
| `enum` | A list of the only values allowed. Not empty |
| `pattern` | A Go RE2 expression the whole value must match. It is anchored at both ends, so `[a-z]+` is read as `^(?:[a-z]+)$`. It is compiled when the config loads |
| `file` | `true` makes the value a clean relative path to a file tracked in git at the PERMIT's commit: no `..`, no absolute path, no backslash, no colon and no leading `-`. The PERMIT also records the file's blob, so its contents are bound. The file in the working tree must be byte for byte the committed file, so check it out with no line ending conversion, for example `-text` or `eol=lf` for those paths in `.gitattributes`. It can be combined with `pattern` |
| `default` | Optional. The value `gate --ops` uses when no `--param` gives one, such as for a `schedule_ok` operation run from a schedule. It must pass the param's own limits |

Every value, whatever its limits, is at most 256 bytes, valid UTF-8 and free of NUL bytes. A value that starts with `-` is refused unless `enum` lists it, so a value cannot add an option to the command. A `pattern` is checked on its own before it is anchored, so a pattern such as `a)|(b` that would close the group early is refused.

The first element of a list `run` is the program, and it cannot hold a placeholder, so a value never picks what runs. On Windows, a program that resolves to a `.cmd` or `.bat` file runs through `cmd.exe`, which reads some characters as syntax. Such an operation refuses to run, before any login, when an argument after the program holds any of `" % & | < > ^ ! ( )`, a carriage return, a line feed or a tab.

#### Data params

A param with `data: true` takes a path to a file whose bytes the PERMIT binds by hash. It is for a read operation that is handed a file of requests, such as a list of calls to compare. A data param sets `max_bytes`, the largest file in bytes (at most 16 MiB), and may set `format: json`, which requires the file to be valid JSON. It cannot also be a `file` param. The path follows the same rules as a `file` param, except that the file need not be tracked in git: it can be a file the workflow wrote, such as files checked out from a pull request as data. It must be a regular file inside the project, and a link is refused. The PERMIT records `{value, sha256}`, and `op` and `permit verify` hash the file again.

### Read operations and read-only logins

A read operation runs under a [read PERMIT](permit-and-rules.md#read-permit).

```yaml
targets:
  prod:
    id: $PROD_ORG_ID
    tier: prod
    auth: { method: sfdx-url, url: $SF_PROD_URL }
    reserve: { api_requests: 0.4 }
    logins:
      site-build:
        method: sfdx-url
        url: $SF_SITE_URL
        read_only:
          inspector: inspector
          apex: [SiteExportResource]
          allow_write: [Audit_Log__c]
      inspector: { method: sfdx-url, url: $SF_INSPECT_URL }
operations:
  site-export:
    target: prod
    login: site-build
    read: true
    run: [node, web/read.mjs, "{reads}", "{output}/results.json"]
    params:
      reads: { data: true, max_bytes: 1048576, format: json }
```

| Field | Meaning |
|---|---|
| `operations.<name>.read` | `true` makes the operation a read operation. It needs a `login` that has `read_only`, a list `run`, and no `writes`. `gate --ops` refuses it, and only `gate --read` issues a PERMIT for it |
| `{output}` | In a read operation's list `run`, the output folder `op` makes for the command, whose files go into the signed [results statement](permit-and-rules.md#results-statement). It is not a param, so a read operation cannot declare a param named `output`, and the PERMIT binds the command with `{output}` as written. The command also finds the folder as `GLASSOPS_OP_OUTPUT` |
| `logins.<name>.read_only.inspector` | Required. Another login of the same target that holds View Setup. GlassOps uses it only for its own queries about this login and for the reserve reading. It cannot be this login, cannot itself be `read_only`, and no operation or pipeline step may use it |
| `read_only.apex`, `read_only.pages` | The Apex classes and Visualforce pages the login may run, by API name (with the namespace prefix `ns__Name` for a packaged one). The PERMIT records the SHA-256 of each body. Empty by default, so any class the login can run is a deny. A managed class or page whose source is hidden is refused even when listed, because its body is not the code that runs |
| `read_only.flows` | The flows the login may run, by API name. A flow the login can run that is not listed is a deny. The PERMIT records each flow's active version Id, so a version activated later is a change |
| `read_only.allow_write` | Objects the login may be able to create, edit or delete anyway, such as a log object. Empty by default |
| `reserve` | On a target, or on a named login (a login's own wins). `api_requests` is the floor of daily API requests that must stay left. A number above 0 and below 1 is a share of the daily maximum, rounded up, and a whole number of 1 or more is a count. `0`, a negative number and a fraction above 1 such as `1.5` are refused when the config loads. Read as the inspector, at gate and again at `op`. It cannot be set on the default `auth` |

`auth` is the default login and is never read only, so `read_only` and `reserve` are not allowed there.

#### `policy.reads`

| Field | Meaning |
|---|---|
| `ttl` | The longest lifetime of a read PERMIT. Default `10m`, from `1m` to `24h` |
| `identity`, `issuer` | The Sigstore identity a read PERMIT must be signed by, when it differs from `policy.permit`. They apply only with `signing: sigstore`. A read PERMIT is signed with Sigstore only, so `policy.permit.signing` must be `sigstore` |
| `fork_label` | The label a maintainer puts on a fork's pull request before it is read. Default `glassops:read` |

### `salesforce`

| Field | Meaning |
|---|---|
| `test_level` | Map of tier to the test level `validate` and `deploy` use. Each tier takes one level as a string or a list of levels, and the first is the default. `--test-level` picks another one from the list for one run, see [Global flags](cli.md#global-flags). A level not in the list exits 2 before any login. The levels are: `NoTestRun`, `RunSpecifiedTests`, `RunLocalTests`, `RunRelevantTests` or `RunAllTestsInOrg`. `RunRelevantTests` is a beta Salesforce test level that runs the tests Salesforce picks from the Apex in the change set, so a change set with no Apex runs none (see [PERMIT and rules](permit-and-rules.md)). The `default` key applies to any tier not listed. `doctor` lists each tier's levels |
| `delta.enabled` | `false` makes `plan` list the whole source instead of a delta. It is the project default, and a target's `plan.scope` wins over it |
| `deploy.quick` | `prefer` (the default), `require` or `off`. See [validation binding](permit-and-rules.md#validation-binding-and-quick-deploy) |
| `ephemeral.seed` | `minimal` (the default), `full` or `off`. See [the smart seed](cli.md#the-smart-seed) |
| `engine` | `native`, the default and the only engine |
| `api_version` | Accepted by the schema (`auto` or a version such as `62.0`). No command reads it yet |

```yaml
salesforce:
  test_level:
    default: RunLocalTests
    prod: [RunLocalTests, RunRelevantTests]   # the first is the default
  deploy: { quick: prefer }
  ephemeral: { seed: minimal }
```

### `environments`

One entry per ephemeral environment, keyed by the target name the environment registers as. The default pr pipeline uses the name `ephemeral`. See [`env create`](cli.md#glassops-env-create).

| Field | Meaning |
|---|---|
| `devhub` | The target that creates the environment (required) |
| `definition` | Scratch definition file, relative to the project root |
| `ttl_days` | Days the environment lives. The default is `1` |
| `shape` | Source org Id for an org shape, or a `$VAR` holding one |
| `prefix` | Starts every environment name. The default is `glassops` |
| `reserve.api_requests` | Makes `env create` check the Dev Hub's limits before it creates anything. See below. Not set by default, and then no check and no extra call happen |

```yaml
environments:
  ephemeral:
    devhub: devhub
    definition: config/project-scratch-def.json
    ttl_days: 1
    reserve:
      api_requests: 0.4
```

`reserve.api_requests` is how many of the hub's daily API requests must stay left. A value above `0` and below `1` is a share of the daily cap, rounded up, so `0.4` keeps 40 percent. A value of `1` or more is a whole number of requests. `0`, a negative number, a fraction above `1` such as `1.5`, and text are refused when the config loads. The check also needs one daily and one active scratch org left. See [`env create`](cli.md#glassops-env-create).

### `test`

Settings for [`glassops test`](cli.md#glassops-test).

| Field | Meaning |
|---|---|
| `level` | Map of tier to test level, with a `default` key. Each tier takes a string or a list of levels, and the first is the default, as for [`salesforce.test_level`](#salesforce). `--test-level` picks another one from the list. The older flag `--level` wins over it and is held to the same list, except on a tier with no list, where it takes any level |
| `coverage.org_min` | Minimum org-wide coverage, 0 to 100 |
| `coverage.class_min` | Minimum coverage for each class the test run reports, 0 to 100 |
| `coverage.class_scope` | Which classes no test touched count at 0%: `changed` (the default) or `all`. See [Verify, coverage and YAML settings](verify-and-coverage-settings.md#testcoverageclass_scope) |

```yaml
test:
  level: { default: RunLocalTests }
  coverage: { org_min: 75, class_min: 75 }
```

### `check`

Scripts that [`glassops check`](cli.md#glassops-check) runs with `sh -c`.

```yaml
check:
  scripts:
    - { name: lint, run: npm run lint }
    - { name: unit, run: npm test }
```

### `analyze`

Settings for [`glassops analyze`](cli.md#glassops-analyze). Nothing runs until `enabled` is `true`.

| Field | Meaning |
|---|---|
| `enabled` | `true` turns `analyze` on. It also needs the `glassops-analyzer` image |
| `rule_selector` | Code Analyzer rules to run. The default is `Recommended` |
| `config_file` | The Code Analyzer configuration file, relative to the project root, passed as `--config-file`. It must exist, or `analyze` exits 2 before the analyzer runs. Without it the analyzer loads `code-analyzer.yml` or `code-analyzer.yaml` from the project root when one is there |
| `target` | A list of files, folders or globs to scan, relative to the project root, each passed as `--target`. Without it the analyzer scans the whole project |
| `max_severity` | The default for `policy.rules.analyzer_max_severity`, 1 (critical) to 5. The policy value wins when both are set |

```yaml
analyze:
  enabled: true
  rule_selector: Recommended
  config_file: config/code-analyzer.yml
  target: [force-app]
  max_severity: 2
```

### `tools`

What [`glassops setup`](cli.md#glassops-setup) installs. `config_sha256` binds it, so a change to the list goes through review like any other change.

```yaml
tools:
  sf:
    plugins:
      "@salesforce/plugin-flow": 2.0.1
      sfdx-git-delta: { version: 6.1.0, unsigned: true }
```

Each entry under `tools.sf.plugins` is an sf plugin's npm package name and one exact version. A range such as `^2.0.1` is refused. sf asks before it installs a plugin that is not digitally signed, and `setup` answers yes only for an entry with `unsigned: true`, so an unsigned plugin is refused unless the config allows it.

An exec step that runs with a target, an op step and `glassops op` refuse before any login when a listed plugin is not installed at its version, with a hint to run `glassops setup`. sf lists a plugin it would install on first use, a just-in-time plugin, before it is installed. GlassOps counts such a plugin only once it is installed, so `setup` installs it and sf never fetches it during a step that holds a login. [`glassops doctor`](cli.md#glassops-doctor) reports each plugin's installed version against the configured one. Plugins need provider `salesforce`.

Every sf command GlassOps runs, and `setup`'s install, starts without `GLASSOPS_PERMIT_KEY`, `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN`, because a plugin's code can run on any sf command.

`setup` installs into sf's data directory. The `glassops` image sets `SF_DATA_DIR` for that. Outside the image, set `SF_DATA_DIR` too, because a step with a target runs sf with the session's own home directory, and sf would not find plugins installed under the job's home.

A container keeps what `setup` installs only while it runs. `glassops run` runs a whole pipeline in one container, so a `setup` step there serves every later step. The GitHub action runs each step in a new container, and keeps the plugins for the rest of the job itself, see [Plugins across action steps](../guides/deploy-with-github.md#plugins-across-action-steps). In GitLab CI a job's script lines, and in Bitbucket Pipelines a step's, share one container, so a `setup` line serves the lines after it.

#### A derived image

For a plugin set that changes rarely, build your own image on top of a pinned `glassops` image, so its digest covers the plugins and no job installs anything:

```dockerfile
FROM ghcr.io/glassops-platform/glassops@sha256:<digest of the release you pin>
RUN sf plugins install @salesforce/plugin-flow@2.0.1
```

Keep `tools.sf.plugins` at the same versions, so `doctor` and the steps with a target still check them, and `setup` installs nothing. An unsigned plugin asks before it installs, so answer it in the Dockerfile, such as `echo y | sf plugins install sfdx-git-delta@6.1.0`. Build the image again for every GlassOps release you move to, and pin your image by digest where you would pin the `glassops` one.

### `pipelines`

Named lists of steps for [`glassops run`](cli.md#glassops-run). Each step is a string (a glassops command line without the `glassops` prefix) or a map with `step`, optional `when` (`success`, `failure` or `always`) and, for the step `exec`, a `run` shell command, an optional `target` and, with a `target`, an optional `login`. A pipeline needs at least one step.

An exec step with `target` runs its command logged in to that target, a name under `targets` or `environments`. See [exec steps with a target](cli.md#glassops-run). On any tier but `ephemeral` it needs a PERMIT from `gate --exec-command` that binds the command.

An exec step may set `op: <name>` instead of `run`, `target` and `login`. It then takes its command, target and login from that [operation](#operations), so the gate binding and the step text cannot drift apart. A list `run` takes its values from the PERMIT. `op` cannot be combined with `run`, `target` or `login`, and the name must be declared under `operations`, which the config check enforces when the config loads. A step with `op` runs with an [operations PERMIT](permit-and-rules.md#operations-permit), from `gate --ops`. It reads `.glassops/permit.json` unless it sets `permit: <path>`, a path inside the project dir such as one `gate --ops --permit` wrote earlier in the pipeline. An absolute path or one that leaves the project dir is refused when the config loads, and `permit` is refused on any step without `op`.

An exec step with `login` logs in with that [named login](#targets) of the target instead of the target's own `auth`. `login` needs `target`, and the name must be one the target defines under `logins`, which the config check enforces when the config loads. A `login` on a step whose target is only under `environments`, or on a step that is not `exec`, is refused. The guard still runs, so the org must be the target's org Id, and the PERMIT check is the same as without `login`.

```yaml
pipelines:
  site:
    - step: exec
      run: node scripts/build-site.js
      target: prod
      login: site-build
```

```yaml
pipelines:
  pr:
    - plan
    - check
    - step: exec
      run: npm run build
    - step: report
      when: always
  deploy:
    - plan --target prod
    - validate --target prod
    - gate --target prod --exec-command "node scripts/api-check.js"
    - step: exec
      run: node scripts/api-check.js
      target: prod
    - deploy --target prod
```

The default `pr` and `deploy` pipelines apply only when the project has no `glassops.yaml`. A file that has a `pipelines` key replaces them, and one without the key has no pipelines, so `glassops run pr` fails with an unknown pipeline. `glassops init` writes the defaults into the file. See [Run a pipeline](../guides/run-a-pipeline.md).
