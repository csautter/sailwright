package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"runtime"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	tierSafe           = "safe"
	tierApproval       = "approval"
	defaultOutputChunk = 64 << 10
	maxOutputChunk     = 1 << 20
	maxAgentNoteLength = 2000
	serverInstructions = `This server drives the sailwright CLI on the host machine through a fixed policy.

- Right after the gateway started it loads the host's targets for a few seconds. Until then gateway_info reports targets_loading: true, and every tool except gateway_info, list_targets, command_help and the job_* tools returns a "still loading targets" error before any approval or workspace check: wait a few seconds and call it again.
- Safe tools (vm_*, artifact_pull, list_targets, command_help) run immediately. VMs this gateway did not create may belong to the operator: lifecycle tools on them wait for approval, and vm_info asks the operator for access first; call it again after approval.
- provision_local, install and run_cli calls outside the safe set wait for a human to approve them on the host terminal. You cannot approve them yourself. Explain why you need the call in the "reason" field.
- Long operations are jobs: poll job_status and read job_output with the returned next_offset. Only one job runs at a time.
- Use list_targets first to see which os/type/arch combinations exist on this host.
- For run_cli with files from your workspace, set bundle_root to the directory that contains them and use absolute paths below it; the gateway runs a read-only snapshot of that directory.
- If bundle_root is rejected as outside a configured agent workspace (gateway_info.agent_workspaces), register your workspace once with workspace_register instead of asking for a gateway.yaml edit. Use $SAILWRIGHT_HOST_WORKSPACE as host_path when it is set; otherwise ask the user for the host path of the checkout.
- Builds can print nothing for a long time while the installer runs in the VM. job_status shows last_output_at, screen_changed_at (visible console changes) and stuck_suspected (a hint only). Call job_screenshot only when the user asks to see the VM console; a human on the host can watch the live view shown in the gateway terminal.`
)

func (g *Gateway) newMCPServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "sailwright-gateway", Version: g.version}, &mcp.ServerOptions{
		Instructions: serverInstructions,
	})

	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(server, &mcp.Tool{Name: "gateway_info", Description: "Describe the host, the pinned sailwright binary, available tools and current targets.", Annotations: readOnly}, g.toolGatewayInfo)
	mcp.AddTool(server, &mcp.Tool{Name: "list_targets", Description: "Run `sailwright <command> list --json` and return the targets with their current state.", Annotations: readOnly}, g.toolListTargets)
	mcp.AddTool(server, &mcp.Tool{Name: "command_help", Description: "Show `sailwright [command] [list] --help`.", Annotations: readOnly}, g.toolCommandHelp)

	// Not read-only: for a VM the gateway did not create, the call asks the operator
	// for access, which also opens start, stop, provision and destroy.
	mcp.AddTool(server, &mcp.Tool{Name: "vm_info", Description: "Get guest connection credentials, SSH ProxyCommand config and Ansible inventory for a running managed VM. For a VM this gateway did not create, it asks the operator for access (credentials, tunnels and lifecycle tools) and fails until they approve."}, g.toolVMInfo)
	mcp.AddTool(server, &mcp.Tool{Name: "vm_build", Description: "Build a VM image (safe set, starts a job)."}, g.toolBuild)
	mcp.AddTool(server, &mcp.Tool{Name: "vm_create", Description: "Create a VM from a built image (safe set, starts a job)."}, g.vmTool(OpCreate))
	mcp.AddTool(server, &mcp.Tool{Name: "vm_start", Description: "Start a VM (safe set, starts a job)."}, g.vmTool(OpStart))
	mcp.AddTool(server, &mcp.Tool{Name: "vm_stop", Description: "Stop a VM (safe set, starts a job)."}, g.vmTool(OpStop))
	mcp.AddTool(server, &mcp.Tool{Name: "vm_destroy", Description: "Destroy a VM (safe set, starts a job)."}, g.vmTool(OpDestroy))
	mcp.AddTool(server, &mcp.Tool{Name: "vm_provision", Description: "Provision a VM with an embedded playbook, optionally in check mode (safe set, starts a job)."}, g.toolProvision)
	mcp.AddTool(server, &mcp.Tool{Name: "artifact_pull", Description: "Pull a prebuilt VM artifact from an allowlisted OCI registry (safe set, starts a job)."}, g.toolPull)

	mcp.AddTool(server, &mcp.Tool{Name: "provision_local", Description: "Provision THIS HOST with an embedded playbook. Always needs human approval on the host."}, g.toolProvisionLocal)
	mcp.AddTool(server, &mcp.Tool{Name: "install", Description: "Install sailwright host dependencies. Always needs human approval on the host."}, g.toolInstall)
	mcp.AddTool(server, &mcp.Tool{Name: "workspace_register", Description: workspaceRegisterDescription}, g.toolWorkspaceRegister)
	mcp.AddTool(server, &mcp.Tool{Name: "run_cli", Description: "Run any sailwright command line. Calls inside the safe set run directly; everything else (paths, args after --, other commands) waits for human approval on the host."}, g.toolRunCLI)

	mcp.AddTool(server, &mcp.Tool{Name: "job_status", Description: "Get the state of a job.", Annotations: readOnly}, g.toolJobStatus)
	mcp.AddTool(server, &mcp.Tool{Name: "job_output", Description: "Read job output from an offset; continue with next_offset.", Annotations: readOnly}, g.toolJobOutput)
	mcp.AddTool(server, &mcp.Tool{Name: "job_cancel", Description: "Cancel a pending or running job."}, g.toolJobCancel)
	mcp.AddTool(server, &mcp.Tool{Name: "job_list", Description: "List recent jobs.", Annotations: readOnly}, g.toolJobList)
	mcp.AddTool(server, &mcp.Tool{Name: "job_screenshot", Description: "Show the VM console of a build job as an image (recorded during QEMU builds). Use it when the user asks to see the VM; job_status already reports whether the console still changes.", Annotations: readOnly}, g.toolJobScreenshot)
	server.AddReceivingMiddleware(g.refuseDuringStartupMiddleware)
	return server
}

