package build

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

// Offline guard for the Ubuntu QEMU template: the golden inputs test evaluates
// local.qemu_source, local.qemu_args, local.qemu_argv_templating and
// local.qcow2_export_commands, so the template must hand the plugin exactly
// those values. The guard parses the template with the HCL parser Packer uses
// and checks the parsed structure against a fixed allow-list; comments,
// formatting and line breaks cannot hide anything from it.

// Allow-list of the attributes of the top-level qemu source block. Adding an
// attribute to the template fails TestUbuntuQemuSourceBlockUsesEvaluatedLocals
// until it is added here and, if it reaches the QEMU argv, to the offline
// contract (local.qemu_source and the golden inputs) deliberately.
var (
	// Attributes the plugin turns into QEMU argv: each takes its value from
	// local.qemu_source.<name>, which the golden inputs record.
	qemuSourceArgvAttributes = []string{
		"qemu_binary", "vm_name", "headless", "output_directory", "qmp_socket_path",
		"iso_url", "iso_checksum", "memory", "cpu_model", "disk_size", "disk_interface",
		"disk_cache", "disk_discard", "disk_detect_zeroes", "format", "display", "net_device",
		"efi_boot", "efi_firmware_code", "efi_firmware_vars", "efi_drop_efivars",
		"cd_label", "cd_content", "vnc_bind_address", "vnc_port_min", "vnc_port_max", "vnc_use_password",
	}
	// Attributes that never reach the QEMU argv; any value.
	qemuSourceOtherAttributes = []string{
		"vnc_password", "ssh_username", "ssh_password", "ssh_timeout",
		"boot_wait", "boot_command", "shutdown_command",
	}
	// Top-level block types the template may contain.
	qemuTemplateTopLevelBlocks = map[string]bool{"packer": true, "variable": true, "locals": true, "source": true, "build": true}
	// Block types the build block may contain directly.
	qemuTemplateBuildBlocks = map[string]bool{"provisioner": true, "post-processor": true}
)

const qemuBuildSource = "source.qemu.ubuntu"

// qemuSourceEvaluatedAttributes are the argv attributes taken from other
// evaluated locals, each with the only expression it may have.
var qemuSourceEvaluatedAttributes = map[string]func(hclsyntax.Expression) bool{
	// local.qemu_args[var.arch]
	"qemuargs": func(expr hclsyntax.Expression) bool {
		index, ok := expr.(*hclsyntax.IndexExpr)
		return ok && isHCLTraversal(index.Collection, "local", "qemu_args") && isHCLTraversal(index.Key, "var", "arch")
	},
	"communicator": func(expr hclsyntax.Expression) bool {
		return isHCLTraversal(expr, "local", "qemu_argv_templating", "communicator")
	},
}

// isHCLTraversal reports whether expr is exactly the traversal root.attr.attr...
func isHCLTraversal(expr hclsyntax.Expression, names ...string) bool {
	traversal, ok := expr.(*hclsyntax.ScopeTraversalExpr)
	if !ok || len(traversal.Traversal) != len(names) {
		return false
	}
	for index, step := range traversal.Traversal {
		var name string
		switch step := step.(type) {
		case hcl.TraverseRoot:
			if index != 0 {
				return false
			}
			name = step.Name
		case hcl.TraverseAttr:
			if index == 0 {
				return false
			}
			name = step.Name
		default:
			return false
		}
		if name != names[index] {
			return false
		}
	}
	return true
}

// isHCLStringList reports whether expr is a list of literal strings equal to want.
func isHCLStringList(expr hclsyntax.Expression, want ...string) bool {
	tuple, ok := expr.(*hclsyntax.TupleConsExpr)
	if !ok || len(tuple.Exprs) != len(want) {
		return false
	}
	for index, item := range tuple.Exprs {
		template, ok := item.(*hclsyntax.TemplateExpr)
		if !ok || !template.IsStringLiteral() {
			return false
		}
		value, diags := template.Value(nil)
		if diags.HasErrors() || !value.IsKnown() || value.IsNull() || value.AsString() != want[index] {
			return false
		}
	}
	return true
}

