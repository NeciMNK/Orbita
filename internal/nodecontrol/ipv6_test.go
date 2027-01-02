package nodecontrol

import "testing"

func TestNodeAddressNormalization(t *testing.T) {
	for address, want := range map[string]string{
		"": "", "nl.example.net": "nl.example.net", "192.0.2.1": "192.0.2.1",
		"2001:db8::1": "2001:db8::1", "[2001:DB8:0::1]": "2001:db8::1",
	} {
		got, err := NodeSpec{Name: "a", Address: address}.normalize()
		if err != nil || got.Address != want {
			t.Errorf("%q: got %q (%v), want %q", address, got.Address, err, want)
		}
	}
	for _, address := range []string{"[]", "[2001:db8::1]:443", "fe80::1%eth0"} {
		if _, err := (NodeSpec{Name: "a", Address: address}).normalize(); err == nil {
			t.Errorf("%q was accepted", address)
		}
	}
}
