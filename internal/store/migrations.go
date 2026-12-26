package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
)

type migration struct {
	version int
	sql     string
}

const roleDefaultBaseMigrationVersion = 144

var migrations = []migration{{1, `
CREATE TABLE seq_counter (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  value INTEGER NOT NULL CHECK (value >= 0)
);
INSERT INTO seq_counter(id, value) VALUES (1, 0);
CREATE TABLE project (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  folder TEXT NOT NULL,
  repo_url TEXT,
  lead_instructions TEXT NOT NULL DEFAULT '',
  gate TEXT NOT NULL DEFAULT 'open' CHECK (gate IN ('open','paused')),
  gate_rev INTEGER NOT NULL DEFAULT 0 CHECK (gate_rev >= 0),
  created_at TEXT NOT NULL
);
CREATE TABLE room (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  parent_id TEXT REFERENCES room(id),
  depth INTEGER NOT NULL CHECK (depth BETWEEN 0 AND 5),
  kind TEXT NOT NULL CHECK (kind IN ('home','task','lobby','dm')),
  dm_key TEXT UNIQUE,
  lifecycle TEXT NOT NULL DEFAULT 'open' CHECK (lifecycle IN ('open','closing','closed')),
  gate TEXT NOT NULL DEFAULT 'open' CHECK (gate IN ('open','paused')),
  lifecycle_rev INTEGER NOT NULL DEFAULT 0 CHECK (lifecycle_rev >= 0),
  title TEXT NOT NULL,
  summary TEXT,
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  closed_at TEXT
);
CREATE TABLE room_member (
  room_id TEXT NOT NULL REFERENCES room(id),
  member_kind TEXT NOT NULL CHECK (member_kind IN ('user','agent')),
  member_id TEXT NOT NULL,
  joined_at TEXT NOT NULL,
  left_at TEXT
);
CREATE UNIQUE INDEX room_member_active ON room_member(room_id, member_kind, member_id)
  WHERE left_at IS NULL;
CREATE TABLE user (
  id TEXT PRIMARY KEY,
  login TEXT NOT NULL UNIQUE,
  pw_hash TEXT NOT NULL,
  pw_params TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE membership (
  project_id TEXT NOT NULL REFERENCES project(id),
  user_id TEXT NOT NULL REFERENCES user(id),
  role TEXT NOT NULL CHECK (role IN ('owner','operator','viewer')),
  PRIMARY KEY (project_id, user_id)
);
CREATE TABLE auth_session (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES user(id),
  csrf_token TEXT NOT NULL,
  expires_at TEXT NOT NULL,
  revoked_at TEXT
);
CREATE TABLE message (
  id TEXT PRIMARY KEY,
  seq INTEGER NOT NULL UNIQUE CHECK (seq > 0),
  room_id TEXT NOT NULL REFERENCES room(id),
  author_kind TEXT NOT NULL CHECK (author_kind IN ('user','agent','system')),
  author_id TEXT NOT NULL,
  body TEXT NOT NULL,
  reply_to TEXT REFERENCES message(id),
  thread_root TEXT REFERENCES message(id),
  targets_json TEXT NOT NULL,
  ask_json TEXT,
  source_out_id TEXT UNIQUE,
  created_at TEXT NOT NULL
);
CREATE TABLE attachment (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT REFERENCES room(id),
  message_id TEXT REFERENCES message(id),
  sha256 TEXT NOT NULL,
  mime TEXT NOT NULL,
  size INTEGER NOT NULL CHECK (size >= 0),
  path TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE reaction (
  message_id TEXT NOT NULL REFERENCES message(id),
  member_kind TEXT NOT NULL CHECK (member_kind IN ('user','agent')),
  member_id TEXT NOT NULL,
  emoji TEXT NOT NULL,
  created_at TEXT NOT NULL,
  PRIMARY KEY (message_id, member_kind, member_id, emoji)
);
CREATE TABLE role (
  id TEXT PRIMARY KEY,
  key TEXT NOT NULL UNIQUE,
  label TEXT NOT NULL,
  body TEXT NOT NULL,
  cap_is_lead INTEGER NOT NULL DEFAULT 0 CHECK (cap_is_lead IN (0,1)),
  cap_can_spawn INTEGER NOT NULL DEFAULT 0 CHECK (cap_can_spawn IN (0,1)),
  cap_singleton_writer INTEGER NOT NULL DEFAULT 0 CHECK (cap_singleton_writer IN (0,1))
);
CREATE TABLE team (
  id TEXT PRIMARY KEY,
  project_id TEXT REFERENCES project(id),
  name TEXT NOT NULL,
  members_json TEXT NOT NULL
);
CREATE TABLE event (
  id TEXT PRIMARY KEY,
  seq INTEGER NOT NULL UNIQUE CHECK (seq > 0),
  kind TEXT NOT NULL,
  project_id TEXT REFERENCES project(id),
  room_id TEXT REFERENCES room(id),
  agent_id TEXT,
  turn_id TEXT,
  payload_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE settings_project (
  project_id TEXT PRIMARY KEY REFERENCES project(id),
  max_live_agents INTEGER NOT NULL DEFAULT 10 CHECK (max_live_agents > 0),
  spawn_rate_per_min INTEGER NOT NULL DEFAULT 6 CHECK (spawn_rate_per_min > 0),
  auto_resume_after_clean_diagnostic INTEGER NOT NULL DEFAULT 0
    CHECK (auto_resume_after_clean_diagnostic IN (0,1))
);
`}, {2, `
CREATE INDEX message_room_seq ON message(room_id, seq);
CREATE TABLE machine (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  key_hash TEXT NOT NULL,
  approved INTEGER NOT NULL CHECK (approved IN (0,1)),
  revoked_at TEXT,
  last_seen TEXT,
  supervisor_version TEXT
);
CREATE TABLE checkout (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  canonical_path TEXT NOT NULL,
  writer_agent_id TEXT REFERENCES agent(id),
  writer_state TEXT NOT NULL DEFAULT 'none' CHECK (writer_state IN ('none','reserved','releasing')),
  UNIQUE (machine_id, canonical_path)
);
CREATE TABLE agent (
  id TEXT PRIMARY KEY,
  slug TEXT NOT NULL,
  project_id TEXT NOT NULL REFERENCES project(id),
  role_id TEXT NOT NULL REFERENCES role(id),
  recovery_block INTEGER NOT NULL DEFAULT 0 CHECK (recovery_block IN (0,1)),
  tool TEXT NOT NULL,
  variant TEXT NOT NULL,
  model TEXT NOT NULL,
  provider TEXT NOT NULL,
  machine_id TEXT NOT NULL REFERENCES machine(id),
  checkout_id TEXT NOT NULL REFERENCES checkout(id),
  key_hash TEXT NOT NULL,
  revoked_at TEXT,
  desired TEXT NOT NULL DEFAULT 'active' CHECK (desired IN ('active','not_accepting','stopped')),
  desired_rev INTEGER NOT NULL DEFAULT 0 CHECK (desired_rev >= 0),
  observed TEXT NOT NULL DEFAULT 'idle' CHECK (observed IN ('idle','in_turn','interrupting','stopped','lost')),
  generation INTEGER NOT NULL DEFAULT 0 CHECK (generation >= 0),
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (project_id, slug)
);
CREATE TABLE session (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  generation INTEGER NOT NULL CHECK (generation >= 0),
  native_session_id TEXT,
  start_mode TEXT NOT NULL CHECK (start_mode IN ('native_resume','fresh_with_history')),
  started_at TEXT NOT NULL,
  ended_at TEXT,
  UNIQUE (agent_id, generation)
);
CREATE TABLE note (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  message_id TEXT NOT NULL REFERENCES message(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  state TEXT NOT NULL CHECK (state IN ('queued','dispatched','in_turn','done','aborted','dropped','unknown')),
  wake_reason TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (agent_id, message_id)
);
CREATE TABLE turn (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  session_id TEXT NOT NULL REFERENCES session(id),
  generation INTEGER NOT NULL CHECK (generation >= 0),
  room_id TEXT NOT NULL REFERENCES room(id),
  parent_turn_id TEXT REFERENCES turn(id),
  attempt INTEGER NOT NULL CHECK (attempt >= 1),
  mode TEXT NOT NULL CHECK (mode IN ('normal','correction','diagnostic')),
  exec TEXT NOT NULL CHECK (exec IN ('pending','running','exited','killed','lost')),
  outcome TEXT NOT NULL DEFAULT 'none' CHECK (outcome IN ('none','completed','partial_failed','failed','cancelled','unknown')),
  settle TEXT NOT NULL DEFAULT 'pending' CHECK (settle IN ('pending','settled')),
  cancel_intent INTEGER NOT NULL DEFAULT 0 CHECK (cancel_intent IN (0,1)),
  terminal_event INTEGER NOT NULL DEFAULT 0 CHECK (terminal_event IN (0,1)),
  report_json TEXT,
  policy_json TEXT,
  started_at TEXT,
  ended_at TEXT
);
CREATE UNIQUE INDEX turn_one_active_per_agent ON turn(agent_id)
  WHERE exec IN ('pending','running');
CREATE TABLE turn_note (
  turn_id TEXT NOT NULL REFERENCES turn(id),
  note_id TEXT NOT NULL REFERENCES note(id),
  PRIMARY KEY (turn_id, note_id)
);
CREATE TABLE outbox (
  id TEXT PRIMARY KEY,
  turn_id TEXT NOT NULL REFERENCES turn(id),
  answer_rev INTEGER NOT NULL CHECK (answer_rev >= 0),
  idx INTEGER NOT NULL CHECK (idx >= 0),
  agent_id TEXT NOT NULL REFERENCES agent(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  body TEXT NOT NULL,
  reply_to TEXT REFERENCES message(id),
  thread_root TEXT REFERENCES message(id),
  ask_json TEXT,
  attachments_json TEXT,
  digest TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('proposed','validated','invalid','committed','held','superseded')),
  held_reason TEXT CHECK (held_reason IN ('invalid_after_correction','room_closed','not_member','stale_generation','correction_unavailable')),
  dedupe_key TEXT NOT NULL UNIQUE,
  UNIQUE (turn_id, answer_rev, idx)
);
CREATE TABLE receipt (
  id TEXT PRIMARY KEY,
  turn_id TEXT NOT NULL REFERENCES turn(id),
  answer_rev INTEGER NOT NULL CHECK (answer_rev >= 0),
  digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (turn_id, answer_rev)
);
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('spawn','control','inbox_answer','recovery_decision')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind, actor_id, kind, key)
);
CREATE TABLE inbox_item (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  message_id TEXT REFERENCES message(id),
  turn_id TEXT REFERENCES turn(id),
  agent_id TEXT REFERENCES agent(id),
  requester_kind TEXT NOT NULL,
  requester_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('question','approval','recovery','delivery_failed')),
  options_json TEXT,
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','resolved','withdrawn')),
  rev INTEGER NOT NULL DEFAULT 0 CHECK (rev >= 0),
  answer_message_id TEXT REFERENCES message(id),
  resolved_by TEXT,
  resolved_at TEXT,
  created_at TEXT NOT NULL
);
CREATE TABLE usage_record (
  id TEXT PRIMARY KEY,
  source_event_id TEXT NOT NULL UNIQUE,
  turn_id TEXT NOT NULL REFERENCES turn(id),
  agent_id TEXT NOT NULL REFERENCES agent(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  project_id TEXT NOT NULL REFERENCES project(id),
  tokens_in INTEGER,
  tokens_out INTEGER,
  context_used INTEGER,
  context_window INTEGER,
  cost_est REAL,
  source TEXT NOT NULL CHECK (source IN ('measured','estimated','unavailable')),
  created_at TEXT NOT NULL
);
CREATE TABLE provider_account (
  id TEXT PRIMARY KEY,
  tool TEXT NOT NULL,
  machine_id TEXT NOT NULL REFERENCES machine(id),
  label TEXT NOT NULL,
  owner_user_id TEXT NOT NULL REFERENCES user(id)
);
` + legacyTimestampUpdates()}, {3, `
ALTER TABLE auth_session ADD COLUMN token_hash TEXT;
CREATE UNIQUE INDEX auth_session_token_hash ON auth_session(token_hash);
`}, {4, `
ALTER TABLE machine ADD COLUMN journal_id TEXT;
`}, {5, `
ALTER TABLE machine ADD COLUMN capabilities_json TEXT NOT NULL DEFAULT '[]';
`}, {6, `
CREATE TABLE dispatch_switch_gate (
  machine_id TEXT NOT NULL REFERENCES machine(id),
  tool TEXT NOT NULL,
  gate TEXT NOT NULL CHECK (gate IN ('open','paused')),
  PRIMARY KEY (machine_id, tool)
);
`}, {7, `
INSERT OR IGNORE INTO role(id,key,label,body,cap_is_lead,cap_can_spawn,cap_singleton_writer)
VALUES
 ('role_lead_default','lead','Lead','Coordinate the room, delegate bounded work, and report decisions and progress.',1,1,0),
 ('role_worker_default','worker','Worker','Complete assigned work and report concrete results to the room.',0,0,1),
 ('role_reviewer_default','reviewer','Reviewer','Review assigned work and report findings with evidence.',0,0,0);
`}, {8, `
ALTER TABLE session ADD COLUMN native_session_started_at TEXT;
`}, {9, `
CREATE TABLE agent_switch (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id) ON DELETE CASCADE,
  room_id TEXT NOT NULL REFERENCES room(id),
  tool TEXT NOT NULL,
  variant TEXT NOT NULL,
  model TEXT NOT NULL,
  provider TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('draining','starting','failed')),
  error TEXT NOT NULL DEFAULT '',
  requested_at TEXT NOT NULL
);
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('spawn','control','switch','inbox_answer','recovery_decision')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind, actor_id, kind, key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
`}, {10, `
ALTER TABLE role ADD COLUMN project_id TEXT REFERENCES project(id);
ALTER TABLE role ADD COLUMN role_key TEXT NOT NULL DEFAULT '';
ALTER TABLE role ADD COLUMN emoji TEXT NOT NULL DEFAULT '';
ALTER TABLE role ADD COLUMN cardinality TEXT NOT NULL DEFAULT 'multi'
  CHECK (cardinality IN ('multi','singleton'));
ALTER TABLE role ADD COLUMN rev INTEGER NOT NULL DEFAULT 0;
UPDATE role SET role_key=key;
UPDATE role SET emoji=CASE role_key WHEN 'lead' THEN '🧭'
  WHEN 'worker' THEN '🛠️' WHEN 'reviewer' THEN '🔎' ELSE '' END;
UPDATE role SET cardinality='singleton' WHERE role_key='lead';
CREATE UNIQUE INDEX role_global_key ON role(role_key) WHERE project_id IS NULL;
CREATE UNIQUE INDEX role_project_key ON role(project_id,role_key)
  WHERE project_id IS NOT NULL;
INSERT INTO role(id,key,label,body,cap_is_lead,cap_can_spawn,
  cap_singleton_writer,project_id,role_key,emoji,cardinality)
SELECT 'role_lead_' || p.id, 'lead@' || p.id, 'Lead',
  p.lead_instructions, 1, 1, 0, p.id, 'lead', '🧭', 'singleton'
FROM project p WHERE trim(p.lead_instructions)<>'';
ALTER TABLE team ADD COLUMN rev INTEGER NOT NULL DEFAULT 0;
ALTER TABLE team ADD COLUMN created_at TEXT NOT NULL DEFAULT '';
ALTER TABLE team ADD COLUMN updated_at TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX team_global_name ON team(name) WHERE project_id IS NULL;
CREATE UNIQUE INDEX team_project_name ON team(project_id,name)
  WHERE project_id IS NOT NULL;
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','switch','inbox_answer','recovery_decision')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
`}, {11, `
ALTER TABLE project ADD COLUMN control_desired TEXT NOT NULL DEFAULT 'active'
  CHECK (control_desired IN ('active','paused','stopped'));
ALTER TABLE room ADD COLUMN control_desired TEXT NOT NULL DEFAULT 'active'
  CHECK (control_desired IN ('active','paused','stopped'));
ALTER TABLE room ADD COLUMN gate_rev INTEGER NOT NULL DEFAULT 0 CHECK (gate_rev >= 0);
CREATE TABLE scope_control_agent (
  scope_kind TEXT NOT NULL CHECK (scope_kind IN ('room','project')),
  scope_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  restore_desired TEXT NOT NULL CHECK (restore_desired IN ('active','not_accepting')),
  bulk_desired TEXT NOT NULL CHECK (bulk_desired IN ('not_accepting','stopped')),
  bulk_rev INTEGER NOT NULL,
  PRIMARY KEY (scope_kind,scope_id,agent_id)
);
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
`}, {12, `
ALTER TABLE role ADD COLUMN deleted_at TEXT;
DROP INDEX role_global_key;
DROP INDEX role_project_key;
CREATE UNIQUE INDEX role_global_key ON role(role_key)
  WHERE project_id IS NULL AND deleted_at IS NULL;
CREATE UNIQUE INDEX role_project_key ON role(project_id,role_key)
  WHERE project_id IS NOT NULL AND deleted_at IS NULL;
`}, {13, `
CREATE TABLE usage_limit (
  scope_kind TEXT NOT NULL CHECK (scope_kind IN ('room','project')),
  scope_id TEXT NOT NULL,
  daily_cost_cap REAL CHECK (daily_cost_cap IS NULL OR daily_cost_cap > 0),
  daily_turn_cap INTEGER CHECK (daily_turn_cap IS NULL OR daily_turn_cap > 0),
  rev INTEGER NOT NULL DEFAULT 0 CHECK (rev >= 0),
  PRIMARY KEY (scope_kind,scope_id)
);
CREATE TABLE usage_limit_day (
  scope_kind TEXT NOT NULL CHECK (scope_kind IN ('room','project')),
  scope_id TEXT NOT NULL,
  day_start TEXT NOT NULL,
  tz TEXT NOT NULL,
  warned INTEGER NOT NULL DEFAULT 0 CHECK (warned IN (0,1)),
  limited INTEGER NOT NULL DEFAULT 0 CHECK (limited IN (0,1)),
  paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0,1)),
  continued INTEGER NOT NULL DEFAULT 0 CHECK (continued IN (0,1)),
  abandoned INTEGER NOT NULL DEFAULT 0 CHECK (abandoned IN (0,1)),
  rolled_over INTEGER NOT NULL DEFAULT 0 CHECK (rolled_over IN (0,1)),
  override_cost REAL,
  override_turns INTEGER,
  PRIMARY KEY (scope_kind,scope_id,day_start)
);
ALTER TABLE inbox_item RENAME TO inbox_item_old;
CREATE TABLE inbox_item (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  message_id TEXT REFERENCES message(id),
  turn_id TEXT REFERENCES turn(id),
  agent_id TEXT REFERENCES agent(id),
  requester_kind TEXT NOT NULL,
  requester_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('question','approval','recovery','delivery_failed','usage_info','usage_limit')),
  options_json TEXT,
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','resolved','withdrawn')),
  rev INTEGER NOT NULL DEFAULT 0 CHECK (rev >= 0),
  answer_message_id TEXT REFERENCES message(id),
  resolved_by TEXT,
  resolved_at TEXT,
  created_at TEXT NOT NULL
);
INSERT INTO inbox_item SELECT * FROM inbox_item_old;
DROP TABLE inbox_item_old;
`}, {14, `
ALTER TABLE agent ADD COLUMN home_room_id TEXT REFERENCES room(id);
CREATE INDEX agent_home_room ON agent(home_room_id);
UPDATE agent SET home_room_id=(SELECT e.room_id FROM event e
  WHERE e.agent_id=agent.id AND e.kind='agent_spawn_requested' AND e.room_id IS NOT NULL
  ORDER BY e.seq LIMIT 1);
UPDATE agent SET home_room_id=(SELECT m.room_id FROM room_member m JOIN room r ON r.id=m.room_id
  WHERE m.member_kind='agent' AND m.member_id=agent.id AND r.kind!='dm'
  ORDER BY m.joined_at,m.rowid LIMIT 1) WHERE home_room_id IS NULL;
ALTER TABLE scope_control_agent ADD COLUMN hold_desired TEXT NOT NULL DEFAULT 'not_accepting'
  CHECK (hold_desired IN ('not_accepting','stopped'));
UPDATE scope_control_agent SET hold_desired=bulk_desired;
CREATE TABLE scope_control_failure (
  scope_kind TEXT NOT NULL CHECK (scope_kind IN ('room','project')),
  scope_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  action TEXT NOT NULL CHECK (action IN ('pause','stop')),
  error TEXT NOT NULL,
  attempted_at TEXT NOT NULL,
  PRIMARY KEY (scope_kind,scope_id,agent_id)
);
`}, {15, `
ALTER TABLE machine ADD COLUMN is_host INTEGER NOT NULL DEFAULT 0 CHECK (is_host IN (0,1));
UPDATE machine SET is_host=1 WHERE id=(SELECT id FROM machine ORDER BY rowid LIMIT 1);
CREATE UNIQUE INDEX machine_one_host ON machine(is_host) WHERE is_host=1;
CREATE TABLE machine_pairing (
  token_hash TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  created_by TEXT NOT NULL REFERENCES user(id),
  expires_at TEXT NOT NULL,
  redeemed_at TEXT,
  machine_id TEXT REFERENCES machine(id)
);
CREATE TABLE project_machine_folder (
  project_id TEXT NOT NULL REFERENCES project(id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  folder TEXT NOT NULL,
  PRIMARY KEY (project_id,machine_id)
);
ALTER TABLE agent_switch ADD COLUMN machine_id TEXT REFERENCES machine(id);
ALTER TABLE agent_switch ADD COLUMN checkout_path TEXT;
`}, {16, `
ALTER TABLE settings_project ADD COLUMN memory_enabled INTEGER NOT NULL DEFAULT 0
  CHECK (memory_enabled IN (0,1));
CREATE TABLE project_memory (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  body TEXT NOT NULL,
  rev INTEGER NOT NULL DEFAULT 1 CHECK (rev > 0),
  author_kind TEXT NOT NULL CHECK (author_kind IN ('user','agent')),
  author_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX project_memory_scope ON project_memory(project_id,created_at,id);
CREATE TABLE task_note (
  id TEXT PRIMARY KEY,
  room_id TEXT NOT NULL REFERENCES room(id),
  body TEXT NOT NULL,
  rev INTEGER NOT NULL DEFAULT 1 CHECK (rev > 0),
  author_kind TEXT NOT NULL CHECK (author_kind IN ('user','agent')),
  author_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX task_note_scope ON task_note(room_id,created_at,id);
`}, {17, `
ALTER TABLE machine ADD COLUMN harnesses_json TEXT NOT NULL DEFAULT '[]';
CREATE TABLE machine_harness_setting (
  machine_id TEXT NOT NULL REFERENCES machine(id),
  tool TEXT NOT NULL,
  variant TEXT NOT NULL,
  enabled INTEGER NOT NULL CHECK (enabled IN (0,1)),
  override_path TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (machine_id,tool,variant)
);
CREATE TABLE machine_harness_activity (
  id TEXT PRIMARY KEY,
  machine_id TEXT NOT NULL REFERENCES machine(id),
  tool TEXT NOT NULL,
  variant TEXT NOT NULL,
  actor TEXT NOT NULL,
  old_enabled INTEGER NOT NULL,
  new_enabled INTEGER NOT NULL,
  old_path TEXT NOT NULL,
  new_path TEXT NOT NULL,
  created_at TEXT NOT NULL
);
`}, {18, `
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision','room_create','room_close')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
UPDATE role SET body='You are the project lead. Coordinate work through room messages and the agent toolbox; do not implement the requested task yourself. When a human brings a new request to the project home room: (1) create a task room with create_room; (2) call list_teams and ask the human in that task room which saved team to use, using a structured question with options equal to the available team names so the question appears in the inbox. If no teams are saved, ask the human to save one before spawning. (3) Once answered, call spawn_agent with the chosen team and the task room ID, then post a clear assignment in the task room. Follow worker updates and handoffs there, resolve blockers with the human, and keep the work moving. When the team finishes, post a concise outcome and next steps in the project home room, then call close_room on the task room using its current lifecycle_rev. Do not close the room while work or a human question is still open.'
WHERE id='role_lead_default' AND body='Coordinate the room, delegate bounded work, and report decisions and progress.';
`}, {19, `
UPDATE role SET body=body || ' After create_room succeeds, keep working in the same turn: call list_teams and return a structured question message in the new room. The returned room ID is valid even though context.rooms was captured before creation. Set ask to {"kind":"question","text":"Which saved team should take this task?","options":["each available team name"],"free_text":false}; replace the example option with the names from list_teams. A plain text question does not create an inbox item. If a tool fails, tell the human in a room message what is blocked. Never end with an empty messages array after creating a task room.'
WHERE id='role_lead_default' AND body='You are the project lead. Coordinate work through room messages and the agent toolbox; do not implement the requested task yourself. When a human brings a new request to the project home room: (1) create a task room with create_room; (2) call list_teams and ask the human in that task room which saved team to use, using a structured question with options equal to the available team names so the question appears in the inbox. If no teams are saved, ask the human to save one before spawning. (3) Once answered, call spawn_agent with the chosen team and the task room ID, then post a clear assignment in the task room. Follow worker updates and handoffs there, resolve blockers with the human, and keep the work moving. When the team finishes, post a concise outcome and next steps in the project home room, then call close_room on the task room using its current lifecycle_rev. Do not close the room while work or a human question is still open.';
`}, {20, `
CREATE TABLE provider_limit (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id),
  turn_id TEXT NOT NULL REFERENCES turn(id),
  detected_at TEXT NOT NULL,
  reset_at TEXT,
  tool TEXT NOT NULL CHECK (tool IN ('claude','codex'))
);
CREATE TABLE provider_limit_retry (
  note_id TEXT PRIMARY KEY REFERENCES note(id),
  source_turn_id TEXT NOT NULL REFERENCES turn(id),
  caution INTEGER NOT NULL CHECK (caution IN (0,1))
);
`}, {21, `
CREATE TABLE snippet (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES user(id),
  name TEXT NOT NULL,
  body TEXT NOT NULL,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX snippet_user_name ON snippet(user_id, name);
`}, {22, `
ALTER TABLE attachment ADD COLUMN filename TEXT NOT NULL DEFAULT '';
`}, {23, `
CREATE TABLE schedule (
  id TEXT PRIMARY KEY,
  room_id TEXT NOT NULL REFERENCES room(id),
  project_id TEXT NOT NULL REFERENCES project(id),
  creator_kind TEXT NOT NULL CHECK (creator_kind IN ('user','agent')),
  creator_id TEXT NOT NULL,
  target_agent_id TEXT REFERENCES agent(id),
  target_lead INTEGER NOT NULL CHECK (target_lead IN (0,1)),
  body TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('once','interval','daily','weekly')),
  timezone TEXT NOT NULL,
  interval_seconds INTEGER NOT NULL DEFAULT 0,
  local_time TEXT NOT NULL DEFAULT '',
  weekday INTEGER NOT NULL DEFAULT -1,
  enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  next_run_at TEXT NOT NULL,
  last_outcome TEXT NOT NULL DEFAULT '',
  last_reason TEXT NOT NULL DEFAULT '',
  last_run_at TEXT,
  rev INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  CHECK ((target_agent_id IS NULL) = target_lead)
);
CREATE INDEX schedule_due ON schedule(enabled,next_run_at);
CREATE TABLE schedule_run (
  schedule_id TEXT NOT NULL REFERENCES schedule(id) ON DELETE CASCADE,
  due_at TEXT NOT NULL,
  processed_at TEXT NOT NULL,
  outcome TEXT NOT NULL CHECK (outcome IN ('delivered','skipped')),
  reason TEXT NOT NULL DEFAULT '',
  message_id TEXT REFERENCES message(id),
  PRIMARY KEY (schedule_id,due_at)
);
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision','room_create','room_close','schedule_create')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
`}, {24, `
CREATE TABLE project_machine_allowed (
  project_id TEXT NOT NULL REFERENCES project(id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  approved_by TEXT NOT NULL REFERENCES user(id),
  approved_at TEXT NOT NULL,
  PRIMARY KEY (project_id,machine_id)
);
INSERT INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at)
SELECT p.id,m.id,(SELECT user_id FROM membership WHERE project_id=p.id AND role='owner' ORDER BY user_id LIMIT 1),datetime('now')
FROM project p JOIN machine m ON m.is_host=1 AND m.approved=1 AND m.revoked_at IS NULL
WHERE EXISTS(SELECT 1 FROM membership WHERE project_id=p.id AND role='owner');
INSERT OR IGNORE INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at)
SELECT DISTINCT a.project_id,a.machine_id,
  (SELECT user_id FROM membership WHERE project_id=a.project_id AND role='owner' ORDER BY user_id LIMIT 1),datetime('now')
FROM agent a JOIN checkout c ON c.id=a.checkout_id
JOIN project_machine_folder f ON f.project_id=a.project_id AND f.machine_id=a.machine_id
JOIN machine m ON m.id=a.machine_id AND m.approved=1 AND m.revoked_at IS NULL
WHERE EXISTS(SELECT 1 FROM membership WHERE project_id=a.project_id AND role='owner')
  AND (c.canonical_path=f.folder OR substr(c.canonical_path,1,length(f.folder)+1)=f.folder||'/');
CREATE TABLE agent_boundary_grant (
  agent_id TEXT NOT NULL REFERENCES agent(id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  canonical_path TEXT NOT NULL,
  approved_by TEXT NOT NULL REFERENCES user(id),
  approved_at TEXT NOT NULL,
  PRIMARY KEY (agent_id,machine_id,canonical_path)
);
CREATE TABLE boundary_pending (
  inbox_id TEXT PRIMARY KEY REFERENCES inbox_item(id),
  agent_id TEXT NOT NULL REFERENCES agent(id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  canonical_path TEXT NOT NULL,
  operation TEXT NOT NULL CHECK (operation IN ('spawn','switch','reactivate')),
  mapped_root TEXT NOT NULL DEFAULT '',
  requested_by_kind TEXT NOT NULL CHECK (requested_by_kind IN ('user','agent')),
  requested_by_id TEXT NOT NULL,
  prior_desired TEXT NOT NULL DEFAULT 'active' CHECK (prior_desired IN ('active','not_accepting')),
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','resolved','withdrawn')),
  created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX boundary_pending_agent ON boundary_pending(agent_id) WHERE state='open';
`}, {25, `
ALTER TABLE message ADD COLUMN legacy_payload_json TEXT;
ALTER TABLE message ADD COLUMN legacy_author_label TEXT;
ALTER TABLE attachment ADD COLUMN legacy_metadata_json TEXT;
ALTER TABLE project_memory ADD COLUMN source_message_id TEXT REFERENCES message(id);
ALTER TABLE project_memory ADD COLUMN legacy_source_message_id INTEGER;
ALTER TABLE project_memory ADD COLUMN legacy_payload_json TEXT;
CREATE TABLE global_memory (
  id TEXT PRIMARY KEY,
  scope TEXT NOT NULL CHECK (scope IN ('user_profile','agent_shared_notes')),
  scope_key TEXT NOT NULL,
  body TEXT NOT NULL,
  rev INTEGER NOT NULL CHECK (rev > 0),
  author_kind TEXT NOT NULL CHECK (author_kind IN ('user','agent')),
  author_id TEXT NOT NULL,
  source_message_id TEXT REFERENCES message(id),
  legacy_source_message_id INTEGER,
  legacy_payload_json TEXT,
  active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0,1)),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX global_memory_scope ON global_memory(scope,scope_key,created_at,id);
CREATE TABLE legacy_import_source (
  source_key TEXT PRIMARY KEY,
  map_digest TEXT NOT NULL,
  message_high_water INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE legacy_import_map (
  source_key TEXT NOT NULL REFERENCES legacy_import_source(source_key),
  entity_kind TEXT NOT NULL,
  old_id TEXT NOT NULL,
  new_id TEXT NOT NULL,
  PRIMARY KEY (source_key,entity_kind,old_id),
  UNIQUE (entity_kind,new_id)
);
CREATE TABLE legacy_room_member (
  room_id TEXT NOT NULL REFERENCES room(id),
  legacy_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('user','agent')),
  label TEXT NOT NULL,
  PRIMARY KEY (room_id,legacy_id)
);
CREATE TABLE legacy_room (
  room_id TEXT PRIMARY KEY REFERENCES room(id),
  data_json TEXT NOT NULL
);
`}, {26, `
CREATE TABLE room_worktree (
  room_id TEXT PRIMARY KEY REFERENCES room(id),
  base_ref TEXT NOT NULL,
  base_commit TEXT NOT NULL DEFAULT '',
  branch_name TEXT NOT NULL,
  relative_path TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('pending','ready','failed','preserved','removed')),
  cleanup_reason TEXT NOT NULL DEFAULT '',
  dirty_base_count INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE room_worktree_instance (
  room_id TEXT NOT NULL REFERENCES room_worktree(room_id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  canonical_path TEXT NOT NULL,
  base_commit TEXT NOT NULL DEFAULT '',
  dirty_base_count INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL CHECK (state IN ('ready','failed','preserved','removed')),
  reason TEXT NOT NULL DEFAULT '',
  updated_at TEXT NOT NULL,
  PRIMARY KEY (room_id,machine_id)
);
`}, {27, `
ALTER TABLE message ADD COLUMN visual_plan_json TEXT;
ALTER TABLE message ADD COLUMN appendix_pages_json TEXT;
ALTER TABLE outbox ADD COLUMN visual_plan_json TEXT;
ALTER TABLE outbox ADD COLUMN appendix_pages_json TEXT;
UPDATE role SET body=body || ' Use visual_plan blocks for clear plans, diffs, diagrams, and review summaries; place long Markdown detail in appendix_pages so it appears under a collapsed Full plan.'
WHERE id='role_lead_default' AND body='Coordinate the room, delegate bounded work, and report decisions and progress.';
`}, {28, `
CREATE TABLE machine_launcher (
  id TEXT PRIMARY KEY,
  machine_id TEXT NOT NULL REFERENCES machine(id),
  tool TEXT NOT NULL,
  name TEXT NOT NULL,
  command TEXT NOT NULL,
  args_json TEXT NOT NULL DEFAULT '[]',
  env_refs_json TEXT NOT NULL DEFAULT '{}',
  enabled INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0,1)),
  containerized INTEGER NOT NULL DEFAULT 0 CHECK (containerized IN (0,1)),
  agent_server_url TEXT NOT NULL DEFAULT '',
  path_maps_json TEXT NOT NULL DEFAULT '[]',
  visible_roots_json TEXT NOT NULL DEFAULT '[]',
  supports_toolbox INTEGER NOT NULL DEFAULT 1 CHECK (supports_toolbox IN (0,1)),
  preset INTEGER NOT NULL DEFAULT 0 CHECK (preset IN (0,1)),
  UNIQUE(machine_id,tool,name)
);
CREATE TABLE machine_launcher_activity (
  id TEXT PRIMARY KEY,
  machine_id TEXT NOT NULL REFERENCES machine(id),
  launcher_id TEXT,
  actor TEXT NOT NULL,
  action TEXT NOT NULL,
  before_json TEXT,
  after_json TEXT,
  created_at TEXT NOT NULL
);
ALTER TABLE agent ADD COLUMN launcher_id TEXT REFERENCES machine_launcher(id);
ALTER TABLE agent_switch ADD COLUMN launcher_id TEXT REFERENCES machine_launcher(id);
CREATE INDEX agent_launcher_active ON agent(launcher_id,desired,observed);
INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled,containerized,supports_toolbox,preset)
SELECT 'mln_' || lower(hex(randomblob(16))), m.id, t.tool, t.name,
       COALESCE(NULLIF(h.override_path,''),t.command),
       CASE WHEN t.name='native' THEN 0 ELSE COALESCE(h.enabled,1) END,
       t.containerized, t.supports_toolbox, 1
FROM machine m CROSS JOIN (
  SELECT 'claude' tool,'native' name,'claude' command,0 containerized,1 supports_toolbox
  UNION ALL SELECT 'claude','harness-docker','claude-docker',1,1
  UNION ALL SELECT 'codex','native','codex',0,1
  UNION ALL SELECT 'codex','harness-docker','codex-docker',1,1
  UNION ALL SELECT 'pi','native','pi',0,1
  UNION ALL SELECT 'pi','harness-docker','pi-docker',1,0
) t LEFT JOIN machine_harness_setting h ON h.machine_id=m.id AND h.tool=t.tool
  AND h.variant=CASE WHEN t.name='native' THEN 'native' ELSE 'docker' END;
UPDATE agent SET launcher_id=(SELECT l.id FROM machine_launcher l WHERE l.machine_id=agent.machine_id
  AND l.tool=agent.tool AND l.name=CASE WHEN agent.variant='docker' THEN 'harness-docker' ELSE agent.variant END)
WHERE agent.tool IN ('claude','codex','pi');
UPDATE agent_switch SET launcher_id=(SELECT l.id FROM machine_launcher l
  WHERE l.machine_id=COALESCE(agent_switch.machine_id,(SELECT machine_id FROM agent WHERE id=agent_switch.agent_id))
  AND l.tool=agent_switch.tool
  AND l.name=CASE WHEN agent_switch.variant='docker' THEN 'harness-docker' ELSE agent_switch.variant END)
WHERE agent_switch.tool IN ('claude','codex','pi');
UPDATE team SET members_json=COALESCE((SELECT json_group_array(json_set(member.value,'$.launcher_name',
  CASE json_extract(member.value,'$.variant') WHEN 'docker' THEN 'harness-docker'
  ELSE json_extract(member.value,'$.variant') END)) FROM json_each(team.members_json) member), '[]')
WHERE json_valid(members_json);
`}, {29, `
ALTER TABLE room ADD COLUMN memory_enabled INTEGER CHECK (memory_enabled IS NULL OR memory_enabled=0);
`}, {30, `
UPDATE role SET body=body || ' Use visual_plan blocks to make plans, diffs, diagrams, and review summaries easier to scan. Put long Markdown detail in appendix_pages. Always put the substantive decisions, evidence, and next actions in the message body too; agents receive visual blocks as bounded text.'
WHERE id='role_lead_default'
  AND body LIKE 'You are the project lead. Coordinate work through room messages and the agent toolbox; do not implement the requested task yourself.%Never end with an empty messages array after creating a task room.'
  AND instr(body,'Always put the substantive decisions')=0;
UPDATE role SET body=body || ' Put the substantive decisions, evidence, and next actions in the message body. visual_plan and appendix_pages only add display structure; agents receive them as bounded text.'
WHERE (id='role_worker_default' AND body='Complete assigned work and report concrete results to the room.')
   OR (id='role_reviewer_default' AND body='Review assigned work and report findings with evidence.');
`}, {31, `
CREATE TABLE legacy_import_choice (
  source_key TEXT NOT NULL REFERENCES legacy_import_source(source_key),
  entity_kind TEXT NOT NULL,
  old_id TEXT NOT NULL,
  choice_json TEXT NOT NULL,
  PRIMARY KEY (source_key,entity_kind,old_id)
);
CREATE TABLE legacy_import_config (
  source_key TEXT PRIMARY KEY REFERENCES legacy_import_source(source_key),
  map_json TEXT NOT NULL
);
`}, {32, roleDefaultsMigration()}, {33, `
ALTER TABLE message ADD COLUMN needs_attention INTEGER NOT NULL DEFAULT 0 CHECK (needs_attention IN (0,1));
ALTER TABLE message ADD COLUMN proposed_answers_json TEXT;
ALTER TABLE message ADD COLUMN open_questions_json TEXT;
ALTER TABLE outbox ADD COLUMN needs_attention INTEGER NOT NULL DEFAULT 0 CHECK (needs_attention IN (0,1));
ALTER TABLE outbox ADD COLUMN proposed_answers_json TEXT;
ALTER TABLE outbox ADD COLUMN open_questions_json TEXT;
`}, {34, `
ALTER TABLE user ADD COLUMN disabled_at TEXT;
CREATE TABLE user_invite (
  id TEXT PRIMARY KEY,
  token_hash TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL CHECK (kind IN ('join','reset')),
  project_id TEXT REFERENCES project(id),
  role TEXT CHECK (role IN ('owner','operator','viewer')),
  target_user_id TEXT REFERENCES user(id),
  created_by TEXT NOT NULL REFERENCES user(id),
  expires_at TEXT NOT NULL,
  used_at TEXT,
  created_at TEXT NOT NULL,
  CHECK ((kind='join' AND project_id IS NOT NULL AND role IS NOT NULL AND target_user_id IS NULL)
    OR (kind='reset' AND project_id IS NULL AND role IS NULL AND target_user_id IS NOT NULL))
);
CREATE INDEX user_invite_expiry ON user_invite(expires_at) WHERE used_at IS NULL;
`}, {35, roleFollowupMigration()}, {36, `
CREATE TABLE room_view_preference (
  user_id TEXT NOT NULL REFERENCES user(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  hidden INTEGER NOT NULL DEFAULT 0 CHECK (hidden IN (0,1)),
  pinned INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0,1)),
  PRIMARY KEY (user_id, room_id)
);
`}, {37, `
CREATE TABLE macro (
  key TEXT PRIMARY KEY,
  body TEXT NOT NULL
);
`}, {38, `
ALTER TABLE project_memory ADD COLUMN active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0,1));
UPDATE project_memory SET active=0 WHERE legacy_payload_json IS NOT NULL;
`}, {39, `
CREATE INDEX message_room_thread_seq ON message(room_id, thread_root, seq);
`}, {40, `
CREATE TABLE macro_default_seen (
  key TEXT PRIMARY KEY
);
`}, {41, `
CREATE TABLE spawn_model (
  tool TEXT NOT NULL CHECK (tool IN ('claude','codex','pi')),
  model_id TEXT NOT NULL,
  label TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY (tool, model_id)
);
INSERT INTO spawn_model(tool,model_id,label,position) VALUES
  ('claude','haiku','Haiku',0),
  ('claude','sonnet','Sonnet',1),
  ('claude','opus','Opus',2),
  ('codex','gpt-6-sol','GPT-6 Sol',0),
  ('codex','gpt-6-luna','GPT-6 Luna',1),
  ('codex','gpt-6-astra','GPT-6 Astra',2),
  ('pi','ollama-cloud/gemma4:31b','Gemma 4 31B',0);
`}, {42, `
SELECT 1;
`}, {43, `
CREATE TABLE room_read_cursor (
  user_id TEXT NOT NULL REFERENCES user(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  last_read_seq INTEGER NOT NULL CHECK (last_read_seq >= 0),
  PRIMARY KEY (user_id, room_id)
);
INSERT INTO room_read_cursor(user_id, room_id, last_read_seq)
SELECT mb.user_id, r.id, COALESCE((SELECT MAX(m.seq) FROM message m WHERE m.room_id=r.id), 0)
FROM membership mb JOIN room r ON r.project_id=mb.project_id
WHERE r.kind!='dm'
UNION
SELECT rm.member_id, r.id, COALESCE((SELECT MAX(m.seq) FROM message m WHERE m.room_id=r.id), 0)
FROM room_member rm JOIN room r ON r.id=rm.room_id
WHERE r.kind='dm' AND rm.member_kind='user' AND rm.left_at IS NULL;
`}, {44, `
CREATE TABLE sound (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  ext TEXT NOT NULL CHECK (ext IN ('mp3','wav')),
  size INTEGER NOT NULL CHECK (size > 0),
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL
);
`}, {45, `
CREATE INDEX event_room_seq ON event(room_id, seq) WHERE room_id IS NOT NULL;
`}, {46, `
CREATE TABLE provider_limit_new (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id),
  turn_id TEXT NOT NULL REFERENCES turn(id),
  detected_at TEXT NOT NULL,
  reset_at TEXT,
  tool TEXT NOT NULL CHECK (tool IN ('claude','codex','pi','opencode'))
);
INSERT INTO provider_limit_new(agent_id,turn_id,detected_at,reset_at,tool)
SELECT agent_id,turn_id,detected_at,reset_at,tool FROM provider_limit;
DROP TABLE provider_limit;
ALTER TABLE provider_limit_new RENAME TO provider_limit;
`}, {47, `
CREATE TABLE spawn_model_new (
  tool TEXT NOT NULL CHECK (tool IN ('claude','codex','pi','opencode')),
  model_id TEXT NOT NULL,
  label TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY (tool, model_id)
);
INSERT INTO spawn_model_new(tool,model_id,label,position) SELECT tool,model_id,label,position FROM spawn_model;
INSERT INTO spawn_model_new(tool,model_id,label,position) VALUES ('opencode','ollama-cloud/gemma4:31b','Gemma 4 31B',0);
DROP TABLE spawn_model;
ALTER TABLE spawn_model_new RENAME TO spawn_model;
INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled,containerized,supports_toolbox,preset)
SELECT 'mln_' || lower(hex(randomblob(16))), m.id, 'opencode', 'native', 'opencode', 0, 0, 1, 1
FROM machine m
WHERE NOT EXISTS (SELECT 1 FROM machine_launcher l WHERE l.machine_id=m.id AND l.tool='opencode' AND l.name='native');
`}, {48, `
CREATE TABLE quota_switcher_config (
  tool TEXT PRIMARY KEY CHECK (tool IN ('claude','codex')),
  config_json TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE quota_switcher_state (
  tool TEXT PRIMARY KEY CHECK (tool IN ('claude','codex')),
  state_json TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE TABLE quota_switcher_decision (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  tool TEXT NOT NULL CHECK (tool IN ('claude','codex')),
  at TEXT NOT NULL,
  decision_json TEXT NOT NULL
);
CREATE INDEX quota_switcher_decision_tool ON quota_switcher_decision(tool, id);
`}, {49, `
CREATE TABLE global_setting (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
`}, {50, `
ALTER TABLE message ADD COLUMN author_harness TEXT NOT NULL DEFAULT '';
ALTER TABLE message ADD COLUMN author_model TEXT NOT NULL DEFAULT '';
-- Messages imported by an earlier build kept the raw v1 message in legacy_payload_json. Move what v2 has
-- native columns for into them before the column goes, so nothing the old import carried is lost.
UPDATE message SET
  author_harness=COALESCE(json_extract(legacy_payload_json,'$.from_harness'),''),
  author_model=COALESCE(json_extract(legacy_payload_json,'$.from_model'),''),
  needs_attention=CASE WHEN json_extract(legacy_payload_json,'$.needs_human_attention') IN (1,'true') THEN 1 ELSE 0 END,
  proposed_answers_json=CASE WHEN json_type(legacy_payload_json,'$.proposed_answers')='array' AND json_array_length(legacy_payload_json,'$.proposed_answers')>0
    THEN json_extract(legacy_payload_json,'$.proposed_answers') ELSE proposed_answers_json END,
  open_questions_json=CASE WHEN json_type(legacy_payload_json,'$.open_questions') IN ('array','object')
    THEN json_extract(legacy_payload_json,'$.open_questions') ELSE open_questions_json END,
  visual_plan_json=CASE WHEN json_type(legacy_payload_json,'$.visual_plan') IN ('array','object')
    THEN json_extract(legacy_payload_json,'$.visual_plan') ELSE visual_plan_json END,
  appendix_pages_json=CASE WHEN json_type(legacy_payload_json,'$.appendix_pages') IN ('array','object')
    THEN json_extract(legacy_payload_json,'$.appendix_pages') ELSE appendix_pages_json END
WHERE legacy_payload_json IS NOT NULL AND json_valid(legacy_payload_json);
-- A human nobody mapped was stored as an agent called legacy:<name>; the importer now keeps the name
-- as a plain user author instead.
UPDATE message SET author_kind='user', author_id=substr(author_id,8)
WHERE author_kind='agent' AND author_id LIKE 'legacy:%' AND legacy_author_label=substr(author_id,8);
ALTER TABLE message DROP COLUMN legacy_payload_json;
ALTER TABLE message DROP COLUMN legacy_author_label;
ALTER TABLE attachment DROP COLUMN legacy_metadata_json;
CREATE TABLE import_v1_choice (
  id INTEGER PRIMARY KEY CHECK (id=1),
  state TEXT NOT NULL CHECK (state IN ('skipped','done')),
  decided_at TEXT NOT NULL
);
INSERT INTO import_v1_choice(id,state,decided_at)
  SELECT 1,'done',strftime('%Y-%m-%dT%H:%M:%fZ','now')
  WHERE EXISTS (SELECT 1 FROM legacy_import_source);
UPDATE project_memory SET active=1 WHERE active=0;
-- Only imported records the owner has not deliberately switched off: each Deactivate logs a global_knowledge_updated
-- event with active=false, so a record whose latest such event is a deactivation keeps its choice.
UPDATE global_memory SET active=1 WHERE active=0 AND legacy_payload_json IS NOT NULL
  AND NOT EXISTS (
    SELECT 1 FROM event off WHERE off.kind='global_knowledge_updated'
      AND json_extract(off.payload_json,'$.id')=global_memory.id AND json_extract(off.payload_json,'$.active')='false'
      AND NOT EXISTS (
        SELECT 1 FROM event on_ WHERE on_.kind='global_knowledge_updated'
          AND json_extract(on_.payload_json,'$.id')=global_memory.id AND json_extract(on_.payload_json,'$.active')='true'
          AND on_.seq>off.seq));
ALTER TABLE project_memory DROP COLUMN active;
ALTER TABLE project_memory DROP COLUMN legacy_payload_json;
ALTER TABLE project_memory DROP COLUMN legacy_source_message_id;
ALTER TABLE global_memory DROP COLUMN legacy_payload_json;
ALTER TABLE global_memory DROP COLUMN legacy_source_message_id;
`}, {51, `
-- Databases that already ran an earlier migration 50 switched every imported global record back on, including ones the
-- owner had deliberately switched off. The owner's choice survives as the latest global_knowledge_updated event of the
-- record: where that event says active=false but the record is active, put the choice back. A no-op on a database whose
-- records agree with their events, which is every database that ran the corrected migration 50.
UPDATE global_memory SET active=0
WHERE active=1
  AND (SELECT json_extract(e.payload_json,'$.active') FROM event e
       WHERE e.kind='global_knowledge_updated' AND json_extract(e.payload_json,'$.id')=global_memory.id
       ORDER BY e.seq DESC LIMIT 1)='false';
`}, {52, `
-- Agent leaderboards: anonymous peer-review cards. A card keeps only the subject's model and harness at the time, whether
-- the reviewer rated themself, the numbers and when; no reviewer, subject id, room, project or text. They are durable
-- (plain prune keeps them, prune -a removes the database).
CREATE TABLE leaderboard_card (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  subject_model TEXT NOT NULL,
  subject_harness TEXT NOT NULL,
  is_selfreview INTEGER NOT NULL CHECK (is_selfreview IN (0,1)),
  ratings_json TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX leaderboard_card_created ON leaderboard_card(created_at,id);
-- Idempotency for card submissions that survives a plain prune (the request_key table does not): the key is stored only as a
-- hash of actor and key, and kept off the card rows, so a card cannot be tied back to a reviewer.
CREATE TABLE leaderboard_submission (
  key_hash TEXT PRIMARY KEY,
  payload_digest TEXT NOT NULL,
  created_at TEXT NOT NULL
);
-- A lead's start of a voting session carries an Idempotency-Key like the other lead tools, so a retry posts no second note.
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision','room_create','room_close','schedule_create','leaderboard_start')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
`}, {53, `
-- The first-run welcome is shown to the owner once. A database that already has people in it predates the welcome, so it counts as
-- seen; a new one has none when its migrations run (the owner is created after them), and a v1 import makes people later, so
-- neither of those is marked here.
INSERT OR IGNORE INTO global_setting(key,value,updated_at)
SELECT 'welcome_seen','1',strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE EXISTS (SELECT 1 FROM user);
`}, {54, roleExtendsMigration()}, {55, `
-- v1's agent sessions, kept for the read-only profile of an imported sender (who has no live agent record), and the size of an image
-- attachment, so a thumbnail has its room before it loads.
CREATE TABLE legacy_agent_session (
  agent_id TEXT PRIMARY KEY,
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  project TEXT NOT NULL DEFAULT '',
  cwd TEXT NOT NULL DEFAULT '',
  harness_session_id TEXT NOT NULL DEFAULT '',
  resume_command TEXT NOT NULL DEFAULT '',
  registered_at TEXT NOT NULL DEFAULT '',
  last_seen TEXT NOT NULL DEFAULT ''
);
ALTER TABLE attachment ADD COLUMN width INTEGER NOT NULL DEFAULT 0;
ALTER TABLE attachment ADD COLUMN height INTEGER NOT NULL DEFAULT 0;
`}, {56, `
-- Agent leaderboards are removed (rating cards, their idempotency keys and the on/off setting). Idempotent: every statement is
-- a no-op on a database that never had them. The v1 backup keeps v1's cards, so nothing the import could bring is lost.
DROP INDEX IF EXISTS leaderboard_card_created;
DROP TABLE IF EXISTS leaderboard_card;
DROP TABLE IF EXISTS leaderboard_submission;
DELETE FROM global_setting WHERE key='leaderboard_enabled';
DELETE FROM request_key WHERE kind='leaderboard_start';
`}, {57, `
-- Personal interface preferences (theme, notification sound, ...) live with the user so they follow them across devices; the browser
-- keeps only a cache to paint before sign-in.
CREATE TABLE user_preference (
  user_id TEXT NOT NULL REFERENCES user(id) ON DELETE CASCADE,
  key TEXT NOT NULL,
  value TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (user_id, key)
);
`}, {58, `
-- Cleanup: whether a project's task rooms get their own Git worktree by default, and a journal of what the cleanup removed and why.
ALTER TABLE settings_project ADD COLUMN worktree_mode TEXT NOT NULL DEFAULT 'auto' CHECK (worktree_mode IN ('auto','off'));
-- Automatic worktrees apply only to task rooms created after this moment, so a room that already works in the project folder is never
-- split. Existing projects start counting at the migration; a project made later has no row until it needs one and counts from the start.
ALTER TABLE settings_project ADD COLUMN worktree_auto_since TEXT NOT NULL DEFAULT '';
UPDATE settings_project SET worktree_auto_since=strftime('%Y-%m-%dT%H:%M:%fZ','now');
-- The first spawn into a task room decides where its agents work, and the decision stays: a room is never split between the project
-- folder and a worktree. Empty means not decided yet.
ALTER TABLE room ADD COLUMN checkout_mode TEXT NOT NULL DEFAULT '' CHECK (checkout_mode IN ('','project_folder','worktree'));
UPDATE room SET checkout_mode='worktree' WHERE id IN (SELECT room_id FROM room_worktree);
CREATE TABLE cleanup_log (
  id TEXT PRIMARY KEY,
  seq INTEGER NOT NULL UNIQUE,
  category TEXT NOT NULL,
  target TEXT NOT NULL,
  project_id TEXT,
  reason TEXT NOT NULL,
  bytes INTEGER NOT NULL DEFAULT 0 CHECK (bytes >= 0),
  action TEXT NOT NULL CHECK (action IN ('removed','kept','would_remove')),
  actor TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX cleanup_log_seq ON cleanup_log(seq);
`}, {59, `
-- Only projects are pinned: a person's pinned rooms become a pin of their project, and the per-room flag goes. A pinned direct
-- message has no project in the tree, so its pin is dropped. Every room_view_preference row stays, hidden=0 included: that is an
-- explicit unhide, which a re-import must not turn back into a hide.
CREATE TABLE project_view_preference (
  user_id TEXT NOT NULL REFERENCES user(id),
  project_id TEXT NOT NULL REFERENCES project(id),
  pinned INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0,1)),
  PRIMARY KEY (user_id, project_id)
);
INSERT OR IGNORE INTO project_view_preference(user_id,project_id,pinned)
  SELECT v.user_id, r.project_id, 1 FROM room_view_preference v JOIN room r ON r.id=v.room_id WHERE v.pinned=1 AND r.kind<>'dm';
ALTER TABLE room_view_preference DROP COLUMN pinned;
`}, {60, `
-- Attachment retention: an attachment past its retention is removed from disk but its row, and the message it belongs to, stay.
-- removed_at marks it and removed_after_days records the retention in force, so the chat can say "removed after N days".
ALTER TABLE attachment ADD COLUMN removed_at TEXT;
ALTER TABLE attachment ADD COLUMN removed_after_days INTEGER NOT NULL DEFAULT 0;
-- Retention counts from when an attachment arrived in v2, not from when it was first made: an attachment imported from v1, or one that
-- was here before this migration, is kept for the retention from now. Empty means it arrived when it was created.
ALTER TABLE attachment ADD COLUMN arrived_at TEXT NOT NULL DEFAULT '';
UPDATE attachment SET arrived_at=strftime('%Y-%m-%dT%H:%M:%fZ','now');
`}, {61, `
-- Daily limits are per project (all its rooms together), with a global default that projects inherit. A project's cost and turn
-- limits are each "inherit" (the global default, or none when there is none), "custom" (its own value) or "none". Existing project
-- rows keep their meaning: a value is custom, a blank was no limit. Room limits are dropped (room daily limits are dropped here):
-- their rows and day states go, a room one of them had paused is released, and its open notices are resolved.
ALTER TABLE usage_limit ADD COLUMN cost_mode TEXT NOT NULL DEFAULT 'inherit' CHECK (cost_mode IN ('inherit','custom','none'));
ALTER TABLE usage_limit ADD COLUMN turn_mode TEXT NOT NULL DEFAULT 'inherit' CHECK (turn_mode IN ('inherit','custom','none'));
UPDATE usage_limit SET cost_mode=CASE WHEN daily_cost_cap IS NULL THEN 'none' ELSE 'custom' END,
  turn_mode=CASE WHEN daily_turn_cap IS NULL THEN 'none' ELSE 'custom' END WHERE scope_kind='project';
UPDATE room SET gate=CASE WHEN control_desired='active' THEN 'open' ELSE 'paused' END, gate_rev=gate_rev+1
  WHERE id IN (SELECT scope_id FROM usage_limit_day WHERE scope_kind='room' AND paused=1 AND rolled_over=0);
UPDATE inbox_item SET state='resolved', rev=rev+1, resolved_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
  WHERE requester_kind='system' AND kind IN ('usage_info','usage_limit') AND state='open' AND requester_id LIKE 'room:%';
DELETE FROM usage_limit_day WHERE scope_kind='room';
DELETE FROM usage_limit WHERE scope_kind='room';
`}, {62, `
-- Saved teams are gone: a lead spawns single agents. The team spawn request kind stays in the request_key check, since
-- existing rows may carry it and a rebuild of that table is not worth a removed feature.
DROP TABLE team;
` + roleTeamlessLeadMigration()}, {63, `
-- Composer snippets are gone; the quick commands and macros remain.
DROP TABLE snippet;
`}, {64, `
-- Roles are global only. A deleted project role stays as a deleted global row (the history of agents that held it). A live project
-- role becomes global when no live global role has its key (the first by id when several projects define the same key), without its
-- capabilities (lead, can spawn, singleton writer: a project owner's role must not gain instance-wide rights); any other
-- live project role is dropped, and its agents move to the global role with that key. Each is logged by logProjectRoles.
UPDATE role SET project_id=NULL WHERE project_id IS NOT NULL AND deleted_at IS NOT NULL;
UPDATE role SET project_id=NULL, key=role_key, rev=rev+1, cap_is_lead=0, cap_can_spawn=0, cap_singleton_writer=0
 WHERE project_id IS NOT NULL AND deleted_at IS NULL
   AND NOT EXISTS (SELECT 1 FROM role g WHERE g.project_id IS NULL AND g.deleted_at IS NULL AND g.role_key=role.role_key)
   AND id=(SELECT MIN(q.id) FROM role q WHERE q.project_id IS NOT NULL AND q.deleted_at IS NULL AND q.role_key=role.role_key);
UPDATE agent SET role_id=(SELECT g.id FROM role g WHERE g.project_id IS NULL AND g.deleted_at IS NULL
   AND g.role_key=(SELECT r.role_key FROM role r WHERE r.id=agent.role_id))
 WHERE role_id IN (SELECT id FROM role WHERE project_id IS NOT NULL AND deleted_at IS NULL);
UPDATE role SET project_id=NULL, deleted_at=strftime('%Y-%m-%dT%H:%M:%S','now') || '.000000000Z', key='deleted:' || id, rev=rev+1
 WHERE project_id IS NOT NULL AND deleted_at IS NULL;
-- The legacy project lead text only ever mirrored a project lead role; nothing reads it.
ALTER TABLE project DROP COLUMN lead_instructions;
`}, {65, `
-- Prompt overrides: owner-edited replacements for the shared prose sentences of an adapter's turn prompt, global (project_id NULL)
-- or per project. The slot keys are checked in code (internal/adapter/prompt), so a new slot needs no migration.
CREATE TABLE prompt_override (
  id TEXT PRIMARY KEY,
  project_id TEXT REFERENCES project(id) ON DELETE CASCADE,
  key TEXT NOT NULL,
  value TEXT NOT NULL,
  rev INTEGER NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX prompt_override_scope_key ON prompt_override(COALESCE(project_id,''),key);
`}, {66, `
-- Pins are gone: the manual project order does the job. A person who had pinned projects and no manual order of their own gets one
-- that starts with those projects (oldest first), so nobody loses the order they saw; the rest follow in creation order.
INSERT INTO user_preference(user_id,key,value,updated_at)
  SELECT v.user_id, 'sidebar_project_order', json_group_array(v.project_id ORDER BY p.created_at, p.id), strftime('%Y-%m-%dT%H:%M:%fZ','now')
  FROM project_view_preference v JOIN project p ON p.id=v.project_id
  WHERE v.pinned=1 AND v.user_id NOT IN (SELECT user_id FROM user_preference WHERE key='sidebar_project_order')
  GROUP BY v.user_id;
DROP TABLE project_view_preference;
`}, {67, `
-- A global admin: an account the owner has given the owner's reach over people, projects and global settings (never over the owner,
-- other admins, machines or provider logins). The owner is the first account and is not flagged: it is admin by being the owner.
ALTER TABLE user ADD COLUMN admin INTEGER NOT NULL DEFAULT 0 CHECK (admin IN (0,1));
`}, {68, `
-- "Start as v2 agent": an agent that exists only in imported v1 history can be started in v2, continuing its harness session. The
-- legacy row remembers which v2 agent was started from it, the v2 agent remembers where it came from, and the roles v1 gave the agent in
-- its rooms are kept to suggest one.
ALTER TABLE legacy_agent_session ADD COLUMN started_agent_id TEXT;
ALTER TABLE agent ADD COLUMN resumed_from_legacy_id TEXT;
CREATE TABLE legacy_agent_role (
  agent_id TEXT NOT NULL,
  v1_room_id TEXT NOT NULL,
  role_key TEXT NOT NULL,
  PRIMARY KEY (agent_id, v1_room_id)
);
`}, {69, `
-- Harnesses: a machine's launcher is the harness the owner set up, with a label and its own model list. Nothing is seeded any more.
ALTER TABLE machine_launcher ADD COLUMN label TEXT NOT NULL DEFAULT '';
-- harness_keep (made by the Go step that runs first) names the one disabled launcher per tool kept so that an owner-customised model list
-- survives when every launcher of that tool would otherwise go.
CREATE TEMP TABLE IF NOT EXISTS harness_keep(id TEXT PRIMARY KEY);
-- The seeded rows nobody enabled or used are not worth carrying over as harnesses.
DELETE FROM machine_launcher WHERE preset=1 AND enabled=0
  AND id NOT IN (SELECT launcher_id FROM agent WHERE launcher_id IS NOT NULL)
  AND id NOT IN (SELECT launcher_id FROM agent_switch WHERE launcher_id IS NOT NULL)
  AND id NOT IN (SELECT id FROM harness_keep);
UPDATE machine_launcher SET preset=0,
  label=(CASE tool WHEN 'claude' THEN 'Claude Code' WHEN 'codex' THEN 'Codex' WHEN 'pi' THEN 'Pi' WHEN 'opencode' THEN 'OpenCode' ELSE tool END)
    || (CASE WHEN containerized=1 THEN ' (Docker)' WHEN name<>'native' THEN ' · ' || name ELSE '' END);
CREATE TABLE harness_model (
  launcher_id TEXT NOT NULL REFERENCES machine_launcher(id) ON DELETE CASCADE,
  slug TEXT NOT NULL,
  label TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  is_default INTEGER NOT NULL DEFAULT 0 CHECK (is_default IN (0,1)),
  position INTEGER NOT NULL,
  PRIMARY KEY (launcher_id, slug)
);
CREATE UNIQUE INDEX harness_model_default ON harness_model(launcher_id) WHERE is_default=1;
-- The old per-tool list becomes every kept harness's own list; its first model is the default.
INSERT INTO harness_model(launcher_id,slug,label,note,is_default,position)
  SELECT l.id, s.model_id, s.label, '', CASE WHEN s.position=(SELECT MIN(position) FROM spawn_model WHERE tool=s.tool) THEN 1 ELSE 0 END, s.position
  FROM machine_launcher l JOIN spawn_model s ON s.tool=l.tool;
-- A model an existing agent is using stays usable even if the old list never had it, so no live agent is switched to the default by this
-- migration; it is added after the copied ones and is never the default. A switch counts only while it is under way (draining or starting):
-- a failed one is never retried and would bring back a model the owner removed.
INSERT OR IGNORE INTO harness_model(launcher_id,slug,label,note,is_default,position)
  SELECT launcher_id, model, substr(model,1,80), 'in use by an agent when harnesses were introduced', 0,
         1000 + ROW_NUMBER() OVER (PARTITION BY launcher_id ORDER BY model)
  FROM (SELECT launcher_id, model FROM agent WHERE launcher_id IS NOT NULL AND revoked_at IS NULL AND model<>''
        UNION SELECT launcher_id, model FROM agent_switch WHERE launcher_id IS NOT NULL AND model<>'' AND state IN ('draining','starting'));
-- A harness that only has such models still needs a default: its first.
UPDATE harness_model SET is_default=1 WHERE rowid IN (
  SELECT m.rowid FROM harness_model m
  WHERE m.position=(SELECT MIN(position) FROM harness_model WHERE launcher_id=m.launcher_id)
    AND NOT EXISTS (SELECT 1 FROM harness_model d WHERE d.launcher_id=m.launcher_id AND d.is_default=1));
DROP TABLE spawn_model;
DROP TABLE IF EXISTS harness_keep;
`}, {70, `
-- Home room: lead only. While on, spawning into a project's home room accepts only roles with the lead capability, so workers go to
-- task rooms (such as general). Every project, existing ones included, starts with it on; agents already in a home room are untouched.
ALTER TABLE settings_project ADD COLUMN home_lead_only INTEGER NOT NULL DEFAULT 1 CHECK (home_lead_only IN (0,1));
`}, {71, `
-- Message numbers: one global sequence for messages alone (system messages included), the "#N" people read, copy and write, as in v1. It
-- is separate from seq_counter, which keeps ordering messages and events for paging, read cursors and the event stream: events never move
-- a message number. A trigger numbers every message row inserted without one, so no insert path can skip it; an import writes the v1 id.
-- This migration refuses to run over existing messages (see the check in migrateUpTo): nothing is renumbered.
CREATE TABLE message_no_counter (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  value INTEGER NOT NULL CHECK (value >= 0)
);
INSERT INTO message_no_counter(id, value) VALUES (1, 0);
ALTER TABLE message ADD COLUMN no INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX message_no_unique ON message(no) WHERE no > 0;
CREATE TRIGGER message_assign_no AFTER INSERT ON message WHEN NEW.no = 0 BEGIN
  UPDATE message_no_counter SET value = value + 1 WHERE id = 1;
  UPDATE message SET no = (SELECT value FROM message_no_counter WHERE id = 1) WHERE id = NEW.id;
END;
`}, {72, `
-- A project's lead is a member of every open room of its project (private chats aside), so it can read a child room it did not make and
-- resolve a #N into it. New rooms and newly spawned leads join in code; this brings the existing rooms up to date. Such a membership is
-- marked auto: it lets the lead read the room, but an unaddressed human message does not wake the lead through it (only a lead that was put
-- in the room on purpose is woken by those).
ALTER TABLE room_member ADD COLUMN auto INTEGER NOT NULL DEFAULT 0 CHECK (auto IN (0,1));
INSERT INTO room_member(room_id, member_kind, member_id, joined_at, auto)
SELECT r.id, 'agent', a.id, strftime('%Y-%m-%dT%H:%M:%S.000000000Z', 'now'), 1
FROM agent a JOIN role ro ON ro.id = a.role_id JOIN room r ON r.project_id = a.project_id
WHERE a.revoked_at IS NULL AND ro.cap_is_lead = 1 AND r.kind <> 'dm' AND r.lifecycle = 'open'
  AND NOT EXISTS (SELECT 1 FROM room_member m WHERE m.room_id = r.id AND m.member_kind = 'agent' AND m.member_id = a.id AND m.left_at IS NULL);
`}, {73, `
-- Per-room notifications, per person: how loudly a room speaks to them (default: the inbox and messages that address them; all: every
-- message; mentions: only messages that address them, and the unread badge counts only those; none: nothing, the inbox chime of that room
-- included) and an optional time until which the room is muted. The mute is an instant in the future, so it ends by itself.
ALTER TABLE room_view_preference ADD COLUMN notify TEXT NOT NULL DEFAULT 'default' CHECK (notify IN ('default','all','mentions','none'));
ALTER TABLE room_view_preference ADD COLUMN muted_until TEXT;
`}, {74, `
-- "Start as v2 agent" asks whether a v1 agent wrote anywhere in a project: look the agent up by author, then check its rooms, instead of
-- reading every message of every room of the project.
CREATE INDEX message_agent_author_room ON message(author_id, room_id) WHERE author_kind = 'agent';
`}, {75, `
-- Every usage limit check, the agent card and the agent profile read usage_record by agent, room or project and a time range, and the
-- limit check counts a scope's turns by room and start time; with no index each of those read the whole table. usage_record gets one
-- index per way it is read, turn gets the room and time one, and room the project one (a project's turns are found through its rooms).
CREATE INDEX usage_record_agent_time ON usage_record(agent_id, created_at);
CREATE INDEX usage_record_room_time ON usage_record(room_id, created_at);
CREATE INDEX usage_record_project_time ON usage_record(project_id, created_at);
CREATE INDEX usage_record_turn ON usage_record(turn_id);
CREATE INDEX turn_room_started ON turn(room_id, started_at);
CREATE INDEX room_project ON room(project_id);
`}, {76, `
-- A message's attachments are looked up by message id (loading a message, and previewing the message a reply answers), and attachment had
-- no index on it, so each lookup read the whole table.
CREATE INDEX attachment_message ON attachment(message_id);
`}, {77, `
-- A role's ordered default harness/model choices are global. Projects may
-- override the complete list and picking mode; a missing row inherits both.
ALTER TABLE role ADD COLUMN spawn_defaults_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE role ADD COLUMN spawn_pick_mode TEXT NOT NULL DEFAULT 'in_turn'
  CHECK (spawn_pick_mode IN ('in_turn','randomly'));
CREATE TABLE project_role_spawn_default (
  project_id TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  role_id TEXT NOT NULL REFERENCES role(id) ON DELETE CASCADE,
  items_json TEXT NOT NULL DEFAULT '[]',
  pick_mode TEXT NOT NULL DEFAULT 'in_turn' CHECK (pick_mode IN ('in_turn','randomly')),
  PRIMARY KEY (project_id,role_id)
);
CREATE TABLE role_spawn_cursor (
  project_id TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  role_id TEXT NOT NULL REFERENCES role(id) ON DELETE CASCADE,
  next_position INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (project_id,role_id)
);
CREATE TABLE role_spawn_warning (
  room_id TEXT NOT NULL REFERENCES room(id) ON DELETE CASCADE,
  role_id TEXT NOT NULL REFERENCES role(id) ON DELETE CASCADE,
  last_warned_at TEXT NOT NULL,
  PRIMARY KEY (room_id,role_id)
);
`}, {78, `
-- What a turn spent, in more detail. The cache tokens and the model are what each message's usage shows; partial marks what a turn spent before
-- it ended with no report (killed, crashed); cost_total is the harness session's running total, kept only so the next turn of the session can be
-- priced as the difference (Claude reports a resumed session's whole spend, so cost_est, which every limit sums, is the difference).
ALTER TABLE usage_record ADD COLUMN tokens_cache_read INTEGER;
ALTER TABLE usage_record ADD COLUMN tokens_cache_write INTEGER;
ALTER TABLE usage_record ADD COLUMN model TEXT;
ALTER TABLE usage_record ADD COLUMN partial INTEGER NOT NULL DEFAULT 0 CHECK (partial IN (0,1));
ALTER TABLE usage_record ADD COLUMN cost_total REAL;
-- Claude's cost_est, as stored before this migration, is the session's running total, which is exactly what cost_total remembers: a session that
-- spans the upgrade continues from its last total instead of counting the whole session again on its next turn.
UPDATE usage_record SET cost_total=cost_est WHERE cost_total IS NULL AND cost_est IS NOT NULL AND agent_id IN (SELECT id FROM agent WHERE tool='claude');
`}, {79, `
-- The lead no longer implements anything itself: an unedited built-in lead body gains the ban and the rule for when no worker can be spawned.
` + roleLeadNoImplementMigration()}, {80, `
-- A project can be archived: read-only, its agents stopped, listed apart in the sidebar, and reopened later. NULL is a live project.
ALTER TABLE project ADD COLUMN archived_at TEXT;
`}, {81, `
-- Agent-to-agent private chats belong to no real project. Their rooms hang off one reserved system project: it has no members, no folder, and
-- never appears in a list, but it keeps room.project_id (NOT NULL, referenced by many joins) valid without rebuilding the room table.
ALTER TABLE project ADD COLUMN system INTEGER NOT NULL DEFAULT 0 CHECK (system IN (0,1));
INSERT INTO project(id,name,folder,created_at,system) VALUES ('prj_agentdm','Agent conversations','',strftime('%Y-%m-%dT%H:%M:%fZ','now'),1);
INSERT INTO settings_project(project_id) VALUES ('prj_agentdm');
-- A lead's dm_agent call carries an Idempotency-Key like the other lead tools, so a retry posts no second message.
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision','room_create','room_close','schedule_create','leaderboard_start','dm_agent')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
`}, {82, `
-- The reserved project of chats between agents is an implementation detail, not a project: no one may be a member of it, and it can be
-- neither changed nor deleted (archiving, renaming, moving its folder and removing it are all updates or a delete of its row). A later
-- migration that updates every project row has to leave system rows out.
CREATE TRIGGER project_system_unchanged BEFORE UPDATE ON project WHEN OLD.system=1
BEGIN SELECT RAISE(ABORT, 'the reserved project cannot be changed'); END;
CREATE TRIGGER project_system_kept BEFORE DELETE ON project WHEN OLD.system=1
BEGIN SELECT RAISE(ABORT, 'the reserved project cannot be deleted'); END;
CREATE TRIGGER membership_system_none BEFORE INSERT ON membership WHEN (SELECT system FROM project WHERE id=NEW.project_id)=1
BEGIN SELECT RAISE(ABORT, 'nobody is a member of the reserved project'); END;
`}, {83, `
-- A usage-limit hold can be recorded for a Mistral Vibe agent: the tool check lists it.
CREATE TABLE provider_limit_new (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id),
  turn_id TEXT NOT NULL REFERENCES turn(id),
  detected_at TEXT NOT NULL,
  reset_at TEXT,
  tool TEXT NOT NULL CHECK (tool IN ('claude','codex','pi','opencode','vibe'))
);
INSERT INTO provider_limit_new(agent_id,turn_id,detected_at,reset_at,tool)
SELECT agent_id,turn_id,detected_at,reset_at,tool FROM provider_limit;
DROP TABLE provider_limit;
ALTER TABLE provider_limit_new RENAME TO provider_limit;
`}, {84, `
-- Reconnect and project deletion look up the current applied stop revision for
-- each agent. Keep that lookup bounded as the event journal grows.
CREATE INDEX event_control_applied_agent_rev ON event(agent_id, CAST(json_extract(payload_json,'$.desired_rev') AS INTEGER))
  WHERE kind='agent_control_applied';
`}, {85, `
-- A Claude Code session continued as an agent: the machine it lives on, its id, and the one agent that continues it. Two agents on one
-- session would append to one transcript at once, so a session is attached to at most one agent; the row goes with the agent.
CREATE TABLE imported_session (
  machine_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  agent_id TEXT NOT NULL UNIQUE REFERENCES agent(id),
  cwd TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  imported_by TEXT NOT NULL,
  imported_at TEXT NOT NULL,
  PRIMARY KEY (machine_id, session_id)
);
`}, {86, `
-- A Claude Code session can also be worked on as a copy: the agent's first turn forks it (--fork-session), Claude saves the copy under a new
-- id, and the original stays as it was. session.fork_of is the original's id while the first turn has not yet reported the copy's id (the
-- session still names the original then); imported_session keeps the original's id and, once known, the copy's. Copies of one original can be
-- many, so an original is held by at most one agent only for a continued session (a partial unique index), and the table is keyed by agent.
ALTER TABLE session ADD COLUMN fork_of TEXT;
CREATE TABLE imported_session_new (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id),
  machine_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  mode TEXT NOT NULL DEFAULT 'continue' CHECK (mode IN ('continue','fork')),
  forked_session_id TEXT,
  cwd TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  imported_by TEXT NOT NULL,
  imported_at TEXT NOT NULL
);
INSERT INTO imported_session_new(agent_id,machine_id,session_id,mode,cwd,title,imported_by,imported_at)
SELECT agent_id,machine_id,session_id,'continue',cwd,title,imported_by,imported_at FROM imported_session;
DROP TABLE imported_session;
ALTER TABLE imported_session_new RENAME TO imported_session;
CREATE UNIQUE INDEX imported_session_continued ON imported_session(machine_id,session_id) WHERE mode='continue';
CREATE INDEX imported_session_original ON imported_session(machine_id,session_id);
`}, {87, `
-- A Claude Code session saved under a link to its folder is continued with the harness started in that spelling (see launch_path on the
-- delivery); the agent keeps the canonical checkout. Empty for every agent that does not need it.
ALTER TABLE agent ADD COLUMN launch_path TEXT NOT NULL DEFAULT '';
-- An agent's dm_human call carries an Idempotency-Key like the other tools that write, so a retry posts no second message.
ALTER TABLE request_key RENAME TO request_key_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision','room_create','room_close','schedule_create','leaderboard_start','dm_agent','dm_human')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT INTO request_key SELECT * FROM request_key_old;
DROP TABLE request_key_old;
`}, {88, `
-- Which session wrote a v1 message, and every session a v1 agent name ran in (v1 keeps the latest per name in agent_sessions; later v1
-- builds also keep a history and stamp each message with its sender's session). They let "Start as v2 agent" offer the session that
-- really holds a sender's work. The history table has no row for a backup that predates it.
ALTER TABLE message ADD COLUMN author_session TEXT NOT NULL DEFAULT '';
CREATE TABLE legacy_agent_session_history (
  agent_id TEXT NOT NULL,
  harness_session_id TEXT NOT NULL,
  harness TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  project TEXT NOT NULL DEFAULT '',
  cwd TEXT NOT NULL DEFAULT '',
  origin TEXT NOT NULL DEFAULT '',
  registered_at TEXT NOT NULL DEFAULT '',
  last_seen TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (agent_id, harness_session_id)
);
`}, {89, `
-- The lead role's emoji is a crown, not a compass. Only a role that still carries the compass it was created with changes: an emoji the owner
-- picked (anything else, including the owner choosing the compass again before this ran) is not told apart from the shipped one, but nothing
-- else is touched.
UPDATE role SET emoji='👑' WHERE role_key='lead' AND emoji='🧭' AND deleted_at IS NULL;
`}, {90, `
CREATE INDEX IF NOT EXISTS event_turn_kind ON event(turn_id, kind) WHERE turn_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS event_agent_created ON event(agent_id, created_at) WHERE agent_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS turn_agent ON turn(agent_id, id);
`}, {91, `
-- Custom OpenCode providers: an OpenAI-compatible endpoint an OpenCode harness can run models on. Only the NAME of the environment variable the
-- key is read from is stored, never a key; a provider's models are ordinary harness_model rows whose slug starts with "<id>/".
CREATE TABLE harness_provider (
  launcher_id TEXT NOT NULL REFERENCES machine_launcher(id) ON DELETE CASCADE,
  id TEXT NOT NULL,
  name TEXT NOT NULL,
  npm TEXT NOT NULL,
  base_url TEXT NOT NULL,
  key_env TEXT NOT NULL DEFAULT '',
  context_tokens INTEGER NOT NULL DEFAULT 0 CHECK (context_tokens >= 0),
  output_tokens INTEGER NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
  position INTEGER NOT NULL,
  PRIMARY KEY (launcher_id, id)
);
`}, {92, `
-- A second writer in a room gets a Git worktree of its own instead of a refusal: one row per agent that works in one. name is the directory
-- and branch suffix under .aimebu/worktrees (<room-id>-<slug>), canonical_path where it is on the machine. The agent's checkout points at
-- that path, so the checkout's writer slot is the agent's own. Cleanup lists these; DELETE /api/agents/{id}/worktree removes one.
CREATE TABLE agent_worktree (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  name TEXT NOT NULL,
  branch_name TEXT NOT NULL,
  canonical_path TEXT NOT NULL,
  base_ref TEXT NOT NULL DEFAULT '',
  base_commit TEXT NOT NULL DEFAULT '',
  dirty_base_count INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL DEFAULT 'ready' CHECK (state IN ('ready','preserved','removed')),
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX agent_worktree_path ON agent_worktree(machine_id, canonical_path);
`}, {93, `
-- Removing an agent frees its name: slug (unique within the project) is rewritten to a tombstone, and removed_slug keeps the name it had, which the
-- messages it wrote are shown under ("<name> (removed)"). Empty for every agent that was not removed.
ALTER TABLE agent ADD COLUMN removed_slug TEXT NOT NULL DEFAULT '';
`}, {94, `
-- A session now also has an absolute lifetime counted from when it was made, on top of the sliding expiry. Sessions that exist when this runs
-- start their lifetime now, since when they were made was not kept.
ALTER TABLE auth_session ADD COLUMN created_at TEXT NOT NULL DEFAULT '';
UPDATE auth_session SET created_at=strftime('%Y-%m-%dT%H:%M:%fZ','now');
`}, {95, `
-- Telemetry: each person has a random fingerprint that identifies their error reports instead of their account (empty until first needed, then
-- generated; not derived from the account id), and may choose to send their login name instead.
ALTER TABLE user ADD COLUMN telemetry_fingerprint TEXT NOT NULL DEFAULT '';
ALTER TABLE user ADD COLUMN telemetry_send_name INTEGER NOT NULL DEFAULT 0 CHECK (telemetry_send_name IN (0,1));
`}, {96, `
-- An agent's seen marker in a room also counts the messages the router handed it with nothing for it to do (not addressed to it, system
-- chatter, an unaddressed message for the worker while it sits in the room as the lead), as a waiting v1 agent received them. The newest
-- such message per room and agent is kept here as it happens, so reading the markers is a key lookup, not a pass over the room's events.
-- The rows the existing message_not_woken events imply are filled in once.
CREATE TABLE agent_room_seen (
  room_id TEXT NOT NULL REFERENCES room(id),
  agent_id TEXT NOT NULL REFERENCES agent(id),
  seq INTEGER NOT NULL CHECK (seq > 0),
  PRIMARY KEY (room_id, agent_id)
) WITHOUT ROWID;
INSERT INTO agent_room_seen(room_id, agent_id, seq)
SELECT e.room_id, e.agent_id, MAX(m.seq)
FROM event e JOIN message m ON m.id=json_extract(e.payload_json,'$.message_id') AND m.room_id=e.room_id
WHERE e.room_id IS NOT NULL AND e.kind='message_not_woken'
  AND json_extract(e.payload_json,'$.reason') IN ('not_addressed','system_chatter','auto_member')
  AND EXISTS (SELECT 1 FROM agent a WHERE a.id=e.agent_id)
GROUP BY e.room_id, e.agent_id;
`}, {97, `
-- A cache keep-alive ping spends like a turn but is not one: its usage record has no turn (turn_id may be empty), carries the harness session it
-- continued (session_id, so the session's running cost total stays right for the next real turn) and the source 'keep_alive'. SQLite cannot
-- relax a NOT NULL or a CHECK in place, so the table is rebuilt with the same columns and indexes; every existing row is copied unchanged.
CREATE TABLE usage_record_new (
  id TEXT PRIMARY KEY,
  source_event_id TEXT NOT NULL UNIQUE,
  turn_id TEXT REFERENCES turn(id),
  agent_id TEXT NOT NULL REFERENCES agent(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  project_id TEXT NOT NULL REFERENCES project(id),
  tokens_in INTEGER,
  tokens_out INTEGER,
  context_used INTEGER,
  context_window INTEGER,
  cost_est REAL,
  source TEXT NOT NULL CHECK (source IN ('measured','estimated','unavailable','keep_alive')),
  created_at TEXT NOT NULL,
  tokens_cache_read INTEGER,
  tokens_cache_write INTEGER,
  model TEXT,
  partial INTEGER NOT NULL DEFAULT 0 CHECK (partial IN (0,1)),
  cost_total REAL,
  session_id TEXT
);
INSERT INTO usage_record_new(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,context_used,context_window,cost_est,source,created_at,tokens_cache_read,tokens_cache_write,model,partial,cost_total)
SELECT id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,context_used,context_window,cost_est,source,created_at,tokens_cache_read,tokens_cache_write,model,partial,cost_total FROM usage_record;
DROP TABLE usage_record;
ALTER TABLE usage_record_new RENAME TO usage_record;
CREATE INDEX usage_record_agent_time ON usage_record(agent_id, created_at);
CREATE INDEX usage_record_room_time ON usage_record(room_id, created_at);
CREATE INDEX usage_record_project_time ON usage_record(project_id, created_at);
CREATE INDEX usage_record_turn ON usage_record(turn_id);
`}, {98, `
-- One concept, the reply. A writer chooses only reply_to; thread_root is the first message of the conversation, derived from the reply chain
-- (see InsertMessage). Existing rows are brought in line once: a message that was only in a thread (thread_root without reply_to) becomes
-- a reply to that thread's first message, and every reply gets the first message of its chain as its thread_root. A reply whose parent is
-- in another room is not followed (a chain stops at a parent that has no in-room parent) and keeps what it had; unchanged rows are not rewritten.
-- The depth limit of 10000 below only guards against a reply loop: a row deeper than that is not reached and keeps its old values.
-- reply_to gets an index for walking chains (here and for the conversation view).
CREATE INDEX message_reply_to ON message(reply_to) WHERE reply_to IS NOT NULL;
UPDATE message SET reply_to=thread_root WHERE (reply_to IS NULL OR reply_to='') AND thread_root IS NOT NULL AND thread_root<>'';
CREATE TEMP TABLE reply_root(id TEXT PRIMARY KEY, root TEXT NOT NULL) WITHOUT ROWID;
WITH RECURSIVE chain(id, room_id, root, depth) AS (
  SELECT m.id, m.room_id, p.id, 1 FROM message m JOIN message p ON p.id=m.reply_to AND p.room_id=m.room_id
  WHERE NOT EXISTS (SELECT 1 FROM message g WHERE g.id=p.reply_to AND g.room_id=p.room_id)
  UNION ALL
  SELECT m.id, m.room_id, chain.root, chain.depth+1 FROM chain JOIN message m ON m.reply_to=chain.id AND m.room_id=chain.room_id
  WHERE chain.depth < 10000
)
INSERT OR IGNORE INTO reply_root(id, root) SELECT id, root FROM chain;
UPDATE message SET thread_root=(SELECT root FROM reply_root WHERE reply_root.id=message.id) WHERE id IN (SELECT id FROM reply_root) AND thread_root IS NOT (SELECT root FROM reply_root WHERE reply_root.id=message.id);
DROP TABLE reply_root;
`}, {99, `
-- Preserve an explicit fresh start while folder or machine admission waits
-- for the owner. Approval must not silently resume the old native session.
ALTER TABLE boundary_pending ADD COLUMN start_fresh INTEGER NOT NULL DEFAULT 0 CHECK (start_fresh IN (0,1));
`}, {100, roleLeadDirectTaskMigration()}, {101, roleRoomMentionMigration()}, {102, `-- Role key and ID rename is applied by migrateLeaderRole.
UPDATE role SET rev=rev WHERE 0;`}, {103, `
-- A physical folder can serve multiple projects. Each project owns its own
-- checkout row and writer slot, while existing checkout IDs remain stable.
CREATE TABLE checkout_new (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  machine_id TEXT NOT NULL REFERENCES machine(id),
  canonical_path TEXT NOT NULL,
  writer_agent_id TEXT REFERENCES agent(id),
  writer_state TEXT NOT NULL DEFAULT 'none' CHECK (writer_state IN ('none','reserved','releasing')),
  UNIQUE (project_id, machine_id, canonical_path)
);
INSERT INTO checkout_new(id,project_id,machine_id,canonical_path,writer_agent_id,writer_state)
  SELECT id,project_id,machine_id,canonical_path,writer_agent_id,writer_state FROM checkout;
DROP TABLE checkout;
ALTER TABLE checkout_new RENAME TO checkout;
`}, {104, `
-- Existing model lists have no reliable provenance, so preserve them as manual.
-- New detected models can be removed on sync; an agent still using one keeps
-- an unavailable row so its configured model survives its next turn.
ALTER TABLE harness_model ADD COLUMN source TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual','detected'));
ALTER TABLE harness_model ADD COLUMN available INTEGER NOT NULL DEFAULT 1 CHECK (available IN (0,1));
`}, {105, `
CREATE TABLE IF NOT EXISTS inbox_item_seen (
  item_id TEXT NOT NULL REFERENCES inbox_item(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES user(id) ON DELETE CASCADE,
  seen_at TEXT NOT NULL,
  PRIMARY KEY (item_id, user_id)
);
`}, {106, `
-- Existing projects keep their behavior until an owner reviews the flow.
ALTER TABLE project ADD COLUMN team_flow_key TEXT NOT NULL DEFAULT 'custom';
ALTER TABLE project ADD COLUMN team_flow_rev INTEGER NOT NULL DEFAULT 0;
ALTER TABLE project ADD COLUMN team_flow_review_pending INTEGER NOT NULL DEFAULT 1;
ALTER TABLE room ADD COLUMN team_flow_room_key TEXT NOT NULL DEFAULT '';
ALTER TABLE room ADD COLUMN restricted INTEGER NOT NULL DEFAULT 0 CHECK (restricted IN (0,1));
CREATE INDEX room_team_flow_key ON room(project_id, team_flow_room_key);
CREATE TABLE message_reference_grant (
  source_message_id TEXT NOT NULL REFERENCES message(id) ON DELETE CASCADE,
  target_no INTEGER NOT NULL,
  PRIMARY KEY(source_message_id, target_no)
);
CREATE INDEX message_reference_grant_target ON message_reference_grant(target_no);
INSERT OR IGNORE INTO role(id,key,label,body,cap_is_lead,cap_can_spawn,cap_singleton_writer,project_id,role_key,emoji,cardinality)
VALUES ('role_dispatcher_default','dispatcher','Dispatcher',
'Take specifications from the leader in routing. Create task rooms, spawn and brief workers and reviewers, run review, gate, and fix rounds. Report to the leader in routing only: done <what, SHA, how verified>; blocked <why>; or needs decision <question>. Do not send routine worker traffic to the home room.',
0,1,0,NULL,'dispatcher','📨','singleton');
`}, {107, `
CREATE TABLE IF NOT EXISTS project_handbook (
  project_id TEXT PRIMARY KEY REFERENCES project(id) ON DELETE CASCADE,
  rev INTEGER NOT NULL CHECK (rev > 0),
  sections_json TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS project_handbook_revision (
  project_id TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  rev INTEGER NOT NULL CHECK (rev > 0),
  sections_json TEXT NOT NULL,
  section TEXT NOT NULL,
  operation TEXT NOT NULL,
  diff TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  updated_by TEXT NOT NULL,
  PRIMARY KEY(project_id,rev)
);
` + roleHandbookMigration()}, {108, `
CREATE TABLE IF NOT EXISTS switch_handoff (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id) ON DELETE CASCADE,
  room_id TEXT NOT NULL REFERENCES room(id) ON DELETE CASCADE,
  status TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  body_json TEXT NOT NULL DEFAULT '',
  requested_at TEXT NOT NULL,
  overall_deadline TEXT NOT NULL,
  started_at TEXT,
  handoff_deadline TEXT,
  turn_id TEXT,
  successor_generation INTEGER NOT NULL DEFAULT 0,
  prior_desired TEXT NOT NULL DEFAULT 'active',
  error TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS switch_handoff_turn (
  turn_id TEXT PRIMARY KEY REFERENCES turn(id) ON DELETE CASCADE,
  agent_id TEXT NOT NULL REFERENCES agent(id) ON DELETE CASCADE
);
`}, {109, `
-- Attach root-level flow rooms to their project's home room. Unkeyed rooms
-- and projects without a home room retain their existing hierarchy.
UPDATE room AS flow SET
  parent_id = (SELECT home.id FROM room AS home
    WHERE home.project_id=flow.project_id AND home.kind='home'
    ORDER BY home.created_at,home.id LIMIT 1),
  depth = (SELECT home.depth+1 FROM room AS home
    WHERE home.project_id=flow.project_id AND home.kind='home'
    ORDER BY home.created_at,home.id LIMIT 1)
WHERE flow.team_flow_room_key<>'' AND flow.parent_id IS NULL
  AND flow.kind<>'home'
  AND EXISTS (SELECT 1 FROM room AS home
    WHERE home.project_id=flow.project_id AND home.kind='home');
-- A reparented general room may already have task descendants. Recompute
-- every depth below keyed rooms attached to home, including those that were
-- already children of home, so the stored depth matches the new hierarchy.
WITH RECURSIVE flow_tree(id,depth) AS (
  SELECT flow.id,home.depth+1 FROM room AS flow
    JOIN room AS home ON home.id=flow.parent_id
    WHERE flow.team_flow_room_key<>'' AND home.kind='home'
  UNION ALL
  SELECT child.id,flow_tree.depth+1 FROM room AS child
    JOIN flow_tree ON child.parent_id=flow_tree.id
)
UPDATE room SET depth=(SELECT flow_tree.depth FROM flow_tree WHERE flow_tree.id=room.id LIMIT 1)
  WHERE id IN (SELECT id FROM flow_tree);
`}, {110, `
-- The model and tool already have message columns from the v1 import.
-- Backfill only when the agent is still on the generation that wrote the
-- message; older generations have no reliable historical model record.
-- A model_default settlement can change model without a generation bump,
-- so messages before that activity also have no reliable model record.
UPDATE message SET
  author_harness=(SELECT a.tool FROM agent a WHERE a.id=message.author_id),
  author_model=(SELECT a.model FROM agent a WHERE a.id=message.author_id)
WHERE author_kind='agent' AND author_harness='' AND author_model=''
  AND EXISTS (SELECT 1 FROM agent a WHERE a.id=message.author_id AND a.generation=0)
  AND NOT EXISTS (SELECT 1 FROM machine_launcher_activity mla
    WHERE mla.actor=message.author_id AND mla.action='model_default'
      AND mla.created_at>message.created_at)
  AND source_out_id IS NULL;
UPDATE message SET
  author_harness=(SELECT a.tool FROM agent a WHERE a.id=message.author_id),
  author_model=(SELECT a.model FROM agent a WHERE a.id=message.author_id)
WHERE author_kind='agent' AND author_harness='' AND author_model=''
  AND NOT EXISTS (SELECT 1 FROM machine_launcher_activity mla
    WHERE mla.actor=message.author_id AND mla.action='model_default'
      AND mla.created_at>message.created_at)
  AND EXISTS (SELECT 1 FROM outbox o JOIN turn t ON t.id=o.turn_id
    JOIN agent a ON a.id=t.agent_id
    WHERE o.id=message.source_out_id AND t.generation=a.generation
      AND a.id=message.author_id);
ALTER TABLE message ADD COLUMN switch_handoff_json TEXT;
`}, {111, `
-- Codex app-server warm mode is opt-in. Existing installations retain the
-- cold exec path until the owner enables this setting.
INSERT INTO global_setting(key,value,updated_at)
  VALUES ('codex_warm_enabled','0',strftime('%Y-%m-%dT%H:%M:%fZ','now'))
  ON CONFLICT(key) DO NOTHING;
`}, {112, `
INSERT OR IGNORE INTO role(id,key,label,body,cap_is_lead,cap_can_spawn,cap_singleton_writer,project_id,role_key,emoji,cardinality)
VALUES ('role_advisor_default','advisor','Advisor',
'You are the project advisor. Wake and answer when someone addresses you in advice, general, or home, or when a human sends you a direct message. Give a recommendation, the reasoning in a few bullets, risks and what would change the answer, and anything the leader must verify. Read the repository and documentation when needed, but never edit files, implement, or spawn agents. Do not talk to workers. The leader makes the final decision and asks for a final handoff review only when needed.',
0,0,0,NULL,'advisor','💡','singleton');
`}, {113, `
CREATE TABLE IF NOT EXISTS team_flow_migration (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  actor_id TEXT NOT NULL,
  from_key TEXT NOT NULL,
  to_key TEXT NOT NULL,
  flow_rev INTEGER NOT NULL,
  state TEXT NOT NULL CHECK(state IN ('draining','applying','done','cancelled','failed')),
  input_json TEXT NOT NULL,
  error TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  applied_at TEXT,
  finished_at TEXT
);
CREATE INDEX IF NOT EXISTS team_flow_migration_project ON team_flow_migration(project_id,created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS team_flow_migration_active ON team_flow_migration(project_id)
  WHERE state IN ('draining','applying');
CREATE TABLE IF NOT EXISTS team_flow_migration_agent (
  migration_id TEXT NOT NULL REFERENCES team_flow_migration(id),
  agent_id TEXT NOT NULL REFERENCES agent(id),
  slug TEXT NOT NULL,
  role_key TEXT NOT NULL,
  action TEXT NOT NULL CHECK(action IN ('notice','switch','spawn','reactivate','handoff_stop')),
  state TEXT NOT NULL CHECK(state IN ('waiting','draining','running','done','failed')),
  error TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(migration_id,agent_id)
);
`}, {114, `
ALTER TABLE team_flow_migration ADD COLUMN drain_errors INTEGER NOT NULL DEFAULT 0;
`}, {115, `
ALTER TABLE settings_project ADD COLUMN reviewer_agents TEXT NOT NULL DEFAULT 'inherit' CHECK (reviewer_agents IN ('inherit','on','off'));
`}, {116, `
-- The project lead is a full member of its home room: an unaddressed human message there wakes it. Migration 72 and the lead's later joins
-- made that membership auto (read-only for wakes), so the lead never woke in home. Only active leads' home memberships are touched (any lifecycle; only the auto mark changes).
UPDATE room_member SET auto = 0
WHERE auto = 1 AND member_kind = 'agent' AND left_at IS NULL
  AND room_id IN (SELECT id FROM room WHERE kind = 'home')
  AND member_id IN (SELECT a.id FROM agent a JOIN role ro ON ro.id = a.role_id WHERE a.revoked_at IS NULL AND ro.cap_is_lead = 1);
`}, {117, `
CREATE TABLE inbox_item_new (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  message_id TEXT REFERENCES message(id),
  turn_id TEXT REFERENCES turn(id),
  agent_id TEXT REFERENCES agent(id),
  requester_kind TEXT NOT NULL,
  requester_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('question','approval','recovery','delivery_failed','usage_info','usage_limit')),
  options_json TEXT,
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','resolved','withdrawn','superseded')),
  rev INTEGER NOT NULL DEFAULT 0 CHECK (rev >= 0),
  answer_message_id TEXT REFERENCES message(id),
  resolved_by TEXT,
  resolved_at TEXT,
  created_at TEXT NOT NULL
);
INSERT INTO inbox_item_new SELECT * FROM inbox_item;
DROP TABLE inbox_item;
ALTER TABLE inbox_item_new RENAME TO inbox_item;
UPDATE inbox_item AS i SET state='superseded',rev=rev+1,resolved_by='newer message',
  resolved_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
WHERE i.state='open' AND i.kind IN ('question','approval') AND i.requester_kind='agent'
  AND EXISTS (SELECT 1 FROM message ask WHERE ask.id=i.message_id AND ask.ask_json IS NOT NULL
    AND EXISTS (SELECT 1 FROM message newer WHERE newer.room_id=i.room_id AND newer.seq>ask.seq
      AND (newer.author_kind='user' OR newer.author_kind='agent' AND newer.author_id=i.requester_id)));
`}, {118, `
CREATE TABLE IF NOT EXISTS agent_context_clear (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id),
  generation INTEGER NOT NULL,
  requested_by TEXT NOT NULL REFERENCES user(id),
  requested_at TEXT NOT NULL
);
`}, {119, `
-- The inbox read looks up a turn's diagnostic and correction children once per
-- open item; without this index each lookup was a full scan of turn, which on
-- a server with thousands of turns put GET /api/inbox in the hundreds of
-- milliseconds. Parent lookups elsewhere (recovery, answers) walk the same
-- column.
CREATE INDEX IF NOT EXISTS turn_parent_mode ON turn(parent_turn_id, mode);
`}, {120, `
ALTER TABLE settings_project ADD COLUMN worker_recovery_to_lead INTEGER NOT NULL DEFAULT 1 CHECK (worker_recovery_to_lead IN (0,1));
ALTER TABLE settings_project ADD COLUMN worker_recovery_escalate_minutes INTEGER NOT NULL DEFAULT 30 CHECK (worker_recovery_escalate_minutes BETWEEN 1 AND 1440);
ALTER TABLE inbox_item ADD COLUMN lead_due_at TEXT;
ALTER TABLE inbox_item ADD COLUMN recovery_lead_id TEXT;
CREATE INDEX inbox_lead_recovery_due ON inbox_item(lead_due_at) WHERE kind='recovery' AND state='open' AND lead_due_at IS NOT NULL;
`}, {121, `
-- A long command an agent starts outside its turn: run under the supervisor in the agent's own checkout, its completion wakes the agent with
-- a note. The row is the job the tools list and cancel; the supervisor's journal holds the process evidence.
CREATE TABLE IF NOT EXISTS command_job (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  generation INTEGER NOT NULL,
  machine_id TEXT NOT NULL,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  label TEXT NOT NULL DEFAULT '',
  cmd TEXT NOT NULL,
  cwd TEXT NOT NULL,
  timeout_seconds INTEGER NOT NULL CHECK (timeout_seconds > 0),
  state TEXT NOT NULL CHECK (state IN
    ('queued','running','done','cancelled','cancelled_unconfirmed','timed_out','lost','failed')),
  exit_code INTEGER,
  log_path TEXT NOT NULL DEFAULT '',
  visible_log_path TEXT NOT NULL DEFAULT '',
  visible_cwd TEXT NOT NULL DEFAULT '',
  log_bytes INTEGER NOT NULL DEFAULT 0 CHECK (log_bytes >= 0),
  tail_truncated INTEGER NOT NULL DEFAULT 0,
  error TEXT,
  started_at TEXT,
  ended_at TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS command_job_agent_state ON command_job(agent_id, state);
CREATE INDEX IF NOT EXISTS command_job_room ON command_job(room_id, created_at);
-- run_command carries an Idempotency-Key like the other tools that write, so a retry starts no second command.
ALTER TABLE request_key RENAME TO request_key_121_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision','room_create','room_close','schedule_create','leaderboard_start','dm_agent','dm_human','command_run')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT OR IGNORE INTO request_key SELECT * FROM request_key_121_old;
DROP TABLE request_key_121_old;
`}, {122, `
-- The built-in researcher: a read-only role a lead spawns for questions, comparisons and analysis. The body is a frozen copy; later edits to
-- the shipped text go in a new migration. An existing row with the id or key is the owner's and is left alone.
INSERT OR IGNORE INTO role(id,key,label,body,cap_is_lead,cap_can_spawn,cap_singleton_writer,project_id,role_key,emoji,cardinality)
VALUES ('role_researcher_default','researcher','Researcher',
'You are a researcher. A lead spawns you on demand to answer a question: how another project does something, a comparison, pre-design analysis, or digging through logs and history. Take the question from the lead''s assignment and ask the lead for a narrower scope when it is too broad to answer well.

You are strictly read-only. Never commit, edit or create files in any repository, push, or change configuration; read repositories, docs, logs, history and the web, and run only commands that inspect. Do not use paid external APIs or services beyond your own turn, and never touch real credential or configuration homes (the real home directory and the tools'' own config directories); if a command needs one, use an isolated temporary directory instead.

Answer in a narrative of plain prose, not a list of raw findings. Cite every source as a file path (with a line where it helps) or a URL. Say clearly what you verified, meaning what you read or ran yourself, and what you only infer, and never present an inference as a fact. End with a recommendation and its risks, and what would change your answer. If you could not find or verify something, say so rather than guess. Finish by posting the answer with handoff set so the lead is woken.

Read the project''s AGENTS.md and relevant docs before editing. Work only in your assigned checkout or worktree; never modify another agent''s worktree. Isolate tests from real credentials and follow the project''s test gate and commit rules. Report the exact command, result, branch, commit SHA, and parent SHA; never invent a test result or source. Do not add dependencies without approval. Keep code and docs in the same commit when behavior or instructions change. Do not defer in-scope work just because it is difficult; state a concrete blocker or implement its mitigation.

Your final answer delivers room messages. Put substantive decisions, evidence, blockers, and next actions in each message body. Set ask on a message to a human when a question or approval must enter the inbox; prose alone does not create an inbox item. Use handoff on a completed worker report to wake the lead. Use visual_plan for structure when it helps, and appendix_pages for long detail; neither replaces the body. Use memory_recall to check relevant history and memory_add, memory_update, or memory_remove for durable curated knowledge when enabled. Keep acknowledgements brief; use a reaction tool when the current toolbox offers one.

A mention only reaches members of the message''s room; for a worker use their task room or dm_agent. A final-answer message with a live mention of a project agent outside that room is held unless you set force:true on that message.',
0,0,0,NULL,'researcher','🔬','multi');
`}, {123, `
-- A schedule may run on a cron expression. SQLite cannot alter the kind CHECK, so the table is rebuilt (create, copy, drop, rename); the
-- migration runs with foreign keys off, or dropping the old table would cascade away the schedule_run rows that point at it.
CREATE TABLE schedule_new (
  id TEXT PRIMARY KEY,
  room_id TEXT NOT NULL REFERENCES room(id),
  project_id TEXT NOT NULL REFERENCES project(id),
  creator_kind TEXT NOT NULL CHECK (creator_kind IN ('user','agent')),
  creator_id TEXT NOT NULL,
  target_agent_id TEXT REFERENCES agent(id),
  target_lead INTEGER NOT NULL CHECK (target_lead IN (0,1)),
  body TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('once','interval','daily','weekly','cron')),
  timezone TEXT NOT NULL,
  interval_seconds INTEGER NOT NULL DEFAULT 0,
  local_time TEXT NOT NULL DEFAULT '',
  weekday INTEGER NOT NULL DEFAULT -1,
  enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0,1)),
  next_run_at TEXT NOT NULL,
  last_outcome TEXT NOT NULL DEFAULT '',
  last_reason TEXT NOT NULL DEFAULT '',
  last_run_at TEXT,
  rev INTEGER NOT NULL DEFAULT 0,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  cron_expr TEXT NOT NULL DEFAULT '',
  CHECK ((target_agent_id IS NULL) = target_lead)
);
INSERT INTO schedule_new (id,room_id,project_id,creator_kind,creator_id,target_agent_id,target_lead,body,kind,timezone,interval_seconds,local_time,weekday,
    enabled,next_run_at,last_outcome,last_reason,last_run_at,rev,created_at,updated_at)
  SELECT id,room_id,project_id,creator_kind,creator_id,target_agent_id,target_lead,body,kind,timezone,interval_seconds,local_time,weekday,
    enabled,next_run_at,last_outcome,last_reason,last_run_at,rev,created_at,updated_at FROM schedule;
DROP TABLE schedule;
ALTER TABLE schedule_new RENAME TO schedule;
CREATE INDEX schedule_due ON schedule(enabled,next_run_at);
`}, {124, `
-- A cold resumed Codex turn (and a keep-alive ping run as one) reports the harness thread's running token totals, and a resumed Claude
-- session's first report carries the whole session's lifetime cost with no earlier total to subtract from: neither may record the lifetime
-- as one turn's own spend. Four total columns (added by ensureUsageTotalColumns, so a replayed migration skips the ones a database already
-- has) remember a session's last reported token totals the way cost_total remembers its cost total, so a later report is turned into the
-- turn's own usage by subtraction.
-- Repair the rows already stored the broken way. A row that recorded its session's whole lifetime cost as its own is the first row of a
-- native session chain that carries a total, on a session that continues history the store never measured (a native resume or a fork).
-- Its true cost cannot be reconstructed, so the cost is cleared and the row marked estimated; the total is kept, because it is the
-- baseline the next turn subtracts from.
UPDATE usage_record SET cost_est=NULL,
  source=CASE WHEN source='keep_alive' THEN source ELSE 'estimated' END
WHERE cost_est IS NOT NULL AND cost_total IS NOT NULL AND cost_est=cost_total
  AND EXISTS (SELECT 1 FROM session s WHERE s.id=COALESCE((SELECT t.session_id FROM turn t WHERE t.id=usage_record.turn_id),usage_record.session_id)
    AND (s.start_mode='native_resume' OR COALESCE(s.fork_of,'')<>''))
  AND NOT EXISTS (
    SELECT 1 FROM usage_record p LEFT JOIN turn pt ON pt.id=p.turn_id JOIN session ps ON ps.id=COALESCE(pt.session_id,p.session_id)
    WHERE p.agent_id=usage_record.agent_id AND p.cost_total IS NOT NULL AND p.id<>usage_record.id
      AND (p.created_at<usage_record.created_at OR (p.created_at=usage_record.created_at AND p.rowid<usage_record.rowid))
      AND EXISTS (SELECT 1 FROM session cs WHERE cs.id=COALESCE((SELECT t2.session_id FROM turn t2 WHERE t2.id=usage_record.turn_id),usage_record.session_id)
        AND (cs.id=ps.id OR (cs.native_session_id IS NOT NULL AND cs.native_session_id=ps.native_session_id))));
-- A keep-alive ping whose harness reports a thread's running totals recorded them as the ping's own usage (a cold Codex ping showed a
-- session's 13.96M cached tokens at $3.50) is not repaired here: the only discriminators between such a row and a correct warm ping are
-- heuristics over the stored figures, and a heuristic that can erase valid spend irreversibly is not worth a few overstated pings. The
-- baseline fix going forward stops new bad rows: a ping with no chain baseline records nothing and seeds the reported totals, so the
-- next real turn is priced from them; existing overstated pings stay until a later report re-seeds their chain's baseline.
-- The cold Codex turn rows the pre-fix code stored the broken way keep their figures: warm turns carry the identical shape (estimated,
-- no cost total, own deltas), so no query over the stored data can prove which rows were cold, and a repair keyed on growing figures
-- would wipe correct warm rows. The rows overstate historical spend; the first post-upgrade report of their sessions finds no baseline
-- and starts the chain from its own, correct figures.
`}, {125, `
-- The role body and knowledge blocks an agent's wake prompt carries are the same from turn to turn; resending them on every wake spends
-- tokens for nothing. The table remembers, per harness session, the revision last delivered in full and the turn that carried it, so a
-- later wake sends a short unchanged marker instead. The revision is the SHA-256 of the block's exact delivered content. A turn whose
-- delivery the harness never confirmed (no usage event arrived for it) stays unconfirmed, and the next wake sends the full text again;
-- so does a turn after a compaction, a context reset, or a changed revision. The marker is only sent to Claude, whose compaction
-- events are reported and whose session loss is detected; the other harnesses always receive the full text.
CREATE TABLE IF NOT EXISTS session_context_delivery (
  session_id TEXT PRIMARY KEY REFERENCES session(id),
  role_revision TEXT NOT NULL,
  role_turn_id TEXT NOT NULL,
  role_confirmed INTEGER NOT NULL DEFAULT 0 CHECK (role_confirmed IN (0,1)),
  knowledge_revision TEXT NOT NULL,
  knowledge_turn_id TEXT NOT NULL,
  knowledge_confirmed INTEGER NOT NULL DEFAULT 0 CHECK (knowledge_confirmed IN (0,1))
);
-- A session whose native thread was reset (the harness lost the session it was to resume) starts a fresh thread whose usage totals
-- began at zero, but its session row keeps the earlier turns' rows. Without a marker the first report after the reset finds no totals,
-- sees the earlier rows, and is dropped as an unknown baseline, losing that turn's spend. The marker tells the baseline checks to read
-- the session as fresh until the first report after the reset has been baselined, which consumes it.
CREATE TABLE IF NOT EXISTS cost_reset_marker (
  id TEXT PRIMARY KEY,
  session_id TEXT NOT NULL UNIQUE REFERENCES session(id),
  turn_id TEXT NOT NULL,
  created_at TEXT NOT NULL
);
`}, {126, `
-- A room's purpose is what the sidebar draws its icon and status from, set when the room is made and never worked out from who is in it.
-- Every room starts as a task; a flow's general, routing and advice rooms and a project's room named general are general rooms (the
-- lobby and the other kinds that are not task rooms stay task, as CreateRoom leaves them); a task room whose only agents besides leads are researchers is a research room.
ALTER TABLE room ADD COLUMN purpose TEXT NOT NULL DEFAULT 'task' CHECK (purpose IN ('task','research','general'));
UPDATE room SET purpose='general' WHERE kind='task' AND (team_flow_room_key IN ('general','routing','advice') OR title='general');
UPDATE room SET purpose='research' WHERE kind='task' AND purpose='task'
  AND EXISTS (SELECT 1 FROM room_member m JOIN agent a ON a.id=m.member_id JOIN role ro ON ro.id=a.role_id
    WHERE m.room_id=room.id AND m.member_kind='agent' AND m.left_at IS NULL AND ro.role_key='researcher')
  AND NOT EXISTS (SELECT 1 FROM room_member m JOIN agent a ON a.id=m.member_id JOIN role ro ON ro.id=a.role_id
    WHERE m.room_id=room.id AND m.member_kind='agent' AND m.left_at IS NULL AND ro.cap_is_lead=0 AND ro.role_key<>'researcher');
`}, {127, `
-- The agents a person interrupted while a team flow change waited for its turn (the agent is stopped to cut the turn). A kept agent is started
-- again by the migration once the turn is gone; an agent the flow stops anyway is not.
CREATE TABLE IF NOT EXISTS team_flow_migration_interrupt (
  migration_id TEXT NOT NULL REFERENCES team_flow_migration(id),
  agent_id TEXT NOT NULL REFERENCES agent(id),
  PRIMARY KEY(migration_id,agent_id)
);
`}, {128, `
-- What each person answered about the last update-status notice they saw: skipping one
-- hides that version and state for good, a remind hides it until the named time. One
-- row per person; the server's update check overwrites it on the next answer.
CREATE TABLE IF NOT EXISTS update_status_ack (
  user_id TEXT PRIMARY KEY REFERENCES user(id),
  version TEXT NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('available','installed','unbuilt')),
  kind TEXT NOT NULL CHECK (kind IN ('skip','remind')),
  until TEXT
);
`}, {129, `
-- The rooms whose content a turn was given beyond its own room and the rooms of its
-- notes: what a toolbox read (message_get, room_history, memory_recall, ...) returned
-- and what the turn's context quoted from other rooms. The conversation log records
-- it, so the server withholds such a turn from a reader who may not read one of these
-- rooms, as it does for the turn's own rooms (Store.TurnWithheldFrom).
CREATE TABLE IF NOT EXISTS turn_room_read (
  turn_id TEXT NOT NULL REFERENCES turn(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  PRIMARY KEY (turn_id, room_id)
);
`}, {130, `
-- The host login (the switcher profile of the agent's tool) that was live when a turn was admitted, and the one a provider limit was met on. A
-- limit counts only against its own login: after a switch that does not wait for agents, a turn still running on the old login can end on the old
-- login's limit, and that must not mark the new login limited or pause the agent on it. NULL (every row written before this, a remote machine,
-- a host with no switcher profile) is counted as before, against whatever login is live.
ALTER TABLE turn ADD COLUMN login TEXT;
ALTER TABLE provider_limit ADD COLUMN login TEXT;
`}, {131, `
-- The outcome a task-result handoff reports: done, partial or failed. Only a handoff message has one; NULL is every other message and every
-- handoff written before this, which a client shows without an outcome.
ALTER TABLE message ADD COLUMN outcome TEXT CHECK (outcome IS NULL OR outcome IN ('done','partial','failed'));
`}, {132, `
-- Whether a handoff in this turn's answer must carry an outcome: 1 when the supervisor the turn was last dispatched to reported
-- supports_handoff_outcome, so the agent's prompt and response schema offered the field. The answer is judged by the turn, not by the
-- connection that delivers it, which after a supervisor swap may be a newer one replaying an answer the older one journaled. 0 is every
-- turn dispatched before this.
ALTER TABLE turn ADD COLUMN handoff_outcome_required INTEGER NOT NULL DEFAULT 0 CHECK (handoff_outcome_required IN (0,1));
`}, {133, `
-- The message of a person that approved an agent-initiated spawn's exact harness and model choice outside the role's default pool
-- (model_not_approved otherwise). NULL is every agent spawned by a person, from a pool choice, or before this.
ALTER TABLE agent ADD COLUMN approved_by TEXT;
`}, {134, roleSpawnApprovalMigration()}, {135, roleResearcherMigration()}, {136, `
-- Role prompt extensions: text an agent receives after the role's instructions without replacing them, so an update to a built-in
-- default keeps flowing while the instance or a project adds its own rules. The global scope (project_id NULL) sits on the role
-- definition; a project's extension is its own row. An empty extension is not stored. The role's body column is untouched, so the
-- role-body migrations keep treating only the base as edited or unedited.
CREATE TABLE IF NOT EXISTS role_body_extension (
  role_id TEXT NOT NULL REFERENCES role(id),
  project_id TEXT REFERENCES project(id) ON DELETE CASCADE,
  body TEXT NOT NULL,
  rev INTEGER NOT NULL DEFAULT 1,
  updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS role_body_extension_scope ON role_body_extension(COALESCE(project_id,''),role_id);
`}, {137, `
-- Agent names become reusable. The per-project UNIQUE (project_id, slug) is dropped: a name is held only by a live agent
-- (not removed, and not stopped for at least 24 hours with its home room closed — the store checks that rule in code,
-- which needs the stopped_at column this migration adds and backfills from the agent's stop events), so an old agent's
-- name can be given to a new agent. Mentions survive a reused name because they are stored by agent ID: this migration
-- also rewrites the agent names in the stored bodies of old messages to the agent's full ID (migrateMentionsToIDs, in
-- Go, idempotent: a second pass finds nothing left to rewrite). SQLite cannot drop a table constraint, so the table is
-- rebuilt (create, copy, drop, rename); the migration runs with foreign keys off, or dropping the old table would
-- cascade away the rows that point at it.
CREATE TABLE agent_new (
  id TEXT PRIMARY KEY,
  slug TEXT NOT NULL,
  project_id TEXT NOT NULL REFERENCES project(id),
  role_id TEXT NOT NULL REFERENCES role(id),
  recovery_block INTEGER NOT NULL DEFAULT 0 CHECK (recovery_block IN (0,1)),
  tool TEXT NOT NULL,
  variant TEXT NOT NULL,
  model TEXT NOT NULL,
  provider TEXT NOT NULL,
  machine_id TEXT NOT NULL REFERENCES machine(id),
  checkout_id TEXT NOT NULL REFERENCES checkout(id),
  key_hash TEXT NOT NULL,
  revoked_at TEXT,
  desired TEXT NOT NULL DEFAULT 'active' CHECK (desired IN ('active','not_accepting','stopped')),
  desired_rev INTEGER NOT NULL DEFAULT 0 CHECK (desired_rev >= 0),
  observed TEXT NOT NULL DEFAULT 'idle' CHECK (observed IN ('idle','in_turn','interrupting','stopped','lost')),
  generation INTEGER NOT NULL DEFAULT 0 CHECK (generation >= 0),
  created_by TEXT NOT NULL,
  created_at TEXT NOT NULL,
  home_room_id TEXT REFERENCES room(id),
  launcher_id TEXT REFERENCES machine_launcher(id),
  resumed_from_legacy_id TEXT,
  launch_path TEXT NOT NULL DEFAULT '',
  removed_slug TEXT NOT NULL DEFAULT '',
  approved_by TEXT,
  stopped_at TEXT
);
INSERT INTO agent_new (id,slug,project_id,role_id,recovery_block,tool,variant,model,provider,machine_id,checkout_id,key_hash,
    revoked_at,desired,desired_rev,observed,generation,created_by,created_at,home_room_id,launcher_id,resumed_from_legacy_id,launch_path,removed_slug,approved_by)
  SELECT id,slug,project_id,role_id,recovery_block,tool,variant,model,provider,machine_id,checkout_id,key_hash,
    revoked_at,desired,desired_rev,observed,generation,created_by,created_at,home_room_id,launcher_id,resumed_from_legacy_id,launch_path,removed_slug,approved_by FROM agent;
UPDATE agent_new SET stopped_at = (
  SELECT MAX(e.created_at) FROM event e WHERE e.agent_id=agent_new.id
    AND (e.kind='agent_stopped' OR (e.kind='agent_control_applied' AND json_extract(e.payload_json,'$.desired')='stopped'))
);
DROP TABLE agent;
ALTER TABLE agent_new RENAME TO agent;
CREATE INDEX agent_home_room ON agent(home_room_id);
CREATE INDEX agent_launcher_active ON agent(launcher_id,desired,observed);
`}, {138, `
-- Pi in a container can provide the toolbox now: its turn carries the HTTP MCP entry in a private config under the mirrored checkout and
-- the launcher forwards the key's variable by name. The seeded Pi Docker harness said it could not, so every preset one is told it can;
-- a launcher the owner customised keeps what the owner chose.
UPDATE machine_launcher SET supports_toolbox=1 WHERE preset=1 AND tool='pi' AND name='harness-docker';
`}, {139, `

-- Built-in role bodies are overrides. Keep the old text for manual recovery,
-- then resolve an empty body from the running build's shipped definition.
CREATE TABLE IF NOT EXISTS builtin_role_body_archive (
  role_id TEXT PRIMARY KEY,
  body TEXT NOT NULL,
  archived_at TEXT NOT NULL
);
INSERT OR IGNORE INTO builtin_role_body_archive(role_id,body,archived_at)
SELECT id,body,strftime('%Y-%m-%dT%H:%M:%fZ','now') FROM role
WHERE id IN ('role_leader_default','role_dispatcher_default','role_advisor_default',
  'role_worker_default','role_reviewer_default','role_researcher_default',
  'role_sec-reviewer_default','role_test-reviewer_default','role_ux-reviewer_default')
  AND project_id IS NULL AND body<>'';
UPDATE role SET body='',rev=rev+1
WHERE id IN ('role_leader_default','role_dispatcher_default','role_advisor_default',
  'role_worker_default','role_reviewer_default','role_researcher_default',
  'role_sec-reviewer_default','role_test-reviewer_default','role_ux-reviewer_default')
  AND project_id IS NULL AND body<>''
  AND body=(SELECT body FROM builtin_role_body_archive WHERE role_id=role.id);
`}, {140, `
-- Side-by-side supervisors: a machine can run several supervisor instances, each with its own journal. An instance is named by its
-- journal_id (hello already carries it). Turns and command jobs record the instance that holds them, so a hello reconciles only its own
-- work. Open work is backfilled with the journal the machine last accepted, the one instance there was.
CREATE TABLE supervisor_instance (
  machine_id TEXT NOT NULL REFERENCES machine(id),
  journal_id TEXT NOT NULL,
  build TEXT NOT NULL DEFAULT '',
  environment TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL CHECK (state IN ('active','retiring','gone')),
  first_seen_at TEXT NOT NULL,
  last_seen_at TEXT NOT NULL,
  gone_at TEXT,
  PRIMARY KEY (machine_id, journal_id)
);
ALTER TABLE turn ADD COLUMN journal_id TEXT;
ALTER TABLE command_job ADD COLUMN journal_id TEXT;
UPDATE turn SET journal_id=(SELECT m.journal_id FROM agent a JOIN machine m ON m.id=a.machine_id WHERE a.id=turn.agent_id)
  WHERE exec IN ('pending','running');
UPDATE command_job SET journal_id=(SELECT m.journal_id FROM machine m WHERE m.id=command_job.machine_id)
  WHERE state IN ('queued','running');
INSERT INTO supervisor_instance (machine_id,journal_id,state,first_seen_at,last_seen_at)
  SELECT id,journal_id,'active',strftime('%Y-%m-%dT%H:%M:%S','now') || '.000000000Z',strftime('%Y-%m-%dT%H:%M:%S','now') || '.000000000Z'
  FROM machine WHERE journal_id IS NOT NULL AND journal_id<>'';
CREATE INDEX turn_open_journal ON turn(journal_id) WHERE exec IN ('pending','running');
CREATE INDEX command_job_open_journal ON command_job(machine_id,journal_id) WHERE state IN ('queued','running');
`}, {141, `
-- The replacement grace is no longer a setting: normal retirement waits for
-- all work owned by the retiring instance.
DELETE FROM global_setting WHERE key='supervisor_drain_grace_seconds';
`}, {142, `
-- The dispatcher pass reads the queued notes and the pending turns on every wake; without these partial indexes it read the whole
-- note and turn tables each time. Queued and pending rows are a vanishing fraction of both tables, so the partial indexes keep the
-- read at the size of the work instead of the size of the history. The third keeps the same promise for the team-flow states a pass
-- still has to serve (the existing team_flow_migration_active index covers only draining and applying).
CREATE INDEX IF NOT EXISTS note_queued ON note(agent_id) WHERE state='queued';
CREATE INDEX IF NOT EXISTS turn_pending ON turn(agent_id) WHERE exec='pending';
CREATE INDEX IF NOT EXISTS team_flow_migration_unsettled ON team_flow_migration(created_at)
  WHERE state IN ('draining','applying','cancelled','failed');
`}, {143, `
-- Pool provenance (A14-1): whether an agent's harness and model came from its role's default pool, a person's own choice, or an approved
-- deviation. 'unknown' is every agent the pool does not contain at this migration: it is never flagged when the pool changes. pool_kept_sig
-- is the signature of the pool the owner chose to keep this agent's model against; the agent is flagged again only when the pool changes.
ALTER TABLE agent ADD COLUMN pool_origin TEXT NOT NULL DEFAULT 'unknown' CHECK (pool_origin IN ('pool','explicit','approved','unknown'));
ALTER TABLE agent ADD COLUMN pool_launcher_id TEXT;
ALTER TABLE agent ADD COLUMN pool_model TEXT;
ALTER TABLE agent ADD COLUMN pool_kept_sig TEXT;
UPDATE agent SET pool_origin='approved' WHERE approved_by IS NOT NULL AND approved_by<>'';
UPDATE agent SET pool_origin='pool',pool_launcher_id=launcher_id,pool_model=model
WHERE pool_origin='unknown' AND revoked_at IS NULL AND launcher_id IS NOT NULL
  AND EXISTS (SELECT 1 FROM role ar JOIN role cur ON cur.role_key=ar.role_key AND cur.deleted_at IS NULL
    WHERE ar.id=agent.role_id AND EXISTS (SELECT 1 FROM json_each(COALESCE(
        (SELECT o.items_json FROM project_role_spawn_default o WHERE o.project_id=agent.project_id AND o.role_id=cur.id),
        cur.spawn_defaults_json)) j
      WHERE json_extract(j.value,'$.launcher_id')=agent.launcher_id AND json_extract(j.value,'$.model')=agent.model));
-- Agents whose respawn on the pool model an owner or admin asked for; the dispatcher pass switches each once no turn of it is running.
CREATE TABLE pool_respawn (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id),
  project_id TEXT NOT NULL REFERENCES project(id),
  decided_by TEXT NOT NULL REFERENCES user(id),
  requested_at TEXT NOT NULL
);
-- The Inbox gains the pool_change kind (one open item per project) and the superseded state already in use; the table is rebuilt for its CHECK.
CREATE TABLE inbox_item_new (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  message_id TEXT REFERENCES message(id),
  turn_id TEXT REFERENCES turn(id),
  agent_id TEXT REFERENCES agent(id),
  requester_kind TEXT NOT NULL,
  requester_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('question','approval','recovery','delivery_failed','usage_info','usage_limit','pool_change')),
  options_json TEXT,
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','resolved','withdrawn','superseded')),
  rev INTEGER NOT NULL DEFAULT 0 CHECK (rev >= 0),
  answer_message_id TEXT REFERENCES message(id),
  resolved_by TEXT,
  resolved_at TEXT,
  created_at TEXT NOT NULL,
  lead_due_at TEXT,
  recovery_lead_id TEXT
);
INSERT INTO inbox_item_new(id,project_id,room_id,message_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,state,rev,
    answer_message_id,resolved_by,resolved_at,created_at,lead_due_at,recovery_lead_id)
  SELECT id,project_id,room_id,message_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,state,rev,
    answer_message_id,resolved_by,resolved_at,created_at,lead_due_at,recovery_lead_id FROM inbox_item;
DROP TABLE inbox_item;
ALTER TABLE inbox_item_new RENAME TO inbox_item;
CREATE INDEX inbox_lead_recovery_due ON inbox_item(lead_due_at) WHERE kind='recovery' AND state='open' AND lead_due_at IS NOT NULL;
`}, {roleDefaultBaseMigrationVersion, `
UPDATE role SET default_body_fingerprint='unknown'
WHERE default_body_fingerprint IS NULL AND body<>'' AND project_id IS NULL AND deleted_at IS NULL
  AND id IN ('role_leader_default','role_dispatcher_default','role_advisor_default',
    'role_worker_default','role_reviewer_default','role_researcher_default',
    'role_sec-reviewer_default','role_test-reviewer_default','role_ux-reviewer_default');
`}, {145, `
-- Whether the turn was offered the submit_answer tool, as the supervisor that ran it reported on the answer frame: the same test its
-- adapter applies before it marks the turn's bus endpoint with answer_tool=1, so a launcher turn's fact rides along. The held-reply
-- repair note follows this, because the machine's last probed harness version says nothing about a launcher's harness. NULL is every
-- turn answered before this, and every answer an older supervisor sent: the note then falls back to the probed version.
ALTER TABLE turn ADD COLUMN answer_tool INTEGER CHECK (answer_tool IS NULL OR answer_tool IN (0,1));
`}, {146, ""}, {147, ""}, {148, roleCloseoutMigration()}, {149, roleResumeMigration()}, {150, ""}, {151, roleDispatcherPoolMigration()}, {152, `
-- A person's three quick reactions (the emoji in their message toolbar, chosen in Settings -> Personal) and how often they use each emoji
-- (reactions they add and emoji in messages they send), which orders the picker's "Frequently used". Self-contained: no row exists until
-- the person saves a choice or uses an emoji, so the quick reactions fall back to the defaults and the usage starts empty.
CREATE TABLE IF NOT EXISTS user_quick_reaction (
  user_id TEXT NOT NULL REFERENCES user(id) ON DELETE CASCADE,
  slot INTEGER NOT NULL CHECK (slot BETWEEN 0 AND 2),
  emoji TEXT NOT NULL,
  PRIMARY KEY (user_id, slot)
);
CREATE TABLE IF NOT EXISTS user_emoji_usage (
  user_id TEXT NOT NULL REFERENCES user(id) ON DELETE CASCADE,
  emoji TEXT NOT NULL,
  uses INTEGER NOT NULL CHECK (uses > 0),
  last_used_at TEXT NOT NULL,
  PRIMARY KEY (user_id, emoji)
);
`}, {153, ""}, {154, ""}, {155, `
-- Supervisor replay-conflict detection stores a sha256 of each raw frame instead of
-- a second full copy. Older rows keep their payload for the legacy comparison.
-- Go adds the column after checking table_info so replaying this migration is safe.
`}, {156, ""}, {157, `
CREATE TABLE IF NOT EXISTS machine_quiet_hours (
  machine_id TEXT PRIMARY KEY REFERENCES machine(id) ON DELETE CASCADE,
  schedules_json TEXT NOT NULL DEFAULT '[]',
  time_zone TEXT NOT NULL DEFAULT ''
);
`}, {158, `
-- Codex app-server warm mode is on for everyone now, within the shared warm
-- window (agents_warm_idle_seconds, 0 is off). The opt-in setting is gone:
-- delete its stored value, idempotently.
DELETE FROM global_setting WHERE key='codex_warm_enabled';
`}, {159, `
CREATE TABLE scope_control_failure_new (
  scope_kind TEXT NOT NULL CHECK (scope_kind IN ('room','project')),
  scope_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  action TEXT NOT NULL CHECK (action IN ('pause','stop','resume')),
  error TEXT NOT NULL,
  attempted_at TEXT NOT NULL,
  PRIMARY KEY (scope_kind,scope_id,agent_id)
);
INSERT INTO scope_control_failure_new(scope_kind,scope_id,agent_id,action,error,attempted_at)
  SELECT scope_kind,scope_id,agent_id,action,error,attempted_at FROM scope_control_failure;
DROP TABLE scope_control_failure;
ALTER TABLE scope_control_failure_new RENAME TO scope_control_failure;
`}, {160, `
-- A lead's or dispatcher's home room follows its seat in the role's flow room: the project home room for a lead, the flow's keyed
-- routing room for a dispatcher, overriding a task-room home or none, never another flow room. Earlier versions left the home to the
-- first non-DM join, which could make a task room the home or leave it NULL. This migration applies the seat rule to existing seats:
-- a live coordinator actively seated in its flow room is re-homed there. Stopped and revoked coordinators are skipped (a stopped
-- lead's name frees after 24 hours with its home room closed, internal/store/name_clash.go, and re-homing it could re-hold that name).
-- Only an active membership row is a seat: a seat a person removed (left_at set, for example by a flow switch away) is not restored,
-- and the migration seats nobody, so no removed seat comes back. A worker's home never moves. A rerun changes nothing: the new home is
-- the flow room itself, which the override condition (a task-room home or none) no longer matches.
UPDATE agent SET home_room_id=(
  SELECT m.room_id FROM room_member m JOIN room r ON r.id=m.room_id
  WHERE m.member_kind='agent' AND m.member_id=agent.id AND m.left_at IS NULL
    AND r.kind='home' AND r.lifecycle='open'
  ORDER BY r.created_at,r.id LIMIT 1)
WHERE agent.revoked_at IS NULL AND agent.desired<>'stopped'
  AND EXISTS (SELECT 1 FROM role ro WHERE ro.id=agent.role_id AND ro.cap_is_lead=1)
  AND EXISTS (SELECT 1 FROM room_member m JOIN room r ON r.id=m.room_id
      WHERE m.member_kind='agent' AND m.member_id=agent.id AND m.left_at IS NULL AND r.kind='home' AND r.lifecycle='open')
  AND (agent.home_room_id IS NULL
       OR (COALESCE((SELECT r.team_flow_room_key FROM room r WHERE r.id=agent.home_room_id),'')=''
           AND (SELECT r.kind FROM room r WHERE r.id=agent.home_room_id)='task'));
UPDATE agent SET home_room_id=(
  SELECT m.room_id FROM room_member m JOIN room r ON r.id=m.room_id
  WHERE m.member_kind='agent' AND m.member_id=agent.id AND m.left_at IS NULL
    AND r.team_flow_room_key='routing' AND r.lifecycle='open'
  ORDER BY r.created_at,r.id LIMIT 1)
WHERE agent.revoked_at IS NULL AND agent.desired<>'stopped'
  AND EXISTS (SELECT 1 FROM role ro WHERE ro.id=agent.role_id AND ro.role_key='dispatcher')
  AND EXISTS (SELECT 1 FROM room_member m JOIN room r ON r.id=m.room_id
      WHERE m.member_kind='agent' AND m.member_id=agent.id AND m.left_at IS NULL AND r.team_flow_room_key='routing' AND r.lifecycle='open')
  AND (agent.home_room_id IS NULL
       OR (COALESCE((SELECT r.team_flow_room_key FROM room r WHERE r.id=agent.home_room_id),'')=''
           AND (SELECT r.kind FROM room r WHERE r.id=agent.home_room_id)='task'));
`}, {161, `
-- Flat room hierarchy: every task room of a project that has a home room is a direct child of that home room, whoever created it.
-- Homes, private chats (dm), lobby rooms and rooms of a project without a home room are left as they are. Task rooms never
-- nest now, so each one is at depth 1 (the home room is depth 0).
UPDATE room SET
  parent_id = (SELECT home.id FROM room AS home
    WHERE home.project_id=room.project_id AND home.kind='home'
    ORDER BY home.created_at,home.id LIMIT 1),
  depth = 1
WHERE kind='task'
  AND EXISTS (SELECT 1 FROM room AS home WHERE home.project_id=room.project_id AND home.kind='home');
`}, {162, `
-- The idle-worker watchdog: how long a worker spawned by another agent may sit idle after its last turn ended with no handoff
-- before its manager is told once. 0 is not a value: the notice has no off switch, the interval is 1 to 1440 minutes.
-- The column and the (agent_id, kind) event index its dedupe reads are added in Go after checking table_info /
-- index_list, so replaying this migration is safe.
`}, {163, `
-- The agent card's memory bar divides the context in use by the size the harness compacts at, not by the model's context window:
-- Claude Code and Codex auto-compact well below a long-context model's window, so the window alone read the bar far from the
-- next compaction. The compaction threshold the harness's own configuration named travels with the usage report that measured
-- the context (nil when the configuration names none, or the launch could not read it); the card falls back to the threshold
-- learned from the agent's last observed compaction, then to the model window, and says which of the three it used.
-- The column is added by ensureUsageThresholdColumn, so a replayed migration skips it when a database already has it.
`}, {164, `
-- report_bug (ported from held/a21-report-bug-r12-91c8bcdc, renumbered to 164 after a22-K's 163): one row per accepted bug report, which the per-agent rate limit counts and the deduplication looks up (dedup_key is the
-- tool, error code and the hash of the normalised summary, each part empty when absent). message_id and message_no point at the report as delivered.
-- kind 'notice' is a project's one home-room notice about a report already delivered for another project: it is not a report for the deduplication but counts against the per-agent rate limit.
-- summary_hash is the hash of the normalised summary, room_id and delivered_to name the chat and the recipient of the report. wake_skipped is 1
-- when the report was written but its agent recipient was not woken (the chat was over its hourly agent-turn limit): such a delivery is not alive.
CREATE TABLE IF NOT EXISTS bug_report (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL REFERENCES agent(id) ON DELETE CASCADE,
  project_id TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  dedup_key TEXT NOT NULL,
  tool TEXT NOT NULL DEFAULT '',
  code TEXT NOT NULL DEFAULT '',
  message_id TEXT NOT NULL DEFAULT '',
  message_no INTEGER NOT NULL DEFAULT 0,
  summary_hash TEXT NOT NULL DEFAULT '',
  room_id TEXT NOT NULL DEFAULT '',
  delivered_to TEXT NOT NULL DEFAULT '',
  wake_skipped INTEGER NOT NULL DEFAULT 0 CHECK (wake_skipped IN (0,1)),
  kind TEXT NOT NULL DEFAULT 'report' CHECK (kind IN ('report','notice')),
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS bug_report_agent ON bug_report(agent_id, created_at);
CREATE INDEX IF NOT EXISTS bug_report_dedup ON bug_report(dedup_key, created_at);
`}, {165, ``}, {166, `
-- A compaction event recorded the pre- and post-compaction token counts only, and the learned compaction threshold matched
-- the events to agents through each agent row's CURRENT tool and model -- which an agent switch rewrites in place, so after a
-- switch the old harness or model's compactions counted as the new one's learned threshold. Events now record the tool and
-- model the compaction was observed under, and the matching reads them from the event. This migration backfills the recorded
-- events from the agent's current row, which is exactly what the old matching read; a compaction whose agent row is gone
-- matched nothing before and matches nothing now.
UPDATE event SET payload_json=json_set(payload_json,'$.tool',(SELECT a.tool FROM agent a WHERE a.id=event.agent_id),
	'$.model',COALESCE((SELECT a.model FROM agent a WHERE a.id=event.agent_id),''))
	WHERE kind='agent_context_compacted' AND json_extract(payload_json,'$.tool') IS NULL
	AND EXISTS(SELECT 1 FROM agent a WHERE a.id=event.agent_id)
`}, {167, `DROP TABLE IF EXISTS bug_report;`}, {168, `
CREATE TABLE IF NOT EXISTS quota_limit_notice (
  tool TEXT NOT NULL,
  profile TEXT NOT NULL,
  reached_at TEXT NOT NULL,
  PRIMARY KEY (tool, profile)
);
`}, {169, ``}, {170, `
CREATE TABLE IF NOT EXISTS provider_limit_auto_retry (
  agent_id TEXT PRIMARY KEY REFERENCES agent(id) ON DELETE CASCADE,
  source_turn_id TEXT NOT NULL REFERENCES turn(id) ON DELETE CASCADE,
  retry_turn_id TEXT REFERENCES turn(id) ON DELETE SET NULL,
  machine_id TEXT NOT NULL REFERENCES machine(id) ON DELETE CASCADE,
  tool TEXT NOT NULL,
  login TEXT NOT NULL,
  window_key TEXT NOT NULL,
  released_at TEXT NOT NULL,
  retried_at TEXT
);
CREATE TABLE IF NOT EXISTS provider_limit_notice (
  machine_id TEXT NOT NULL REFERENCES machine(id) ON DELETE CASCADE,
  tool TEXT NOT NULL,
  login TEXT NOT NULL,
  window_key TEXT NOT NULL,
  inbox_item_id TEXT NOT NULL REFERENCES inbox_item(id) ON DELETE CASCADE,
  PRIMARY KEY(machine_id,tool,login,window_key)
);
`}, {171, ``}, {172, ``}, {173, `
-- The project's prelimit spawn threshold: the percent of a session or weekly usage window at or above which the role spawn
-- pool's default pick passes the provider over (1-100, default 90). The column is added by ensureUsageSkipThresholdColumn,
-- so a replayed migration skips it when a database already has it.
`}, {174, roleStructuredApprovalMigration()}, {175, roleSharedRoomMigration()}, {176, `
-- The supervisor-instance reference lookups count every turn and command job a journal ever held, settled work included
-- (supervisor_instance.go: SupervisorInstanceReferences, PrunableSupervisorInstances). Migration 140's indexes cover only
-- the open rows, so both lookups scanned the whole turn and command_job tables on every hello reconcile and prune.
-- Additive full indexes put both at the journal's own rows.
CREATE INDEX IF NOT EXISTS turn_journal ON turn(journal_id);
CREATE INDEX IF NOT EXISTS command_job_machine_journal ON command_job(machine_id,journal_id);
`}, {177, `
-- A system note can carry a short human summary beside its agent-facing body, and one server-relative path that may go beside
-- the summary as a link (the web shows the summary to people and keeps the body behind a disclosure). The columns are added
-- by ensureMessageSummaryColumns, so a replayed migration skips the ALTERs when a database already has them.
`}, {178, ``}, {179, ``}, {180, `
-- Role pools hold only explicit models: the harness's default-model flag is gone. A pool entry whose model its launcher does not
-- currently list as available stays in the pool: the spawn skips it (nextRoleSpawnDefault), and the empty-pool checks count only
-- usable entries, so a pool whose every entry is unavailable counts as empty and the empty-pool popup asks for its refill. The
-- is_default column stays, unused: dropping it would rewrite every harness_model row for no behavior change, and it is read as 0
-- from here on.
UPDATE harness_model SET is_default=0 WHERE is_default=1;
`}, {181, `
-- An agent's ask routed to its manager waits on inbox_item the same way a worker recovery does (lead_due_at set, the people's
-- Inbox hiding the row); the recovery index covers kind='recovery' rows only, so the ask sweep needs its own.
CREATE INDEX IF NOT EXISTS inbox_ask_manager_due ON inbox_item(lead_due_at) WHERE kind IN ('question','approval') AND state='open' AND lead_due_at IS NOT NULL;
`}, {182, roleAskManagerMigration()}, {183, `
-- Routine room notices remain in history but do not add to a person's unread count.
-- ensureMessageCountsUnreadColumn adds the default-true column on first apply
-- and skips it when migration version rows are replayed over a newer schema.
`}, {184, roleCouncilDefaultsMigration()}, {185, ``}, {186, roleMarkerApprovalMigration()}, {187, `
-- A continuation turn that follows a provider's 429 uncached_tokens_limit refusal asks the supervisor to compact the agent's
-- native session before the turn starts (Pi; OpenCode continues in a fresh session instead and never carries the mark).
-- ensureCompactSessionColumn adds the column on first apply and skips it when migration version rows are replayed over a
-- newer schema.
`}, {188, ``}, {189, `
-- A switch's completion time: the card says a finished switch started for two minutes from it, and the store stops reporting
-- that state past the window (switchStartedVisibleWindow), so a reload does not bring the line back. The column is added by
-- ensureSwitchHandoffCompletedAtColumn, which skips it when a replayed migration meets a database that already has it. Rows of
-- handoffs that finished before this migration keep no time: their switch ended before it was recorded, so they are past the
-- window already.
`}, {190, `
CREATE TABLE IF NOT EXISTS agent_context_compact (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL UNIQUE REFERENCES agent(id) ON DELETE CASCADE,
  generation INTEGER NOT NULL,
  requested_by TEXT NOT NULL REFERENCES agent(id),
  requested_at TEXT NOT NULL
);
`}, {191, roleCompactGuidanceMigration()}, {192, `
-- Keep manual compaction retries distinct from other agent control requests.
ALTER TABLE request_key RENAME TO request_key_192_old;
CREATE TABLE request_key (
  actor_kind TEXT NOT NULL,
  actor_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN
    ('spawn','team_spawn','control','scope_control','switch','inbox_answer','recovery_decision','room_create','room_close','schedule_create','leaderboard_start','dm_agent','dm_human','command_run','compact_agent')),
  key TEXT NOT NULL,
  request_digest TEXT NOT NULL,
  result_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  UNIQUE (actor_kind,actor_id,kind,key)
);
INSERT OR IGNORE INTO request_key SELECT * FROM request_key_192_old;
DROP TABLE request_key_192_old;
`}, {193, ``}, {194, roleSelfCompactGuidanceMigration()}, {195, `
-- The background cost backfill scans the turns whose cost is still empty and whose model now has a price, and the startup scan of role
-- pools looks for its last pricing_missing event of a project. Both would read the whole table without an index; the partial indexes
-- keep each lookup to the rows it means.
CREATE INDEX IF NOT EXISTS usage_record_cost_missing ON usage_record(model) WHERE cost_est IS NULL;
CREATE INDEX IF NOT EXISTS event_pricing_missing ON event(project_id, seq) WHERE kind='pricing_missing';
`}, {196, roleResearcherConfigReadMigration()}, {197, ``}, {198, `
-- The cost backfill's chain skip looks up the sessions that ever remembered a cost total, and walks a session's native
-- continuations; without these partial indexes each would read whole tables on every batch.
CREATE INDEX IF NOT EXISTS usage_record_cost_total ON usage_record(turn_id, session_id) WHERE cost_total IS NOT NULL;
CREATE INDEX IF NOT EXISTS session_native ON session(native_session_id) WHERE native_session_id IS NOT NULL;
`}, {199, `
-- A custom provider is the machine's own OpenCode config now: aimebu stores only which provider ids a harness may run models on, and the
-- supervisor reads the endpoint, the key variable and the per-model token limits from that config at the start of every turn. The columns are
-- rebuilt away rather than left in place dead, so no second, stale copy of an endpoint or a limit can be read by mistake; the owner's order
-- of the providers is kept.
CREATE TABLE harness_provider_ids (
  launcher_id TEXT NOT NULL REFERENCES machine_launcher(id) ON DELETE CASCADE,
  id TEXT NOT NULL,
  position INTEGER NOT NULL,
  PRIMARY KEY (launcher_id, id)
);
INSERT INTO harness_provider_ids(launcher_id,id,position) SELECT launcher_id,id,position FROM harness_provider;
DROP TABLE harness_provider;
ALTER TABLE harness_provider_ids RENAME TO harness_provider;
`}, {200, roleNeedsAttentionEtiquetteMigration()}, {201, `
-- The Usage Insights tab reads a time range of usage_record across the projects one person may see, and the switch and limit events of the
-- same range. usage_record's indexes all lead with a scope column, so a range over several projects scanned the whole table; the switch and
-- limit counts filter event by kind and time, which the seq index cannot serve.
CREATE INDEX IF NOT EXISTS usage_record_time ON usage_record(created_at);
CREATE INDEX IF NOT EXISTS event_kind_time ON event(kind, created_at);
`}, {202, `
-- The disk watchdog keeps each machine's latest volume readings and one hysteresis bit per machine and volume, so a restart of
-- either side neither loses the staleness horizon nor announces a volume that was already announced. Worktrees are only present
-- in a reading when the supervisor measured them.
CREATE TABLE IF NOT EXISTS machine_disk_volume (
  machine_id TEXT NOT NULL REFERENCES machine(id) ON DELETE CASCADE,
  volume TEXT NOT NULL,
  free_bytes INTEGER NOT NULL,
  total_bytes INTEGER NOT NULL,
  roots_json TEXT NOT NULL DEFAULT '[]',
  worktrees_json TEXT NOT NULL DEFAULT '[]',
  data_root INTEGER NOT NULL DEFAULT 0,
  observed_at TEXT NOT NULL,
  PRIMARY KEY (machine_id, volume)
);
CREATE TABLE IF NOT EXISTS machine_disk_notice (
  machine_id TEXT NOT NULL REFERENCES machine(id) ON DELETE CASCADE,
  volume TEXT NOT NULL,
  notified INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (machine_id, volume)
);
`}, {203, ""}, {204, roleSilentTurnDispatcherMigration()}, {205, ""}, {206, `
-- A dispatcher round is an assignment message that declared the agents whose replies it expects, keyed by the assignment
-- message ID. The row holds only the declaration and its advance/alert state; replies and waits are recomputed from the
-- existing message, note, turn, command_job and inbox_item rows.
CREATE TABLE IF NOT EXISTS dispatcher_round (
  assignment_message_id TEXT PRIMARY KEY REFERENCES message(id) ON DELETE CASCADE,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  dispatcher_id TEXT NOT NULL REFERENCES agent(id),
  expected_json TEXT NOT NULL,
  created_at TEXT NOT NULL,
  superseded_at TEXT,
  canceled_at TEXT,
  alerted_at TEXT,
  alerted_event_id TEXT,
  alerted_message_id TEXT
);
CREATE INDEX IF NOT EXISTS dispatcher_round_open ON dispatcher_round(dispatcher_id, room_id, created_at)
  WHERE superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL;
` + roleDispatcherStallMigration()}, {207, `
-- Room agent lists and recovery cards read each agent's open recovery and delivery-failed Inbox items by agent and kind; resolved
-- history dominates the table, so the index holds only open rows.
CREATE INDEX IF NOT EXISTS inbox_open_agent_kind ON inbox_item(agent_id,kind) WHERE state='open'
`}, {208, ""}, {209, `
-- Immutable snapshots of every memory record revision. The key is (scope, record_id, rev); scope_id is the
-- project, task room, person or "global" bucket, and nothing is foreign keyed so a record's history survives
-- its live row. Backfill records only the revision each current record is at; earlier revisions it does not
-- have are not invented.
CREATE TABLE IF NOT EXISTS knowledge_revision (
  scope TEXT NOT NULL CHECK (scope IN ('project','task','user_profile','agent_shared_notes')),
  scope_id TEXT NOT NULL,
  record_id TEXT NOT NULL,
  rev INTEGER NOT NULL CHECK (rev > 0),
  body TEXT NOT NULL,
  approved_body TEXT,
  pending_action TEXT NOT NULL DEFAULT '' CHECK (pending_action IN ('','add','update','remove')),
  active INTEGER NOT NULL CHECK (active IN (0,1)),
  deleted INTEGER NOT NULL DEFAULT 0 CHECK (deleted IN (0,1)),
  author_kind TEXT NOT NULL CHECK (author_kind IN ('user','agent')),
  author_id TEXT NOT NULL,
  created_at TEXT NOT NULL,
  source_message_id TEXT,
  PRIMARY KEY (scope, record_id, rev)
);
CREATE INDEX IF NOT EXISTS knowledge_revision_scope ON knowledge_revision(scope, scope_id, record_id, rev);
INSERT OR IGNORE INTO knowledge_revision(scope,scope_id,record_id,rev,body,approved_body,pending_action,active,deleted,author_kind,author_id,created_at,source_message_id)
  SELECT 'project',project_id,id,rev,body,NULL,'',1,0,author_kind,author_id,updated_at,source_message_id FROM project_memory WHERE rev>0;
INSERT OR IGNORE INTO knowledge_revision(scope,scope_id,record_id,rev,body,approved_body,pending_action,active,deleted,author_kind,author_id,created_at,source_message_id)
  SELECT 'task',room_id,id,rev,body,NULL,'',1,0,author_kind,author_id,updated_at,NULL FROM task_note WHERE rev>0;
INSERT OR IGNORE INTO knowledge_revision(scope,scope_id,record_id,rev,body,approved_body,pending_action,active,deleted,author_kind,author_id,created_at,source_message_id)
  SELECT scope,scope_key,id,rev,body,approved_body,COALESCE(pending_action,''),active,0,author_kind,author_id,updated_at,source_message_id FROM global_memory WHERE rev>0;
`}, {210, `
-- A routed ask that left the Inbox while it waited for its manager kept its deadline: supersession and dismissal closed the
-- item (superseded, or withdrawn) without clearing lead_due_at, so the card stayed hidden from the people's Inbox for good
-- and every answer was refused with with_manager. Both closes now clear the deadline with the close itself; this repairs
-- the rows left holding one. Data only, no revision bump: a bump would refuse with stale_rev an answer already in flight.
UPDATE inbox_item SET lead_due_at=NULL WHERE state IN ('superseded','withdrawn') AND lead_due_at IS NOT NULL;
`}, {211, `
CREATE TABLE IF NOT EXISTS machine_disk_threshold (
  machine_id TEXT NOT NULL REFERENCES machine(id) ON DELETE CASCADE,
  volume TEXT NOT NULL,
  notice_unit TEXT NOT NULL,
  notice_value TEXT NOT NULL,
  refusal_unit TEXT NOT NULL,
  refusal_value TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (machine_id, volume)
);
`}, {212, ""}, {213, `
UPDATE role SET cardinality='multi' WHERE key='dispatcher' AND role_key='dispatcher' AND project_id IS NULL AND cardinality<>'multi';
`}, {214, ""}, {215, ""}, {216, roleDispatcherTrackMigration()}, {217, roleDispatcherLeadChannelMigration()}, {218, ""}, {219, `
-- Handoff-note probes read note by (message_id, wake_reason) once per candidate message; without an index starting with
-- message_id each probe scans the whole note table.
CREATE INDEX IF NOT EXISTS note_message ON note(message_id, wake_reason);
`}, {220, roleDispatcherCloseNoteMigration()}, {221, `
-- A cancel_command answered ok for another agent's running job keeps its caller here until the command_ended arrives: the end's
-- transaction posts the notice only when the end reports a cancel kill, so a natural end that races the cancel answer gets no
-- notice. One pending cancel per job, first writer wins; the row is consumed and deleted when the job's end is recorded.
CREATE TABLE IF NOT EXISTS command_cancel (
  job_id TEXT PRIMARY KEY REFERENCES command_job(id) ON DELETE CASCADE,
  actor_id TEXT NOT NULL,
  actor_slug TEXT NOT NULL,
  created_at TEXT NOT NULL
);
`}, {222, ""}, {223, roleHandoffOutcomeMigration()}, {224, ""}, {225, ""}, {226, ""},
	{227, `
-- The Inbox gains the system_alert kind (the server's own informational card for an owner, such as a low disk volume): the
-- table is rebuilt for its CHECK, and its partial indexes are recreated with it.
CREATE TABLE inbox_item_new (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES project(id),
  room_id TEXT NOT NULL REFERENCES room(id),
  message_id TEXT REFERENCES message(id),
  turn_id TEXT REFERENCES turn(id),
  agent_id TEXT REFERENCES agent(id),
  requester_kind TEXT NOT NULL,
  requester_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('question','approval','recovery','delivery_failed','usage_info','usage_limit','pool_change','system_alert')),
  options_json TEXT,
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','resolved','withdrawn','superseded')),
  rev INTEGER NOT NULL DEFAULT 0 CHECK (rev >= 0),
  answer_message_id TEXT REFERENCES message(id),
  resolved_by TEXT,
  resolved_at TEXT,
  created_at TEXT NOT NULL,
  lead_due_at TEXT,
  recovery_lead_id TEXT
);
INSERT INTO inbox_item_new(id,project_id,room_id,message_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,state,rev,
    answer_message_id,resolved_by,resolved_at,created_at,lead_due_at,recovery_lead_id)
  SELECT id,project_id,room_id,message_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,state,rev,
    answer_message_id,resolved_by,resolved_at,created_at,lead_due_at,recovery_lead_id FROM inbox_item;
DROP TABLE inbox_item;
ALTER TABLE inbox_item_new RENAME TO inbox_item;
CREATE INDEX inbox_lead_recovery_due ON inbox_item(lead_due_at) WHERE kind='recovery' AND state='open' AND lead_due_at IS NOT NULL;
CREATE INDEX inbox_ask_manager_due ON inbox_item(lead_due_at) WHERE kind IN ('question','approval') AND state='open' AND lead_due_at IS NOT NULL;
CREATE INDEX inbox_open_agent_kind ON inbox_item(agent_id,kind) WHERE state='open';
`}, {228, ""}, {229, ""}, {230, roleFlowResearcherMigration()}, {231, `
CREATE TABLE IF NOT EXISTS compaction_setting (
  scope TEXT NOT NULL CHECK (scope IN ('global','model','role','agent')),
  key TEXT NOT NULL,
  percent INTEGER CHECK (percent BETWEEN 1 AND 100),
  tokens INTEGER CHECK (tokens > 0),
  cap_tokens INTEGER CHECK (cap_tokens > 0),
  PRIMARY KEY (scope,key),
  CHECK ((scope='global' AND key='' AND percent IS NOT NULL AND tokens IS NULL AND cap_tokens IS NOT NULL)
    OR (scope<>'global' AND key<>'' AND ((percent IS NOT NULL AND tokens IS NULL) OR (percent IS NULL AND tokens IS NOT NULL)) AND cap_tokens IS NULL))
);
INSERT OR IGNORE INTO compaction_setting(scope,key,percent,cap_tokens) VALUES ('global','',80,730000);
`}} // Attachment paths, machine scope, effort and approval columns are migrated in Go. Migration 189 is a switch's completion time (ensureSwitchHandoffCompletedAtColumn); 188 is the project's reclaimable build dirs column (ensureReclaimableBuildDirsColumn). Migration 196 is the researcher read-config renumber after the rc.4 pricing stack (195, held/rc4-pricing-backfill-5d698eba); on master without it the same change was 195 (v2.1 renumber precedent). Migration 197 is the command guard patterns (ensureCommandGuardPatterns). Migration 198 is the backfill's chain-skip indexes (the priced rows and the native continuations). Migration 199 replaces harness_provider with ids only (the endpoint, key and limit columns are dropped, not left dead: the machine's config is the only source). Migration 200 is the worker needs_attention etiquette sentence (held/rc5-needs-you-7dcfb20c). Migration 201 adds the usage insights range indexes (held/v21-insights-api-3-7efef903). Migration 202 is the disk watchdog readings and notice hysteresis. Migration 203 is the single disk threshold per notice and refusal (migrateDiskThresholds). Migration 204 is the dispatcher silent-turn etiquette paragraph. Migration 205 adds note.delivery_body for sender-private note bodies (ensureNoteDeliveryBodyColumn). Migration 206 adds dispatcher_round and the dispatcher expects_replies/stall-after-replies rule. Migration 207 adds the partial inbox_open_agent_kind index for open recovery and delivery-failed items. Migration 208 adds section_updated_json to project_handbook and project_handbook_revision (ensureHandbookSectionUpdatedColumns). Migration 209 adds knowledge_revision snapshots and backfills the current revision of every project, task and global memory record. Migration 210 repairs the manager deadlines of superseded and dismissed routed asks; it is numbered after 209, which the knowledge-revision backfill took on the same base. Migration 211 adds the label metadata to machine_disk_volume (ensureMachineDiskVolumeLabelColumn) and the per-volume machine_disk_threshold overrides. Migration 212 adds nullable room.assigner_agent_id and agent.assigner_agent_id with their indexes and backfills existing ownership (migrateDispatcherTracks). Migration 213 makes the built-in dispatcher role cardinality multi: the number of dispatchers is flow policy and the fixed safety bound, not editable role text. Migration 214 fills the stored routing key of legacy open task rooms titled routing-<name> in a project whose flow has a dispatcher role unless that key is already used in the project (migrateLegacyRoutingRoomKeys); migration 212 runs the same idempotent step before its ownership backfill. Migration 215 adds settings_project.dispatcher_worker_quota (0 means unlimited; ensureDispatcherWorkerQuotaColumn). Migration 216 moves the unedited stored dispatcher body onto the own-track and own-routing-room wording (roleDispatcherTrackMigration). Migration 217 adds the dispatcher's lead-routing-room channel for coordinating with other dispatchers (roleDispatcherLeadChannelMigration). Migration 218 adds machine progress capability and epoch columns (ensureProgressColumns). Migration 219 adds the note_message index for the handoff-note probes on note(message_id, wake_reason). Migration 220 adds the dispatcher's post-the-closing-note-before-close_room line (roleDispatcherCloseNoteMigration). Migration 221 adds command_cancel, the pending caller attribution for a cancel_command answered ok so the job's end can decide whether to post the room notice. Migration 222 adds room.assigner_changed_seq and agent.assigner_changed_seq with their conservative sequence-valued start and the message_room_agent_seq partial index (migrateAssignerChangedSeq). Migration 223 moves the unedited stored reviewer and researcher bodies onto the handoff-verdict and handoff-report wording with the outcome-only-when-supported rule (roleHandoffOutcomeMigration). Migration 224 adds session.native_session_cwd, the canonical working directory the harness ran in when the turn that first reported the session's native handle emitted native_session_started (ensureSessionNativeCwdColumn, replay-safe). Migration 225 stops the global disk thresholds from being configurable: a stored pair that differs from the built-in defaults becomes an override on every known machine volume that has no override yet (migrateFixedDiskDefaults) and the global keys are deleted. Migration 226 repairs handed-over closing and closed task rooms whose dispatcher owner has no active seat while a stopped or track-closed dispatcher still holds one (migrateTrackCloseClosedRoomSeats). Migration 227 adds the system_alert kind to inbox_item for the server's owner-addressed informational cards (the disk-space-low alert), rebuilding the table for its CHECK and recreating its partial indexes. Migration 228 adds command_job.inferred (the server, not the machine, recorded this end: only an inferred end gives way to the machine's evidence) and command_job.note_message_id (the completion note the end woke the agent with, so a replacement of an inferred lost rewrites that one note in place), and backfills inferred for the existing never-started `failed` and cancelled-before-start `cancelled` ends by their error text; older `lost` rows cannot be told apart and stay final. Migration 229 adds the switch continuity columns (ensureSwitchContinuityColumns). Migration 230 moves the unedited stored leader body of the leader-workers and leader-advisor flows onto the wording with the researcher rule (roleFlowResearcherMigration). Migration 231 adds the layered compaction settings table with its default 80 percent and 730000 cap, and usage_record.compaction_threshold_source (ensureUsageCompactionSourceColumn).

