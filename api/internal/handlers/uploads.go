// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/lenaxia/llmsafespaces/api/internal/services/metrics"
	"github.com/lenaxia/llmsafespaces/pkg/agent/systemnotices"
	"github.com/lenaxia/llmsafespaces/pkg/agentd"
	v1 "github.com/lenaxia/llmsafespaces/pkg/apis/llmsafespaces/v1"
	"github.com/lenaxia/llmsafespaces/pkg/settings"
)

// Epic 68 US-68.2 — POST /api/v1/workspaces/:id/uploads.
//
// Streaming multipart upload that forwards the single "file" part to the
// workspace pod's agentd user-mux endpoint (PUT /v1/files on :4097, US-68.1)
// under Basic auth. Gate order is the D16 contract: auth/access (middleware)
// → phase (Active only) → disk (critical ratio) → cap. The file part is
// NEVER buffered: it is piped from the client's multipart stream straight
// into the agentd request body inside a cap+1 LimitReader envelope, so a
// chunked overrun aborts the upstream request mid-stream. Client
// disconnects propagate via the request context (the agentd request is a
// context child, and its body is an io.Pipe the copy goroutine closes with
// the failure).

const (
	uploadFileFieldName = "file"
	// uploadEnvelopeAllowance covers multipart framing (preamble,
	// boundaries, part headers, disposition with a max-length filename) so
	// a file of exactly the cap is not locally rejected for its envelope.
	uploadEnvelopeAllowance = int64(64 * 1024)
	defaultUploadMaxBytes   = int64(25 << 20)
	// defaultUploadStreamTimeout mirrors agentd's own body deadline
	// (defaultUploadBodyTimeout, 5 min): the API hop must not abort a body
	// agentd would still accept. The sibling 5 s JSON-POST convention
	// (agentpush, agent reload) does not fit a 25 MiB stream.
	defaultUploadStreamTimeout = 5 * time.Minute
	uploadResponseReadCap      = int64(64 * 1024)
	uploadNonFileFieldDrainCap = int64(1 << 20)
	uploadPostScanDrainCap     = int64(1 << 20)
)

const (
	uploadReasonSuccess   = "success"
	uploadReasonCap       = "cap"
	uploadReasonPhase     = "phase"
	uploadReasonDisk      = "disk"
	uploadReasonAgentdErr = "agentd_error"
	// Design 0060 §4.6 (§9 PR 3): the widened reason enum. The staging
	// classes label agentd's forwarded 507/429/504 outcomes 1:1
	// (staging_full/staging_busy/staging_write_error/apply_timeout/
	// apply_rejected/dest_disk_full); invalid_declared_length labels the
	// API-generated 411 on undeclared client bodies. agentd_error stays
	// the true remainder — including a forwarded 507 whose body carries
	// no recognizable reason.
	uploadReasonStagingFull     = "staging_full"
	uploadReasonStagingBusy     = "staging_busy"
	uploadReasonStagingWriteErr = "staging_write_error"
	uploadReasonApplyTimeout    = "apply_timeout"
	uploadReasonApplyRejected   = "apply_rejected"
	uploadReasonDestDiskFull    = "dest_disk_full"
	uploadReasonInvalidDeclared = "invalid_declared_length"
)

var (
	errUploadNoFilePart        = errors.New(`multipart body must contain a file part named "file"`)
	errUploadMultipleFileParts = errors.New(`multipart body must contain exactly one file part named "file"`)
	errUploadEmptyFilename     = errors.New("file part has an empty or invalid filename")
	errUploadMalformedBody     = errors.New("malformed multipart body")
	errUploadOverCap           = errors.New("upload exceeds size cap")
)

// errUploadStoppedAfterResponse is the deliberate post-response stop of
// the client-body copy goroutine (see forwardUploadToAgentd): the agentd
// response is authoritative, and a live body reader would withhold this
// request's own response server-side.
var errUploadStoppedAfterResponse = errors.New("upload body streaming stopped after response")

