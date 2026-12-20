# The go-steer-surveyor GitHub App: setup for shadow mode

Status: steps 1 to 5 are done. The App exists: App ID `5971919`, installation
`186972843` (go-steer, core-agent only). Its permissions match step 1, both
secrets are in Secret Manager, and the service runs on GKE behind
`https://136-82-238-248.sslip.io/webhook`. The one remaining step is step 6:
the maintainer turns on the webhook.

This is the runbook for the App surveyor reviews pull requests as, and
the Google Cloud pieces its service runs on. It follows
[DESIGN.md](./DESIGN.md) §3 (architecture), §6.4 (permissions) and §9
(rollout). The first stage is **shadow mode on core-agent**:
- surveyor reviews every non-draft PR;
- it posts its findings as a comment-only review;
- its `surveyor` check is required: a PR can't merge until surveyor has
  reviewed it, but the check never approves or requests changes, and a
  complete review passes whatever it found (see below).

Steps 1 to 4 and 6 are the maintainer's; step 5 is surveyor's own setup,
done once the maintainer approved it. Steps 1 to 5 stay here as the record
of how things were set up, and as the steps to repeat if they ever have to
be redone.

## 1. Create the App (maintainer, about 10 minutes)

GitHub → go-steer organization settings → Developer settings → GitHub
Apps → New GitHub App.

- **Name:** `go-steer-surveyor`
- **Homepage URL:** `https://github.com/go-steer/surveyor`
- **Webhook:** uncheck **Active** for now, and leave the URL and secret
  empty. Step 6 turns it on once the service is running.
- **Where can this App be installed:** Only on this account.

**Repository permissions:**

| Permission | Access | Why |
|---|---|---|
| Pull requests | Read and write | Read the PR and post a review with inline comments |
| Checks | Read and write | Create and update the `surveyor` check run |
| Contents | Read | Fetch the PR's commits to review them. Raised to write only if GitHub requires it for surveyor's approval to count; that's DESIGN.md §10.2, tested before enforce mode, not needed for shadow |
| Metadata | Read | Required by GitHub |
| Everything else | **No access** | No administration, workflows, issues, actions, secrets, environments or deployments. With these permissions surveyor can't push, can't touch rulesets or branch protection, and can't edit workflow files, even if its token leaked |

**Organization and account permissions:** none.

**Events:** these can be chosen now or in step 6; the list is in step 6.
**Pull request** is the one that starts reviews, so make sure it is
ticked.

## 2. Install it (maintainer)

On the App's page, choose Install App → go-steer → **Only select
repositories** → `core-agent`. Add repos one at a time as the rollout
reaches them: `shipmind`, then `k8s-lookout`.

## 3. Store the private key and webhook secret (maintainer)

Enable the Secret Manager API before creating either secret:

```sh
gcloud services enable secretmanager.googleapis.com --project go-steer-drydock
```

On the App's settings page, choose **Generate a private key**. This
downloads a `.pem` file. Upload it to Secret Manager in `go-steer-drydock`,
then delete the local copy only after the upload succeeds:

```sh
key_file="$HOME/Downloads/surveyor-app.pem" # Replace with the downloaded path.
gcloud secrets create surveyor-app-key --project go-steer-drydock \
  --replication-policy=automatic --data-file="$key_file" &&
  rm -- "$key_file"
```

Generate 32 random bytes as 64 hex characters. Command substitution strips
the trailing newline, and `printf` sends the value to Secret Manager without
adding it back:

```sh
(
  webhook_secret=$(openssl rand -hex 32) &&
    printf '%s' "$webhook_secret" | gcloud secrets create surveyor-webhook-secret \
      --project go-steer-drydock --replication-policy=automatic --data-file=-
)
```

Only the service's runtime identity (step 5) gets standing read access to
these two secrets. For step 6, have an authorized IAM administrator grant the
maintainer's Google identity `roles/secretmanager.secretAccessor` on
`surveyor-webhook-secret` only. The administrator must remove that grant as
soon as the maintainer sets the GitHub webhook secret or stops the attempt.
The maintainer needs no read grant on `surveyor-app-key`.

## 4. Send the IDs (maintainer)

Send surveyor's operator these two values. Neither is secret.

- **App ID:** shown on the App's settings page under "About". For
  go-steer-surveyor it is `5971919`.
- **Installation ID:** the number at the end of the URL on Organization
  settings → GitHub Apps → go-steer-surveyor → Configure, for example
  `…/settings/installations/12345678`. For the go-steer installation it is
  `186972843`.

## 5. Cloud setup (done)

Everything lives in `go-steer-drydock`. The cluster is GKE Autopilot, so
it is billed per running pod: a few dollars a day with one small pod
waiting for webhooks, plus Vertex AI usage per review.

The service code (`internal/service`, `cmd/surveyor/serve.go`) and its
manifests (`deploy/`) are on branch `feat/prompt-experiments`, not yet on
`main`. These are the commands that were run:

