package main

import "testing"

func TestProcessMetrics(t *testing.T) {
	var meter processMeter
	before := meter.cpuTime()
	if before < 0 {
		t.Fatal("missing process CPU counters")
	}
	if residentBytes() == 0 {
		t.Fatal("missing process working set")
	}
	if after := meter.cpuTime(); after < before {
		t.Fatalf("process CPU time went backwards from %v to %v", before, after)
	}
}
