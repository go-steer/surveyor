# Replay: 19 pull requests

Every finding was judged blind (reviewer hidden, order shuffled) by claude-opus-5-5 reading the code at the PR's head. A **defect** is a group of findings the judge labelled real and about the same problem. Known bugs are defects a later PR fixed. Judge cost: $29.92.

| | claude-code | surveyor-hydrogen-omissions | surveyor-lenses | surveyor-omissions | surveyor-strict |
|---|---|---|---|---|---|
| model | claude-opus-5-5 | gemini-4-hydrogen | claude-sonnet-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 |
| settings | defaults | `--project go-steer-drydock --region global --finder-style omissions --model gemini-4-hydrogen --level high --verify-model claude-sonnet-5-5` | `--project go-steer-drydock --region global --finder-style lenses` | `--project go-steer-drydock --region global --finder-style omissions` | `--project go-steer-drydock --region global --finder-style strict` |
| PRs reviewed | 19 | 19 | 19 | 19 | 19 |
| findings reported | 141 | 78 | 181 | 64 | 37 |
| real / nit / false alarm | 47 / 92 / 2 | 44 / 34 / 0 | 102 / 78 / 1 | 36 / 26 / 2 | 26 / 11 / 0 |
| share of findings that are real | 33% | 56% | 56% | 56% | 70% |
| false alarms | 1% | 0% | 1% | 3% | 0% |
| defects found (of those found by anyone in the PRs it reviewed) | 45 of 63 (71%) | 43 of 63 (68%) | 48 of 63 (76%) | 36 of 63 (57%) | 26 of 63 (41%) |
| defects only this reviewer found | 6 | 1 | 3 | 0 | 0 |
| known bugs caught | 11 of 21 | 9 of 21 | 9 of 21 | 7 of 21 | 7 of 21 |
| cost, total (mean per PR) | $17.41 ($0.92) | $44.25 ($2.33) | $35.52 ($1.87) | $11.24 ($0.59) | $8.48 ($0.45) |
| time, mean (max) | 171s (234s) | 289s (543s) | 131s (419s) | 84s (146s) | 66s (114s) |
| incomplete reviews (cap hit or diff truncated) | not recorded | 0 of 19 (finder: 29 calls mean) | 0 of 19 (finder: 40 calls mean) | 0 of 19 (finder: 13 calls mean) | 0 of 19 (finder: 11 calls mean) |

surveyor-hydrogen-omissions's verifier refuted 0 findings: 0 false alarms and 0 nits correctly dropped, 0 real findings lost.
surveyor-lenses's verifier refuted 3 findings: 1 false alarms and 2 nits correctly dropped, 0 real findings lost.
surveyor-omissions's verifier refuted 0 findings: 0 false alarms and 0 nits correctly dropped, 0 real findings lost.
surveyor-strict's verifier refuted 0 findings: 0 false alarms and 0 nits correctly dropped, 0 real findings lost.

## Known bugs

