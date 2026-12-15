<img src="docs/assets/surveyor-logo.png" alt="surveyor logo: a ship under a magnifier" width="96" align="right">

# surveyor

AI code review for [go-steer](https://github.com/go-steer) pull requests.

A marine surveyor inspects a vessel and certifies it seaworthy. surveyor
reviews every pull request in the organizations it is installed in, posts
verified findings inline, and approves the pull request when nothing blocking
remains. Its approval is enough to merge, except on paths that
[`CODEOWNERS`](./.github/CODEOWNERS) reserves for a human.

> **Status: the review engine runs as a command; the GitHub App service is
> not built yet.** See [`docs/DESIGN.md`](./docs/DESIGN.md) for the
> architecture, the merge and security model, the configuration format, and
> the rollout plan.

## Try it

```sh
go install github.com/go-steer/surveyor/cmd/surveyor@latest
surveyor review --repo go-steer/core-agent --pr 1614
```

It checks out the pull request's head commit in a temporary directory,
reads the repository's rules (`AGENTS.md`, else `CLAUDE.md`) from the base
commit, and runs three focused finder passes (`--finder-style lenses`: logic
and contracts; completeness; concurrency, resources, security and API use)
and one verifier per finding, on Vertex AI (default `claude-sonnet-5-5` at
thinking level `high` in project `go-steer-drydock`; `--model`, `--level`,
`--project`, `--region` change that, and `--model gemini-4-hydrogen` and the
like run Gemini). It prints the outcome (approve, request changes, or
comment when the review could not read the whole change), the blocking and
pre-existing findings in full and nits one per line, or `--json`. Nothing
is posted.

The reviewer can read only the checkout and, read-only, a surveyor-owned Go
module cache holding the change's dependencies (`--deps=false` skips it).
It cannot write files, run commands or reach the network.

Credentials: Google Application Default Credentials for Vertex AI, and a
GitHub token from `GH_TOKEN`, `GITHUB_TOKEN` or `gh auth token`.

## In brief

- **A GitHub App served from GKE.** Webhooks in, reviews out. The App's
  private key lives in Secret Manager, never in GitHub Actions secrets, and
  models are reached on Vertex AI through Workload Identity.
- **Two model families review each change.** Each pull request is routed
  to a lane (docs/surveyor-app.md, "Routing"): Claude Sonnet plus a Gemini
  4 Hydrogen pass for most pull requests, Claude Opus plus Gemini 4
  Hydrogen for risky or large ones, and Sonnet alone for docs and tests. On the
  replay harness a second model family finds defects that a second pass
  on the same model misses.
- **Deterministic checks run first.** surveyor reviews after the repo's
  static analysis passes, and reads those results so it doesn't repeat them.
- **Code decides the verdict, not model text.** A finder pass proposes
  findings and an independent verifier pass checks each one. Only verified
  findings are posted, and approval is computed from their severities.
- **Runs everywhere, configurable everywhere.** Installed org-wide with
  defaults from `<org>/.github/surveyor.yaml`. A repo can opt out, tune
  settings, or add custom rules in `.github/surveyor.yaml`, which is always
  read from the base branch.
- **One binary, two front ends.** `surveyor review --pr N` runs the same
  review locally before a pull request is opened.

## How well it reviews

[`docs/replay.md`](./docs/replay.md) replays surveyor and Claude Code's
`/code-review`, PR-Agent and the CodeRabbit CLI on merged pull requests,
with a blind judge. On 30 core-agent PRs, surveyor with an Opus finder
caught as many known bugs as Claude Code (14 of 25), at about the same
cost and with no false alarms, though Claude Code found more defects
overall.

## License

Apache 2.0. See [`LICENSE`](./LICENSE).
