// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package opencode

// providerdeadlines.go: the platform's provider deadlines (#2585).
//
// The gap: a provider that accepts the request and never answers (a
// load-balancer black hole, a stalled self-hosted endpoint) held a turn
// BUSY forever. opencode 2.5.1 sets no deadline of its own on a custom
// provider (observed first-hand: 9+ minutes, one request, no error), the
// relays bound only response headers and only on the relayed path, and
// nothing in agentd or the API ends a provider call that never returns.
// The user's only way out was Stop.
//
// Where the deadline lives: in the harness, on the provider request it
// holds. opencode 2.5.1's provider settings carry three bounds, and on
// expiry opencode aborts the request, runs its own short retry ladder
// (measured: four attempts), and RECORDS the failure on the message
// (error {type:"provider.transport", message:"Timed out waiting for …"}),
// which the translation maps to the typed provider_timeout outcome
// (translateV2MessageError). Because the harness records the outcome, the
// transcript, the history reads, the board's empty-turn breaker and the
// SSE stream all see the same typed failure, and no agentd interrupt (with
// its check/act window, spec/tla/TurnLifecycle.tla) is involved.
//
//	FirstToken → headerTimeout: no response headers within the bound
//	Stall      → chunkTimeout:  no streamed chunk within the bound
//	Request    → timeout:       one provider request past its total bound
//
// The first token therefore arrives within FirstToken + Stall or the
// request ends: headers first, then the first chunk within the stall bound.
//
// The deadlines bound each provider REQUEST, not the whole agentic turn:
// a turn that runs tools for an hour between healthy requests is work,
// not a hang (tool calls carry their own declared timeouts). A hung
// provider therefore ends a turn within about attempts × the bound that
// fires (headers: 4 × FirstToken plus seconds of backoff).
//
// The writer renders the bounds into EVERY provider block it emits
// (credential providers, the relay entry, blocks carried over from the
// boot materialize), overwriting a prior render so a changed knob takes
// effect on the next rebuild. The auth-store-delivered class (the zen
// credential, AuthStoreDelivered: delivered through auth.json, no block
// of its own) gets a deadline-only "opencode" block, {"options":{the
// three bounds}}: opencode 2.5.1 merges it with the auth-store
// credential and the built-in zen catalog, and honors the bounds on the
// zen request (provider_deadline_authstore_integration_test.go, #2631
// review r1). It is omitted under a relay (the relay disables the
// built-in opencode provider) and when a real "opencode" block exists
// (which is stamped like any other). A zero bound renders "disabled" (false for
// headerTimeout/timeout, the key removed for chunkTimeout, which has no
// false form in 2.5.1's schema).

import (
	"encoding/json"
	"fmt"
	"time"
)

// ProviderDeadlines are the per-request provider bounds the writer
// renders. Zero disables that bound.
type ProviderDeadlines struct {
	FirstToken time.Duration
	Stall      time.Duration
	Request    time.Duration
}

// Defaults: 5 minutes for the first token and between chunks (pi's own
// default HTTP idle timeout, so both harnesses agree; generous enough for
// gateways that hold headers until the first token and for reasoning
// models that stream nothing while they think), one hour for a single
// request (a 64k-token answer at 20 tokens/s is under an hour).
const (
	DefaultProviderFirstTokenTimeout = 5 * time.Minute
	DefaultProviderStallTimeout      = 5 * time.Minute
	DefaultProviderRequestTimeout    = time.Hour
)

// MaxProviderDeadlineSeconds is the largest bound the platform renders:
// 2,147,483 s (about 24.8 days), the largest whole-second millisecond value
// that fits a signed 32-bit integer. JavaScript timers clamp a larger delay
// to 1 ms (Node: TimeoutOverflowWarning, "Timeout duration was set to 1"),
// so a bigger rendered value risks the opposite failure, a deadline that
// fires at once. The ceiling also keeps time.Duration(secs)*time.Second
// far from int64 overflow (≥ 9,223,372,037 s wraps negative, which
// renders the DISABLED form). Knob readers treat a larger value as
// malformed: warn, then use the default.
const MaxProviderDeadlineSeconds int64 = (1<<31 - 1) / 1000

// DefaultProviderDeadlines returns the shipped defaults.
func DefaultProviderDeadlines() ProviderDeadlines {
	return ProviderDeadlines{
		FirstToken: DefaultProviderFirstTokenTimeout,
		Stall:      DefaultProviderStallTimeout,
		Request:    DefaultProviderRequestTimeout,
	}
}

