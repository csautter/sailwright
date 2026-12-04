// Command fakecli imitates the sailwright CLI for gateway and E2E tests. It records
// every invocation (argv, cwd, environment) as a JSON line in $FAKE_CLI_RECORD and
// keeps VM state in $FAKE_CLI_STATE so list output reflects create/start/stop/destroy.
//
// Special targets: os "failos" exits 3, os "slowos" sleeps for a minute.
//
// VMs carry an instance id in "<state>.instance" (create writes a new one), reported
// by `vm info` and `vm identity`. A "create-fails-after-start" file in the state dir
// makes create leave a stopped VM and fail after writing $SAILWRIGHT_CREATE_STARTED_FILE.
// An "identity-delay" file holding a Go duration slows `vm identity` like Hyper-V.
//
// build writes console frames like the real VNC recording into
// $DEV_ALCHEMY_CACHE_DIR/<os>/qemu-out-<slug>-vncsnapshot.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
)

type invocation struct {
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
	Env  []string `json:"env"`
}

type target struct {
	Name   string            `json:"name"`
	OS     string            `json:"os"`
	Type   string            `json:"type"`
	Arch   string            `json:"arch"`
	Engine string            `json:"engine"`
	Fields map[string]string `json:"fields"`
	Exists *bool             `json:"exists,omitempty"`
	Addr   *string           `json:"address"`
}

var baseTargets = []target{
	{OS: "ubuntu", Type: "server", Arch: "amd64", Engine: "qemu"},
	{OS: "ubuntu", Type: "desktop", Arch: "amd64", Engine: "qemu"},
	{OS: "windows11", Arch: "amd64", Engine: "qemu"},
	{OS: "failos", Arch: "amd64", Engine: "qemu"},
	{OS: "slowos", Arch: "amd64", Engine: "qemu"},
	// Listed as unstable, like an emulated architecture.
	{OS: "ubuntu", Type: "server", Arch: "arm64", Engine: "qemu"},
}

