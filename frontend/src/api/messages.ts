import { api, getRaw } from "./client";
import { fileNoticeText } from "./fileNotices";
import type { Message, SendMessageRequest } from "./types";

// ContractMessage is the wire shape from the API's GetHistory endpoint
// when the Adapter is wired (US-65.4). Mirrors pkg/session.Message.
interface ContractMessage {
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
  // code "provider_error" | "aborted" + the verbatim reason.
  error?: { code?: string; message?: string } | null;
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

export function transformHistory(raw: ContractMessage[]): Message[] {
  return raw
    .filter((m) => m.type === "user" || m.type === "assistant" || m.type === "compaction")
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
        ...(envelope || zeroPart ? { error: envelope ?? { code: "provider_error", message: ZERO_PART_TURN_REASON } } : {}),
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
