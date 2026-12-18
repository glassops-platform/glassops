# GitHub API fixtures

These files are real responses from the GitHub REST API for this repository. They were
scrubbed before they were committed. The approval comment in `run-approvals.json` was replaced
during scrubbing. Do not edit them by hand to suit a test. When the API
changes its output, capture it again.

| File | Endpoint | What it shows |
|---|---|---|
| `commit-pulls.json` | `GET /repos/{owner}/{repo}/commits/{sha}/pulls` | the pull request a merge commit came from, with its author |
| `commit-pulls-labelled.json` | the same endpoint for a commit whose pull request has labels | `labels` on each pull request |
| `commit-pulls-unknown.json` | the same endpoint for a SHA the repository does not have | HTTP 422, "No commit found for SHA". The body carries `status` as the string "422" |
| `pull.json` | `GET /repos/{owner}/{repo}/pulls/{number}` | a merged pull request. `merged_by` names who merged it |
| `pull-reviews.json` | `GET /repos/{owner}/{repo}/pulls/{number}/reviews` | a pull request with no reviews, an empty array |
| `issue-labels.json` | `GET /repos/{owner}/{repo}/issues/{number}/labels` | a pull request with no labels, an empty array |
| `deployments.json` | `GET /repos/{owner}/{repo}/deployments` | a deployment to the `glassops-deploy` environment |
| `run-approvals.json` | `GET /repos/{owner}/{repo}/actions/runs/{run_id}/approvals` | an approved environment review: state, approver login, comment and the environments it covered. Readable by a job's `GITHUB_TOKEN` with `actions: read` |
| `issue-events-labelled.json` | `GET /repos/{owner}/{repo}/issues/{number}/events` | `labeled` events, each with `label.name` and the `actor` who added it |
| `pull-labelled.json` | `GET /repos/{owner}/{repo}/pulls/{number}` | the pull request of `commit-pulls-labelled.json` and `issue-events-labelled.json`. Its final head came after its labels |
| `runs-pull-request-labelled.json` | `GET /repos/{owner}/{repo}/actions/runs?event=pull_request&head_sha={sha}` | the `pull_request` runs for that final head. The first was made after the labels, so they were for an earlier head |
| `commit-pulls-label-after-head.json` | `GET /repos/{owner}/{repo}/commits/{sha}/pulls` | a merge commit whose pull request has a label added after its final head |
| `pull-label-after-head.json` | `GET /repos/{owner}/{repo}/pulls/{number}` | that pull request, with its final head |
| `issue-events-label-after-head.json` | `GET /repos/{owner}/{repo}/issues/{number}/events` | the `labeled` event, after the first run for the final head |
| `runs-pull-request-label-after-head.json` | `GET /repos/{owner}/{repo}/actions/runs?event=pull_request&head_sha={sha}` | the `pull_request` runs for that final head |

In the two `runs-pull-request-*.json` files the `head_commit` author and committer emails were
replaced with `scrubbed@users.noreply.github.com`.
