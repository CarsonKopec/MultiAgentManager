package main

var presets = map[string]string{
	"claude": `# crew team configuration (schema v1). Validate with: crew config --team team.yaml
schema_version: 1

agents:
  planner:
    backend: claude-code
    permissions: plan
  developer:
    backend: claude-code
    permissions: develop
  reviewer:
    backend: claude-code
    permissions: review
  # Add more reviewers (any backend or model) to form a review panel:
  # reviewer-2:
  #   role: reviewer
  #   backend: claude-code
  #   model: opus

workflow:
  approve_plan: true          # the human approves (and may edit) the plan
  # review_quorum: all        # panel decision: all, majority or any must approve
  draft_pull_request: false   # set true to push the branch and open a draft PR
  approve_publication: true
  # checks: ["go test ./..."] # run by the coordinator on every candidate

execution:
  mode: local                 # container (recommended) or local
  max_concurrent_turns: 2
  max_writers_per_run: 1

limits:
  max_total_turns: 60
  max_review_revisions: 3
  max_run_minutes: 60
  question_timeout_minutes: 30
`,
	"mixed": `# Claude plans, Codex develops, Gemini reviews.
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
`,
	"grok-ollama": `# Grok plans through the xAI API; local Ollama models develop and review.
# Replace the model placeholders with available, qualified models.
# api_key_env names an environment variable; it never holds the key itself.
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
`,
	"local": `# Fully local team: every role runs on a local Ollama model.
# Replace the model placeholders with installed, tool-capable models.
schema_version: 1
data_policy: local_only

agents:
  planner:
    backend: ollama
    model: "<installed-tool-capable-model>"
    permissions: plan
  developer:
    backend: ollama
    model: "<installed-tool-capable-model>"
    permissions: develop
  reviewer:
    backend: ollama
    model: "<installed-tool-capable-model>"
    permissions: review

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
  planner:
    backend: antigravity
  developer:
    backend: antigravity
  reviewer:
    backend: antigravity

workflow:
  approve_plan: true
  # checks: ["go test ./..."]

execution:
  mode: local
`,
	"mock": `# Deterministic scripted agents: exercise the whole workflow without
# credentials. Scripts: default, ask-human, changes-once, fail-auth, slow, report.
schema_version: 1

agents:
  planner:
    backend: mock
  developer:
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