func hclBlockName(block *hclsyntax.Block) string {
	parts := []string{block.Type}
	for _, label := range block.Labels {
		parts = append(parts, fmt.Sprintf("%q", label))
	}
	return strings.Join(parts, " ")
}

// walkHCLBody calls visit for every block nested in body, at any depth.
func walkHCLBody(body *hclsyntax.Body, visit func(*hclsyntax.Block)) {
	for _, block := range body.Blocks {
		visit(block)
		walkHCLBody(block.Body, visit)
	}
}

// qemuTemplateShapeProblems parses the Ubuntu QEMU template and checks it
// against a fixed shape: one top-level source "qemu" "ubuntu" block whose
// attributes are all on the allow-list above, no other source block anywhere,
// and a single build block that binds it with exactly
// sources = ["source.qemu.ubuntu"] and exports with
// local.qcow2_export_commands. Anything else is a problem.
func qemuTemplateShapeProblems(template string) []string {
	file, diags := hclsyntax.ParseConfig([]byte(template), ubuntuQemuTemplatePath, hcl.InitialPos)
	if len(diags) > 0 {
		return []string{fmt.Sprintf("failed to parse the template: %s", diags.Error())}
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return []string{fmt.Sprintf("unexpected template body %T", file.Body)}
	}

	var problems []string
	for name := range body.Attributes {
		problems = append(problems, fmt.Sprintf("unexpected top-level attribute %s", name))
	}
	var sources, builds []*hclsyntax.Block
	for _, block := range body.Blocks {
		switch {
		case !qemuTemplateTopLevelBlocks[block.Type]:
			problems = append(problems, fmt.Sprintf("top-level block %s is not on the allow-list", hclBlockName(block)))
		case block.Type == "source":
			sources = append(sources, block)
		case block.Type == "build":
			builds = append(builds, block)
		}
	}

	// No source block other than the top-level one, at any depth, and only the
	// build block declares sources.
	sourcesDeclarations := 0
	countSources := func(body *hclsyntax.Body) {
		if _, ok := body.Attributes["sources"]; ok {
			sourcesDeclarations++
		}
	}
	countSources(body)
	walkHCLBody(body, func(block *hclsyntax.Block) {
		countSources(block.Body)
		nestedSource := block.Type == "source" && !containsBlock(sources, block)
		dynamicSource := block.Type == "dynamic" && len(block.Labels) > 0 && block.Labels[0] == "source"
		if nestedSource || dynamicSource {
			problems = append(problems, fmt.Sprintf("expected exactly one source block, the top-level source \"qemu\" \"ubuntu\", found a nested %s", hclBlockName(block)))
		}
	})
	if sourcesDeclarations != 1 {
		problems = append(problems, fmt.Sprintf("expected exactly one sources declaration, found %d", sourcesDeclarations))
	}

	if len(sources) != 1 || len(sources[0].Labels) != 2 || sources[0].Labels[0] != "qemu" || sources[0].Labels[1] != "ubuntu" {
		names := make([]string, 0, len(sources))
		for _, block := range sources {
			names = append(names, hclBlockName(block))
		}
		problems = append(problems, fmt.Sprintf("expected exactly one source block, the top-level source \"qemu\" \"ubuntu\", found %d: %v", len(sources), names))
	} else {
		problems = append(problems, qemuSourceBlockProblems(sources[0])...)
	}

	if len(builds) != 1 {
		problems = append(problems, fmt.Sprintf("expected exactly one top-level build block, found %d", len(builds)))
	} else {
		problems = append(problems, qemuBuildBlockProblems(builds[0])...)
	}
	sort.Strings(problems)
	return problems
}

