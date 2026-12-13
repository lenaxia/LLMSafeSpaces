# Demo assets — the suspend/resume thesis on screen

Issue #2305 Phase 0. These are the repo's visual proof of the product's
core loop: **prompt → the agent works in its workspace → suspend →
resume → it remembers.** The sibling README embeds `demo.gif` above the
fold; this manifest is what each file shows and exactly how they are
reproduced.

| Asset | What it shows |
|-------|---------------|
| `demo.gif` | The full loop in ~21 s: a chat exchange with a visible, streaming assistant reply — the workspace is **suspended mid-turn** (banner: *billing-api is suspended*, the in-flight conversation frozen on screen) — then **resumed**, the turn completes, and both turns of session history are on screen. No empty states, no error banners. |
| `demo-chat.png` | The still at the chat beat: the seeded exchange plus the new prompt, the assistant streaming its reply mid-turn (the tool badge and streamed text visible). |
| `demo-suspended.png` | The still at the suspend beat: the suspend banner over the frozen conversation — the pod is parked, the conversation is not lost. |
| `demo-resumed.png` | The still at the resume beat: the banner is gone, the composer is live, and the resumed session shows **both** turns of history — the completed reply, the tool badge, everything. |

## Reproduce

```bash
# From the repo root (default: starts the frontend dev stack itself —
# npm ci when needed, Vite dev server on :5199, Playwright drives the
# UI and records the video, ffmpeg converts it to this GIF + stills):
bash scripts/capture-demo-assets.sh

# Against an already-running deployment instead of the dev stack
# (the run attaches to that origin; no dev server is started):
BASE_URL=https://your-deployment.example.com bash scripts/capture-demo-assets.sh
```

Env knobs: `CAPTURE_PORT` (dev-server port, default 5199), `ASSETS_DIR`
(default `docs/assets`), `GIF_FPS` / `GIF_WIDTH` (GIF budget levers), and
`VIDEO_IN` (re-encode an existing Playwright recording instead of
capturing — the GIF-tuning knob; the stills are not re-verified in that
mode because they come from a capture run).

The driving spec is `frontend/tests/e2e/demo-capture.spec.ts` under
`frontend/playwright.capture.config.ts` (the only Playwright config in
the repo with video recording enabled). The spec runs in two modes:
human-paced capture (`DEMO_CAPTURE=1`, what this script uses) and the
plain fast e2e mode the CI suite runs — in fast mode the same flow is
the regression pin for the suspend/resume UX (banner, lifecycle menu,
history surviving the round trip).

## What is real and what is stubbed (read this before embedding)

**The UI is the product; the data is illustrative.** These captures run
the repo's actual frontend (React 19 + Vite dev server) — every pixel of
chrome, chat rendering, streaming, the suspend banner, and the resume
flow is the real code. The **API is stubbed at the browser boundary**
(Playwright route interception in the spec, the `queue-resend.spec.ts`
precedent): the workspace `billing-api`, the session, the assistant
replies, and the suspend/resume lifecycle responses are fixtures, and
the SSE streams are emitted through a fetch patch so the reply
increments like a real turn.

This is **not** a live-cluster capture: no kind cluster, no Kubernetes,
no real pods were involved (the capture machine doesn't need docker,
kubectl, or helm). What the GIF *depicts* — suspend parks the pod while
the PVC keeps the workspace, resume brings it back with the session
history intact — is the behavior the platform's real-cluster suites pin:
`local/test.sh`'s step 8 asserts session-history persistence across a
real suspend/resume on kind, and `scripts/workspace-lifecycle-skew-e2e.sh`
carries the controller-tier lifecycle coverage. The capture exists so
that behavior is *visible*; those suites are what makes it *true*.
