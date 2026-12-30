//go:build !windows

package screenforge

const nativeSupported = false

func openNative(Target) (backend, error) { return nil, ErrUnsupported }
