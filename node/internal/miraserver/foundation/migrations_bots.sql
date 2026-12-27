-- Bot configuration and work survive independently of engine history. A conversation
-- UUID is a reference, never a foreign key into a rebuildable thread projection.
CREATE TABLE mira_bots (
    id uuid PRIMARY KEY,
    slug text NOT NULL UNIQUE CHECK(slug ~ '^[a-z0-9][a-z0-9_-]{0,63}$'),
    name text NOT NULL CHECK(btrim(name)<>''),
    description text NOT NULL DEFAULT '',
    default_agent jsonb NOT NULL CHECK(jsonb_typeof(default_agent)='object'),
    cwd text NOT NULL CHECK(cwd<>''),
    template_id text, -- includes the built-in 'auto' template
    preset_id uuid,
    instructions text NOT NULL DEFAULT '',
    context_files jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(context_files)='array'),
    views jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(views)='array'),
    status text NOT NULL DEFAULT 'active' CHECK(status IN ('active','paused','archived')),
    pinned boolean NOT NULL DEFAULT false,
    sort_order integer NOT NULL DEFAULT 0,
    revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
    updated_source text NOT NULL CHECK(updated_source IN ('admin_web','cli')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    archived_at timestamptz,
    CHECK((status='archived')=(archived_at IS NOT NULL))
);