// uploadForwardError is the typed classification of a failed agentd
// dispatch: the HTTP status to emit, the metric reason, and a
// public-safe message (agentd internals never leak).
type uploadForwardError struct {
	status int
	reason string
	public string
}

func (e *uploadForwardError) Error() string { return e.public }

// UploadSettingsReader is the slice of *settings.InstanceService the
// upload route needs (S8): uploads.maxBytes / uploads.timeoutMs, read per
// request so an admin change binds on the next upload.
type UploadSettingsReader interface {
	GetInt(ctx context.Context, key string) (int, error)
}

// SetUploadSettings installs the live upload-limit source. A nil
// *settings.InstanceService is normalized to "unset" (code defaults) so a
// typed-nil interface never reaches GetInt.
func (h *ProxyHandler) SetUploadSettings(s UploadSettingsReader) {
	if inst, ok := s.(*settings.InstanceService); ok && inst == nil {
		s = nil
	}
	h.uploadSettings = s
}

// SetUploadLimitsForTest overrides the per-request upload cap and agentd
// stream timeout. Zero values fall back to the settings/code defaults.
func (h *ProxyHandler) SetUploadLimitsForTest(maxBytes int64, streamTimeout time.Duration) {
	h.uploadMaxBytesOverride = maxBytes
	h.uploadStreamTimeoutOverride = streamTimeout
}

// uploadLimits is one request's effective cap and stream timeout,
// resolved once at the top of the handler so the local gate, the
// agentd-hop deadline, and the forwarded headers all use the same pair.
type uploadLimits struct {
	maxBytes      int64
	streamTimeout time.Duration
}

// resolveUploadLimits reads the live settings (S8). Precedence: test
// override > instance setting > code default. A settings read error, or a
// value outside the agentd-accepted range (the schema bounds; a stale DB
// row could predate them), falls back to the code default rather than
// failing the upload — the defaults are the bounded pre-S8 numbers.
func (h *ProxyHandler) resolveUploadLimits(ctx context.Context) uploadLimits {
	l := uploadLimits{maxBytes: defaultUploadMaxBytes, streamTimeout: defaultUploadStreamTimeout}
	if h.uploadSettings != nil {
		if v, err := h.uploadSettings.GetInt(ctx, settings.KeyUploadsMaxBytes.Name()); err != nil {
			h.logger.Warn("upload: uploads.maxBytes read failed — using the default", "error", err)
		} else if n := int64(v); n > 0 && n <= agentd.UploadMaxBytesCeiling {
			l.maxBytes = n
		}
		if v, err := h.uploadSettings.GetInt(ctx, settings.KeyUploadsTimeoutMs.Name()); err != nil {
			h.logger.Warn("upload: uploads.timeoutMs read failed — using the default", "error", err)
		} else if ms := int64(v); ms >= agentd.UploadTimeoutMsFloor && ms <= agentd.UploadTimeoutMsCeiling {
			l.streamTimeout = time.Duration(ms) * time.Millisecond
		}
	}
	if h.uploadMaxBytesOverride > 0 {
		l.maxBytes = h.uploadMaxBytesOverride
	}
	if h.uploadStreamTimeoutOverride > 0 {
		l.streamTimeout = h.uploadStreamTimeoutOverride
	}
	return l
}

// uploadDrainDeadline bounds the post-response drain of an unread
// request-body remainder. A var for the stalled-sender regression
// pin; the deadline engages through the middleware capture layers via
// BodyCaptureWriter.Unwrap. The bound's scope, precisely: it caps THIS
// handler's drain read. Two adjacent waits are bounded elsewhere — a
// stalled sender that supplied < net/http's 256KiB post-handler
// discard of the AGENTD hop can hold forwardUploadToAgentd's Do()
// until uploadStreamTimeout (the hop's ctx bound, pre-existing and
// strictly tighter than the pre-#1607 indefinite ReadAll), and the
// server's own post-handler discard escapes via closeAfterReply when
// the chain closes the body (the fired deadline surviving the drain
// is the backstop — see the drain below).
var uploadDrainDeadline = 10 * time.Second

