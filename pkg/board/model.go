// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package board

// model.go — the #2307 board model hierarchy's STORAGE slice (design
// 0077 §2.3): the board-local ModelRef currency and the creator
// snapshot's ONE read seam.
//
// This is deliberately NOT the resolution machinery. The chain walk
// (story → epic → project → creator-snapshot), parse/qualify, the
// catalog source, the TTL cache, and the write-time validation belt
// against the workspace's model catalog are the RESOLUTION lane's
// (design 0077 §3/§4); the claim/spawn application is the APPLICATION
// lane's (§5). This file carries only what the storage layer needs to
// store and render model refs:
//
//   - ModelRef: the harness-agnostic ref shape (the ABI ModelRef's JSON
//     shape — {id, provider}); the board layer never touches
//     harness-specific config.
//   - SessionModelReader: the ONE read seam the creator snapshot's
//     single writer (CreateProject) consults — nil-inert (the
//     WithRoleDirectory pattern): a nil seam answers nothing and every
//     non-sessioned/cold shape stores NULL, byte-identically to
//     today's REST-era posture.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// --- The resolution chain (design 0077 §3) ------------------------------------
//
// The RESOLUTION slice of the #2307 board model hierarchy: the pure
// chain walk, parse/qualify normalization, the catalog source seam, the
// 60s-TTL workspace-catalog cache, the write-time validation belt, and
// the read-edge stale stamp — everything that RESOLVES a stored ref or
// guards a new one. The storage slice above carries the currency; this
// slice walks it.

// ResolvedModel is one task's/epic's effective model with the chain
// level that supplied it (R5: agents see which level drives their
// model BEFORE claiming, and which level to override to change it).
// Rendered at the read edge only — never stored, never denormalized
// (the R2 ruling).
type ResolvedModel struct {
	Model  ModelRef `json:"model"`
	Source string   `json:"source"` // story | epic | project | creator (ModelSource* consts)
}

// The chain's source vocabulary (§3). Closed — four levels, one wire
// value each.
const (
	ModelSourceStory   = "story"
	ModelSourceEpic    = "epic"
	ModelSourceProject = "project"
	ModelSourceCreator = "creator"
)

// resolveModelRef walks the chain over the four LEVEL-OWNED raw values
// (the task's own override, the epic's, the project's config key, the
// creator snapshot). PURE: no I/O, no service deps — pinnable without
// a DB. First non-empty wins; all-empty ⇒ nil (the honest-absence arm:
// the dispatch then carries NO model key — the workspace/harness
// default applies, identical to today's behavior).
func resolveModelRef(taskModel, epicModel, projectModel, creatorRef *string) *ResolvedModel {
	type level struct {
		raw    *string
		source string
	}
	for _, l := range []level{
		{taskModel, ModelSourceStory},
		{epicModel, ModelSourceEpic},
		{projectModel, ModelSourceProject},
		{creatorRef, ModelSourceCreator},
	} {
		if l.raw == nil || strings.TrimSpace(*l.raw) == "" {
			continue // nil and "" are both honest absence at the walk
		}
		ref, ok := parseModelRef(*l.raw)
		if !ok {
			// Stored text that no longer parses (manual SQL past the
			// write belts — the storage-drift class). Unresolvable at
			// the pure walk: the caller renders no model rather than a
			// fabricated one.
			continue
		}
		return &ResolvedModel{Model: ref, Source: l.source}
	}
	return nil
}

// parseModelRef parses one stored/raw model ref in the
// persisted-selection form: trims, splits on the FIRST "/" ("a/b/c" =
// provider a, model b/c — the models_handler convention; catalog model
// ids may themselves contain slashes), enforces ModelRefMax. A bare
// flat id parses with an empty provider; a slash-formed ref with an
// empty half is malformed.
func parseModelRef(s string) (ModelRef, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return ModelRef{}, false
	}
	if len(t) > ModelRefMax {
		return ModelRef{}, false
	}
	idx := strings.Index(t, "/")
	if idx < 0 {
		return ModelRef{ID: t}, true
	}
	provider, id := t[:idx], t[idx+1:]
	if provider == "" || id == "" {
		// "openai/" and "/gpt-5.5" carry a meaningless half — malformed,
		// never silently reinterpreted as bare.
		return ModelRef{}, false
	}
	return ModelRef{Provider: provider, ID: id}, true
}