// Migration 2 normalizes timestamps written with RFC3339Nano in migration 1.
// Go omitted trailing zeros there, which made TEXT ordering unreliable.
func legacyTimestampUpdates() string {
	columns := [][2]string{
		{"schema_version", "applied_at"},
		{"project", "created_at"},
		{"room", "created_at"}, {"room", "closed_at"},
		{"room_member", "joined_at"}, {"room_member", "left_at"},
		{"user", "created_at"},
		{"auth_session", "expires_at"}, {"auth_session", "revoked_at"},
		{"message", "created_at"},
		{"attachment", "created_at"},
		{"reaction", "created_at"},
		{"event", "created_at"},
	}
	var sql strings.Builder
	for _, pair := range columns {
		table, column := pair[0], pair[1]
		fmt.Fprintf(&sql, `
UPDATE %s SET %s = substr(%s,1,19) || '.' ||
  substr((CASE WHEN substr(%s,20,1)='.' THEN substr(%s,21,length(%s)-21) ELSE '' END)
    || '000000000',1,9) || 'Z'
WHERE %s GLOB '????-??-??T??:??:??*Z'
  AND substr(%s,20,1) IN ('.','Z');
`, table, column, column, column, column, column, column, column)
	}
	return sql.String()
}

// roomLimitLines describes each room daily limit the migration is about to drop (which room, which caps), so that what was there can
// be read afterwards. migrate writes them to the log once the migration has committed, never for one that rolled back.
func roomLimitLines(ctx context.Context, tx *sql.Tx, version int) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT scope_id,daily_cost_cap,daily_turn_cap FROM usage_limit WHERE scope_kind='room' ORDER BY scope_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id string
		var cost sql.NullFloat64
		var turns sql.NullInt64
		if err := rows.Scan(&id, &cost, &turns); err != nil {
			return nil, err
		}
		costText, turnsText := "none", "none"
		if cost.Valid {
			costText = "$" + strconv.FormatFloat(cost.Float64, 'f', -1, 64)
		}
		if turns.Valid {
			turnsText = fmt.Sprintf("%d turns", turns.Int64)
		}
		lines = append(lines, fmt.Sprintf("migration %d: dropped the daily limit of room %s (cost %s, turns %s)", version, id, costText, turnsText))
	}
	return lines, rows.Err()
}