| PR | fixed in | bug | claude-code | surveyor-hydrogen-omissions | surveyor-lenses | surveyor-omissions | surveyor-strict |
|---|---|---|---|---|---|---|---|
| #577 | #819 | #577 added an in-lifetime retry driver that re-runs the boot-time auto-continue scan on a ticker (default 5m) inside a live daemon. The scan classifies a ses... | caught | caught | caught | caught | caught |
| #603 | #1610 | #603 passes a declarative subagent's description (the text shown to the parent's model to decide when to delegate) to agent.WithDescription. ADK's identity r... | missed | missed | missed | missed | missed |
| #605 | #1611 | #605's inline scoping lets a declarative subagent name a subset of built-ins (possibly without retrieve_raw) while handing it the parent's MCP toolsets, whic... | missed | missed | missed | missed | missed |
| #619 | #1492 | #619 adds a new boot-loaded file that launches commands: a rooted subagent's <root>/mcp.json, whose stdio servers are spawned at startup. The control-plane w... | missed | missed | missed | missed | missed |
| #619 | #1611 | #619 starts a rooted subagent's own MCP servers with the parent's digest options, so large responses are pruned and stamped with a retrieve_raw call_id. But ... | missed | missed | missed | missed | missed |
| #628 | #822 | #628 added the watchdog halt with a new TurnError kind `watchdog` and a watchdogError whose Error() is the operator-facing reason prose. Refused turns pass t... | caught | caught | missed | missed | missed |
| #667 | #1580 | #667 ('return the subagent's work on a sync spawn, once') suppresses the background completion alert only if the synchronous waiter claims the handle before ... | missed | missed | caught | missed | missed |
| #671 | #1429 | #671 made guardrail trips durable by queueing a row and draining it, but the drain takes the whole pending batch out of the queue before the Get/AppendEvent ... | caught | missed | caught | caught | caught |
| #671 | #1480 | #671 restores the persisted halt only at the top of the first Run, but the operator surfaces it wires (GET /guardrails, POST /guardrails/reset, which #671 ta... | caught | caught | caught | caught | caught |
| #718 | #845 | #718 moved MCP digest-subagent billing off the primary agent's tracker (where AppendUsage priced the real cached/uncached split) onto the calling session via... | caught | caught | missed | missed | missed |
| #719 | #892 | #719 added an in-turn watchdog halt: when enforce mode trips mid-turn, drainWatchdogAlerts emits its own terminal turn-error (kind watchdog) and enforceWatch... | caught | caught | caught | caught | caught |
| #721 | #892 | #721 made the cost ceiling fire in-turn from Run's event tap: maybeEnforceCostCeiling emits a cost_ceiling turn-error and enforceCostCeilingInTurn then calls... | caught | caught | missed | missed | missed |
| #723 | #1073 | #723 turned every non-context Caches.Create failure from permanent into a 6-attempt backoff over ~7.75 minutes. It did not exclude the deterministic 400 INVA... | missed | missed | missed | missed | missed |
| #793 | #879 | #793 made interrupt park the loop and, so that 'POST /interrupt then POST /inject' kept working, had every wake-carrying inject call Agent.Resume(). The only... | caught | missed | missed | missed | missed |
| #794 | #941 | #794 added the operator subagent-stop route and /interrupt stop_subagents. Manager.StopSubagent reports true for any registered handle, including one that al... | caught | caught | caught | caught | caught |
| #838 | #1460 | #838 wraps the survey built-ins (read_many_files, grep, glob, list_dir) in digestingTool, whose ReadOnlyHint forwards the inner tool's hint and otherwise ret... | caught | caught | missed | caught | caught |
| #846 | #931 | #846 added config.PricingConfig.CacheCreation1hInputPerMTok and threaded it through pkg/usage's cfgToOverride, but left pkg/compose.CfgToCatalogOverride (the... | caught | caught | caught | caught | caught |
| #914 | #923 | #914 shipped the no-op-streak detector keyed solely on a reserved no_op response field and wired mark_task_done to set it, but did not wire record_plan, whos... | missed | missed | caught | missed | missed |
| #1037 | #1051 | #1037 added a one-shot transient-retry wrapper whose only success log line is written after the stream has been fully consumed. Each early `return` taken whe... | missed | missed | missed | missed | missed |
| #1085 | #1087 | #1085 made the gate cut a turn after 3 suppressed repeat refusals, meant to be turn-scoped with nothing tripped. The cut leaves the watchdog's cross-turn sig... | missed | missed | missed | missed | missed |
| #1120 | #1172 | #1120 added the tools-without-text watchdog signal. Its alert is buffered in w.alerts and delivered as guidance at the start of the next turn, saying 'You ha... | missed | missed | caught | missed | missed |

## Per pull request