CREATE TABLE mira_bot_automations (
    id uuid PRIMARY KEY,
    bot_id uuid NOT NULL REFERENCES mira_bots,
    name text NOT NULL CHECK(btrim(name)<>''),
    trigger_kind text NOT NULL CHECK(trigger_kind IN ('cron','interval','once','manual')),
    cron_expr text,
    timezone text,
    period_seconds bigint,
    run_at timestamptz,
    mode text NOT NULL DEFAULT 'fresh' CHECK(mode IN ('fresh','reuse')),
    sticky_conversation_id uuid,
    agent_override jsonb CHECK(jsonb_typeof(agent_override)='object'),
    template_id text,
    preset_id uuid,
    prompt text NOT NULL CHECK(btrim(prompt)<>''),
    precheck_json jsonb CHECK(jsonb_typeof(precheck_json)='object'),
    missed_policy text NOT NULL DEFAULT 'coalesce_one' CHECK(missed_policy IN ('skip','coalesce_one')),
    max_consecutive_failures integer NOT NULL DEFAULT 3 CHECK(max_consecutive_failures>0),
    consecutive_failures integer NOT NULL DEFAULT 0 CHECK(consecutive_failures>=0),
    max_runs_per_day integer CHECK(max_runs_per_day>0),
    enabled boolean NOT NULL DEFAULT false,
    paused_reason text NOT NULL DEFAULT '',
    next_run_at timestamptz,
    revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
    updated_source text NOT NULL DEFAULT 'system' CHECK(updated_source IN ('admin_web','cli','system')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    deleted_at timestamptz,
    UNIQUE(bot_id,id),
    CHECK(sticky_conversation_id IS NULL OR mode='reuse'),
    CHECK(NOT enabled OR deleted_at IS NULL),
    CHECK((trigger_kind='cron')=(cron_expr IS NOT NULL)),
    CHECK(trigger_kind<>'cron' OR (btrim(cron_expr)<>'' AND timezone IS NOT NULL AND timezone<>'')),
    CHECK((trigger_kind='interval')=(period_seconds IS NOT NULL)),
    CHECK(period_seconds>0),
    CHECK((trigger_kind='once')=(run_at IS NOT NULL))
);
CREATE INDEX mira_bot_automations_due ON mira_bot_automations(next_run_at,id)
    WHERE enabled AND deleted_at IS NULL;
CREATE INDEX mira_bot_automations_sticky ON mira_bot_automations(sticky_conversation_id)
    WHERE sticky_conversation_id IS NOT NULL;

CREATE TABLE mira_bot_runs (
    id uuid PRIMARY KEY,
    bot_id uuid NOT NULL REFERENCES mira_bots,
    automation_id uuid,
    scheduled_for timestamptz,
    trigger_kind text NOT NULL CHECK(trigger_kind IN ('scheduled','manual','rerun')),
    status text NOT NULL CHECK(status IN ('prechecking','skipped_precheck','precheck_failed',
        'skipped_offline','skipped_overlap','queued','running','completed','quiet','failed','cancelled','unknown')),
    precheck_process_id text,
    precheck_cursor bigint NOT NULL DEFAULT 0 CHECK(precheck_cursor>=0),
    precheck_exit_code integer,
    precheck_output text NOT NULL DEFAULT '' CHECK(octet_length(precheck_output)<=65536),
    collaboration_request_id uuid UNIQUE REFERENCES mira_collaboration_requests,
    conversation_id uuid,
    engine text CHECK(engine IN ('codex','claude','antigravity')),
    generation bigint,
    turn_id text,
    detail text NOT NULL DEFAULT '',
    config_snapshot jsonb NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(config_snapshot)='object'),
    source text NOT NULL DEFAULT 'system' CHECK(source IN ('admin_web','cli','system')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    UNIQUE(bot_id,id),
    FOREIGN KEY(bot_id,automation_id) REFERENCES mira_bot_automations(bot_id,id),
    CHECK(trigger_kind<>'scheduled' OR (automation_id IS NOT NULL AND scheduled_for IS NOT NULL))
);
CREATE UNIQUE INDEX mira_bot_runs_active ON mira_bot_runs(automation_id)
    WHERE automation_id IS NOT NULL AND status IN ('prechecking','queued','running');
CREATE UNIQUE INDEX mira_bot_runs_occurrence ON mira_bot_runs(automation_id,scheduled_for)
    WHERE trigger_kind='scheduled';
CREATE INDEX mira_bot_runs_history ON mira_bot_runs(bot_id,created_at DESC,id);
CREATE INDEX mira_bot_runs_rule_history ON mira_bot_runs(automation_id,created_at DESC,id);
CREATE INDEX mira_bot_runs_turn ON mira_bot_runs(conversation_id,turn_id) WHERE turn_id IS NOT NULL;

CREATE TABLE mira_bot_items (
    id uuid PRIMARY KEY,
    bot_id uuid REFERENCES mira_bots,
    external_key text CHECK(external_key<>'' AND octet_length(external_key)<=1024),
    title text NOT NULL CHECK(btrim(title)<>''),
    summary text NOT NULL DEFAULT '',
    state text NOT NULL DEFAULT 'planned' CHECK(state IN ('suggested','planned','working','waiting','done','cancelled')),
    priority integer NOT NULL DEFAULT 0,
    done_means text NOT NULL DEFAULT '',
    waiting_reason text NOT NULL DEFAULT '',
    owner_conversation_id uuid,
    source_conversation_id uuid,
    source_run_id uuid REFERENCES mira_bot_runs,
    tags jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(tags)='array'),
    references_json jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(references_json)='array'),
    snooze_until timestamptz,
    result_note text NOT NULL DEFAULT '',
    read_revision bigint NOT NULL DEFAULT 0 CHECK(read_revision BETWEEN 0 AND revision),
    revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
    updated_source text NOT NULL DEFAULT 'system' CHECK(updated_source IN ('admin_web','cli','system')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    closed_at timestamptz,
    UNIQUE(bot_id,id),
    CHECK((state IN ('done','cancelled'))=(closed_at IS NOT NULL))
);
CREATE UNIQUE INDEX mira_bot_items_open_key ON mira_bot_items(bot_id,external_key)
    WHERE closed_at IS NULL AND external_key IS NOT NULL AND bot_id IS NOT NULL;