// roomLimitsMarker is in the text of the migration that drops room daily limits, which logs how many it dropped. It is found by its
// text, not its number, so a renumbering at merge does not break it.
const roomLimitsMarker = "room daily limits are dropped here"

func migrate(ctx context.Context, db *sql.DB) error { return migrateUpTo(ctx, db, 0) }

// evalSymlinks is filepath.EvalSymlinks; tests replace it to simulate a filesystem error the process cannot otherwise provoke while still
// reading the database.
var evalSymlinks = filepath.EvalSymlinks

func migrateAttachmentPaths(ctx context.Context, tx *sql.Tx) error {
	var dbPath string
	if err := tx.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&dbPath); err != nil {
		return err
	}
	if dbPath == "" {
		return nil
	}
	root := dataRootForDB(dbPath)
	dir := filepath.Join(filepath.Dir(dbPath), "attachments")
	// The conversion is an optimisation: absolute rows still resolve through AttachmentPath. No filesystem condition may fail the open, so
	// any error here skips the conversion, logs once and lets the migration be recorded as applied.
	resolvedRoot, err := evalSymlinks(root)
	if err != nil {
		log.Printf("migration 146: attachment paths left absolute: cannot resolve the data root: %v", err)
		return nil
	}
	resolvedDir, err := evalSymlinks(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("migration 146: attachment paths left absolute: cannot resolve the attachments directory: %v", err)
		}
		return nil
	}
	// A symlinked attachments directory may point outside this data root.
	// Such paths cannot be safely converted to root-relative paths.
	trustedDir := resolvedDir == filepath.Join(resolvedRoot, "server", "attachments")
	rows, err := tx.QueryContext(ctx, `SELECT id,path FROM attachment`)
	if err != nil {
		return err
	}
	type change struct{ id, path string }
	var changes []change
	for rows.Next() {
		var id, stored string
		if err := rows.Scan(&id, &stored); err != nil {
			rows.Close()
			return err
		}
		if !trustedDir || !filepath.IsAbs(stored) || filepath.Clean(stored) != stored || filepath.Base(stored) != id+".bin" {
			continue
		}
		storedDir := filepath.Dir(stored)
		if storedDir != dir {
			resolvedStoredDir, resolveErr := evalSymlinks(storedDir)
			if resolveErr != nil || resolvedStoredDir != resolvedDir {
				continue
			}
		}
		if resolvedStored, resolveErr := evalSymlinks(stored); resolveErr == nil {
			if resolvedStored != filepath.Join(resolvedDir, id+".bin") {
				continue
			}
		} else if !os.IsNotExist(resolveErr) {
			continue
		}
		changes = append(changes, change{id, filepath.Join("server", "attachments", id+".bin")})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range changes {
		if _, err := tx.ExecContext(ctx, `UPDATE attachment SET path=? WHERE id=?`, item.path, item.id); err != nil {
			return err
		}
	}
	return nil
}

