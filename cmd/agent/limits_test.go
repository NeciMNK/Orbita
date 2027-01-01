package main

import "testing"

func TestHasCapability(t *testing.T) {
	for set, want := range map[string]bool{
		"0000000000001000": true, "000001ffffffffff": true, "0000000000000400": false, "0000000000000000": false, "x": false,
	} {
		// The inheritable set comes first and must not be taken for the effective one.
		status := "Name:\tagent\nCapInh:\t0000000000001000\nCapEff:\t" + set + "\n"
		if got := hasCapability([]byte(status), capNetAdmin); got != want {
			t.Errorf("%s: got %t", set, got)
		}
	}
	if hasCapability(nil, capNetAdmin) {
		t.Error("an empty file grants the capability")
	}
}

func TestDefaultRouteInterface(t *testing.T) {
	const header = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"
	routes := header +
		"eth1\t00000000\t010200C0\t0003\t0\t0\t200\t00000000\t0\t0\t0\n" +
		"docker0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n" +
		"eth0\t00000000\t010200C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n"
	if got := defaultRouteInterface([]byte(routes)); got != "eth0" {
		t.Errorf("got %q", got)
	}
	if got := defaultRouteInterface([]byte(header)); got != "" {
		t.Errorf("without a default route: got %q", got)
	}
}
