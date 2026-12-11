//go:build !linux

package main

import "runtime"

// Migration acceptance targets Linux ARM64. Other platforms report the actual
// Go build target until their native system/machine output is verified.
func infoPlatform() string { return runtime.GOOS + " · " + runtime.GOARCH }
