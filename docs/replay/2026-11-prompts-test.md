# Replay: 14 pull requests

Every finding was judged blind (reviewer hidden, order shuffled) by claude-opus-5-5 reading the code at the PR's head. A **defect** is a group of findings the judge labelled real and about the same problem. Known bugs are defects a later PR fixed. Judge cost: $34.69.

| | claude-code | surveyor-broad-1 | surveyor-broad-2 | surveyor-lenses-1 | surveyor-lenses-2 | surveyor-omissions-1 | surveyor-omissions-2 | surveyor-strict-1 | surveyor-strict-2 |
|---|---|---|---|---|---|---|---|---|---|
| model | claude-opus-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 | claude-sonnet-5-5 |
| settings | defaults | `--project go-steer-drydock --region global --finder-style broad` | `--project go-steer-drydock --region global --finder-style broad` | `--project go-steer-drydock --region global --finder-style lenses` | `--project go-steer-drydock --region global --finder-style lenses` | `--project go-steer-drydock --region global --finder-style omissions` | `--project go-steer-drydock --region global --finder-style omissions` | `--project go-steer-drydock --region global --finder-style strict` | `--project go-steer-drydock --region global --finder-style strict` |
| PRs reviewed | 14 | 13 | 14 | 14 | 14 | 14 | 14 | 14 | 14 |
| findings reported | 131 | 52 | 68 | 183 | 186 | 63 | 67 | 31 | 30 |
| real / nit / false alarm | 58 / 68 / 5 | 34 / 17 / 1 | 39 / 28 / 1 | 107 / 75 / 1 | 101 / 82 / 3 | 40 / 23 / 0 | 43 / 24 / 0 | 23 / 7 / 1 | 26 / 4 / 0 |
| share of findings that are real | 44% | 65% | 57% | 58% | 54% | 63% | 64% | 74% | 87% |
| false alarms | 4% | 2% | 1% | 1% | 2% | 0% | 0% | 3% | 0% |
| defects found (of those found by anyone in the PRs it reviewed) | 54 of 94 (57%) | 34 of 85 (40%) | 38 of 94 (40%) | 58 of 94 (62%) | 53 of 94 (56%) | 39 of 94 (41%) | 43 of 94 (46%) | 22 of 94 (23%) | 26 of 94 (28%) |
| defects only this reviewer found | 10 | 3 | 0 | 5 | 4 | 0 | 4 | 0 | 0 |
| known bugs caught | 14 of 25 | 10 of 23 | 15 of 25 | 15 of 25 | 15 of 25 | 13 of 25 | 13 of 25 | 10 of 25 | 6 of 25 |
| cost, total (mean per PR) | $24.09 ($1.72) | $12.87 ($0.99) | $15.25 ($1.09) | $46.08 ($3.29) | $41.72 ($2.98) | $15.08 ($1.08) | $14.99 ($1.07) | $9.18 ($0.66) | $8.73 ($0.62) |
| time, mean (max) | 290s (482s) | 145s (249s) | 182s (472s) | 233s (370s) | 229s (466s) | 153s (257s) | 171s (427s) | 104s (162s) | 126s (407s) |
| incomplete reviews (cap hit or diff truncated) | not recorded | 2 of 13 (finder: 18 calls mean) | 2 of 14 (finder: 19 calls mean) | 2 of 14 (finder: 58 calls mean) | 2 of 14 (finder: 57 calls mean) | 2 of 14 (finder: 19 calls mean) | 2 of 14 (finder: 21 calls mean) | 2 of 14 (finder: 15 calls mean) | 2 of 14 (finder: 15 calls mean) |

surveyor-broad-1's verifier refuted 5 findings: 1 false alarms and 4 nits correctly dropped, 0 real findings lost.
surveyor-broad-2's verifier refuted 2 findings: 1 false alarms and 1 nits correctly dropped, 0 real findings lost.
surveyor-lenses-1's verifier refuted 3 findings: 2 false alarms and 0 nits correctly dropped, 1 real findings lost.
surveyor-lenses-2's verifier refuted 4 findings: 2 false alarms and 2 nits correctly dropped, 0 real findings lost.
surveyor-omissions-1's verifier refuted 1 findings: 0 false alarms and 1 nits correctly dropped, 0 real findings lost.
surveyor-omissions-2's verifier refuted 2 findings: 1 false alarms and 0 nits correctly dropped, 1 real findings lost.
surveyor-strict-1's verifier refuted 0 findings: 0 false alarms and 0 nits correctly dropped, 0 real findings lost.
surveyor-strict-2's verifier refuted 0 findings: 0 false alarms and 0 nits correctly dropped, 0 real findings lost.

## Known bugs