CREATE UNIQUE INDEX mira_bot_items_unbound_key ON mira_bot_items(coalesce(source_conversation_id,'00000000-0000-0000-0000-000000000000'::uuid),external_key)
    WHERE closed_at IS NULL AND external_key IS NOT NULL AND bot_id IS NULL;
CREATE INDEX mira_bot_items_recent_closed ON mira_bot_items(bot_id,external_key,closed_at DESC)
    WHERE closed_at IS NOT NULL;
CREATE INDEX mira_bot_items_list ON mira_bot_items(bot_id,state,updated_at DESC,id);

CREATE TABLE mira_bot_decisions (
    id uuid PRIMARY KEY,
    item_id uuid NOT NULL REFERENCES mira_bot_items,
    bot_id uuid REFERENCES mira_bots,
    reply_conversation_id uuid,
    decision_key text CHECK(decision_key<>'' AND octet_length(decision_key)<=1024),
    title text NOT NULL CHECK(btrim(title)<>''),
    context text NOT NULL DEFAULT '',
    recommendation text NOT NULL DEFAULT '',
    choice_json jsonb CHECK(jsonb_typeof(choice_json)='object'),
    draft_json jsonb CHECK(jsonb_typeof(draft_json)='object'),
    allow_comment boolean NOT NULL DEFAULT true,
    badges_json jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(badges_json)='array'),
    references_json jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(references_json)='array'),
    submit_label text NOT NULL DEFAULT '',
    resolve_mode text NOT NULL DEFAULT 'reply' CHECK(resolve_mode IN ('reply','record')),
    notify_level text NOT NULL DEFAULT 'badge' CHECK(notify_level IN ('none','badge','push')),
    status text NOT NULL DEFAULT 'open' CHECK(status IN ('open','answered','withdrawn','superseded')),
    answer_json jsonb,
    answer_source text CHECK(answer_source IN ('admin_web','cli')),
    reply_request_id uuid UNIQUE REFERENCES mira_collaboration_requests,
    read_revision bigint NOT NULL DEFAULT 0 CHECK(read_revision BETWEEN 0 AND revision),
    revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
    updated_source text NOT NULL DEFAULT 'system' CHECK(updated_source IN ('admin_web','cli','system')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    answered_at timestamptz,
    UNIQUE(item_id,decision_key),
    FOREIGN KEY(bot_id,item_id) REFERENCES mira_bot_items(bot_id,id),
    CHECK(resolve_mode<>'reply' OR reply_conversation_id IS NOT NULL),
    CHECK(reply_request_id IS NULL OR (resolve_mode='reply' AND status='answered')),
    CHECK((status='answered')=(answered_at IS NOT NULL)),
    CHECK((status='answered')=(answer_json IS NOT NULL)),
    CHECK((status='answered')=(answer_source IS NOT NULL))
);
CREATE UNIQUE INDEX mira_bot_decisions_open ON mira_bot_decisions(item_id) WHERE status='open';
CREATE INDEX mira_bot_decisions_inbox ON mira_bot_decisions(status,updated_at DESC,id);

-- Reserve by creation request before contacting the runtime. The native ID is
-- assigned in bindCreation. A pending rotation never displaces a usable Home.
CREATE TABLE mira_bot_conversations (
    request_id uuid PRIMARY KEY REFERENCES mira_collaboration_requests,
    bot_id uuid NOT NULL REFERENCES mira_bots,
    conversation_id uuid UNIQUE,
    engine text NOT NULL CHECK(engine IN ('codex','claude','antigravity')),
    role text NOT NULL CHECK(role IN ('home','side','task','automation')),
    item_id uuid,
    automation_id uuid,
    run_id uuid,
    quiet boolean NOT NULL DEFAULT false,
    config_snapshot jsonb NOT NULL CHECK(jsonb_typeof(config_snapshot)='object'),
    notify_conversation_id uuid,
    source text NOT NULL CHECK(source IN ('admin_web','cli','system')),
    created_at timestamptz NOT NULL DEFAULT now(),
    archived_at timestamptz,
    deleted_at timestamptz,
    FOREIGN KEY(bot_id,item_id) REFERENCES mira_bot_items(bot_id,id),
    FOREIGN KEY(bot_id,automation_id) REFERENCES mira_bot_automations(bot_id,id),
    FOREIGN KEY(bot_id,run_id) REFERENCES mira_bot_runs(bot_id,id)
);
CREATE UNIQUE INDEX mira_bot_home ON mira_bot_conversations(bot_id)
    WHERE role='home' AND conversation_id IS NOT NULL AND archived_at IS NULL;
