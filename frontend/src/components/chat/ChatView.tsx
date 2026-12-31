import type { Message, MessagePart } from "../../api/types";
import type { ModelInfo } from "../../api/workspaces";
import { MessageList } from "./MessageList";
import { Composer } from "./Composer";
import { ReadOnlyBanner } from "./ReadOnlyBanner";
import { StreamingIndicator } from "./StreamingIndicator";
import { MessageBubble } from "./MessageBubble";
import { QueueSection } from "./QueueSection";
import { useIsMobile } from "../../hooks/useMediaQuery";
import type { QueuedMessage } from "../../hooks/useMessageQueue";
import type { PendingAttachment } from "../../hooks/useComposerAttachments";

interface StreamingPart {
  type: "thinking" | "text" | "tool" | "file_notice";
  text: string;
  toolState?: string;
  toolError?: string;
  toolStartedAt?: string;
  toolCallID?: string;
  toolInput?: unknown;
  toolOutput?: string;
  /**
   * The opencode messageID this part belongs to. Opencode partitions an
   * assistant turn into multiple messages (each terminated by a tool call);
   * to match how the transcript renders after history refresh, the streaming
   * view must render one bubble per messageID. Parts without a messageID
   * (older code paths, tests) collapse into a single default bubble.
   */
  messageID?: string;
}

interface Props {
  messages: Message[];
  streaming: boolean;
  streamParts: StreamingPart[];
  disabled: boolean;
  onSend: (text: string, files: string[]) => void;
  onAbort: () => void;
  /** #2761: stop-only action for the queue's stuck-turn banner — stops
   * the wedged turn WITHOUT clearing the queue (onAbort also clears it). */
  onStopStuckTurn?: () => void;
  /** Active session id — threaded to Composer for /compact and /rename. */
  sessionId?: string;
  /** New-session action — threaded to Composer for /new. */
  onNewSession?: () => void;
  prompts?: React.ReactNode;
  onLoadEarlier?: () => void;
  hasOlderMessages?: boolean;
  loadingOlder?: boolean;
  queuedMessages?: QueuedMessage[];
  onQueueRetry?: (id: string) => void;
  onQueueDismiss?: (id: string) => void;
  models?: ModelInfo[];
  lastSeenAt?: string;
  /**
   * Newest-first list of the user's previous message texts in this
   * session, passed through to Composer for Up/Arrow history navigation.
   * See Composer.userMessageHistory.
   */
  userMessageHistory?: string[];
  /**
   * When true, the chat is read-only: the composer and message queue are
   * hidden and a view-only banner is rendered in their place. Used for
   * subagent/subtask sessions, which are driven by their parent session and
   * must not be chatted with directly (helps enforce max session limits).
   */
  viewOnly?: boolean;
  viewOnlyMessage?: string;
  /** Workspace scope for the composer drawer selectors and attachments. */
  workspaceId?: string;
  orgId?: string;
  /** Workspace-scoped pending attachment chips (Epic 68 D12/D17). */
  attachments?: PendingAttachment[];
  capViolation?: boolean;
  onAddFiles?: (files: File[]) => void;
  onRemoveAttachment?: (id: string) => void;
  onRetryAttachment?: (id: string) => void;
  onDismissCapViolation?: () => void;
}

const DEFAULT_STREAM_BUBBLE_KEY = "__stream_default__";

function partitionStreamPartsByMessage(streamParts: StreamingPart[]): Array<{ key: string; parts: MessagePart[] }> {
  const order: string[] = [];
  const groups = new Map<string, MessagePart[]>();
  for (const p of streamParts) {
    const key = p.messageID ?? DEFAULT_STREAM_BUBBLE_KEY;
    if (!groups.has(key)) {
      groups.set(key, []);
      order.push(key);
    }
    groups.get(key)!.push({
      type: p.type === "tool" ? ("tool_use" as const) : p.type,
      text: p.text,
      ...(p.toolState ? { toolState: p.toolState } : {}),
      ...(p.toolError ? { toolError: p.toolError } : {}),
      ...(p.toolStartedAt ? { toolStartedAt: p.toolStartedAt } : {}),
      ...(p.toolInput != null ? { input: p.toolInput } : {}),
      ...(p.toolOutput ? { toolOutput: p.toolOutput } : {}),
    });
  }
  return order.map((key) => ({ key, parts: groups.get(key)! }));
}

export function ChatView({ messages, streaming, streamParts, disabled, onSend, onAbort, onStopStuckTurn, sessionId, onNewSession, prompts, onLoadEarlier, hasOlderMessages, loadingOlder, queuedMessages = [], onQueueRetry, onQueueDismiss, models, lastSeenAt, userMessageHistory, viewOnly = false, viewOnlyMessage, workspaceId, orgId, attachments, capViolation, onAddFiles, onRemoveAttachment, onRetryAttachment, onDismissCapViolation }: Props) {
  const isMobile = useIsMobile();
  const streamedBubbles = partitionStreamPartsByMessage(streamParts);
  const hasStreamedContent = streamedBubbles.length > 0;

  return (
    <div className="flex h-full flex-col">
      <div className="flex flex-1 flex-col overflow-hidden">
        <MessageList
          messages={messages}
          streaming={streaming}
          models={models}
          streamingBubble={
            streaming && hasStreamedContent ? (
              <>
                {streamedBubbles.map((b) => (
                  <MessageBubble
                    key={b.key}
                    message={{ id: `streaming-${b.key}`, role: "assistant", parts: b.parts }}
                    isStreaming
                  />
                ))}
              </>
            ) : undefined
          }
          trailingPrompts={prompts}
          onLoadEarlier={onLoadEarlier}
          hasOlderMessages={hasOlderMessages}
          loadingOlder={loadingOlder}
          lastSeenAt={lastSeenAt}
        />
        {streaming && <StreamingIndicator />}
      </div>

      {viewOnly ? (
        <ReadOnlyBanner message={viewOnlyMessage} />
      ) : (
        <>
          {onQueueRetry && onQueueDismiss && (
            <QueueSection
              messages={queuedMessages}
              onRetry={onQueueRetry}
              onDismiss={onQueueDismiss}
              isMobile={isMobile}
              onStop={onStopStuckTurn}
            />
          )}

          <Composer
            sessionId={sessionId}
            onNewSession={onNewSession}
            onSend={onSend}
            onAbort={onAbort}
            disabled={disabled}
            streaming={streaming}
            userMessageHistory={userMessageHistory}
            workspaceId={workspaceId}
            orgId={orgId}
            attachments={attachments}
            capViolation={capViolation}
            onAddFiles={onAddFiles}
            onRemoveAttachment={onRemoveAttachment}
            onRetryAttachment={onRetryAttachment}
            onDismissCapViolation={onDismissCapViolation}
          />
        </>
      )}
    </div>
  );
}
