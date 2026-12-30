//go:build !windows

package main

import "time"

type processMeter struct{}

func (*processMeter) cpuTime() time.Duration { return -1 }
func residentBytes() uint64                  { return 0 }