| PR | fixed in | bug | claude-code | surveyor-broad-1 | surveyor-broad-2 | surveyor-lenses-1 | surveyor-lenses-2 | surveyor-omissions-1 | surveyor-omissions-2 | surveyor-strict-1 | surveyor-strict-2 |
|---|---|---|---|---|---|---|---|---|---|---|---|
| #1197 | #1233 | The auto-mode approver's task must contain only words the operator wrote. #1197 cut core-tui's @-inlined file content from the local TUI's prompt, but on the... | missed | missed | missed | missed | missed | missed | missed | missed | missed |
| #1429 | #1452 | On any AppendEvent error the drain re-queues pending[i:] at the front of the queue and stops, with no attempt cap and no distinction between transient and de... | caught | caught | caught | caught | caught | caught | caught | caught | caught |
| #1429 | #1480 | RestoreGuardrails folds the pre-upgrade agent_eventlog guardrail history only when no agent_guardrail_state row exists, but RecordGuardrailReset does not res... | caught | caught | caught | caught | caught | caught | caught | caught | caught |
| #1430 | #1481 | The resume rebuild prices each root-session turn under resolveRebuildModel, which prefers the provider's served ev.ModelVersion. The compose pricing callback... | caught | caught | missed | found, then refuted | caught | missed | missed | caught | missed |
| #1431 | #1443 | endpointURL takes the JSON-RPC endpoint verbatim from the fetched agent card (card.url or additionalInterfaces[].url) with no scheme/host validation, while v... | missed | caught | caught | caught | caught | caught | caught | missed | missed |
| #1431 | #1457 | The message/stream SSE parser treats each 'data:' line as a complete event and JSON-decodes it immediately, instead of accumulating consecutive data: lines a... | caught | missed | missed | missed | missed | missed | missed | missed | missed |
| #1431 | #1457 | Streaming artifact-update events are appended as separate artifacts regardless of the event's append flag / artifactId, and the final result joins all artifa... | caught | caught | caught | caught | caught | caught | caught | caught | caught |
| #1431 | #1479 | #1431 added a status guard to the shared claimSync primitive, which the in-process awaitResult also uses. Between a handle's status turning terminal and take... | caught | missed | caught | missed | missed | caught | missed | missed | missed |
| #1441 | #1449 | The new unknown-key walker matches JSON keys against struct json tags case-sensitively, but encoding/json matches field names case-insensitively. A mixed-cas... | caught | caught | caught | caught | caught | caught | caught | caught | caught |
| #1445 | #1477 | On an operator verdict of "edit", beforeTool persists the decision and then calls applyArgs(args, edited), which writes the edited keys into the caller's arg... | missed | missed | missed | missed | missed | missed | missed | missed | missed |
| #1448 | #1460 | The new capability: read_only check calls tools.IsReadOnlyTool on built-in tools after cmd/core-agent has wrapped them with the MCP digester. digestingTool.R... | missed | missed | missed | missed | missed | missed | missed | missed | missed |
| #1448 | #1460 | Markdown subagent authoring (.agents/subagents/*.md) and the baseDir stamping used for output_schema resolution are wired only into config.Load. The -c/--con... | missed | missed | missed | missed | caught | missed | missed | missed | missed |
| #1451 | #1476 | RunOneShot/compose.Run select a subagent's MCP toolsets with `ts.Name() == name \|\| strings.HasPrefix(ts.Name(), name+"_")`, ignore spec.MCPTools entirely (... | caught | missed | caught | caught | caught | missed | caught | caught | missed |
| #1454 | #1470 | When converting tool_catalog entries into permissions.allow rules, any non-mutating tool whose name contains a hyphen is classified as a subagent and emitted... | caught | missed | caught | caught | caught | caught | missed | missed | missed |
| #1454 | #1501 | The workload importer maps mast's per-turn/per-session call budgets (budget.max_turns, budget.max_model_calls_per_turn) onto cfg.Agent.MaxSteps, but nothing ... | caught | caught | caught | caught | caught | caught | caught | caught | caught |
| #1463 | #1474 | persist writes the new fire count to in-memory t.fires before SaveSchedule succeeds, yet recomputes the count from the stored prev.Fires on the next call. Wh... | missed | missed | missed | missed | missed | missed | missed | missed | missed |
| #1465 | #1473 | Notifier.sendTimeline falls back to Replace/Post only when Client.Append returns ErrSendFullText or ErrNoSuchMessage, but Append is a POST and doAttempt maps... | missed | caught | caught | caught | caught | caught | caught | missed | missed |
| #1465 | #1473 | loadAckedSubjects returns every subject that has any AckRecord, ignoring AckRecord.Forwarded and AckRecord.At, and filterTransitions drops every transition f... | caught | caught | caught | caught | caught | caught | caught | caught | caught |
| #1465 | #1473 | The scheduled-turn waiter has no turn correlation. runScheduledTurn sets w.out, calls a.InjectAs (which only queues the prompt), and accepts the result of wh... | caught | missed | caught | caught | caught | missed | caught | missed | missed |
| #1468 | #1472 | The A2A server's turn driver iterates the agent's event sequence directly without a usage.TurnTap and never calls ag.Tracker().AppendUsage, unlike the other ... | missed | missed | missed | missed | missed | missed | missed | missed | missed |
| #1468 | #1472 | tasks/get and tasks/cancel authorize only against the top-level a2a.auth default scopes, ignoring the skill-level Auth.Required/Auth.Scopes that message/send... | missed | missed | missed | caught | missed | caught | caught | missed | missed |
| #1468 | #1472 | RunContent passes an empty prompt plus a prebuilt message into runTurn, which still runs the pre-turn steps that drain pending background alerts, the inject ... | caught | missed | caught | caught | caught | caught | caught | caught | missed |
| #1512 | #1572 | VCSEventSink appends the vcs.published / vcs.proposed audit event to the session inline, from inside the vcs_publish / vcs_propose tool handler, while ADK's ... | caught | missed | caught | missed | missed | missed | missed | caught | missed |
| #1512 | #1572 | The VCS audit event is written with user-role Content (Author "system") instead of as a content-less audit row with the payload only in CustomMetadata (as me... | missed | missed | missed | caught | missed | missed | found, then refuted | missed | missed |
| #1614 | #1616 | #1614 added ModelConfig.ThinkingLevel but did not update writeSubagentMarkdownFile, which writes a subagent's model block as a bare `model: <name>` when ever... | missed | caught | caught | caught | caught | caught | caught | missed | missed |

