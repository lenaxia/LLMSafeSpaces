-- 000062_session_presence — design 0073 §3.2 (lease ladder v3, lane 1):
-- the ground-truth publisher's store. agentd is the ONLY writer class
-- (the presence publication endpoint on the pod-identity automation
-- seam); the board engine reads these rows read-only in its observation
-- consult (lane 2, board.ladderV3 — until that flag flips, nothing
-- consumes them and the tables cost nothing).
--
--   * session_presence: ONE row per harness session (the harness id,
--     raw form — the engine resolves phrases through session_index at
--     consult time, the same lookup every board comms seam rides).
--     `state` carries the fold's verdict (mid_turn | suspended_ask |
--     idle | dead | unknown); `unknown` is the boot rule's shape
--     (§3.4: post-restart rows re-publish unknown until re-derivation
--     from the durable harness event log completes — never a false
--     idle/dead without evidence).
--   * `harness` is the authority class: 'opencode' rows may carry R3/R4
--     authority; 'pi' rows are diagnostic-class — consults filter on
--     this column (§3.4/§3.5: pi pods have no durable tool-event log).
--   * `reaction_seq` counts TOOL-part events anchored on the durable
--     harness event log (#2130's reaction class — restart-stable via
--     re-derivation, never a process counter); `turn_seq` is the
--     per-session monotonic turn count (dedupe/epoch).
--   * `published_at` is THIS row's write clock — the freshness input.
--     The re-publish IS the publisher loop's attestation (§3.3 F5): a
--     row the loop stops re-publishing decays to unknown past
--     MidTurnFreshness at READ time; no background job rewrites the
--     row (the honest degradation is the read's, never a writer's).
--   * `ask_episodes` is the #2127/F2 ask-resolution cycle count per
--     session (one board worker per claim, R9 — per-session IS
--     per-claim-epoch); the pendingCoupling's resume write escalates
--     origin ask_loop at the cap (AskEpisodeCap, default 3).
--
--   * presence_channels: ONE row per workspace, the publisher's own
--     liveness proof (the ~30s beat). Staleness is the channel-down
--     signal (§8.1: freeze + alert + ChannelDownEscalation — never a
--     silent renewal, never a kill); the absence of a row is the
--     feature-off shape (the publisher flag is default OFF — a
--     workspace that never published reads as not-on, not as down).
--
-- Part 2 extends tasks_pending_origin_check with the three v3
-- escalation origins the design names (§§3.3, 7, 8): ask_loop (the
-- repeated-ask orbit's terminus), stuck_turn (the MidTurnCeiling owner
-- question), stale_presence (MidTurnStaleEscalation + the channel-down
-- auto-escalation). The paired-flag constraint (000052) is untouched:
-- every new origin writes exactly the pending_input=true shape.

BEGIN;

CREATE TABLE IF NOT EXISTS public.session_presence (
    session_id      text PRIMARY KEY,
    workspace_id    uuid NOT NULL,
    state           text NOT NULL,
    state_since     timestamptz NOT NULL,
    turn_started_at timestamptz,
    last_frame_at   timestamptz,
    reaction_seq    bigint NOT NULL DEFAULT 0,
    turn_seq        bigint NOT NULL DEFAULT 0,
    ask_episodes    integer NOT NULL DEFAULT 0,
    harness         text NOT NULL DEFAULT 'opencode',
    agentd_instance text,
    published_at    timestamptz NOT NULL,
    CONSTRAINT session_presence_state_check
        CHECK ((state = ANY (ARRAY['mid_turn'::text, 'suspended_ask'::text, 'idle'::text, 'dead'::text, 'unknown'::text]))),
    CONSTRAINT session_presence_harness_check
        CHECK ((harness = ANY (ARRAY['opencode'::text, 'pi'::text]))),
    CONSTRAINT session_presence_ask_episodes_check
        CHECK ((ask_episodes >= 0))
);

CREATE INDEX IF NOT EXISTS idx_session_presence_workspace
    ON public.session_presence (workspace_id);

ALTER TABLE public.session_presence DROP CONSTRAINT IF EXISTS session_presence_workspace_id_fkey;
ALTER TABLE public.session_presence
    ADD CONSTRAINT session_presence_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE CASCADE;

CREATE TABLE IF NOT EXISTS public.presence_channels (
    workspace_id        uuid PRIMARY KEY,
    last_beat_at        timestamptz NOT NULL,
    agentd_instance     text,
    sessions_published  integer NOT NULL DEFAULT 0,
    CONSTRAINT presence_channels_sessions_check
        CHECK ((sessions_published >= 0))
);

ALTER TABLE public.presence_channels DROP CONSTRAINT IF EXISTS presence_channels_workspace_id_fkey;
ALTER TABLE public.presence_channels
    ADD CONSTRAINT presence_channels_workspace_id_fkey
    FOREIGN KEY (workspace_id) REFERENCES public.workspaces(id) ON DELETE CASCADE;

-- The origin vocabulary extension: pre-drop, add back with the three
-- new v3 origins (the 000052 paired-flag constraint already admits
-- any origin the check admits; existing rows are untouched).
ALTER TABLE public.tasks DROP CONSTRAINT IF EXISTS tasks_pending_origin_check;
ALTER TABLE public.tasks ADD CONSTRAINT tasks_pending_origin_check
    CHECK ((pending_origin = ANY (ARRAY['worker'::text, 'escalated'::text, 'dependency_abandoned'::text,
        'drift_review'::text, 'ask_loop'::text, 'stuck_turn'::text, 'stale_presence'::text])));

COMMIT;
