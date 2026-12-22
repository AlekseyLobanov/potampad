package access

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"strings"
	"time"
)

const reviewerAlphabet = "23456789abcdefghijkmnpqrstuvwxyz"

const (
	OpenStatus        = "open"
	ClosedStatus      = "closed"
	MinReviewerLength = 20
	MaxReviewerLength = 128
	SessionLifetime   = 24 * time.Hour
)

var (
	ErrDisplayNameRequired = errors.New("display name required")
	ErrSessionRequired     = errors.New("room session required")
	ErrInvalidReviewer     = errors.New("invalid reviewer secret")
	ErrReviewerRequired    = errors.New("reviewer required")
	ErrAdmissionLocked     = errors.New("room is closed to new participants")
	ErrRoomClosed          = errors.New("room is closed")
	ErrClientForbidden     = errors.New("client does not belong to session participant")
)

type Role string

const (
	Participant Role = "participant"
	Reviewer    Role = "reviewer"
	Delegated   Role = "delegated_reviewer"
)

type Rights struct {
	CanEdit              bool `json:"can_edit"`
	CanReview            bool `json:"can_review"`
	CanClose             bool `json:"can_close"`
	CanIssueReviewerLink bool `json:"can_issue_reviewer_link"`
}

func (role Role) Rights(open bool) Rights {
	return Rights{
		CanEdit:              open && (role == Participant || role == Reviewer),
		CanReview:            role == Reviewer || role == Delegated,
		CanClose:             open && role == Reviewer,
		CanIssueReviewerLink: role == Reviewer,
	}
}

type Digest [sha256.Size]byte

func Hash(credential string) Digest {
	return sha256.Sum256([]byte(credential))
}

func SessionToken() string {
	return rand.Text()
}

func ValidReviewerSecret(value string) bool {
	if len(value) < MinReviewerLength || len(value) > MaxReviewerLength {
		return false
	}
	for i := range len(value) {
		if !strings.ContainsRune(reviewerAlphabet, rune(value[i])) {
			return false
		}
	}
	return true
}

// ReviewerSecret receives an already validated length from configuration.
func ReviewerSecret(length int) string {
	data := make([]byte, length)
	_, _ = rand.Read(data)
	// The alphabet has 32 characters, so each low-five-bit value is uniform.
	for i, value := range data {
		data[i] = reviewerAlphabet[int(value)%len(reviewerAlphabet)]
	}
	return string(data)
}

type Session struct {
	ID            string    `json:"-"`
	ParticipantID string    `json:"participant_id"`
	DisplayName   string    `json:"display_name"`
	Role          Role      `json:"role"`
	ExpiresAt     time.Time `json:"expires_at"`
	Rights        Rights    `json:"rights"`
	Token         string    `json:"token,omitempty"`
}