// countingBody counts the bytes the upload route consumes, so the
// post-response drain knows the unread remainder exactly.
type countingBody struct {
	io.ReadCloser
	n int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	return n, err
}

// scheduleUploadBodyDrain arms the early-response body drain for the
// uploads route (#1607 follow-on; nightlies 36758872210/36766849622):
// several responses on this route fire BEFORE the client's declared
// body is consumed — the local gates (409/413/415/507), the 411
// declared-length gate, and agentd's at-Admit refusals (507/429) which
// now arrive MID-STREAM now that the middleware body capture is
// bounded (pre-#1607, the unbounded io.ReadAll accidentally consumed
// every body before any response existed). A server closing with
// unread receive-buffer bytes emits RST — clobbering the in-flight
// response (the nightlies' curl 000s) and choking shared transports
// (the e2e port-forward tunnel died, taking every later request on the
// step with it). The drain discards the remainder memory-free, bounded
// by the declared ContentLength (itself bounded by the cap gate) and
// by uploadDrainDeadline for stalled senders. The caller MUST defer
// the returned closure: `defer scheduleUploadBodyDrain(c)()` — the
// wrap happens at call time, the drain at handler return.
func scheduleUploadBodyDrain(c *gin.Context) func() {
	if c.Request.ContentLength <= 0 || c.Request.Body == nil {
		return func() {}
	}
	ctr := &countingBody{ReadCloser: c.Request.Body}
	c.Request.Body = ctr
	return func() {
		remaining := c.Request.ContentLength - ctr.n
		if remaining <= 0 {
			return
		}
		// Drain BEFORE any flush: the server's response machinery
		// coordinates with the request-body stream (an explicit flush
		// with the body mid-flight blocks server-side until the client
		// unblocks it — pinned at the #1608 review's stall pin). With
		// the remainder discarded first, the chain's normal flush
		// delivers the response on the proven clean-exchange path.
		rc := http.NewResponseController(c.Writer)
		deadlineArmed := rc.SetReadDeadline(time.Now().Add(uploadDrainDeadline)) == nil
		_, drainErr := io.CopyN(io.Discard, ctr, remaining)
		if deadlineArmed && drainErr == nil {
			// Reset ONLY on drain success. On timeout the FIRED deadline
			// must survive: the server's post-handler discard (bounded
			// 256KiB, on the serve goroutine) inherits the connection
			// deadline — resetting here would let a stalled sender block
			// it indefinitely and withhold this request's buffered
			// response (net/http's closeAfterReply escape fires on read
			// error). net/http clears read deadlines itself at idle
			// entry, so a surviving fired deadline cannot bleed into a
			// reused connection's next request; resetting on success is
			// pure hygiene.
			_ = rc.SetReadDeadline(time.Time{})
		}
	}
}