// toolsAllowedDuringStartup run while the startup refresh still loads targets.
// They do not resolve a target: gateway_info reports the partial catalog with
// targets_loading, list_targets runs its own listing, and the job tools only
// see jobs, which cannot exist before the targets are loaded. Every other tool
// is refused until then, so add a new tool here only if it never resolves a
// target or playbook.
var toolsAllowedDuringStartup = map[string]bool{
	"gateway_info":   true,
	"list_targets":   true,
	"command_help":   true,
	"job_status":     true,
	"job_output":     true,
	"job_cancel":     true,
	"job_list":       true,
	"job_screenshot": true,
}

// startupRetryMessage is the tool error while the startup refresh still runs.
const startupRetryMessage = "the gateway is still loading targets from the pinned sailwright binary; retry in a few seconds (gateway_info reports targets_loading until then)"

// refuseDuringStartupMiddleware answers every other tool call with a retryable
// error until the startup refresh has filled the catalog. It does not wait: the
// SDK cancels a handler with its HTTP request only on newer protocol versions,
// so a waiting call could still start a job after its client gave up.
func (g *Gateway) refuseDuringStartupMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil && !toolsAllowedDuringStartup[call.Params.Name] && g.TargetsLoading() {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: startupRetryMessage}}}, nil
		}
		return next(ctx, method, req)
	}
}

// ---- inputs and outputs ----

type emptyInput struct{}

// GatewayInfo describes the gateway to agents.
type GatewayInfo struct {
	GatewayVersion  string              `json:"gateway_version"`
	HostOS          string              `json:"host_os"`
	HostArch        string              `json:"host_arch"`
	BinarySHA256    string              `json:"binary_sha256"`
	BinarySource    string              `json:"binary_source"`
	DataDir         string              `json:"data_dir"`
	ApprovalEnabled bool                `json:"approval_enabled"`
	SafeTools       []string            `json:"safe_tools"`
	ApprovalTools   []string            `json:"approval_tools"`
	Playbooks       []string            `json:"playbooks"`
	PullAllowlist   []string            `json:"pull_allowlist"`
	AgentWorkspaces []string            `json:"agent_workspaces"`
	ActiveJob       string              `json:"active_job,omitempty"`
	Targets         map[string][]string `json:"targets"`
	TargetErrors    map[string]string   `json:"target_errors,omitempty"`
	// TargetsLoading is true while the startup refresh runs; targets and playbooks
	// are incomplete until then, and VM tools ask the agent to retry.
	TargetsLoading bool          `json:"targets_loading,omitempty"`
	VMAccess       string        `json:"vm_access"`
	Limits         GatewayLimits `json:"limits"`
}

