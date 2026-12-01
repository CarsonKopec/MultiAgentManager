# Multi-Agent TUI — Product and Engineering Specification

**Status** — Proposed design, version 0.2  
**Working command** — `crew` is a placeholder pending a product name.  
**Audience** — Developers implementing the product and companies evaluating a pilot.

## 1. Product goal

Build a terminal application that lets a person assign software engineering work to a team of AI agents. Agents can plan, develop, review, ask one another questions, and request human input. A team can mix Claude Code, Codex, Gemini CLI, Grok through the xAI API, and local models served by Ollama in the same run.

The person operating the application can inspect the conversation, task ownership, code changes, checks, approvals, and failures from one TUI. Runs continue when the TUI disconnects and can recover after runner failure.

The first complete workflow takes a GitHub issue or a local task description through an approved plan, implementation, review, checks, and an optional draft pull request.

## 2. Proposed release scope

The initial company pilot supports one repository per run, three configurable roles, one active writer per run, all five named backends, local persistence, and execution in a disposable container. A user can run several teams subject to configured resource limits. Runs targeting the same repository use separate worktrees.

Proposed defaults in this document are implementation decisions for review. In particular, Go, Bubble Tea, SQLite, the approval policy, and the release sequence remain proposed choices.

Later releases may add simultaneous developer assignments, distributed workers, organization identity and access management, centralized policy, and shared team administration. These features have their own release gates. A local pilot does not establish readiness for a service shared by multiple organizations.

## 3. Roles and ownership

| Role | Responsibilities | Default access |
| --- | --- | --- |
| Human operator | Set goals, answer product questions, approve sensitive actions, stop or redirect work | Full run control |
| Planner | Inspect requirements, write acceptance criteria, decompose tasks, resolve questions | Repository read access and messaging |
| Developer | Implement the plan, run checks, record changes, address review findings | Write access within the run workspace and permitted execution tools |
| Reviewer | Inspect the proposed commit, verify criteria, run checks, report findings | Read access to the reviewed snapshot and isolated check execution |

Roles and backends are independent. Any supported backend can fill any role. Role instructions guide behavior. Runner and execution policies enforce access.

Every active task has one accountable owner. Sending a message keeps ownership with the sender. A handoff transfers ownership through a recorded coordinator operation. Review work can be a child task while the developer retains ownership of implementation revisions.

## 4. TUI experience

The default screen has a team and task pane on the left and a selected task pane on the right. The task pane offers Conversation, Plan, Diff, and Checks views. A persistent indicator shows unanswered human questions and pending approvals. Status remains readable through text labels when color is unavailable.

The run header shows repository, branch, run status, elapsed time, and usage where the backend supplies it. The team pane shows each agent's role, backend, current assignment, and state. Agent states include idle, running, waiting for a reply, waiting for approval, blocked, and stopped.

The conversation view displays authored messages, questions, replies, handoffs, and human decisions. Tool execution and output have expandable details. Diff and check views identify the commit or workspace snapshot being inspected.

| Interaction | Proposed binding | Behavior |
| --- | --- | --- |
| Create a task | `n` | Enter a description or select an issue |
| Message an agent | `m` | Select a recipient and compose a task message |
| Open conversation | `c` | Show the selected task thread |
| Open diff | `d` | Inspect changes and their revision |
| Open checks | `t` | Inspect commands, exit status, output, and revision |
| Review pending input | `i` | Open questions and approval requests |
| Pause scheduling | `p` | Stop new turns and show any active operations |
| Cancel run | Command palette | Request cancellation and track process shutdown |
| Detach | `q` | Close the TUI while the runner continues |

Bindings apply outside text entry and can be discovered from help. Approvals show the exact action, target, requesting agent, and relevant revision. The operator can edit the proposed plan before approving it. The application supports terminal resizing, keyboard navigation, bounded scrollback, and safe rendering of untrusted terminal output.

## 5. User commands

