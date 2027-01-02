package api

// This file lists users and squads by name, for choosing who may use a node or host.
//
// Node admins may set access policies but must not see the accounts of other people. The entries
// therefore have a type of their own with nothing but ID and name, instead of a filtered User: a
// field that is added to User later cannot leak here.

import "net/http"

// directoryUser and directorySquad are the entries of the AccessDirectory schema.
type directoryUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

type directorySquad struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// accessDirectory is the AccessDirectory schema of api/openapi.yaml.
type accessDirectory struct {
	Users  []directoryUser  `json:"users"`
	Squads []directorySquad `json:"squads"`
}

// accessDirectory returns all users and squads in creation order.
func (s *MemoryStore) accessDirectory() accessDirectory {
	s.mu.RLock()
	defer s.mu.RUnlock()
	// Never null in JSON.
	out := accessDirectory{Users: make([]directoryUser, 0, len(s.users)), Squads: make([]directorySquad, 0, len(s.squads))}
	for _, u := range s.users {
		out.Users = append(out.Users, directoryUser{ID: u.ID, Username: u.Username})
	}
	for _, squad := range s.squads {
		out.Squads = append(out.Squads, directorySquad{ID: squad.ID, Name: squad.Name})
	}
	return out
}

func (s *server) getAccessDirectory(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.Store.accessDirectory())
}
