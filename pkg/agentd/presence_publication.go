// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package agentd

// PresencePublicationMaxBatch is the presence wire's row cap (design
// 0073 §3.2): ONE store upsert transaction carries at most this many
// rows, and it is the SINGLE source of truth for BOTH sides of the
// boundary — the api's store refuses a batch past it
// (ErrPresenceBatchTooLarge) and the agentd publisher CHUNKS its tick's
// rows at it. A workspace whose non-idle session count crosses the cap
// must never lose its presence plane wholesale: the unchunked
// whole-batch POST is refused forever (the bookkeeping never commits,
// the next tick recomposes the same oversized batch) and the visibility
// surface goes blind — the 2026-12-21 live class on the 993+-session
// workspace that started the storm (22 publications in 30 minutes,
// every one a 400, the rows decaying to stale).
//
// Lives in pkg/agentd (the shared-constants seam both modules already
// import — the sessionstate module seal's allowed set), never as a
// drifted pair of literals.
const PresencePublicationMaxBatch = 1024