// qualifyModelRef normalizes one parsed ref against a workspace's model
// catalog: a BARE id resolves through the FIRST-claiming provider
// (catalog order — the resolveModelLocked class); a QUALIFIED ref
// passes through on a catalog hit and misses otherwise. ok=false is
// the GuardInput class at set time (readable catalog) and the stale
// class at application — the caller owns the distinction.
func qualifyModelRef(ref ModelRef, catalog []ModelCatalogEntry) (ModelRef, bool) {
	if ref.ID == "" {
		return ref, false
	}
	if ref.Provider != "" {
		for _, e := range catalog {
			if e.ID == ref.ID && e.Provider == ref.Provider {
				return ref, true
			}
		}
		return ref, false
	}
	for _, e := range catalog {
		if e.ID == ref.ID {
			return ModelRef{Provider: e.Provider, ID: ref.ID}, true
		}
	}
	return ref, false
}

// ModelCatalogEntry is one catalog row projected to the neutral pair
// the board needs (the agent.ModelCatalog interchange, flattened).
type ModelCatalogEntry struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
}

// ModelCatalogSource resolves the workspace's harness-agnostic model
// catalog — the board-local seam (the RoleDirectory pattern): pkg/board
// stays import-clean of pkg/agent, the app adapts the SAME ModelClient
// selection point the models handler uses. nil seam ⇒ role-blind
// posture: model-bearing writes REFUSE (this deployment can never
// validate a ref) and the stale stamp stays unstamped (the honest
// unknown).
type ModelCatalogSource interface {
	WorkspaceModelCatalog(ctx context.Context, workspaceID string) ([]ModelCatalogEntry, error)
}

// WithModelCatalogSource installs the workspace-catalog seam (the
// Service-option pattern; nil-inert). The app wires the concrete
// beside the models handler's client factory.
func WithModelCatalogSource(src ModelCatalogSource) Option {
	return func(s *Service) {
		s.modelCatalogSrc = src
		s.modelCatalog = map[string]cachedCatalog{}
	}
}

// modelCatalogTTL bounds one workspace's cached catalog read (the
// models handler's modelCacheTTL value/precedent — one minute).
const modelCatalogTTL = time.Minute

// cachedCatalog is one workspace's TTL-cached catalog consult. err
// rides the cache too: an UNREADABLE catalog stays unreadable for the
// TTL (no stamp, no validation — the honest unknown, never a
// fabricated false), not re-probed on every read.
type cachedCatalog struct {
	entries   []ModelCatalogEntry
	fetchedAt time.Time
	err       error
}

// workspaceModelCatalogCached consults the TTL cache: one fetch per
// workspace per TTL window — a list's decoration costs at most one
// consult per workspace per call (the §6 load discipline). Returns
// (entries, readable); a nil seam or an unreadable catalog answers
// not-readable with nil entries.
func (s *Service) workspaceModelCatalogCached(ctx context.Context, workspaceID string) ([]ModelCatalogEntry, bool) {
	if s.modelCatalogSrc == nil || workspaceID == "" {
		return nil, false
	}
	s.modelCatalogMu.Lock()
	if c, ok := s.modelCatalog[workspaceID]; ok && time.Since(c.fetchedAt) < modelCatalogTTL {
		s.modelCatalogMu.Unlock()
		return c.entries, c.err == nil
	}
	s.modelCatalogMu.Unlock()
	entries, err := s.modelCatalogSrc.WorkspaceModelCatalog(ctx, workspaceID)
	s.modelCatalogMu.Lock()
	if s.modelCatalog == nil {
		s.modelCatalog = map[string]cachedCatalog{}
	}
	s.modelCatalog[workspaceID] = cachedCatalog{entries: entries, fetchedAt: time.Now(), err: err}
	s.modelCatalogMu.Unlock()
	if err != nil {
		return nil, false
	}
	return entries, true
}

