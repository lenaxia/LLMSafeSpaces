import { lazy, Suspense, useCallback, useEffect, useRef, useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import rehypeSanitize from "rehype-sanitize";
import { Brain, Check, Copy, Wrench, Server, ExternalLink, AlertCircle, History } from "lucide-react";
import { cn } from "../../lib/utils";
import { useUserSetting } from "../../hooks/useUserSettings";
import { useNow } from "../../hooks/useNow";
import { getEnv } from "../../env";
import { useTheme } from "../../providers/ThemeProvider";
import { highlight } from "../../lib/shiki";
import { parseAttachments } from "../../lib/attachments";
import { parseAgentMessage, parseMessageEnvelope } from "../../lib/agentMessage";
import { AttachmentChips } from "./AttachmentChips";
import { AgentOriginBadge } from "./AgentOriginBadge";
import { MessageOriginBadge } from "./MessageOriginBadge";
import { MermaidDiagram } from "./MermaidDiagram";
import { LazyDetails } from "../ui/LazyDetails";
import type { MessagePart as MessagePartType } from "../../api/types";

const ReactDiffViewer = lazy(() => import("react-diff-viewer-continued"));

function MarkdownLink({ href, children, node: _node, ...props }: React.AnchorHTMLAttributes<HTMLAnchorElement> & { node?: unknown }) {
  return (
    <a {...props} href={href} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  );
}

/**
 * If the text ends with an unclosed CommonMark fenced code block, append
 * the appropriate closing fence. Used during streaming to prevent an
 * in-progress code block from swallowing the rest of the message.
 *
 * Handles:
 *   - 3+ backtick fences (```python, ````go, etc.)
 *   - 3+ tilde fences (~~~, ~~~~)
 *   - Language info strings on opening fence
 *   - 0-3 leading spaces (CommonMark §4.5 indented fences)
 *   - CRLF/CR line endings (normalized to LF)
 *
 * Known limitation: fences inside blockquotes (> ```) are not detected.
 * LLMs rarely produce these; handling them would require a full parser.
 */
export function closeOpenFence(text: string): string {
  const fenceLine = /^([ ]{0,3})(`{3,}|~{3,})[^`~]*$/m;

  let openChar: string | null = null;
  let openLen = 0;
  let openIndent = "";

  const normalized = text.replace(/\r\n?/g, "\n");
  for (const line of normalized.split("\n")) {
    const match = fenceLine.exec(line);
    if (!match) continue;

    const fenceStr = match[2];
    if (!fenceStr) continue;
    const indent = match[1] ?? "";
    const char = fenceStr.charAt(0);
    const len = fenceStr.length;

    if (openChar === null) {
      openChar = char;
      openLen = len;
      openIndent = indent;
    } else if (char === openChar && len >= openLen) {
      openChar = null;
      openLen = 0;
      openIndent = "";
    }
  }

  if (openChar !== null) {
    return normalized + "\n" + openIndent + openChar.repeat(openLen);
  }

  return normalized;
}

interface CodeBlockProps {
  code: string;
  lang: string | null;
  wordWrap: boolean;
  isStreaming: boolean;
}

function CodeBlock({ code, lang, wordWrap, isStreaming }: CodeBlockProps) {
  const [highlightedHtml, setHighlightedHtml] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<ReturnType<typeof setTimeout>>(undefined);

  useEffect(() => {
    // Do not highlight during streaming. The code content changes on every
    // token, which would cause a highlight() call per token and a visible
    // plain→highlighted flash on every update.
    // Wait until streaming is complete before calling highlight().
    if (isStreaming || !lang) return;

    let cancelled = false;
    highlight(code, lang)
      .then((html) => {
        if (!cancelled) setHighlightedHtml(html);
      })
      .catch(() => {
        if (!cancelled) setHighlightedHtml(null);
      });
    return () => {
      cancelled = true;
    };
  }, [code, lang, isStreaming]);

  // Reset highlighted state if streaming restarts (defensive — streaming
  // never restarts on an existing message part in current architecture).
  useEffect(() => {
    if (isStreaming) {
      setHighlightedHtml(null);
    }
  }, [isStreaming]);

  useEffect(() => () => clearTimeout(timerRef.current), []);

  const handleCopy = useCallback(async () => {
    try {
      await navigator.clipboard.writeText(code);
      clearTimeout(timerRef.current);
      setCopied(true);
      timerRef.current = setTimeout(() => setCopied(false), 2000);
    } catch {
      // clipboard write failed — stay in idle state
    }
  }, [code]);

  const CopyIcon = copied ? Check : Copy;
  const copyLabel = copied ? "Copied" : "Copy code";

  return (
    // not-prose: opt out of Tailwind Typography's pre/code rules so they
    // don't double-pad or conflict with shiki's inline background styles.
    <div className="not-prose my-4 rounded-md overflow-hidden border border-border">
      {lang !== null && (
        <div className="flex items-center justify-between px-3 py-1.5 bg-muted/60 border-b border-border">
          <span className="text-xs font-mono text-muted-foreground">{lang}</span>
          <button
            type="button"
            onClick={handleCopy}
            aria-label={copyLabel}
            className={cn(
              "rounded p-0.5 transition-all text-muted-foreground/70",
              "hover:text-muted-foreground hover:scale-110 active:scale-95",
              copied && "text-green-500",
            )}
          >
            <CopyIcon className="h-3.5 w-3.5" />
          </button>
        </div>
      )}

      {highlightedHtml ? (
        // shiki output is safe: contains only <pre><code><span style="..."> elements.
        // No href, src, event handlers, or <script> tags are possible in shiki's
        // output format. dangerouslySetInnerHTML is appropriate here.
        <div
          className={cn(
            "overflow-x-auto touch-manipulation text-sm [&_pre]:p-4 [&_pre]:m-0",
            wordWrap && "[&_pre]:whitespace-pre-wrap [&_pre]:break-words",
          )}
          dangerouslySetInnerHTML={{ __html: highlightedHtml }}
        />
      ) : (
        <pre
          className={cn(
            "overflow-x-auto touch-manipulation p-4 text-sm font-mono",
            wordWrap && "whitespace-pre-wrap break-words",
          )}
        >
          <code>{code}</code>
        </pre>
      )}
    </div>
  );
}

function ToolInput({ input }: { input: unknown }) {
  if (!input || typeof input !== "object") {
    return <pre className="text-xs text-muted-foreground font-mono">{String(input)}</pre>;
  }
  const obj = input as Record<string, unknown>;
  if ("command" in obj && typeof obj.command === "string") {
    return <code className="block text-xs font-mono text-muted-foreground bg-muted/50 rounded px-2 py-1 whitespace-pre-wrap">$ {obj.command}</code>;
  }
  if ("url" in obj && typeof obj.url === "string") {
    return <code className="block text-xs font-mono text-muted-foreground truncate">{obj.url}</code>;
  }
  if ("path" in obj && typeof obj.path === "string" && Object.keys(obj).length <= 2) {
    return <code className="block text-xs font-mono text-muted-foreground truncate">{obj.path}</code>;
  }
  return <pre className="text-xs text-muted-foreground font-mono whitespace-pre-wrap max-h-20 overflow-y-auto">{JSON.stringify(input, null, 2)}</pre>;
}

/**
 * DevPreviewOutput renders dev_preview_url tool output as an action button
 * plus its explanation. The tool emits a stable first line
 * `LSP_DEV_PREVIEW_V1 port=<n> origin=<domain|mode=path>` — namespaced,
 * versioned, and key=value structured so organic tool output that merely
 * mentions "dev preview" can never collide with it. The markdown link on
 * line 2 carries the URL (bootstrap on per-workspace-origin deployments,
 * the tunnel path otherwise). Output without the exact marker renders
 * unchanged via the plain path below.
 */
/**
 * DevPreviewToolCard: the non-collapsed wrapper for dev_preview_url output.
 * Status icon + tool name header (consistent with other tool renderings)
 * with the action button immediately visible — no expansion required.
 */
function DevPreviewToolCard({ name, state, output }: { name: string; state?: string; output: string }) {
  return (
    <div className="my-1.5 rounded-md border border-blue-500/20 bg-blue-500/5 px-3 py-2">
      <div className="flex items-center gap-2 text-xs font-medium text-blue-600 dark:text-blue-400">
        <Wrench className="h-3.5 w-3.5 flex-shrink-0" />
        <span className="truncate">{state === "error" ? "✗" : state === "running" ? "⟳" : "✓"} {name}</span>
      </div>
      <DevPreviewOutput output={output} />
    </div>
  );
}

function DevPreviewOutput({ output }: { output: string }) {
  const lines = output.split("\n");
  const marker = /^LSP_DEV_PREVIEW_V1 port=(\d+)(?: origin=(\S+)| mode=path)?$/.exec((lines[0] ?? "").trim());
  if (!marker) {
    return (
      <pre className="overflow-x-auto touch-manipulation text-xs text-muted-foreground whitespace-pre-wrap font-mono px-3 py-1">
        {output}
      </pre>
    );
  }
  const port = marker[1];
  const origin = marker[2]; // origin domain; undefined in path-based mode
  const link = /^\[([^\]]+)\]\(([^)]+)\)$/.exec((lines[1] ?? "").trim());
  let href = link?.[2];
  if (link && href && !/^[a-z][a-z0-9+.-]*:/i.test(href)) {
    // Relative link (workspace pods may emit /api/v1/... when the pod env
    // lacks the absolute API URL): resolve against the app's API base —
    // NOT the frontend origin, which is a different host in split
    // deployments (chat.safespaces.dev vs api.safespaces.dev).
    const { apiBaseUrl } = getEnv();
    const apiOrigin = apiBaseUrl.replace(/\/api\/v1\/?$/, "");
    href = apiOrigin + (href.startsWith("/") ? href : "/" + href);
  }
  const explanation = lines.slice(link ? 2 : 1).join("\n").trim();
  return (
    <div className="px-3 py-2 space-y-2">
      {link && href ? (
        <a
          href={href}
          target="_blank"
          rel="noopener noreferrer"
          data-testid="dev-preview-button"
          className="inline-flex items-center gap-2 rounded-lg bg-sky-600 px-4 py-2 text-sm font-semibold text-white shadow-sm hover:bg-sky-500 transition-colors"
        >
          <ExternalLink className="h-4 w-4" />
          Open dev preview :{port}
        </a>
      ) : (
        <pre className="overflow-x-auto text-xs text-muted-foreground whitespace-pre-wrap font-mono">{output}</pre>
      )}
      <p className="text-xs text-muted-foreground leading-relaxed">
        {explanation}
        {origin && (
          <>{" "}Served from <code className="rounded bg-muted px-1 py-0.5">:{port}-{"<workspace>"}-preview.{origin}</code>.</>
        )}
      </p>
    </div>
  );
}