## Per pull request

| PR | title | claude-code | surveyor-broad-1 | surveyor-broad-2 | surveyor-lenses-1 | surveyor-lenses-2 | surveyor-omissions-1 | surveyor-omissions-2 | surveyor-strict-1 | surveyor-strict-2 |
|---|---|---|---|---|---|---|---|---|---|---|
| #1197 | feat(agent): stamp the auto-mode approver's context on every turn (#1175) | 0 real of 9, $2.90, 482s | 0 real of 1, $0.44, 118s | 0 real of 2, $0.79, 158s | 0 real of 7, $3.11, 360s | 0 real of 10, $3.55, 238s | 0 real of 3, $0.75, 134s | 0 real of 2, $0.73, 114s | 0 real of 1, $0.34, 51s | 0 real of 1, $0.51, 86s |
| #1429 | fix(guardrails): bound out-of-band drain reads, re-queue errors, and add GuardrailStore | 4 real of 8, $0.99, 210s | 2 real of 2, $0.56, 112s | 2 real of 4, $0.68, 121s | 7 real of 9, $1.51, 135s | 7 real of 9, $2.21, 316s | 3 real of 5, $0.72, 118s | 2 real of 2, $0.49, 114s | 2 real of 2, $0.60, 110s | 2 real of 2, $0.41, 119s |
| #1430 | fix(usage,eventlog,compose): rebuild session-tree spend with per-model pricing and add SpendStore (#1359) | 3 real of 10, $1.42, 254s | 1 real of 3, $0.76, 143s | 0 real of 2, $0.43, 94s | 2 real of 7, $2.75, 165s | 2 real of 7, $2.49, 156s | 1 real of 2, $0.87, 110s | 1 real of 3, $0.63, 121s | 1 real of 2, $0.67, 125s | 1 real of 1, $0.37, 95s |
| #1431 | feat(background): ship A2A v0.3 RemoteAgentSpawner and subagents[].remote routing | 6 real of 10, $1.43, 249s | 5 real of 6, $1.02, 142s | 4 real of 5, $0.89, 135s | 12 real of 16, $3.41, 183s | 10 real of 14, $2.64, 161s | 5 real of 6, $1.13, 131s | 5 real of 6, $1.10, 149s | 1 real of 2, $0.60, 93s | 1 real of 2, $0.38, 82s |
| #1441 | fix(config): walk unknown nested keys recursively and fail on safety/cost typos | 2 real of 10, $0.79, 227s | 3 real of 3, $0.39, 74s | 2 real of 3, $0.32, 57s | 8 real of 9, $1.35, 85s | 8 real of 10, $1.35, 91s | 3 real of 3, $0.47, 82s | 2 real of 3, $0.30, 54s | 2 real of 3, $0.46, 80s | 3 real of 3, $0.56, 76s |
| #1445 | feat(approval): port durable write gate, effect outbox, and /parks endpoints (#1400) | 3 real of 10, $1.89, 287s | 3 real of 6, $2.00, 249s | 3 real of 6, $1.68, 189s | 9 real of 16, $4.40, 370s | 4 real of 16, $4.25, 245s | 3 real of 5, $2.12, 257s | 4 real of 6, $1.53, 231s | 2 real of 2, $0.86, 125s | 1 real of 2, $0.97, 130s |
| #1448 | feat(subagents): add mode, output_schema, tier, capability, mcp_tools, and Markdown authoring (#1401) | 2 real of 10, $2.70, 412s | 1 real of 3, $1.23, 160s | 2 real of 5, $1.31, 159s | 6 real of 14, $4.12, 216s | 6 real of 13, $3.62, 268s | 1 real of 4, $0.98, 207s | 3 real of 6, $1.48, 239s | 2 real of 3, $0.80, 115s | 1 real of 1, $0.45, 68s |
| #1451 | feat(agent,compose): add one-call RunOneShot / RunRecipe / RunWorkload facade (#1404) | 5 real of 9, $1.93, 342s | 1 real of 3, $1.41, 219s | 2 real of 3, $1.55, 472s | 6 real of 12, $3.82, 355s | 6 real of 13, $3.86, 466s | 1 real of 3, $0.99, 169s | 2 real of 4, $1.53, 427s | 2 real of 2, $0.84, 142s | 1 real of 1, $0.86, 407s |
| #1454 | feat(config): add workload.yaml converter and import-workload CLI (#1402) | 4 real of 10, $1.54, 249s | 2 real of 6, $1.08, 152s | 2 real of 7, $0.84, 161s | 7 real of 23, $2.66, 226s | 6 real of 19, $3.51, 185s | 3 real of 6, $1.02, 148s | 3 real of 6, $1.21, 140s | 1 real of 3, $0.50, 88s | 2 real of 3, $0.62, 100s |
| #1463 | feat(compose,eventlog): port scheduled trigger, fleet lease, auto-resume, and pause rescan (#1405) | 7 real of 10, $1.91, 314s | 4 real of 5, $1.49, 229s | 4 real of 6, $1.20, 167s | 8 real of 13, $3.25, 237s | 12 real of 17, $3.21, 233s | 5 real of 7, $1.63, 256s | 4 real of 7, $1.36, 198s | 2 real of 2, $0.74, 143s | 3 real of 3, $0.89, 160s |
| #1465 | feat(compose,attach): port deterministic monitoring cycle, notify, and /monitor-ack (#1406) | 9 real of 10, $1.28, 220s | 6 real of 7, $0.91, 93s | 7 real of 7, $1.10, 137s | 18 real of 19, $4.92, 163s | 14 real of 16, $1.99, 146s | 6 real of 6, $1.04, 119s | 7 real of 8, $1.22, 146s | 3 real of 4, $0.70, 89s | 6 real of 6, $0.69, 123s |
| #1468 | feat(attach,compose,config): mount A2A v0.3 server on attach mux (#1407) | 7 real of 10, $1.66, 282s | 4 real of 5, $1.02, 131s | 6 real of 8, $1.36, 208s | 15 real of 20, $4.19, 218s | 14 real of 19, $3.04, 211s | 5 real of 6, $1.06, 141s | 6 real of 7, $1.29, 171s | 2 real of 2, $0.66, 83s | 3 real of 3, $0.59, 109s |
| #1512 | feat: add forge-neutral vcs_* tool suite and config.vcs (#1490) | 6 real of 10, $2.25, 298s | 0 real of 0 | 4 real of 9, $2.52, 409s | 5 real of 12, $4.69, 258s | 7 real of 15, $4.04, 373s | 3 real of 6, $1.71, 190s | 2 real of 5, $1.60, 215s | 2 real of 2, $1.08, 162s | 2 real of 2, $0.88, 135s |
| #1614 | feat(config): model.thinking_level, one thinking setting across providers | 0 real of 5, $1.38, 232s | 2 real of 2, $0.57, 60s | 1 real of 1, $0.57, 77s | 4 real of 6, $1.90, 298s | 5 real of 8, $1.96, 117s | 1 real of 1, $0.59, 76s | 2 real of 2, $0.53, 67s | 1 real of 1, $0.35, 50s | 0 real of 0, $0.55, 73s |

