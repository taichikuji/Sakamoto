//go:build linux

package main

import (
	"runtime"
	"strings"
	"syscall"
)

// Match platform.system()/machine() using the running kernel, even when the
// binary's GOARCH differs from the host architecture.
func infoPlatform() string {
	var name syscall.Utsname
	if syscall.Uname(&name) != nil {
		return runtime.GOOS + " · " + runtime.GOARCH
	}
	var system, machine strings.Builder
	for _, b := range name.Sysname {
		if b == 0 {
			break
		}
		system.WriteByte(byte(b))
	}
	for _, b := range name.Machine {
		if b == 0 {
			break
		}
		machine.WriteByte(byte(b))
	}
	return system.String() + " · " + machine.String()
}
