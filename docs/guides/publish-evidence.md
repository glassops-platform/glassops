# Publish governance evidence

> **Since v1.5.0.** See [what is in which release](../reference/releases-and-licenses.md#what-is-in-which-release).

A governed run leaves its evidence in `.glassops/`: the PERMIT that `gate` signed and one result per step. `glassops evidence pack` copies them into one folder with an index, so you can archive them or publish them where anyone can read them. A deny is evidence too, so the pack runs after a failed step as well.

GlassOps makes the folder. Uploading it is up to your CI, because where evidence should live differs between teams. This guide shows a GitHub release as one place to put it.

---

## Add the step

Add `evidence pack` to the end of your deploy pipeline in `glassops.yaml`, with `when: always`:

```yaml
pipelines:
  deploy:
    - step: plan --target prod
    - step: validate --target prod
    - step: gate --target prod
    - step: deploy --target prod
    - step: verify --target prod
    - step: report
      when: always
    - step: evidence pack
      when: always
```

The folder is `.glassops/evidence/<run>/`. `<run>` is the CI's run id (`GITHUB_RUN_ID`, `BITBUCKET_BUILD_NUMBER` or `CI_PIPELINE_ID`), or `local-<UTC time>` on a laptop. A GitHub re-run keeps its run id, so a second or later attempt gets `<run id>-<attempt>`, such as `123-2`, and never mixes with the first. The action, the reusable workflows and the workflow `glassops init` writes pass `GITHUB_RUN_ATTEMPT` into the container. If your own workflow runs the container with its own list of variables, add `GITHUB_RUN_ATTEMPT` to it. Set the name with `--run`, or the whole folder with `--out`. See [`glassops evidence pack`](../reference/cli.md#glassops-evidence-pack) for every flag and exit code.

**One PERMIT per pack.** The pack takes the PERMIT at `.glassops/permit.json`, or the file `--permit` names. Every `gate` writes that same file, so in a pipeline that runs `gate` twice, for example a deploy and then `gate --ops`, the folder holds the last one. Run `evidence pack` after each `gate` with its own `--out` to keep both.

---

## What is in the folder

| File | When | What it is |
|---|---|---|
| `permit.json` | `gate` wrote a PERMIT in this run | The PERMIT, byte for byte as `gate` wrote it, so its signature still checks |
| `permit.payload.json` | The PERMIT is signed with Sigstore | The exact bytes the signature covers. It is the PERMIT with the signature value left empty, keys sorted and no spaces |
| `permit.sigstore.json` | The PERMIT is signed with Sigstore | The cosign bundle from the PERMIT's signature |
| `<step>.json` | For each step result in the results directory | The step's result, unchanged, such as `validate.json`, `gate.json`, `deploy.json`, `verify.json` and `exec.1.json` |
| `index.json` | Always | What the folder holds, described by [`schemas/evidence-index.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/evidence-index.json) |

Only JSON step results are copied. SARIF and JUnit files in the results directory are not.

`index.json` records the run, the CI, the commit, the target's name, tier and kind, the decision (`allow`, `deny` or `none` when there is no PERMIT of this run), a summary of the PERMIT, the worst step status, and the name, size and sha256 of every file. A file the pack did not copy is listed under `skipped` with the reason, for example a result that is not valid JSON.

The folder is written whole or not at all. The pack writes every file into a working folder beside it and renames that folder at the end, so a folder at the final path always holds every file the index lists.

Some PERMITs are not this run's evidence. A PERMIT for another commit, or one issued before the run's first step started, was left behind by an earlier run. A PERMIT that cannot be read is not evidence of anything. In each case the pack leaves it out, lists it under `skipped`, records the decision as `none` and still packs the step results.

**Org Ids are in the evidence.** The PERMIT holds the target's org Id in `target.id`. The pack copies it as signed, because changing any byte would break the signature. Step results are copied unchanged too. `describe.json` records the org Id the login reached, and a failed guard check names both the org Id it expected and the one it reached. If you publish the folder, those org Ids are public. An org Id is an identifier, not a credential. `index.json` does not repeat any of them.

---

## Publish to a GitHub release

This keeps every run's files as assets of one prerelease, named `<run>-<file>` so the runs do not collide. The job needs `contents: write`. A release holds a limited number of assets, so start a new release when it fills up.

### In your own workflow

Add this step after `glassops run deploy`:

```yaml
      - name: Publish the evidence
        if: always()
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          gh release view governance-evidence >/dev/null 2>&1 ||
            gh release create governance-evidence --prerelease \
              --title "Governance evidence" --notes "Evidence from governed runs." ||
            gh release view governance-evidence >/dev/null
          for index in .glassops/evidence/*/index.json; do
            [ -f "$index" ] || continue
            dir=$(dirname "$index")
            run=$(basename "$dir")
            rm -rf evidence-upload && mkdir evidence-upload
            for f in "$dir"/*; do
              cp "$f" "evidence-upload/${run}-$(basename "$f")"
            done
            gh release upload governance-evidence evidence-upload/* --clobber
          done
```

The second `gh release view` covers two runs that both try to create the release at once. The loop does nothing when there is no evidence folder.

### With the reusable deploy workflow

`glassops-deploy.yml` uploads `.glassops/evidence/` in its `glassops-deploy-evidence` artifact, next to the results and the PERMIT. Publish it from a second job:

```yaml
  publish-evidence:
    needs: glassops
    if: always()
    runs-on: ubuntu-latest
    permissions:
      contents: write
    steps:
      - uses: actions/download-artifact@v8
        with:
          name: glassops-deploy-evidence
          path: downloaded
      - name: Publish the evidence
        env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
        run: |
          gh release view governance-evidence >/dev/null 2>&1 ||
            gh release create governance-evidence --prerelease \
              --title "Governance evidence" --notes "Evidence from governed runs." ||
            gh release view governance-evidence >/dev/null
          find downloaded -path '*/evidence/*/index.json' | while read -r index; do
            dir=$(dirname "$index")
            run=$(basename "$dir")
            rm -rf evidence-upload && mkdir evidence-upload
            for f in "$dir"/*; do
              cp "$f" "evidence-upload/${run}-$(basename "$f")"
            done
            gh release upload governance-evidence evidence-upload/* --clobber
          done
```

`find` locates the folder wherever the artifact puts it, so the step does not depend on how deep the download is.

---

## Count across runs

`glassops evidence rollup` reads many PERMITs at once and counts what they decided: allow and deny by kind and tier, the signing method, the date range, and each rule's outcomes. Download the release's PERMITs and point it at the folder:

```sh
gh release download governance-evidence --pattern '*-permit.json' --dir evidence-download
glassops evidence rollup evidence-download
```

It shows, for example, how many production deploys `coverage_min` checked, how many it denied, and which built-in rules were skipped on every run because they are not configured. Add `--since` and `--until` for a period, and `--json` for a file another tool reads. It checks no signature, so a count is only as good as the files it read. Check a PERMIT that matters with `cosign`, as shown below. See [`glassops evidence rollup`](../reference/cli.md#glassops-evidence-rollup) for every flag.

---

## Check a Sigstore PERMIT without GlassOps

With [Sigstore signing](../reference/sigstore-signing.md), anyone can check a published PERMIT with `cosign` alone. The GlassOps images sign with `cosign` v2.5.3, and `cosign` v2 and v3 both check the result. Name the identity, issuer and repository you expect to have signed it:

```sh
cosign verify-blob \
  --bundle permit.sigstore.json \
  --certificate-identity https://github.com/acme/sf-app/.github/workflows/deploy.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository acme/sf-app \
  permit.payload.json
```

The identity is the workflow that ran `gate`. When `gate` ran in the reusable `glassops-deploy.yml`, the identity is that workflow, `https://github.com/glassops-platform/glassops/.github/workflows/glassops-deploy.yml@<full ref>`, such as `@refs/tags/v1`. Every repository that calls it shares that identity, so `--certificate-github-workflow-repository` with your own repository is what ties the signature to your runs. See [Identity and the repository pin](../reference/sigstore-signing.md#identity-and-the-repository-pin).

`Verified OK` means that workflow, in that repository, signed exactly those bytes, and that the signature is in the public transparency log. The payload is the whole PERMIT except the signature value, so read the decision, the target, the commit and the checks from it.

An HMAC PERMIT can only be checked by someone who holds `GLASSOPS_PERMIT_KEY`, so a published HMAC PERMIT shows what was decided but does not prove who decided it.

---

## Other CI systems

The step is the same in any CI. Upload `.glassops/evidence/` with the CI's own artifact or release feature after the pipeline, also when it failed. See [Bitbucket and GitLab](other-ci.md).
