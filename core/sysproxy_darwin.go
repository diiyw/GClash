package core

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

func (s *sysProxyState) setSystemProxy(host string, port int, enable bool, bypass []string) error {
	return s.configureMacProxy(macCommand, host, port, enable, bypass)
}

func macCommand(input, binary string, args ...string) (string, error) {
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

func (s *sysProxyState) setPAC(address string) error {
	if len(s.installed.MacServices) > 0 {
		if err := s.recoverMacServices(macCommand); err != nil {
			return err
		}
	}
	names, err := primaryMacServices(macCommand)
	if err != nil {
		return err
	}
	for _, previous := range s.installed.MacServices {
		if !slices.Contains(names, previous) {
			names = append(names, previous)
		}
	}
	for _, name := range names {
		if !slices.Contains(s.installed.MacServices, name) {
			s.installed.MacServices = append(s.installed.MacServices, name)
		}
		if _, err := macCommand("", "networksetup", "-setautoproxyurl", name, address); err != nil {
			return err
		}
		if _, err := macCommand("", "networksetup", "-setautoproxystate", name, "on"); err != nil {
			return err
		}
	}
	return nil
}

func (s *sysProxyState) clearPAC(address string) error {
	if err := s.recoverMacServices(macCommand); err != nil {
		return err
	}
	for _, name := range s.installed.MacServices {
		output, err := macCommand("", "networksetup", "-getautoproxyurl", name)
		if err != nil {
			return err
		}
		if slices.Contains(strings.Split(output, "\n"), "URL: "+address) {
			if _, err := macCommand("", "networksetup", "-setautoproxystate", name, "off"); err != nil {
				return err
			}
		}
	}
	s.installed.MacServices = nil
	return nil
}

func (s *sysProxyState) matchesProxy() (bool, error) {
	output, err := macCommand("", "scutil", "--proxy")
	if err != nil {
		return false, err
	}
	if s.installed.AutoConfig != "" {
		fields := macDictionaryFields(output)
		return fields["ProxyAutoConfigEnable"] == "1" && fields["ProxyAutoConfigURLString"] == s.installed.AutoConfig, nil
	}
	return checkMacProxy(output, s.installed.Host, strconv.Itoa(s.installed.Port)) == nil, nil
}
