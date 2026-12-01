package provision

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/csautter/dev-alchemy/internal/winpsenv"
	"golang.org/x/term"
)

const (
	scannerInitialBufferSize = 64 * 1024
	scannerMaxBufferSize     = 1024 * 1024
)

var (
	ansiblePasswordJSONRegex     = regexp.MustCompile(`(?i)(\"ansible_password\"\s*:\s*\")[^\"]*(\")`) // #nosec G101 -- redaction pattern for log sanitization, not a credential.
	ansiblePasswordKeyValueRegex = regexp.MustCompile(`(?i)(ansible_password=)\S+`)                    // #nosec G101 -- redaction pattern for log sanitization, not a credential.
	urlUserInfoRegex             = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)([^/\s@]+@)`)
)

func runCommandWithStreamingLogs(workingDir string, timeout time.Duration, executable string, args []string, logPrefix string) error {
	return runCommandWithStreamingLogsWithEnv(workingDir, timeout, executable, args, nil, logPrefix)
}

func runCommandWithStreamingLogsWithEnv(workingDir string, timeout time.Duration, executable string, args []string, extraEnv []string, logPrefix string) error {
	return runCommandWithStreamingLogsWithEnvAndObserver(workingDir, timeout, executable, args, extraEnv, logPrefix, nil)
}

// runCommandWithStreamingLogsWithEnvAndObserver is like
// runCommandWithStreamingLogsWithEnv, but additionally invokes onLine with
// every output line (the line text after truncation, without the log prefix).
// onLine gets every raw line, also when the output is not logged because a
// sudo password variable is set. onLine may be nil; when it is non-nil it is
// called from two goroutines (one per stream) and must be safe for concurrent
// use.
func runCommandWithStreamingLogsWithEnvAndObserver(workingDir string, timeout time.Duration, executable string, args []string, extraEnv []string, logPrefix string, onLine func(line string)) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	credentials := credentialEnvValues(append(os.Environ(), extraEnv...))
	// #nosec G204,G702 -- callers provide explicit executables and argv slices; no shell interpretation occurs.
	cmd := exec.CommandContext(ctx, executable, args...)
	sanitizedArgs := commandArgsForLogs(args, credentials)
	cmd.Dir = workingDir
	cmd.Env = winpsenv.CommandEnv(executable, extraEnv)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("failed to get stdout for %q: %w", executable, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("failed to get stderr for %q: %w", executable, err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start command %q %v: %w", executable, sanitizedArgs, err)
	}

	// A child such as Ansible can echo the sudo password (for example with
	// ANSIBLE_DEBUG=1), so its output is not logged while one is set. It is
	// still shown when stderr is a terminal, which only the user sees.
	logOutput := len(credentials) == 0
	var display *lineDisplay
	if !logOutput {
		log.Printf("%s output of this command is not logged because a sudo password variable (ANSIBLE_BECOME_PASS or ANSIBLE_SUDO_PASS) is set", logPrefix)
		if writer := suppressedOutputTerminal(); writer != nil {
			display = &lineDisplay{writer: writer}
		}
	}

	var streamsWG sync.WaitGroup

	streamOutput := func(output io.Reader, streamName string) {
		defer streamsWG.Done()
		streamLines(output, logPrefix, streamName, logOutput, display, onLine)
	}

	streamsWG.Add(2)
	go streamOutput(stdout, "stdout")
	go streamOutput(stderr, "stderr")

	streamsDone := make(chan struct{})
	go func() {
		streamsWG.Wait()
		close(streamsDone)
	}()

	select {
	case <-streamsDone:
		err := cmd.Wait()
		if err != nil {
			return fmt.Errorf("command failed (%s %v): %w", executable, sanitizedArgs, err)
		}
		log.Printf("Command finished successfully: %s %v", executable, sanitizedArgs)
		return nil
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-streamsDone
		_ = cmd.Wait()
		return fmt.Errorf("command terminated due to timeout or interruption (%s %v): %w", executable, sanitizedArgs, ctx.Err())
	}
}

// logStreamLines logs every line of output. Lines longer than
// scannerMaxBufferSize (Ansible prints whole module results at -vvv) are
// truncated instead of aborting, so the pipe is always drained and the child
// process never blocks on a full pipe.
func logStreamLines(output io.Reader, logPrefix, streamName string, onLine func(line string)) {
	streamLines(output, logPrefix, streamName, true, nil, onLine)
}

// suppressedOutputTerminal returns where child output goes while it is not
// logged: stderr when it is a terminal, otherwise nil (nothing is shown).
// Tests replace it.
var suppressedOutputTerminal = func() io.Writer { return terminalWriter(os.Stderr) }

// terminalWriter returns file if it is a terminal, otherwise nil.
func terminalWriter(file *os.File) io.Writer {
	if file == nil || !term.IsTerminal(int(file.Fd())) { // #nosec G115 -- file descriptors fit in int.
		return nil
	}
	return file
}

// lineDisplay writes whole lines to a terminal, bypassing the log package;
// both output streams share it.
type lineDisplay struct {
	mu     sync.Mutex
	writer io.Writer
}

func (d *lineDisplay) writeLine(text string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, _ = io.WriteString(d.writer, text+"\n")
}

// credentialEnvNames are the environment variables that carry the raw sudo
// password for Ansible.
var credentialEnvNames = map[string]bool{"ANSIBLE_BECOME_PASS": true, "ANSIBLE_SUDO_PASS": true}

// minCredentialMaskLength is the shortest value, in characters (runes), that
// commandArgsForLogs masks; shorter values would garble unrelated arguments.
const minCredentialMaskLength = 4

// credentialEnvValues returns the non-empty values of the credential
// environment variables in environ.
func credentialEnvValues(environ []string) []string {
	var values []string
	for _, entry := range environ {
		if key, value, found := strings.Cut(entry, "="); found && credentialEnvNames[key] && value != "" {
			values = append(values, value)
		}
	}
	return values
}

// commandArgsForLogs returns the copy of args that logs and errors show. The
// credential values (at least minCredentialMaskLength runes, longest first) are
// replaced first: the key/value patterns stop at whitespace, so masking
// `ansible_password='two words'` first would leave "words'" behind.
func commandArgsForLogs(args []string, credentials []string) []string {
	credentials = slices.Clone(credentials)
	sort.Slice(credentials, func(i, j int) bool { return len(credentials[i]) > len(credentials[j]) })
	masked := make([]string, len(args))
	for index, arg := range args {
		for _, credential := range credentials {
			if utf8.RuneCountInString(credential) >= minCredentialMaskLength {
				arg = strings.ReplaceAll(arg, credential, "***REDACTED***")
			}
		}
		masked[index] = arg
	}
	return sanitizeCommandArgsForLogs(masked)
}

// streamLines reads output line by line, passes every line to onLine (if
// non-nil), logs it when logOutput is true and otherwise writes it to display
// (if non-nil). Lines longer than scannerMaxBufferSize are truncated.
func streamLines(output io.Reader, logPrefix, streamName string, logOutput bool, display *lineDisplay, onLine func(line string)) {
	reader := bufio.NewReaderSize(output, scannerInitialBufferSize)
	var line []byte
	truncated := false
	for {
		chunk, isPrefix, err := reader.ReadLine()
		if len(line) < scannerMaxBufferSize {
			line = append(line, chunk...)
		} else if len(chunk) > 0 {
			truncated = true
		}
		if err == nil && isPrefix {
			continue
		}
		if len(line) > 0 || truncated || err == nil {
			if len(line) > scannerMaxBufferSize {
				line = line[:scannerMaxBufferSize]
				truncated = true
			}
			text := string(line)
			if onLine != nil {
				onLine(text)
			}
			suffix := ""
			if truncated {
				suffix = " [line truncated]"
			}
			if logOutput {
				log.Printf("%s %s: %s%s", logPrefix, streamName, text, suffix)
			} else if display != nil {
				display.writeLine(text + suffix)
			}
		}
		line, truncated = line[:0], false
		if err != nil {
			if err != io.EOF {
				log.Printf("%s %s read error: %v", logPrefix, streamName, err)
			}
			return
		}
	}
}

func runCommandWithCombinedOutput(workingDir string, timeout time.Duration, executable string, args []string) (string, error) {
	return runCommandWithCombinedOutputWithEnv(workingDir, timeout, executable, args, nil)
}

func runCommandWithCombinedOutputWithEnv(workingDir string, timeout time.Duration, executable string, args []string, extraEnv []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// #nosec G204,G702 -- callers provide explicit executables and argv slices; no shell interpretation occurs.
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = workingDir
	cmd.Env = winpsenv.CommandEnv(executable, extraEnv)

	output, err := cmd.CombinedOutput()
	if err != nil {
		credentials := credentialEnvValues(append(os.Environ(), extraEnv...))
		return string(output), fmt.Errorf("command failed (%s %v): %w", executable, commandArgsForLogs(args, credentials), err)
	}

	return string(output), nil
}

func sanitizeCommandArgsForLogs(args []string) []string {
	if len(args) == 0 {
		return nil
	}

	sanitized := make([]string, len(args))
	for index, arg := range args {
		redacted := ansiblePasswordJSONRegex.ReplaceAllString(arg, `${1}***REDACTED***${2}`)
		redacted = ansiblePasswordKeyValueRegex.ReplaceAllString(redacted, `${1}***REDACTED***`)
		redacted = urlUserInfoRegex.ReplaceAllString(redacted, `${1}***REDACTED***@`)
		sanitized[index] = redacted
	}
	return sanitized
}
