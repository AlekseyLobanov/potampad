package transport

import (
	"net/http"

	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

type groupReviewPatchRequest struct {
	metadataRequest
	BeginAt     storage.OptionalTime  `json:"begin_at"`
	EndAt       storage.OptionalTime  `json:"end_at"`
	TimeLimitMS storage.OptionalInt64 `json:"time_limit_ms"`
	MaxUsers    storage.OptionalInt64 `json:"max_users"`
}

func (r *groupReviewPatchRequest) UnmarshalJSON(raw []byte) error {
	type request groupReviewPatchRequest
	return decodeTemporalPatch(raw, (*request)(r))
}

func (r groupReviewPatchRequest) valid(c *gin.Context) bool {
	if !r.metadataRequest.valid(c) {
		return false
	}
	if *r.ExpectedVersion < 0 || (r.Title == nil && r.Notes == nil && !r.BeginAt.Set && !r.EndAt.Set && !r.TimeLimitMS.Set && !r.MaxUsers.Set) {
		writeAPIError(c, http.StatusBadRequest, invalidRequestCode, "Invalid patch")
		return false
	}
	return true
}

func (r groupReviewPatchRequest) groupPatch() storage.GroupReviewPatch {
	return storage.GroupReviewPatch{ExpectedVersion: *r.ExpectedVersion, Title: r.Title, Notes: r.Notes, BeginAt: r.BeginAt, EndAt: r.EndAt, TimeLimitMS: r.TimeLimitMS, MaxUsers: r.MaxUsers}
}