func main() {
	record()
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Println("Usage: sailwright [command]")
		return
	}
	if args[0] == "--gateway-metadata" {
		if value := os.Getenv("FAKE_CLI_METADATA"); value != "" {
			fmt.Println(value)
		} else {
			fmt.Println(`{"schema_version":1,"lock_version":2,"version":"fake"}`)
		}
		return
	}
	if len(args) > 2 && args[0] == "vm" && args[1] == "identity" {
		id := targetID(append([]string{"identity"}, args[2:]...))
		typ, arch := targetTypeArch(args)
		if delay, err := time.ParseDuration(readState("identity-delay")); err == nil {
			time.Sleep(delay)
		}
		if readState("identity-exit") != "" {
			fmt.Fprintln(os.Stderr, "Error: identity inspection failed")
			os.Exit(1)
		}
		engine := "qemu"
		if override := readState("identity-engine"); override != "" {
			engine = override
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"schema_version": 1, "name": targetName(args), "os": args[2], "type": typ, "arch": arch, "engine": engine, "exists": readState(id) != "", "instance_id": readState(id + ".instance")})
		return
	}
	if len(args) > 2 && args[0] == "vm" && args[1] == "info" {
		targetArgs := append([]string{"info"}, args[2:]...)
		id := targetID(targetArgs)
		if !knownOS(args[2]) || readState(id) != "running" {
			fmt.Fprintln(os.Stderr, "VM is not running")
			os.Exit(1)
		}
		typ, arch := targetTypeArch(args)
		address := os.Getenv("FAKE_VM_ADDRESS")
		if address == "" {
			address = "192.0.2.10"
		}
		protocol, port := "ssh", 22
		if args[2] == "windows11" {
			protocol, port = "winrm", 5985
		}
		if delay, err := time.ParseDuration(os.Getenv("FAKE_VM_INFO_DELAY")); err == nil {
			time.Sleep(delay)
		}
		if warning := os.Getenv("FAKE_VM_INFO_WARNING"); warning != "" {
			fmt.Fprintln(os.Stderr, warning)
		}
		password := os.Getenv("FAKE_VM_PASSWORD")
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"schema_version": 1, "name": targetName(args), "os": args[2], "type": typ, "arch": arch, "engine": "qemu", "state": "running", "address": address, "network_mode": "unknown", "protocol": protocol, "port": port, "username": "packer", "password": password, "instance_id": readState(id + ".instance")})
		return
	}
	if args[0] == "__session" {
		// Reports how the gateway started this process.
		fmt.Println(sessionInfo())
		return
	}
	if args[len(args)-1] == "--help" {
		fmt.Printf("Usage: sailwright %s [flags]\n", strings.Join(args[:len(args)-1], " "))
		return
	}
	if len(args) >= 2 && args[1] == "list" {
		// A "list-hold" state file holds every listing until it is removed, like a
		// slow host (bounded so a failed test cannot hang). Stat, not read: an open
		// handle would block the removal on Windows.
		for deadline := time.Now().Add(time.Minute); listingHeld() && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		if args[0] == "destroy" {
			if status := readState("destroy-list-exit"); status != "" {
				os.Exit(1)
			}
			if response := readState("destroy-list-output"); response != "" {
				fmt.Println(response)
				return
			}
		}
		if readState("named-discovery-failure") != "" {
			// Like the real CLI: warn, list only the defaults and exit 0.
			fmt.Fprintln(os.Stderr, "warning: cannot discover named VM instances: provider unavailable")
			printListingOf(args[0], false)
			return
		}
		printListing(args[0])
		return
	}

	command := args[0]
	osName := ""
	if len(args) > 1 {
		osName = args[1]
	}
	switch osName {
	case "failos":
		fmt.Println("simulated failure")
		os.Exit(3)
	case "slowos":
		fmt.Println("sleeping")
		time.Sleep(time.Minute)
		return
	}

	if command != "install" && command != "pull" && !knownOS(osName) {
		fmt.Fprintf(os.Stderr, "Error: ❌ invalid combination: OS=%s\n", osName)
		os.Exit(1)
	}

	id := targetID(args)
	switch command {
	case "build":
		writeConsoleFrames(args)
		fmt.Println("build ok")
	case "install", "pull":
		fmt.Printf("%s ok\n", command)
	case "create":
		// Like the real CLI, create refuses an existing VM.
		if readState(id) != "" {
			fmt.Fprintf(os.Stderr, "Error: VM for %s already exists\n", id)
			os.Exit(1)
		}
		if marker := os.Getenv("SAILWRIGHT_CREATE_STARTED_FILE"); marker != "" {
			_ = os.WriteFile(marker, []byte(id+"\n"), 0o600) // #nosec G703 -- test fixture.
		}
		writeState(id, "stopped")
		writeState(id+".instance", fmt.Sprintf("fake-%d", time.Now().UnixNano()))
		if readState("create-fails-after-start") != "" {
			fmt.Fprintln(os.Stderr, "Error: deployment failed after the VM was defined")
			os.Exit(4)
		}
		fmt.Println("created")
	case "start":
		writeState(id, "running")
		fmt.Println("started")
	case "stop":
		if readState(id) != "" {
			writeState(id, "stopped")
		}
		fmt.Println("stopped")
	case "destroy":
		removeState(id)
		fmt.Println("destroyed")
	case "provision":
		printPlaybook(args)
		changed := 2
		if readState(id+".provisioned") != "" && !contains(args, "--check") {
			changed = 0
		}
		if !contains(args, "--check") {
			writeState(id+".provisioned", "yes")
		}
		fmt.Printf("PLAY RECAP *********\n%s : ok=5 changed=%d unreachable=0 failed=0 skipped=1\n", osName, changed)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", command)
		os.Exit(1)
	}
}