// GatewayLimits are the operator-configured limits an agent can run into.
type GatewayLimits struct {
	MaxInstances       int   `json:"max_instances"`
	JobTimeoutSeconds  int64 `json:"job_timeout_seconds"`
	ApprovalTTLSeconds int64 `json:"approval_ttl_seconds"`
	OutputLimitBytes   int   `json:"output_limit_bytes"`
	SnapshotMaxBytes   int64 `json:"snapshot_max_bytes"`
	SnapshotMaxFiles   int   `json:"snapshot_max_files"`
	// MinFreeDiskGB is the free space required before build, create and pull; 0 means
	// the check is disabled.
	MinFreeDiskGB int `json:"min_free_disk_gb"`
}

type listTargetsInput struct {
	Command string `json:"command" jsonschema:"one of build, create, start, stop, destroy, provision, pull, push"`
}

// ListTargetsOutput is the result of list_targets.
type ListTargetsOutput struct {
	Command string   `json:"command"`
	Targets []Target `json:"targets"`
}

type commandHelpInput struct {
	Command string `json:"command,omitempty" jsonschema:"sailwright command, empty for the root help"`
	List    bool   `json:"list,omitempty" jsonschema:"show help for '<command> list'"`
}

// HelpOutput is the result of command_help.
type HelpOutput struct {
	Text string `json:"text"`
}

type vmTargetInput struct {
	Name string `json:"name,omitempty" jsonschema:"optional VM instance name; omit for the default instance"`
	OS   string `json:"os" jsonschema:"target OS as listed by list_targets, e.g. ubuntu or windows11"`
	Type string `json:"type,omitempty" jsonschema:"OS type, e.g. server or desktop (only for OSes that list a type)"`
	Arch string `json:"arch,omitempty" jsonschema:"architecture, defaults to amd64"`
}

type buildInput struct {
	OS       string `json:"os" jsonschema:"target OS as listed by list_targets"`
	Type     string `json:"type,omitempty" jsonschema:"OS type, e.g. server or desktop"`
	Arch     string `json:"arch,omitempty" jsonschema:"architecture, defaults to amd64"`
	Engine   string `json:"engine,omitempty" jsonschema:"virtualization engine when several are listed"`
	Headless bool   `json:"headless,omitempty"`
	Verbose  bool   `json:"verbose,omitempty"`
	NoCache  bool   `json:"no_cache,omitempty"`
}

type provisionInput struct {
	Name      string `json:"name,omitempty" jsonschema:"optional VM instance name; omit for the default instance"`
	OS        string `json:"os" jsonschema:"target VM OS as listed by list_targets"`
	Type      string `json:"type,omitempty"`
	Arch      string `json:"arch,omitempty"`
	Check     bool   `json:"check,omitempty" jsonschema:"run ansible-playbook in check mode"`
	Verbosity *int   `json:"verbosity,omitempty" jsonschema:"Ansible verbosity 0-4"`
	Playbook  string `json:"playbook,omitempty" jsonschema:"name of an embedded playbook (see gateway_info.playbooks); empty uses the default"`
}

type pullInput struct {
	Ref    string `json:"ref" jsonschema:"OCI reference inside the gateway pull_allowlist"`
	OS     string `json:"os"`
	Type   string `json:"type,omitempty"`
	Arch   string `json:"arch,omitempty"`
	Engine string `json:"engine,omitempty"`
}

type provisionLocalInput struct {
	Check    bool   `json:"check,omitempty" jsonschema:"run in check mode (still runs Ansible on the host)"`
	Playbook string `json:"playbook,omitempty" jsonschema:"name of an embedded playbook; empty uses the default"`
	// NoAskBecomePass passes --no-ask-become-pass: the run does not ask for the
	// sudo password. Approval is still required.
	NoAskBecomePass bool   `json:"no_ask_become_pass,omitempty" jsonschema:"pass --no-ask-become-pass when no task needs the sudo password (non-root runs otherwise stop without approve-sudo or a supplied password)"`
	Reason          string `json:"reason,omitempty" jsonschema:"why this is needed; shown to the human approver"`
}

type installInput struct {
	WithGo     bool   `json:"with_go,omitempty"`
	VirtualBox bool   `json:"virtualbox,omitempty"`
	HyperV     bool   `json:"hyperv,omitempty" jsonschema:"Windows only: also enable Hyper-V (needs a host restart)"`
	Vagrant    bool   `json:"vagrant,omitempty" jsonschema:"Windows only: also install Vagrant, needed to create and run VMs"`
	Reason     string `json:"reason,omitempty" jsonschema:"why this is needed; shown to the human approver"`
}

