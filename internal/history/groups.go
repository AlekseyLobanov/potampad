package history

import "time"

const (
	Inserted = "Inserted code"
	Deleted  = "Deleted code"
	Replaced = "Replaced text"
	Pasted   = "Pasted content"
)

const (
	forwardDelete  = 1
	backwardDelete = -1
)

type Policy struct{ Pause, MaxAge time.Duration }

type Edit struct {
	Revision                int64
	Participant, Client     string
	At                      time.Time
	InputKind               string
	Added, Deleted          int
	From, To, InsertedUnits int
	Single                  bool
}

type Group struct {
	FirstRevision, LastRevision    int64
	Author, Client, Type           string
	StartedAt, LastEditAt, EndedAt time.Time
	Added, Deleted, Count          int
	EndReason                      string
	Anchor, Direction              int
}

func (g Group) Open() bool { return g.FirstRevision > 0 && g.EndReason == "" }

func (g Group) Deadline(policy Policy) (time.Time, string) {
	idle, age := g.LastEditAt.Add(policy.Pause), g.StartedAt.Add(policy.MaxAge)
	if !age.After(idle) {
		return age, "max_age"
	}
	return idle, "idle"
}

func Advance(group Group, edit Edit, policy Policy) (Group, []Group) {
	if group.Open() && edit.At.Before(group.LastEditAt) {
		edit.At = group.LastEditAt
	}
	kind, repeatable := classify(edit)
	var sealed []Group
	if group.Open() {
		reason, direction := boundaryBefore(group, edit, policy, kind, repeatable)
		if reason == "" {
			group.LastRevision = edit.Revision
			group.LastEditAt = edit.At
			group.Added += edit.Added
			group.Deleted += edit.Deleted
			group.Count++
			group.Anchor = edit.From + edit.InsertedUnits
			group.Direction = direction
			return group, nil
		}
		sealed = append(sealed, Seal(group, reason))
	}
	next := Group{
		FirstRevision: edit.Revision, LastRevision: edit.Revision, Author: edit.Participant, Client: edit.Client, Type: kind,
		StartedAt: edit.At, LastEditAt: edit.At, Added: edit.Added, Deleted: edit.Deleted, Count: 1,
		Anchor: edit.From + edit.InsertedUnits,
	}
	if !repeatable {
		return Group{}, append(sealed, Seal(next, "operation"))
	}
	return next, sealed
}

func boundaryBefore(g Group, e Edit, p Policy, kind string, repeatable bool) (string, int) {
	if deadline, reason := g.Deadline(p); !e.At.Before(deadline) {
		return reason, 0
	}
	if g.Author != e.Participant || g.Client != e.Client {
		return "client_switch", 0
	}
	if !repeatable || g.Type != kind || g.LastRevision+1 != e.Revision {
		return "operation", 0
	}
	if kind == Inserted {
		if g.Anchor == e.From {
			return "", 0
		}
		return "selection", 0
	}
	switch {
	case e.To == g.Anchor && g.Direction != forwardDelete:
		return "", backwardDelete
	case e.From == g.Anchor && g.Direction != backwardDelete:
		return "", forwardDelete
	default:
		return "selection", 0
	}
}

func classify(e Edit) (string, bool) {
	switch {
	case e.InputKind == "paste":
		return Pasted, false
	case e.Added > 0 && e.Deleted > 0:
		return Replaced, false
	case e.Added > 0:
		return Inserted, e.Single && e.InputKind == "typing"
	case e.Deleted > 0:
		return Deleted, e.Single && e.InputKind == "typing"
	default:
		return "Empty change", false
	}
}

func Seal(group Group, reason string) Group {
	group.EndedAt = group.LastEditAt
	group.EndReason = reason
	return group
}

func Expire(group Group, now time.Time, policy Policy) (Group, bool) {
	deadline, reason := group.Deadline(policy)
	if !group.Open() || now.Before(deadline) {
		return group, false
	}
	return Seal(group, reason), true
}

func Boundary(group Group, client string, through int64, reason string) (Group, bool) {
	if !group.Open() || group.Client != client || group.LastRevision != through {
		return group, false
	}
	switch reason {
	case "cursor_move", "disconnect", "pause":
		return Seal(group, reason), true
	default:
		return group, false
	}
}
