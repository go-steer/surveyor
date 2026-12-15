# Deep lane and codified rules (2026-12-15)

Two experiments on go-steer/core-agent pull requests from the December replay set:
- The set has 33 merged PRs, picked for having later bug fixes, with 46 known bugs.
- surveyor ran at 931218f (v0.2.0), with core-agent's routing config.
- The judge was claude-opus-5-5 at `xhigh`, blind: reviewers were hidden and findings shuffled. Method: [replay.md](../replay.md).

## Deep lane: which second finder

These are the 25 PRs that core-agent's routing sends to deep. Every arm verifies with Sonnet.

| deep lane finders | known bugs (of 37) | defects (of 174) | only this arm | real / nit / false alarm | cost per review | mean time | step cap hit |
|---|---|---|---|---|---|---|---|
| Opus + Gemini 4 Neon | **27** | **146** | 21 | 179 / 157 / 3 | $12.02 | 820s | 1 of 25 |
| Opus + Gemini 4 Hydrogen | 24 | 136 | 11 | 162 / 132 / 1 | $6.99 | 454s | 2 of 25 |
| Opus only | 21 | 111 | 6 | 122 / 73 / 0 | **$2.93** | **296s** | 4 of 25 |

- **The second finder is most of the cost.** Neon is about three quarters of it.
- **Hydrogen against Neon:**
  - Hydrogen found 136 defects to Neon's 146, at 58% of the cost.
  - 114 were the same. Neon found 32 that Hydrogen didn't, and Hydrogen found 22 that Neon didn't.
  - Opus alone found 94 of Neon's 146.
- **Noise is not measured here.** Each deep arm ran once. On 12 of these PRs, two runs of one configuration both caught 5 known bugs, but not the same ones: on #1431 each caught a bug the other missed. They found 58 and 67 defects. So a 3-bug gap on 37 known bugs is not established either way. Opus only's gap is larger: it missed 52 of Neon's defects and 6 more known bugs.
- **Decision:** deep is Opus plus Hydrogen (`route.DefaultLanes`), at about $5 less per deep review. It accepts a likely small loss in recall for a 42% lower cost.

## Codified rules: six cross-component rules

**Setup:**
- **PRs:** the 12 PRs carrying the 13 known bugs that no reviewer in the December replay caught.
- **Rules:** six, given as an organisation layer (`--org-rules`). They were written from five of those bugs plus #1668's `--out` deletion; the other eight bugs were held out. No rule names core-agent code.
- **Control:** a second run with the same binary, routing and day, and no rules.

| rule | catches |
|---|---|
| every-path-to-the-sink | a check added on one path into a sink but not on the others |
| wrappers-keep-properties | a wrapper changes how other code classifies the wrapped value |
| capability-closure | a scoped component is told to use something the scoping removed |
| every-exit-path | early returns skip the logging and cleanup the normal path does |
| retry-only-transient | retries of deterministic failures |
| destructive-on-given-paths | deleting a caller-supplied path without refusing `.`, `.git`, home or `/` |

| | known bugs (of 18) | training (5) | held out (8) | defects (of 82) | real / nit / false alarm | cost per review | step cap hit |
|---|---|---|---|---|---|---|---|
| rules | **12** | **5** | 3 | **73** | 93 / 75 / 0 | $11.37 | 3 of 12 |
| control | 5 | 0 | 1 | 67 | 78 / 76 / 2 | $11.01 | 1 of 12 |
| first run, no rules | 5 | 0 | 0 | 58 | 71 / 76 / 0 | $11.06 | 0 of 12 |

The 12 PRs carry 18 known bugs: the 13 targets (5 training, 8 held out) and 5 that reviewers had already caught in the December replay. Those 5 are #1431's SSE parser, artifact append and claimSync bugs, #1448's Markdown authoring path, and #1512's mid-turn audit append. The rules run and the control each caught 4 of those 5, and the first
run caught all 5:
- the rules run missed #1448's;
- the control missed #1431's SSE parser.

#1668 isn't among the 18; it was run on its own (below).

- **Training bugs:** all 5 caught (#1197, #1448, #605, #723, #1037), each by a finding that cites the matching rule.
- **#1668 at 9fb7350e:** the rules run caught `rm -rf` on the `--out` path under `destructive-on-given-paths`. Two deep runs without the rules missed it.
- **Held out, a weak effect.**
  - The #1431 card-URL bug was caught under `every-path-to-the-sink`, but the control caught it too, without the rule.
  - The #1512 audit-row bug was caught with no rule cited, which is probably run-to-run noise.
  - #619's retrieve_raw bug is the same class as #605. It was caught under `capability-closure`, rated a nit: a rule carries over to new PRs of its class.
  - Still missed:
    - #603: a library puts the subagent description into the child's prompt;
    - #619: a new boot-loaded file was left outside the write tier;
    - #1463, #1085 and #1120: state and queue invalidation.

  Rules don't find new classes of bug.
- **Noise:** 32 findings cited a rule: 20 real, 12 nits, 0 false alarms. Cost went up 3%.
- **Steps:** with rules, the finder hit its 60-step cap on the three largest PRs (#1197, #1448, #1512). It missed one #1448 bug the control caught.
- **Severity:** the rule-cited catches were should_fix, apart from one important and one nit. In enforce mode, a caught data-loss bug like #1668 doesn't block.

Follow-ups:
- [#30](https://github.com/go-steer/surveyor/issues/30): step budget when rules are loaded.
- [#31](https://github.com/go-steer/surveyor/issues/31): severity floor.
- [#32](https://github.com/go-steer/surveyor/issues/32): the rules as go-steer's first organisation rules.