function ToolDetails({ borderColor, textColor, statusIcon, toolName, filePath, badge, children }: {
  borderColor: string; textColor: string; statusIcon: string; toolName: string; filePath: string; badge?: React.ReactNode; children: React.ReactNode;
}) {
  return (
    <LazyDetails
      className={cn("my-1.5 rounded-md border", borderColor)}
      contentClassName="border-t border-inherit py-1 space-y-1 min-w-0 overflow-hidden"
      summary={
        <summary className={cn("flex cursor-pointer items-center gap-2 px-3 py-2 text-xs font-medium overflow-hidden", textColor)}>
          <Wrench className="h-3.5 w-3.5 flex-shrink-0" />
          <span className="truncate">{statusIcon} {toolName || "tool"}{filePath ? ` — ${filePath}` : ""}</span>
          {badge}
        </summary>
      }
    >
      {children}
    </LazyDetails>
  );
}

// Owner report 2026-11-12: a failed tool call rendered as a bare ✗ +
// invocation parameters — the WHY never showed. The runtime sends
// ToolState.error on both wires (SSE + history); the block below always
// renders the most specific message available, OUTSIDE any collapsed
// pane (the 1eee7f28 precedent: content behind the collapsed LazyDetails
// effectively does not exist).
const TOOL_ERROR_INLINE_MAX_LINES = 10;
// How many leading lines of a long error show inline above the toggle.
const TOOL_ERROR_HEAD_LINES = 3;

