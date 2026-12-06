//go:build !linux && !android

package modules

// InitAndroidRuntime is a no-op on non-Linux/non-Android hosts.
func InitAndroidRuntime() {}