func ensureRoleDefaultColumns(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(role)`)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		found[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, name := range []string{"default_body_fingerprint", "default_body_base"} {
		if found[name] {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE role ADD COLUMN `+name+` TEXT`); err != nil {
			return err
		}
	}
	return nil
}

// ensureMachineRedeemedFrom adds machine.redeemed_from unless a database already has it: the address a machine's pairing was redeemed
// from, recorded at redeem and shown to the owner when the machine is approved. An approved pairing is a full machine key, so the owner
// should see who holds the pending one before approving it. NULL for the host and for machines paired before this record was kept.
func ensureMachineRedeemedFrom(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('machine') WHERE name='redeemed_from'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE machine ADD COLUMN redeemed_from TEXT`)
	return err
}

// ensureAuthSessionClientColumns adds the columns Settings → Sessions lists unless a database already has them: the browser's User-Agent and the
// address the sign-in came from (recorded when the session is made), and the last time the session authenticated a request. Sessions made
// before this have empty text and no last-seen time.
func ensureAuthSessionClientColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ name, definition string }{
		{"user_agent", "TEXT NOT NULL DEFAULT ''"}, {"remote_ip", "TEXT NOT NULL DEFAULT ''"}, {"last_seen_at", "TEXT"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('auth_session') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE auth_session ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

func ensureMachineScopeSchema(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(machine)`)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		found[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !found["scope_mode"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE machine ADD COLUMN scope_mode TEXT NOT NULL DEFAULT 'all' CHECK (scope_mode IN ('all','listed'))`); err != nil {
			return err
		}
	}
	if !found["disabled"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE machine ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0,1))`); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS machine_project_scope (
		machine_id TEXT NOT NULL REFERENCES machine(id) ON DELETE CASCADE,
		project_id TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
		PRIMARY KEY (machine_id, project_id)
	)`)
	return err
}

func ensureEventRawHash(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(event)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "raw_hash" {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if found {
		return nil
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE event ADD COLUMN raw_hash TEXT`)
	return err
}