type runCLIInput struct {
	Args       []string `json:"args" jsonschema:"sailwright arguments without the program name"`
	BundleRoot string   `json:"bundle_root,omitempty" jsonschema:"absolute directory in your workspace that holds files referenced by args; it is snapshotted read-only"`
	Reason     string   `json:"reason,omitempty" jsonschema:"why this is needed; shown to the human approver"`
}

type jobIDInput struct {
	JobID string `json:"job_id"`
}

type jobOutputInput struct {
	JobID    string `json:"job_id"`
	Offset   int64  `json:"offset,omitempty" jsonschema:"absolute byte offset; use next_offset from the previous call"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"maximum bytes to return (default 65536)"`
}

// JobOutputResult is the result of job_output.
type JobOutputResult struct {
	OutputChunk
	State    JobState `json:"state"`
	ExitCode *int     `json:"exit_code,omitempty"`
}

// JobListOutput is the result of job_list.
type JobListOutput struct {
	Jobs []JobView `json:"jobs"`
}

type jobScreenshotInput struct {
	JobID string `json:"job_id"`
	Index int    `json:"index,omitempty" jsonschema:"0 is the newest frame, 1 the one before, up to frames_available-1"`
}

// ScreenshotInfo describes the frame returned by job_screenshot, or why there is none.
type ScreenshotInfo struct {
	JobID                  string    `json:"job_id"`
	State                  JobState  `json:"state"`
	Available              bool      `json:"available"`
	Reason                 string    `json:"reason,omitempty"`
	Index                  int       `json:"index"`
	FramesAvailable        int       `json:"frames_available"`
	CapturedAt             time.Time `json:"captured_at,omitzero"`
	AgeSeconds             int64     `json:"age_seconds,omitempty"`
	ScreenChangedAt        time.Time `json:"screen_changed_at,omitzero"`
	ScreenUnchangedSeconds int64     `json:"screen_unchanged_seconds,omitempty"`
	StuckSuspected         bool      `json:"stuck_suspected,omitempty"`
	LiveView               string    `json:"live_view,omitempty"`
}

// ---- handlers ----

func (g *Gateway) toolGatewayInfo(_ context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, GatewayInfo, error) {
	// Sample the startup state before the snapshots: when the refresh ends in
	// between, the data is complete and only the flag errs on the safe side.
	loading := g.TargetsLoading()
	grammar := g.grammar()
	var workspaces []string
	for _, mapping := range g.workspaces.All() {
		workspaces = append(workspaces, mapping.Agent)
	}
	return nil, GatewayInfo{
		GatewayVersion:  g.version,
		HostOS:          runtime.GOOS,
		HostArch:        runtime.GOARCH,
		BinarySHA256:    g.pinned.SHA256,
		BinarySource:    g.pinned.Source,
		DataDir:         g.cfg.DataDir,
		ApprovalEnabled: g.approver.Enabled(),
		SafeTools:       []string{"list_targets", "command_help", "vm_info", "vm_build", "vm_create", "vm_start", "vm_stop", "vm_destroy", "vm_provision", "artifact_pull", "job_screenshot", "run_cli (safe subset)"},
		ApprovalTools:   []string{"provision_local", "install", "workspace_register", "run_cli (everything else)"},
		Playbooks:       grammar.Playbooks,
		PullAllowlist:   g.cfg.PullAllowlist,
		AgentWorkspaces: workspaces,
		ActiveJob:       g.jobs.Active(),
		Targets:         g.catalog.Summary(),
		TargetErrors:    g.catalog.Errors(),
		TargetsLoading:  loading,
		VMAccess:        "SSH and WinRM through vm_info and vm tunnel",
		Limits: GatewayLimits{
			MaxInstances:       g.cfg.MaxInstances,
			JobTimeoutSeconds:  int64(g.cfg.JobTimeoutValue.Seconds()),
			ApprovalTTLSeconds: int64(g.cfg.ApprovalTTLValue.Seconds()),
			OutputLimitBytes:   g.cfg.OutputLimitBytes,
			SnapshotMaxBytes:   g.cfg.SnapshotMaxBytes,
			SnapshotMaxFiles:   g.cfg.SnapshotMaxFiles,
			MinFreeDiskGB:      max(g.cfg.MinFreeDiskGB, 0),
		},
	}, nil
}