```bash
crew init
crew doctor
crew run --task "Add JSON output to the status command" --team team.yaml
crew run --issue 142 --team team.yaml
crew status
crew attach <run-id>
crew logs <run-id> --follow
crew pause <run-id>
crew resume <run-id>
crew cancel <run-id>
crew export <run-id> --format json
```

`crew doctor` checks backend availability, supported versions, authentication readiness, Git, and the selected execution environment without printing credentials. `crew run` creates a durable run before dispatching work. `attach` reconnects to an existing run. `resume` reconciles interrupted work and continues scheduling. Commands offer machine-readable output for CI, including Jenkins, and documented exit codes for success, failure, and required human input.

## 6. System architecture

Use Go for the runner and CLI, Bubble Tea for the TUI, and SQLite for local state. Keep backend adapters behind a versioned interface. Helpers in another language are acceptable where a backend SDK requires them, with their lifecycle managed by the runner.

```mermaid
flowchart TD
    T["TUI and headless CLI"] <--> R["Runner and coordinator"]
    R <--> S["SQLite and artifact store"]
    R <--> A["Backend adapters"]
    A <--> C["Claude Code"]
    A <--> O["Codex"]
    A <--> G["Gemini CLI"]
    A <--> H["Managed agent loop"]
    H <--> X["Grok API"]
    H <--> L["Ollama local API"]
    R <--> E["Workspace and execution manager"]
```

The runner owns scheduling, task transitions, message delivery, policy enforcement, and reconciliation. The TUI sends commands and subscribes to events. Closing the TUI leaves the runner operational. Each run pins a validated configuration snapshot so configuration changes apply deliberately.

Local client connections use an OS-protected socket or named pipe. Agent tool connections receive credentials scoped to a run and agent identity. A future remote runner requires authenticated, encrypted transport and explicit authorization checks.

## 7. Backend integration

| Backend | Proposed integration surface |
| --- | --- |
| Claude Code | Programmatic CLI or Agent SDK with structured events |
| Codex | App Server with session control, streamed events, and approval handling |
| Gemini CLI | Headless execution with structured output, plus session features verified for supported versions |
| Grok | xAI API function calling with a runner-managed agent loop |
| Ollama | Local chat API with a compatible tool-calling model and a runner-managed agent loop |

The adapter contract covers starting an agent session, running a turn, streaming events, submitting available approval responses, cancelling work, and reporting capabilities. Session resume and usage reporting are capabilities that adapters declare explicitly.

Each adapter maps backend events into common events such as text output, tool activity, approval request, usage update, turn completion, and failure. Preserve provider-specific details as optional metadata. Unsupported capabilities appear clearly in the TUI and configuration validation.

Use structured interfaces. Pin and test supported backend versions, and reject incompatible configurations before dispatch. Authentication follows each backend's supported method. Credential availability, quota, and commercial usage terms must be established for the selected deployment and account. Existing consumer subscriptions do not establish a shared entitlement across providers.

The first integration milestone may implement one backend. The pilot release gate requires all five adapters to pass their contracts, cross-provider handoffs to pass, and a fully local Ollama workflow to complete a representative task.

### 7.1. Managed agent loop for Grok and Ollama