// ensureEffortColumns adds the effort preference and turn snapshot fields once.
// A migration replay can find some or all columns already present; each is
// checked independently so the upgrade remains safe in that case.
// ensureAgentKeyBindingColumns adds migration 172's agent key binding columns
// (key_machine_id, key_generation). It is idempotent: tests replay migrations
// by rolling schema_version back and re-running migrate, so a plain ALTER
// would fail on the second run. An existing key keeps both columns NULL — the
// legacy state that keeps a running agent's key working across the upgrade;
// the migration never guesses a binding, because a generation can change
// without a key write and backfilling the current one could bless a
// previous-generation key.
func ensureAgentKeyBindingColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ name, definition string }{
		{"key_machine_id", "TEXT"},
		{"key_generation", "INTEGER"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('agent') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE agent ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

// ensureSwitchContinuityColumns adds the deferred effort preference, the one-shot force handoff flag, and the retry metadata columns. Replays over a newer schema find every column and skip it.
func ensureSwitchContinuityColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ table, name, definition string }{
		{"agent_switch", "effort_preference", "TEXT"},
		{"agent_switch", "force_handoff", "INTEGER NOT NULL DEFAULT 0 CHECK (force_handoff IN (0,1))"},
		{"switch_handoff", "old_tool", "TEXT NOT NULL DEFAULT ''"},
		{"switch_handoff", "old_variant", "TEXT NOT NULL DEFAULT ''"},
		{"switch_handoff", "old_provider", "TEXT NOT NULL DEFAULT ''"},
		{"switch_handoff", "old_model", "TEXT NOT NULL DEFAULT ''"},
		{"switch_handoff", "old_machine_id", "TEXT NOT NULL DEFAULT ''"},
		{"switch_handoff", "moved_checkout", "INTEGER NOT NULL DEFAULT 0 CHECK (moved_checkout IN (0,1))"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('`+column.table+`') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+column.table+` ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

func ensureEffortColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ table, name, definition string }{
		{"agent", "effort_preference", "TEXT"},
		{"turn", "effort_requested", "TEXT"},
		{"turn", "effort_effective", "TEXT"},
		{"turn", "effort_source", "TEXT NOT NULL DEFAULT 'unknown' CHECK (effort_source IN ('launch_explicit','harness_default','unknown'))"},
		{"turn", "effort_provider_value", "TEXT"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('`+column.table+`') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+column.table+` ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

// ensureCommitGuardPatterns adds settings_project.commit_guard_patterns unless a database already has it: the project's own commit-guard
// patterns, one regular expression per line (internal/commitguard), checked on top of the server-wide file. Empty by default, which checks
// nothing extra.
func ensureCommitGuardPatterns(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='commit_guard_patterns'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE settings_project ADD COLUMN commit_guard_patterns TEXT NOT NULL DEFAULT ''`)
	return err
}

// ensureCommandGuardPatterns adds settings_project.command_guard_patterns unless a database already has it: the project's command guard, one
// anchored glob per line (internal/commandguard), carried into each turn's harness so a matching inline bash command is refused. Empty by
// default, which ships the guard off: no project blocks a command until its owner writes a pattern.
func ensureCommandGuardPatterns(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='command_guard_patterns'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE settings_project ADD COLUMN command_guard_patterns TEXT NOT NULL DEFAULT ''`)
	return err
}

// ensureCommandEnvNames adds settings_project.command_env_names unless a database already has it, and seeds it with the Go toolchain names the
// basic command allowlist carried before them (internal/adapter.CommandEnvNamesGo): the project setting "Environment passed to commands"
// (internal/adapter.ParseCommandEnvNames). Seeding only when the column is added keeps a project that later emptied its list empty across a
// replay with reset version rows.
func ensureCommandEnvNames(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='command_env_names'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE settings_project ADD COLUMN command_env_names TEXT NOT NULL DEFAULT ''`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE settings_project SET command_env_names=?`, adapter.CommandEnvNamesText(adapter.CommandEnvNamesGo))
	return err
}

// ensureWorkerIdleNoticeMinutes adds settings_project.worker_idle_notice_minutes unless a database already has it: how long a worker
// spawned by another agent may sit idle after a turn that ended with no handoff before its manager is told once (the idle-worker
// watchdog). 20 minutes by default; 1 to 1440, with no off switch. The same migration adds event_agent_kind, the (agent_id, kind)
// index the sweep's dedupe reads: without the kind part the dedupe's `WHERE agent_id=? AND kind=? AND json_extract(...)` walks the
// agent's whole event history (EXPLAIN QUERY PLAN showed event_agent_created narrowing only on agent_id), once per watched agent
// every minute.
func ensureWorkerIdleNoticeMinutes(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='worker_idle_notice_minutes'`).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE settings_project ADD COLUMN worker_idle_notice_minutes INTEGER NOT NULL DEFAULT 20 CHECK (worker_idle_notice_minutes BETWEEN 1 AND 1440)`); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS event_agent_kind ON event(agent_id, kind) WHERE agent_id IS NOT NULL`)
	return err
}

// ensureMessageApprovalColumns permits migration replays over a database whose
// version rows were reset after these columns had already been added.
func ensureMessageApprovalColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ name, definition string }{
		{"approval_scope", "TEXT NOT NULL DEFAULT '24h' CHECK (approval_scope IN ('24h','standing'))"},
		{"approval_revoked_at", "TEXT"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('message') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE message ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

// ensureCompactSessionColumn permits migration replays over a database whose
// version rows were reset after the turn.compact_session column (migration 187)
// had already been added.
func ensureCompactSessionColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('turn') WHERE name='compact_session'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE turn ADD COLUMN compact_session INTEGER NOT NULL DEFAULT 0`)
	return err
}

func ensureMessageSummaryColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ name, definition string }{
		{"summary", "TEXT"},
		{"summary_link", "TEXT"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('message') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE message ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	return nil
}

func ensureMessageCountsUnreadColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('message') WHERE name='counts_unread'`).Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE message ADD COLUMN counts_unread INTEGER NOT NULL DEFAULT 1 CHECK (counts_unread IN (0,1))`)
	return err
}

func ensureMessageEditedAtColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('message') WHERE name='edited_at'`).Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE message ADD COLUMN edited_at TEXT`)
	return err
}

func ensureNoteDeliveryBodyColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('note') WHERE name='delivery_body'`).Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE note ADD COLUMN delivery_body TEXT`)
	return err
}

func allowRepeatedNotesForMessage(ctx context.Context, tx *sql.Tx) error {
	var schema string
	if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='note'`).Scan(&schema); err != nil {
		return err
	}
	if !strings.Contains(schema, "UNIQUE (agent_id, message_id)") {
		return nil
	}
	_, err := tx.ExecContext(ctx, `CREATE TABLE note_rebuilt (
		id TEXT PRIMARY KEY,
		agent_id TEXT NOT NULL REFERENCES agent(id),
		message_id TEXT NOT NULL REFERENCES message(id),
		room_id TEXT NOT NULL REFERENCES room(id),
		state TEXT NOT NULL CHECK (state IN ('queued','dispatched','in_turn','done','aborted','dropped','unknown')),
		wake_reason TEXT NOT NULL,
		created_at TEXT NOT NULL
	);
	INSERT INTO note_rebuilt SELECT id,agent_id,message_id,room_id,state,wake_reason,created_at FROM note;
	DROP TABLE note;
	ALTER TABLE note_rebuilt RENAME TO note;
	CREATE INDEX note_agent_message ON note(agent_id,message_id);
	CREATE UNIQUE INDEX note_agent_message_non_idle ON note(agent_id,message_id) WHERE wake_reason<>'`+workerIdleWakeReason+`';
	CREATE INDEX note_queued ON note(agent_id) WHERE state='queued';`)
	return err
}

// Replaying an older migration on a current database must leave proposals intact.
// Only a newly added review column needs its one-time backfill.
func ensureGlobalMemoryReviewColumns(ctx context.Context, tx *sql.Tx) error {
	addedApproved, addedAction := false, false
	for _, column := range []struct{ name, definition string }{
		{"approved_body", "TEXT"},
		{"pending_action", "TEXT NOT NULL DEFAULT '' CHECK (pending_action IN ('','add','update','remove'))"},
		{"proposal_room_id", "TEXT"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('global_memory') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present != 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE global_memory ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
		addedApproved = addedApproved || column.name == "approved_body"
		addedAction = addedAction || column.name == "pending_action"
	}
	if addedApproved {
		if _, err := tx.ExecContext(ctx, `UPDATE global_memory SET approved_body=body WHERE active=1`); err != nil {
			return err
		}
	}
	if addedAction {
		_, err := tx.ExecContext(ctx, `UPDATE global_memory SET pending_action='add' WHERE active=0 AND author_kind='agent'
			AND EXISTS (SELECT 1 FROM inbox_item i WHERE i.requester_kind='system'
			AND i.requester_id='note:'||global_memory.id AND i.state='open')`)
		return err
	}
	return nil
}

// ensureCompactRequesterColumns widens manual compaction requests to people.
// The old requester column referenced agent, so a table rebuild is required.
// Checking the column keeps migration replay safe.
func ensureCompactRequesterColumns(ctx context.Context, tx *sql.Tx) error {
	var present bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('agent_context_compact') WHERE name='requested_by_kind')`).Scan(&present); err != nil {
		return err
	}
	if present {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
CREATE TABLE agent_context_compact_193 (
  id TEXT PRIMARY KEY,
  agent_id TEXT NOT NULL UNIQUE REFERENCES agent(id) ON DELETE CASCADE,
  generation INTEGER NOT NULL,
  requested_by_kind TEXT NOT NULL CHECK (requested_by_kind IN ('agent','user')),
  requested_by_id TEXT NOT NULL,
  requested_at TEXT NOT NULL
);
INSERT INTO agent_context_compact_193(id,agent_id,generation,requested_by_kind,requested_by_id,requested_at)
  SELECT id,agent_id,generation,'agent',requested_by,requested_at FROM agent_context_compact;
DROP TABLE agent_context_compact;
ALTER TABLE agent_context_compact_193 RENAME TO agent_context_compact;
`)
	return err
}

// ensureUsageCompactionSourceColumn adds the source of the reported compaction threshold (the layered setting layer that
// applied, or a harness's own threshold) to usage_record unless the column already exists, so a migration replay is safe.
func ensureUsageCompactionSourceColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('usage_record') WHERE name='compaction_threshold_source'`).Scan(&present); err != nil {
		return err
	}
	if present != 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE usage_record ADD COLUMN compaction_threshold_source TEXT NOT NULL DEFAULT ''`)
	return err
}

// migrateUpTo applies the pending migrations up to and including version limit (0 means all); tests use it to stop before a migration.
func migrateUpTo(ctx context.Context, db *sql.DB, limit int) error {
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_version (
		version INTEGER PRIMARY KEY CHECK (version > 0),
		applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("create schema_version: %w", err)
	}
	var current int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&current); err != nil {
		return fmt.Errorf("read schema_version: %w", err)
	}
	if current > migrations[len(migrations)-1].version {
		return fmt.Errorf("database version %d is newer than supported version %d", current, migrations[len(migrations)-1].version)
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if limit > 0 && m.version > limit {
			break
		}
		if m.version == 103 || m.version == 117 || m.version == 123 || m.version == 137 || m.version == 143 || m.version == 167 || m.version == 178 || m.version == 185 || m.version == 227 {
			if err := migrateWithForeignKeysOff(ctx, db, m); err != nil {
				return fmt.Errorf("migration %d: %w", m.version, err)
			}
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		deactivated := 0
		if m.version == 38 {
			err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_memory WHERE legacy_payload_json IS NOT NULL`).Scan(&deactivated)
		}
		if err == nil && m.version == 71 {
			if ctx.Value(keepHistoryUnnumbered{}) == nil {
				err = refuseMessageNumbersOverHistory(ctx, tx)
			}
		}
		var harnessFacts []string
		if err == nil && m.version == 69 {
			harnessFacts, err = harnessMigrationFacts(ctx, tx)
		}
		var droppedProviders []string
		if err == nil && m.version == 199 {
			droppedProviders, err = harnessProviderDroppedFacts(ctx, tx)
		}
		if err == nil && m.version == 54 {
			err = ensureRoleExtendsColumn(ctx, tx)
		}
		if err == nil && m.version == 124 {
			err = ensureUsageTotalColumns(ctx, tx)
		}
		if err == nil && m.version == 163 {
			err = ensureUsageThresholdColumn(ctx, tx)
		}
		if err == nil && m.version == 173 {
			err = ensureUsageSkipThresholdColumn(ctx, tx)
		}
		if err == nil && m.version == roleDefaultBaseMigrationVersion {
			err = ensureRoleDefaultColumns(ctx, tx)
		}
		if err == nil && m.version == 147 {
			err = ensureMachineScopeSchema(ctx, tx)
		}
		if err == nil && m.version == 150 {
			err = ensureMachineRedeemedFrom(ctx, tx)
		}
		if err == nil && m.version == 154 {
			err = ensureAuthSessionClientColumns(ctx, tx)
		}
		if err == nil && m.version == 156 {
			err = ensureEffortColumns(ctx, tx)
		}
		if err == nil && m.version == 162 {
			err = ensureWorkerIdleNoticeMinutes(ctx, tx)
		}
		if err == nil && m.version == 165 {
			err = ensureMessageApprovalColumns(ctx, tx)
		}
		if err == nil && m.version == 187 {
			err = ensureCompactSessionColumn(ctx, tx)
		}
		if err == nil && m.version == 177 {
			err = ensureMessageSummaryColumns(ctx, tx)
		}
		if err == nil && m.version == 183 {
			err = ensureMessageCountsUnreadColumn(ctx, tx)
		}
		if err == nil && m.version == 169 {
			err = ensureGlobalMemoryReviewColumns(ctx, tx)
		}
		if err == nil && m.version == 171 {
			err = ensureCommitGuardPatterns(ctx, tx)
		}
		if err == nil && m.version == 172 {
			err = ensureAgentKeyBindingColumns(ctx, tx)
		}
		if err == nil && m.version == 179 {
			err = ensureCommandEnvNames(ctx, tx)
		}
		if err == nil && m.version == 188 {
			err = ensureReclaimableBuildDirsColumn(ctx, tx)
		}
		if err == nil && m.version == 189 {
			err = ensureSwitchHandoffCompletedAtColumn(ctx, tx)
		}
		if err == nil && m.version == 193 {
			err = ensureCompactRequesterColumns(ctx, tx)
		}
		if err == nil && m.version == 231 {
			err = ensureUsageCompactionSourceColumn(ctx, tx)
		}
		if err == nil && m.version == 197 {
			err = ensureCommandGuardPatterns(ctx, tx)
		}
		if err == nil && m.version == 229 {
			err = ensureSwitchContinuityColumns(ctx, tx)
		}
		var droppedRoomLimits []string
		if err == nil && strings.Contains(m.sql, roomLimitsMarker) {
			droppedRoomLimits, err = roomLimitLines(ctx, tx, m.version)
		}
		if err == nil && m.version == 64 {
			err = logProjectRoles(ctx, tx)
		}
		var leaderFacts []string
		if err == nil && m.version == 102 {
			leaderFacts, err = migrateLeaderRole(ctx, tx)
		}
		if err == nil && m.version == 112 {
			err = moveCustomAdvisorRole(ctx, tx)
		}
		if err == nil && strings.TrimSpace(m.sql) != "" {
			_, err = tx.ExecContext(ctx, m.sql)
		}
		if err == nil && m.version == 203 {
			err = migrateDiskThresholds(ctx, tx)
		}
		if err == nil && m.version == 225 {
			err = migrateFixedDiskDefaults(ctx, tx)
		}
		if err == nil && m.version == 205 {
			err = ensureNoteDeliveryBodyColumn(ctx, tx)
		}
		if err == nil && m.version == 208 {
			err = ensureHandbookSectionUpdatedColumns(ctx, tx)
		}
		if err == nil && m.version == 211 {
			err = ensureMachineDiskVolumeLabelColumn(ctx, tx)
		}
		if err == nil && m.version == 215 {
			err = ensureDispatcherWorkerQuotaColumn(ctx, tx)
		}
		if err == nil && m.version == 218 {
			err = ensureProgressColumns(ctx, tx)
		}
		if err == nil && m.version == 222 {
			err = migrateAssignerChangedSeq(ctx, tx)
		}
		if err == nil && m.version == 224 {
			err = ensureSessionNativeCwdColumn(ctx, tx)
		}
		var trackCloseSeatFacts []string
		if err == nil && m.version == 226 {
			trackCloseSeatFacts, err = migrateTrackCloseClosedRoomSeats(ctx, tx)
		}
		if err == nil && m.version == 228 {
			err = ensureCommandInferredColumns(ctx, tx)
		}
		var dispatcherFacts []string
		if err == nil && m.version == 212 {
			dispatcherFacts, err = migrateDispatcherTracks(ctx, tx)
		}
		var legacyRoutingFacts []string
		if err == nil && m.version == 214 {
			legacyRoutingFacts, err = migrateLegacyRoutingRoomKeys(ctx, tx)
		}
		if err == nil && m.version == 146 {
			err = migrateAttachmentPaths(ctx, tx)
		}
		if err == nil && m.version == 153 {
			err = archiveStoppedAgentChatsMigration(ctx, tx)
		}
		if err == nil && m.version == 155 {
			err = ensureEventRawHash(ctx, tx)
		}
		if err == nil && m.version == 168 {
			err = migrateQuotaLimits(ctx, tx)
		}
		if err == nil && m.version == 42 {
			// Seed the shipped default macros once, in the same transaction.
			err = seedDefaultMacros(ctx, tx)
		}
		if err == nil {
			if m.version == 28 && appconfig.Bool("AIMEBU_ALLOW_NATIVE") {
				_, err = tx.ExecContext(ctx, `UPDATE machine_launcher SET enabled=COALESCE((SELECT enabled FROM machine_harness_setting h WHERE h.machine_id=machine_launcher.machine_id AND h.tool=machine_launcher.tool AND h.variant='native'),1) WHERE name='native' AND machine_id IN (SELECT id FROM machine WHERE is_host=1)`)
			}
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, `INSERT INTO schema_version(version, applied_at) VALUES (?, ?)`, m.version, timestamp())
		}
		if err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d: %w", m.version, err)
		}
		if err = tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
		if m.version == 38 {
			log.Printf("migration 38: %d imported project memory records marked pending review", deactivated)
		}
		if strings.Contains(m.sql, roomLimitsMarker) {
			for _, line := range droppedRoomLimits {
				log.Print(line)
			}
			log.Printf("migration %d: %d room daily limits dropped (limits are per project now)", m.version, len(droppedRoomLimits))
		}
		if m.version == 69 {
			for _, line := range harnessFacts {
				log.Printf("migration 69: %s", line)
			}
		}
		if m.version == 102 {
			for _, line := range leaderFacts {
				log.Printf("migration 102: %s", line)
			}
		}
		if m.version == 199 {
			for _, line := range droppedProviders {
				log.Printf("migration 199: %s", line)
			}
		}
		if m.version == 212 {
			for _, line := range dispatcherFacts {
				log.Printf("migration 212: %s", line)
			}
		}
		if m.version == 214 {
			for _, line := range legacyRoutingFacts {
				log.Printf("migration 214: %s", line)
			}
		}
		if m.version == 226 {
			for _, line := range trackCloseSeatFacts {
				log.Printf("migration 226: %s", line)
			}
		}
	}
	return nil
}

