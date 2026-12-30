// Package clock measures short elapsed intervals independently of wall time.
package clock

var (
	system, _ = New()
	Now       = system.Now
	Since     = system.Since
)
