# A decision model as a finding scorer and router (2026-12-18)

[Gemini Decision 2](https://docs.cloud.google.com/gemini/platform/models/gemini/decision)
(`gemini-decision-2`, Preview since 2026-12-15) doesn't write text. It answers fixed
questions (yes/no, multiple choice, or a score on a rubric) with calibrated
probabilities, at $0.10 per 1M input tokens, with output free. This tests whether
those answers can do jobs surveyor now gives to the finder's severity, the verifier,
or the size-and-path router.

**Setup:**
- **Data:** every judged finding in the November and December replay sets, merged
  per PR. That is 49 go-steer/core-agent PRs and 3,618 findings from surveyor
  variants and Claude Code. The blind Opus judge labelled 1,949 of them real,
  1,550 nits and 63 false alarms, and matched 480 to known bugs.
- **Findings judged twice:** two sets sometimes judged the same finding. If the
  judges gave it different labels, it counts as disputed and is left out of the
  label comparisons; that applies to 56 findings. It counts as a known bug if
  either judge matched one. The merge gives the same result in any order.
- **Tool:** `replay decide-audit` ([main.go](../../dev/replay/main.go)) makes two
  calls per PR:
  - **Routing:** title, body and diff only, which is what a router sees before any
    review. It asks for a 0–5 risk score, whether the PR needs a deep review, and
    whether a later change will have to fix a bug it introduces.
  - **Findings:** the diff and the numbered findings, each with what its finder
    claimed (file, line, category, severity, summary, scenario). Each finding gets
    real / nit / false alarm, using the judge's own definitions, and "should block
    the merge?".
- **Cost and repeatability:** 4.5M input tokens, $0.45, 35 seconds. One PR's diff
  was cut to fit the 262K-token input. A rerun gave identical probabilities.

## Real or nit

| scorer | AUROC, real vs nit |
|---|---|
| **model P(real)** | **0.870** |
| model P(block) | 0.860 |
| finder's severity | 0.753 |
| severity after verification (refuted lowest) | 0.750 |
| verifier's verdict | 0.540 (3,007 findings with a verdict; the model scores 0.858 on the same ones) |

Demoting findings whose P(real) falls below a threshold, as a filter before the
verifier would:

| P(real) below | nits demoted | real demoted | false alarms demoted | known-bug catches lost |
|---|---|---|---|---|
| 0.1 | 19% | 0.2% | 14% | 1 of 367 |
| 0.2 | 31% | 1.3% | 21% | 1 of 367 |
| 0.3 | 37% | 3.7% | 29% | 4 of 367 |
| 0.5 | 49% | 7.7% | 40% | 7 of 367 |

A catch is one reviewer run's findings about one known bug (a run judged in two
sets counts once). It is lost when every one of those findings is demoted.

- **Much better than what surveyor has.** The verifier's verdict hardly tells real
  findings from nits; it was built to catch false alarms, and nits are true.
- **The bar set beforehand is not met.** That bar was at least 50% of nits
  demoted for at most 2% of real findings. The usable range is 0.1–0.2: about a
  third of the nits go, for about 1% of real findings and 1 of 367 known-bug catches.

## Should it block

| scorer | AUROC, known bug vs other real | known bug vs everything else |
|---|---|---|
| **model P(block)** | **0.669** | **0.810** |
| model P(real) | 0.642 | 0.792 |
| finder's severity | 0.587 | 0.692 |
| severity after verification (refuted lowest) | 0.592 | 0.692 |

- **Important findings that are nits:** finders called 1,805 findings important,
  and the judge calls 413 of them nits.
- **Demoting at P(block) below 0.3:** 127 of them stop blocking. That is 78 nits,
  15 false alarms, 33 real findings (2 of them known-bug findings) and 1
  disputed one.

## False alarms

AUROC for the 63 false alarms against everything else: model P(false alarm) 0.840,
verifier's verdict 0.825. That is on a par, at about a thousandth of the cost.

## Routing

| scorer | AUROC, PRs that introduced a known bug | Spearman vs real defects |
|---|---|---|
| model risk score | 0.782 | 0.705 |
| model P(needs deep) | 0.782 | 0.704 |
| model P(later fix) | 0.782 | 0.708 |
| **lines changed** | **0.839** | 0.621 |

- **The three questions rank the PRs the same way.** The model has one notion of
  risk here.
- **No better than size.** If the lowest-scoring 20%, 30% or 40% of PRs go to the
  light lane, risk sends 1, 5 and 9 known-bug PRs there; lines changed sends 1, 4
  and 9.
- **A weak test.** 33 of the 49 PRs carry a known bug, because the sets were picked
  for later fixes. A month of every PR, clean ones included, would test routing
  properly.
- **Not tested:** choosing the deep lane's model per PR. There is no per-PR data on
  which model catches what.

## Caveats

- **The labels come from a model.** An Opus judge read the code with tools, while
  the decision model sees only the diff and the finding. Where they agree, it is
  agreement with another model. The known-bug catches are the firmer check, and
  they hold at low thresholds.
- **These aren't live findings.** They are replay candidates from many reviewers,
  not live surveyor's verified output after severity calibration (#22).
- **One repository, one run.** The answers are deterministic, so the run-to-run
  noise is the data's, not the model's.

## What it says

- **Score findings in shadow first.** Record P(real) and P(block) on live findings,
  at about $0.01–0.03 a review, without acting on them. Compare them with how the
  threads end (fixed, or resolved as not applying).
- **Then demote, don't drop.** That means posting P(real) below about 0.15 as a nit,
  and not blocking on an important finding with P(block) below about 0.3. Keep it
  off the merge gate's only path while the model is in Preview.
- **Don't build a routing classifier on this evidence.** Size and paths do as well.
