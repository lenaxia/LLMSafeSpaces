import { api, getRaw } from "./client";
import { fileNoticeText } from "./fileNotices";
import { sessionErrorText } from "../lib/sessionErrorText";
import type { Message, MessagePart, SendMessageRequest } from "./types";

// ContractMessage is the wire shape from the API's GetHistory endpoint
// when the Adapter is wired (US-65.4). Mirrors pkg/session.Message.
// Exported: the #2385 keep-list contract tests type their fixtures
// against the wire shape.
export interface ContractMessage {
  id: string;
  type: string;
  createdAt?: string;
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
  // #2385: the message-level turn failure (pkg/session.Message.Error —
  // contract_gen.go marshals it as `error` by design; the part union is
  // capped at 5 forever, design 0049 §4.1 rule 1, so errors ride THIS
  // field, never a part). It was typed out of existence here before:
  // an assistant message whose only payload is an error has EMPTY parts
  // BY DESIGN (the turn failed before anything rendered), and the
  // parts-length filter then dropped the whole message — the transcript
  // stopped at its last tool call and every 429 became a silent gap
  // (the 2026-12-16 incident: 8 provider_error messages + 2
  // model_switch, zero rendered).
  error?: { code?: string; message?: string };
  // model_switch endpoints (contract ModelRef) — the divider text's
  // two models. They ride dedicated message fields, not parts.
  fromModel?: { id?: string; provider?: string };
  toModel?: { id?: string; provider?: string };
  // Documented-drop message shapes (shell/agent_switch/compaction/system)
  // — typed so fixtures against the full wire shape stay honest.
  text?: string;
  command?: string;
  exitCode?: number;
  fromAgent?: string;
  toAgent?: string;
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
//   ASSISTANT    survives with displayable parts OR an error — the #2385
//                fix point: empty parts BECAUSE the turn failed are kept
//                and synthesized into the error bubble part
//   MODEL_SWITCH survives as a system divider (role "system" +
//                systemText) — model changes are attributable in the
//                transcript, never silently swallowed
//   SHELL        dropped today — the frontend has no shell-entry
//                surface (documented drop, not an accident)
//   AGENT_SWITCH dropped today — the frontend has no agent-switch
//                surface (documented drop, not an accident)
//   COMPACTION   dropped today — compaction surfaces via the session's
//                context banner, not the transcript
//   SYSTEM       dropped today — contract system notes have no frontend
//                surface yet
//
// messages.2385.test.ts walks the generated ABI enum against this
// table and the transform's actual fates: a message type added to the
// contract without a disposition here (and a fate in the switch below)
// reddens the contract test.

// The synthesizer: ONE error shape at the transcript surface — the same
// sessionErrorText mapping the live SSE surface (ChatPage's
// sessionErrors, contract ERROR events) renders. Live and history are
// two views of one failure and must agree on whether and why a turn
// died; the shared mapping makes drift impossible (#2385 fix point 5).
function errorBubblePart(error: NonNullable<ContractMessage["error"]>): MessagePart {
  return {
    type: "error",
    text: `⚠️ ${sessionErrorText(error.code ?? "", error.message ?? "")}`,
  };
}

// model_switch → the system divider. The models ride the contract's
// dedicated message fields (fromModel/toModel), not parts; a missing
// endpoint is rendered as unknown rather than invented.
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

export function transformHistory(raw: ContractMessage[]): Message[] {
  return raw
    .map((m): Message | null => {
      // The keep-list (see the contract block above): model_switch is
      // the divider; user/assistant map their parts; everything else is
      // a documented drop.
      if (m.type === "model_switch") {
        return modelSwitchDivider(m);
      }
      if (m.type === "user" || m.type === "assistant") {
        const parts: MessagePart[] = (m.parts ?? []).filter((p) => {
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
        // #2385, the TOTAL rule: a surviving message carrying an error
        // ALWAYS gets the bubble, appended AFTER its real parts — the
        // empty-parts dead turn (the 429 shape) becomes the bubble and
        // nothing else; the partial-stream death shape keeps its content
        // AND its failure marker. The contract only emits message-level
        // errors on assistant messages, but the rule is total on purpose:
        // an error that survived the transform can never render as a
        // silent gap.
        if (m.error) parts.push(errorBubblePart(m.error));
        return {
          id: m.id,
          role: m.type,
          parts,
          createdAt: m.createdAt || undefined,
          modelID: m.model?.id ?? undefined,
          error: m.error,
        };
      }
      return null; // shell, agent_switch, compaction, system — documented drops
    })
    .filter((m): m is Message =>
      m !== null && (m.role === "system" || m.parts.length > 0),
    );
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