## Defects

| PR | where | defect | claude-code | surveyor-broad-1 | surveyor-broad-2 | surveyor-lenses-1 | surveyor-lenses-2 | surveyor-omissions-1 | surveyor-omissions-2 | surveyor-strict-1 | surveyor-strict-2 |
|---|---|---|---|---|---|---|---|---|---|---|---|
| #1429 | `pkg/agent/guardrail_persist.go:134` | Every AppendEvent/Get error is re-queued unconditionally and unboundedly, so one permanent failure blocks all later audit/guardrail rows and grows the queue ... (known bug) | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1429 | `pkg/eventlog/guardrail.go:320` | The legacy-fold check only looks at whether a row exists in agent_guardrail_state. Any new guardrail write on an upgraded DB creates a partial row first, and... (known bug) | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1429 | `pkg/eventlog/sql.go:167` | The published docs still describe the old database layout. `Open` now creates a new table, `agent_guardrail_state`, and exposes the new public API `Handle.Gu... | yes |  |  |  |  |  |  |  |  |
| #1430 | `pkg/usage/rebuild.go:139` | Replaying tool-response savings from child sessions in the tree charges digest spend that the live tracker never charged for delegated subagents. | yes |  |  | yes |  | yes | yes |  |  |
| #1430 | `pkg/usage/rebuild.go:132` | Resume now scans the whole session tree, but sessions persisted before this change lack the skip_parent_usage and model_version markers, so their old `sub.*`... | yes |  |  | yes | yes |  |  |  | yes |
| #1430 | `pkg/usage/rebuild.go:169` | After a resume, per-model totals and cost can come out different from the live session. `resolveRebuildModel` prefers `ev.ModelVersion`, which `stampModelVer... (known bug) | yes | yes |  | refuted | yes |  |  | yes |  |
| #1431 | `pkg/agent/background/remote.go:410` | Closing the event channel without a terminal event now means failed instead of completed for every RemoteAgentSpawner, including the existing `spawn_remote_a... | yes | yes |  | yes | yes | yes | yes |  |  |
| #1431 | `pkg/agent/background/a2a_client.go:775` | In polling mode the initial `message/send` is blocking, so the task ID is unknown until it returns. Stop and wall-clock expiry during that call never send `t... | yes | yes | yes | yes | yes | yes |  |  |  |
| #1431 | `pkg/agent/background/a2a_client.go:696` | Streamed artifact text gets newlines inserted between chunks, and artifacts can be duplicated. Each artifact-update is appended as a new artifact whatever it... (known bug) | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1431 | `pkg/agent/background/templates.go:419` | Daemon shutdown can stall for several seconds per remote subagent. Manager.Close calls each handle's cancel one after another. For remote handles that cancel... | yes | yes |  | yes |  |  | yes |  |  |
| #1431 | `pkg/agent/background/a2a_client.go:176` | The JSON-RPC endpoint is taken from the fetched agent card (`card.URL` or an additional interface) with no check that it shares the configured card's origin.... (known bug) |  | yes | yes | yes | yes | yes | yes |  |  |
| #1431 | `pkg/agent/background/a2a_client.go:634` | SSE frames whose data spans several lines are parsed one line at a time. The scanner treats each 'data:' line as a complete JSON frame, but SSE says consecut... (known bug) | yes |  |  |  |  |  |  |  |  |
| #1431 | `pkg/agent/background/manager.go:241` | The new `h.status != StatusRunning` early return in the shared `claimSync` reopens the duplicate-delivery window (#646) for both in-process and remote subage... (known bug) | yes |  | yes |  |  | yes |  |  |  |
| #1431 | `pkg/agent/background/templates.go:386` | launchRemote calls m.runningCount() after m.mu.Unlock() when building the ErrTooManyConcurrent error. |  |  |  | yes |  |  |  |  |  |
| #1431 | `pkg/agent/background/templates.go:404` | remote.timeout_seconds above 600 is silently capped to the manager's default 10m wall-clock, because launchRemote merges m.defaultBudgets and A2AClient.Spawn... |  |  |  |  |  |  | yes |  |  |
| #1431 | `pkg/agent/background/a2a_client.go:323` | a2aHandle.Stop does not check whether the task already finished, so it sends tasks/cancel for completed tasks, synchronously, and can block shutdown. |  |  |  |  | yes |  |  |  |  |
| #1441 | `pkg/config/discovery.go:314` | isFatalUnknownKey treats any unknown leaf whose name merely contains "cost", "budget", "usd", "mtok" or "rate_limit" as fatal, which breaks the forward-compa... | yes | yes | yes | yes | yes | yes | yes |  | yes |
| #1441 | `pkg/config/discovery.go:237` | Schema matching is case-sensitive, but `encoding/json` matches struct field names case-insensitively. Keys that `Load` actually applies are now reported as u... (known bug) | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1441 | `docs/site/src/content/docs/reference/configuration.md:191` | The published configuration docs were not updated. They still say a misspelled key such as `permisions` is preserved with only a warning. |  | yes |  | yes | yes | yes |  | yes | yes |
| #1445 | `pkg/approval/plugin.go:233` | beforeTool dereferences err.Error() when Gate.CheckMutatingToolCall returns nil, which panics. | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1445 | `CHANGELOG.md:21` | The changelog names symbols that do not exist, and the PR description's endpoints and agent methods are not in the code. The new HTTP endpoints are not docum... |  |  |  |  |  |  | yes |  |  |
| #1445 | `pkg/eventlog/decisions.go:726` | enrichLongRunningPark reads Subject from d.Request["subject"], but the real parked payload (approval.Request, plugin.go) uses the JSON key "key", never "subj... | yes | yes | yes | yes |  |  |  | yes |  |
| #1445 | `pkg/attach/parks.go:304` | executeAckEffects falls back to the caller's raw Identity when verifiedApprover returns "", which records the anonymous placeholder identity as the acknowled... |  |  | yes | yes |  |  | yes |  |  |
| #1445 | `pkg/eventlog/decisions.go:74` | `FunctionCallID` is part of a unique index but has no `size` tag, so on MySQL GORM maps it to `longtext` and the index creation fails. |  | yes |  |  |  |  |  |  |  |
| #1445 | `pkg/eventlog/decisions.go:151` | agent_approval_decisions is keyed only by (session_id, function_call_id), with no app_name or user_id. ListDecisions, HasDecision and SessionDecisions/Export... |  |  |  | yes | yes | yes |  |  |  |
| #1445 | `pkg/agent/subagent.go:391` | The new WithPlugins hook only reaches the main runner.New in agent.go; the synchronous sub-agent and subtask runners are built with no plugins, so sub-runs b... |  |  |  |  |  |  | yes |  |  |
| #1445 | `pkg/eventlog/decisions.go:505` | On a SQL-backed session, POST /ack-effects can make a running turn fail. `AckEffects` appends an event to the live session from outside the turn, through the... | yes |  |  |  |  |  |  |  |  |
| #1445 | `pkg/attach/parks.go:187` | New attach HTTP endpoints and the refusal_loop turn-error kind are not documented in the published site reference, as the repo rules require. |  |  |  | yes |  | yes |  |  |  |
| #1445 | `pkg/eventlog/decisions.go:81` | PayloadJSON is declared `type:text`, which is 64 KB on MySQL, but it stores the full Decision including ProposedArgs and ExecutedArgs. The write gate fails c... |  |  |  | yes |  |  |  |  |  |
| #1448 | `pkg/config/config.go:2552` | Markdown subagents can never be remote A2A delegates: `mode` is mandatory in .md files, but validateRemoteSubagent now rejects any remote spec with a non-emp... | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1448 | `pkg/config/subagents_markdown.go:3817` | In a Markdown subagent, a `model:` mapping fails to load if it uses any snake_case key, such as `api_key`, `builtin_tools`, `vertex.context_cache` or `anthro... | yes |  | yes | yes | yes |  | yes | yes |  |
| #1448 | `pkg/config/discovery.go:413` | The new restriction fields (`mcp_tools`, `capability`) are not in the fail-closed unknown-key typo list, so a misspelling silently drops the restriction. |  |  |  | yes |  |  |  |  |  |
| #1448 | `cmd/core-agent/main.go:2892` | The `-c` config path bypasses config.Load, so Markdown subagents are silently not loaded and output_schema is not validated there. (known bug) |  |  |  |  | yes |  |  |  |  |
| #1448 | `pkg/agent/subagent.go:371` | For task mode without an output_schema, the tool's `result` is the JSON-encoded `{"result": "..."}` wrapper rather than the prose the specialist reported. |  |  |  |  |  |  | yes |  |  |
| #1451 | `pkg/agent/run_facade.go:988` | A recipe's `hooks` and `safety.watchdog` settings are quietly not applied. The config merge copies Safety.Watchdog (and loads Hooks from disk), but `buildFac... | yes |  |  | yes |  |  |  |  |  |
| #1451 | `pkg/agent/run_facade.go:864` | A subagent scoped with `mcp_tools` gets every MCP server. `selectFacadeSubagentToolsets` never reads `spec.MCPTools`, so `spec.MCP == nil` falls through to i... (known bug) | yes |  | yes | yes | yes |  | yes | yes |  |
| #1451 | `pkg/agent/run_facade.go:855` | The facade identifies the skills toolset by the name "skill_toolset", but ADK's skilltoolset is named "SkillToolset", so skills are misclassified as MCP tool... | yes |  | yes | yes | yes |  | yes |  | yes |
| #1451 | `pkg/compose/run.go:56` | @include in subagent instructions is expanded before the credential-file protection is registered, so credential files are not refused. |  |  |  | yes |  |  |  |  |  |
| #1451 | `pkg/agent/run_facade.go:989` | `agent.system_prompt_file` from a recipe's config is silently ignored by RunOneShot. |  |  |  |  | yes | yes |  |  |  |
| #1451 | `pkg/tools/gate.go:91` | GateTool wraps every tool in a gatedTool even when the tool is not runnable (e.g. provider-side tools such as Google Search), which breaks those tools. |  |  |  | yes | yes |  |  |  |  |
| #1451 | `pkg/compose/run.go:79` | compose.Run ignores per-server MCP startup failures: mcp.Build returns failed servers with Status==StatusError and a nil error, and Run never inspects them. |  | yes |  |  |  |  |  |  |  |
| #1451 | `pkg/agent/run_facade.go:696` | buildSingleFacadeSubagent silently ignores `root` (dedicated content root), `scheduler`, and `tools` on single_turn subagents instead of honoring or rejectin... |  |  |  |  | yes |  |  |  |  |
| #1454 | `pkg/config/workload.go:628` | Several imported settings are written to config.json but no runtime code reads them, and other workload blocks are dropped with no warning. (known bug) | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1454 | `pkg/config/workload.go:721` | The hyphen-in-name heuristic misclassifies hyphenated MCP tool names as subagents. (known bug) | yes |  | yes | yes | yes | yes |  |  |  |
| #1454 | `pkg/config/workload.go:385` | The capability-split check matches specialist tool names against tool_catalog names by exact string only. Server-prefixed catalog names bypass it. |  |  |  | yes | yes |  | yes |  | yes |
| #1454 | `pkg/config/workload.go:687` | The hitl→permissions.mode mapping produces modes that cannot do what the workload asked for. | yes | yes |  |  |  |  | yes |  |  |
| #1454 | `examples/gke-platform-agent/gated-apply/.agents/subagents/change-executor.md:1` | The change-executor markdown subagent is not loaded when the gated-apply legs run with `-c config.d1.json` / `config.d2.json`, because that path skips `.agen... |  |  |  |  | yes | yes |  |  |  |
| #1454 | `pkg/config/workload.go:566` | The capability-split check does not cover diagnosers that inherit every MCP server when `tool_catalog.mcp` is empty, and it misreports an empty `tools` list ... | yes |  |  | yes |  |  |  |  |  |
| #1454 | `pkg/config/workload.go:147` | The PR says `coordinator.md` is parsed, but LoadWorkload and ImportWorkload never read it. |  |  |  |  | yes |  |  |  |  |
| #1463 | `pkg/compose/schedtrigger.go:237` | A transient error reading the persisted schedule makes seed re-anchor and then overwrite the durable anchor. |  | yes | yes | yes | yes | yes | yes | yes |  |
| #1463 | `pkg/compose/pausesched.go:117` | scheduleFromScan refuses to move an armed timer earlier, so a rescan cannot pull in a pause whose ResumeAt was shortened. |  |  | yes | yes | yes | yes | yes | yes | yes |
| #1463 | `pkg/eventlog/pause.go:372` | consumeToken is a non-atomic read-modify-write, so two consumers can both "consume" the same resume token. |  | yes | yes |  | yes | yes | yes |  |  |
| #1463 | `cmd/core-agent/schedule.go:56` | Auto-continue now treats every MCP tool as mutating, so any turn interrupted during an MCP call stops being auto-continued until an operator acks it. This is... | yes |  |  |  |  | yes |  |  |  |
| #1463 | `pkg/eventlog/schedule.go:118` | SaveSchedule appends one event per fire to a single never-compacted ops session, and every read loads the whole session. | yes |  |  | yes | yes | yes |  |  |  |
| #1463 | `cmd/core-agent/schedule.go:84` | A replica that loses the lease race at boot stays passive for its whole life and never tries to take the lease again. When the holder exits, no replica drive... | yes |  |  |  |  |  |  |  |  |
| #1463 | `pkg/eventlog/pause.go:188` | PauseGate reads the existing gate record through opsPauseRecords, which swallows every Get error, so a transient read failure mints a new token over an activ... |  | yes |  |  | yes |  |  |  |  |
| #1463 | `cmd/core-agent/schedule.go:73` | The daemon's Fire callback only queues an inject and returns immediately, so the trigger's single-flight overlap skip and its LeaseLost/Stop turn cancellatio... | yes |  |  | yes |  |  | yes |  |  |
| #1463 | `cmd/core-agent/schedule.go:86` | When `schedule` is configured, a passive replica never auto-continues its own interrupted startup session, which is a regression from the pre-PR behavior. Th... | yes |  |  |  |  |  |  |  |  |
| #1463 | `pkg/compose/autoresume.go:374` | lastEventIsUnhandledCall treats the operator effects-ack event (Role user) as the unfinished-turn tail. agent.ClassifyInterruptedTail was explicitly changed ... |  | yes | yes | yes | yes |  |  |  | yes |
| #1463 | `pkg/compose/pausesched.go:278` | fireDue treats an active record whose ResumeAt has been cleared as due and fires it, resuming a pause that is no longer timed. | yes |  |  |  | yes |  |  |  | yes |
| #1463 | `pkg/compose/schedtrigger.go:327` | A database blip can stop scheduled work on a single replica for good. If the lease heartbeat fails for the loss window, `Lost()` closes, and the trigger, the... | yes |  |  |  |  |  |  |  |  |
| #1465 | `cmd/core-agent/schedule.go:232` | Notifier.AfterCycle errors are discarded with `_ =` here and in PreFire/failCycle, and Post errors inside handleFailedCycle and handleRecoveryIfDegraded are ... |  |  | yes | yes | yes |  |  |  | yes |
| #1465 | `cmd/core-agent/schedule.go:211` | The scheduled-turn waiter is resolved by any wake-loop turn completion, and it blocks indefinitely when no turn completes. (known bug) | yes |  | yes | yes | yes |  | yes |  |  |
| #1465 | `pkg/compose/monitor.go:210` | `filterTransitions` drops every transition for an acked subject, whatever its edge. Nothing ever clears an ack, so the suppression is permanent. (known bug) | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1465 | `pkg/config/config.go:2712` | ScheduleConfig.MaxFires and Timeout were added to the config schema, the workload importer and the recipe config-surface list, but nothing enforces or valida... | yes | yes | yes | yes | yes | yes | yes | yes | yes |
| #1465 | `pkg/compose/notify.go:395` | Timeline mode moves its anchor to the latest reply instead of keeping the root message. Append returns the reply's Ref (parseRef of the POST response), and s... | yes | yes | yes | yes |  | yes | yes |  | yes |
| #1465 | `pkg/config/workload.go:441` | workloadMonitorToConfig keeps only Collect[0] and silently drops any further monitor.collect entries. |  | yes | yes | yes | yes | yes | yes |  | yes |
| #1465 | `docs/site/src/content/docs/reference/configuration.md:1559` | The docs describe a key=value transition stream, but the implementation parses a JSON object. |  | yes |  | yes | yes |  | yes | yes | yes |
| #1465 | `internal/notify/client.go:314` | doAttempt has no 409 case and maps 404 to ErrNoSuchMessage only for PUT, so ErrSendFullText from the gateway and ErrNoSuchMessage on Append are never produced. (known bug) |  | yes | yes | yes | yes | yes | yes |  |  |
| #1465 | `pkg/compose/monitor.go:247` | matchesWakeOn drops a due "remained" reminder whenever wake_on is non-empty and lacks "remained", so remind_after is a silent no-op for the documented exampl... | yes |  |  | yes |  | yes |  |  |  |
| #1465 | `pkg/runner/wakeloop.go:197` | OnTurnDone gets only the last text part of the turn, not the final assistant message. The loop overwrites lastText for each non-thought text part, so a final... (known bug) | yes |  |  |  |  |  |  |  |  |
| #1465 | `pkg/config/monitor.go:257` | The check that keeps self-run monitor tools away from the model only looks at subagents. The main agent still gets every MCP toolset, including the collect a... | yes |  |  |  |  |  |  |  |  |
| #1465 | `pkg/compose/monitorctx.go:156` | The code that runs collect and ack tools on the runtime's own behalf does not actually get the raw tool output. In pkg/mcp/lifecycle.go:wrapServerToolset, wh... | yes |  |  |  |  |  |  |  |  |
| #1468 | `pkg/compose/a2a.go:1015` | `findPersistedSession` and `findPersistedSessionByTaskID` load every persisted session, with its full event history, on each lookup that misses memory. | yes | yes | yes | yes | yes | yes | yes |  | yes |
| #1468 | `pkg/compose/a2a.go:466` | Pending parks are looked up per session, not per task. Any new message in the same contextId is treated as the verdict for a park left by an earlier task. | yes | yes | yes | yes | yes | yes | yes |  | yes |
| #1468 | `pkg/compose/a2a.go:296` | A malformed or invalid approval reply on a parked task marks the task `failed` (terminal), so the client cannot retry with the same taskId. |  |  | yes | yes | yes |  | yes |  |  |
| #1468 | `pkg/compose/a2a.go:437` | Resuming a parked task after a daemon restart without an explicit contextId mints a fresh contextId and rewrites the session's persisted a2a_context_id. | yes | yes |  |  | yes | yes |  |  |  |
| #1468 | `pkg/agent/agent.go:1683` | RunContent runs the full pre-turn pipeline (which drains the inbox and pending background alerts into tp.prompt) but then discards tp.prompt when msg != nil,... (known bug) | yes |  | yes | yes | yes | yes | yes | yes |  |
| #1468 | `pkg/compose/a2a.go:727` | `contextSessions` and `sessionLocks` grow without bound, and the registry sessions created per client-supplied contextId are never evicted in single-session ... | yes |  | yes | yes |  |  | yes |  |  |
| #1468 | `pkg/attach/a2a.go:500` | input_schema validation is applied to every message/send and message/stream, including follow-ups that resume an input-required task, so those resumes are re... | yes |  | yes | yes | yes |  |  | yes | yes |
| #1468 | `pkg/attach/a2a.go:691` | tasks/get and tasks/cancel enforce only the top-level `A2A.Auth` scopes, not per-skill `Auth.Required` or `Auth.Scopes`. A skill configured through `A2AOptio... (known bug) |  |  |  | yes |  | yes | yes |  |  |
| #1468 | `pkg/compose/a2a.go:875` | Cross-restart recovery rebuilds task state only as completed or input-required, and CancelTask is not persisted. Canceled and failed tasks come back as compl... | yes |  |  | yes | yes |  |  |  |  |
| #1468 | `pkg/compose/a2a.go:1237` | `extractContentText` concatenates every text part, including model "thought" parts, into the A2A artifact and progress frames. |  | yes |  |  |  |  |  |  |  |
| #1512 | `pkg/compose/vcs.go:158` | VCSEventSink appends the audit event to the live session with user-role text Content, so it becomes part of the conversation history sent to the model. It la... (known bug) |  |  |  | yes |  |  | refuted |  |  |
| #1512 | `pkg/tools/vcs/tools.go:115` | vcs_clone deletes the existing working copy with os.RemoveAll before the new clone is known to succeed. It is classified read-only and plan-exempt. |  |  | yes | yes | yes | yes | yes | yes | yes |
| #1512 | `pkg/tools/vcs/vcs.go:285` | Workspace state and the checkout directory are process-global in the Suite and are shared across multi-session sessions with no per-session isolation. | yes |  |  |  | yes | yes |  |  |  |
| #1512 | `pkg/tools/vcs/vcs.go:196` | A token_file written as `${VAR}/token` passes config validation but never authenticates at runtime. validateVCSForgeAuthAndIdentity accepts the `${...}` form... | yes |  | yes |  | yes |  |  |  |  |
| #1512 | `pkg/compose/vcs.go:172` | A successful vcs_publish or vcs_propose can make the rest of the turn fail with a stale-session error. VCSEventSink runs while the tool is executing, inside ... (known bug) | yes |  | yes |  |  |  |  | yes |  |
| #1512 | `pkg/tools/vcs/vcs.go:137` | BuildSuite calls cfg.Validate() on the whole Config, so any host config that is not a complete runnable config (for example one with an empty model.name) fai... | yes |  |  |  |  |  | yes |  |  |
| #1512 | `pkg/config/vcs.go:111` | proposal_url_template placeholders documented as {source}/{target}, but pinned core-vcs v1.1.0 only substitutes {host} {path} {base} {branch}. |  |  |  | yes |  | yes |  |  |  |
| #1512 | `pkg/compose/run.go:117` | compose.Run puts the vcs_* tools into cfg.Tools, and RunOneShot then wraps them in tools.GateTools. Every vcs_* call is gated twice. | yes |  |  |  |  |  |  |  | yes |
| #1512 | `cmd/core-agent/main.go:1347` | The PR adds VCS wiring inline in run(), which the funlen/gocognit ratchet exemption says must not grow. AGENTS.md says: "Don't grow it: reusable substrate go... | yes |  |  |  |  |  |  |  |  |
| #1614 | `pkg/agent/run_facade.go:336` | mergeFacadeModelConfig does not merge the new ModelConfig.ThinkingLevel, so a level supplied through OneShotConfig.Config is silently dropped by the library ... |  | yes |  | yes | yes |  | yes | yes |  |
| #1614 | `pkg/config/workload.go:1034` | The "only a name" check in writeSubagentMarkdownFile ignores the new ModelConfig.ThinkingLevel field, so the level is silently dropped when a subagent spec i... (known bug) |  | yes | yes | yes | yes | yes | yes |  |  |

