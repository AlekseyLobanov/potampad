package transport

import (
	"errors"
	"net/http"
	"time"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/protection"
	"github.com/gin-gonic/gin"
)

const (
	roomsPath    = "/api/v1/rooms"
	createAction = "create"
	exportAction = "export"
)

const (
	proofHeader       = "X-PotamPad-Proof"
	challengePath     = "/api/v1/protection/challenge"
	roomChallengePath = "/api/v1/rooms/:alias/protection/challenge"
)

func (h *roomHTTP) adminContext(c *gin.Context) bool {
	if h.administrator == nil || c.GetHeader("Authorization") != "" {
		return false
	}
	for _, cookie := range c.Request.Cookies() {
		if cookie.Name == adminCookie && len(cookie.Value) <= maxTokenLength {
			if _, err := h.administrator.Session(cookie.Value, time.Now()); err == nil {
				return true
			}
		}
	}
	return false
}

func (h *roomHTTP) challenge(c *gin.Context) {
	c.Header("Cache-Control", noStore)
	credential := readCredential(c)
	if !h.allowMutation(c, credential.bearer) {
		return
	}
	var input struct {
		Action string `json:"action"`
		Alias  string `json:"alias,omitempty"`
	}
	if !decodeRoomJSON(c, &input, false) {
		return
	}
	if input.Action != createAction && input.Action != exportAction {
		writeAPIError(c, http.StatusBadRequest, "invalid_request", "Unknown proof operation")
		return
	}
	if alias := c.Param("alias"); alias != "" {
		if input.Action != exportAction {
			writeAPIError(c, http.StatusBadRequest, "invalid_request", "This challenge is for history export")
			return
		}
		input.Alias = alias
	}
	subject, required, ok := h.proofContext(c, input.Action, input.Alias)
	if !ok {
		return
	}
	if !required {
		writeRoomJSON(c, http.StatusOK, gin.H{"required": false})
		return
	}
	if decision := h.service.Limiter().Allow("challenge", c.ClientIP(), time.Now()); !decision.Allowed {
		roomError(c, decision.Err())
		return
	}
	challenge, err := h.pow.Issue(input.Action, subject, time.Now())
	if err != nil {
		proofError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, gin.H{"required": true, "challenge": challenge})
}

func (h *roomHTTP) proofContext(c *gin.Context, action, alias string) (string, bool, bool) {
	policy := h.protection()
	if action == createAction {
		return c.ClientIP(), policy.PoW.CreateEnabled && !h.adminContext(c), true
	}
	if !policy.PoW.ExportEnabled {
		return "", false, true
	}
	if alias == "" || len(alias) > 64 {
		writeAPIError(c, http.StatusBadRequest, "invalid_request", "Room alias is required")
		return "", false, false
	}
	state, err := h.service.Account(c.Request.Context(), alias, readCredential(c).raw)
	if err != nil {
		roomError(c, err)
		return "", false, false
	}
	if !state.Session.Rights.CanReview {
		roomError(c, access.ErrReviewerRequired)
		return "", false, false
	}
	return state.Room.ID + ":" + state.Session.ID, state.Session.Role != access.Delegated && !h.adminContext(c), true
}

func (h *roomHTTP) requireProof(c *gin.Context, action, alias string) bool {
	subject, required, ok := h.proofContext(c, action, alias)
	if !ok {
		return false
	}
	if !required {
		return true
	}
	if decision := h.service.Limiter().Allow("verify", subject, time.Now()); !decision.Allowed {
		roomError(c, decision.Err())
		return false
	}
	if err := h.pow.Verify(c.Request.Context(), action, subject, c.GetHeader(proofHeader), time.Now()); err != nil {
		proofError(c, err)
		return false
	}
	return true
}

func proofError(c *gin.Context, err error) {
	c.Header("Cache-Control", noStore)
	switch {
	case errors.Is(err, protection.ErrProofRequired):
		writeAPIError(c, http.StatusPreconditionRequired, "proof_required", "Verification is required")
	case errors.Is(err, protection.ErrProofExpired):
		writeAPIError(c, http.StatusConflict, "proof_expired", "Verification expired; please try again")
	case errors.Is(err, protection.ErrProofInvalid):
		writeAPIError(c, http.StatusBadRequest, "invalid_proof", "Verification is invalid; please try again")
	default:
		roomError(c, err)
	}
}