```sh
P=go-steer-drydock R=us-central1
gcloud services enable container.googleapis.com artifactregistry.googleapis.com \
  aiplatform.googleapis.com secretmanager.googleapis.com --project $P

# Runtime identity for the service (Workload Identity, no keys).
gcloud iam service-accounts create surveyor-runtime --project $P \
  --display-name "surveyor service"
SA=surveyor-runtime@$P.iam.gserviceaccount.com
gcloud projects add-iam-policy-binding $P --member serviceAccount:$SA \
  --role roles/aiplatform.user
for s in surveyor-app-key surveyor-webhook-secret; do
  gcloud secrets add-iam-policy-binding $s --project $P \
    --member serviceAccount:$SA --role roles/secretmanager.secretAccessor
done

# Results history: one JSON per review, for comparing shadow-mode findings
# with what was fixed.
gcloud storage buckets create gs://$P-surveyor-results --project $P --location $R \
  --uniform-bucket-level-access
gcloud storage buckets add-iam-policy-binding gs://$P-surveyor-results \
  --member serviceAccount:$SA --role roles/storage.objectAdmin

# Images and cluster.
gcloud artifacts repositories create surveyor --project $P --location $R \
  --repository-format docker
gcloud container clusters create-auto surveyor --project $P --region $R

# Bind the Kubernetes service account to the runtime identity.
gcloud iam service-accounts add-iam-policy-binding $SA --project $P \
  --role roles/iam.workloadIdentityUser \
  --member "serviceAccount:$P.svc.id.goog[surveyor/surveyor]"
```

Then `surveyor serve` was deployed with `deploy/surveyor.yaml`, following
`deploy/README.md`:
- **Image:** Cloud Build returned `PERMISSION_DENIED`
  (`serviceusage.services.use`) for the maintainer's account, so images are
  built locally with `docker build` and pushed to the `surveyor`
  Artifact Registry repo using a throwaway `DOCKER_CONFIG`.
- **HTTPS:** the Ingress uses the static global IP `surveyor-ip`
  (`136.82.238.248`) and a Google-managed certificate for
  `136-82-238-248.sslip.io`, the IP's sslip.io name.
- **Webhook URL:** `https://136-82-238-248.sslip.io/webhook`.

## 6. Turn on the webhook (maintainer, after step 5)

On the App's settings page:
1. **Webhook URL:** `https://136-82-238-248.sslip.io/webhook`.
2. **Webhook secret:** use the temporary read grant described in step 3
   to retrieve the value once:

   ```sh
   gcloud secrets versions access latest --secret surveyor-webhook-secret \
     --project go-steer-drydock
   ```

   Paste it directly into the field. After saving, have the IAM administrator
   remove the temporary grant. Have them remove it if you abandon setup, too.
3. Check **Active**, then under **Subscribe to events** check:
   - **Pull request:** surveyor reviews on opened, synchronize, reopened
     and ready for review; it skips drafts.
   - **Check run:** for "re-run" (`rerequested`) on the `surveyor` check.
   - **Pull request review, Pull request review comment, Pull request
     review thread:** recorded to the results bucket, never acted on, so
     shadow mode can measure which inline comments, surveyor's and other
     reviewers', got a reply in their review thread, were resolved, or
     were fixed.

   As of 2026-11-29 the App is subscribed to Check run and the three review
   events, but not yet to **Pull request**; without it surveyor never
   starts a review.

   `issue_comment` (for `@surveyor` commands) is left out until commands
   exist. So replies posted in the PR conversation, for example to
   findings summarised in a review body, are not recorded; only replies in
   review threads are.
4. Save. GitHub sends a ping; the App's "Advanced" tab shows whether the
   service answered it.

## Enforce mode

`mode: enforce` (the go-steer App's entry in the `surveyor-apps`
ConfigMap, `deploy/surveyor.yaml`) makes the
`surveyor` check gate on surveyor's blocking findings. Everything below
under "Shadow-mode behaviour" still applies, except for the check's
conclusion and the review's opening note. Results are recorded as in
shadow mode, with `"mode": "enforce"`.

- **The check fails while any blocking thread is open.** Each blocking
  finding is an inline thread, tagged with a hidden marker. A complete
  review ends **success** when none of surveyor's tagged threads on the
  pull request is unresolved (outdated ones from earlier heads count too),
  and **failure** ("N blocking findings open") otherwise.
- **Resolving the thread is the override.** Fix the finding, or reply with
  why it doesn't apply, then resolve the thread. surveyor re-evaluates the
  head's check on every thread resolved or unresolved, so the check turns
  green when the last blocking thread is resolved, with no new review. A
  failed update is retried, and the reconciler's next pass (every 5
  minutes) repairs one that is still wrong.
  Whether the author fixed or answered a finding is recorded, as before.
- **Should-fix findings, nits and pre-existing findings never fail the
  check.** Should-fix threads still hold the merge where conversation
  resolution is required, like any thread.
- **Some failures only a re-run clears:** an incomplete or failed review
  (as in shadow mode), and blocking findings GitHub refused to place
  inline, which are listed in the review body and can't be resolved.
