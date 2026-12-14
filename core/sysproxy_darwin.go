package core

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

func (s *sysProxyState) setSystemProxy(host string, port int, enable bool, bypass []string) error {
	run := func(input, binary string, args ...string) (string, error) {
		cmd := exec.Command("/usr/sbin/"+binary, args...)
		cmd.Stdin = strings.NewReader(input)
		output, err := cmd.CombinedOutput()
		if err == nil && strings.Contains(string(output), "** Error:") {
			err = errors.New("networksetup reported an error")
		}
		if err != nil {
			return "", fmt.Errorf("%s %s: %w: %s", binary, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
		}
		return string(output), nil
	}
	return s.configureMacProxy(run, host, port, enable, bypass)
}
