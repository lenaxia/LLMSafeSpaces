// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"github.com/gin-gonic/gin"

	"github.com/lenaxia/llmsafespaces/pkg/session/agentmessage"
)

// The user-ingress components (tsk-outland-yoke-covers): the envelope's
// code-site label for each route a human's message enters by.
const (
	componentOutboxPrompt    = "api.prompt_async"
	componentOutboxEnqueue   = "api.enqueue_message"
	componentSendMessage     = "api.send_message"
	componentSyncSend        = "api.sync_send"
	componentInboxLateAnswer = "api.inbox_late_answer"
)

// userEnvelope is the origin of a human's send: origin user, the
// ingress component, and the client (the request's User-Agent — the
// device/browser the owner typed on). The outbox fills outboxId and
// queuedAt at accept.
func userEnvelope(c *gin.Context, component string) agentmessage.Envelope {
	return agentmessage.Envelope{
		Origin:    agentmessage.OriginUser,
		Component: component,
		Client:    c.Request.UserAgent(),
	}
}

// userPromptStamp stamps a synchronous (outbox-less) user send: origin
// user, the client, queuedAt now (the send runs immediately).
//
//lsp:prompt-composer
func userPromptStamp(c *gin.Context, text, component, eventID string) (string, error) {
	env := userEnvelope(c, component)
	env.EventID = eventID
	return agentmessage.Stamp(text, env)
}

// logPromptSend is the API's per-send-path info line: origin,
// component, event_id, outbox_id and queued_at off the message's own
// envelope, plus the target — never the body.
func (h *ProxyHandler) logPromptSend(path, workspaceID, sessionID, text string) {
	if h == nil || h.logger == nil {
		return
	}
	attrs := append([]any{"path", path, "workspaceID", workspaceID, "sessionID", sessionID}, agentmessage.LogAttrs(text)...)
	h.logger.Info("prompt send", attrs...)
}