- **A head whose change is unchanged** (a rebase, or a merge from the base
  branch) keeps the earlier verdict: it fails if the review it carries
  over failed or was incomplete, and otherwise follows the open threads.
  If that earlier review is still finishing (a newer push superseded it
  as it posted), the check waits up to 3 minutes for its verdict, then
  fails closed.
- **A final review** posts no check of its own; its new blocking threads
  turn the head's check to failure, even when the final review itself
  was incomplete. Blocking findings it couldn't post as threads fail the
  head through a new `surveyor` check run, which a running review can't
  overwrite and resolving threads doesn't clear. Right after the switch, it also gates a passing
  shadow-mode check on its threads; failed and incomplete checks are
  never cleared this way.
- **A review that has started posting finishes,** even if a newer push
  cancels the job: a cancelled check always means no review was posted.
- **Approvals, in the repositories listed in the App's `approve_repos`.**
  Approval follows the check:
  - **When it's given:** the head's check passes (a complete review, and
    no open blocking thread), so surveyor posts an `APPROVE` review for
    that commit.
  - **When it's withdrawn:** surveyor dismisses its approval when:
    - the check fails again (a thread reopened, a final review's new
      blocking findings);
    - a review is incomplete or fails;
    - a new review of the head starts and puts the check back in progress;
    - the pull request turns draft.

    An approval only ever stands on the current head; one left on an
    earlier push is dismissed.
  - **Each push needs its own approval,** given when that push's review
    passes.
  - **Never approved** (comment only), following `docs/DESIGN.md` §6.1:
    - drafts;
    - pull requests from forks;
    - authors who are neither an owner, member or collaborator nor have
      write access to the repository (first-time and outside
      contributors). The access check is there because an App sees a
      private organization member as a contributor;
    - bots, dependabot included;
    - any pull request touching a path its base branch's CODEOWNERS gives
      a code owner. An unreadable CODEOWNERS counts as owning everything.
  - **The verdict is computed:** approval follows the check, which counts
    threads, so nothing a model writes can produce one.
  - **It only counts if the ruleset asks for it:** the repository's
    ruleset must require an approval, and GitHub must count the App's
    (`docs/DESIGN.md` §10.2). Elsewhere, and in shadow mode, reviews stay
    `COMMENT`.
- Threads posted in shadow mode carry no marker and don't fail the check.

## Shadow-mode behaviour