// WithProviderDeadlines arms the writer to render d into every provider
// block. Without the option the writer leaves provider options untouched
// (unit tests, byte-parity pins).
func WithProviderDeadlines(d ProviderDeadlines) ConfigWriterOption {
	return func(w *ConfigWriter) {
		dd := d
		w.deadlines = &dd
	}
}

// The provider option keys opencode 2.5.1 reads (Provider.Settings).
const (
	optHeaderTimeout = "headerTimeout"
	optChunkTimeout  = "chunkTimeout"
	optTimeout       = "timeout"
)

// applyProviderDeadlines renders d into every entry of the provider map,
// in place. An entry that is not a JSON object is left alone (opencode
// would reject it anyway; the writer's other paths report it).
func applyProviderDeadlines(providers map[string]json.RawMessage, d ProviderDeadlines) error {
	for id, raw := range providers {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entry); err != nil || entry == nil {
			continue
		}
		opts := map[string]json.RawMessage{}
		if o, ok := entry["options"]; ok && len(o) > 0 {
			if err := json.Unmarshal(o, &opts); err != nil || opts == nil {
				opts = map[string]json.RawMessage{}
			}
		}
		setBound(opts, optHeaderTimeout, d.FirstToken, true)
		setBound(opts, optChunkTimeout, d.Stall, false)
		setBound(opts, optTimeout, d.Request, true)
		o, err := json.Marshal(opts)
		if err != nil {
			return fmt.Errorf("provider %q: marshal options: %w", id, err)
		}
		entry["options"] = o
		out, err := json.Marshal(entry)
		if err != nil {
			return fmt.Errorf("provider %q: marshal entry: %w", id, err)
		}
		providers[id] = out
	}
	return nil
}

// setBound writes one bound in milliseconds; zero renders the disabled
// form (false when the key accepts it, else the key is removed).
func setBound(opts map[string]json.RawMessage, key string, d time.Duration, falseDisables bool) {
	if d > 0 {
		opts[key] = json.RawMessage(fmt.Sprintf("%d", d.Milliseconds()))
		return
	}
	if falseDisables {
		opts[key] = json.RawMessage("false")
		return
	}
	delete(opts, key)
}

// authStoreProviderID is the provider id of the auth-store-delivered
// class (AuthStoreDelivered: kind "opencode", opencode's built-in zen
// provider).
const authStoreProviderID = "opencode"

// isDeadlineOnlyBlock reports whether raw is the writer's deadline-only
// block: an object whose only key is "options", and whose options are
// only deadline keys. Anything else is a real block (a credential, a
// catalog, an operator's own settings) and is never dropped.
func isDeadlineOnlyBlock(raw json.RawMessage) bool {
	var entry map[string]json.RawMessage
	if json.Unmarshal(raw, &entry) != nil || len(entry) != 1 {
		return false
	}
	o, ok := entry["options"]
	if !ok {
		return false
	}
	var opts map[string]json.RawMessage
	if json.Unmarshal(o, &opts) != nil {
		return false
	}
	for k := range opts {
		switch k {
		case optHeaderTimeout, optChunkTimeout, optTimeout:
		default:
			return false
		}
	}
	return true
}

// dropDeadlineOnlyBlocks removes a carried-over deadline-only
// auth-store block, in place, so each render re-decides it.
func dropDeadlineOnlyBlocks(providers map[string]json.RawMessage) {
	if raw, ok := providers[authStoreProviderID]; ok && isDeadlineOnlyBlock(raw) {
		delete(providers, authStoreProviderID)
	}
}

// withAuthStoreDeadlineBlock returns providers plus an empty "opencode"
// block (stamped by applyProviderDeadlines) when want is set and no
// "opencode" block exists. It copies the map, so the caller's view
// (the model resolution's) never gains the block.
func withAuthStoreDeadlineBlock(providers map[string]json.RawMessage, want bool) map[string]json.RawMessage {
	if !want {
		return providers
	}
	if _, ok := providers[authStoreProviderID]; ok {
		return providers
	}
	out := make(map[string]json.RawMessage, len(providers)+1)
	for k, v := range providers {
		out[k] = v
	}
	out[authStoreProviderID] = json.RawMessage(`{}`)
	return out
}
