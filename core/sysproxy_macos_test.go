package core

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const effectiveMacProxy = `<dictionary> {
  HTTPEnable : 1
  HTTPProxy : 127.0.0.1
  HTTPPort : 8123
  HTTPSEnable : 1
  HTTPSProxy : 127.0.0.1
  HTTPSPort : 8123
  SOCKSEnable : 1
  SOCKSProxy : 127.0.0.1
  SOCKSPort : 8123
}`

func TestMacProxyUsesPrimaryServiceAndRemembersItForCleanup(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "gclash.json")
	proxy := newSysProxyState(storePath)
	active := "Office Wi-Fi"
	var writes []string
	run := func(input, binary string, args ...string) (string, error) {
		switch {
		case binary == "networksetup" && args[0] == "-listallnetworkservices":
			return "An asterisk denotes a disabled service.\nUSB Ethernet\nOffice Wi-Fi\n", nil
		case binary == "scutil" && strings.HasPrefix(input, "show State:/Network/Global/"):
			return "<dictionary> {\n  PrimaryService : service-id\n}", nil
		case binary == "scutil" && input == "show Setup:/Network/Service/service-id\n":
			return "<dictionary> {\n  UserDefinedName : " + active + "\n}", nil
		case binary == "scutil" && slices.Equal(args, []string{"--proxy"}):
			return effectiveMacProxy, nil
		case binary == "networksetup" && strings.HasPrefix(args[0], "-get") && args[1] == "Office Wi-Fi":
			return "Enabled: Yes\nServer: 127.0.0.1\nPort: 8123\n", nil
		case binary == "networksetup" && strings.HasPrefix(args[0], "-set"):
			writes = append(writes, strings.Join(args, "|"))
			return "", nil
		}
		return "", fmt.Errorf("unexpected command %s %q %q", binary, args, input)
	}
	if err := proxy.configureMacProxy(run, "127.0.0.1", 8123, true, []string{"*.local"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"-setwebproxy|Office Wi-Fi|127.0.0.1|8123", "-setwebproxystate|Office Wi-Fi|on",
		"-setsecurewebproxy|Office Wi-Fi|127.0.0.1|8123", "-setsecurewebproxystate|Office Wi-Fi|on",
		"-setsocksfirewallproxy|Office Wi-Fi|127.0.0.1|8123", "-setsocksfirewallproxystate|Office Wi-Fi|on",
		"-setproxybypassdomains|Office Wi-Fi|*.local",
	}
	if !slices.Equal(writes, want) {
		t.Fatalf("configuration commands = %q", writes)
	}
	if err := proxy.record(true, "127.0.0.1", 8123, "*.local"); err != nil {
		t.Fatal(err)
	}
	proxy = newSysProxyState(storePath)
	proxy.load()
	active, writes = "USB Ethernet", nil
	if err := proxy.configureMacProxy(run, "", 0, false, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(writes, []string{"-setwebproxystate|Office Wi-Fi|off", "-setsecurewebproxystate|Office Wi-Fi|off", "-setsocksfirewallproxystate|Office Wi-Fi|off"}) {
		t.Fatalf("cleanup commands = %q", writes)
	}
}

func TestMacProxyEffectiveEndpoint(t *testing.T) {
	scoped := "<dictionary> {\n  __SCOPED__ : <dictionary> {\n    en0 : " +
		strings.ReplaceAll(effectiveMacProxy, "\n", "\n    ") + "\n  }\n}"
	for _, output := range []string{
		scoped,
		strings.Replace(effectiveMacProxy, "HTTPSPort : 8123", "HTTPSPort : 7890", 1),
		strings.Replace(effectiveMacProxy, "SOCKSEnable : 1", "SOCKSEnable : 0", 1),
		strings.Replace(effectiveMacProxy, "}", "  ProxyAutoConfigEnable : 1\n}", 1),
	} {
		if err := checkMacProxy(output, "127.0.0.1", "8123"); err == nil {
			t.Fatalf("accepted ineffective system proxy:\n%s", output)
		}
	}
}

func TestMacProxyIPv6Only(t *testing.T) {
	run := func(input, binary string, args ...string) (string, error) {
		switch input {
		case "show State:/Network/Global/IPv4\n":
			return "  No such key\n", nil
		case "show State:/Network/Global/IPv6\n":
			return "<dictionary> {\n  PrimaryService : ipv6-id\n}", nil
		case "show Setup:/Network/Service/ipv6-id\n":
			return "<dictionary> {\n  UserDefinedName : Ethernet\n}", nil
		}
		return "", fmt.Errorf("unexpected command: %s %q", binary, input)
	}
	services, err := primaryMacServices(run)
	if err != nil || !slices.Equal(services, []string{"Ethernet"}) {
		t.Fatalf("primary services = %v, %v", services, err)
	}
}

func TestMacProxyPreservesReplacementEndpoint(t *testing.T) {
	proxy := sysProxyState{installed: sysProxyRecord{
		Enabled: true, Host: "127.0.0.1", Port: 8123, MacServices: []string{"Wi-Fi"},
	}}
	var disabled []string
	run := func(input, binary string, args ...string) (string, error) {
		switch args[0] {
		case "-listallnetworkservices":
			return "Services\nWi-Fi\n", nil
		case "-getwebproxy", "-getsecurewebproxy":
			return "Enabled: Yes\nServer: 127.0.0.1\nPort: 8123\n", nil
		case "-getsocksfirewallproxy":
			return "Enabled: Yes\nServer: 127.0.0.1\nPort: 8124\n", nil
		default:
			disabled = append(disabled, args[0])
			return "", nil
		}
	}
	if err := proxy.configureMacProxy(run, "", 0, false, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(disabled, []string{"-setwebproxystate", "-setsecurewebproxystate"}) {
		t.Fatalf("unexpected changes: %v", disabled)
	}
}
