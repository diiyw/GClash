package core

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// setSystemProxy configures the HTTP/HTTPS/SOCKS proxies of the active network
// service using networksetup.
func setSystemProxy(host string, port int, enable bool, bypass []string) error {
	services, err := networkServices()
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return fmt.Errorf("gclash: no network service found")
	}
	if !enable {
		var err error
		for _, service := range services {
			for _, kind := range []string{"webproxy", "securewebproxy", "socksfirewallproxy"} {
				err = errors.Join(err, runNetworksetup("-set"+kind+"state", service, "off"))
			}
		}
		return err
	}
	value := fmt.Sprint(port)
	if len(bypass) == 0 {
		bypass = []string{"Empty"}
	}
	for _, service := range services {
		for _, kind := range []string{"webproxy", "securewebproxy", "socksfirewallproxy"} {
			if err := runNetworksetup("-set"+kind, service, host, value); err != nil {
				return err
			}
			if err := runNetworksetup("-set"+kind+"state", service, "on"); err != nil {
				return err
			}
		}
		args := []string{"-setproxybypassdomains", service}
		if err := runNetworksetup(append(args, bypass...)...); err != nil {
			return err
		}
	}
	return nil
}

func networkServices() ([]string, error) {
	output, err := exec.Command("/usr/sbin/networksetup", "-listallnetworkservices").Output()
	if err != nil {
		return nil, fmt.Errorf("gclash: networksetup: %w", err)
	}
	var services []string
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "denotes") || strings.HasPrefix(line, "*") {
			continue
		}
		services = append(services, line)
	}
	if len(services) > 1 {
		services = services[:1]
	}
	return services, nil
}

func runNetworksetup(args ...string) error {
	output, err := exec.Command("/usr/sbin/networksetup", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("gclash: networksetup %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}
