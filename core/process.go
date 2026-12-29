package core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CoreBinaryEnv points GClash at a mihomo build without going through the
// settings form, which is handy for development and packaging.
const CoreBinaryEnv = "GCLASH_CORE"

// BinaryMissingError reports that no mihomo executable could be located.
type BinaryMissingError struct {
	Tried []string
}

func (e *BinaryMissingError) Error() string {
	return "未找到 mihomo 内核：" + strings.Join(e.Tried, "、") +
		"\n请把 mihomo 可执行文件放到上述任意位置，或在「设置 → 内核与诊断」中指定。"
}

// ResolveBinary finds the mihomo executable GClash should start. The settings
// value wins, then GCLASH_CORE, then the app data directory and $PATH.
func ResolveBinary(configured, home string) (string, error) {
	name := "mihomo"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	var tried []string
	for _, candidate := range []string{
		strings.TrimSpace(configured),
		strings.TrimSpace(os.Getenv(CoreBinaryEnv)),
		filepath.Join(home, name),
		filepath.Join(home, "core", name),
	} {
		if candidate == "" {
			continue
		}
		tried = append(tried, candidate)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			if absolute, err := filepath.Abs(candidate); err == nil {
				return absolute, nil
			}
			return candidate, nil
		}
	}
	if found, err := exec.LookPath(name); err == nil {
		return found, nil
	}
	return "", &BinaryMissingError{Tried: append(tried, "$PATH/"+name)}
}

// CoreVersion asks a mihomo executable for its version by running `-v`. The
// core is a separate process, so this is the only way to learn its build,
// which is always shown next to the engine name in the header.
func CoreVersion(ctx context.Context, binary string) (string, error) {
	command := exec.CommandContext(ctx, binary, "-v")
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("无法读取内核版本：%w", err)
	}
	scanner := bufio.NewScanner(strings.NewReader(string(output)))
	for scanner.Scan() {
		if version := parseVersionLine(scanner.Text()); version != "" {
			return version, nil
		}
	}
	return "", fmt.Errorf("无法识别内核版本输出：%s", strings.TrimSpace(string(output)))
}

// parseVersionLine extracts "v1.19.33" from
// "Mihomo Meta v1.19.33 linux amd64 with go1.24.0".
func parseVersionLine(line string) string {
	fields := strings.Fields(line)
	for index, field := range fields {
		if field == "Meta" && index+1 < len(fields) {
			return strings.TrimSpace(fields[index+1])
		}
	}
	for _, field := range fields {
		if len(field) > 1 && field[0] == 'v' && field[1] >= '0' && field[1] <= '9' {
			return field
		}
	}
	return ""
}

// process is one running mihomo child process.
type process struct {
	command    *exec.Cmd
	tunSession net.Conn
	tunIPv6    bool
	exited     chan struct{}
	stderr     *tailBuffer
	err        error
}

// tailBuffer keeps the last bytes written to it so a failed start can report
// what the core actually said.
type tailBuffer struct {
	mu    sync.Mutex
	lines []string
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			b.lines = append(b.lines, line)
		}
	}
	if len(b.lines) > 12 {
		b.lines = b.lines[len(b.lines)-12:]
	}
	return len(p), nil
}

func (b *tailBuffer) tail() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.lines, "\n")
}

// pidPath reports the file remembering the running core, so a session that
// never shut down cleanly cannot leave an orphan holding the proxy port.
func (e *Engine) pidPath() string { return filepath.Join(e.store.Dir(), "mihomo.pid") }

// writePID records the child process id.
func (e *Engine) writePID(pid int) {
	_ = os.WriteFile(e.pidPath(), []byte(strconv.Itoa(pid)), 0o600)
}

// clearPID forgets the child process id.
func (e *Engine) clearPID() { _ = os.Remove(e.pidPath()) }

// ReapStale stops a core that a previous session left behind. Without this the
// new process would fail to bind the mixed port and the UI would look broken
// until the user found the stray process by hand.
func (e *Engine) ReapStale() {
	data, err := os.ReadFile(e.pidPath())
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 || !pidAlive(pid) {
		e.clearPID()
		return
	}
	terminatePID(pid)
	e.clearPID()
}

// startCore launches the mihomo process with the generated configuration.
func (e *Engine) startCore(binary, configPath string) error {
	return e.launchCore(e.lifecycle, binary, configPath, e.store.SettingsSnapshot())
}