| PR | title | claude-code | surveyor-hydrogen-omissions | surveyor-lenses | surveyor-omissions | surveyor-strict |
|---|---|---|---|---|---|---|
| #577 | fix(auto-continue): in-lifetime bounded retry + fleet-safe attempt accounting (#575 defect B) | 2 real of 7, $0.72, 143s | 3 real of 4, $1.60, 275s | 6 real of 10, $1.58, 111s | 3 real of 4, $0.51, 73s | 1 real of 2, $0.37, 64s |
| #603 | feat(subagents): wire declarative subagents[] into the parent (#599) | 5 real of 8, $1.27, 205s | 4 real of 5, $1.87, 241s | 7 real of 13, $2.43, 144s | 3 real of 5, $0.76, 107s | 2 real of 2, $0.68, 92s |
| #605 | feat(subagents): inline tools/mcp/skills scoping for declarative subagents (#599) | 1 real of 6, $0.96, 204s | 1 real of 3, $2.45, 218s | 4 real of 6, $1.72, 127s | 2 real of 3, $0.59, 79s | 1 real of 2, $0.44, 48s |
| #619 | feat(subagents): per-subagent content root (own AGENTS.md + skills + mcp) (#599) | 0 real of 7, $0.90, 139s | 1 real of 3, $1.90, 252s | 3 real of 9, $1.63, 98s | 1 real of 2, $0.43, 64s | 1 real of 3, $0.61, 75s |
| #628 | feat(watchdog): --watchdog=enforce halts on runaway tool loops (#623) | 3 real of 10, $0.90, 169s | 3 real of 5, $2.28, 208s | 5 real of 11, $1.39, 92s | 2 real of 4, $0.36, 42s | 2 real of 2, $0.25, 32s |
| #667 | fix(background): return the subagent's work on a sync spawn, once | 3 real of 6, $0.83, 155s | 3 real of 5, $1.41, 215s | 6 real of 12, $1.42, 95s | 1 real of 2, $0.37, 70s | 0 real of 1, $0.27, 59s |
| #671 | feat(agent): persist guardrail trip-state across a process restart | 3 real of 7, $0.83, 150s | 2 real of 4, $2.00, 307s | 6 real of 8, $1.44, 125s | 2 real of 3, $0.58, 89s | 2 real of 2, $0.32, 55s |
| #718 | fix(usage): bill MCP digest subagents to the calling session (#717) | 2 real of 9, $0.82, 168s | 3 real of 5, $3.08, 308s | 6 real of 13, $1.77, 109s | 2 real of 5, $0.56, 75s | 1 real of 2, $0.45, 78s |
| #719 | fix(watchdog): halt a runaway loop in-turn, not at the turn boundary (#705) | 2 real of 5, $0.84, 159s | 2 real of 3, $1.93, 225s | 7 real of 10, $1.85, 153s | 2 real of 3, $0.72, 81s | 2 real of 3, $0.44, 65s |
| #721 | fix(cost): enforce the cost ceiling in-turn, not just at turn boundaries (#720) | 2 real of 5, $0.66, 206s | 3 real of 4, $3.64, 543s | 3 real of 8, $0.88, 64s | 1 real of 3, $0.34, 54s | 1 real of 1, $0.25, 39s |
| #723 | fix(vertexcache): retry a failed Caches.Create on a bounded backoff | 3 real of 7, $0.81, 162s | 2 real of 5, $1.40, 206s | 5 real of 10, $1.28, 75s | 2 real of 4, $0.55, 79s | 1 real of 2, $0.32, 44s |
| #793 | feat(agent): park the loop on interrupt instead of cancelling and carrying on | 4 real of 10, $0.87, 180s | 3 real of 7, $2.20, 253s | 8 real of 18, $2.76, 172s | 3 real of 7, $1.00, 122s | 2 real of 3, $0.66, 114s |
| #794 | feat(attach): pause/resume over HTTP, and /interrupt that actually holds the loop | 3 real of 10, $0.81, 132s | 3 real of 5, $3.32, 388s | 8 real of 9, $1.37, 73s | 4 real of 6, $0.75, 96s | 3 real of 3, $0.41, 44s |
| #838 | feat(tools): digest the survey-shaped built-ins, not just MCP | 5 real of 9, $0.96, 169s | 4 real of 5, $3.01, 416s | 7 real of 11, $2.14, 138s | 2 real of 2, $0.56, 81s | 2 real of 2, $0.56, 75s |
| #846 | feat(pricing): price 1-hour cache writes and ship the 1h prompt-cache TTL | 3 real of 7, $1.49, 217s | 1 real of 2, $2.83, 400s | 3 real of 4, $2.21, 89s | 2 real of 3, $1.23, 115s | 1 real of 1, $0.57, 61s |
| #914 | feat(watchdog): trip on tools that report their own no-op (#907) | 1 real of 6, $0.94, 165s | 1 real of 3, $1.94, 233s | 3 real of 6, $3.36, 98s | 1 real of 2, $0.42, 76s | 1 real of 1, $0.30, 39s |
| #1037 | feat(models): retry a Vertex 429 once, and prove Anthropic already does | 0 real of 9, $0.76, 147s | 1 real of 3, $2.24, 376s | 2 real of 8, $1.88, 419s | 0 real of 2, $0.35, 146s | 0 real of 1, $0.29, 114s |
| #1085 | fix(permissions): the gate ends a turn the operator already answered (#1081) | 3 real of 6, $0.76, 140s | 2 real of 2, $1.86, 211s | 6 real of 6, $1.76, 126s | 1 real of 1, $0.37, 52s | 1 real of 2, $0.82, 105s |
| #1120 | feat(watchdog): the signal with no evasion, and the corpus to size it (#655) | 2 real of 7, $1.27, 234s | 2 real of 5, $3.28, 222s | 7 real of 9, $2.65, 175s | 2 real of 3, $0.79, 93s | 2 real of 2, $0.48, 58s |

