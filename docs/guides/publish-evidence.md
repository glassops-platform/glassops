# Publish governance evidence

> **Unreleased.** `glassops evidence pack` is on `main` and not in a release yet. See [what is in which release](../reference/releases-and-licenses.md#what-is-in-which-release).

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

The folder is `.glassops/evidence/<run>/`. `<run>` is the CI's run id (`GITHUB_RUN_ID`, `BITBUCKET_BUILD_NUMBER` or `CI_PIPELINE_ID`), or `local-<UTC time>` on a laptop. Set it with `--run`, or the whole folder with `--out`. See [`glassops evidence pack`](../reference/cli.md#glassops-evidence-pack) for every flag and exit code.

---

## What is in the folder

| File | When | What it is |
|---|---|---|
| `permit.json` | `gate` wrote a PERMIT in this run | The PERMIT, byte for byte as `gate` wrote it, so its signature still checks |
| `permit.payload.json` | The PERMIT is signed with Sigstore | The exact bytes the signature covers. It is the PERMIT with the signature value left empty, keys sorted and no spaces |
| `permit.sigstore.json` | The PERMIT is signed with Sigstore | The cosign bundle from the PERMIT's signature |
| `<step>.json` | For each step result in the results directory | The step's result, unchanged, such as `validate.json`, `gate.json`, `deploy.json`, `verify.json` and `exec.1.json` |
| `index.json` | Always | What the folder holds, described by [`schemas/evidence-index.json`](https://github.com/glassops-platform/glassops/blob/main/schemas/evidence-index.json) |

`index.json` records the run, the CI, the commit, the target's name, tier and kind, the decision (`allow`, `deny` or `none` when the run wrote no PERMIT), a summary of the PERMIT, the worst step status, and the name, size and sha256 of every file. A file in the results directory that the pack did not copy, such as one that is not valid JSON, is listed under `skipped` with the reason. `index.json` is written last, so a folder that has one is complete.

A PERMIT left behind by an earlier run is not this run's evidence. When the PERMIT is for another commit, or was issued before the run's first step started, the pack leaves it out, lists it under `skipped` and records the decision as `none`.

**The PERMIT holds the target's org Id** in `target.id`. The pack copies the PERMIT as signed, because changing any byte would break the signature. If you publish the folder, the org Id is public. An org Id is an identifier, not a credential. `index.json` does not repeat it.

---

## Publish to a GitHub release

This keeps every run's files as assets of one prerelease, named `<run>-<file>` so the runs do not collide. The job needs `contents: write`.

### In your own workflow

Add this step after `glassops run deploy`:

```yaml
      - name: Publish the evidence
        if: always()
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          dir=".glassops/evidence/${GITHUB_RUN_ID}"
          if [ ! -f "$dir/index.json" ]; then
            echo "No evidence folder, nothing to publish"
            exit 0
          fi
          mkdir -p evidence-upload
          for f in "$dir"/*; do
            cp "$f" "evidence-upload/${GITHUB_RUN_ID}-$(basename "$f")"
          done
          gh release view governance-evidence >/dev/null 2>&1 ||
            gh release create governance-evidence --prerelease \
              --title "Governance evidence" --notes "Evidence from governed runs."
          gh release upload governance-evidence evidence-upload/* --clobber
```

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
          path: evidence
      - name: Publish the evidence
        env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
        run: |
          dir="evidence/evidence/${GITHUB_RUN_ID}"
          if [ ! -f "$dir/index.json" ]; then
            echo "No evidence folder, nothing to publish"
            exit 0
          fi
          mkdir -p evidence-upload
          for f in "$dir"/*; do
            cp "$f" "evidence-upload/${GITHUB_RUN_ID}-$(basename "$f")"
          done
          gh release view governance-evidence >/dev/null 2>&1 ||
            gh release create governance-evidence --prerelease \
              --title "Governance evidence" --notes "Evidence from governed runs."
          gh release upload governance-evidence evidence-upload/* --clobber
```

Both jobs run in the same workflow run, so `GITHUB_RUN_ID` names the same folder.

---

## Check a Sigstore PERMIT without GlassOps

With [Sigstore signing](../reference/sigstore-signing.md), anyone can check a published PERMIT with `cosign` alone. Name the identity, issuer and repository you expect to have signed it:

```sh
cosign verify-blob \
  --bundle permit.sigstore.json \
  --certificate-identity https://github.com/acme/sf-app/.github/workflows/deploy.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-github-workflow-repository acme/sf-app \
  permit.payload.json
```

`Verified OK` means that workflow, in that repository, signed exactly those bytes, and that the signature is in the public transparency log. The payload is the whole PERMIT except the signature value, so read the decision, the target, the commit and the checks from it.

An HMAC PERMIT can only be checked by someone who holds `GLASSOPS_PERMIT_KEY`, so a published HMAC PERMIT shows what was decided but does not prove who decided it.

---

## Other CI systems

The step is the same in any CI. Upload `.glassops/evidence/` with the CI's own artifact or release feature after the pipeline, also when it failed. See [Bitbucket and GitLab](other-ci.md).
