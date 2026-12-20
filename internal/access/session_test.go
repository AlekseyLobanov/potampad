package access

import "testing"

func TestCredentials(t *testing.T) {
	secret := ReviewerSecret(MinReviewerLength)
	if !ValidReviewerSecret(secret) || ValidReviewerSecret("a") || ValidReviewerSecret("zzzzzzzzzzzzzzzzzzz0") {
		t.Fatal("reviewer secret format is inconsistent")
	}
	first, second := SessionToken(), SessionToken()
	if first == second || Hash(first) == Hash(second) {
		t.Fatal("session credential or digest is inconsistent")
	}
}

func TestRights(t *testing.T) {
	for _, tc := range []struct {
		role Role
		open bool
		want Rights
	}{
		{Participant, true, Rights{CanEdit: true}},
		{Participant, false, Rights{}},
		{Reviewer, true, Rights{true, true, true, true}},
		{Reviewer, false, Rights{false, true, false, true}},
		{Delegated, true, Rights{CanReview: true}},
	} {
		if got := tc.role.Rights(tc.open); got != tc.want {
			t.Fatalf("%s/%t: got %+v, want %+v", tc.role, tc.open, got, tc.want)
		}
	}
}