func containsBlock(blocks []*hclsyntax.Block, block *hclsyntax.Block) bool {
	for _, candidate := range blocks {
		if candidate == block {
			return true
		}
	}
	return false
}

func qemuSourceBlockProblems(source *hclsyntax.Block) []string {
	var problems []string
	for _, block := range source.Body.Blocks {
		problems = append(problems, fmt.Sprintf("unexpected nested block %s in the qemu source block (none are allowed)", hclBlockName(block)))
	}

	argv := map[string]bool{}
	for _, name := range qemuSourceArgvAttributes {
		argv[name] = true
	}
	other := map[string]bool{}
	for _, name := range qemuSourceOtherAttributes {
		other[name] = true
	}
	var unknown []string
	for name, attribute := range source.Body.Attributes {
		switch {
		case argv[name]:
			if !isHCLTraversal(attribute.Expr, "local", "qemu_source", name) {
				problems = append(problems, fmt.Sprintf("expected %s = local.qemu_source.%s in the qemu source block", name, name))
			}
		case qemuSourceEvaluatedAttributes[name] != nil:
			if !qemuSourceEvaluatedAttributes[name](attribute.Expr) {
				problems = append(problems, fmt.Sprintf("qemu source attribute %s must keep its evaluated local (local.qemu_args[var.arch] or local.qemu_argv_templating.communicator)", name))
			}
		case other[name]:
		default:
			unknown = append(unknown, name)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		problems = append(problems, fmt.Sprintf("qemu source attributes not on the allow-list: %s; add them to the allow-list and the offline argv contract deliberately", strings.Join(unknown, ", ")))
	}

	var missing []string
	for _, names := range [][]string{qemuSourceArgvAttributes, qemuSourceOtherAttributes} {
		for _, name := range names {
			if _, ok := source.Body.Attributes[name]; !ok {
				missing = append(missing, name)
			}
		}
	}
	for name := range qemuSourceEvaluatedAttributes {
		if _, ok := source.Body.Attributes[name]; !ok {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		problems = append(problems, fmt.Sprintf("expected the qemu source block to set %s", strings.Join(missing, ", ")))
	}
	return problems
}

func qemuBuildBlockProblems(build *hclsyntax.Block) []string {
	var problems []string
	if len(build.Labels) != 0 {
		problems = append(problems, fmt.Sprintf("unexpected build block labels %q", build.Labels))
	}
	for name, attribute := range build.Body.Attributes {
		if name != "sources" {
			problems = append(problems, fmt.Sprintf("build block attribute %s is not on the allow-list", name))
		} else if !isHCLStringList(attribute.Expr, qemuBuildSource) {
			problems = append(problems, fmt.Sprintf("expected the build block to declare sources = [%q] exactly", qemuBuildSource))
		}
	}
	if _, ok := build.Body.Attributes["sources"]; !ok {
		problems = append(problems, fmt.Sprintf("expected the build block to declare sources = [%q]", qemuBuildSource))
	}

	var postProcessors []*hclsyntax.Block
	for _, block := range build.Body.Blocks {
		if !qemuTemplateBuildBlocks[block.Type] {
			problems = append(problems, fmt.Sprintf("build block child %s is not on the allow-list", hclBlockName(block)))
		}
		if block.Type == "post-processor" {
			postProcessors = append(postProcessors, block)
		}
	}
	// The export the golden inputs record as export_commands.
	exportOK := len(postProcessors) == 1 && len(postProcessors[0].Labels) == 1 && postProcessors[0].Labels[0] == "shell-local" &&
		len(postProcessors[0].Body.Blocks) == 0 && len(postProcessors[0].Body.Attributes) == 1
	if exportOK {
		inline, ok := postProcessors[0].Body.Attributes["inline"]
		exportOK = ok && isHCLTraversal(inline.Expr, "local", "qcow2_export_commands")
	}
	if !exportOK {
		problems = append(problems, "expected one export post-processor \"shell-local\" with only inline = local.qcow2_export_commands")
	}
	return problems
}