export interface ToolErrorDisplay {
  /** The most specific human-readable message available. */
  message: string;
  /** The full raw payload when it differs from the message, else undefined. */
  raw: string | undefined;
}

const EMPTY_TOOL_ERROR: ToolErrorDisplay = { message: "", raw: undefined };

/**
 * extractToolError picks the most specific message available, in order:
 *   1. the runtime's ToolState.error (plumbed as part.toolError),
 *   2. a JSON body's `error` field — a string, an object's `message`,
 *      or the stringified object,
 *   3. the payload's own plain text.
 * `raw` carries the untouched output payload whenever it holds anything
 * beyond the extracted message (for the expand control).
 */
// questionsInputOf recognizes the ask payload in a tool part's input —
// the #2469 question-render shape's discriminator. All three observed
// shapes count: the bare array [{question, header?, options?}], the
// wrapper {questions: [...]}, and the single bare question object
// {question, header?, options?}. A payload missing a question text is
// NOT the ask shape (null — the generic tool rendering stands; never a
// misrendered guess).
function questionsInputOf(input: unknown): Array<{ header?: string; question: string; options: string[] }> | null {
  if (!input || typeof input !== "object") return null;
  const raw: unknown = Array.isArray(input)
    ? input
    : Array.isArray((input as Record<string, unknown>).questions)
      ? (input as Record<string, unknown>).questions
      : typeof (input as Record<string, unknown>).question === "string"
        ? [input]
        : null;
  if (!Array.isArray(raw) || raw.length === 0) return null;
  const out: Array<{ header?: string; question: string; options: string[] }> = [];
  for (const q of raw) {
    if (!q || typeof q !== "object") return null;
    const qq = q as Record<string, unknown>;
    const question = typeof qq.question === "string" ? qq.question : "";
    if (!question) return null;
    const options = Array.isArray(qq.options) ? qq.options.filter((o): o is string => typeof o === "string") : [];
    const header = typeof qq.header === "string" && qq.header ? qq.header : undefined;
    out.push({ header, question, options });
  }
  return out;
}

