// TypeScript port of the v1 agent-message provenance sentinel parser
// (pkg/session/agentmessage/agentmessage.go, issue #1465). The sentinel
// format is a stable API contract locked by the golden fixtures in the
// Go package's testdata/ — this port is verified against those same
// fixtures.
//
// The frontend only ever PARSES (user-side render strips the leading
// sentinel line and shows a provenance badge instead); composition is
// agentd-side at send time, from the harness-injected origin.
//
// Format v1: one HTML-comment line at the START of the message text,
// followed by one newline and the message:
//
//   <!-- lsp:agent-message-v1 {"fromSession":"ses_..."} -->
//
// The JSON payload carries fromSession (always); workspace is a legal
// v1 key v1 senders never emit (future cross-workspace origin, #1260).
// Unknown versions, malformed payloads, missing fromSession, interior
// or forged lines → not a sentinel: plain text, payload never breaks.

export interface AgentMessageOrigin {
  fromSession: string;
  workspace?: string;
  /** "injected" = platform-plugin attested; "self-declared" = model-supplied
   *  fallback (#1469 hybrid ruling). Empty for pre-mode sentinels. */
  mode?: string;
}

export interface ParsedAgentMessage {
  origin: AgentMessageOrigin | null;
  text: string;
}

const sentinelPrefix = "<!-- lsp:agent-message-v1 ";
const sentinelLinePattern = /^<!-- lsp:agent-message-v1 (\{.*\}) -->$/;

export function parseAgentMessage(text: string): ParsedAgentMessage {
  // A v2 envelope carrying a fromSession (the send_message writer) is an
  // agent origin too (Go Parse parity); a platform v2 envelope is not.
  if (text.startsWith(envelopePrefixV2)) {
    const { envelope, text: rest } = parseMessageEnvelope(text);
    if (!envelope || !envelope.fromSession || envelope.fromSession.trim() === "") {
      return { origin: null, text };
    }
    const origin: AgentMessageOrigin = { fromSession: envelope.fromSession };
    if (envelope.workspace) origin.workspace = envelope.workspace;
    if (envelope.mode) origin.mode = envelope.mode;
    return { origin, text: rest };
  }
  if (!text.startsWith(sentinelPrefix)) {
    return { origin: null, text };
  }
  const newline = text.indexOf("\n");
  const line = newline === -1 ? text : text.slice(0, newline);
  const m = sentinelLinePattern.exec(line);
  if (!m) {
    return { origin: null, text };
  }
  let raw: AgentMessageOrigin;
  try {
    raw = JSON.parse(m[1]!) as AgentMessageOrigin;
  } catch {
    return { origin: null, text };
  }
  if (typeof raw.fromSession !== "string" || raw.fromSession.trim() === "") {
    return { origin: null, text };
  }
  // Strict parity with the Go parser (locked by shared fixtures): keys
  // match exactly (JSON.parse is case-exact) and known keys must be
  // well-typed — a non-string workspace rejects the sentinel rather
  // than silently dropping the field. Unknown additive keys are
  // ignored on both sides.
  // Explicit null reads as ABSENT (parity with Go's json null-into-string
  // no-op — foreign emitters may serialize omitempty-less nulls; pinned
  // by the parse_null_keys_tolerated fixture both suites consume).
  const workspace = raw.workspace ?? undefined;
  const mode = raw.mode ?? undefined;
  if (workspace !== undefined && typeof workspace !== "string") {
    return { origin: null, text };
  }
  if (mode !== undefined && typeof mode !== "string") {
    return { origin: null, text };
  }
  const origin: AgentMessageOrigin = { fromSession: raw.fromSession };
  if (workspace !== undefined && workspace !== "") {
    origin.workspace = workspace;
  }
  if (mode !== undefined && mode !== "") {
    origin.mode = mode;
  }
  return { origin, text: newline === -1 ? "" : text.slice(newline + 1) };
}