## False alarms: claude-code

- #1430 `pkg/usage/rebuild.go:155` After resume, the context gauge and compaction tier can read a subagent's turn instead of the parent's. The tree scan sends delegated and background subagent...
- #1430 `pkg/eventlog/service.go:115` A new session that reuses a deleted session's ID can inherit the deleted session's subagent spend. `Delete` removes overlay, guardrail and now spend rows onl...
- #1445 `pkg/approval/plugin.go:215` Under `OnMutationApply` the gate never consults the permission policy, which contradicts the documented contract that "Policy still applies — a configured ...
- #1454 `pkg/config/workload.go:695` A workload with `hitl.on_mutation: dry_run` imports into a recipe where no tool runs at all, reads included. It maps to `permissions.mode: "plan"`, and `perm...
- #1512 `pkg/permissions/gate.go:1132` In 'plan' permission mode, vcs_capabilities, vcs_proposal_view and vcs_proposal_list are refused, even though they are read-only. CheckPolicyDeny returns an ...

## False alarms: surveyor-broad-1

- #1445 `pkg/agent/tail_repair.go:151` When the confirmation answer is not an approval, `confirmationParked[origID]` stays true forever, so tail repair never answers the original call, even after ...

## False alarms: surveyor-broad-2

- #1430 `pkg/usage/rebuild.go:132` Pre-existing persisted SkipParentUsage digest subtask events lack the skip flag, so a session-tree rebuild double-counts them with the savings sidecar replay.

## False alarms: surveyor-lenses-1

- #1430 `pkg/usage/rebuild.go:132` The skip of SkipParentUsage subtasks keys only on a CustomMetadata stamp that older sessions never had, while the tree scan now reads their sub-sessions. Res...

## False alarms: surveyor-lenses-2

- #1430 `pkg/usage/rebuild.go:150` The session-tree rebuild double-counts MCP digest spend for sessions written before this change, because their digest subtask events have no skip_parent_usag...
- #1430 `pkg/usage/rebuild.go:195` Only "sub.*" branches use AppendSideUsage on rebuild. Delegated and spawn_agent subagent turns, which this change now brings into the rebuild, use AppendUsag...
- #1465 `cmd/core-agent/main.go:2406` The CheckMonitorCollectSurface guard runs only inside the attach-listener branch, through buildMonitorAckHandler.

## False alarms: surveyor-strict-1

- #1465 `cmd/core-agent/main.go:2406` The `CheckMonitorCollectSurface` guard only runs inside the attach-listener block, so a monitoring daemon with no attach listener never enforces it.
