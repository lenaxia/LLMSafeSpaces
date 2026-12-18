// Issue #2385: the live SSE error surface (ChatPage's sessionErrors) and
// the history error bubble (transformHistory's synthesized error part)
// must render the same failure through ONE mapping — the two views must
// agree on whether (and why) a turn failed. Extracted verbatim from
// ChatPage; both surfaces import from here.

// Maps known error codes to actionable user-facing messages.
export function sessionErrorText(code: string, rawMessage: string): string {
  if (code === "ContextOverflowError") {
    return "Context limit reached — type /compact to summarize the conversation and continue";
  }
  if (code === "MessageOutputLengthError") {
    return "Response was too long for this model's output limit";
  }
  if (code === "ProviderAuthError") {
    return rawMessage
      ? `Authentication failed: ${rawMessage} — check the API key in Settings`
      : "The configured provider rejected the request — check the API key in Settings";
  }
  if (code === "ProviderRateLimitError" || /rate limit/i.test(rawMessage)) {
    return "The provider rate-limited this workspace — retrying shortly";
  }
  // Issue #1307: a text-only model wedged on an image-bearing history —
  // every turn replays the same fatal 400 until the model is switched.
  if (code === "text_only_model_image_history" || rawMessage.includes("messages.content.type is invalid")) {
    return "This session's history contains an image, and the current model only accepts text. Switch to a vision-capable model in the model picker to continue, or start a new session.";
  }
  return rawMessage || code || "The agent hit an unexpected error";
}