// ---------------------------------------------------------------------------
// The v2 envelope (tsk-outland-yoke-covers) — port of ParseEnvelope in
// pkg/session/agentmessage/envelope.go, verified against the same
// envelope_* golden fixtures. EVERY user-role message the platform posts
// (a human's send included) opens with
//
//   <!-- lsp:agent-message-v2 {"origin":"board_wake","component":"…","queuedAt":"…"} -->
//
// origin is mandatory; component, eventId, queuedAt, client, outboxId,
// fromSession, workspace and mode are optional strings; unknown keys are
// ignored. A valid v1 sentinel reads as origin agent_message (session_notify
// for the notifier's mode), and a legacy v1 platform line (lease-nudge,
// board-wake, board-directive — no fromSession) reads by its mode, so old
// transcripts badge too.

export interface MessageEnvelope {
  version: 1 | 2;
  origin: string;
  component?: string;
  eventId?: string;
  queuedAt?: string;
  client?: string;
  outboxId?: string;
  fromSession?: string;
  workspace?: string;
  mode?: string;
}

export interface ParsedMessageEnvelope {
  envelope: MessageEnvelope | null;
  text: string;
}

const envelopePrefixV2 = "<!-- lsp:agent-message-v2 ";
const envelopeLinePatternV2 = /^<!-- lsp:agent-message-v2 (\{.*\}) -->$/;

const legacyV1Origins: Record<string, string> = {
  "lease-nudge": "board_nudge",
  "board-wake": "board_wake",
  "board-directive": "pause_directive",
  notify: "session_notify",
};

const envelopeKeys = [
  "origin",
  "component",
  "eventId",
  "queuedAt",
  "client",
  "outboxId",
  "fromSession",
  "workspace",
  "mode",
] as const;

function splitLine(text: string): { line: string; rest: string } {
  const newline = text.indexOf("\n");
  return newline === -1
    ? { line: text, rest: "" }
    : { line: text.slice(0, newline), rest: text.slice(newline + 1) };
}

function parseV1Envelope(text: string): ParsedMessageEnvelope {
  const v1 = parseAgentMessage(text);
  if (v1.origin) {
    const env: MessageEnvelope = {
      version: 1,
      origin: v1.origin.mode === "notify" ? "session_notify" : "agent_message",
      fromSession: v1.origin.fromSession,
    };
    if (v1.origin.workspace) env.workspace = v1.origin.workspace;
    if (v1.origin.mode) env.mode = v1.origin.mode;
    return { envelope: env, text: v1.text };
  }
  const { line, rest } = splitLine(text);
  const m = sentinelLinePattern.exec(line);
  if (!m) return { envelope: null, text };
  let raw: Record<string, unknown>;
  try {
    raw = JSON.parse(m[1]!) as Record<string, unknown>;
  } catch {
    return { envelope: null, text };
  }
  if (raw === null || typeof raw !== "object" || Array.isArray(raw)) return { envelope: null, text };
  const mode = raw.mode;
  if (typeof mode !== "string") return { envelope: null, text };
  const origin = Object.prototype.hasOwnProperty.call(legacyV1Origins, mode) ? legacyV1Origins[mode] : undefined;
  if (!origin) return { envelope: null, text };
  return { envelope: { version: 1, origin, mode }, text: rest };
}

export function parseMessageEnvelope(text: string): ParsedMessageEnvelope {
  if (text.startsWith(sentinelPrefix)) return parseV1Envelope(text);
  if (!text.startsWith(envelopePrefixV2)) return { envelope: null, text };
  const { line, rest } = splitLine(text);
  const m = envelopeLinePatternV2.exec(line);
  if (!m) return { envelope: null, text };
  let raw: Record<string, unknown>;
  try {
    raw = JSON.parse(m[1]!) as Record<string, unknown>;
  } catch {
    return { envelope: null, text };
  }
  if (raw === null || typeof raw !== "object" || Array.isArray(raw)) return { envelope: null, text };
  const env: Record<string, string> = {};
  for (const key of envelopeKeys) {
    // Explicit null reads as ABSENT (Go json null-into-string parity).
    const v = raw[key] ?? undefined;
    if (v === undefined) continue;
    if (typeof v !== "string") return { envelope: null, text };
    if (v !== "") env[key] = v;
  }
  if (!env.origin || env.origin.trim() === "") return { envelope: null, text };
  return { envelope: { version: 2, ...env } as MessageEnvelope, text: rest };
}

/** Strips a leading v1/v2 envelope line; other text is returned unchanged. */
export function stripMessageEnvelope(text: string): string {
  return parseMessageEnvelope(text).text;
}
