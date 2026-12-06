package store

// migrations are applied in order; each runs in its own transaction and is
// recorded in schema_migrations. Never edit a released migration: append.
var migrations = []string{
	// 1: initial schema
	`
CREATE TABLE runs (
  id TEXT PRIMARY KEY,
  status TEXT NOT NULL,
  status_reason TEXT NOT NULL DEFAULT '',
  goal TEXT NOT NULL,
  issue_ref TEXT NOT NULL DEFAULT '',
  repo_path TEXT NOT NULL,
  base_commit TEXT NOT NULL DEFAULT '',
  branch TEXT NOT NULL DEFAULT '',
  worktree_path TEXT NOT NULL DEFAULT '',
  data_policy TEXT NOT NULL,
  config_json TEXT NOT NULL,
  config_hash TEXT NOT NULL,
  total_turns INTEGER NOT NULL DEFAULT 0,
  runner_pid INTEGER NOT NULL DEFAULT 0,
  runner_instance TEXT NOT NULL DEFAULT '',
  runner_beat TEXT,
  created_at TEXT NOT NULL,
  started_at TEXT,
  finished_at TEXT,
  cost_usd REAL NOT NULL DEFAULT 0,
  cost_known INTEGER NOT NULL DEFAULT 0,
  input_tokens INTEGER NOT NULL DEFAULT 0,
  output_tokens INTEGER NOT NULL DEFAULT 0,
  paused_ms INTEGER NOT NULL DEFAULT 0,
  paused_at TEXT,
  pr_url TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE agents (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  role TEXT NOT NULL,
  backend TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  endpoint TEXT NOT NULL DEFAULT '',
  location TEXT NOT NULL,
  permissions TEXT NOT NULL,
  state TEXT NOT NULL,
  state_reason TEXT NOT NULL DEFAULT '',
  current_task TEXT NOT NULL DEFAULT '',
  session_id TEXT NOT NULL DEFAULT '',
  turn_count INTEGER NOT NULL DEFAULT 0,
  cost_usd REAL NOT NULL DEFAULT 0,
  cost_known INTEGER NOT NULL DEFAULT 0,
  tokens INTEGER NOT NULL DEFAULT 0,
  UNIQUE (run_id, name)
);

CREATE TABLE sessions (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  agent_id TEXT NOT NULL REFERENCES agents(id),
  backend TEXT NOT NULL,
  native_id TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE TABLE tasks (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  parent_id TEXT NOT NULL DEFAULT '',
  seq INTEGER NOT NULL,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL,
  state_reason TEXT NOT NULL DEFAULT '',
  owner_agent_id TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL DEFAULT 1,
  lease_owner TEXT NOT NULL DEFAULT '',
  lease_expires TEXT,
  candidate_commit TEXT NOT NULL DEFAULT '',
  reviewed_commit TEXT NOT NULL DEFAULT '',
  revision INTEGER NOT NULL DEFAULT 0,
  plan_version INTEGER NOT NULL DEFAULT 0,
  idle_turns INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE (run_id, seq)
);

CREATE TABLE assignments (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL REFERENCES tasks(id),
  agent_id TEXT NOT NULL REFERENCES agents(id),
  reason TEXT NOT NULL,
  actor TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE messages (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL DEFAULT '',
  seq INTEGER NOT NULL,
  schema_version INTEGER NOT NULL,
  sender TEXT NOT NULL,
  recipient TEXT NOT NULL,
  type TEXT NOT NULL,
  body TEXT NOT NULL,
  reply_to TEXT NOT NULL DEFAULT '',
  question_id TEXT NOT NULL DEFAULT '',
  artifacts_json TEXT NOT NULL DEFAULT '[]',
  idempotency_key TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (run_id, sender, idempotency_key)
);
CREATE INDEX messages_task ON messages(run_id, task_id, seq);

-- Transactional outbox: one row per (message, recipient). The autoincrement id
-- is the recipient's stable inbox order.
CREATE TABLE deliveries (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  message_id TEXT NOT NULL REFERENCES messages(id),
  recipient TEXT NOT NULL,
  status TEXT NOT NULL,
  turn_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  delivered_at TEXT,
  UNIQUE (message_id, recipient)
);
CREATE INDEX deliveries_pending ON deliveries(run_id, recipient, status);

CREATE TABLE questions (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL DEFAULT '',
  asker TEXT NOT NULL,
  addressee TEXT NOT NULL,
  text TEXT NOT NULL,
  status TEXT NOT NULL,
  answer TEXT NOT NULL DEFAULT '',
  answered_by TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL,
  answer_message_id TEXT NOT NULL DEFAULT '',
  asker_turn_id TEXT NOT NULL DEFAULT '',
  deadline TEXT,
  created_at TEXT NOT NULL,
  answered_at TEXT
);

CREATE TABLE approvals (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL,
  args_json TEXT NOT NULL DEFAULT '{}',
  revision TEXT NOT NULL DEFAULT '',
  requester TEXT NOT NULL,
  status TEXT NOT NULL,
  decided_by TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  edited TEXT NOT NULL DEFAULT '',
  binding TEXT NOT NULL,
  expires_at TEXT,
  created_at TEXT NOT NULL,
  decided_at TEXT
);

CREATE TABLE plans (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL,
  version INTEGER NOT NULL,
  author TEXT NOT NULL,
  summary TEXT NOT NULL,
  body TEXT NOT NULL,
  criteria_json TEXT NOT NULL,
  status TEXT NOT NULL,
  edited_by TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  UNIQUE (run_id, version)
);

CREATE TABLE reviews (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL,
  revision TEXT NOT NULL,
  reviewer TEXT NOT NULL,
  verdict TEXT NOT NULL,
  summary TEXT NOT NULL,
  findings_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);

CREATE TABLE artifacts (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  path TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  size INTEGER NOT NULL,
  revision TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);

CREATE TABLE checks (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  task_id TEXT NOT NULL DEFAULT '',
  revision TEXT NOT NULL,
  command TEXT NOT NULL,
  environment TEXT NOT NULL,
  required INTEGER NOT NULL DEFAULT 0,
  requested_by TEXT NOT NULL,
  status TEXT NOT NULL,
  exit_code INTEGER,
  started_at TEXT NOT NULL,
  finished_at TEXT,
  duration_ms INTEGER NOT NULL DEFAULT 0,
  output_artifact_id TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT ''
);
CREATE INDEX checks_rev ON checks(run_id, revision);

CREATE TABLE turns (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  agent_id TEXT NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  purpose TEXT NOT NULL,
  status TEXT NOT NULL,
  disposition TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  failure_kind TEXT NOT NULL DEFAULT '',
  pid INTEGER NOT NULL DEFAULT 0,
  runner_instance TEXT NOT NULL DEFAULT '',
  started_at TEXT NOT NULL,
  ended_at TEXT,
  cost_usd REAL NOT NULL DEFAULT 0,
  tokens INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE tool_calls (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  turn_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  name TEXT NOT NULL,
  args_json TEXT NOT NULL,
  status TEXT NOT NULL,
  result TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  completed_at TEXT
);

CREATE TABLE conversations (
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  agent_id TEXT NOT NULL,
  data TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (run_id, agent_id)
);

CREATE TABLE external_actions (
  id TEXT PRIMARY KEY,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  idempotency_key TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL,
  request_json TEXT NOT NULL,
  result TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE events (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
  type TEXT NOT NULL,
  task_id TEXT NOT NULL DEFAULT '',
  agent_id TEXT NOT NULL DEFAULT '',
  actor TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  payload TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL
);
CREATE INDEX events_run ON events(run_id, seq);
CREATE INDEX events_task ON events(run_id, task_id, seq);
`,
	// 2: named artifacts (documents the operator references with @path)
	`
ALTER TABLE artifacts ADD COLUMN name TEXT NOT NULL DEFAULT '';
`,
	// 3: time a run spends waiting (on the operator, CI or a limit), which
	// does not count toward its time limit
	`
ALTER TABLE runs ADD COLUMN waiting_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN waiting_at TEXT;
`,
	// 4: runs started before crew kept the waiting clock counted all the
	// time since they started, including days with no runner. Count only
	// their turns' time: everything else becomes waiting time, and an
	// unfinished run's waiting clock starts now (its runner is not going).
	`
UPDATE runs SET
  waiting_ms = MAX(0,
    CAST((julianday(COALESCE(finished_at, strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))) - julianday(started_at)) * 86400000 AS INTEGER)
    - paused_ms
    - CASE WHEN paused_at IS NOT NULL AND finished_at IS NULL
        THEN CAST((julianday('now') - julianday(paused_at)) * 86400000 AS INTEGER) ELSE 0 END
    - COALESCE((SELECT CAST(SUM((julianday(t.ended_at) - julianday(t.started_at)) * 86400000) AS INTEGER)
        FROM turns t WHERE t.run_id = runs.id AND t.ended_at IS NOT NULL), 0)),
  waiting_at = CASE WHEN finished_at IS NULL AND paused_at IS NULL THEN strftime('%Y-%m-%dT%H:%M:%fZ', 'now') ELSE NULL END
WHERE started_at IS NOT NULL AND waiting_ms = 0 AND waiting_at IS NULL
  AND created_at < (SELECT applied_at FROM schema_migrations WHERE version = 3);
`,
	// 5: questions routed to a delegate agent, with the escalation back to
	// the human; runs labelled with what started them
	`
ALTER TABLE questions ADD COLUMN routed_from TEXT NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN escalated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE questions ADD COLUMN escalation_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE runs ADD COLUMN source TEXT NOT NULL DEFAULT '';
`,
	// 6: durable progress of recurring jobs (crew automate), one row per
	// repository, team file and job
	`
CREATE TABLE automation_jobs (
  repo TEXT NOT NULL,
  team TEXT NOT NULL,
  job TEXT NOT NULL,
  next_due TEXT NOT NULL,
  -- not named run_id: deleting a run must not delete the job's progress
  last_run_id TEXT NOT NULL DEFAULT '',
  launched INTEGER NOT NULL DEFAULT 0,
  -- the dispatcher that holds the right to start the runner, and when it
  -- last confirmed it (unix nanoseconds)
  launch_owner TEXT NOT NULL DEFAULT '',
  launch_pid INTEGER NOT NULL DEFAULT 0,
  launch_claim INTEGER NOT NULL DEFAULT 0,
  occurrences INTEGER NOT NULL DEFAULT 0,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (repo, team, job)
);
`,
}
