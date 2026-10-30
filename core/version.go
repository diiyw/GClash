package core

// Banner names the engine and the version reported by the running core
// process. The core is started as a separate program, so the version can only
// come from the process itself: it is passed to `mihomo -v` before the first
// start and refreshed from the REST API once it answers.
func Banner(version string) string {
	if version == "" {
		version = "未运行"
	}
	return "MIHOMO 内核 " + version
}