CREATE INDEX mira_bot_conversations_list ON mira_bot_conversations(bot_id,created_at DESC,request_id);

CREATE TABLE mira_bot_receipts (
    operation_id uuid PRIMARY KEY,
    scope text NOT NULL,
    digest bytea NOT NULL CHECK(octet_length(digest)=32),
    response_json jsonb NOT NULL,
    source text NOT NULL CHECK(source IN ('admin_web','cli','system')),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE mira_bot_notification_links (
    decision_id uuid NOT NULL REFERENCES mira_bot_decisions ON DELETE CASCADE,
    delivery_id uuid PRIMARY KEY,
    node_id uuid NOT NULL,
    dismissed boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    dismissed_at timestamptz,
    CHECK(dismissed=(dismissed_at IS NOT NULL))
);
CREATE INDEX mira_bot_notification_decision ON mira_bot_notification_links(decision_id) WHERE NOT dismissed;

-- Mirroring the wake cleanup, write only new tables. A restore must not
-- reactivate an old Home or timer. Forget snapshots on permanent deletion.
CREATE FUNCTION mira_retire_bot_conversation() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE removed uuid; permanent boolean;
BEGIN
    IF TG_OP='UPDATE' THEN
        IF NOT NEW.archived OR OLD.archived THEN RETURN NULL; END IF;
    END IF;
    permanent:=TG_OP='DELETE';
    IF TG_TABLE_NAME='mira_thread_actions' THEN
        IF NEW.store_id<>'personal' OR NEW.thread_id !~* '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' THEN
            RETURN NULL;
        END IF;
        removed:=NEW.thread_id::uuid;
        permanent:=NEW.action='delete';
    ELSIF TG_TABLE_NAME='mira_claude_sessions' THEN
        removed:=OLD.session_id;
    ELSE
        removed:=OLD.id;
    END IF;
    UPDATE mira_bot_conversations SET archived_at=coalesce(archived_at,now()),
        role=CASE WHEN role='home' THEN 'side' ELSE role END,
        deleted_at=CASE WHEN permanent THEN now() ELSE deleted_at END,
        config_snapshot=CASE WHEN permanent THEN '{}'::jsonb ELSE config_snapshot END
        WHERE conversation_id=removed;
    UPDATE mira_bot_automations SET enabled=false,paused_reason='conversation_unavailable',
        sticky_conversation_id=NULL,next_run_at=NULL,updated_at=now(),revision=revision+1,updated_source='system'
        WHERE mode='reuse' AND sticky_conversation_id=removed AND deleted_at IS NULL;
    RETURN NULL;
END $$;
CREATE TRIGGER mira_retire_bot_codex AFTER INSERT ON mira_thread_actions
    FOR EACH ROW WHEN (NEW.action IN ('archive','delete')) EXECUTE FUNCTION mira_retire_bot_conversation();
CREATE TRIGGER mira_retire_bot_claude AFTER DELETE OR UPDATE OF archived ON mira_claude_sessions
    FOR EACH ROW EXECUTE FUNCTION mira_retire_bot_conversation();
CREATE TRIGGER mira_retire_bot_agy AFTER DELETE OR UPDATE OF archived ON mira_agy_sessions
    FOR EACH ROW EXECUTE FUNCTION mira_retire_bot_conversation();
