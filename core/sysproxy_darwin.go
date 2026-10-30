package core

import (
	"fmt"
	"os/exec"
	"strings"
)

// setSystemProxy configures the HTTP/HTTPS/SOCKS proxies of the active network
// service using networksetup.
func setSystemProxy(host string, port int, enable bool, bypass string) error {
	services, err := networkServices()
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return fmt.Errorf("gclash: no network service found")
	}
	if !enable {
		for _, service := range services {
			for _, kind := range []string{"webproxy", "securewebproxy", "socksfirewallproxy"} {
				_ = runNetworksetup("-set"+kind+"state", service, "off")
			}
		}
		return nil
	}
	value := fmt.Sprint(port)
	for _, service := range services {
		for _, kind := range []string{"webproxy", "securewebproxy", "socksfirewallproxy"} {
			if err := runNetworksetup("-set"+kind, service, host, value); err != nil {
				return err
			}
			if err := runNetworksetup("-set"+kind+"state", service, "on"); err != nil {
				return err
			}
		}
		domains := "localhost,127.0.0.1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16"
		if bypass != "" {
			domains += "," + bypass
		}
		args := append([]string{"-setproxybypassdomains", service}, strings.Split(domains, ",")...)
		_ = runNetworksetup(args...)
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