// UploadFile handles POST /api/v1/workspaces/:id/uploads.
//
//	@Summary      Upload a file into the workspace
//	@Description  Streams a multipart/form-data file part to the workspace pod's agentd ingest endpoint; the file lands on the workspace PVC under /workspace/uploads/. Gates: workspace phase must be Active (409), disk usage below the critical threshold (507), body within the upload cap (413).
//	@Tags         workspaces
//	@Accept       multipart/form-data
//	@Produce      json
//	@Param        id   path string true "Workspace ID"
//	@Param        file formData file true "Single file part (field name \"file\")"
//	@Success      201 {object} agentd.FileUploadResponse
//	@Failure      400 {object} object{error=string} "malformed multipart body"
//	@Failure      401 {object} object{error=string} "authentication required"
//	@Failure      404 {object} object{error=string} "workspace not found"
//	@Failure      409 {object} object{error=string,phase=string} "workspace not Active"
//	@Failure      413 {object} object{error=string} "file exceeds size cap"
//	@Failure      415 {object} object{error=string} "content type must be multipart/form-data"
//	@Failure      502 {object} object{error=string} "workspace agent upload failed"
//	@Failure      504 {object} object{error=string} "workspace agent timed out"
//	@Failure      507 {object} object{error=string} "workspace disk is full"
//	@Router       /workspaces/{id}/uploads [post]
func (h *ProxyHandler) UploadFile(c *gin.Context) {
	defer scheduleUploadBodyDrain(c)()
	workspaceID := c.Param("id")
	if workspaceID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "workspace ID required"})
		return
	}

	workspace, ok := h.resolveWorkspaceCRDForUpload(c, workspaceID)
	if !ok {
		return
	}

	if workspace.Status.Phase != phaseActive || workspace.Status.PodIP == "" {
		metrics.RecordUploadRequest(uploadReasonPhase)
		c.JSON(http.StatusConflict, gin.H{
			"error": "workspace not active",
			"phase": workspace.Status.Phase,
		})
		return
	}

	_, criticalThreshold := systemnotices.Thresholds()
	if diskPressureRatio(workspace.Status.DiskUsedBytes, workspace.Status.DiskTotalBytes) >= criticalThreshold {
		metrics.RecordUploadRequest(uploadReasonDisk)
		c.JSON(http.StatusInsufficientStorage, gin.H{"error": "workspace disk is full"})
		return
	}

	limits := h.resolveUploadLimits(c.Request.Context())
	cap := limits.maxBytes
	if c.Request.ContentLength > cap+uploadEnvelopeAllowance {
		metrics.RecordUploadRequest(uploadReasonCap)
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request exceeds upload size cap"})
		return
	}

	mediaType, params, err := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "content type must be multipart/form-data"})
		return
	}

	mr := multipart.NewReader(c.Request.Body, params["boundary"])
	filePart, filename, err := locateUploadFilePart(mr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Design 0060 §4.1: reservation-before-acceptance needs the body
	// size BEFORE streaming, so an undeclared (chunked) client body is
	// rejected up front — the composer's sized FormData always declares.
	if c.Request.ContentLength < 0 {
		metrics.RecordUploadRequest(uploadReasonInvalidDeclared)
		c.JSON(http.StatusLengthRequired, gin.H{
			"error":  "declared body length required",
			"reason": uploadReasonInvalidDeclared,
		})
		return
	}

	password, err := h.getPassword(c.Request.Context(), workspaceID)
	if err != nil {
		h.logger.Error("upload: failed to get workspace password", err, "workspaceID", workspaceID)
		metrics.RecordUploadRequest(uploadReasonAgentdErr)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to retrieve workspace credentials"})
		return
	}

	resp, fwdErr := h.forwardUploadToAgentd(c.Request.Context(), c.Writer, workspace.Status.PodIP, filename, password, filePart, limits, c.Request.ContentLength)
	if fwdErr != nil {
		metrics.RecordUploadRequest(fwdErr.reason)
		c.JSON(fwdErr.status, gin.H{"error": fwdErr.public})
		return
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusCreated:
		var uploaded agentd.FileUploadResponse
		if err := json.NewDecoder(io.LimitReader(resp.Body, uploadResponseReadCap)).Decode(&uploaded); err != nil {
			h.logger.Warn("upload: agentd response undecodable", "workspaceID", workspaceID, "status", resp.StatusCode)
			metrics.RecordUploadRequest(uploadReasonAgentdErr)
			c.JSON(http.StatusBadGateway, gin.H{"error": "workspace agent returned an invalid response"})
			return
		}
		if err := rejectExtraUploadFileParts(mr); err != nil {
			h.logger.Warn("upload: client sent multiple file parts", "workspaceID", workspaceID)
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		metrics.RecordUploadRequest(uploadReasonSuccess)
		c.JSON(http.StatusCreated, uploaded)

	case http.StatusRequestEntityTooLarge:
		metrics.RecordUploadRequest(uploadReasonCap)
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "file exceeds size cap"})

	case http.StatusInsufficientStorage, http.StatusTooManyRequests, http.StatusGatewayTimeout:
		// Design 0060 §4.6 (§9 PR 3): agentd's staging/apply pressure
		// statuses forward VERBATIM — status and reason body untouched
		// (the 4xx admission-input rejections are deliberately absent:
		// the 411 is API-generated above; the 400 declared_length_
		// exceeded is direct-:4097-path only — the API pipes the
		// LimitReader'd part, so the declared bound always covers the
		// hop body). The body's reason field labels MY metrics; a
		// missing/unknown reason degrades to agentd_error, never a
		// response mutation.
		fwdBody, _ := io.ReadAll(io.LimitReader(resp.Body, forwardedReasonBodyCap))
		metrics.RecordUploadRequest(forwardedUploadReason(resp.StatusCode, fwdBody))
		h.logger.Warn("upload: agentd staging/apply pressure forwarded",
			"workspaceID", workspaceID, "status", resp.StatusCode, "reason", forwardedUploadReason(resp.StatusCode, fwdBody))
		c.Data(resp.StatusCode, "application/json", fwdBody)

	default:
		h.logger.Warn("upload: agentd rejected",
			"workspaceID", workspaceID, "status", resp.StatusCode)
		metrics.RecordUploadRequest(uploadReasonAgentdErr)
		c.JSON(http.StatusBadGateway, gin.H{"error": "workspace agent upload failed"})
	}
}