// modelCatalogFresh reads the workspace catalog THROUGH the seam with
// no cache — the write belt's and the application points' authority
// (set-time validation and spawn/claim application are rare and must
// be authoritative; reads decorate through the TTL cache instead).
func (s *Service) modelCatalogFresh(ctx context.Context, workspaceID string) ([]ModelCatalogEntry, error) {
	if s.modelCatalogSrc == nil || workspaceID == "" {
		return nil, errModelCatalogUnreadable
	}
	return s.modelCatalogSrc.WorkspaceModelCatalog(ctx, workspaceID)
}

// errModelCatalogUnreadable is the nil-seam/unaddressable-catalog
// verdict for the fresh consult (the optimistic-persist arm's input,
// never a caller-facing error itself).
var errModelCatalogUnreadable = fmt.Errorf("workspace model catalog unreadable (no catalog source installed)")

// validateModelRef is the SET-path belt (§4): every model ref a write
// carries — a story's model, an epic's model, the project config key —
// resolves against the WORKSPACE's live model catalog before any write
// lands. Returns the value to STORE (a bare hit stores QUALIFIED; the
// optimistic arm returns the parsed input verbatim). Error classes
// (§4's numbered list):
//
//  1. malformed ⇒ GuardInput (naming the expected form);
//  2. nil seam + a model-bearing payload ⇒ GuardInput (the
//     validatePersonaRoleRefs wording adapted — this deployment can
//     never honor the ref);
//  3. catalog ERROR ⇒ the write LANDS with the parsed value verbatim +
//     WARN (optimistic persist — the PUT /model precedent: never a 400
//     against a catalog we could not read);
//  4. readable: qualified hit ⇒ store qualified; qualified MISS or bare
//     miss ⇒ GuardInput with did-you-mean; bare hit ⇒ store QUALIFIED
//     via qualifyModelRef.
//
// The whole write refuses on the refusal arms — nothing partial lands.
func (s *Service) validateModelRef(ctx context.Context, workspaceID, raw string) (string, error) {
	ref, ok := parseModelRef(raw)
	if !ok {
		return "", &GuardError{Code: GuardInput, Detail: fmt.Sprintf(
			"model reference %q is malformed — a qualified provider/model ref is preferred (a bare flat id normalizes via the workspace catalog); the stored form is bounded at %d characters",
			raw, ModelRefMax)}
	}
	if s.modelCatalogSrc == nil {
		return "", &GuardError{Code: GuardInput, Detail: fmt.Sprintf(
			"model references (%q) but this deployment has no workspace model catalog source — install the models service (the workspace's agent pod must serve its catalog), then set it",
			raw)}
	}
	entries, err := s.modelCatalogFresh(ctx, workspaceID)
	if err != nil {
		// The optimistic-persist arm (§1.3a): a board whose target pod is
		// suspended must still be plannable offline; an unreachable
		// catalog is transient, and the stale fallback is the net.
		slog.WarnContext(ctx, "board: model ref stored unvalidated — workspace catalog unreadable",
			"workspace", workspaceID, "ref", raw, "error", err.Error())
		return raw, nil
	}
	qualified, hit := qualifyModelRef(ref, entries)
	if !hit {
		detail := fmt.Sprintf("model reference %q does not resolve in this workspace's model catalog", raw)
		if sugg := closestModelRefs(ref, entries, 3); len(sugg) > 0 {
			detail += " — did you mean: " + strings.Join(sugg, ", ") + "?"
		}
		return "", &GuardError{Code: GuardInput, Detail: detail}
	}
	return qualified.String(), nil
}

// closestModelRefs builds the did-you-mean list (§4): bounded to n,
// best-first over the catalog (the suggestTop3 discipline — bounded
// edit distance, stable order), workspace-scoped by construction (the
// suggestions come from the caller's own catalog). The comparison
// scores the ref's OWN shape — a bare request scores against the
// catalog's bare ids (a provider prefix would dwarf every distance),
// a qualified request against the qualified form — while the OUTPUT
// always renders the qualified form (qualified refs are preferred; the
// remedy is always the storable shape).
func closestModelRefs(ref ModelRef, catalog []ModelCatalogEntry, n int) []string {
	if n <= 0 || len(catalog) == 0 || ref.ID == "" {
		return nil
	}
	type scored struct {
		qualified string
		dist      int
	}
	var hits []scored
	for _, e := range catalog {
		if e.ID == "" {
			continue
		}
		needle, candidate := ref.ID, e.ID
		if ref.Provider != "" {
			needle, candidate = ref.String(), ModelRef{Provider: e.Provider, ID: e.ID}.String()
		}
		d := suggestCandidateScore(needle, candidate)
		if d > suggestMaxEdits {
			continue
		}
		hits = append(hits, scored{qualified: ModelRef{Provider: e.Provider, ID: e.ID}.String(), dist: d})
	}
	// Stable best-first (fewer edits first; insertion order breaks ties)
	// — the suggestTop3 ordering.
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && hits[j].dist < hits[j-1].dist; j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
	if len(hits) > n {
		hits = hits[:n]
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.qualified)
	}
	return out
}

