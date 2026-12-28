package transport

import (
	"context"
	"net/http"

	"github.com/AlekseyLobanov/potampad/internal/access"
	"github.com/AlekseyLobanov/potampad/internal/collaboration"
	"github.com/AlekseyLobanov/potampad/internal/presence"
	"github.com/AlekseyLobanov/potampad/internal/storage"
	"github.com/gin-gonic/gin"
)

const (
	availabilityPath         = "/api/v1/rooms/:alias/availability"
	examStatePath            = "/api/v1/rooms/:alias/exam-state"
	admissionsPath           = "/api/v1/rooms/:alias/admissions"
	managementAdmissionsPath = managementRoomsPath + "/:id/admissions"
)

func (h *roomHTTP) availability(c *gin.Context) {
	result, err := h.service.Availability(c.Request.Context(), c.Param("alias"))
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) examState(c *gin.Context) {
	actor, ok := h.editActor(c, false)
	if !ok {
		return
	}
	result, err := h.service.ExamState(c.Request.Context(), actor)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, result)
}

func (h *roomHTTP) reviewerAdmissionIdentity(c *gin.Context, write bool) (context.Context, storage.Principal, string, bool) {
	actor, ok := h.editActor(c, write)
	if !ok {
		return nil, storage.Principal{}, "", false
	}
	account, err := h.service.Account(c.Request.Context(), actor.Alias, readCredential(c).raw)
	if err != nil {
		roomError(c, err)
		return nil, storage.Principal{}, "", false
	}
	if !account.Session.Rights.CanReview || (write && account.Session.Role != access.Reviewer) {
		roomError(c, access.ErrReviewerRequired)
		return nil, storage.Principal{}, "", false
	}
	return storage.WithReviewerCredential(c.Request.Context(), actor.Token), storage.Principal{Kind: storage.PrincipalReviewer, ID: account.Session.ID}, account.Room.ID, true
}

func (h *roomHTTP) listAdmissions(c *gin.Context) {
	ctx, actor, id, ok := h.reviewerAdmissionIdentity(c, false)
	if !ok {
		return
	}
	h.writeAdmissions(ctx, c, actor, id, roomError)
}

func (h *roomHTTP) revokeAdmission(c *gin.Context) {
	ctx, actor, id, ok := h.reviewerAdmissionIdentity(c, true)
	if !ok {
		return
	}
	if err := h.service.RevokeAdmission(ctx, actor, id, c.Param("participant_id")); err != nil {
		roomError(c, err)
		return
	}
	h.examChanged(c.Request.Context(), c.Param("alias"))
	c.Header("Cache-Control", noStore)
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) writeAdmissions(ctx context.Context, c *gin.Context, actor storage.Principal, id string, onError func(*gin.Context, error)) {
	page, ok := classroomPage(c)
	if !ok {
		return
	}
	items, err := h.service.ListAdmissions(ctx, actor, id, page)
	if err != nil {
		onError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, admissionPagePayload(items, page))
}

func admissionPagePayload(items []storage.Admission, page storage.ClassroomPage) gin.H {
	var next *string
	if len(items) == page.Limit {
		last := items[len(items)-2]
		cursor := storage.ClassroomCursor(last.AdmittedAt, last.ParticipantID)
		next = &cursor
		items = items[:len(items)-1]
	}
	return gin.H{classroomItems: items, classroomNextCursor: next}
}

func (h *managementHTTP) listAdmissions(c *gin.Context) {
	ctx, actor := classroomIdentity(c)
	h.writeAdmissions(ctx, c, actor, c.Param("id"), h.classroomError)
}

func (h *managementHTTP) revokeAdmission(c *gin.Context) {
	ctx, actor := classroomIdentity(c)
	if err := h.service.RevokeAdmission(ctx, actor, c.Param("id"), c.Param("participant_id")); err != nil {
		h.classroomError(c, err)
		return
	}
	if room, err := h.admin.GetManagedRoom(ctx, c.Param("id")); err == nil {
		h.examChanged(c.Request.Context(), room.Alias)
	}
	c.Header("Cache-Control", noStore)
	c.Status(http.StatusNoContent)
}

func (h *roomHTTP) examChanged(ctx context.Context, alias string) {
	state, err := h.service.Availability(ctx, alias)
	if err != nil || state.ProtocolVersion != collaboration.ClassroomProtocol {
		return
	}
	h.hub.Publish(alias, presence.Notice{ProtocolVersion: collaboration.ClassroomProtocol, Type: "exam.state_changed", Payload: struct{}{}})
	h.hub.Notify(alias)
}