// resolveWorkspaceCRDForUpload mirrors the workspace resolution of
// resolveWorkspaceForAdapter: gin-context cache when present (tests),
// otherwise a K8s CRD get — a workspace deleted mid-request 404s here,
// before any agentd dial. (The transport this once mirrored is deleted,
// #828 final batch.)
func (h *ProxyHandler) resolveWorkspaceCRDForUpload(c *gin.Context, workspaceID string) (*v1.Workspace, bool) {
	if cached, exists := c.Get("workspace"); exists {
		if ws, ok := cached.(*v1.Workspace); ok && ws != nil {
			return ws, true
		}
	}
	v1Client, err := h.k8sClient.LlmsafespacesV1()
	if err != nil {
		h.logger.Error("Failed to get LLMSafespacesV1 client", err, "workspaceID", workspaceID)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
		return nil, false
	}
	workspace, err := v1Client.Workspaces(h.namespace).Get(c.Request.Context(), workspaceID, metav1.GetOptions{})
	if err != nil {
		h.logger.Error("Failed to get workspace CRD", err, "workspaceID", workspaceID)
		c.JSON(http.StatusNotFound, gin.H{"error": "workspace not found"})
		return nil, false
	}
	return workspace, true
}

// locateUploadFilePart walks the multipart stream, draining non-file form
// fields (U1.2.18), and returns the first part named "file" together with
// its sanitized filename (D9: API-side sanitization before forwarding).
// The part's body is NOT read — streaming starts later, straight into the
// agentd request.
func locateUploadFilePart(mr *multipart.Reader) (*multipart.Part, string, error) {
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, "", errUploadNoFilePart
		}
		if err != nil {
			return nil, "", fmt.Errorf("%w", errUploadMalformedBody)
		}
		if p.FormName() != uploadFileFieldName {
			_, _ = io.Copy(io.Discard, io.LimitReader(p, uploadNonFileFieldDrainCap))
			continue
		}
		filename, ok := agentd.SanitizeFilename(p.FileName())
		if !ok {
			return nil, "", errUploadEmptyFilename
		}
		return p, filename, nil
	}
}