// --- The resolution service surface (design 0077 §3) --------------------------
//
// The ONLY callers of the pure chain: the read-edge decoration and the
// claim attach. Resolution NEVER happens in handlers/agentd — the board
// service renders; the wire carries.

// modelBatch carries one CALL's shared chain inputs (the §3 load
// discipline): the project row and its decoded config override are
// resolved/decoded ONCE per list, the epic rows ONCE per DISTINCT epic
// — the reads.go r2 N+1 fix's pattern. A zero batch (or a nil project
// inside one) degrades honestly: the walk resolves whatever level it
// can reach and renders absence for the rest, never a fabricated
// default.
type modelBatch struct {
	project      *Project           // the call's shared project row (nil = unreachable)
	projectModel *string            // the decoded config-key override (lazy, once per call)
	creatorModel *string            // the project row's creator snapshot (lazy, once per call)
	decoded      bool               // the project-level decode happened
	epicModels   map[string]*string // epicID → the epic's own override (presence = resolved; nil value = resolved-empty or failed)
	epicStatuses map[string]string  // epicID → epics.status for the waiting-gate read ("" = read failed)
	// fairShare is the project's fair_share answer (design 0082 S3),
	// resolved at most once per call: one owner census per list, not
	// one per ready row.
	fairShareDone bool
	fairShareWhy  string
}

// epicStatus reads one epic's status ONCE per call (a list's distinct
// epics, the §3 load discipline). A failed read answers "" and is
// logged: the waiting gate then skips its epic arm rather than invent
// a reason.
func (b *modelBatch) epicStatus(ctx context.Context, s *Service, epicID string) string {
	if epicID == "" {
		return ""
	}
	if st, ok := b.epicStatuses[epicID]; ok {
		return st
	}
	if b.epicStatuses == nil {
		b.epicStatuses = map[string]string{}
	}
	var st string
	if err := s.q().QueryRow(ctx, `SELECT status FROM epics WHERE id=$1`, epicID).Scan(&st); err != nil {
		slog.WarnContext(ctx, "board: epic status read failed (waiting_on epic arm skipped)",
			"epic_id", epicID, "error", err.Error())
		st = ""
	}
	b.epicStatuses[epicID] = st
	return st
}

// modelBatchFor opens one call's batch over a shared project row (a
// list's already-resolved proj — one read for the whole call).
func (s *Service) modelBatchFor(p *Project) *modelBatch {
	return &modelBatch{project: p}
}

// decodeProject resolves the batch's project-level facts ONCE (the
// config-key override + the creator snapshot). A decode failure
// degrades to nil levels (the honest unknown), never a fabricated
// default.
func (b *modelBatch) decodeProject(ctx context.Context, s *Service) {
	if b.decoded {
		return
	}
	b.decoded = true
	if b.project == nil {
		return
	}
	ov, err := s.decodeProjectOverrides(ctx, b.project.ID)
	if err != nil {
		slog.WarnContext(ctx, "board: project config decode failed (model resolution degraded)",
			"project", b.project.ID, "error", err.Error())
		return
	}
	b.projectModel = ov.Model
	if b.project.CreatorModelRef != "" {
		b.creatorModel = &b.project.CreatorModelRef
	}
}