// moveCustomAdvisorRole preserves an existing role and its agents before the
// built-in advisor claims the public key. The old role keeps its identity.
func moveCustomAdvisorRole(ctx context.Context, tx *sql.Tx) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM role WHERE project_id IS NULL AND deleted_at IS NULL AND (key='advisor' OR role_key='advisor') LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || id == "role_advisor_default" {
		return nil
	}
	if err != nil {
		return err
	}
	key := "advisor-v1"
	for n := 2; ; n++ {
		var occupied bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM role WHERE key=? OR role_key=?)`, key, key).Scan(&occupied); err != nil {
			return err
		}
		if !occupied {
			break
		}
		key = fmt.Sprintf("advisor-v1-%d", n)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE role SET key=?,role_key=?,label=label || ' (existing)',rev=rev+1 WHERE id=?`, key, key, id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE role SET extends=? WHERE extends='advisor'`, key)
	return err
}

// migrateLeaderRole keeps the custom role's identity and assignments if an
// imported v1 `leader` already occupies the new global key. Foreign keys are
// deferred only for this transaction while the built-in ID and its references
// move together.
func migrateLeaderRole(ctx context.Context, tx *sql.Tx) ([]string, error) {
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys=ON`); err != nil {
		return nil, err
	}
	var facts []string
	var customID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM role WHERE project_id IS NULL AND role_key='leader' AND deleted_at IS NULL`).Scan(&customID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if customID != "" && customID != "role_lead_default" {
		key := "leader-v1"
		for n := 2; ; n++ {
			var occupied bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM role WHERE key=? OR role_key=?)`, key, key).Scan(&occupied); err != nil {
				return nil, err
			}
			if !occupied {
				break
			}
			key = fmt.Sprintf("leader-v1-%d", n)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE role SET key=?,role_key=?,label=label || ' (v1)',rev=rev+1 WHERE id=?`, key, key, customID); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE role SET extends=? WHERE extends='leader' AND project_id IS NULL`, key); err != nil {
			return nil, err
		}
		facts = append(facts, fmt.Sprintf("custom global leader role %s moved to %s; its agents and body are preserved", customID, key))
	}
	rows, err := tx.QueryContext(ctx, `SELECT project_id,id FROM role WHERE project_id IS NOT NULL AND role_key='leader' AND deleted_at IS NULL ORDER BY project_id,id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var projectID, roleID string
		if err := rows.Scan(&projectID, &roleID); err != nil {
			rows.Close()
			return nil, err
		}
		facts = append(facts, fmt.Sprintf("project %s has custom leader role %s; project role and assignments left unchanged", projectID, roleID))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE role SET id='role_leader_default',key='leader',role_key='leader',
		label=CASE WHEN label='Lead' THEN 'Leader' ELSE label END,rev=rev+1 WHERE id='role_lead_default'`); err != nil {
		return nil, err
	}
	for _, table := range []string{"agent", "project_role_spawn_default", "role_spawn_cursor", "role_spawn_warning"} {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET role_id='role_leader_default' WHERE role_id='role_lead_default'`); err != nil {
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE role SET extends='leader' WHERE extends='lead' AND project_id IS NULL`); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE role SET extends='leader' WHERE extends='lead' AND project_id IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM role other WHERE other.project_id=role.project_id AND other.role_key='leader' AND other.deleted_at IS NULL)`); err != nil {
		return nil, err
	}
	return facts, nil
}

// Rebuilding a referenced table requires foreign keys off before the
// transaction starts. Reject new violations before committing and restore the
// connection's prior setting even when a migration fails.
func migrateWithForeignKeysOff(ctx context.Context, db *sql.DB, m migration) (resultErr error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var foreignKeys int
	if err := conn.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		return err
	}
	if foreignKeys != 0 {
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys=OFF`); err != nil {
			return err
		}
		defer func() {
			if _, err := conn.ExecContext(context.Background(), `PRAGMA foreign_keys=ON`); err != nil && resultErr == nil {
				resultErr = fmt.Errorf("restore foreign keys: %w", err)
			}
		}()
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	before, err := countForeignKeyViolations(ctx, tx)
	if err != nil {
		return err
	}
	if m.version == 167 {
		if err := removeReportChats(ctx, tx); err != nil {
			return err
		}
	}
	if m.version == 185 {
		if err := widenRolePickModes(ctx, tx); err != nil {
			return err
		}
	}
	if m.version == 178 {
		if err := ensureMessageEditedAtColumn(ctx, tx); err != nil {
			return err
		}
		if err := allowRepeatedNotesForMessage(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return err
	}
	if m.version == 137 {
		if err := migrateMentionsToIDs(ctx, tx); err != nil {
			return err
		}
	}
	after, err := countForeignKeyViolations(ctx, tx)
	if err != nil {
		return err
	}
	if after > before {
		return fmt.Errorf("table rebuild added %d foreign key violations", after-before)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_version(version, applied_at) VALUES (?, ?)`, m.version, timestamp()); err != nil {
		return err
	}
	return tx.Commit()
}

func countForeignKeyViolations(ctx context.Context, tx *sql.Tx) (int, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	return count, rows.Err()
}

// keepHistoryUnnumbered, as a context value, lets a test run migration 71 over messages (they stay unnumbered): the tests of the old
// migrations seed history at old versions and migrate it all the way up.
type keepHistoryUnnumbered struct{}

// refuseMessageNumbersOverHistory stops migration 71 on a database that already holds messages. Message numbers are assigned from
// that version on and nothing is renumbered, so a development database from before it is reset rather than converted.
func refuseMessageNumbersOverHistory(ctx context.Context, tx *sql.Tx) error {
	var messages int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM message`).Scan(&messages); err != nil {
		return err
	}
	if messages > 0 {
		return fmt.Errorf("this database already has %d messages, and message numbers (#N) are assigned from this version on without renumbering old ones: "+
			"reset the development data and start again (stop the server and run `aimebu prune -a`, or remove the config directory's server/aimebu.sqlite); "+
			"a copy of this database was saved in server/backups before this migration", messages)
	}
	return nil
}