// rejectExtraUploadFileParts scans the remainder of the multipart stream
// for additional "file" parts (U1.2.10). It runs after the agentd upload
// completed but before the client is acknowledged, so a two-file-part
// request is rejected 400; the already-stored first file becomes an orphan
// (accepted, D19-adjacent: retry-orphan semantics). The scan drains at
// most uploadPostScanDrainCap bytes — beyond that (or on any tail read
// error) the tail is ignored: the first file already succeeded and the
// tail is the client's problem.
func rejectExtraUploadFileParts(mr *multipart.Reader) error {
	drained := int64(0)
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return nil
		}
		if p.FormName() == uploadFileFieldName {
			return errUploadMultipleFileParts
		}
		n, _ := io.Copy(io.Discard, io.LimitReader(p, uploadNonFileFieldDrainCap))
		drained += n
		if drained >= uploadPostScanDrainCap {
			return nil
		}
	}
}

// forwardedReasonBodyCap bounds the reason body read on forwarded
// pressure statuses — the bodies are one-line JSON envelopes, never
// file content.
const forwardedReasonBodyCap = 4 << 10

// forwardedUploadReason maps a forwarded agentd status+body onto the
// API-side metrics enum (design 0060 §4.6). The 507 carries four
// distinct classes distinguished by the body's machine-readable reason
// field (the frozen agentd wire shapes); anything unrecognized degrades
// to agentd_error. 429 and 504 are unambiguous by status.
func forwardedUploadReason(status int, body []byte) string {
	switch status {
	case http.StatusTooManyRequests:
		return uploadReasonStagingBusy
	case http.StatusGatewayTimeout:
		return uploadReasonApplyTimeout
	case http.StatusInsufficientStorage:
		var parsed struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return uploadReasonAgentdErr
		}
		switch parsed.Reason {
		case "staging_full":
			return uploadReasonStagingFull
		case "staging_write_error":
			return uploadReasonStagingWriteErr
		case "apply_rejected":
			return uploadReasonApplyRejected
		case "dest_disk_full":
			return uploadReasonDestDiskFull
		default:
			return uploadReasonAgentdErr
		}
	default:
		return uploadReasonAgentdErr
	}
}

