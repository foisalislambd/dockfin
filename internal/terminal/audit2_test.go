package terminal

import (
	"testing"

	"github.com/google/uuid"
)

func TestManagerCreateNilClient(t *testing.T) {
	m := NewManager(nil, nil)
	if _, err := m.Create(CreateOpts{TeamID: uuid.New(), UserID: uuid.New()}); err == nil {
		t.Fatal("nil ssh client accepted (would panic in Start)")
	}
	if _, err := Start(nil, ""); err == nil {
		t.Fatal("Start accepted nil client")
	}
	var s *Session
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestGetForUserOwnerOnly(t *testing.T) {
	m := NewManager(nil, nil)
	team, owner, other := uuid.New(), uuid.New(), uuid.New()
	id := uuid.New()
	m.sessions[id] = &liveSession{ID: id, TeamID: team, UserID: owner}
	if _, err := m.GetForUser(id, team, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := m.GetForUser(id, team, other); err == nil {
		t.Fatal("another team member attached to the owner's terminal session")
	}
	if _, err := m.GetForUser(id, uuid.New(), owner); err == nil {
		t.Fatal("another team attached to the terminal session")
	}
}
