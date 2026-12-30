//go:build !windows

package clock

import "time"

type Clock struct{}

func New() (Clock, error)                         { return Clock{}, nil }
func (Clock) Now() time.Time                      { return time.Now() }
func (Clock) Since(start time.Time) time.Duration { return time.Since(start) }