// forwardUploadToAgentd streams the file part into a PUT /v1/files request
// against the pod's agentd user mux. The body is an io.Pipe fed by a copy
// goroutine reading the (cap+1-limited) file part; over-cap truncation and
// mid-stream client failures close the pipe with an error, aborting the
// agentd request so no partial file survives (agentd removes its .tmp on
// any body error — US-68.1 D3).
func (h *ProxyHandler) forwardUploadToAgentd(
	ctx context.Context,
	w http.ResponseWriter,
	podIP, filename, password string,
	filePart *multipart.Part,
	limits uploadLimits,
	declaredBodyBytes int64,
) (*http.Response, *uploadForwardError) {
	cap := limits.maxBytes
	pr, pw := io.Pipe()
	limited := io.LimitReader(filePart, cap+1)

	type copyResult struct {
		n   int64
		err error
	}
	copyCh := make(chan copyResult, 1)
	go func() {
		n, err := io.Copy(pw, limited)
		if err == nil && n > cap {
			_ = pw.CloseWithError(errUploadOverCap)
			copyCh <- copyResult{n: n, err: errUploadOverCap}
			return
		}
		if err != nil {
			_ = pw.CloseWithError(err)
		} else {
			_ = pw.Close()
		}
		copyCh <- copyResult{n: n, err: err}
	}()

	query := url.Values{}
	query.Set("filename", filename)
	target := fmt.Sprintf("http://%s:%d/v1/files?%s", podIP, agentd.AgentdPort, query.Encode())

	upCtx, cancel := context.WithTimeout(ctx, limits.streamTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(upCtx, http.MethodPut, target, pr)
	if err != nil {
		cancel()
		_ = pr.CloseWithError(err)
		<-copyCh
		return nil, &uploadForwardError{
			status: http.StatusInternalServerError,
			reason: uploadReasonAgentdErr,
			public: "internal error",
		}
	}
	req.SetBasicAuth(agentd.AuthUsername, password)
	req.Header.Set("Content-Type", "application/octet-stream")
	// Design 0060 §4.1: the admission input for reservation-before-
	// acceptance. The API→agentd forward is chunked (no Content-Length),
	// so the client's declaration rides explicitly; agentd 411s without
	// it and caps its body read at the declared value.
	req.Header.Set("X-LLS-Declared-Body-Bytes", strconv.FormatInt(declaredBodyBytes, 10))
	// S8: the live limits ride the hop so agentd enforces the SAME
	// numbers the API just applied (one source of truth).
	req.Header.Set(agentd.UploadMaxBytesHeader, strconv.FormatInt(limits.maxBytes, 10))
	req.Header.Set(agentd.UploadTimeoutMsHeader, strconv.FormatInt(limits.streamTimeout.Milliseconds(), 10))

	// Do()'s return is bounded by upCtx (uploadStreamTimeout): agentd's
	// own server performs a bounded post-handler discard of THIS hop's
	// body, so a client that stalls after supplying < that bound can
	// hold Do() until the stream timeout (a pre-existing shape, tighter
	// than the pre-#1607 indefinite pre-handler ReadAll; named here so
	// the drain's deadline claim is not over-read).
	resp, err := h.httpClient.Do(req)
	if err != nil {
		cancel()
		_ = pr.CloseWithError(err)
		cr := <-copyCh
		if errors.Is(cr.err, errUploadOverCap) {
			return nil, &uploadForwardError{
				status: http.StatusRequestEntityTooLarge,
				reason: uploadReasonCap,
				public: "file exceeds size cap",
			}
		}
		if isUploadTimeout(err) {
			return nil, &uploadForwardError{
				status: http.StatusGatewayTimeout,
				reason: uploadReasonAgentdErr,
				public: "workspace agent timed out",
			}
		}
		return nil, &uploadForwardError{
			status: http.StatusBadGateway,
			reason: uploadReasonAgentdErr,
			public: "workspace agent unreachable",
		}
	}

	// The response is authoritative once received — but a still-live
	// body read WITHHOLDS it: the server's response-write coordination
	// waits while a request-body Read is in flight, and the copy
	// goroutine reads the CLIENT's stream (the bounded capture made it
	// live where pre-#1607 it read from memory). A stalled client
	// would pin this request's own refusal indefinitely. Arm the
	// connection read deadline FIRST — it fires the blocked read —
	// then close the pipe (any pending write errors instantly) and
	// join: the goroutine exits within the bound, the response write
	// proceeds, and UploadFile's drain re-arms and finally resets the
	// deadline. (The #1608 review's stall pin.)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(uploadDrainDeadline))
	_ = pr.CloseWithError(errUploadStoppedAfterResponse)
	cr := <-copyCh
	if errors.Is(cr.err, errUploadOverCap) {
		_ = resp.Body.Close()
		return nil, &uploadForwardError{
			status: http.StatusRequestEntityTooLarge,
			reason: uploadReasonCap,
			public: "file exceeds size cap",
		}
	}
	if cr.err != nil && !errors.Is(cr.err, errUploadStoppedAfterResponse) {
		// The copy failed after agentd already answered (e.g. agentd
		// responded early with a smaller cap and dropped the rest of
		// the body). agentd's status is authoritative for what landed
		// on disk — fall through and map it below. The deliberate
		// post-response stop is not a warning.
		h.logger.Warn("upload: body stream ended with error after agentd response", "error", cr.err.Error())
	}

	return resp, nil
}

// isUploadTimeout classifies transport errors produced by the per-request
// deadline (or the shared client's own timeout) for 504 mapping.
func isUploadTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return os.IsTimeout(err)
}
