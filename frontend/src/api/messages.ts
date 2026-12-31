import { api, getRaw } from "./client";
import { EMPTY_COMPLETION_CODE } from "../lib/turnOutcome";
import { fileNoticeText } from "./fileNotices";
import type { Message, SendMessageRequest } from "./types";

// ContractMessage is the wire shape from the API's GetHistory endpoint
// when the Adapter is wired (US-65.4). Mirrors pkg/session.Message.
// Exported: the #2385 keep-list contract tests type their fixtures
// against the wire shape.
export interface ContractMessage {
  id: string;
  type: string;
  createdAt?: string;
  text?: string;
  parts?: Array<{
    type: string;
    id?: string;
    text?: string;
    reasoning?: string;
    tool?: {
      name?: string;
      callId?: string;
      input?: unknown;
      output?: unknown;
      state?: {
        status?: string;
        error?: string;
        startedAt?: string;
      };
    };
    fileChange?: {
      path?: string;
      patch?: string;
      status?: string;
    };
    custom?: {
      kind?: string;
      data?: unknown;
    };
  }>;
  model?: { id?: string; provider?: string };
  // The turn-failure envelope (pkg/session.Message.Error on the wire):
  // code: one of the closed outcome vocabulary (lib/turnOutcome.ts,
  // design 0081 §3B) + the verbatim reason.
  // #2385 context: contract_gen.go marshals it as `error` by design; the
  // part union is capped at 5 forever (design 0049 §4.1 rule 1), so
  // errors ride THIS field, never a part. It was typed out of existence
  // here once: an assistant message whose only payload is an error has
  // EMPTY parts BY DESIGN (the turn failed before anything rendered) and
  // the parts-length filter then dropped the whole message — every 429
  // became a silent gap (the 2026-12-16 incident). #2417's landed B2 arm
  // already keeps and MARKS that turn (below); #2385's remaining delta
  // here is the model_switch disposition.
  error?: { code?: string; message?: string } | null;
  // #2385: model_switch endpoints (contract ModelRef) — the divider
  // text's two models. They ride dedicated message fields, not parts.
  fromModel?: { id?: string; provider?: string };
  toModel?: { id?: string; provider?: string };
  // #2385: documented-drop message shapes (shell/agent_switch/system) —
  // typed so fixtures against the full wire shape stay honest.
  command?: string;
  exitCode?: number;
  fromAgent?: string;
  toAgent?: string;
}

// ZERO_PART_TURN_REASON mirrors pkg/session.ZeroPartTurnReason (the ONE
// classifier's canonical reason, turnfailure.go): the frontend render
// seam owns its own translation (contract §2.9) and its last-line
// defense — an assistant turn that arrives with ZERO parts must never
// render as a normal completion, envelope or not. The backend adapters
// mark the shape (AttachTurnFailure); when the envelope is missing
// (upstream drift), the translation marks it here so the transcript
// renders the failure instead of a clean empty completion.
const ZERO_PART_TURN_REASON = "generation produced no content (empty assistant turn)";

// compactionRecordText reads a compaction record's summary from BOTH
// wire shapes: the walked 2.x record (one PartText part — the #2412
// evidence fix's shape) and the V1 CompactionMessage (message-level
// text, no parts). A summary-less record still renders as the typed
// record (the header is the record) — never a silent gap.
function compactionRecordText(m: ContractMessage): string {
  const partText = (m.parts ?? [])
    .filter((p) => p.type === "text" && p.text)
    .map((p) => p.text!)
    .join("\n");
  return partText || m.text || "";
}

// model_switch → the system divider (#2385). The models ride the
// contract's dedicated message fields (fromModel/toModel), not parts; a
// missing endpoint is rendered as unknown rather than invented. The pi
// leg records only the to-side (pkg/agent/pi translate.go maps
// model_change through ModelSwitchMessage(id, nil, to)), so every
// endpoint shape must divide honestly.
function modelSwitchDivider(m: ContractMessage): Message {
  const from = m.fromModel?.id;
  const to = m.toModel?.id;
  let systemText: string;
  if (from && to) systemText = `Switched model: ${from} → ${to}`;
  else if (from) systemText = `Switched model: ${from} → (unknown)`;
  else if (to) systemText = `Switched model: ${to}`;
  else systemText = "Model switched";
  return {
    id: m.id,
    role: "system",
    parts: [],
    systemText,
    createdAt: m.createdAt || undefined,
  };
}

