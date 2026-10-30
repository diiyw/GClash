//go:build arm

package core

import "runtime"

// goarm reports the ARM architecture level of this build.
var goarm = runtime.GOARM