- **Inline comments are review threads.** core-agent and surveyor require
  conversation resolution before merging (go-steer's standard ruleset does
  too), so a blocking finding posted inline must be resolved before the PR
  can merge (a reply alone doesn't count), as with a person's comment. The
  verdict and the `surveyor` check stay advisory; nits and pre-existing
  findings sit in the review body, which is not a thread.
  - **Blocking findings are threads even off the diff.** GitHub accepts
    inline comments only on lines the diff shows, so a finding on an
    unchanged line of a changed file sits on the nearest line the diff
    shows, and says which line it means. In shadow mode, blocking
    findings posted as threads were fixed 91% of the time, those listed
    in the review body 41%.
    - Only a finding in a file the change doesn't touch is listed in the
      review body, under "Blocking, in files this change doesn't touch".
      When GitHub rejects the inline comments, all of them go to the
      body. Neither gates the merge: the check still ends neutral. Read
      the review body as well as the threads.

- Every non-draft PR in an installed repo is reviewed when it opens and
  after each burst of pushes; see "Re-reviews" below. A newer push cancels
  a review still waiting or running for an older one.
- **Every author's PRs:** the App's `authors` in `deploy/surveyor.yaml` is
  empty since 2026-11-29 (it started with only the maintainer's). A
  list of logins limits reviews to those authors, but don't set one
  in a repo that requires the `surveyor` check: a PR by anyone else gets
  no check and can never merge (and the reconciler queues it again on
  every pass).
- **Every review is posted,** clean ones included ("No findings. Outcome if
  enforced: would approve."), so a PR shows that surveyor looked and lists it
  among the reviewers.
- **The review is a comment-only PR review** (`COMMENT`, never
  `REQUEST_CHANGES`; approval is a separate `APPROVE` review that follows
  the check, described under "Approvals"):
  - blocking findings inline;
  - pre-existing findings and nits summarised in the review body;
  - the computed outcome stated, but not acted on.
- **The `surveyor` check is required on core-agent** (pinned to the App, so
  nothing else can satisfy it): a PR can't merge until surveyor has reviewed
  its latest head. It gates on the review happening, not on the verdict:
  - a complete review ends **neutral**, whatever it found; blocking
    findings are enforced as review threads instead;
  - a review that couldn't read the whole change (diff over the prompt cap,
    a pass at its cap or cut short) ends **failure**, "Review incomplete".
    A person's review does not clear it: either re-run the check (which
    helps only when the cut was transient; a diff over the prompt cap stays
    incomplete), or the maintainer reviews the change and merges past the
    requirement;
  - a review that errored ends **failure**, "Review failed": re-run it from
    the Checks tab;
  - a superseded or interrupted review ends **cancelled**; only the latest
    head counts.
- **Results history:** each review's full result goes to the results
  bucket. After two to three weeks it's compared with what happened to
  each PR, and with CodeRabbit's advisory comments on the same PRs.

## Routing

Each pull request is reviewed in one of three lanes (`internal/route`). The
lane, and why it was picked, is named in the review's footer, in the
`surveyor` check's summary, and in the results record (`route`).

| Lane | When | Finder passes | Cost per review, measured |
|---|---|---|---|
| light | every changed file is docs, tests or generated | Sonnet, one pass with the completeness check (`omissions`) | about $0.60 |
| default | everything else | Sonnet `lenses` (three passes) and one Gemini 4 Hydrogen `omissions` pass | about $4.20 |
| deep | a sensitive path, over 1000 changed lines, over 8 directories, or the `review:deep` label | one Opus 5.5 and one Gemini 4 Hydrogen `omissions` pass | about $7 |

Every lane verifies with Sonnet (`SURVEYOR_VERIFY_MODEL`). The numbers come
from the replay harness (`docs/replay.md`): a second model family finds
defects a second pass on the same model misses. On the held-out set, Sonnet
`lenses` plus one Hydrogen pass found 57 of 71 defects and 13 of 21 known
bugs, against 52 and 10 with a second Sonnet pass. On the 25 deep-lane pull
requests of the December replay, Opus plus Hydrogen found 136 of 174
defects and 24 of 37 known bugs for $6.99 a review. Opus plus Neon found 146
and 27 for $12.02, and Opus alone 111 and 21 for $2.93
([2026-12 results](./replay/2026-12-core-agent-deep-and-rules.md)).

- **The rules.**
  - Line and directory counts leave out light files.
  - A built-in light file on a built-in sensitive path
    (`pkg/auth/auth_test.go`) stays light.
  - A repository's `deep_paths` patterns with a slash name paths
    explicitly and always count, docs and tests included, so a repository
    can send Markdown agent manifests deep. Name patterns (no slash) act
    like the built-ins and skip docs and tests.
  - Deep wins over light: a repository's `light_paths` never hide a
    sensitive file.
  - Built-in sensitive paths are any path element matching `*auth*`,
    `*security*`, `*secret*`, `*credential*`, `*crypto*`,
    `*permission*`, `*sandbox*`, `*token*`, `*tls*` or `*rbac*`, and
    `.github/workflows/**`, `.github/actions/**`, `.github/surveyor.yaml`
    and `CODEOWNERS` (a change that weakens review or gating gets the
    strongest review).
  - Built-in light files are `*.md`, `docs/`, `*_test.go`, `testdata/`,
    `changelog.d/**`, `LICENSE`, `go.sum`, `*.pb.go`, `*_gen.go` and
    `zz_generated*`.
- **A repository adds its own paths** in `.github/surveyor.yaml`, read from
  the default branch tip, so a pull request can't reroute its own review
  and one branched long ago is routed by today's config:

  ```yaml
  routing:
    deep_paths: [pkg/approval/**, pkg/models/**]
    light_paths: [examples/**]
  ```

  A pattern without a slash matches any path element; one with a slash
  matches the whole path, with `**` spanning directories. A config that
  doesn't parse is ignored (the review says so) and the built-in rules
  apply.
- **Adding the `review:deep` label** re-reviews the current head in the
  deep lane. Removing it doesn't re-review.
- **Trying rules before they land:** `surveyor route --repo owner/name
  [--config file] PR...` prints each pull request's lane without reviewing.
  Over core-agent's 168 pull requests from November 2026, the built-in
  rules plus its config put 15% in light, 46% in default and 39% in deep.
- **Changing the lanes:** `SURVEYOR_LANES` in `deploy/surveyor.yaml`, as
  `lane=model:style,...;...` (default in `route.DefaultLanes`).

## Rules

Codified review rules are the lessons of earlier reviews, written down so
every later review applies them. They come in two layers, both read from
the default branch tip: a pull request can't rewrite the rules it is
reviewed against, and one branched long ago still gets today's rules.

- **Organisation rules** apply to every repository of the owner. They live
  in `surveyor.yaml` at the root of the owner's `.github` repository
  (`go-steer/.github`), under `rules:`.
- **Repository rules** add to them, under `rules:` in the repository's
  `.github/surveyor.yaml`.

```yaml
rules:
  - id: ctx-first                  # kebab-case, unique; findings cite it
    severity: should_fix           # the most a finding under it can be:
                                   # important, should_fix (default) or nit
    floor: should_fix              # optional: the least a confirmed finding
                                   # under it can be (not above severity)
    paths: ["*.go"]                # only changes touching these; routing's
                                   # pattern syntax; empty = every change
    rule: Pass context.Context as the first argument.
    why: Cancellation must reach every call that can block.
    bad: "func Load(name string, ctx context.Context)"
    good: "func Load(ctx context.Context, name string)"
    origin: [https://github.com/go-steer/core-agent/pull/1601#discussion_r123]
    overridable: false             # organisation rules only (below)
```

- **Size limits.** A rule's text (rule, why, bad and good) can be up to
  4 KiB, and a layer's rules up to 48 KiB together. Every finder prompt
  carries them beside the diff. A layer over a limit doesn't parse, so it
  is skipped with a warning.
- **Repositories can't weaken organisation rules.** A repository rule with
  an organisation rule's id replaces it only if that rule says
  `overridable: true`; `disable_rules: [id, ...]` turns off only overridable
  rules. Anything else is ignored, with a warning in the service log.
- **A finding that breaks a rule cites it.** The finder sees the rules for
  the files the change touches and puts the rule's id on its finding. A
  rule caps the finding's severity, so a nit rule never blocks; the
  verifier checks the breach against the rule's text. The comment names
  the rule and links its first `origin`. An id that isn't one of the
  change's rules is sent back to the finder to fix.
- **A floor makes a class of defect always count.** `floor: important`
  on a rule (with `severity: important`) raises every confirmed finding
  under it to important, so it blocks in enforce mode even when the
  verifiers rated it lower or disagreed. Use it for defects that must
  never merge, like deleting a path the caller passed in. Findings the
  verifier only rated plausible, and pre-existing ones, keep their
  severity. Builds before the floor ignore the field.
- **Design principles.** `principles: [docs/DESIGN.md, ...]` (up to 8
  documents, 64 KiB each) gives the finder design documents to hold the
  change to. A finding that a change goes against one must quote the
  passage, and surveyor checks the quote is in the document (ignoring
  whitespace and emphasis) before accepting it: a preference with no
  passage behind it isn't a finding. The comment quotes the passage.
- **Review playbook.** `playbook: docs/review.md` names a rulebook: how the
  maintainers want changes reviewed. The finder follows it like
  `AGENTS.md`.
- **A broken file is skipped, not fatal.** A layer that doesn't parse is
  ignored with a warning, and the other layer still applies. An
  organisation `.github` repository the App can't read (GitHub answers 404
  for it as for a missing one) is warned about too, rather than taken to
  mean the organisation has no rules. Failing to
  read the files fails the review, which is retried: a review without its
  rules would pass what they forbid.