func (g *Gateway) toolListTargets(ctx context.Context, _ *mcp.CallToolRequest, in listTargetsInput) (*mcp.CallToolResult, ListTargetsOutput, error) {
	if !containsString(listCommands, in.Command) {
		return nil, ListTargetsOutput{}, fmt.Errorf("command must be one of %s", strings.Join(listCommands, ", "))
	}
	sequence := g.catalog.beginRefresh()
	targets, err := g.listTargets(ctx, in.Command)
	g.catalog.setRefresh(sequence, in.Command, targets, err)
	g.refreshPlaybooks()
	if err != nil {
		return nil, ListTargetsOutput{}, err
	}
	if targets == nil {
		targets = []Target{}
	}
	return nil, ListTargetsOutput{Command: in.Command, Targets: targets}, nil
}

func (g *Gateway) toolCommandHelp(ctx context.Context, _ *mcp.CallToolRequest, in commandHelpInput) (*mcp.CallToolResult, HelpOutput, error) {
	op := Operation{Kind: OpHelp}
	if in.Command != "" {
		op.HelpPath = []string{in.Command}
		if in.List {
			op.HelpPath = append(op.HelpPath, "list")
		}
	}
	if err := op.Validate(g.grammar()); err != nil {
		return nil, HelpOutput{}, err
	}
	output, _, err := g.runInfo(ctx, op.Argv(g.grammar()))
	if err != nil {
		return nil, HelpOutput{}, err
	}
	return nil, HelpOutput{Text: output.text}, nil
}

func (g *Gateway) toolBuild(ctx context.Context, req *mcp.CallToolRequest, in buildInput) (*mcp.CallToolResult, JobView, error) {
	op := Operation{Kind: OpBuild, OS: in.OS, Type: in.Type, Arch: in.Arch, Engine: in.Engine, Headless: in.Headless, Verbose: in.Verbose, NoCache: in.NoCache, Verbosity: -1}
	return g.submitSafe(ctx, "vm_build", op, req, structParams(in))
}

func (g *Gateway) vmTool(kind OpKind) func(context.Context, *mcp.CallToolRequest, vmTargetInput) (*mcp.CallToolResult, JobView, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, in vmTargetInput) (*mcp.CallToolResult, JobView, error) {
		op := Operation{Kind: kind, Name: in.Name, OS: in.OS, Type: in.Type, Arch: in.Arch, Verbosity: -1}
		return g.submitSafe(ctx, "vm_"+string(kind), op, req, structParams(in))
	}
}

func (g *Gateway) toolProvision(ctx context.Context, req *mcp.CallToolRequest, in provisionInput) (*mcp.CallToolResult, JobView, error) {
	verbosity := -1
	if in.Verbosity != nil {
		verbosity = *in.Verbosity
		if verbosity < 0 {
			return nil, JobView{}, errors.New("verbosity must be between 0 and 4")
		}
	}
	op := Operation{Kind: OpProvision, Name: in.Name, OS: in.OS, Type: in.Type, Arch: in.Arch, Check: in.Check, Verbosity: verbosity, Playbook: in.Playbook}
	return g.submitSafe(ctx, "vm_provision", op, req, structParams(in))
}

func (g *Gateway) toolPull(ctx context.Context, req *mcp.CallToolRequest, in pullInput) (*mcp.CallToolResult, JobView, error) {
	op := Operation{Kind: OpPull, Ref: in.Ref, OS: in.OS, Type: in.Type, Arch: in.Arch, Engine: in.Engine, Verbosity: -1}
	return g.submitSafe(ctx, "artifact_pull", op, req, structParams(in))
}

func (g *Gateway) toolProvisionLocal(_ context.Context, req *mcp.CallToolRequest, in provisionLocalInput) (*mcp.CallToolResult, JobView, error) {
	argv := []string{"provision", "local", "--yes"}
	if in.Check {
		argv = append(argv, "--check")
	}
	if in.Playbook != "" {
		grammar := g.grammar()
		if !containsString(grammar.Playbooks, in.Playbook) {
			return nil, JobView{}, fmt.Errorf("playbook %q is not an embedded playbook (available: %s)", in.Playbook, strings.Join(grammar.Playbooks, ", "))
		}
		argv = append(argv, "--playbook", embeddedPlaybookPath(grammar.PlaybookDir, in.Playbook))
	}
	if in.NoAskBecomePass {
		argv = append(argv, "--no-ask-become-pass")
	}
	return g.submitApproval("provision_local", argv, g.dirs.Work, nil, "local provisioning runs Ansible against this host", in.Reason, becomeSupported(argv), req, structParams(in))
}

