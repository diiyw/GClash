//go:build !linux && !windows && !darwin

package core

import "fmt"

// setSystemProxy is implemented only for desktop platforms.
func (*sysProxyState) setSystemProxy(host string, port int, enable bool, bypass []string) error {
	if !enable {
		return nil
	}
	return fmt.Errorf("gclash: automatic system proxy is not supported on this platform")
}

func (*sysProxyState) setPAC(string) error         { return fmt.Errorf("本平台不支持 PAC") }
func (*sysProxyState) clearPAC(string) error       { return nil }
func (*sysProxyState) matchesProxy() (bool, error) { return true, nil }