// epicModelFor resolves one epic's OWN override — per DISTINCT epic
// within the batch (one row read per distinct epic per call), fresh on
// a nil batch. A failed resolve degrades to nil (with a warn, once).
func (s *Service) epicModelFor(ctx context.Context, epicID string, b *modelBatch) *string {
	if s.store == nil || s.store.pool == nil {
		return nil // pool-less Service: the epic level degrades honestly
	}
	if b == nil {
		e, err := s.store.resolveEpic(ctx, s.q(), "", epicID)
		if err != nil {
			slog.WarnContext(ctx, "board: epic resolve failed (model resolution degraded)",
				"epic", epicID, "error", err.Error())
			return nil
		}
		return modelStrPtr(e.Model)
	}
	if b.epicModels == nil {
		b.epicModels = map[string]*string{}
	}
	if v, ok := b.epicModels[epicID]; ok {
		return v // presence = resolved (nil value = resolved-empty or degraded)
	}
	e, err := s.store.resolveEpic(ctx, s.q(), "", epicID)
	if err != nil {
		slog.WarnContext(ctx, "board: epic resolve failed (model resolution degraded)",
			"epic", epicID, "error", err.Error())
		b.epicModels[epicID] = nil
		return nil
	}
	m := modelStrPtr(e.Model)
	b.epicModels[epicID] = m
	return m
}

// modelStrPtr is the chain-walk's present-value helper: the empty
// string is honest absence at the walk (the tri-state's CLEAR value
// never wins), anything else rides.
func modelStrPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// qualifyResolved normalizes one winner against the workspace's TTL-
// cached catalog when it is readable: a bare winner qualifies through
// the first-claiming provider (§2.3 — qualification happens at
// RESOLUTION, never at storage); an unreadable catalog renders
// as-stored (the honest unknown). A readable-catalog miss renders the
// stored form — the stale stamp (the caller's next step) carries the
// advisory.
func (s *Service) qualifyResolved(ctx context.Context, workspaceID string, rm *ResolvedModel) *ResolvedModel {
	if rm == nil {
		return nil
	}
	entries, readable := s.workspaceModelCatalogCached(ctx, workspaceID)
	if !readable {
		return rm
	}
	if q, ok := qualifyModelRef(rm.Model, entries); ok {
		rm.Model = q
	}
	return rm
}

// ResolveTaskModel resolves one task's effective model — the chain
// story → epic → project config → creator snapshot, fresh per call
// (the GetTask shape). nil when no level carries a value (honest
// absence: the dispatch then carries no model key).
func (s *Service) ResolveTaskModel(ctx context.Context, t *Task) *ResolvedModel {
	if t == nil {
		return nil
	}
	return s.resolveTaskModel(ctx, t, nil)
}

// resolveTaskModel is the batched walk: a non-nil batch shares the
// call's project decode and per-distinct-epic reads (the list shape).
func (s *Service) resolveTaskModel(ctx context.Context, t *Task, b *modelBatch) *ResolvedModel {
	if t == nil {
		return nil
	}
	var epicModel *string
	if t.EpicID != "" {
		epicModel = s.epicModelFor(ctx, t.EpicID, b)
	}
	var projectModel, creatorModel *string
	var workspaceID string
	if b == nil {
		// Fresh per-call resolution (GetTask / claimModelFor): one
		// project read + one config decode for this task. A pool-less
		// Service (the zero-value construction — unit tests, and any
		// future un-wired consumer) degrades honestly to the task
		// level alone.
		if s.store != nil && s.store.pool != nil {
			if p, err := s.store.resolveProject(ctx, s.q(), "", t.ProjectID); err == nil {
				pb := s.modelBatchFor(p)
				pb.decodeProject(ctx, s)
				projectModel, creatorModel, workspaceID = pb.projectModel, pb.creatorModel, p.TargetWorkspaceID
			} else {
				slog.WarnContext(ctx, "board: project resolve failed (model resolution degraded)",
					"project", t.ProjectID, "error", err.Error())
			}
		}
	} else {
		b.decodeProject(ctx, s)
		projectModel, creatorModel = b.projectModel, b.creatorModel
		if b.project != nil {
			workspaceID = b.project.TargetWorkspaceID
		}
	}
	rm := resolveModelRef(modelStrPtr(t.Model), epicModel, projectModel, creatorModel)
	return s.qualifyResolved(ctx, workspaceID, rm)
}