// printPlaybook echoes the playbook content so tests can see what was executed.
func printPlaybook(args []string) {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--become-password-file" {
			// Echo the password so tests can check that it is redacted.
			if data, err := os.ReadFile(args[i+1]); err == nil { // #nosec G304 G703 -- test fixture.
				fmt.Printf("BECOME-PASSWORD: %s\n", data)
			}
		}
		if args[i] == "--playbook" {
			if data, err := os.ReadFile(args[i+1]); err == nil { // #nosec G304 G703 -- test fixture.
				fmt.Printf("PLAYBOOK: %s\n", strings.TrimSpace(string(data)))
			}
		}
	}
}

func printListing(command string) { printListingOf(command, true) }

func printListingOf(command string, includeNamed bool) {
	targets := append([]target(nil), baseTargets...)
	entries, _ := os.ReadDir(os.Getenv("FAKE_CLI_STATE"))
	for _, entry := range entries {
		if !includeNamed {
			break
		}
		if state := readState(entry.Name()); state != "running" && state != "stopped" {
			continue
		}
		for _, base := range baseTargets {
			prefix := fmt.Sprintf("%s-%s-%s-", base.OS, base.Type, base.Arch)
			if strings.HasPrefix(entry.Name(), prefix) {
				base.Name = strings.TrimPrefix(entry.Name(), prefix)
				targets = append(targets, base)
				break
			}
		}
	}
	if command == "provision" {
		targets = append(targets, target{OS: "local", Engine: "local"})
	}
	for i := range targets {
		id := fmt.Sprintf("%s-%s-%s", targets[i].OS, targets[i].Type, targets[i].Arch)
		if targets[i].Name != "" {
			id += "-" + targets[i].Name
		}
		state := readState(id)
		if state == "" {
			state = "missing"
		}
		start, create := "ready to start", "already created"
		switch state {
		case "missing":
			start, create = "create required", "ready to create"
		case "running":
			start = "already running"
		}
		status := "stable"
		if targets[i].Arch == "arm64" {
			status = "unstable"
		}
		// Mirrors the columns of the real `start list` and `create list`.
		targets[i].Fields = map[string]string{"state": state, "start": start, "create": create, "status": status}
		if command == "destroy" {
			if state == "missing" {
				targets[i].Fields = map[string]string{"state": "missing", "destroy": "already absent"}
			} else {
				targets[i].Fields = map[string]string{"state": "exists", "destroy": "ready to destroy"}
			}
		}
		if command == "create" {
			exists := state != "missing"
			targets[i].Exists = &exists
		}
	}
	out, _ := json.Marshal(map[string]any{"schema_version": 2, "targets": targets})
	fmt.Println("diagnostic line before the document")
	fmt.Println(string(out))
}

// targetTypeArch reads the CLI defaults and flags of `vm <info|identity> <os> ...`.
func targetTypeArch(args []string) (string, string) {
	typ, arch := "", "amd64"
	if args[2] == "ubuntu" {
		typ = "server"
	}
	for i := 3; i+1 < len(args); i++ {
		if args[i] == "--type" {
			typ = args[i+1]
		}
		if args[i] == "--arch" {
			arch = args[i+1]
		}
	}
	if args[2] != "ubuntu" {
		typ = ""
	}
	return typ, arch
}

func targetID(args []string) string {
	osName, osType, arch := "", "", "amd64"
	if len(args) > 1 {
		osName = args[1]
	}
	for i := 2; i < len(args)-1; i++ {
		switch args[i] {
		case "--type":
			osType = args[i+1]
		case "--arch":
			arch = args[i+1]
		}
	}
	id := fmt.Sprintf("%s-%s-%s", osName, osType, arch)
	if name := targetName(args); name != "" {
		id += "-" + name
	}
	return id
}