- **Trying rules before they land:** `surveyor review --rules-config file`
  stands in for the repository's `.github/surveyor.yaml`, and `--org-rules
  file` for the organisation's file.
- **Harvesting rules** from findings people acted on:

  ```sh
  go build -o bin/replay ./dev/replay
  bin/replay harvest collect --repo go-steer/core-agent --since 2026-11-01 --out H
  bin/replay harvest propose --dirs H [--replay-dirs D1,D2] --out C
  ```

  - **collect** reads surveyor's threads on merged pull requests: whether
    the line changed after the comment, and the replies. A thread that was
    only resolved doesn't count, since resolving is also how a finding is
    overridden. Like `C` below, `H` must be your own directory, not
    world- or group-writable.
  - **propose** gives that evidence to Opus, which proposes rules. It can
    also take findings a replay judge labelled real (`--replay-dirs`,
    directories from `replay select`, `run` and `judge`;
    [replay.md](./replay.md)).
  - **Credentials:** both commands need a GitHub token (`GH_TOKEN`,
    `GITHUB_TOKEN` or `gh auth token`) that can read the repositories and
    their organisation's `.github`. `propose` also calls Vertex AI with
    Application Default Credentials, in `--project go-steer-drydock` by
    default.
  - **What propose checks:**
    - each rule cites evidence from two or more pull requests;
    - an organisation rule cites two or more of one owner's repositories;
    - its id isn't already used where it would land;
    - the destination file, with the new rules, still loads.

    If the rules in force can't be read cleanly, `propose` stops.
  - **Output:** each run writes a new directory, `C/run-<id>/`, which
    appears whole or not at all and never replaces an earlier run's:
    - `candidates.yaml` has one YAML document per destination file (add
      its rules to that file's `rules:` list);
    - `candidates.md` lists each rule's evidence.

    Both are private to the user, and `C` must be your own directory,
    not world- or group-writable; that is checked before any model call.
    A run that stopped after accepting candidates (cut short, failed, or
    interrupted by one Ctrl-C or SIGTERM) writes
    `C/run-<id>-incomplete/` and exits non-zero. One that stopped before
    accepting any writes nothing. A second Ctrl-C or SIGTERM ends the
    process at once, possibly before the incomplete run is written.
  - **The checks only filter candidates.** A person lands the rules with a
    pull request to the destination file. That file is code-owned, and its
    review is where a candidate is judged, including whether it rewords a
    rule that already exists.

  The first run, on core-agent's 136 threads from November plus two judged
  replays, proposed 16 rules for $1.18.

## The author's adversarial review

Repositories with a `review-gate` check ask the author of a pull request to
record their own skeptic pass in the description, under an "Adversarial
review" heading or in a paragraph starting "Adversarial review:".

- **The finder gets it as claims to test, not assurance.** It still reviews
  an area the section says was checked. It also checks the section's
  specific claims against the code, such as a case handled, an error path
  covered, or a test that fails without the fix.
- **A finding can name the claim it contradicts** (`self_review`). The
  claim must appear in the section verbatim, so a finding can't pin a
  claim on the author that they never made. The comment quotes it, and the
  results bucket records it, so self-reviews can be measured: how often a
  blocking finding falls in an area the author said they checked.
- **The verifier sees the claim as what the author believed**, not as
  evidence either way.

## Severity

A finding is one of:
- **important (blocking).** A defect the change introduces that ordinary
  use will reach, with a serious result: a security or permission hole,
  data loss or corruption, a crash, hang or leak in normal operation, a
  wrong result people rely on, a broken build, test, migration or
  contract, or money or quota spent past a limit meant to stop it. Only
  these make the outcome "request changes".
- **should fix.** Real and worth fixing, but not worth holding the merge:
  an unusual trigger, a milder result, easy to notice and recover from, or
  only diagnostics, docs, tests or marginal performance. Posted as a
  thread marked "should fix, not blocking".
- **nit** and **pre-existing,** listed in the review body.

The finder proposes a severity and the verifier decides it, by the same
criteria. The verifier may lower it, never raise it, and must give one for
any finding it doesn't refute. A finding still important after that gets a
second, independent verifier, and stays important only if that one agrees;
otherwise it is should fix (pre-existing if the second says so).

Why: in shadow mode, 143 findings were posted as blocking, and a judge
found only 10 of them deserved to block. Replaying the verifier over those
findings with these criteria kept 3–5 as important; most of the rest
became should fix. One verifier's severity call varied between runs (2 of
19 findings important in either of two runs were important in both),
hence the second check. Where the line sits is a judgment call: the
maintainer reviewed the disputed findings (2026-12-04) and agreed that
spend-cap bypasses through normal features block, while opt-in and
edge-case defects are should fix. Since core-agent requires every review
thread to be resolved before merging, a should-fix thread still has to be
answered; severity decides only whether surveyor requests changes.

### Decision-model scores (shadow)

With `SURVEYOR_DECIDE_MODEL` set (`gemini-decision-2`), every published
review's findings, the verifier's refuted ones too, are scored by a
decision model: the probability that each is real, a nit or a false
alarm, and that it should block. The scores go into the review's record
in the results bucket (`decision`, lined up with `result.findings` and
`result.refuted`), and nothing acts on them. On the replay sets the model
told real findings from nits far better than the finder's severity or the
verifier's verdict ([replay
results](./replay/2026-12-decision-model.md)); the shadow records test
that on live findings, against how their threads end, before any score
changes a finding's severity.

Scoring runs in the background once the review is posted and its record
written, outside the review workers, so it delays neither the check nor
other reviews; it then rewrites the record with the scores, only if no
newer review of the same head wrote it meanwhile (otherwise the scores are
dropped). It costs about $0.01–0.03 a review (input only, $0.10 per
million tokens), is bounded at 2 minutes, stops on shutdown, and a failure
is recorded in the record and logged, never failing the review. The model is served by Vertex AI's Decisions
API in the `global`, `us` and `eu` locations (`SURVEYOR_DECIDE_LOCATION`,
default `global`), and needs only `roles/aiplatform.user`, which the
runtime service account has.

## Re-reviews

Reviewing every push in full was the main cost in the first two days of
shadow mode (#1646 had 9 heads and cost $39.77), and each full re-review
also reported findings in code an earlier review had already passed.
Re-reviews now work in three steps:

- **A push waits before its review starts** (`SURVEYOR_SETTLE`, default
  4m). A newer push replaces the waiting review at no cost, so a burst of
  pushes is reviewed once, at its last head. Opening a PR waits too;
  marking it ready for review, re-running the check and adding
  `review:deep` start at once.
- **Later pushes are reviewed incrementally.** The finders review only
  what changed since surveyor's last review, with the rest of the change
  as context. They also read surveyor's earlier findings and every reply
  to them, and don't report a finding again that was fixed, answered or
  declined. Incremental reviews route only what changed and never run
  deep.
  - What changed is judged file by file, on the change's own hunks (added,
    removed and context lines, and each hunk's enclosing function, but not
    line numbers or blob hashes): the change now against the change as it
    stood at the last reviewed head, each against its own base. A rebase,
    a force-push or a merge from the base branch therefore doesn't force a
    full review, and what a merge brings in isn't reviewed. An edit moved
    elsewhere, or base changes right next to one, count as changed.
  - When the new commits follow the reviewed head, the finders see just
    their changes to those files; after a rebase or force-push, those
    files' whole current changes.
  - A rebase that leaves the change's own lines alone has nothing to
    review, and neither has a head surveyor already reviewed (a reopened
    PR, say): the check ends neutral ("no change since the last review")
    without running a model or posting a review. #1655 paid for two full
    deep reviews of an already-reviewed head ($11 each) before this.
  - A check re-run, adding `review:deep`, or an earlier head GitHub no
    longer has reviews the whole change.
  - The history comes from the PR itself: each review ends with a hidden
    `<!-- surveyor kind=... head=... -->` marker, so a restart loses
    nothing. A surveyor review without a marker counts as full.
- **A quiet PR that changed enough gets one final full review.** When the
  latest review of a PR was incremental and its head hasn't changed for
  `SURVEYOR_QUIET_AFTER` (default 30m), the reconciler looks at what
  changed since the last whole-change (full or final) review. If at least
  `SURVEYOR_FINAL_MIN_LINES` (default 50) lines changed outside docs,
  tests and generated files, it queues one fresh full review of the whole
  change; smaller changes had their incremental reviews, and the skip is
  logged. The final review routes what changed since the last whole
  review: deep when that touches a sensitive path or is large, otherwise
  default. Changed lines are counted with an order-aware line diff, so
  one line added to a long patch is one line. It posts no check run, so it never holds up a PR that is ready
  to merge; its blocking findings are review threads as usual.

Why the final review: on #1646 and #1647, 16 of the 28 new blocking
findings in later full reviews were in code an earlier review had already
seen, because a review samples (each run reads the change differently and
stops after a handful of findings). Incremental reviews would lose those;
one deliberate fresh look per PR recovers them, at the point where it
matters, instead of one per push.

Why the limits: in the first three days of incremental reviews on
core-agent (from 2026-11-30), five rebases each forced a full deep review
($7–22 each), and final reviews averaged $15, always deep, including a
second final on #1655 after a small push and finals after incremental
reviews of a few lines.

## Large pull requests

A diff over the 200 KB prompt cap used to leave the finders only the list
of changed files: they read files one by one, ran out of model calls, and
the review ended incomplete, failing the required check on every head.
From 2026-11-29 to 2026-12-04 that was 34 of 103 reviews, all of them on
core-agent's largest PRs (#1647 at about 430 KB, #1653 at 260 KB, #1654 at
230 KB), at $17–25 each.

Such a diff is now reviewed in parts: whole files in diff order (so a
package's files and their tests stay together), each part up to 150 KB.
Every finder pass of the lane runs once per part, with that part's diff
in its prompt and the whole PR's file list as context, at most four
finders at once. The findings are de-duplicated and verified together, as
for one part. The check summary says how many parts ran. A single file's
diff over the cap still leaves its finder only the file list, and the
review is incomplete.

Before splitting, a diff over the cap has each deleted file's removed
lines replaced by one line giving their count; the file's header stays,
so the deletion is still reviewed against the code that remains. A
clean-up PR is mostly deletions: core-agent #1733 deletes 376 of its 416
files, 4.2 MB of its 4.25 MB diff, and collapsed it is 219 KB in 2 parts.

GitHub serves no diff of a pull request with more than 300 files (HTTP
406, `too_large`), but still serves the same base...head diff from the
compare API. The service takes its diff from compare already; `surveyor
review` falls back to it.

## Fault tolerance

The `surveyor` check is required, so a lost review blocks a merge. The
service heals itself:

- **The reconciler:** at startup and every 5 minutes it lists each
  installation's open, ready pull requests. It queues a review for any
  head whose `surveyor` check is:
  - missing: a webhook was missed, for example during a deploy, and GitHub
    doesn't retry deliveries;
  - stuck in progress for over an hour (the time limit plus 15 minutes);
  - cancelled by a restart.

  It never interrupts a review that's already running. A failed check is
  left for a person to re-run.
- **Retries:** a failed attempt (a model rate limit, a GitHub or git
  hiccup) is retried after 30 seconds and again after 2 minutes. The check
  stays in progress and says "Retrying", so a transient error never shows
  as a failed review.
- **Time limit:** a review that runs past `SURVEYOR_REVIEW_TIMEOUT`
  (default 45 minutes, enough for a large PR reviewed in parts), retries
  included, fails ("Review failed: re-run this check") instead of holding
  the check.
- **Shutdown:** on SIGTERM, running reviews end "Interrupted", and the
  reconciler picks them up after the restart.

Still open before verdict enforcement or org-wide rollout: a durable queue
and more than one replica, so that deploys don't pause reviews at all.

## Revoking

- Remove a repository from the App installation to stop surveyor there.
- Remove the runtime identity's bindings or disable the Secret Manager
  versions to block future reads through those paths. A copied GitHub App
  private key remains valid until revoked in GitHub.
- If the key may have leaked, [suspend](https://docs.github.com/en/apps/maintaining-github-apps/suspending-a-github-app-installation)
  or uninstall each affected installation, then
  [delete the compromised key](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/managing-private-keys-for-github-apps#deleting-private-keys)
  in the App settings. GitHub requires a replacement key before deleting the
  only key. [Revoke any issued installation tokens you still hold](https://docs.github.com/en/rest/apps/installations#revoke-an-installation-access-token).
  Keep access blocked until any tokens you cannot revoke have expired
  (installation tokens expire one hour after issuance).
- Every secret read appears in Cloud Audit Logs, once Data Access logs are
  enabled for Secret Manager.

## Replacing a key or the webhook secret

Step 3's `gcloud secrets create` only works the first time. Once the secrets
exist, rotate them by adding a version. The service reads both secrets at
startup, so restart it after adding one, and only then retire the old
version or key.

**A new App private key** (after a leak, or routine rotation):

1. Generate a new private key on the App's settings page.
2. Store it as a new version, then delete the local file:

   ```sh
   gcloud secrets versions add surveyor-app-key --project go-steer-drydock \
     --data-file=<path to the new .pem> && rm <path to the new .pem>
   ```

3. Restart the service so it reads the new version, and confirm it starts:

   ```sh
   kubectl -n surveyor rollout restart deploy/surveyor
   kubectl -n surveyor rollout status deploy/surveyor
   ```

4. Delete the old key in the App's settings, and disable the old secret
   version: `gcloud secrets versions disable <old version> --secret
   surveyor-app-key --project go-steer-drydock`.
5. If access was suspended while the key was replaced (see Revoking),
   restore it now.

**A new webhook secret:** add a version from a fresh random value, restart
the service, then paste the new value into the App's webhook settings
(step 6). Deliveries between the restart and the paste fail signature
checks; redeliver them from the App's Advanced tab.

```sh
openssl rand -hex 32 | tr -d '\n' | gcloud secrets versions add surveyor-webhook-secret \
  --project go-steer-drydock --data-file=-