// --- The #2385 keep-list: a DOCUMENTED CONTRACT, not a patch ---
//
// transformHistory is the single choke point BOTH history paths share
// (getHistory — useChatStream's fallback path; getHistoryPage — the
// infinite-query hot path, useMessageHistory), so the survival set is
// enumerated here, once, with a written disposition for every
// MessageType the frozen ABI can emit (frontend/src/abi contract_pb.ts,
// the same generated enum ChatPage consumes):
//
//   USER         survives with displayable parts (dropped only when it
//                has no parts and no error — nothing to show)
//   ASSISTANT    survives with displayable parts OR the turn-failure
//                envelope — empty parts BECAUSE the turn failed are kept
//                with the envelope verbatim (#2417's landed B2 arm), and
//                the unmarked zero-part shape is MARKED here (never a
//                clean empty completion); MessageBubble renders the
//                turn-failure marker + the verbatim reason from
//                Message.error
//   MODEL_SWITCH survives as a system divider (role "system" +
//                systemText) — model changes are attributable in the
//                transcript, never silently swallowed (#2385)
//   COMPACTION   survives as the TYPED compaction record (#2417's landed
//                B5 arm — the record card, never absorbed, never a
//                silent gap)
//   SHELL        dropped today — the frontend has no shell-entry
//                surface (documented drop, not an accident)
//   AGENT_SWITCH dropped today — the frontend has no agent-switch
//                surface (documented drop, not an accident)
//   SYSTEM       dropped today — contract system notes have no frontend
//                surface yet
//
// messages.2385.test.ts walks the generated ABI enum against this
// table and the transform's actual fates: a message type added to the
// contract without a disposition here (and a fate in the transform)
// reddens the contract test.

export function transformHistory(raw: ContractMessage[]): Message[] {
  return raw
    .filter((m) => m.type === "user" || m.type === "assistant" || m.type === "compaction" || m.type === "model_switch")
    .map((m): Message | null => {
      // B5 (contract §2.9): the compaction renders as a TYPED history
      // record — never silently absorbed into the message list, never a
      // silent gap. The record rides type "compaction" (the contract's
      // MessageCompaction output; the #2412 fix keeps the 2.x record
      // MessageCompaction-shaped, NOT MessageSystem).
      if (m.type === "compaction") {
        return {
          id: m.id,
          role: "assistant",
          parts: [{ type: "compaction", text: compactionRecordText(m) }],
          createdAt: m.createdAt || undefined,
        };
      }
      // #2385: model_switch is the system divider (see the keep-list
      // above) — attributable in the transcript, never a chat bubble.
      if (m.type === "model_switch") {
        return modelSwitchDivider(m);
      }
      const rawParts = m.parts ?? [];
      const envelope = m.error?.code || m.error?.message
        ? { code: m.error!.code ?? "", message: m.error!.message ?? "" }
        : undefined;
      const parts = rawParts.filter((p) => {
        if (p.type === "tool") return true;
        if (p.type === "text" && p.text) return true;
        if (p.type === "reasoning" && p.reasoning) return true;
        if (p.type === "file_change") return true;
        // #1307: file parts ride the Custom valve (kind "file") — keep
        // them so the omission notice is user-visible instead of a
        // silent gap.
        if (p.type === "custom" && p.custom?.kind === "file") return true;
        return false;
      }).map((p) => {
        if (p.type === "tool" && p.tool) {
          const toolName = p.tool.name ?? "";
          return {
            type: "tool_use" as const,
            id: p.id,
            text: toolName,
            toolCallId: p.tool.callId,
            toolState: p.tool.state?.status ?? "",
            input: p.tool.input,
            toolOutput: typeof p.tool.output === "string" ? p.tool.output : undefined,
            toolError: p.tool.state?.error || undefined,
            toolStartedAt: p.tool.state?.startedAt,
          };
        }
        if (p.type === "reasoning") {
          return { type: "reasoning", text: p.reasoning ?? "" };
        }
        if (p.type === "custom" && p.custom?.kind === "file") {
          return { type: "file_notice", id: p.id, text: fileNoticeText(p.custom.data) ?? "" };
        }
        return p;
      });
      // B2 (contract §2.9): a zero-part assistant turn NEVER renders as
      // a normal completion (the 2026-12-13 IC-1 class at the render
      // seam). The turn is kept — with its envelope verbatim when the
      // backend marked it (the abort marker is never overwritten), else
      // with the canonical zero-part marker mirroring the classifier.
      const zeroPart = m.type === "assistant" && rawParts.length === 0;
      if (parts.length === 0 && !envelope && !zeroPart) {
        return null;
      }
      return {
        id: m.id,
        role: m.type as "user" | "assistant",
        parts,
        ...(envelope || zeroPart ? { error: envelope ?? { code: EMPTY_COMPLETION_CODE, message: ZERO_PART_TURN_REASON } } : {}),
        createdAt: m.createdAt || undefined,
        modelID: m.model?.id ?? undefined,
      };
    })
    .filter((m): m is Message => m !== null);
}