func (e *Engine) launchCore(ctx context.Context, binary, configPath string, settings Settings) error {
	home := filepath.Dir(configPath)
	// Truncate per run: the file only has to describe the current core, and a
	// growing log would bury the lines the log view seeds itself with.
	logFile, err := os.OpenFile(filepath.Join(home, "mihomo.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// mihomo writes fatal parse errors to stdout, so both streams are teed into
	// the same log file and the same tail buffer.
	tail := &tailBuffer{}
	command := exec.Command(binary, "-d", home, "-f", configPath)
	command.Stdout = multiWriter(logFile, tail)
	command.Stderr = multiWriter(logFile, tail)
	prepareProcess(command)
	var session net.Conn
	if e.tunComponent != nil && settings.Tun {
		request, err := deviceRequest(settings)
		if err != nil {
			logFile.Close()
			return err
		}
		if e.bridge != nil {
			request.Bridge = e.bridge.Bridge
		}
		device, control, err := e.tunComponent.open(ctx, request)
		if err != nil {
			logFile.Close()
			return err
		}
		if device != nil {
			defer device.Close()
			command.ExtraFiles = []*os.File{device}
		}
		session = control
	}
	if err := command.Start(); err != nil {
		if session != nil {
			session.Close()
		}
		_ = logFile.Close()
		return fmt.Errorf("无法启动内核进程：%w", err)
	}
	proc := &process{command: command, tunSession: session, tunIPv6: settings.IPv6, exited: make(chan struct{}), stderr: tail}
	e.mu.Lock()
	e.proc = proc
	e.logPath = logFile.Name()
	e.mu.Unlock()
	e.writePID(command.Process.Pid)
	if session != nil && e.bridge != nil {
		go e.watchBridge(proc, session)
	}
	go func() {
		proc.err = command.Wait()
		if session != nil {
			session.Close()
		}
		_ = logFile.Close()
		close(proc.exited)
		// stopCore waits for exited with lifecycleMu held. Only an unexpected
		// exit can still own the listener once we acquire the lock.
		e.lifecycleMu.Lock()
		defer e.lifecycleMu.Unlock()
		if e.proc == proc {
			_ = e.clearSystemProxy()
			e.mu.Lock()
			e.proc = nil
			e.mu.Unlock()
			e.clearPID()
		}
	}()
	return nil
}

// multiWriter writes the core log to the log file and keeps a tail for errors.
func multiWriter(file *os.File, tail *tailBuffer) *teeWriter {
	return &teeWriter{file: file, tail: tail}
}

type teeWriter struct {
	file *os.File
	tail *tailBuffer
}

func (w *teeWriter) Write(p []byte) (int, error) {
	_, _ = w.tail.Write(p)
	return w.file.Write(p)
}

// stopCore asks the process to exit and kills it if it ignores the request.
func (e *Engine) stopCore() error {
	return errors.Join(e.clearSystemProxy(), e.stopChild())
}

func (e *Engine) stopChild() error {
	e.stopRestoring()
	e.stopStreams()
	e.mu.Lock()
	proc := e.proc
	e.proc = nil
	e.tunActive = false
	e.mu.Unlock()
	if proc == nil {
		return nil
	}
	requestedStop := stopProcess(proc.command)
	select {
	case <-proc.exited:
	case <-time.After(3 * time.Second):
		if proc.command.Process.Kill() == nil {
			requestedStop = true
		}
		<-proc.exited
	}
	e.clearPID()
	if proc.err != nil && !isExitOK(proc.err, requestedStop) {
		return fmt.Errorf("内核进程退出：%v", proc.err)
	}
	return nil
}

func isExitOK(err error, requestedStop bool) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	// Go's Windows Process.Kill calls TerminateProcess with exit code 1.
	// Only accept it when we actually initiated a successful stop.
	code := exit.ExitCode()
	return code == 0 || code == -1 || runtime.GOOS == "windows" && requestedStop && code == 1
}

// waitAPI polls the controller until the core answers or the process dies.
func (e *Engine) waitAPI(ctx context.Context, client *Client) error {
	deadline := time.Now().Add(20 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		last = client.Ping(probe)
		cancel()
		if last == nil {
			return nil
		}
		e.mu.Lock()
		proc := e.proc
		e.mu.Unlock()
		if proc != nil {
			select {
			case <-proc.exited:
				output := proc.stderr.tail()
				if output == "" {
					output = "（内核没有输出）"
				}
				return fmt.Errorf("内核启动失败：%s", output)
			default:
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	if last == nil {
		last = fmt.Errorf("控制器无响应")
	}
	return fmt.Errorf("等待内核就绪超时：%w", last)
}

// ProcessAlive reports whether the core process is still alive.
func (e *Engine) ProcessAlive() bool {
	e.mu.Lock()
	proc := e.proc
	e.mu.Unlock()
	if proc == nil {
		return false
	}
	select {
	case <-proc.exited:
		return false
	default:
		return true
	}
}
