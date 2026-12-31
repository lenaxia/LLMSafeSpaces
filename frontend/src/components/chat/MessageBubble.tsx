import { useCallback, useEffect, useRef, useState } from "react";
import { turnOutcome } from "../../lib/turnOutcome";
import type { Message, MessagePart } from "../../api/types";
import { cn } from "../../lib/utils";
import { MessagePart as MessagePartComponent } from "./MessagePart";
import { Copy, Check } from "lucide-react";
import { useNow } from "../../hooks/useNow";
import { stripMessageEnvelope } from "../../lib/agentMessage";

interface Props {
  message: Message;
  isStreaming?: boolean;
  modelName?: string;
}

// The copy-text cap for one tool-input section: the input rides the
// copy line, but a file-only payload discipline can make it huge — cap
// it with an explicit truncation marker (never drop it silently).
const TOOL_INPUT_COPY_CAP = 1500;

/**
 * toolInputText renders the Input section body for a tool part's copy
 * text (issue #730 class guard, owner directive 2026-12-13): a tool
 * part carrying input must never copy as the silent
 * "[Tool: X] Output: …" line. File-write content copies as the content
 * itself (the deliverable: a write shows the file content); every
 * other shape copies as compact JSON; a present input whose summary
 * comes out empty yields the explicit [unrendered] marker — loud,
 * never silent.
 */
export function toolInputText(input: unknown): string {
  if (input === undefined || input === null) return "";
  let body: string;
  if (typeof input === "object") {
    const obj = input as Record<string, unknown>;
    const content = obj["content"];
    const isFileWrite = typeof content === "string" &&
      ("filePath" in obj || "path" in obj || "file_path" in obj);
    if (isFileWrite) {
      body = content;
    } else {
      body = JSON.stringify(input);
    }
  } else {
    body = String(input);
  }
  if (body === "") return "[unrendered]";
  if (body.length > TOOL_INPUT_COPY_CAP) {
    return body.slice(0, TOOL_INPUT_COPY_CAP) + `…[truncated ${body.length - TOOL_INPUT_COPY_CAP} chars]`;
  }
  return body;
}

export function extractMessageText(parts: MessagePart[]): string {
  return parts
    .map((part) => {
      // The leading origin envelope (tsk-outland-yoke-covers) is platform
      // metadata, never copied prose.
      if (part.type === "text" && part.text) return stripMessageEnvelope(part.text);
      if ((part.type === "thinking" || part.type === "reasoning") && part.text) return `[Thinking]\n${part.text}`;
      if ((part.type === "tool_use" || part.type === "tool_call") && part.text) {
        const error = part.toolError ? `\nError: ${part.toolError}` : "";
        // The input rides the copy line (issue #730 class guard): a
        // write's file content, a command, the JSON args — anything
        // the part carries. Inputless parts keep the bare line.
        const inputBody = toolInputText(part.input);
        const input = inputBody ? `\nInput: ${inputBody}` : "";
        const output = part.toolOutput ? `\nOutput: ${part.toolOutput}` : "";
        return `[Tool: ${part.text}]${error}${input}${output}`;
      }
      if (part.type === "error" && part.text) return part.text;
      if (part.type === "compaction") {
        // The typed compaction record rides the copy text too — a
        // silent loss in the copy line is the #730 class's shape.
        return part.text ? `[Compaction]\n${part.text}` : "[Compaction]";
      }
      return "";
    })
    .filter(Boolean)
    .join("\n\n");
}

function formatTimestamp(iso: string, now: number): string {
  const date = new Date(iso);
  const diffMs = now - date.getTime();
  const diffMinutes = Math.floor(diffMs / 60000);

  if (diffMinutes < 1) return "just now";
  if (diffMinutes < 60) return `${diffMinutes}m ago`;

  const nowDate = new Date(now);
  const isToday =
    date.getDate() === nowDate.getDate() &&
    date.getMonth() === nowDate.getMonth() &&
    date.getFullYear() === nowDate.getFullYear();

  const timeStr = date.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  if (isToday) return timeStr;

  return date.toLocaleDateString(undefined, { month: "short", day: "numeric" }) + ", " + timeStr;
}