export function extractToolError(toolError: string | undefined, toolOutput: string | undefined): ToolErrorDisplay {
  const stateError = toolError?.trim();
  const raw = toolOutput && toolOutput.trim() ? toolOutput : undefined;
  if (stateError) {
    return { message: stateError, raw };
  }
  if (!raw) {
    return { message: "", raw: undefined };
  }
  try {
    const parsed: unknown = JSON.parse(raw);
    if (parsed !== null && typeof parsed === "object" && !Array.isArray(parsed)) {
      const err = (parsed as Record<string, unknown>).error;
      if (typeof err === "string" && err.trim()) {
        return { message: err.trim(), raw };
      }
      if (err !== null && typeof err === "object") {
        const msg = (err as Record<string, unknown>).message;
        if (typeof msg === "string" && msg.trim()) {
          return { message: msg.trim(), raw };
        }
        return { message: JSON.stringify(err, null, 2), raw };
      }
    }
  } catch {
    // not JSON — the plain text payload is its own message
  }
  return { message: raw, raw };
}

/**
 * ToolErrorBlock renders a failed tool's error visibly: short messages
 * (≤ TOOL_ERROR_INLINE_MAX_LINES) inline in full; long payloads show a
 * head inline with the full text behind a "Show full error" toggle, and
 * the untouched raw payload (when distinct) behind a "Raw output" toggle.
 * Takes the precomputed display (one extractToolError call per render).
 */
function ToolErrorBlock({ display }: { display: ToolErrorDisplay }) {
  const { message, raw } = display;
  if (!message) return null;
  const lines = message.split("\n");
  const inline = lines.length <= TOOL_ERROR_INLINE_MAX_LINES;
  const rawDiffers = raw !== undefined && raw !== message;
  return (
    <div data-testid="tool-error" className="my-1 rounded-md border border-red-500/20 bg-red-500/5 px-3 py-2">
      <div className="flex items-center gap-2 text-xs font-medium text-red-600 dark:text-red-400">
        <AlertCircle className="h-3.5 w-3.5 flex-shrink-0" />
        <span>Error</span>
      </div>
      <pre className="mt-1 overflow-x-auto touch-manipulation text-xs font-mono whitespace-pre-wrap break-words text-red-600 dark:text-red-400">
        {inline ? message : lines.slice(0, TOOL_ERROR_HEAD_LINES).join("\n")}
      </pre>
      {!inline && (
        <details className="mt-1">
          <summary className="cursor-pointer text-xs text-muted-foreground hover:text-foreground">
            Show full error ({lines.length} lines)
          </summary>
          <pre className="mt-1 overflow-x-auto touch-manipulation max-h-60 overflow-y-auto text-xs font-mono whitespace-pre-wrap break-words text-red-600 dark:text-red-400">
            {message}
          </pre>
        </details>
      )}
      {rawDiffers && (
        <details className="mt-1 border-t border-red-500/10 pt-1">
          <summary className="cursor-pointer text-xs text-muted-foreground hover:text-foreground">
            Raw output ({raw!.length > 200 ? `${Math.ceil(raw!.length / 1024)}KB` : `${raw!.length} chars`})
          </summary>
          <pre className="mt-1 overflow-x-auto touch-manipulation max-h-60 overflow-y-auto text-xs text-muted-foreground whitespace-pre-wrap break-words font-mono">
            {raw}
          </pre>
        </details>
      )}
    </div>
  );
}

function ToolDiffView({ oldStr, newStr, isDark }: { oldStr: string; newStr: string; isDark: boolean }) {
  return (
    <Suspense fallback={<pre className="px-3 text-xs text-muted-foreground">Loading diff...</pre>}>
      <div className="text-xs overflow-auto touch-manipulation max-h-60">
        <ReactDiffViewer
          oldValue={oldStr}
          newValue={newStr}
          splitView={false}
          useDarkTheme={isDark}
          hideLineNumbers={false}
          styles={{
            contentText: { fontSize: "11px", lineHeight: "1.4" },
            gutter: { minWidth: "20px", padding: "0 4px" },
            lineNumber: { fontSize: "9px" },
          }}
        />
      </div>
    </Suspense>
  );
}

