package store

import (
	"testing"
)

// ReadDoctorClosedRooms answers GET /api/doctor/closed-rooms: only closed rooms,
// optionally narrowed to one project. The server reads its own store with this,
// so a CLI never opens the database file.
func TestReadDoctorClosedRoomsListsOnlyClosedRoomsOfTheProject(t *testing.T) {
	s, _ := testStore(t, Options{})
	mentionSeed(t, s)
	closed := mentionRoom(t, s, "task", "closed room")
	mentionRoom(t, s, "task", "open room")
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed',closed_at='2026-12-06 10:00:00' WHERE id=?`, closed.ID); err != nil {
		t.Fatal(err)
	}

	rooms, err := ReadDoctorClosedRooms(t.Context(), s.DoctorReadDB(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 1 || rooms[0].ID != closed.ID {
		t.Fatalf("rooms = %+v, want only the closed %s", rooms, closed.ID)
	}
	if rooms[0].ProjectID != closed.ProjectID || rooms[0].ClosedAt != "2026-12-06 10:00:00" {
		t.Fatalf("closed room = %+v, want its project id and closed_at", rooms[0])
	}

	rooms, err = ReadDoctorClosedRooms(t.Context(), s.DoctorReadDB(), closed.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 1 || rooms[0].ID != closed.ID {
		t.Fatalf("project filter rooms = %+v, want the closed room of the project", rooms)
	}
	rooms, err = ReadDoctorClosedRooms(t.Context(), s.DoctorReadDB(), "prj_none")
	if err != nil {
		t.Fatal(err)
	}
	if len(rooms) != 0 {
		t.Fatalf("foreign project rooms = %+v, want none", rooms)
	}
}