## Defects

| PR | where | defect | claude-code | surveyor-hydrogen-omissions | surveyor-lenses | surveyor-omissions | surveyor-strict |
|---|---|---|---|---|---|---|---|
| #577 | `pkg/compose/auto_continue.go:380` | AutoContinueRetryLoop re-runs AutoContinueBootScan and AutoContinueStartupSession during live daemon operation, misclassifying active in-progress turns as re... (known bug) | yes | yes | yes | yes | yes |
| #577 | `CHANGELOG.md:21` | Missing CHANGELOG.md entry under `## [Unreleased]` for the user-visible auto-continue retry configuration and #575 defect B fix. |  | yes | yes | yes |  |
| #577 | `pkg/compose/auto_continue.go:502` | One interruption can get two continuation turns. The boot scan now injects into whatever Lookup returns, including a session that a lazy HTTP touch already r... | yes | yes | yes | yes |  |
| #603 | `cmd/core-agent/subagents.go:125` | An inheriting subagent calls parentProvider.Model, so on Vertex it shares the parent's context-cache hooks and has its own system prompt and tools replaced b... | yes | yes | yes |  | yes |
| #603 | `CHANGELOG.md:1` | The PR adds no `[Unreleased]` CHANGELOG entry for the new user-visible feature and public APIs, which the repo rules require. |  | yes | yes | yes | yes |
| #603 | `cmd/core-agent/main.go:1130` | Declared subagents are registered only on the startup agent. Sessions created on demand in multi-session mode (POST /sessions) and sessions resumed after a r... | yes | yes | yes | yes |  |
| #603 | `cmd/core-agent/subagents.go:98` | The per-subagent max_depth is effectively dead, and the subagent's LLM usage and cost are not wired to the parent's usage tracker or cost ceiling. | yes |  | yes |  |  |
| #603 | `cmd/core-agent/subagents.go:133` | For a subagent with its own `model` and an empty `provider`, `models.Resolve` re-runs env auto-detection. It ignores the parent's explicitly configured or ov... | yes |  | yes | yes |  |
| #603 | `cmd/core-agent/main.go:1130` | envResolver.ReportDrift() runs before buildDeclaredSubagents calls instruction.Expand, producing stale drift warnings for ${env:VAR} references in subagent i... |  | yes |  |  |  |
| #605 | `CHANGELOG.md:17` | The PR adds a user-visible feature (inline tools/mcp/skills scoping for declarative subagents) but adds no `[Unreleased]` entry to CHANGELOG.md. |  | yes | yes | yes | yes |
| #605 | `cmd/core-agent/subagents.go:162` | A subagent can get around its `tools` scope. If an operator lists a composite tool such as `spawn_agent` or one of the `agentic_*` wrappers in `tools`, the s... | yes |  |  |  |  |
| #605 | `pkg/config/config.go:541` | The `omitempty` tags on SubagentSpec.Tools/MCP/Skills drop an explicit empty list when config is re-saved. The new scoping code treats that empty list as gra... |  |  | yes | yes |  |
| #619 | `CHANGELOG.md:1` | The PR adds a user-visible feature (the `subagents[].root` config field) but doesn't add the required `[Unreleased]` CHANGELOG.md entry. |  | yes | yes | yes | yes |
| #628 | `cmd/core-agent/main.go:1445` | `--watchdog=enforce` has no reset path in the CLI. Nothing in the repo calls `ResetWatchdog`, so a trip permanently bricks the session. | yes |  | yes | yes | yes |
| #628 | `CHANGELOG.md:1` | The PR adds a user-visible feature (`--watchdog=enforce`, a new public API and a new turn-error kind) but does not add the `[Unreleased]` CHANGELOG bullet th... |  | yes | yes | yes | yes |
| #628 | `pkg/compose/multi_session.go:420` | Multi-session ReproduceAgent does not wire WithWatchdog or WithWatchdogEnforce, so --watchdog=enforce silently has no effect on POST /sessions or resumed ses... | yes | yes |  |  |  |
| #628 | `pkg/agent/agent.go:1255` | The refused-turn metric records the wrong error.type. recordInvocation(0, err) classifies the watchdogError with attach.ClassifyTurnError, which matches subs... (known bug) | yes | yes |  |  |  |
| #667 | `pkg/agent/background/manager.go:205` | claimSync decides "too late" from h.done, but the goroutine closes done only after shouldAlert, takeSyncClaim and pushAlert. A claim made between takeSyncCla... (known bug) |  |  | yes |  |  |
| #667 | `pkg/agent/autonomous/autonomous.go:508` | runOneTurn collects internal thinking parts (`p.Thought == true`) into RunResult.FinalText when reading consolidated non-partial events. | yes | yes |  |  |  |
| #667 | `pkg/agent/background/tools.go:100` | On the ctx.Done branch, abandonWait can block on h.Done() and return the (suppressed) result as the tool result of an already-canceled call, so the outcome c... | yes |  | yes |  |  |
| #667 | `pkg/tools/lifecycle.go:75` | `lifecycleArgs.Detail`'s `jsonschema` description still instructs models to provide an "optional one-sentence human-readable context", contradicting `subagen... |  | yes | yes |  |  |
| #667 | `pkg/agent/background/sync_delivery_test.go:114` | TestAwaitResult_CarriesFinalTextAlongsideReport passes while `res.FinalText` holds `"ok"` and the subagent's `findings` are lost. | yes | yes | yes | yes |  |
| #671 | `pkg/agent/guardrail_persist.go:211` | Lazy restore can run after an operator reset has already been applied and recorded. The fold then re-applies that reset's budget, and a halt the reset appear... (known bug) | yes | yes | yes | yes | yes |
| #671 | `pkg/agent/guardrail_persist.go:111` | A trip or reset row can be lost for good, so the halt is not durable after all. `drainGuardrailEvents` takes the pending slice out of the queue before callin... (known bug) | yes |  | yes | yes | yes |
| #718 | `pkg/agent/subtask.go:431` | Suppressing the RunSubtask roll-up assumes the calling agent's Run tap will pick the cost up from the sidecar, but background subagents (which get MCP toolse... | yes | yes | yes | yes |  |
| #718 | `CHANGELOG.md:17` | The PR changes user-visible behavior (digest spend attribution and ceiling accounting, unique subtask session rows) but adds no `[Unreleased]` CHANGELOG bull... |  | yes | yes | yes | yes |
| #718 | `pkg/agent/subtask.go:431` | Digest cost is now worked out with cached-input tokens priced at the full input rate, so it is too high. The `SkipParentUsage` branch uses `pricing.CostUSD(u... (known bug) | yes | yes |  |  |  |
| #719 | `pkg/agent/watchdog.go:338` | An in-turn halt via Interrupt() cancels runCtx, so the turn also ends with a context.Canceled turnErr; the post-turn cleanup then emits a second, retryable `... (known bug) | yes | yes | yes | yes | yes |
| #719 | `CHANGELOG.md:17` | User-visible bugfix (enforce watchdog now halts in-turn, changed flag help/boot line/docs) adds no bullet under `## [Unreleased]` in CHANGELOG.md. |  | yes | yes | yes | yes |
| #719 | `pkg/agent/watchdog.go:338` | The halted turn is returned to the Run caller as a bare context.Canceled instead of a watchdog error, so IsWatchdogTripped(err) is false for it and callers t... | yes |  | yes |  |  |
| #721 | `pkg/agent/agent.go:1585` | When the cost ceiling stops a turn mid-flight, the turn ends reported as an ordinary retryable cancellation, not as a cost-ceiling stop. `enforceCostCeilingI... (known bug) | yes | yes |  |  |  |
| #721 | `CHANGELOG.md:17` | The change adds no `[Unreleased]` entry in CHANGELOG.md, which the repo rules require for user-visible changes. |  | yes | yes | yes | yes |
| #721 | `pkg/agent/agent.go:1490` | enforceCostCeilingInTurn runs before observeToolSavings and yield, missing the tracker update on the event that crosses the ceiling. | yes | yes |  |  |  |
| #723 | `pkg/attach/handlers_subagent_events.go:256` | resolveSubagentQuery returns a false 404 when distinct branches exceed subagentBranchScanLimit and truncate the requested subagent's branch. | yes | yes | yes | yes |  |
| #723 | `internal/vertexcache/manager_test.go:597` | TestInit_RealErrorGivesUpAfterRetryBudget can fail intermittently. `fakeCaches.Create` increments `createCount` before it returns, so `waitFor(createCount ==... | yes | yes | yes | yes | yes |
| #723 | `internal/vertexcache/manager.go:213` | A retried Create can build the cache from the wrong agent's system instruction and tools, and then the parent's later turns run on that cache. One Manager is... | yes |  |  |  |  |
| #793 | `docs/README.md:89` | The change breaks two repository rules: the new design doc is not registered in docs/README.md, and CHANGELOG.md [Unreleased] has no bullet. |  | yes | yes | yes | yes |
| #793 | `pkg/agent/inbox.go:377` | An operator inject opens the agent's pause gate but leaves an autonomous Handle's pause in place, so the two disagree in exactly the way the Handle.Pause com... | yes | yes | yes |  | yes |
| #793 | `pkg/agent/pause.go:185` | An 'abandon' resume can still start a turn, despite the claim that abandon wakes nothing. Any wake that fired while the agent was parked (background-subagent... | yes | yes | yes | yes |  |
| #793 | `pkg/agent/inbox.go:377` | Machine callers other than auto-continue can also unpark an agent a human parked. Only AutoContinueOriginator is excluded, so a peer agent's call_peer (pkg/t... (known bug) | yes |  |  |  |  |
| #793 | `pkg/agent/autonomous/handle.go:241` | Handle.Pause mirrors onto the agent's pause gate, but Handle.Stop and Handle.InjectAs do not keep the two in sync. The Handle and the agent gate can disagree... |  |  | yes | yes |  |
| #793 | `pkg/agent/pause.go:265` | InterruptAndHold can park the agent and report nothing cancelled while a turn keeps running. Run passes awaitResume at the top, then does tail repair, the ch... | yes |  |  |  |  |
| #794 | `pkg/agent/background/manager.go:987` | StopSubagent returns true for any registered handle, including completed, failed or already-stopped subagents. This contradicts the 404 contract and the hand... (known bug) | yes | yes | yes | yes | yes |
| #794 | `CHANGELOG.md:1` | The PR adds no `[Unreleased]` CHANGELOG bullet for the user-visible /pause, /resume and agents stop routes. It also adds none for protocol 1.5.0 or for the b... |  | yes | yes | yes | yes |
| #794 | `pkg/attach/handlers.go:653` | doInterrupt panics on nil InterruptProvider when a PauseController-only registrant receives {"hold": false} | yes | yes | yes | yes | yes |
| #794 | `pkg/attachadapter/pause.go:99` | AttachResume injects a continue note and wakes the loop even when the agent is not paused, contradicting the documented no-op for resume-when-not-paused. | yes |  | yes | yes |  |
| #838 | `cmd/core-agent/main.go:1421` | The digest-wrapped `builtinTools` slice is also the parent surface that declarative subagents resolve their tools from, so a subagent with an explicit `tools... | yes | yes | yes |  |  |
| #838 | `pkg/tools/digest_wrap.go:196` | digestingTool.ReadOnlyHint always returns false for built-ins whose inner tool has no hint, so wrapping reclassifies read_many_files/grep/glob/list_dir as mu... (known bug) | yes | yes |  | yes | yes |
| #838 | `cmd/core-agent/main.go:1420` | The built-in digest is gated on `digestStore != nil`, but the store has no backing unless `--session-db` is set, so by default the raw payload is dropped and... | yes | yes | yes | yes | yes |
| #838 | `pkg/tools/digest_wrap.go:244` | Wrapping changes the reply shape that `wait_and_verify` conditions are written against. `CatalogBinders(o.tools)` binds `wait_and_verify` to the wrapped tool... | yes | yes | yes |  |  |
| #838 | `pkg/tools/digest_wrap.go:68` | `read_many_files` is digested even though its own description sells it for "pulling context for an edit" and "PREFERRED over multiple parallel read_file call... | yes |  |  |  |  |
| #846 | `pkg/pricing/refresh.go:164` | After upgrading, 1-hour writes on Anthropic models keep being billed at the 5-minute rate. The `~/.core-agent/pricing.json` external section written by the o... | yes |  |  | yes |  |
| #846 | `pkg/compose/pricing.go:72` | CfgToCatalogOverride was not updated for the new CacheCreation1hInputPerMTok field, so `model.pricing.<m>.cache_creation_1h_input_per_mtok` is silently dropp... (known bug) | yes | yes | yes | yes | yes |
| #846 | `cmd/core-agent/subagents.go:798` | A subagent whose model block sets only `prompt_cache.ttl` turns caching back on even when the project disabled it. `inheritPromptCache` returns the subagent'... | yes |  |  |  |  |
| #914 | `pkg/watchdog/noop.go:144` | NoOpStreakSignal counts any result with NoOp=true, even when the result also carries an Error, contradicting the documented "a failure is not a no-op" contract. | yes | yes | yes | yes | yes |
| #914 | `pkg/tools/record_plan.go:466` | record_plan's "unchanged" repeat outcome is a self-reported no-op with the same "cannot do anything further" wording as mark_task_done's repeat branch, but i... (known bug) |  |  | yes |  |  |
| #1037 | `pkg/models/gemini/builtins.go:459` | Wiring transientRetry inside builtinsLLM causes RunSubtask (via WithoutBuiltins) and builtin-free Gemini API models to bypass transient 429/503 retries. |  | yes | yes |  |  |
| #1085 | `pkg/agent/refusal_storm.go:135` | The cut reads a gate-wide counter that is not attributable to this agent's turn, so a gate shared between agents lets one agent's refusals end another's turn. | yes |  | yes |  |  |
| #1085 | `pkg/agent/refusal_storm.go:332` | A turn that the watchdog, the cost ceiling or the operator already stopped can be relabelled and audited as a refusal-storm cut. enforceRefusalStormInTurn on... | yes | yes | yes |  |  |
| #1085 | `pkg/agent/refusal_storm.go:205` | The refusal-storm audit row is contentless and has a new author, so auto-continue's tail classifier skips it and still sees an interrupted tail, then re-driv... | yes | yes | yes | yes | yes |
| #1120 | `dev/tools/extract-watchdog-corpus:206` | The corpus used to set the threshold counts something different from what production counts. The extractor records any model text part as speech, including `... | yes | yes | yes | yes | yes |
| #1120 | `pkg/agent/agent.go:1642` | The tap observes an event's tool calls before its text, so a model event of the form [text, functionCall] is processed in the wrong order for the run counter. | yes | yes | yes | yes | yes |
| #1120 | `pkg/watchdog/text.go:165` | The feedback guidance for this signal is delivered after the turn ends, by which point the model's closing text has cleared the run, so it arrives stale for ... (known bug) |  |  | yes |  |  |

## False alarms: claude-code

- #718 `pkg/agent/tool_savings_observer.go:85` With streaming on, each agentic digest can be billed twice to the session's real turns and cost ceiling. `observeToolSavings` has no per-turn dedup, but `wat...
- #793 `pkg/attach/events.go:74` Clients can't discover the new pause event from the capabilities frame. EventPause is documented as v1.5.0, but it is not added to supportedEventTypes and pr...

## False alarms: surveyor-lenses

- #914 `pkg/agent/watchdog.go:322` toolResponseNoOp's comment says only a literal true counts, but the string "true" is also accepted.

## False alarms: surveyor-omissions

- #603 `cmd/core-agent/subagents.go:85` Each subagent is built with `agent.New`, which creates a new per-agent MutationSerializer. Parent and subagents share the same mutating tool instances, but t...
- #718 `pkg/agent/tool_savings_observer.go:114` chargeDigestSubagent trusts unvalidated sidecar values. Negative token counts pass the guard and are appended as a turn, which can reduce the session's cost.