// ResolveEpicModel resolves one epic's effective model — the chain
// epic → project config → creator snapshot (epic reads + wrap-up rows;
// an epic's walk never consults a task level).
func (s *Service) ResolveEpicModel(ctx context.Context, e *Epic) *ResolvedModel {
	if e == nil {
		return nil
	}
	if s.store == nil || s.store.pool == nil {
		// Pool-less Service: the project levels degrade honestly.
		return resolveModelRef(nil, modelStrPtr(e.Model), nil, nil)
	}
	p, err := s.store.resolveProject(ctx, s.q(), "", e.ProjectID)
	if err != nil {
		slog.WarnContext(ctx, "board: project resolve failed (model resolution degraded)",
			"project", e.ProjectID, "error", err.Error())
		return resolveModelRef(nil, modelStrPtr(e.Model), nil, nil)
	}
	return s.resolveEpicModelWith(ctx, e, p)
}

// resolveEpicModelWith walks one epic's chain over a resolved project
// row (the decorate pass's shape — the project is already at hand).
func (s *Service) resolveEpicModelWith(ctx context.Context, e *Epic, p *Project) *ResolvedModel {
	if e == nil {
		return nil
	}
	return s.resolveEpicModelBatched(ctx, e, s.modelBatchFor(p))
}

// resolveEpicModelBatched is the batch-shared walk (a list's shared
// batch carries the project decode for the whole call).
func (s *Service) resolveEpicModelBatched(ctx context.Context, e *Epic, b *modelBatch) *ResolvedModel {
	if e == nil || b == nil {
		return nil
	}
	b.decodeProject(ctx, s)
	// An epic's walk occupies the EPIC slot (source "epic") — the chain
	// for an epic never consults a task level (§3).
	rm := resolveModelRef(nil, modelStrPtr(e.Model), b.projectModel, b.creatorModel)
	var workspaceID string
	if b.project != nil {
		workspaceID = b.project.TargetWorkspaceID
	}
	return s.qualifyResolved(ctx, workspaceID, rm)
}

// claimModelFor resolves the model chain for one claim's task and
// live-checks the winner against the workspace catalog THROUGH the
// fresh seam (§6: the application points are the fallback authority —
// a fresh consult, never the read cache). HIT ⇒ the qualified ref +
// the chain source (the design's §5.1 attach pair: the claim carries
// BOTH — ModelSource names the level that supplied the APPLIED ref).
// MISS ⇒ (nil, "") — the dispatch then carries NO model key (the
// harness applies its own default) and the loud WARN names the stale
// ref and the story; the read edge's model_stale stamp shows the same
// story. Catalog UNREADABLE at application ⇒ the resolved ref VERBATIM
// (optimistic — the set-time validation already ran; a readable-catalog
// miss is the stale class, an unreadable one is not). The claim/spawn
// attach consumes this (design 0077 §5.1 — the application lane's
// engine.go wiring); a nil here is byte-identical dispatch (today's
// semantics).
func (s *Service) claimModelFor(ctx context.Context, claim *Claim) (*ModelRef, string) {
	if claim == nil || claim.Task == nil {
		return nil, ""
	}
	rm := s.resolveTaskModel(ctx, claim.Task, nil)
	if rm == nil {
		return nil, ""
	}
	entries, err := s.modelCatalogFresh(ctx, claim.WorkspaceID)
	if err != nil {
		return &rm.Model, rm.Source
	}
	q, ok := qualifyModelRef(rm.Model, entries)
	if !ok {
		slog.WarnContext(ctx,
			"board: model ref "+rm.Model.String()+" stale for "+claim.Task.ShortID+" — falling back to the workspace default",
			"ref", rm.Model.String(), "source", rm.Source,
			"task", claim.Task.ShortID, "workspace", claim.WorkspaceID)
		return nil, ""
	}
	return &q, rm.Source
}