export interface HistoryPage {
  messages: Message[];
  nextCursor?: string;
}

const PAGE_LIMIT = 50;

export const messagesApi = {
  getHistory: async (workspaceId: string, sessionId: string): Promise<Message[]> => {
    const raw = await api.get<ContractMessage[]>(
      `/workspaces/${workspaceId}/sessions/${sessionId}/message`,
    );
    return transformHistory(raw);
  },
  getHistoryPage: async (
    workspaceId: string,
    sessionId: string,
    opts?: { before?: string },
  ): Promise<HistoryPage> => {
    const params = new URLSearchParams();
    params.set("limit", String(PAGE_LIMIT));
    if (opts?.before) params.set("before", opts.before);
    const { data, headers } = await getRaw<ContractMessage[]>(
      `/workspaces/${workspaceId}/sessions/${sessionId}/message?${params.toString()}`,
    );
    return {
      messages: transformHistory(data),
      nextCursor: headers.get("X-Next-Cursor") ?? undefined,
    };
  },
  sendAsync: (workspaceId: string, sessionId: string, req: SendMessageRequest) =>
    api.post<void>(`/workspaces/${workspaceId}/sessions/${sessionId}/prompt`, req),
  queueMessage: (workspaceId: string, sessionId: string, text: string, files?: string[], clientMessageID?: string) =>
    api.post<{ messageID: string }>(`/workspaces/${workspaceId}/sessions/${sessionId}/queue`, {
      text,
      ...(files && files.length > 0 ? { files } : {}),
      ...(clientMessageID ? { clientMessageID } : {}),
    }),
  getQueue: async (workspaceId: string, sessionId: string) => {
    const res = await api.get<{ messages: Array<{
      id: string; text: string; session_id: string; workspace_id: string; enqueued_at: string; retry_count: number;
      status?: string; attempts?: number; lastError?: string; clientMessageID?: string;
      // #1019 D: a pending entry whose session lock is held by a
      // delivering worker — queued behind the running turn.
      blockedByInFlight?: boolean; inFlightForMs?: number;
      // #2761: stall visibility — all optional, omitted when unknown.
      // blockedSince/turnStartedAt/nextAttemptAt are RFC3339.
      blockedSince?: string; turnStartedAt?: string; blockedReason?: string;
      transientFails?: number; blockedPasses?: number;
      maxAttempts?: number; maxTransientFailures?: number;
      nextAttemptAt?: string;
      // Hit the delivery cap: status "error", lastError "dead-letter: …".
      deadLetter?: boolean;
    }> }>(`/workspaces/${workspaceId}/sessions/${sessionId}/queue`);
    return res;
  },
  deleteQueueMessage: (workspaceId: string, sessionId: string, messageId: string) =>
    api.delete<void>(`/workspaces/${workspaceId}/sessions/${sessionId}/queue/${messageId}`),
  // D3 (#907): re-arm a terminal-error outbox entry server-side (resets
  // attempts, clears nextAttemptAt) — preferred over client-side
  // re-enqueue, which loses the entry's history and dedupe identity.
  retryQueueMessage: (workspaceId: string, sessionId: string, messageId: string) =>
    api.post<void>(`/workspaces/${workspaceId}/sessions/${sessionId}/queue/${messageId}/retry`),
};