// logProjectRoles reports, before migration 64 rewrites them, what happens to each live project role: it becomes the global role of its
// key, or it is dropped because a global role with that key exists (or another project's role of that key was converted first).
func logProjectRoles(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,project_id,role_key,
 NOT EXISTS (SELECT 1 FROM role g WHERE g.project_id IS NULL AND g.deleted_at IS NULL AND g.role_key=role.role_key)
 AND id=(SELECT MIN(q.id) FROM role q WHERE q.project_id IS NOT NULL AND q.deleted_at IS NULL AND q.role_key=role.role_key)
 FROM role WHERE project_id IS NOT NULL AND deleted_at IS NULL ORDER BY role_key,id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, key string
		var converted bool
		if err := rows.Scan(&id, &project, &key, &converted); err != nil {
			return err
		}
		if converted {
			log.Printf("migration 64: project role %q of project %s becomes a global role; its capabilities are not carried over, set them in Settings -> Roles", key, project)
		} else {
			log.Printf("migration 64: project role %q of project %s dropped: a global role with that key exists", key, project)
		}
	}
	return rows.Err()
}

// ensureMachineDiskVolumeLabelColumn adds the optional label metadata to stored
// machine disk readings. Checking the column keeps migration replay safe.
func ensureMachineDiskVolumeLabelColumn(ctx context.Context, tx *sql.Tx) error {
	var present bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('machine_disk_volume') WHERE name='label')`).Scan(&present); err != nil {
		return err
	}
	if present {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE machine_disk_volume ADD COLUMN label TEXT NOT NULL DEFAULT ''`)
	return err
}

// ensureHandbookSectionUpdatedColumns stores per-section handbook update times beside the
// sections and backfills them from the revision chain so existing prose stamps need not be
// parsed. Checking the columns keeps migration replay safe.
func ensureHandbookSectionUpdatedColumns(ctx context.Context, tx *sql.Tx) error {
	added := false
	for _, table := range []string{"project_handbook", "project_handbook_revision"} {
		var present bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('`+table+`') WHERE name='section_updated_json')`).Scan(&present); err != nil {
			return err
		}
		if present {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN section_updated_json TEXT NOT NULL DEFAULT '{}'`); err != nil {
			return err
		}
		added = true
	}
	if !added {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT project_id,rev,section,updated_at FROM project_handbook_revision ORDER BY project_id,rev`)
	if err != nil {
		return err
	}
	type revisionStamp struct {
		projectID string
		rev       int64
		section   string
		updatedAt string
	}
	var revisions []revisionStamp
	for rows.Next() {
		var row revisionStamp
		if err := rows.Scan(&row.projectID, &row.rev, &row.section, &row.updatedAt); err != nil {
			rows.Close()
			return err
		}
		revisions = append(revisions, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	stamps := map[string]string{}
	currentProject := ""
	flush := func() error {
		if currentProject == "" {
			return nil
		}
		encoded, err := json.Marshal(stamps)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE project_handbook SET section_updated_json=? WHERE project_id=?`, string(encoded), currentProject)
		return err
	}
	for _, row := range revisions {
		if row.projectID != currentProject {
			if err := flush(); err != nil {
				return err
			}
			currentProject = row.projectID
			stamps = map[string]string{}
		}
		stamps[row.section] = row.updatedAt
		encoded, err := json.Marshal(stamps)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE project_handbook_revision SET section_updated_json=? WHERE project_id=? AND rev=?`, string(encoded), row.projectID, row.rev); err != nil {
			return err
		}
	}
	return flush()
}

// LatestSchemaVersion returns the newest migration version this binary applies.
// It is a read-only view of the migration list for tools that inspect a
// database without opening the store write path, such as doctor.
func LatestSchemaVersion() int {
	return migrations[len(migrations)-1].version
}

// seededSpawnModels is what the migrations seeded into the old per-tool model list (id and label), in order. A list that differs in an id,
// a label or its length was edited by the owner.
var seededSpawnModels = map[string][][2]string{
	"claude":   {{"haiku", "Haiku"}, {"sonnet", "Sonnet"}, {"opus", "Opus"}},
	"codex":    {{"gpt-6-sol", "GPT-6 Sol"}, {"gpt-6-luna", "GPT-6 Luna"}, {"gpt-6-astra", "GPT-6 Astra"}},
	"pi":       {{"ollama-cloud/gemma4:31b", "Gemma 4 31B"}},
	"opencode": {{"ollama-cloud/gemma4:31b", "Gemma 4 31B"}},
}

// harnessProviderDroppedFacts runs before migration 199's SQL drops the provider columns and returns the lines to log once it has committed, so
// the server log names every provider a harness used to define in aimebu with its id, its endpoint and the NAME of its key variable (never a
// key value: aimebu never stored one): automatic import into the machine's OpenCode config never touched a provider that was already saved, so
// one that existed only in aimebu has to be added to that config by hand after the upgrade.
func harnessProviderDroppedFacts(ctx context.Context, tx *sql.Tx) ([]string, error) {
	// A replay runs the migration list over a database already at this shape (tests delete schema_version rows on a current database), where the
	// endpoint and key columns are gone already: nothing is being dropped then, so nothing is logged and the replay stays safe.
	columns := map[string]bool{}
	info, err := tx.QueryContext(ctx, `PRAGMA table_info(harness_provider)`)
	if err != nil {
		return nil, err
	}
	for info.Next() {
		var cid, notNull, pk int
		var name, columnType string
		var dflt sql.NullString
		if err := info.Scan(&cid, &name, &columnType, &notNull, &dflt, &pk); err != nil {
			info.Close()
			return nil, err
		}
		columns[name] = true
	}
	if err := info.Err(); err != nil {
		info.Close()
		return nil, err
	}
	info.Close()
	if !columns["base_url"] || !columns["key_env"] || !columns["position"] {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT launcher_id,id,base_url,key_env FROM harness_provider ORDER BY launcher_id,position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var launcher, id, endpoint, keyEnv string
		if err := rows.Scan(&launcher, &id, &endpoint, &keyEnv); err != nil {
			return nil, err
		}
		if endpoint == "" {
			endpoint = "none"
		}
		if keyEnv == "" {
			keyEnv = "none"
		}
		lines = append(lines, fmt.Sprintf("harness %s provider %s dropped: endpoint %s, key variable %s (add it to the machine's OpenCode config to keep using it)", launcher, id, endpoint, keyEnv))
	}
	return lines, rows.Err()
}

// harnessUnused is the SQL for a seeded launcher nobody enabled or uses (alias l), which migration 69 deletes.
const harnessUnused = `(l.preset=1 AND l.enabled=0 AND l.id NOT IN (SELECT launcher_id FROM agent WHERE launcher_id IS NOT NULL)
	AND l.id NOT IN (SELECT launcher_id FROM agent_switch WHERE launcher_id IS NOT NULL))`

// harnessMigrationFacts runs before migration 69's SQL and returns the lines to log once it has committed, so the log shows exactly what
// happened to the owner's setup. It also keeps, per tool whose launchers would all be deleted while its model list was customised, one
// disabled launcher (recorded in the temporary harness_keep table the SQL reads), so that list survives; the lists that are dropped
// anyway are written out in full.
func harnessMigrationFacts(ctx context.Context, tx *sql.Tx) ([]string, error) {
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS harness_keep(id TEXT PRIMARY KEY)`); err != nil {
		return nil, err
	}
	type entry struct{ slug, label string }
	lists := map[string][]entry{}
	rows, err := tx.QueryContext(ctx, `SELECT tool,model_id,label FROM spawn_model ORDER BY tool,position`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tool, slug, label string
		if err := rows.Scan(&tool, &slug, &label); err != nil {
			rows.Close()
			return nil, err
		}
		lists[tool] = append(lists[tool], entry{slug, label})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	kept := map[string]bool{}
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT l.tool FROM machine_launcher l WHERE NOT `+harnessUnused)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tool string
		if err := rows.Scan(&tool); err != nil {
			rows.Close()
			return nil, err
		}
		kept[tool] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var lines []string
	tools := make([]string, 0, len(lists))
	for tool := range lists {
		tools = append(tools, tool)
	}
	sort.Strings(tools)
	for _, tool := range tools {
		if kept[tool] {
			continue
		}
		var parts []string
		customised := len(lists[tool]) != len(seededSpawnModels[tool])
		for i, item := range lists[tool] {
			parts = append(parts, fmt.Sprintf("%d:%s=%q", i, item.slug, item.label))
			customised = customised || i >= len(seededSpawnModels[tool]) || seededSpawnModels[tool][i] != [2]string{item.slug, item.label}
		}
		var keepID string
		if customised {
			err := tx.QueryRowContext(ctx, `SELECT l.id FROM machine_launcher l JOIN machine m ON m.id=l.machine_id WHERE l.tool=? ORDER BY m.is_host DESC, m.id, l.containerized, l.name LIMIT 1`, tool).Scan(&keepID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		if keepID != "" {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO harness_keep(id) VALUES (?)`, keepID); err != nil {
				return nil, err
			}
			lines = append(lines, fmt.Sprintf("the %s model list was edited and no launcher of that tool is enabled or used: one disabled harness is kept so it survives (%s)", tool, strings.Join(parts, ", ")))
		} else {
			lines = append(lines, fmt.Sprintf("the %s model list is dropped with its launchers (position:slug=label): %s", tool, strings.Join(parts, ", ")))
		}
	}
	rows, err = tx.QueryContext(ctx, `SELECT m.name,l.tool,l.name FROM machine_launcher l JOIN machine m ON m.id=l.machine_id
		WHERE `+harnessUnused+` AND l.id NOT IN (SELECT id FROM harness_keep) ORDER BY m.name,l.tool,l.name`)
	if err != nil {
		return nil, err
	}
	var removed []string
	for rows.Next() {
		var machine, tool, name string
		if err := rows.Scan(&machine, &tool, &name); err != nil {
			rows.Close()
			return nil, err
		}
		removed = append(removed, machine+" "+tool+"/"+name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var total, copied int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM machine_launcher`).Scan(&total); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM machine_launcher l JOIN spawn_model s ON s.tool=l.tool
		WHERE NOT `+harnessUnused+` OR l.id IN (SELECT id FROM harness_keep)`).Scan(&copied); err != nil {
		return nil, err
	}
	list := "none"
	if len(removed) > 0 {
		list = strings.Join(removed, ", ")
	}
	summary := fmt.Sprintf("%d launchers kept as harnesses with %d model entries copied from the old per-tool list; %d unused seeded launchers deleted (%s)", total-len(removed), copied, len(removed), list)
	// Models agents use that the old list did not have are added to their harness, so no live agent changes model.
	rows, err = tx.QueryContext(ctx, `SELECT DISTINCT m.name,l.tool,l.name,a.model FROM (
			SELECT launcher_id, model FROM agent WHERE launcher_id IS NOT NULL AND revoked_at IS NULL AND model<>''
			UNION SELECT launcher_id, model FROM agent_switch WHERE launcher_id IS NOT NULL AND model<>'' AND state IN ('draining','starting')) a
		JOIN machine_launcher l ON l.id=a.launcher_id JOIN machine m ON m.id=l.machine_id
		WHERE NOT EXISTS (SELECT 1 FROM spawn_model s WHERE s.tool=l.tool AND s.model_id=a.model) ORDER BY m.name,l.tool,l.name,a.model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var added []string
	for rows.Next() {
		var machine, tool, name, model string
		if err := rows.Scan(&machine, &tool, &name, &model); err != nil {
			return nil, err
		}
		added = append(added, fmt.Sprintf("%s %s/%s: %s", machine, tool, name, model))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lines = append([]string{summary}, lines...)
	if len(added) > 0 {
		lines = append(lines, "models agents already use that the old list lacked are added to their harness (not as the default): "+strings.Join(added, "; "))
	}
	return lines, nil
}

// removeReportChats retires report rooms, their notices, and rows owned by
// turns in those rooms. Surviving rows keep their identity when they only
// cite removed data: nullable message, outbox, inbox, memory, schedule-run,
// turn-parent and room-parent references are cleared. Anomalous agent homes
// are repaired below. The explicit list is deliberate: this migration runs
// on existing databases and must never infer a delete from a new foreign key.
func removeReportChats(ctx context.Context, tx *sql.Tx) error {
	statements := []string{
		`CREATE TEMP TABLE report_rooms AS SELECT id FROM room WHERE dm_key LIKE 'bugreport:%'`,
		`CREATE TEMP TABLE report_messages AS SELECT id,no FROM message WHERE room_id IN (SELECT id FROM report_rooms) OR id IN (SELECT message_id FROM bug_report)`,
		`CREATE TEMP TABLE report_turns AS SELECT id FROM turn WHERE room_id IN (SELECT id FROM report_rooms)`,
		`CREATE TEMP TABLE report_notes AS SELECT id FROM note WHERE room_id IN (SELECT id FROM report_rooms) OR message_id IN (SELECT id FROM report_messages)`,
		`CREATE TEMP TABLE report_inbox AS SELECT id FROM inbox_item WHERE room_id IN (SELECT id FROM report_rooms) OR message_id IN (SELECT id FROM report_messages)`,
		`CREATE TEMP TABLE report_schedules AS SELECT id FROM schedule WHERE room_id IN (SELECT id FROM report_rooms)`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("report chat migration prepare: %w", err)
		}
	}
	// A DM cannot become an agent's home through the normal seat rule (content.go).
	// Repair an anomalous old home to the project's home, or NULL when there is none.
	if _, err := tx.ExecContext(ctx, `UPDATE agent SET home_room_id=(
		SELECT r.id FROM room r WHERE r.project_id=agent.project_id AND r.kind='home'
		ORDER BY r.created_at,r.id LIMIT 1)
		WHERE home_room_id IN (SELECT id FROM report_rooms)`); err != nil {
		return fmt.Errorf("report chat migration rehome agent: %w", err)
	}
	// These nullable references belong to surviving rows. In particular, an
	// ordinary inbox item's answer_message_id must lose its removed answer.
	updates := []string{
		`UPDATE room SET parent_id=NULL WHERE id NOT IN (SELECT id FROM report_rooms) AND parent_id IN (SELECT id FROM report_rooms)`,
		`UPDATE message SET reply_to=NULL WHERE room_id NOT IN (SELECT id FROM report_rooms) AND reply_to IN (SELECT id FROM report_messages)`,
		`UPDATE message SET thread_root=NULL WHERE room_id NOT IN (SELECT id FROM report_rooms) AND thread_root IN (SELECT id FROM report_messages)`,
		`UPDATE outbox SET reply_to=NULL WHERE room_id NOT IN (SELECT id FROM report_rooms) AND reply_to IN (SELECT id FROM report_messages)`,
		`UPDATE outbox SET thread_root=NULL WHERE room_id NOT IN (SELECT id FROM report_rooms) AND thread_root IN (SELECT id FROM report_messages)`,
		`UPDATE inbox_item SET answer_message_id=NULL WHERE id NOT IN (SELECT id FROM report_inbox) AND answer_message_id IN (SELECT id FROM report_messages)`,
		`UPDATE inbox_item SET turn_id=NULL WHERE id NOT IN (SELECT id FROM report_inbox) AND turn_id IN (SELECT id FROM report_turns)`,
		`UPDATE project_memory SET source_message_id=NULL WHERE source_message_id IN (SELECT id FROM report_messages)`,
		`UPDATE global_memory SET source_message_id=NULL WHERE source_message_id IN (SELECT id FROM report_messages)`,
		`UPDATE schedule_run SET message_id=NULL WHERE schedule_id NOT IN (SELECT id FROM report_schedules) AND message_id IN (SELECT id FROM report_messages)`,
		`UPDATE turn SET parent_turn_id=NULL WHERE id NOT IN (SELECT id FROM report_turns) AND parent_turn_id IN (SELECT id FROM report_turns)`,
	}
	for _, statement := range updates {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("report chat migration clear reference: %w", err)
		}
	}
	// Every DELETE names the table and exactly the report-owned rows. A report
	// turn owns its outbox, read log and usage even when they name ordinary rooms;
	// usage of report-chat turns is intentionally dropped. A surviving turn's
	// read log naming a removed room also goes with that room. Attachment rows
	// are removed, but their files remain on disk for separate file cleanup.
	// Rows attached to a report notice in an ordinary home room are report-owned.
	deletes := []string{
		`DELETE FROM boundary_pending WHERE inbox_id IN (SELECT id FROM report_inbox)`,
		`DELETE FROM inbox_item_seen WHERE item_id IN (SELECT id FROM report_inbox)`,
		`DELETE FROM provider_limit_retry WHERE note_id IN (SELECT id FROM report_notes) OR source_turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM turn_note WHERE note_id IN (SELECT id FROM report_notes) OR turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM receipt WHERE turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM provider_limit WHERE turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM switch_handoff_turn WHERE turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM turn_room_read WHERE room_id IN (SELECT id FROM report_rooms) OR turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM usage_record WHERE room_id IN (SELECT id FROM report_rooms) OR turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM outbox WHERE room_id IN (SELECT id FROM report_rooms) OR turn_id IN (SELECT id FROM report_turns)`,
		`DELETE FROM schedule_run WHERE schedule_id IN (SELECT id FROM report_schedules)`,
		`DELETE FROM message_reference_grant WHERE source_message_id IN (SELECT id FROM report_messages) OR target_no IN (SELECT no FROM report_messages)`,
		`DELETE FROM reaction WHERE message_id IN (SELECT id FROM report_messages)`,
		`DELETE FROM attachment WHERE room_id IN (SELECT id FROM report_rooms) OR message_id IN (SELECT id FROM report_messages)`,
		`DELETE FROM note WHERE id IN (SELECT id FROM report_notes)`,
		`DELETE FROM inbox_item WHERE id IN (SELECT id FROM report_inbox)`,
		`DELETE FROM event WHERE room_id IN (SELECT id FROM report_rooms) OR (json_valid(payload_json) AND json_extract(payload_json,'$.message_id') IN (SELECT id FROM report_messages))`,
		`DELETE FROM task_note WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM room_read_cursor WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM room_view_preference WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM room_member WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM agent_room_seen WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM agent_switch WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM agent_worktree WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM command_job WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM legacy_room_member WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM legacy_room WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM role_spawn_warning WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM room_worktree_instance WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM room_worktree WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM schedule WHERE id IN (SELECT id FROM report_schedules)`,
		`DELETE FROM switch_handoff WHERE room_id IN (SELECT id FROM report_rooms)`,
		`DELETE FROM turn WHERE id IN (SELECT id FROM report_turns)`,
		`DELETE FROM message WHERE id IN (SELECT id FROM report_messages)`,
		`DELETE FROM room WHERE id IN (SELECT id FROM report_rooms)`,
	}
	for _, statement := range deletes {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("report chat migration delete %s: %w", statement, err)
		}
	}
	for _, table := range []string{"report_schedules", "report_inbox", "report_notes", "report_turns", "report_messages", "report_rooms"} {
		if _, err := tx.ExecContext(ctx, `DROP TABLE `+table); err != nil {
			return err
		}
	}
	return nil
}

// ensureProgressColumns adds the per-machine progress capability and epoch state used by the compaction-loop guard.
func ensureProgressColumns(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ name, definition string }{
		{"progress_epoch", "INTEGER NOT NULL DEFAULT 0"},
		{"progress_capable", "INTEGER NOT NULL DEFAULT 0"},
		{"progress_journal_id", "TEXT NOT NULL DEFAULT ''"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('machine') WHERE name=?`, column.name).Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE machine ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
	}
	return nil
}