// writeConsoleFrames writes two frames: a dark screen and one with a bright "dialog".
func writeConsoleFrames(args []string) {
	cache := os.Getenv("DEV_ALCHEMY_CACHE_DIR")
	if cache == "" {
		return
	}
	osName, osType, arch := args[1], "", "amd64"
	for i := 2; i < len(args)-1; i++ {
		switch args[i] {
		case "--type":
			osType = args[i+1]
		case "--arch":
			arch = args[i+1]
		}
	}
	slug := osName
	if osType != "" {
		slug += "-" + osType
	}
	dir := filepath.Join(cache, osName, "qemu-out-"+slug+"-"+arch+"-vncsnapshot")
	if err := os.MkdirAll(dir, 0o700); err != nil { // #nosec G703 -- test fixture path below the managed cache dir.
		return
	}
	for i, dialog := range []bool{false, true} {
		img := image.NewGray(image.Rect(0, 0, 320, 240))
		for y := 0; y < 240; y++ {
			for x := 0; x < 320; x++ {
				value := uint8(20)
				if dialog && x > 80 && x < 240 && y > 60 && y < 180 {
					value = 230
				}
				img.SetGray(x, y, color.Gray{Y: value})
			}
		}
		path := filepath.Join(dir, fmt.Sprintf("qemu.vnc%05d.jpg", i+1))
		f, err := os.Create(path) // #nosec G304 G703 -- test fixture path below the managed cache dir.
		if err != nil {
			return
		}
		_ = jpeg.Encode(f, img, nil)
		_ = f.Close()
		// Distinct modification times order the frames.
		later := time.Now().Add(time.Duration(i) * time.Second)
		_ = os.Chtimes(path, later, later)
	}
}

func record() {
	path := os.Getenv("FAKE_CLI_RECORD")
	if path == "" {
		return
	}
	cwd, _ := os.Getwd()
	env := os.Environ()
	sort.Strings(env)
	line, _ := json.Marshal(invocation{Argv: os.Args[1:], Cwd: cwd, Env: env})
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 G703 -- test fixture path from the harness.
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

func stateFile(id string) string {
	dir := os.Getenv("FAKE_CLI_STATE")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, id)
}

func listingHeld() bool {
	path := stateFile("list-hold")
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func readState(id string) string {
	path := stateFile(id)
	if path == "" {
		return ""
	}
	data, err := readStateFile(path, os.ReadFile)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "read state %s: %v\n", path, err)
		os.Exit(1)
	}
	return string(data)
}

// Replacing a file on Windows can temporarily deny a new reader access. Such an
// error does not mean the VM is missing. Retry it, just as replaceState retries a
// rename blocked by an existing reader; genuine absence is returned immediately.
func readStateFile(path string, readFile func(string) ([]byte, error)) ([]byte, error) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := readFile(path)
		// ERROR_SHARING_VIOLATION (32) is not classified as permission by Go.
		transient := os.IsPermission(err) || (runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(32)))
		if !transient || time.Now().After(deadline) {
			return data, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func writeState(id, state string) {
	if path := stateFile(id); path != "" {
		if err := replaceState(path, state); err != nil {
			fmt.Fprintf(os.Stderr, "write state %s: %v\n", path, err)
			os.Exit(1)
		}
	}
}

// Listings run concurrently with lifecycle commands. Publish the complete state
// with a rename so a reader never sees a truncated file as a missing VM.
func replaceState(path, state string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(state)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	// Windows may temporarily refuse replacement while a listing has it open.
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := os.Rename(f.Name(), path)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func removeState(id string) {
	if path := stateFile(id); path != "" {
		removeFile(path)
		removeFile(path + ".provisioned")
		removeFile(path + ".instance")
	}
}

// removeFile retries because the gateway's background `list` refresh may be reading the file:
// Windows refuses to delete a file another process has open (sharing violation).
func removeFile(path string) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(os.Stderr, "remove state %s: %v\n", path, err)
			os.Exit(1)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func knownOS(osName string) bool {
	if osName == "local" {
		return true
	}
	for _, t := range baseTargets {
		if t.OS == osName {
			return true
		}
	}
	return false
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func targetName(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--name" {
			return args[i+1]
		}
	}
	return ""
}
