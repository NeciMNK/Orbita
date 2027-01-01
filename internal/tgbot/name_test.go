package tgbot

import (
	"encoding/json"
	"testing"
)

// TestSenderName covers the name that admins see in a request for the free plan.
func TestSenderName(t *testing.T) {
	for from, want := range map[string]string{
		`{"id":1,"username":"alice","first_name":"Alice"}`: "@alice",
		`{"id":1,"first_name":"Alice","last_name":"B"}`:    "Alice B",
		`{"id":1,"first_name":"Alice"}`:                    "Alice",
		`{"id":1}`:                                         "",
	} {
		var m message
		if err := json.Unmarshal([]byte(`{"from":`+from+`}`), &m); err != nil {
			t.Fatal(err)
		}
		if got := m.senderName(); got != want {
			t.Errorf("%s: got %q, want %q", from, got, want)
		}
	}
}
