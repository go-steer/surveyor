# Deep lane: Gemini Helium against Hydrogen (2026-12-19)

Gemini Helium (`gemini-helium`) went GA on 2026-12-18 at Hydrogen's price ($1.50 / $7.50 per 1M tokens), as Hydrogen's successor. Deep runs Opus plus Hydrogen ([deep lane](./2026-12-core-agent-deep-and-rules.md)), so this run adds Opus plus Helium as a fourth arm to that comparison.

**Setup:**
- **PRs:** the same 25 go-steer/core-agent PRs that core-agent's routing sends to deep, with 37 known bugs.
- **Binary:** the one the other arms ran, 931218f (v0.2.0), with core-agent's routing config. Every arm verifies with Sonnet.
- **Helium in the model catalogs:** no release of core-models or core-agent knew Helium yet. Unknown, it was run as a pre-Gemini 3 model with a 128K-token window: on the first PR the finder was cut off and reported nothing. For this run the binary was built with Helium added to both catalogs, the same entries Hydrogen has:
  - Gemini 4 behaviour: thinking levels, server-side tools mixed with function calls;
  - XHIGH as its top level, measured on Vertex AI `global` (it takes LOW to XHIGH and rejects a thinking budget, as Hydrogen does);
  - Hydrogen's prices and 1M-token window.
- **No organisation rules.** go-steer's six organisation rules arrived on 2026-12-16, after the other arms ran, so this arm ran with an empty organisation rules file.
- **Judging:** all four arms were judged again together, blind, by claude-opus-5-5 at `xhigh`. So their counts differ a little from the earlier page (Opus plus Neon 146 defects there, 151 here).

| deep lane finders | known bugs (of 37) | defects (of 182) | only this arm | real / nit / false alarm | share real | cost per review | mean time | step cap hit |
|---|---|---|---|---|---|---|---|---|
| Opus + Gemini 4 Neon | **27** | **151** | 13 | 188 / 151 / 0 | 55% | $12.02 | 820s | 1 of 25 |
| Opus + Gemini 4 Hydrogen | 24 | 137 | 6 | 163 / 132 / 0 | 55% | $6.99 | 454s | 2 of 25 |
| Opus + Gemini Helium | 22 | 131 | 4 | 156 / 172 / 1 | 47% | $3.93 | 325s | 2 of 25 |
| Opus only | 21 | 117 | 4 | 131 / 63 / 1 | 67% | **$2.93** | **296s** | 4 of 25 |

- **Recall: about the same as Hydrogen.**
  - Helium found 6 fewer defects and 2 fewer known bugs. That is inside the noise seen before: on 12 of these PRs, two runs of one configuration caught different known bugs and found 58 and 67 defects.
  - The two found 108 defects in common; Helium found 23 that Hydrogen didn't, and Hydrogen 29 that Helium didn't.
  - Against this run of Opus only, Helium adds 36 defects and Hydrogen 42.
- **Known bugs:**
  - Helium caught 3 that Hydrogen missed. Two of them no other arm caught: #1448's read-only check on wrapped built-ins and #1512's audit event written as user content. The third is #1468's task authorization.
  - Hydrogen caught 5 that Helium missed: #1431's card URL and claimSync bugs, #1445's nil args map, #1448's Markdown authoring path and #1512's inline audit append.
- **Cost:** Helium is about $1 per review on top of Opus; Hydrogen is about $4. Costs are each run's recorded token usage at list prices, with Helium priced as Hydrogen. The finders made a similar number of calls per review: 67 mean against 76.
- **Time:** Helium is also faster: 325s mean against 454s.
- **Nits: 30% more.** Helium reported 172 nits to Hydrogen's 132, so 47% of its findings are real against 55%. The verifier drops almost none of them: it refuted 2 findings in each arm.
- **The run cost $153:** $98 of reviews and $55 of judging.

**Decision: deep stays on Hydrogen.**
- Helium saves about $3 per deep review, for a recall that is the same within noise, but it puts about 30% more nits on PRs.
- Using it also needs Helium in core-models and core-agent first.
- A second Helium run would only narrow the known-bug gap. The nit gap is the larger one and would not change, so it was not run.
- Two things could reopen this:
  - the decision model's shadow scores proving able to demote nits ([decision model](./2026-12-decision-model.md));
  - a comparison on the default lane, which runs Hydrogen next to Sonnet's lenses on far more PRs.