// MarkdownBody (#1694): the ONE markdown pipeline shared by user and
// assistant text — ReactMarkdown + remarkGfm + rehypeSanitize, custom
// links (new tab, noopener), word-wrap-aware code blocks, and mermaid
// fences rendered as diagrams. The caller owns the prose wrapper so the
// user bubble's inverted colors and the assistant surface style each
// apply their own scoping.
function MarkdownBody({ text, isStreaming }: { text: string; isStreaming?: boolean }) {
  const wordWrap = useUserSetting("codeBlockWordWrap", false);
  const { resolved } = useTheme();
  return (
    <ReactMarkdown
      remarkPlugins={[remarkGfm]}
      rehypePlugins={[rehypeSanitize]}
      components={{
        a: MarkdownLink,
        pre({ children }) {
          const child = (Array.isArray(children) ? children[0] : children) as
            | React.ReactElement<{ className?: string; children?: string }>
            | null
            | undefined;
          const classStr = child?.props?.className ?? "";
          const lang = classStr.startsWith("language-")
            ? classStr.slice("language-".length)
            : null;
          const childrenProp = child?.props?.children;
          if (typeof childrenProp !== "string") {
            return <pre className="overflow-x-auto touch-manipulation p-4 text-sm font-mono">{children}</pre>;
          }
          const code = childrenProp.trimEnd();
          if (!code && lang === null) {
            return <pre className="overflow-x-auto touch-manipulation p-4 text-sm font-mono">{children}</pre>;
          }
          // #1694: ```mermaid fences render as diagrams — lazy-loaded
          // (code-split), strict security level, theme-following —
          // instead of plain code blocks. Malformed syntax surfaces as
          // an inline error state inside MermaidDiagram.
          if (lang === "mermaid") {
            return <MermaidDiagram code={code} theme={resolved} isStreaming={isStreaming ?? false} />;
          }
          return <CodeBlock code={code} lang={lang} wordWrap={wordWrap} isStreaming={isStreaming ?? false} />;
        },
        code({ className, style, children }) {
          return (
            <code className={cn("break-all", className)} style={style}>
              {children}
            </code>
          );
        },
      }}
    >
      {text}
    </ReactMarkdown>
  );
}

interface Props {
  part: MessagePartType;
  isUser: boolean;
  isStreaming?: boolean;
  /** The message's creation time — when a user-role message RAN (the
   *  queued/ran display compares it with the envelope's queuedAt). */
  createdAt?: string;
}

// formatElapsed renders a duration as "1m 12s" / "38s" / "1h 4m" — coarse
// by design (design 0050 D5): the badge distinguishes live-silent ("38s")
// from dead state ("3h"), not stopwatch precision.
function formatElapsed(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  const h = Math.floor(m / 60);
  return `${h}h ${m % 60}m`;
}

// ToolElapsedBadge (design 0050 D5): a running tool with a known start
// time shows live elapsed. An orphaned tool honestly shows "3h" — that is
// the signal state is stale, surfaced without any protocol change. Ticks
// only while something running is on screen (useNow's interval).
function ToolElapsedBadge({ startedAt, now }: { startedAt: string; now: number }) {
  const start = new Date(startedAt).getTime();
  if (Number.isNaN(start)) return null;
  return (
    <span className="ml-auto flex-shrink-0 font-mono opacity-70 tabular-nums" aria-label="elapsed time">
      {formatElapsed(now - start)}
    </span>
  );
}

