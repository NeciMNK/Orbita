package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/NeciMNK/orbita/internal/auth"
)

// TestNamesRejectMarkup covers every kind of name that other people or systems may see.
func TestNamesRejectMarkup(t *testing.T) {
	a := newRoutingAPI(t)
	node, exit := a.addNode("n1", "AA"), a.addNode("n2", "BB")
	user := a.addUser("alice", StatusActive, nil)
	squad, err := a.store.AddSquad()
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"<script>alert(1)</script>", "a<b", "a>b"} {
		for _, route := range []struct{ method, path, body string }{
			{"POST", "/users", `{"username":%q,"expire_days":1}`},
			{"PUT", "/users/" + user, `{"username":%q}`},
			{"POST", "/squads", `{"name":%q,"slug":"s"}`},
			{"PUT", "/squads/" + squad, `{"name":%q,"slug":"s"}`},
			{"POST", "/hosts", `{"name":%q,"domain":"x.example.net","port":443,"inbound":{}}`},
			{"POST", "/nodes", `{"name":%q}`},
			{"POST", "/nodes/join-tokens", `{"name":%q}`},
			{"POST", "/cascades", `{"name":%q,"entry_node_id":"` + node + `","exit_node_ids":["` + exit + `"]}`},
		} {
			// The text of the error matters: the request could be refused for another reason.
			rec := a.do(route.method, route.path, fmt.Sprintf(route.body, name))
			if got := decode[map[string]string](t, rec)["error"]; rec.Code != http.StatusBadRequest || !strings.Contains(got, "< or >") {
				t.Errorf("%s %s with %q: got %d %q", route.method, route.path, name, rec.Code, got)
			}
		}
	}
	if !validName("Tom & \"Jerry\" · ☄", maxUsernameLength) {
		t.Error("the check refuses more than angle brackets")
	}
	// The account of the environment is created at every start, so an old name must keep working.
	if _, err := a.store.AddAdmin("<root>", "correct horse battery staple", auth.RoleOwner, ""); err != nil {
		t.Errorf("the panel would not start any more: %v", err)
	}
}
