package core

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type macProxyCommand func(input, binary string, args ...string) (string, error)

func (s *sysProxyState) configureMacProxy(run macProxyCommand, host string, port int, enable bool, bypass []string) error {
	if s.installed.Enabled {
		if err := s.recoverMacServices(run); err != nil {
			return err
		}
	}
	kinds := []string{"webproxy", "securewebproxy", "socksfirewallproxy"}
	if !enable {
		var clearErr error
		for _, name := range s.installed.MacServices {
			for _, kind := range kinds {
				if s.installed.Enabled {
					owned, err := s.ownsMacProxy(run, name, kind)
					if err != nil || !owned {
						clearErr = errors.Join(clearErr, err)
						continue
					}
				}
				_, err := run("", "networksetup", "-set"+kind+"state", name, "off")
				clearErr = errors.Join(clearErr, err)
			}
		}
		if clearErr == nil {
			s.installed.MacServices = nil
		}
		return clearErr
	}
	active, err := primaryMacServices(run)
	if err != nil {
		return err
	}
	value := strconv.Itoa(port)
	if len(bypass) == 0 {
		bypass = []string{"Empty"}
	}
	// Include previously configured services when the user changes the port.
	// Remember each new target before its first write so rollback also covers it.
	targets := slices.Clone(s.installed.MacServices)
	for _, name := range active {
		if !slices.Contains(targets, name) {
			targets = append(targets, name)
		}
	}
	for _, name := range targets {
		if !slices.Contains(s.installed.MacServices, name) {
			s.installed.MacServices = append(s.installed.MacServices, name)
		}
		for _, kind := range kinds {
			if _, err := run("", "networksetup", "-set"+kind, name, host, value); err != nil {
				return err
			}
			if _, err := run("", "networksetup", "-set"+kind+"state", name, "on"); err != nil {
				return err
			}
		}
		args := append([]string{"-setproxybypassdomains", name}, bypass...)
		if _, err := run("", "networksetup", args...); err != nil {
			return err
		}
	}

	// configd publishes effective settings asynchronously. Only accept the
	// global dictionary: __SCOPED__ can contain a matching inactive interface.
	deadline := time.Now().Add(time.Second)
	for {
		output, err := run("", "scutil", "--proxy")
		if err != nil {
			return err
		}
		err = checkMacProxy(output, host, value)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (s *sysProxyState) ownsMacProxy(run macProxyCommand, name, kind string) (bool, error) {
	info, err := run("", "networksetup", "-get"+kind, name)
	if err != nil {
		return false, err
	}
	fields := strings.Split(strings.TrimSpace(info), "\n")
	return slices.Contains(fields, "Enabled: Yes") &&
		slices.Contains(fields, "Server: "+s.installed.Host) &&
		slices.Contains(fields, "Port: "+strconv.Itoa(s.installed.Port)), nil
}

func (s *sysProxyState) recoverMacServices(run macProxyCommand) error {
	// A service may have been removed since the previous run.
	output, err := run("", "networksetup", "-listallnetworkservices")
	if err != nil {
		return err
	}
	var names []string
	_, lines, _ := strings.Cut(output, "\n") // networksetup's legend
	for line := range strings.SplitSeq(lines, "\n") {
		if name := strings.TrimSpace(strings.TrimPrefix(line, "*")); name != "" {
			names = append(names, name)
		}
	}
	if s.installed.MacServices == nil {
		// Older releases saved only the endpoint. Recover services that
		// still have that proxy even if the service order has changed.
		var managed []string
		for _, name := range names {
			owned, err := s.ownsMacProxy(run, name, "webproxy")
			if err != nil {
				return err
			}
			if owned {
				managed = append(managed, name)
			}
		}
		s.installed.MacServices = managed
	} else {
		s.installed.MacServices = slices.DeleteFunc(s.installed.MacServices, func(name string) bool {
			return !slices.Contains(names, name)
		})
	}
	return nil
}

func primaryMacServices(run macProxyCommand) ([]string, error) {
	var services []string
	for _, family := range []string{"IPv4", "IPv6"} {
		state, err := run("show State:/Network/Global/"+family+"\n", "scutil")
		if err != nil {
			return nil, err
		}
		id := macDictionaryFields(state)["PrimaryService"]
		if id == "" {
			continue
		}
		setup, err := run("show Setup:/Network/Service/"+id+"\n", "scutil")
		if err != nil {
			return nil, err
		}
		name := macDictionaryFields(setup)["UserDefinedName"]
		if name != "" && !slices.Contains(services, name) {
			services = append(services, name)
		}
	}
	if len(services) == 0 {
		return nil, errors.New("未找到 macOS 当前联网的网络服务，请检查 Wi-Fi 或以太网连接")
	}
	return services, nil
}

// scutil indents top-level dictionary entries by two spaces and nests scoped
// interfaces and arrays below them.
func macDictionaryFields(output string) map[string]string {
	fields := make(map[string]string)
	for line := range strings.SplitSeq(output, "\n") {
		line, ok := strings.CutPrefix(line, "  ")
		if !ok || strings.HasPrefix(line, " ") {
			continue
		}
		if key, value, ok := strings.Cut(line, " : "); ok {
			fields[key] = strings.TrimSpace(value)
		}
	}
	return fields
}

func checkMacProxy(output, host, port string) error {
	fields := macDictionaryFields(output)
	for _, prefix := range []string{"HTTP", "HTTPS", "SOCKS"} {
		if fields[prefix+"Enable"] != "1" || fields[prefix+"Proxy"] != host || fields[prefix+"Port"] != port {
			return fmt.Errorf("macOS 当前网络的 %s 代理未指向 %s:%s，请检查系统网络代理设置", prefix, host, port)
		}
	}
	if fields["ProxyAutoConfigEnable"] == "1" || fields["ProxyAutoDiscoveryEnable"] == "1" {
		return errors.New("macOS 当前网络启用了自动代理配置或自动代理发现，请在系统网络代理设置中关闭后重试")
	}
	return nil
}
