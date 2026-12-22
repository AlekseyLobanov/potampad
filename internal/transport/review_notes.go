package transport

import (
	"net/http"

	"github.com/AlekseyLobanov/potampad/internal/history"
	"github.com/gin-gonic/gin"
)

func (h *roomHTTP) createReviewNote(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var input history.NoteCreate
	if !decodeRoomJSON(c, &input, false) {
		return
	}
	note, err := h.service.CreateReviewNote(c.Request.Context(), actor, input)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusCreated, note)
}

func (h *roomHTTP) updateReviewNote(c *gin.Context) {
	actor, ok := h.editActor(c, true)
	if !ok {
		return
	}
	var input history.NoteUpdate
	if !decodeRoomJSON(c, &input, false) {
		return
	}
	note, err := h.service.UpdateReviewNote(c.Request.Context(), actor, c.Param("id"), input)
	if err != nil {
		roomError(c, err)
		return
	}
	writeRoomJSON(c, http.StatusOK, note)
}
