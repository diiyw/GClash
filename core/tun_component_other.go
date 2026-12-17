//go:build !darwin && !linux && !windows

package core

func platformTunComponent() *tunComponent { return nil }