func (g *Gateway) toolInstall(_ context.Context, req *mcp.CallToolRequest, in installInput) (*mcp.CallToolResult, JobView, error) {
	argv := []string{"install"}
	if in.WithGo {
		argv = append(argv, "--with-go")
	}
	if in.VirtualBox {
		argv = append(argv, "--virtualbox")
	}
	if in.HyperV {
		argv = append(argv, "--hyperv")
	}
	if in.Vagrant {
		argv = append(argv, "--vagrant")
	}
	return g.submitApproval("install", argv, g.dirs.Work, nil, "install changes host packages", in.Reason, false, req, structParams(in))
}

func (g *Gateway) toolRunCLI(ctx context.Context, req *mcp.CallToolRequest, in runCLIInput) (*mcp.CallToolResult, JobView, error) {
	if err := validateRawArgs(in.Args); err != nil {
		return nil, JobView{}, err
	}
	if err := rejectAskBecomePass(in.Args); err != nil {
		return nil, JobView{}, err
	}
	params := structParams(in)

	op, notSafe := ParseSafe(in.Args, g.grammar())
	if notSafe == nil {
		return g.submitSafe(ctx, "run_cli", op, req, params)
	}

	if active := g.jobs.Active(); active != "" {
		return nil, JobView{}, fmt.Errorf("%w (active job %s)", ErrBusy, active)
	}

	argv := append([]string(nil), in.Args...)
	dir := g.dirs.Work
	var snapshot *Snapshot
	bundleRoot := ""
	if in.BundleRoot != "" {
		hostRoot, mapping, err := TranslateAgentPath(in.BundleRoot, g.workspaces.All())
		if err != nil {
			return nil, JobView{}, err
		}
		// Canonicalize once so snapshot, path rewrite and risk assessment agree.
		bundleRoot = path.Clean(in.BundleRoot)
		// TranslateAgentPath vetted the path for the approval prompt; the snapshot
		// re-opens it through the workspace root so a later swap cannot escape.
		rel := strings.TrimPrefix(strings.TrimPrefix(bundleRoot, mapping.Agent), "/")
		if rel == "" {
			rel = "."
		}
		created, err := CreateConfinedSnapshot(bundleRoot, mapping, rel, hostRoot, g.dirs.Staging, SnapshotLimits{MaxBytes: g.cfg.SnapshotMaxBytes, MaxFiles: g.cfg.SnapshotMaxFiles})
		if err != nil {
			return nil, JobView{}, fmt.Errorf("snapshot bundle_root: %w", err)
		}
		snapshot = &created
		argv = RewriteBundlePaths(argv, created)
		dir = created.Dir
	}
	view, err := g.submitApprovalWithRisk("run_cli", argv, dir, snapshot, notSafe.Error(), in.Reason, AssessRisk(in.Args, bundleRoot), becomeSupported(in.Args), req, params)
	if err != nil && snapshot != nil {
		_ = RemoveSnapshot(snapshot.Dir)
	}
	return nil, view, err
}

func (g *Gateway) toolJobStatus(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, JobView, error) {
	view, ok := g.jobs.Get(in.JobID)
	if !ok {
		return nil, JobView{}, fmt.Errorf("unknown job %q", in.JobID)
	}
	return nil, view, nil
}

func (g *Gateway) toolJobOutput(_ context.Context, _ *mcp.CallToolRequest, in jobOutputInput) (*mcp.CallToolResult, JobOutputResult, error) {
	maxBytes := in.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultOutputChunk
	}
	if maxBytes > maxOutputChunk {
		maxBytes = maxOutputChunk
	}
	chunk, ok := g.jobs.Output(in.JobID, in.Offset, maxBytes)
	if !ok {
		return nil, JobOutputResult{}, fmt.Errorf("unknown job %q", in.JobID)
	}
	view, _ := g.jobs.Get(in.JobID)
	return nil, JobOutputResult{OutputChunk: chunk, State: view.State, ExitCode: view.ExitCode}, nil
}

func (g *Gateway) toolJobCancel(_ context.Context, _ *mcp.CallToolRequest, in jobIDInput) (*mcp.CallToolResult, JobView, error) {
	view, ok := g.jobs.Cancel(in.JobID)
	if !ok {
		return nil, JobView{}, fmt.Errorf("unknown job %q", in.JobID)
	}
	return nil, view, nil
}

func (g *Gateway) toolJobList(_ context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, JobListOutput, error) {
	return nil, JobListOutput{Jobs: g.jobs.List()}, nil
}

