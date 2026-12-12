package main

var presets = map[string]string{
	"claude": `# crew team configuration (schema v1). Validate with: crew config --team team.yaml
schema_version: 1

agents:
  supervisor:                 # plans each request, splits it between workers, checks the result
    backend: claude-code
  worker:                     # builds; a large worker unless size: small
    backend: claude-code
  reviewer:
    backend: claude-code
  # Add workers to build parts of a plan in parallel. Small workers take
  # contained parts and hand a part they get stuck on to a large worker:
  # worker-2:
  #   role: worker
  #   backend: claude-code
  #   model: haiku
  #   size: small
  # Add more reviewers (any backend or model) to form a review panel:
  # reviewer-2:
  #   role: reviewer
  #   backend: claude-code
  #   model: opus

workflow:
  approve_plan: true          # the human approves (and may edit) the plan
  supervisor_check: true      # the supervisor checks the combined result before the run ends
  # review_quorum: all        # panel decision: all, majority or any must approve
  draft_pull_request: false   # set true to push the branch and open a draft PR
  approve_publication: true
  # checks: ["go test ./..."] # run by the coordinator on every candidate

execution:
  mode: local                 # container (recommended) or local

limits:
  max_total_turns: 60
  max_review_revisions: 3
  max_run_minutes: 60
  question_timeout_minutes: 30
  max_followup_rounds: 2      # how often the supervisor's check can send work back
`,
	"supervised": `# A supervised team on Claude Code: a supervisor plans each request and splits
# it into parts, two large workers build the core of it, a small worker takes
# contained parts (tests, docs, small fixes), and the supervisor checks the
# combined result. A small worker that gets stuck hands its part to a large one.
schema_version: 1

agents:
  supervisor:
    backend: claude-code
    model: opus
  worker-1:
    role: worker
    backend: claude-code
    model: sonnet
    size: large
  worker-2:
    role: worker
    backend: claude-code
    model: sonnet
    size: large
  helper:
    role: worker
    backend: claude-code
    model: haiku
    size: small
  reviewer:
    backend: claude-code
    model: opus
  # Several supervisors take requests side by side. Give one its own group of
  # workers with supervisor: <name>; workers without one are shared:
  # web-lead:
  #   role: supervisor
  #   backend: claude-code
  #   model: opus
  # web-worker:
  #   role: worker
  #   backend: claude-code
  #   model: sonnet
  #   supervisor: web-lead

workflow:
  approve_plan: true          # the human approves (and may edit) the plan
  supervisor_check: true      # the supervisor checks the combined result before the run ends
  draft_pull_request: false
  approve_publication: true
  # checks: ["go test ./..."] # run by the coordinator on every candidate

execution:
  mode: local                 # container (recommended) or local

limits:
  max_total_turns: 100
  max_review_revisions: 3
  max_run_minutes: 120
  question_timeout_minutes: 30
  max_followup_rounds: 2
`,
	"mixed": `# Claude supervises, Codex builds, Gemini reviews.
schema_version: 1

agents:
  supervisor:
    backend: claude-code
  worker:
    backend: codex
  reviewer:
    backend: gemini-cli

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
`,
	"grok-ollama": `# Grok supervises through the xAI API; local Ollama models build and review.
# Replace the model placeholders with available, qualified models.
# api_key_env names an environment variable; it never holds the key itself.
schema_version: 1
data_policy: mixed

agents:
  supervisor:
    backend: grok
    model: "<available-xai-tool-capable-model>"
    api_key_env: XAI_API_KEY
  worker:
    backend: ollama
    endpoint: http://127.0.0.1:11434
    model: "<installed-tool-capable-model>"
  reviewer:
    backend: ollama
    endpoint: http://127.0.0.1:11434
    model: "<installed-tool-capable-model>"

execution:
  mode: container
  max_concurrent_turns: 2
  max_writers_per_run: 1

inference:
  max_concurrent_requests_per_ollama_endpoint: 1
`,
	"local": `# Fully local team: every role runs on a local Ollama model.
# Replace the model placeholders with installed, tool-capable models.
schema_version: 1
data_policy: local_only

agents:
  supervisor:
    backend: ollama
    model: "<installed-tool-capable-model>"
  worker:
    backend: ollama
    model: "<installed-tool-capable-model>"
  reviewer:
    backend: ollama
    model: "<installed-tool-capable-model>"

workflow:
  approve_plan: true
  draft_pull_request: false   # publication is forbidden under local_only

execution:
  mode: container
  network: none
  max_concurrent_turns: 2
  max_writers_per_run: 1

inference:
  max_concurrent_requests_per_ollama_endpoint: 1
`,
	"antigravity": `# Google Antigravity CLI (agy) in every role. Authenticate agy with a Gemini
# API key (modelProvider: gemini in ~/.gemini/antigravity-cli/settings.json
# plus GEMINI_API_KEY) or Google Cloud ADC (AGY_ADC_AUTH=true): Google says
# wrapping agy in third-party apps is not supported under consumer plans.
schema_version: 1

agents:
  supervisor:
    backend: antigravity
  worker:
    backend: antigravity
  reviewer:
    backend: antigravity

workflow:
  approve_plan: true
  # checks: ["go test ./..."]

execution:
  mode: local
`,
	"company": `# A small autonomous company on Claude Code: scheduled marketing and engineering
# jobs, with an operations agent that answers the questions agents would put to
# you. Edit the jobs below, then:
#   crew automate list                   next due time and latest run of each job
#   crew automate once                   start the jobs that are due, then return
#   crew automate watch                  keep starting them (ctrl+c stops scheduling)
# Limits and budgets apply to each run, not to the company as a whole.
schema_version: 1

agents:
  operations:                  # decides routine questions in place of the human
    role: supervisor
    backend: claude-code
    instructions: |
      You run operations. Decide routine product and process questions from the run goal,
      the plan and the attached company brief; give the decision and the reason. Prefer the
      smallest reversible choice. Escalate anything that needs credentials, spending,
      publishing, legal commitments or data you cannot see.
  engineering-lead:
    role: supervisor
    backend: claude-code
    instructions: |
      Plan one small, scoped backlog item. Name the files, the tests to add or run, and
      require release notes in RELEASE_NOTES.md as an acceptance criterion.
  marketing-lead:
    role: supervisor
    backend: claude-code
    instructions: |
      Write marketing material, not code. Answer with submit_answer: a launch brief with
      the sections Audience, Message and Draft copy, grounded in what actually changed in
      the repository: your turn prompt includes a read-only snapshot of its recent commits
      ("Recent repository history"); read the files they touched, and the README, CHANGELOG
      and docs if there are any. Do not invent features.
  worker:
    backend: claude-code
    instructions: |
      Implement the plan, run the project's checks with run_check until they pass, and
      add a short entry to RELEASE_NOTES.md describing the change.
  reviewer:
    backend: claude-code

workflow:
  human_question_agent: operations   # remove to send every question to you
  approve_plan: false                # routine plans are approved by policy, not by you
  approve_publication: true          # you still approve anything that leaves this machine
  draft_pull_request: false
  # checks: ["go test ./..."]        # run by the coordinator on every candidate

execution:
  mode: local                  # container (recommended) or local

limits:                        # per run
  max_total_turns: 60
  max_review_revisions: 3
  max_run_minutes: 60
  question_timeout_minutes: 30
  # max_cost_usd: 5

# Each job starts one run when due, never more than one unfinished run per job.
# Attach a company brief with @path (it is copied into the run):
#   task: "... Use the company brief @docs/company-brief.md."
automations:
  marketing:
    supervisor: marketing-lead
    interval_minutes: 10080    # weekly
    task: >-
      Turn the repository's recent changes into a launch brief with an audience,
      a message and draft copy. Do not change files.
  engineering:
    supervisor: engineering-lead
    interval_minutes: 1440     # daily
    task: >-
      Take the top open item from BACKLOG.md (or the most valuable small improvement if
      there is none), implement it, run the checks and add release notes to RELEASE_NOTES.md.

# Add a marketing or other service through MCP; each agent's access is set by policy:
# mcp_servers:
#   social:
#     command: npx
#     args: ["-y", "your-marketing-mcp-server"]
#     env: { API_TOKEN: "${MARKETING_API_TOKEN}" }
#     agents: [marketing-lead]
#     allow: ["list_*", "get_*"]       # run without asking
#     approve: ["publish_*", "post_*"] # always ask you first
`,
	"mock": `# Deterministic scripted agents: exercise the whole workflow without
# credentials. Scripts: default, ask-human, changes-once, fail-auth, slow, report.
schema_version: 1

agents:
  supervisor:
    backend: mock
  worker:
    backend: mock
    script: ask-human
  reviewer:
    backend: mock
    script: changes-once

workflow:
  approve_plan: true

execution:
  mode: local
`,
}