For Grok, this specification interprets support as agents powered by the xAI API. Each configured agent receives a separate identity, role, conversation, tool policy, and task inbox. The xAI API supports custom function calling, which supplies the integration surface for this design. The proposed runner implements the surrounding agent loop. See the [xAI function-calling documentation](https://docs.x.ai/developers/tools/function-calling).

Ollama supplies local inference and supports tool calling with compatible models. The runner implements the same agent loop for local agents. Model selection and available memory determine which workload can be qualified. See the [Ollama tool-calling documentation](https://docs.ollama.com/capabilities/tool-calling).

For each turn, the loop builds the context and authorized tool schemas, sends a model request, assembles streamed tool arguments, validates each complete call, requests any required approval, executes the permitted operation, and returns its result to the model. It repeats until the agent completes, yields, blocks, or reaches a limit. No partial streamed arguments execute. Model output alone cannot authorize execution.

Provide tools for reading and searching files, applying patches, running bounded commands, inspecting Git changes, recording checks, and exchanging task messages. Route communication calls through the same coordinator handlers used by the MCP interface. Filesystem and shell actions run through the existing execution manager. The model endpoint receives authorized context and tool results, while tool execution occurs in the configured workspace environment.

Persist model requests, returned tool calls, operation IDs, results, and conversation checkpoints subject to redaction and retention policy. Resume by reconstructing the managed conversation. Reconcile interrupted tool actions before retrying. Validate tool names, JSON schemas, paths, output limits, and call correlation IDs. Execute mutating calls sequentially. Bound repair attempts for malformed arguments and surface repeated failures as blocked work.

### 7.2. Ollama operation and local data policy

Allow an explicit Ollama endpoint, with `http://127.0.0.1:11434` as the proposed local default. Endpoint resolution happens from the runner's network namespace. A containerized runner requires a configured route to the host inference service. Remote Ollama endpoints require explicit configuration and authenticated transport appropriate to that deployment.

Before dispatch, check endpoint health, installed model identity, reported tool capability, context settings, and a small tool-call probe. Record the resolved model digest and inference options with the run. Missing models produce an actionable status. Downloads and model changes require explicit operator action. A model that cannot pass the tools required by a role is unavailable for that assignment.

Limit concurrent inference per endpoint separately from general agent concurrency. Use a default of one concurrent inference request per local endpoint until deployment measurements justify increasing it. Track loading time, first response, turn duration, and resource failures where observable. Queue work when the endpoint is occupied. Out-of-memory errors, unavailable models, and context exhaustion produce clear blocked states. Context construction must reserve capacity for tool definitions, results, and the requested output.

Offer `data_policy: local_only` at run level. This policy requires approved local inference endpoints and a locally available model, applies network restrictions to the runner and tool execution, and controls telemetry, dependency downloads, external tools, and publication. Validation fails if any selected cloud backend or external action conflicts with that policy. Model locality and endpoint identity must be established by deployment configuration and enforced egress rules.

In a mixed local and cloud run, a message or artifact sent to a cloud-backed teammate can leave the local environment. The TUI identifies each agent's backend and endpoint location and shows the run's effective data policy. Reassignment requires compatibility with that policy. The runner never automatically escalates a local task to a cloud model.

## 8. Communication protocol

Agents exchange explicit task messages through the runner. A local MCP server exposes communication tools to compatible backends. The adapter configures tool access and delivers incoming messages into the recipient's session. Grok and Ollama receive equivalent function tools through the managed agent loop, using the same message records and authorization checks. MCP provides the tool interface. Scheduling and delivery remain runner responsibilities.

| Tool | Purpose | Scheduling effect |
| --- | --- | --- |
| `send_message(to, task_id, text)` | Share an update | Queue delivery and allow the sender to continue |
| `ask(to, task_id, question)` | Request a specific answer | Create a question and allow the agent to yield |
| `reply(question_id, text)` | Answer an open question | Resolve it and make the waiting task eligible to resume |
| `handoff(to, task_id, summary, artifacts)` | Request ownership transfer | Validate the transition and atomically record the new assignment |
| `get_inbox(cursor)` | Retrieve messages after a cursor | Return authorized messages in stable order |

An `ask` call returns a question ID promptly. The agent ends its turn with a waiting disposition when progress depends on the answer. The coordinator releases execution resources and resumes it when a reply arrives. Asking the human follows the same mechanism.

Message envelopes include a schema version, message ID, run ID, task ID, authenticated sender, recipient, message type, body, creation time, correlation or reply ID, artifact references, and an idempotency key. The runner derives sender identity from the session credential. It validates recipient access, task membership, payload limits, and referenced artifacts.

Messages are committed before acknowledgement. Delivery uses at-least-once semantics with stable IDs, recipient inbox cursors, and deduplication. An acknowledgement records delivery into a recipient turn. Resolution of a question or completion of a task is a separate recorded event. Replies always reference question IDs, including when several questions are outstanding.

When a recipient is busy, messages queue until a supported turn boundary. Adapters may support steering explicitly, but the coordinator must serialize writes to each session. Thread ordering is stable within a task, with a runner-assigned sequence number. Bounded queues, turn limits, question deadlines, and dependency-cycle detection prevent unbounded conversation and waiting. Timeouts surface a blocked task and human decision.

## 9. Shared context and artifacts

Each agent has its own session context. Before dispatch, the runner supplies a context bundle containing the task, approved plan version, acceptance criteria, relevant decisions, selected messages, workspace revision, and referenced artifacts. Context size is bounded and summaries retain links to their source records.

Messages share user-visible explanations, decisions, questions, and evidence. Artifact records hold commit references, patch files, check results, and logs. A check result records command arguments, execution environment, exit status, timing, and the exact revision checked. Large output is stored as an artifact and paginated in the TUI.

On backend reassignment, create a session from the durable context bundle and record the reassignment. Native session history remains backend-specific. Do not silently change the backend executing a task.

## 10. Task lifecycle and scheduling

| State | Meaning | Typical next state |
| --- | --- | --- |
| Queued | Ready for assignment or dispatch | Running |
| Running | An agent owns an active turn | Waiting, Ready for review, Completed, Blocked, Failed |
| Waiting | A named question or approval is outstanding | Queued, Blocked |
| Ready for review | A candidate revision and evidence are recorded | Reviewing |
| Reviewing | Reviewer checks the candidate revision | Changes requested, Completed, Blocked |
| Changes requested | Findings require developer action | Queued |
| Blocked | A dependency, quota, capability, or decision prevents progress | Queued, Failed, Cancelled |
| Completed | Required criteria and workflow gates are satisfied | Terminal |
| Failed | Recovery policy is exhausted | Terminal |
| Cancelled | Requested cancellation has completed | Terminal |

Run state is recorded separately from task state. A run can be paused while tasks retain their assignments. Cancellation tracks active child processes until they exit or are terminated according to the execution policy.

The coordinator validates transitions using task versions and assignment leases. Expired leases require reconciliation before reassignment. One agent session executes one turn at a time. Limits cover concurrent turns, total turns, review revisions, elapsed time, and available usage metrics. If cost data is unavailable, show usage as unavailable and enforce the configured time and turn limits.

## 11. Repository and execution model

Create a dedicated Git worktree and branch for each run from a recorded base commit. The initial release permits one writer in that worktree. Planning can read a snapshot. Review uses an isolated checkout of the exact proposed commit, and checks run in disposable execution storage.

A new candidate commit invalidates approval and check results tied to an older candidate. Completion requires checks and review covering the selected final revision. Preserve the original working directory and any pre-existing uncommitted work when starting a run.

Containers constrain filesystem access, processes, resources, and network access according to the selected policy. The host runtime socket and unrelated host directories stay outside agent mounts. Deployment qualification includes the supported host OS and container configuration. Git worktrees provide change isolation, while the execution environment enforces command boundaries.

Before opening a draft PR, verify the repository, remote, branch, candidate commit, and publishing policy. Use a narrowly scoped publishing credential held by the coordinator. Record push and PR operations so recovery can reconcile an interrupted request with the remote result.

## 12. Persistence and recovery

SQLite stores runs, agents, backend sessions, tasks, assignments, messages, questions, approvals, artifacts, checks, external actions, and ordered events. Use foreign keys, explicit transactions, schema migrations, a transactional delivery outbox, and a single authoritative coordinator per run. Keep large artifacts in a managed directory referenced by stable IDs and hashes.

Task transitions, associated messages, and pending delivery records commit together. Subscribers reconnect using event sequence cursors and receive a fresh snapshot when their cursor has expired. Event storage supports audit and state reconstruction. It does not imply deterministic re-execution of model turns or shell commands.

On startup, reconcile active leases, backend processes, workspace revisions, pending deliveries, and external actions. An interrupted backend turn may have modified files before its final event was recorded. Inspect the workspace and report that state before scheduling further edits.

Retry recoverable operations using bounded backoff. Reuse idempotency keys for internal requests. For external actions, query for an existing result before repeating a request where the remote operation lacks idempotency support. Irreversible or ambiguous actions become blocked for reconciliation.

## 13. Policy, credentials, and audit

Proposed pilot defaults require approval of the initial plan and publication of the draft PR. Companies can configure these gates for unattended runs. Ordinary permitted edits and checks proceed under the run policy.

Approval records bind to the exact action, arguments, target, and relevant revision, with expiry. Changes to those values require a new decision. Policy is checked again immediately before execution. The coordinator maps backend approval events into the TUI where supported and rejects configurations that cannot enforce required controls.

Credentials use provider-supported credential storage or injected secrets. Configuration contains references to credentials. Logs redact known secrets before persistence, and exports follow the same rules. Human messages, tool invocations, approvals, ownership changes, and external operations record actor and time.

Repository files, external content, and agent messages may contain instructions. They cannot grant tool permissions or alter coordinator policy. Artifact access and message routing remain scoped to the run. Administrators can configure retention, export, and deletion for task data and logs. The local audit history supports inspection. A centrally managed tamper-resistant audit service is a later deployment feature.

## 14. Proposed team configuration

This YAML illustrates the intended configuration model. Implementations must publish and validate a versioned schema before accepting it.

```yaml
schema_version: 1

agents:
  planner:
    backend: claude-code
    permissions: plan
  developer:
    backend: codex
    permissions: develop
  reviewer:
    backend: gemini-cli
    permissions: review

workflow:
  approve_plan: true
  draft_pull_request: true
  approve_publication: true

execution:
  mode: container
  max_concurrent_turns: 2
  max_writers_per_run: 1

limits:
  max_total_turns: 60
  max_review_revisions: 3
  max_run_minutes: 60
  question_timeout_minutes: 30
```

An alternative team can use Grok for planning and Ollama for development and review. Model identifiers below are placeholders that the operator must replace with available, qualified models. `api_key_env` names a secret reference and stores no key value.

```yaml
schema_version: 1
data_policy: mixed

agents:
  planner:
    backend: grok
    model: "<available-xai-tool-capable-model>"
    api_key_env: XAI_API_KEY
    permissions: plan
  developer:
    backend: ollama
    endpoint: http://127.0.0.1:11434
    model: "<installed-tool-capable-model>"
    permissions: develop
  reviewer:
    backend: ollama
    endpoint: http://127.0.0.1:11434
    model: "<installed-tool-capable-model>"
    permissions: review

execution:
  mode: container
  max_concurrent_turns: 2
  max_writers_per_run: 1

inference:
  max_concurrent_requests_per_ollama_endpoint: 1
```

For a fully local team, assign all three roles to qualified local Ollama models and set `data_policy: local_only`. Validate the entire effective workflow against that policy, including publication and network settings. Reuse the workflow and run limits from the first example when applicable. Each configured agent has independent conversation state even when several roles share the same model and endpoint.

Permission profiles map to concrete read, write, command, network, and publication controls. Backend model selection is optional and validated against the selected backend. Configuration precedence and the effective configuration are visible to the operator. Invalid role references, unsupported features, and unknown schema fields produce actionable errors.

## 15. Delivery milestones

| Milestone | Deliverable | Acceptance condition |
| --- | --- | --- |
| 1. Durable conversation | Runner, SQLite, TUI, first adapter, task inbox | Planner assigns work, developer asks a question, human replies, and the conversation survives restart |
| 2. Mixed backend team | Claude, Codex, Gemini, Grok, and Ollama adapters, managed agent loop, common events, capability checks | All five pass adapter qualification, cross-provider handoffs succeed, and Ollama completes a fully local task |
| 3. Repository workflow | Worktree, container execution, candidate commits, review and checks | A local task produces a reviewed change with checks bound to the final commit |
| 4. Company pilot | Policy enforcement, recovery, limits, export, optional GitHub draft PR | End-to-end qualification scenarios pass on every declared supported platform |
| 5. Expanded deployment | Concurrent developers, remote workers, organization controls | Additional consistency, authorization, and operational tests pass for the expanded deployment |

## 16. Pilot release acceptance

The pilot is ready only when these scenarios pass through normal user entry points with documented backend versions and execution prerequisites.

1. Complete an issue using Claude as planner, Codex as developer, and Gemini as reviewer. Show decisions, review findings, checks, and the resulting draft PR.
2. Detach and reattach the TUI during execution. Recover the current state and missed events without restarting the agent turn.
3. Kill the runner during message delivery, file editing, and PR publication in separate exercises. Recover without duplicate assignments or PRs, and reconcile uncertain side effects.
4. Deliver a message twice and verify a single effective task transition. Preserve separately correlated replies to concurrent questions.
5. Trigger quota, authentication, incompatible backend, and network failures. Surface a specific blocked or failed state and recover through retry or explicit reassignment.
6. Introduce a new commit after successful review. Require review and checks for the new candidate before completion.
7. Cancel while a tool command is running. Stop the managed process tree and report any remaining uncertain execution state.
8. Attempt a tool operation outside the configured permissions. Deny it through enforcement and record the result.
9. Exhaust a review or time limit. Stop further scheduling and present unresolved findings and existing work.
10. Export a run with test credentials present in tool output. Verify redaction and revision-linked evidence in the export.

11. Run a task with Grok as planner and an Ollama developer. Verify questions, handoffs, file edits, and checks use the same recorded protocol as the other backends.
12. Run planning, development, and review entirely through Ollama with local-only policy enforced. Verify that attempted cloud calls and external publication are blocked by policy and inspect network activity for unintended egress.
13. Exercise missing local models, failed tool capability probes, malformed tool arguments, context exhaustion, endpoint disconnection, and memory pressure. Preserve the task and expose a recoverable state.
14. Restart between a managed tool execution and recording its model-facing result. Reconcile side effects and avoid repeating a completed mutation.
15. Queue two agents sharing an Ollama endpoint. Enforce the endpoint concurrency limit, preserve separate conversations, and allow cancellation of queued requests.

Automated coverage includes transition validation, adapter event fixtures, malformed inputs, delivery deduplication, restart recovery, and external-action reconciliation. Live backend qualification uses small representative tasks and records actual versions and results. Published performance claims require measurements on declared hardware and workloads.

## 17. Open product decisions

- Final product name and command name.
- Supported host platforms for the first qualified release.
- Exact backend versions, authentication methods, and container integration.
- Qualified local model choices, hardware requirements, context sizes, and endpoint concurrency limits.
- Open-source license and commercial distribution model.
- Pilot company workflow and representative tasks used for acceptance.
- Default retention and organization policy requirements.

These decisions can be finalized while implementing the durable conversation milestone. The architecture must keep role assignment, backend selection, policy, and UI independent so later decisions have contained effects.

## 18. Integration references

These are the official integration references used for the proposed adapter design. Verify supported behavior against the versions selected during implementation.

- [Claude Code programmatic execution](https://code.claude.com/docs/en/headless)
- [Codex App Server](https://learn.chatgpt.com/docs/app-server)
- [Gemini CLI headless mode](https://geminicli.com/docs/cli/headless/)
- [Gemini CLI MCP integration](https://geminicli.com/docs/tools/mcp-server/)

- [xAI function calling](https://docs.x.ai/developers/tools/function-calling)
- [Ollama tool calling](https://docs.ollama.com/capabilities/tool-calling)