func (g *Gateway) toolJobScreenshot(_ context.Context, _ *mcp.CallToolRequest, in jobScreenshotInput) (*mcp.CallToolResult, ScreenshotInfo, error) {
	shot, err := g.jobs.Screenshot(in.JobID, in.Index)
	if err != nil {
		return nil, ScreenshotInfo{}, err
	}
	now := time.Now().UTC()
	info := ScreenshotInfo{
		JobID:           in.JobID,
		State:           shot.View.State,
		Available:       shot.Data != nil,
		Reason:          shot.Reason,
		Index:           in.Index,
		FramesAvailable: shot.Status.Frames,
		CapturedAt:      shot.Frame.CapturedAt,
		ScreenChangedAt: shot.Status.ChangedAt,
		StuckSuspected:  shot.Status.StuckSuspected,
	}
	if !info.CapturedAt.IsZero() {
		info.AgeSeconds = int64(now.Sub(info.CapturedAt).Seconds())
	}
	if !info.ScreenChangedAt.IsZero() {
		info.ScreenUnchangedSeconds = int64(now.Sub(info.ScreenChangedAt).Seconds())
	}
	if g.cfg.ViewAddr.IsValid() {
		info.LiveView = "a human on the host can watch the console live; the address is shown in the gateway terminal"
	}
	if shot.Data == nil {
		return nil, info, nil
	}
	// With Content set the SDK adds no JSON text of its own, so describe the frame here.
	summary, err := json.Marshal(info)
	if err != nil {
		return nil, ScreenshotInfo{}, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{Data: shot.Data, MIMEType: "image/jpeg"},
		&mcp.TextContent{Text: string(summary)},
	}}, info, nil
}

// ---- submission helpers ----

func (g *Gateway) submitSafe(ctx context.Context, tool string, op Operation, req *mcp.CallToolRequest, params map[string]any) (*mcp.CallToolResult, JobView, error) {
	grammar := g.grammar()
	if err := op.Validate(grammar); err != nil {
		return nil, JobView{}, err
	}
	if params == nil {
		params = map[string]any{}
	}
	if vmInstanceOps[op.Kind] || op.Kind == OpCreate {
		params["name"] = op.Name
	}
	spec := JobSpec{
		Tool:             tool,
		Tier:             tierSafe,
		Argv:             op.Argv(grammar),
		Dir:              g.dirs.Work,
		Timeout:          g.cfg.JobTimeoutValue,
		Params:           params,
		Peer:             peerOf(req),
		RequiresFreeDisk: op.Kind == OpBuild || op.Kind == OpCreate || op.Kind == OpPull,
		Target:           &JobTarget{Name: op.Name, Kind: op.Kind, OS: op.OS, Type: op.Type, Arch: op.Arch},
	}
	target := VMTarget{OS: op.OS, Type: op.Type, Arch: op.Arch, Name: op.Name}
	key := target.Key()
	switch op.Kind {
	case OpCreate:
		spec.BeforeRun = func(ctx context.Context) (func(), error) { return g.reserveInstance(ctx, target) }
		if err := g.watchCreate(&spec, target); err != nil {
			return nil, JobView{}, err
		}
	case OpDestroy:
		spec.OnFinished = func(_ string, succeeded bool) {
			if succeeded {
				g.recordOwnership(g.ownership.destroyed(key))
			}
		}
	}
	if vmInstanceOps[op.Kind] {
		foreign := &Escalation{
			Risk:    []string{riskForeignVM},
			NotSafe: fmt.Sprintf("VM %s was not created by this gateway and may be your own", key),
		}
		if !g.ownership.allowed(key) {
			if op.Kind == OpDestroy && target.Name != "" && g.namedDestroyTargetAbsent(ctx, target) {
				view, err := g.jobs.submit(spec, key)
				return nil, view, err
			}
			// A VM the gateway did not create, possibly the operator's: ask first.
			spec.Tier, spec.NeedsApproval = tierApproval, true
			spec.Risk, spec.NotSafe = foreign.Risk, foreign.NotSafe
		} else {
			// Confirming the instance queries the hypervisor, which can take minutes
			// on Hyper-V, so the job does it right before the command runs.
			spec.Recheck = func(ctx context.Context) *Escalation {
				if g.instanceAllowed(ctx, target) {
					return nil
				}
				return foreign
			}
		}
	}
	view, err := g.jobs.Submit(spec)
	return nil, view, err
}

// vmInstanceOps act on an existing VM, which may be the operator's (see vmOwnership).
var vmInstanceOps = map[OpKind]bool{OpStart: true, OpStop: true, OpDestroy: true, OpProvision: true}

