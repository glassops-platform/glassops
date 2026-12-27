# Sigstore signing

> **Opt-in, since v1.1.0.** HMAC signing stays the default. See [what is in which release](releases-and-licenses.md#what-is-in-which-release).

By default a PERMIT is signed with a shared secret, `GLASSOPS_PERMIT_KEY`. With Sigstore signing, `gate` signs the PERMIT keyless on GitHub Actions instead. There is no secret to store or rotate. The signature says which workflow, in which repository, signed the PERMIT, and `permit verify` and `deploy` accept only a signature from the workflow and repository you name. The PERMIT itself is unchanged. See [PERMIT and rules](permit-and-rules.md) for what it holds.

GlassOps does not sign anything itself. It runs the separate program `cosign`, which is in both GlassOps images (see [Releases, images and licenses](releases-and-licenses.md#tools-in-the-images)).

---

## Turn it on

```yaml
policy:
  permit:
    signing: sigstore
    identity: https://github.com/acme/sf-app/.github/workflows/deploy.yml@refs/heads/main
    issuer: https://token.actions.githubusercontent.com
    repository: acme/sf-app
```

| Field | Meaning |
|---|---|
| `signing` | `hmac` (the default) or `sigstore` |
| `identity` | The certificate identity a signature must carry. Required for `sigstore`. For GitHub Actions it is `https://github.com/<owner>/<repo>/.github/workflows/<file>@<full ref>`, such as `@refs/heads/main` or `@refs/tags/v1` |
| `issuer` | The OIDC issuer that vouches for the identity. Required for `sigstore`. For GitHub Actions it is `https://token.actions.githubusercontent.com` |
| `repository` | The repository, as `owner/name`, that a signature must come from. On GitHub Actions it defaults to the running repository (`GITHUB_REPOSITORY`). Off GitHub Actions it is required |

`glassops doctor` and every command that loads the config refuse `sigstore` without both `identity` and `issuer`, and a `repository` that is not `owner/name`.

---

## What each command needs

**`gate`** signs. It stops with exit 2 and writes no PERMIT unless all of these hold, checked in this order:

1. The run is on GitHub Actions. Bitbucket Pipelines and GitLab CI are not supported for Sigstore signing. Use HMAC there.
2. The job has an OIDC token. Give the job that runs `gate` the permission `id-token: write`. GlassOps checks only that the token variables exist and never reads their values.
3. `cosign` is on `PATH`.
4. A repository to pin is known.
5. The new signature verifies against the configured `identity`, `issuer` and `repository`, as `permit verify` will check it. A job that is not the workflow the identity names stops here, with the identity it expected in the message, and not at the first deploy or scheduled run. The signature is already in the public log by then, but no PERMIT is written.

`gate` does not read `GLASSOPS_PERMIT_KEY` when signing is `sigstore`.

**`permit verify` and `deploy`** verify. They run `cosign verify-blob` and accept the PERMIT only when the signature, the transparency log entry and a certificate for the configured `identity` from the configured `issuer`, issued to a workflow run in the pinned `repository`, all check out. Verifying needs no OIDC token, so it works in a job without `id-token: write` and on a laptop that has `cosign`. Off GitHub Actions you must set `policy.permit.repository`. Verifying is refused on Bitbucket Pipelines and GitLab CI. `cosign` can refresh the Sigstore trust root, so verifying can need network access.

**`op`** for a read operation signs its results statement, so it needs what `gate` needs, and **`evidence verify-results`** verifies the statement as `permit verify` does a PERMIT. See [Read PERMITs](#read-permits).

### When signing fails

When `cosign sign-blob` fails, `gate` writes no PERMIT and exits 2. The `permit` check names the last line of `cosign`'s error output. The `gate.sign_output` fact in `gate.json` keeps the end of the whole error output, up to 4 KB, with PEM blocks, JSON Web Tokens, GitHub tokens, Salesforce login material and email addresses masked. A token of another shape is not recognised.

`cosign` v2.5.3 tries the transparency log upload 4 times within about a second, with no wait between tries. When every try got an HTTP error reply from Rekor, the error ends at `giving up after 4 attempt(s)` and names no status and no reply. When a try could not connect, the network error follows, such as a refused connection or a DNS failure. `--verbose` adds nothing to either. So an outage of more than a second fails `gate` unless `policy.permit.sign_wait` is set.

Because `cosign` names no status, `gate` then makes one read-only `GET` to `https://rekor.sigstore.dev/api/v1/log`, the public log's info endpoint, with a 10 second limit and no credentials of its own. Like `cosign`, it goes through the job's proxy settings, such as `HTTPS_PROXY`. The `gate.sign_probe` fact records the `url`, the HTTP `status` (0 when no reply came), an `error` when no reply came, `elapsed_ms`, and the first 300 bytes of the `reply`, masked before it is cut. It shows whether the log was reachable from the job and what it answered. A read can succeed while writes fail, so it is a hint and not proof. There is no probe when signing failed for any other reason, such as the identity check after signing.

#### Waiting for the log to come back

Set `policy.permit.sign_wait` to make `gate` try again when `cosign sign-blob` fails or does not finish within its 3 minute limit:

```yaml
policy:
  permit:
    signing: sigstore
    sign_wait: 45m
```

`gate` waits 15 seconds before the second try, and each wait after that is twice the last, up to 5 minutes. The wait counts from the first try. It stops at the first try that passes, or when the next try would start after `sign_wait` has gone by. A try can take up to 6 minutes, 3 for `cosign sign-blob` and 3 for the check of the new signature, so a next try starts only when it would end at least 5 minutes before the PERMIT's expiry even then. A PERMIT that lives less than 11 minutes gets one try. The PERMIT keeps the issue and expiry times `gate` gave it before the first try, so a PERMIT signed late has less time left, and its expiry never moves past a blackout start. A try that passes with less than 5 minutes left writes no PERMIT. Each failed try that is followed by a wait is logged, so the job's log shows the wait.

A certificate for the wrong identity, or a bundle GlassOps cannot read, fails the same way on every try, so `gate` stops at once. `sign_wait` is empty by default, which means one try, and so does `0`. Write any other value with a unit, such as `45m`. It can be at most `2h`. It applies to deploy, operations and read PERMITs, and does nothing for HMAC, which signs without a network. Give the job a timeout longer than `sign_wait` plus the rest of the run.

With `sign_wait` set, `gate.json` has `gate.sign_tries`, the number of tries, and `gate.sign_failures`, one entry per failed try with `try`, `at`, `error` and the `probe` of the Rekor log made after it. When a later try passes, `gate.sign_lifetime_left` says how long the PERMIT has left. When the wait ends without a PERMIT, `gate.sign_output` and `gate.sign_probe` hold the last failure, and the `permit` check says how many tries were made and why the wait stopped.

A missing `cosign` or a missing repository is a tool error (exit 2). A signature that does not verify is a failed check in `permit verify` (exit 1) and a refusal (exit 2) in `deploy`, the same as for HMAC. A signature that is not valid base64 or not a cosign bundle is refused before `cosign` runs. Everything else the PERMIT binds is checked as before: target, commit, plan, config, change set, expiry, lifetime and the clean tree rule.

The `signature` block of a Sigstore PERMIT has the algorithm `sigstore-bundle` and no `key_id`. Its value is the cosign bundle in standard base64. Two bundle shapes are accepted. The one that `cosign` v2 writes with `sign-blob --bundle` holds `base64Signature`, `cert` and `rekorBundle`. The newer protobuf bundle carries a `mediaType` that starts with `application/vnd.dev.sigstore.bundle`. Anything else is refused. The images carry `cosign` v2.5.3.

`glassops evidence pack` writes the signed payload and the bundle as two files, so anyone can check a published PERMIT with `cosign verify-blob` and no GlassOps install. See [Check a Sigstore PERMIT without GlassOps](../guides/publish-evidence.md#check-a-sigstore-permit-without-glassops).

---

## Identity and the repository pin

The certificate identity names the workflow that ran the signing, and it includes the ref that workflow ran at. Two things follow.

**Your own workflow.** When `gate` runs in a workflow file in your repository, the identity is that file at that ref, as in the example above. A deploy from `main` and a deploy from a tag have different identities. Name the one you want to accept, and protect that branch or tag, because anyone who can change the workflow on it can sign.

**Operations from another workflow.** One identity names one workflow. When [operations](config.md#operations) are signed in a scheduled workflow and deploys in another, set `policy.operations.identity` (and `issuer` if it differs) to the scheduled workflow. Operations PERMITs are then checked against it, and deploy PERMITs keep `policy.permit.identity`, so neither workflow can sign for the other kind. See [`policy.operations`](config.md#policyoperations).

**A reusable workflow.** When the signing runs inside a workflow your repository calls, the certificate names the called workflow, not yours. Every repository that calls `glassops-deploy.yml@<ref>` would share one identity, `https://github.com/glassops-platform/glassops/.github/workflows/glassops-deploy.yml@<full ref>`. That is why `repository` exists: the identity alone cannot tell one consumer from another, so verifying also passes `--certificate-github-workflow-repository` and accepts only a certificate issued to a run in your repository. Do not leave `repository` out when you set `identity` to a reusable workflow, and do not rely on `identity` alone.

The reusable workflow `glassops-deploy.yml` grants `id-token: write` to its deploy job and passes the OIDC request variables into the container that runs `gate`, so a call to it can sign with Sigstore. The caller must grant `id-token: write` on the job that calls the workflow, because a called workflow cannot hold more than its caller grants. A caller that grants less is refused when the run starts, whichever signing it uses. With HMAC signing the permission goes unused and nothing else changes. `glassops doctor` recognises a call to the reusable workflow and tells you which identity such a call would carry. You can also run `gate` in a workflow of your own that grants the permission.

---

## What goes into the public log

Keyless signing writes to the public Rekor transparency log. Each signing records the SHA-256 of the PERMIT and the signing certificate, never the PERMIT itself. The certificate holds the repository name, the workflow ref and the commit. **If your repository is private, its name, the workflow path and the commit hash become public.** Anyone can read the log. Use HMAC signing if that is not acceptable.

---

## `pull_request_target`

A `pull_request_target` job runs the workflow from the base branch and can hold the base branch's secrets. If it also holds an OIDC token request, a certificate it gets can carry the base ref that `policy.permit.identity` pins, and that is the identity you trust. Give such a job no `id-token: write` permission, and sign only in a push job. `glassops doctor` fails with `permit.oidc` when a `pull_request_target` run signs with Sigstore and both `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN` are set.

## Read PERMITs

A [read PERMIT](permit-and-rules.md#read-permit) is signed with Sigstore only. With `policy.permit.signing` set to anything else, `gate --read` exits 2 and writes no PERMIT, because an HMAC key held by a workflow that runs for pull requests would be a bigger exposure than the read it allows. `policy.reads.identity` and `policy.reads.issuer` name the workflow that signs read PERMITs when it differs from the deploy workflow, and `permit verify` pins that identity.

`glassops op` signs a read operation's [results statement](permit-and-rules.md#results-statement) with the same identity, so the step that runs `op` needs the job's `id-token: write` permission and the variables `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN`, as the `gate --read` step does. With the GlassOps action, name both in the step's `env` input. The command `op` runs never sees them. For a read for a pull request the step also needs the `workflow_run` event file, see [`glassops op`](cli.md#glassops-op). `glassops evidence verify-results` checks the statement against the same identity.

## Doctor checks

With `policy.permit.signing: sigstore`, or with declared operations signed with Sigstore, `glassops doctor` adds these checks. It adds none when both use HMAC.

| Check | What it says |
|---|---|
| `tool.cosign` | Fails when `cosign` is not found. Otherwise it reports the version |
| `permit.sigstore` | Fails on Bitbucket Pipelines or GitLab CI. On GitHub Actions it passes when the job can request an OIDC token and fails when it cannot. A pull request job without the token gets a warning only. Off any CI it is skipped, because only verifying works there |
| `permit.identity` | Passes with a `warning:` detail when the issuer is not the GitHub one, when the identity is not shaped like a GitHub workflow identity, or when your workflows call `glassops-deploy.yml` at a ref the identity does not name |
| `operations.identity` | The same as `permit.identity`, for the identity operations PERMITs are checked against, when operations are signed with Sigstore. It does not look for the reusable workflow, which deploys only |
| `reads.identity` | The same as `permit.identity`, for the identity read PERMITs are checked against, when read operations are declared |
| `reads.signing` | Fails when read operations are declared and `policy.permit.signing` is not `sigstore` |
| `permit.oidc` | Fails in a `pull_request_target` run that signs with Sigstore and has both OIDC request variables set, see [`pull_request_target`](#pull_request_target) |
| `permit.repository` | Reports the repository that will be pinned and where it came from. It warns when none is known, or when the configured one differs from the running repository |

---

## Tested here, and not

- The signer and verifier are covered by unit tests with a fake `cosign`, including `gate` refusing to sign as a workflow that is not the configured identity, a wrong identity, a wrong issuer, a wrong repository, a tampered PERMIT, a missing OIDC token, a missing `cosign` and a non-GitHub CI. Sigstore PERMITs carry and check the same change set and command hashes as HMAC ones.
- One real signing run on GitHub Actions with `cosign` v2.5.3 and a dummy file confirmed that `cosign` finds the job's OIDC token itself, that `--bundle` writes the older bundle shape, and that the certificate identity is the called workflow and not the caller. That run wrote one public Rekor entry for the dummy file.
- That a Sigstore signature is produced and verified end to end through a call to the reusable `glassops-deploy.yml`, and that the pinned repository there is the caller's repository, comes from reading the workflow and `cosign`'s options. It has not been proven on a real run yet.
- A real Salesforce project signs its production PERMITs with Sigstore in its own deploy workflow, on v1.4.0. `gate` signed and `deploy` verified on its first such deploy. The signed payload and bundle from `glassops evidence pack` on that PERMIT check with `cosign` v2.5.3 and v3.1.6, and both refuse a changed byte, another workflow, another branch and another repository.