// ReentryModelFor resolves one task's APPLICATION ref for the
// existing-session arms (design 0077 §5.2 — the bounce re-dispatch and
// the pending-input resume): the SAME authority the spawn attach
// applies (claimModelFor — the chain walk + the §6 fresh-catalog
// check). nil = no model level in the chain OR the stale fallback (the
// workspace default applies — the re-entry switch never fires for it;
// the read edge's model_stale stamp shows the miss). The app concrete
// consumes this through its narrow resolve seam; resolution never
// leaves pkg/board (design §3's one-authority rule).
//
// FAILURES ERROR UP (design §5.2's "failure: error up" arm): a task
// that cannot be resolved, a project that cannot be resolved (the
// workspace the §6 fresh consult needs), or a store-less service all
// return an error — the caller (SwitchBeforeDelivery) errors up and
// the re-entry arms take their fallbacks (the bounce spawns fresh, the
// resume skips). NEVER a silent nil that would deliver/re-arm without
// the story's model — a swallowed resolve failure is exactly the
// silent mismatch this seam exists to kill. The only nil-with-nil
// arms are the DESIGN-PINNED application behavior claimModelFor owns:
// the empty chain (no model level) and the §6 stale fallback (the
// workspace default); the catalog-unreadable arm stays the pinned
// optimistic verbatim ref.
func (s *Service) ReentryModelFor(ctx context.Context, taskIDOrShort string) (*ModelRef, error) {
	if s == nil || s.store == nil || s.store.pool == nil {
		return nil, errors.New("board: re-entry model resolve: no store wired (a switch without the resolution authority would fabricate)")
	}
	t, err := s.store.resolveTask(ctx, s.q(), "", taskIDOrShort)
	if err != nil {
		slog.WarnContext(ctx, "board: re-entry model resolve failed — the caller errors up (the arms take their fallbacks)",
			"task", taskIDOrShort, "error", err.Error())
		return nil, fmt.Errorf("board: re-entry model resolve for %s: %w", taskIDOrShort, err)
	}
	p, perr := s.store.resolveProject(ctx, s.q(), "", t.ProjectID)
	if perr != nil {
		// The workspace row feeds the §6 fresh-catalog consult — without
		// it the stale check cannot run and the ref would ride VERBATIM
		// un-checked (the silent-mismatch class). Error up.
		slog.WarnContext(ctx, "board: re-entry project resolve failed — the caller errors up (no un-checked ref)",
			"task", taskIDOrShort, "project", t.ProjectID, "error", perr.Error())
		return nil, fmt.Errorf("board: re-entry project resolve for %s: %w", t.ProjectID, perr)
	}
	ref, _ := s.claimModelFor(ctx, &Claim{WorkspaceID: p.TargetWorkspaceID, Task: t})
	return ref, nil
}

// --- Read-edge decoration (design 0077 §6/§7.1) -------------------------------

// decorateTaskModel attaches the read-edge model fields to one task:
// the resolved chain render (Task.ResolvedModel) and the live-catalog
// stale advisory (Task.ModelStale). b shares the call's batched inputs
// (one project decode + per-distinct-epic reads per list; one catalog
// consult per workspace per call). NEVER stored, never denormalized —
// a property of NOW, re-derived at every read (the assignee_busy
// class).
func (s *Service) decorateTaskModel(ctx context.Context, t *Task, b *modelBatch) {
	if t == nil {
		return
	}
	t.ResolvedModel = s.resolveTaskModel(ctx, t, b)
	var workspaceID string
	if b != nil && b.project != nil {
		workspaceID = b.project.TargetWorkspaceID
	}
	s.stampModelStale(ctx, workspaceID, t)
}

// stampModelStale is the §6 read-edge advisory: a resolved ref that
// MISSES the (readable, TTL-cached) workspace catalog stamps
// Task.ModelStale. The honest-unknown arms never stamp: no resolved
// ref, an unreachable workspace, an unreadable catalog. Never stored,
// never gates behavior — observability only (the archived_set_stale
// class); the fallback authority is the application point (§6).
func (s *Service) stampModelStale(ctx context.Context, workspaceID string, t *Task) {
	if t == nil || t.ResolvedModel == nil {
		return // no resolved ref ⇒ never stamped
	}
	if workspaceID == "" {
		return
	}
	entries, readable := s.workspaceModelCatalogCached(ctx, workspaceID)
	if !readable {
		return // catalog unreadable ⇒ NO stamp — the honest unknown
	}
	if _, ok := qualifyModelRef(t.ResolvedModel.Model, entries); !ok {
		t.ModelStale = true
	}
}