// TurnFailureMarker (contract §2.9 B2 — typed-failure fidelity's L4
// render arm): a failed turn renders the failure marker + the VERBATIM
// reason — a zero-part turn never renders as a normal completion, and
// ErrCodeAborted renders as ABORTED, never overwritten into a provider
// failure (the marker's label keys on the envelope's code, not on the
// turn's shape). The reason rides the envelope verbatim (the gateway's
// own words are the diagnosis — the 2026-12-13 incident: `429 No
// deployments` visible only in sidecar logs while four empty turns
// rendered clean).
//
// Design 0081 §3B: the label and the recovery hint come from the ONE
// outcome table (lib/turnOutcome.ts, pinned to the Go vocabulary's shared
// fixture) — each outcome reads as what happened, with the action that
// recovers it.
export function turnFailureLabel(code: string): string {
  return turnOutcome(code).label;
}

function TurnFailureMarker({ error }: { error: { code: string; message: string } }) {
  const outcome = turnOutcome(error.code);
  return (
    <div
      data-testid="turn-failure"
      data-outcome={error.code}
      className="my-1.5 rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2"
    >
      <p className="text-sm font-medium text-destructive">{outcome.label}</p>
      {error.message && (
        <p className="mt-1 text-xs text-destructive/90 whitespace-pre-wrap break-words">{error.message}</p>
      )}
      {outcome.hint && (
        <p data-testid="turn-failure-hint" className="mt-1 text-xs text-muted-foreground">{outcome.hint}</p>
      )}
    </div>
  );
}

export function MessageBubble({ message, isStreaming, modelName }: Props) {
  const isUser = message.role === "user";
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout>>(undefined);
  const now = useNow();

  const handleCopy = useCallback(async () => {
    const text = extractMessageText(message.parts);
    try {
      await navigator.clipboard.writeText(text);
      clearTimeout(timerRef.current);
      setCopied(true);
      timerRef.current = setTimeout(() => setCopied(false), 2000);
    } catch {
      // clipboard write failed — stay in idle state
    }
  }, [message.parts]);

  useEffect(() => () => clearTimeout(timerRef.current), []);

  const showTimestamp = !!message.createdAt;
  const showModel = !isUser && !!modelName;

  const CopyIcon = copied ? Check : Copy;
  const copyLabel = copied ? "Copied" : "Copy message";

  return (
    <div className={cn("flex w-full group", isUser ? "justify-end" : "justify-start")}>
      <div
        className={cn(
          "max-w-[90%] sm:max-w-[80%] rounded-lg px-4 py-2.5 min-w-0 overflow-hidden break-words",
          isUser
            ? "bg-primary text-primary-foreground dark:bg-slate-600 dark:text-slate-100 dark:border dark:border-slate-500"
            : "bg-muted text-foreground",
        )}
      >
        {message.parts.map((part, i) => (
          <MessagePartComponent key={i} part={part} isUser={isUser} isStreaming={isStreaming} createdAt={message.createdAt} />
        ))}

        {/* B2 (§2.9): the turn-failure envelope renders AFTER the parts —
            partial content renders WITH the marker (the partial-stream
            death shape keeps both), and a zero-part turn renders ONLY
            the marker (never a clean empty completion). */}
        {!isUser && message.error && <TurnFailureMarker error={message.error} />}

        <div className={cn(
          "flex items-center justify-between gap-2",
          (showTimestamp || showModel) && "mt-1.5 -mb-0.5",
        )}>
          <span
            className={cn(
              "text-xs leading-none truncate",
              // #1716: /70 dilution measured 2.58:1 on the muted assistant
              // bubble — below the 4.5:1 AA bar. Full-strength muted-
              // foreground measures 4.88:1 (post-palette-fix). The user
              // side keeps its /70 — primary-foreground/70 over bg-primary
              // still measures 8.8:1.
              isUser ? "text-primary-foreground/70 dark:text-slate-100/80" : "text-muted-foreground",
            )}
          >
            {showTimestamp && (
              <span data-testid="message-timestamp">{formatTimestamp(message.createdAt!, now)}</span>
            )}
            {showTimestamp && showModel && " · "}
            {showModel && (
              <span data-testid="message-model">{modelName}</span>
            )}
          </span>

          <button
            type="button"
            onClick={handleCopy}
            aria-label={copyLabel}
            className={cn(
              "shrink-0 rounded p-0.5 transition-all",
              "opacity-40 group-hover:opacity-100 focus:opacity-100",
              "hover:scale-110 active:scale-95",
              copied
                ? "text-green-500"
                : isUser
                  ? "text-primary-foreground/70 hover:text-primary-foreground dark:text-slate-100/80 dark:hover:text-slate-100"
                  : "text-muted-foreground/70 hover:text-muted-foreground",
            )}
          >
            <CopyIcon className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>
    </div>
  );
}