func (g *Gateway) recordOwnership(err error) {
	if err != nil {
		fmt.Fprintf(g.console, "warning: cannot update the gateway VM ownership record: %v\n", err)
		_ = g.audit.Record(AuditEvent{Event: "ownership_error", Error: err.Error()})
	}
}

func (g *Gateway) submitApproval(tool string, argv []string, dir string, snapshot *Snapshot, notSafe string, note string, become bool, req *mcp.CallToolRequest, params map[string]any) (*mcp.CallToolResult, JobView, error) {
	view, err := g.submitApprovalWithRisk(tool, argv, dir, snapshot, notSafe, note, AssessRisk(argv, ""), become, req, params)
	return nil, view, err
}

func (g *Gateway) submitApprovalWithRisk(tool string, argv []string, dir string, snapshot *Snapshot, notSafe string, note string, risk []string, become bool, req *mcp.CallToolRequest, params map[string]any) (JobView, error) {
	becomeWarning := ""
	if become {
		becomeWarning = becomeRedirectWarning(argv)
	}
	return g.jobs.Submit(JobSpec{
		Tool:          tool,
		Tier:          tierApproval,
		Argv:          argv,
		Dir:           dir,
		Timeout:       g.cfg.JobTimeoutValue,
		Params:        params,
		Peer:          peerOf(req),
		Risk:          risk,
		Snapshot:      snapshot,
		NeedsApproval: true,
		NotSafe:       notSafe,
		AgentNote:     truncate(note, maxAgentNoteLength),
		Become:        become,
		BecomeWarning: becomeWarning,
	})
}

// becomeSupported reports whether a command runs Ansible against this host with sudo
// (local provisioning on Linux and macOS), so the operator may supply a sudo password.
// Windows local provisioning uses a temporary administrator account instead.
func becomeSupported(args []string) bool {
	if runtime.GOOS == "windows" || len(args) < 2 || args[0] != "provision" {
		return false
	}
	for i, arg := range args {
		if i == 0 {
			continue
		}
		if arg == "--" {
			return false
		}
		if !strings.HasPrefix(arg, "-") && !isFlagValue(args, i) {
			return arg == "local"
		}
	}
	return false
}

// becomeRedirectWarning explains why the sudo password of a become request may leave
// this host, or returns "". A custom inventory can point "local" at another host, and
// passthrough args reach ansible-playbook, where -i, --inventory-file or
// -e ansible_host=... do the same. Ansible accepts too many spellings to filter
// reliably, so the operator decides with this warning in the prompt.
func becomeRedirectWarning(args []string) string {
	var reasons []string
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--inventory-path" || strings.HasPrefix(arg, "--inventory-path=") {
			reasons = append(reasons, "--inventory-path")
			break
		}
	}
	if containsString(args, "--") {
		reasons = append(reasons, "Ansible args after --")
	}
	if len(reasons) == 0 {
		return ""
	}
	return strings.Join(reasons, " and ") + " can point the play at another host, which would then receive the sudo password"
}

func validateRawArgs(args []string) error {
	if len(args) == 0 {
		return errors.New("args must not be empty")
	}
	if len(args) > maxArgs {
		return fmt.Errorf("at most %d arguments are allowed", maxArgs)
	}
	for _, arg := range args {
		if len(arg) > maxArgLength {
			return fmt.Errorf("arguments must be shorter than %d bytes", maxArgLength)
		}
		if strings.ContainsRune(arg, 0) {
			return errors.New("arguments must not contain NUL bytes")
		}
	}
	return nil
}

// rejectAskBecomePass refuses `sailwright provision --ask-become-pass`: jobs have no
// terminal, so the CLI would fail after approval. The operator supplies the sudo
// password with approve-sudo instead.
func rejectAskBecomePass(args []string) error {
	for _, arg := range args {
		if arg == "--" {
			return nil
		}
		if arg == "-K" || arg == "--ask-become-pass" || strings.HasPrefix(arg, "--ask-become-pass=") {
			return errors.New("--ask-become-pass (-K) needs a terminal and is not available through the gateway; omit it, the operator can supply the sudo password with approve-sudo")
		}
	}
	return nil
}

func peerOf(req *mcp.CallToolRequest) string {
	if req == nil || req.Extra == nil || req.Extra.Header == nil {
		return ""
	}
	return req.Extra.Header.Get(peerHeader)
}

// structParams records tool parameters for the audit log.
func structParams(in any) map[string]any {
	return map[string]any{"input": in}
}