// decorateEpicModel attaches the epic's read-edge chain render (source
// epic | project | creator) over a resolved project row.
func (s *Service) decorateEpicModel(ctx context.Context, e *Epic, p *Project) {
	if e == nil {
		return
	}
	e.ResolvedModel = s.resolveEpicModelWith(ctx, e, p)
}

// ModelRef is one model reference in the harness-agnostic currency the
// board layer stores and renders. It mirrors the ABI ModelRef's JSON
// shape ({id, provider}): ID is the model id, Provider the owning
// provider (empty for a BARE flat id whose provider was never
// qualified — the catalog may be unreachable at capture; qualification
// then happens at resolution time, never at storage).
type ModelRef struct {
	ID       string `json:"id"`
	Provider string `json:"provider,omitempty"`
}

// String renders the persisted-selection form: "provider/model" when a
// provider rides the ref, the bare flat id when it does not. The split
// convention is always on the FIRST "/" (the models_handler convention:
// "a/b/c" = provider a, model b/c) — one encoding everywhere, the
// workspace CRD's defaultModel shape.
func (m ModelRef) String() string {
	if m.Provider == "" {
		return m.ID
	}
	return m.Provider + "/" + m.ID
}

// ModelRefMax bounds one stored model ref (the PersonaRoleIDMax
// discipline: a cap on the stored text field — the config key value,
// the story's model_ref, the epic's model_ref, and the creator
// snapshot all carry the same text shape and ride the same cap). A
// qualified ref is short and opaque — a provider slug, a slash, and a
// model id, never a prompt.
const ModelRefMax = 256

// SessionModelReader resolves one live session's current model — the
// authority the creator snapshot's single writer consults ONCE at
// project create (design 0077 §2.3, R1: snapshot, not live-follow).
// A nil answer (nil seam, empty session, an unreadable session, a
// cold pod) is the honest-absence posture: the snapshot column stores
// NULL, never a fabricated ref. Installed through
// WithSessionModelReader; nil (or absent) is the inert contract —
// today's semantics, every REST-created project stores NULL.
type SessionModelReader func(ctx context.Context, workspaceID, sessionID string) *ModelRef

// WithSessionModelReader installs the creator snapshot's read seam
// (the Service-option pattern; nil-inert). The app wires the concrete
// adapter read (the harness-agnostic dedicated MODEL read — design
// 0077 §2.3); the storage layer only defines the seam.
func WithSessionModelReader(r SessionModelReader) Option {
	return func(s *Service) { s.sessionModelReader = r }
}

// validateModelRefText is the stored-text guard for the row columns
// (TaskInput.Model / EpicInput.Model): a ref must be non-empty (when
// PRESENT — nil and "" are the tri-state's legal values), trim-aware,
// and ≤ ModelRefMax. Both the qualified and the bare flat form are
// admitted at the schema level — qualification against the workspace's
// model catalog is the resolution lane's service belt (design 0077
// §4), not the storage guard's.
func validateModelRefText(field, v string) error {
	return validateModelRefTextRemedy(field, v, "the empty string clears the override")
}

// validateBoardConfigModelText is the config-key arm of the same text
// guard: the config tier has NO clear-by-empty spelling — an unset key
// is ABSENT (REPLACE semantics; the validator itself refuses ""), so
// the refusal names omit-the-key. The shared guard's row-column remedy
// ("the empty string clears the override") told the config caller to
// clear with the very value this guard just refused — a remedy that
// fails again (review round 1's minor).
func validateBoardConfigModelText(field, v string) error {
	return validateModelRefTextRemedy(field, v, "an unset key is ABSENT — omit it to clear (REPLACE semantics)")
}

func validateModelRefTextRemedy(field, v, clearRemedy string) error {
	if strings.TrimSpace(v) == "" {
		return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("%s requires a non-empty model reference (a bare flat id or a qualified provider/model ref); %s", field, clearRemedy)}
	}
	if v != strings.TrimSpace(v) {
		return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("%s must not carry leading/trailing whitespace (got %q)", field, v)}
	}
	if len(v) > ModelRefMax {
		return &GuardError{Code: GuardInput, Detail: fmt.Sprintf("%s model reference exceeds %d characters", field, ModelRefMax)}
	}
	return nil
}