kubectl -n surveyor rollout restart deploy/surveyor
```

## More than one organisation

One deployment can serve several organisations, each with its own
**private** App ("Only on this account"), so GitHub itself keeps every
App inside its organisation (#46). `serve --apps <file>`
(`SURVEYOR_APPS`) lists the Apps; without it, the single-App flags
(`--app-id`, `--mode`, ...) describe one App on `POST /webhook`. The
deployment uses an Apps file, the `surveyor-apps` ConfigMap in
`deploy/surveyor.yaml`, mounted at `/etc/surveyor/apps.yaml`.

```yaml
apps:
  - name: go-steer            # webhook path /webhook/go-steer; shown in logs and records
    owner: go-steer           # the only account whose repositories it reviews
    app_id: 5971919
    slug: go-steer-surveyor   # the App's bot login without [bot]
    key_secret: projects/go-steer-drydock/secrets/surveyor-app-key
    webhook_secret: projects/go-steer-drydock/secrets/surveyor-webhook-secret
    mode: enforce             # shadow (the default) or enforce
    approve_repos: [go-steer/surveyor, go-steer/core-agent]
    authors: []               # empty: every author
    legacy_path: true         # also serve POST /webhook, the URL set up before --apps
```

Every field is required except `mode`, `approve_repos`, `authors` and
`legacy_path`. Each App has its own key, webhook secret, bot login, mode,
approval repositories and authors. The models, lanes, workers, results bucket and
decision model are shared. `serve` refuses to start on a malformed entry,
a name, owner or App ID used twice, an approval repository outside the
App's owner, or a leftover single-App flag or environment variable
(`--app-id`, `--mode`, `SURVEYOR_APPROVE_REPOS`, ...), which would
otherwise be ignored.

**What keeps the organisations apart:**
- A delivery is verified only with the secret of the App whose path it
  came to, and refused unless GitHub's
  `X-GitHub-Hook-Installation-Target-ID` header names that App and the
  repository belongs to its owner. The single App the flags describe is
  checked against its App ID too.
- Jobs, activity and records carry the App's name, and each runs under its
  App's installation tokens; a review of a repository outside the App's
  owner is refused.
- Each App's reconciler walks only its own installations and skips any
  repository outside its owner.
- When every worker is busy, waiting reviews are served round-robin by
  App, so a burst in one organisation can't starve another.
- Organisation rules stay per owner: `<owner>/.github/surveyor.yaml`
  applies to that owner's repositories only.

**Adding an organisation** (no code change):
1. Create the App in the organisation as in step 1, with the same
   permissions and events, "Only on this account", and the webhook URL
   `https://<host>/webhook/<name>` with a fresh secret.
2. Store its private key and webhook secret in Secret Manager as
   `surveyor-<name>-app-key` and `surveyor-<name>-webhook-secret` (step 3),
   and give the runtime service account `roles/secretmanager.secretAccessor`
   on both.
3. Add its entry to the `surveyor-apps` ConfigMap in
   `deploy/surveyor.yaml`, leaving `mode` unset (shadow). Apply it and
   restart the service when no review is running: the file is read at
   start (reloading it live is #47).
4. Install the App on the chosen repositories, plus the organisation's
   `.github` repository if it has organisation rules.
5. After a trial, set `mode: enforce`, require the `surveyor` check from
   this App in the organisation's ruleset, and list any repositories to
   approve under `approve_repos`.

**Removing one:** uninstall or delete the App, remove its entry, restart,
and delete its two secrets.