export function MessagePart({ part, isUser, isStreaming, createdAt }: Props) {
  const { resolved } = useTheme();
  // Tick only when this view shows a running tool with a start time —
  // useNow's per-component interval means idle screens pay nothing.
  const showsRunningTool = part.type === "tool_use" && part.toolState === "running" && !!part.toolStartedAt;
  const now = useNow(showsRunningTool ? 1_000 : 3_600_000);

  if (part.type === "text" && part.text) {
    if (isUser) {
      // Epic 68 D11: user bubbles strip the trailing attachment manifest
      // block and render chips instead. Interior forged lines stay text.
      // #1465: a leading agent-message sentinel is stripped and replaced
      // by a provenance badge — the bubble stays user-side (the role the
      // message arrives as) but is clearly marked as agent-originated.
      // #1694: the remaining text renders through the SAME markdown
      // pipeline as assistant text (MarkdownBody above). User messages
      // never stream (the composer sends complete text), so there is no
      // closeOpenFence on this path.
      // tsk-outland-yoke-covers: EVERY user-role message carries the
      // v2 origin envelope — stripped here; an automated origin renders
      // a "sent by <origin>" badge, and a message that ran well after it
      // was queued renders "queued X, ran Y".
      const { origin } = parseAgentMessage(part.text);
      const { envelope, text: withoutOrigin } = parseMessageEnvelope(part.text);
      const { text: stripped, attachments } = parseAttachments(withoutOrigin);
      const agentOrigin = origin && envelope?.origin === "agent_message" ? origin : null;
      return (
        <div>
          {agentOrigin && <AgentOriginBadge origin={agentOrigin} />}
          {envelope && (
            <MessageOriginBadge
              envelope={envelope}
              ranAt={createdAt}
              showSentBy={envelope.origin !== "user" && envelope.origin !== "agent_message"}
            />
          )}
          {stripped && (
            <div
              className={cn(
                "prose prose-sm max-w-none text-current",
                // #1694: the user bubble is an inverted surface (bg-primary
                // + text-primary-foreground). Tailwind Typography's default
                // prose palette would fight that — every prose color
                // variable is scoped to currentColor, so typography
                // structure (spacing, headings, lists) applies without
                // restyling the bubble. Code blocks stay on the shared
                // CodeBlock surface (not-prose, theme tokens).
                "[--tw-prose-body:currentColor] [--tw-prose-headings:currentColor] [--tw-prose-lead:currentColor]",
                "[--tw-prose-links:currentColor] [--tw-prose-bold:currentColor] [--tw-prose-counters:currentColor]",
                "[--tw-prose-bullets:currentColor] [--tw-prose-hr:currentColor] [--tw-prose-quotes:currentColor]",
                "[--tw-prose-quote-borders:currentColor] [--tw-prose-captions:currentColor] [--tw-prose-code:currentColor]",
                "[--tw-prose-pre-code:currentColor] [--tw-prose-pre-bg:transparent]",
                // keep the bubble tight at the edges (prose adds margins)
                "[&>*:first-child]:mt-0 [&>*:last-child]:mb-0",
                "[&_table]:block [&_table]:overflow-x-auto [&_table]:touch-manipulation",
              )}
            >
              <MarkdownBody text={stripped} isStreaming={false} />
            </div>
          )}
          {attachments && <AttachmentChips attachments={attachments} />}
        </div>
      );
    }
    let text = part.text;
    if (isStreaming) {
      text = closeOpenFence(text);
    }
    return (
      <div className={cn(
        "prose prose-sm dark:prose-invert max-w-none",
        "[&_table]:block [&_table]:overflow-x-auto [&_table]:touch-manipulation",
      )}>
        <MarkdownBody text={text} isStreaming={isStreaming} />
      </div>
    );
  }

  if ((part.type === "thinking" || part.type === "reasoning") && part.text) {
    const content = (
      <div className="border-l-2 border-muted-foreground/30 pl-3 text-xs text-muted-foreground italic">
        <ReactMarkdown remarkPlugins={[remarkGfm]} rehypePlugins={[rehypeSanitize]} components={{ a: MarkdownLink }}>
          {part.text}
        </ReactMarkdown>
      </div>
    );

    if (isStreaming) {
      return (
        <div className="my-2 rounded-md border border-muted-foreground/20 bg-muted/30">
          <div className="flex items-center gap-2 px-3 py-1.5 text-xs font-medium text-muted-foreground">
            <Brain className="h-3.5 w-3.5 animate-pulse" />
            <span>Thinking…</span>
          </div>
          <div className="border-t border-muted-foreground/10 px-3 py-2">
            {content}
          </div>
        </div>
      );
    }

    return (
      <details className="group my-2 rounded-md border border-muted-foreground/20 bg-muted/30">
        <summary className="flex cursor-pointer items-center gap-2 px-3 py-1.5 text-xs font-medium text-muted-foreground hover:text-foreground">
          <Brain className="h-3.5 w-3.5" />
          Thinking
        </summary>
        <div className="border-t border-muted-foreground/10 px-3 py-2">
          {content}
        </div>
      </details>
    );
  }

  // Live SSE tool parts (ChatPage StreamPart): { type: "tool", text: <name>,
  // toolOutput } — the same rendering as tool_use below. History parts are
  // transformed into tool_use by transformHistory; streaming parts arrive
  // as type "tool". Both must render the dev-preview button.
  if (part.type === "tool" && part.text) {
    const toolName = part.text;
    if (toolName === "dev_preview_url" && part.toolOutput) {
      // A FAILED dev-preview call keeps its action card but must also
      // show the WHY (review r1: the early return dropped state.error).
      const display = part.toolState === "error" ? extractToolError(part.toolError, part.toolOutput) : EMPTY_TOOL_ERROR;
      return (
        <>
          <DevPreviewToolCard name={toolName} state={part.toolState} output={part.toolOutput} />
          {display.message ? <ToolErrorBlock display={display} /> : null}
        </>
      );
    }
  }

  if (part.type === "tool_use" || part.type === "tool_call") {
    const toolName = part.name ?? part.text ?? "tool";
    // Owner report 2026-11-12: a failed tool's WHY renders as a SIBLING of
    // the (possibly collapsed) tool pane — visible without expanding
    // anything. No payload ⇒ no block (the honest bare ✗ card stands).
    // Computed BEFORE the dev-preview early return so that path keeps it
    // too (review r1: the early return dropped state.error).
    const errorDisplay = part.toolState === "error" ? extractToolError(part.toolError, part.toolOutput) : EMPTY_TOOL_ERROR;
    const errorBlock = errorDisplay.message ? <ToolErrorBlock display={errorDisplay} /> : null;
    // dev_preview_url renders as an ALWAYS-VISIBLE action card, not inside
    // the collapsed ToolDetails pane: the button is the point of the tool,
    // and hiding it behind an expansion defeats it. Non-sentinel output
    // (older deployments) still falls through to the standard collapsed
    // rendering below.
    if (toolName === "dev_preview_url" && part.toolOutput && /^LSP_DEV_PREVIEW_V1\s/.test(part.toolOutput)) {
      return (
        <>
          <DevPreviewToolCard name={toolName} state={part.toolState} output={part.toolOutput} />
          {errorBlock}
        </>
      );
    }
    const hasDetails = part.input || part.toolOutput;
    const statusIcon = part.toolState === "completed" ? "✓" : part.toolState === "error" ? "✗" : part.toolState === "running" ? "⟳" : "…";
    const borderColor = part.toolState === "error" ? "border-red-500/20 bg-red-500/5" : "border-blue-500/20 bg-blue-500/5";
    const textColor = part.toolState === "error" ? "text-red-600 dark:text-red-400" : "text-blue-600 dark:text-blue-400";

    const input = part.input as Record<string, unknown> | undefined;
    // #2469 (the question's raw-JSON render shape): an ask-tool part whose
    // input carries the questions payload — the header/question/options
    // structure, both the bare-array and the {questions: [...]} wrapper —
    // renders the STRUCTURED question card (the QuestionPrompt's own
    // presentation vocabulary: the header, the question, the options as
    // chips), never the ✗ + raw-JSON dump. The ask's terminal state (the
    // error arm the dead-ask/deny shapes produce) still renders as the
    // sibling error block; the answerable LIVE ask rides the fold's
    // pendingInputs (QuestionPrompt) — this card is the transcript's
    // record of the ask with the shape preserved. Shape-keyed, not
    // name-keyed: harness/tool-name drift cannot re-break the render.
    const questionsPayload = questionsInputOf(input);
    if (questionsPayload) {
      return (
        <>
          <div data-testid="question-tool-card" className="my-1.5 rounded-md border border-blue-500/20 bg-blue-500/5 overflow-hidden">
            <div className={cn("flex items-center gap-2 px-3 py-2 text-xs font-medium", textColor)}>
              <span className="truncate">
                {questionsPayload.length > 1 ? `${questionsPayload.length} questions` : "Question"}
              </span>
            </div>
            <div className="border-t border-blue-500/10 px-3 py-2 space-y-2">
              {questionsPayload.map((q, i) => (
                <div key={i} data-testid="question-tool-card-item">
                  {q.header && <div className="text-xs font-semibold text-foreground">{q.header}</div>}
                  <div className="text-sm text-foreground whitespace-pre-wrap">{q.question}</div>
                  {q.options.length > 0 && (
                    <div className="flex flex-wrap gap-1.5 mt-1.5">
                      {q.options.map((o) => (
                        <span
                          key={o}
                          data-testid="question-tool-card-option"
                          className="rounded-full border border-muted-foreground/30 px-2 py-0.5 text-xs text-muted-foreground"
                        >
                          {o}
                        </span>
                      ))}
                    </div>
                  )}
                </div>
              ))}
            </div>
          </div>
          {errorBlock}
        </>
      );
    }
    const isFileEdit = input && typeof input === "object" && (
      ("oldString" in input && "newString" in input) || ("oldStr" in input && "newStr" in input)
    );
    // The file-write input: `content` + a path key. opencode 2.4.5
    // renamed the path key filePath → path (issue #730 family,
    // 2026-12-13): keying on `filePath` alone made every 2.4.5 write
    // fall into ToolInput's path-only branch — only the path rendered,
    // the file content never did. All three observed spellings count.
    const isFileWrite = !isFileEdit && input && typeof input === "object" &&
      "content" in input && ("filePath" in input || "path" in input || "file_path" in input);
    const filePath = input && typeof input === "object" ? (input.filePath as string) || (input.path as string) || (input.file_path as string) || "" : "";

    if (!hasDetails) {
      return (
        <>
          <div className={cn("my-1.5 rounded-md border px-3 py-2", borderColor)}>
            <div className={cn("flex items-center gap-2 text-xs font-medium overflow-hidden", textColor)}>
              <Wrench className="h-3.5 w-3.5 flex-shrink-0" />
              <span className="truncate">{statusIcon} {toolName || "tool"}</span>
              {part.toolState === "running" && part.toolStartedAt && (
                <ToolElapsedBadge startedAt={part.toolStartedAt} now={now} />
              )}
            </div>
          </div>
          {errorBlock}
        </>
      );
    }

    return (
      <>
        <ToolDetails
          borderColor={borderColor}
          textColor={textColor}
          statusIcon={statusIcon}
          toolName={toolName}
          filePath={filePath}
          badge={part.toolState === "running" && part.toolStartedAt ? <ToolElapsedBadge startedAt={part.toolStartedAt} now={now} /> : undefined}
        >
          {isFileEdit ? (
            <ToolDiffView
              oldStr={String((input as Record<string, unknown>).oldString ?? (input as Record<string, unknown>).oldStr ?? "")}
              newStr={String((input as Record<string, unknown>).newString ?? (input as Record<string, unknown>).newStr ?? "")}
              isDark={resolved === "dark"}
            />
          ) : isFileWrite ? (
            <pre className="overflow-x-auto touch-manipulation text-xs text-muted-foreground whitespace-pre-wrap font-mono max-h-60 overflow-y-auto px-3 py-1">
              {String((input as Record<string, unknown>).content ?? "")}
            </pre>
          ) : (
            <>
              {part.input != null && (
                <div className="px-3 py-1">
                  <ToolInput input={part.input} />
                </div>
              )}
              {/* The output of a FAILED tool renders via the error block
                  below (message + raw behind its own toggle) — the inner
                  "Output" toggle would only duplicate it. */}
              {part.toolOutput && !errorBlock && (
                toolName === "dev_preview_url" ? (
                  <div className="border-t border-muted">
                    <DevPreviewOutput output={part.toolOutput} />
                  </div>
                ) : (
                  <details className="border-t border-muted">
                    <summary className="px-3 py-1 text-xs text-muted-foreground cursor-pointer hover:text-foreground">
                      Output ({part.toolOutput.length > 200 ? `${Math.ceil(part.toolOutput.length / 1024)}KB` : `${part.toolOutput.length} chars`})
                    </summary>
                    <pre className="overflow-x-auto touch-manipulation text-xs text-muted-foreground whitespace-pre-wrap font-mono max-h-60 overflow-y-auto px-3 py-1">
                      {part.toolOutput}
                    </pre>
                  </details>
                )
              )}
            </>
          )}
        </ToolDetails>
        {errorBlock}
      </>
    );
  }

  if (part.type === "tool_result" && (part.text || typeof part.text === "string")) {
    if (part.name === "dev_preview_url") {
      return (
        <div className="my-1.5 rounded-md border border-green-500/20 bg-green-500/5 px-3 py-2">
          <div className="flex items-center gap-2 text-xs font-medium text-green-600 dark:text-green-400">
            <Server className="h-3.5 w-3.5" />
            Tool result
          </div>
          <DevPreviewOutput output={part.text ?? ""} />
        </div>
      );
    }
    return (
      <div className="my-1.5 rounded-md border border-green-500/20 bg-green-500/5 px-3 py-2">
        <div className="flex items-center gap-2 text-xs font-medium text-green-600 dark:text-green-400">
          <Server className="h-3.5 w-3.5" />
          Tool result
        </div>
        <pre className="mt-1 overflow-x-auto touch-manipulation text-xs text-muted-foreground whitespace-pre-wrap font-mono">
          {part.text ?? ""}
        </pre>
      </div>
    );
  }

  if (part.type === "error" && part.text) {
    return (
      <div className="my-1.5 rounded-md border border-destructive/30 bg-destructive/10 px-3 py-2">
        <p className="text-sm text-destructive">{part.text}</p>
      </div>
    );
  }

  // #1307: file parts (image attachments + omission notices) — a muted
  // system note, distinct from errors: the record is honest, the session
  // is not necessarily broken.
  if (part.type === "file_notice" && part.text) {
    return (
      <div className="my-1.5 rounded-md border border-border bg-muted/30 px-3 py-2">
        <p className="text-xs text-muted-foreground">{part.text}</p>
      </div>
    );
  }

  // B5 (contract §2.9): the compaction renders as a TYPED history
  // record — a distinct record card (header + the record's summary),
  // never silently absorbed into the assistant text flow and never a
  // silent gap in the transcript. The record's summary is content (the
  // compacted context's own words, #2412's evidence fix); a summary-less
  // record still renders the typed header (the record is the header —
  // the IC-5 invisible-record shape must not re-enter through an empty
  // summary).
  if (part.type === "compaction") {
    return (
      <div data-testid="compaction-record" className="my-1.5 rounded-md border border-border bg-muted/30 px-3 py-2">
        <div className="flex items-center gap-2 text-xs font-medium text-muted-foreground">
          <History className="h-3.5 w-3.5 flex-shrink-0" />
          <span>Context compacted — earlier history was summarised</span>
        </div>
        {part.text && (
          <div className="mt-1 text-xs text-muted-foreground whitespace-pre-wrap break-words">{part.text}</div>
        )}
      </div>
    );
  }

  return null;
}
