package invitations

import (
	"encoding/json"
	"testing"
	"time"

	"lovecabinet/api/internal/core"
)

func TestInvitationJSON(t *testing.T) {
	cfg := core.Config{Location: time.FixedZone("ICT", 7*3600)}
	created := time.Date(2026, 11, 30, 19, 43, 18, 703223000, time.UTC)
	inv := &invitation{ID: 1, CreatedAt: created, ExpiresAt: created.Add(expiry),
		Sender: person{3, "A", "#3RHUPANO"}, Recipient: person{4, "B", "#4OUQOU7Q"}}
	got, _ := json.Marshal(invitationJSON(cfg, inv))
	want := `{"created_at":"2026-12-01T02:43:18.703223+07:00","expires_at":"2026-12-03T02:43:18.703223+07:00","id":1,` +
		`"recipient":{"display_name":"B","id":4,"tag":"#4OUQOU7Q"},"sender":{"display_name":"A","id":3,"tag":"#3RHUPANO"}}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if b, _ := json.Marshal(listJSON(cfg, nil)); string(b) != "[]" {
		t.Fatalf("empty list should be [], got %s", b)
	}
}
