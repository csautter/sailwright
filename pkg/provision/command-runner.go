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
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/csautter/dev-alchemy/internal/winpsenv"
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
// onLine gets the raw line, before credential redaction, so decisions taken
// from the output do not depend on it; only what is logged is redacted. onLine
// may be nil; when it is non-nil it is called from two goroutines (one per
// stream) and must be safe for concurrent use.
func runCommandWithStreamingLogsWithEnvAndObserver(workingDir string, timeout time.Duration, executable string, args []string, extraEnv []string, logPrefix string, onLine func(line string)) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	redact := newCredentialEnvRedactor(append(os.Environ(), extraEnv...))
	// #nosec G204,G702 -- callers provide explicit executables and argv slices; no shell interpretation occurs.
	cmd := exec.CommandContext(ctx, executable, args...)
	sanitizedArgs := commandArgsForLogs(args, redact)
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

	var streamsWG sync.WaitGroup

	streamOutput := func(output io.Reader, streamName string) {
		defer streamsWG.Done()
		logStreamLinesRedacted(output, logPrefix, streamName, redact, onLine)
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
	logStreamLinesRedacted(output, logPrefix, streamName, nil, onLine)
}

// credentialEnvNames are the environment variables that carry the raw sudo
// password for Ansible. A child such as Ansible can echo their values (for
// example with ANSIBLE_DEBUG=1), so logs redact them.
var credentialEnvNames = map[string]bool{"ANSIBLE_BECOME_PASS": true, "ANSIBLE_SUDO_PASS": true}

// minCredentialRedactLength is the shortest value, in characters (runes), that
// is redacted; shorter values would garble unrelated log output.
const minCredentialRedactLength = 4

// newCredentialEnvRedactor returns a function that replaces the values of
// credential environment variables in a log line, or nil when there are none.
func newCredentialEnvRedactor(environ []string) func(string) string {
	var values []string
	seen := map[string]bool{}
	for _, entry := range environ {
		key, value, found := strings.Cut(entry, "=")
		if !found || !credentialEnvNames[key] || utf8.RuneCountInString(value) < minCredentialRedactLength || seen[value] {
			continue
		}
		seen[value] = true
		values = append(values, value)
	}
	if len(values) == 0 {
		return nil
	}
	// Longer values first, so one value that contains another is fully redacted.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	pairs := make([]string, 0, 2*len(values))
	for _, value := range values {
		pairs = append(pairs, value, "***REDACTED***")
	}
	return strings.NewReplacer(pairs...).Replace
}

// commandArgsForLogs returns the copy of args that logs and errors show. The
// literal credential values are replaced first: the key/value patterns stop at
// whitespace, so masking `ansible_password='two words'` first would leave
// "words'" behind, where the literal redaction no longer matches.
func commandArgsForLogs(args []string, redact func(string) string) []string {
	if redact != nil {
		redacted := make([]string, len(args))
		for index, arg := range args {
			redacted[index] = redact(arg)
		}
		args = redacted
	}
	return sanitizeCommandArgsForLogs(args)
}

// logStreamLinesRedacted is logStreamLines with redact (if non-nil) applied to
// every logged line. onLine gets the raw line.
func logStreamLinesRedacted(output io.Reader, logPrefix, streamName string, redact func(string) string, onLine func(line string)) {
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
			suffix := ""
			if truncated {
				suffix = " [line truncated]"
			}
			text := string(line)
			if onLine != nil {
				onLine(text)
			}
			if redact != nil {
				text = redact(text)
			}
			log.Printf("%s %s: %s%s", logPrefix, streamName, text, suffix)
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
		redact := newCredentialEnvRedactor(append(os.Environ(), extraEnv...))
		return string(output), fmt.Errorf("command failed (%s %v): %w", executable, commandArgsForLogs(args, redact), err)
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
