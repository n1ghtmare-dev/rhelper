//go:build windows

package winsvc

import "testing"

func TestChooseSession(t *testing.T) {
	list := []wtsSession{
		{ID: 0, Active: false, User: ""},     // services
		{ID: 1, Active: false, User: ""},     // console, nobody logged on
		{ID: 3, Active: false, User: "olga"}, // disconnected RDP
		{ID: 5, Active: true, User: "oleg"},  // active RDP
		{ID: 7, Active: true, User: "administrator"},
	}
	for _, c := range []struct {
		name    string
		console uint32
		list    []wtsSession
		want    uint32
		ok      bool
	}{
		{"console without user → first active with user", 1, list, 5, true},
		{"console with user wins", 3, list, 3, true},
		{"no console session", noSession, list, 5, true},
		{"nobody logged on", 1, []wtsSession{{ID: 0}, {ID: 1, Active: true}}, 0, false},
		{"session 0 never", 0, []wtsSession{{ID: 0, Active: true, User: "SYSTEM"}}, 0, false},
	} {
		got, ok := chooseSession(c.console, c.list)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %d,%v want %d,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}
