package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// ======================================================================
// Swappable dependencies
//
// Package-level function vars so tests can stub Multipass and k3s calls.
// ======================================================================

var launch = launchInstance
var verify = verifyInstance
var verifyK3s = verifyK3sExists
var installK3s = installK3sOnVm
var getVmInfo = vmInfo
var getKubeconfig = fetchKubeconfig
var waitForNodeReadyCheck = waitForNodeReady
var listInstances = listMultipassInstances
var checkNodeReady = nodeReady
var deleteVM = deleteInstance
var getK3sNodeToken = fetchK3sNodeToken
var installK3sAgent = installK3sAgentOnVm

// ======================================================================
// Local provider lifecycle
//
// create, status, and destroy for Multipass-backed homelabs, plus the ownership
// check and VM planning.
// ======================================================================

// createLocal provisions a local homelab with Multipass and k3s:
//  1. Launch any planned VMs that don't exist yet, saving state after each.
//  2. Wait until the control-plane VM is reachable.
//  3. Install k3s on the control plane (skipped if already installed).
//  4. Save a kubeconfig on the host that points at the control plane's IP.
//  5. Wait for the node to report Ready.
//
// Re-running it is safe: finished steps are skipped.
func createLocal(w io.Writer, name string, nodes int) error {

	vms := planVMs(name, nodes)
	// cp = control plane
	cpName := vms[0].Name

	// Check if there are existing Multipass VMs (fails if Multipass isn't installed)
	// instances is the raw JSON from 'multipass list'
	instances, err := listInstances()
	if err != nil {
		return err
	}

	// Returns full path of the specified homelab directory (~/.homelab/<name>); not created yet.
	homelabDir, err := envDir(name)
	if err != nil {
		return err
	}

	launched := []VMState{}

	for _, vm := range vms {
		// Check if a Multipass VM instance exists with the provided name
		exists, err := instanceExists(instances, vm.Name)
		if err != nil {
			return err
		}

		launched = append(launched, vm)

		// If instance with provided name exists, check if it was created using homelab or directly using Multipass.
		// If a VM with this name already exists, it must belong to this homelab
		// (a state file exists). Ours: skip the launch. Not ours: return an error.
		if exists {
			err = checkManagedInstance(homelabDir, vm.Name)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "• VM %q already exists, skipping launch\n", vm.Name)
		} else {
			// Launch new Multipass VM instance
			launchArgs := buildMultipassLaunchArgs(vm.Name)
			fmt.Fprintf(w, "→ Launching VM %q...\n", vm.Name)
			fmt.Fprintf(w, "  multipass %s\n", strings.Join(launchArgs, " "))
			if err := launch(w, launchArgs); err != nil {
				return err
			}
			// Saves state to state.json
			err = saveState(homelabDir, HomelabState{Name: name, Provider: "local", Nodes: nodes, CreatedAt: time.Now(), VMs: launched})
			if err != nil {
				return err
			}
		}
	}

	// Verify VM instance is reachable
	if err := verify(cpName); err != nil {
		return err
	}
	fmt.Fprintf(w, "✓ VM %q is up and reachable\n", cpName)

	// Check if K3s is already installed on VM instance
	installed, err := verifyK3s(cpName)
	if err != nil {
		return err
	}
	if installed {
		fmt.Fprintln(w, "• k3s already installed, skipping")
	} else {
		fmt.Fprintln(w, "→ Installing k3s...")
		err = installK3s(w, cpName)
		if err != nil {
			return err
		}
		fmt.Fprintln(w, "✓ k3s installed")
	}

	// Gets VMInfo in order to retrieve the IP of the Control Plane instance (which is always the first instance created)
	info, err := getVmInfo(cpName)
	if err != nil {
		return err
	}
	cpIP, err := parseVMIP(info, cpName)
	if err != nil {
		return err
	}

	if len(vms) > 1 {
		token, err := getK3sNodeToken(cpName)
		if err != nil {
			return err
		}
		for _, vm := range vms[1:] {
			err = verify(vm.Name)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "✓ VM %q is up and reachable\n", vm.Name)

			exists, err := verifyK3s(vm.Name)
			if err != nil {
				return err
			}
			if exists {
				fmt.Fprintf(w, "• k3s agent already installed on %q, skipping\n", vm.Name)
				continue
			}
			fmt.Fprintf(w, "→ Installing k3s agent on %q...\n", vm.Name)
			err = installK3sAgent(w, vm.Name, cpIP, token)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "✓ k3s agent installed on %q\n", vm.Name)
		}
	}

	kubeconfig, err := getKubeconfig(cpName)
	if err != nil {
		return err
	}
	// The retrieved Control Plane VM Instance IP Address is used to replace localhost (127.0.0.1) in the kubeconfig
	editedKubeconfig := setKubeconfigServer(kubeconfig, cpIP)
	// Kubeconfig is saved to the specified homelab directory where the state.json lives
	pathToKubeconfig, err := saveKubeconfig(homelabDir, editedKubeconfig)
	if err != nil {
		return err
	}
	nodeNames := make([]string, len(vms))
	for i, vm := range vms {
		nodeNames[i] = vm.Name
	}
	fmt.Fprintln(w, "→ Waiting for nodes to be ready...")
	err = waitForNodeReadyCheck(cpName, nodeNames)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "🚀 Homelab %q is ready!\n", name)
	fmt.Fprintln(w, "  Connect with:")
	fmt.Fprintf(w, "  export KUBECONFIG=%q\n", pathToKubeconfig)

	return nil
}

func statusLocal(w io.Writer, name string) error {

	dir, err := envDir(name)
	if err != nil {
		return err
	}
	state, err := loadState(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("homelab %q not found", name)
	} else if err != nil {
		return err
	}

	output, err := listInstances()
	if err != nil {
		return err
	}

	cpIndex := slices.IndexFunc(state.VMs, func(v VMState) bool { return v.Role == "cp" })
	if cpIndex == -1 {
		return fmt.Errorf("homelab %q has no control plane in state", name)
	}
	cpName := state.VMs[cpIndex].Name

	for _, vm := range state.VMs {

		instance, found, err := findInstance(output, vm.Name)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "  VM:        %s (%s)\n", vm.Name, vm.Role)
		if !found {
			fmt.Fprintln(w, "  State:     missing")
			continue
		}
		ip := "none"
		if len(instance.IPv4) > 0 {
			ip = instance.IPv4[0]
		}

		fmt.Fprintf(w, "  State:     %s\n  IP:        %s\n", instance.State, ip)
		if instance.State == "Running" {
			status, err := checkNodeReady(cpName, vm.Name)
			if err != nil {
				fmt.Fprintf(w, "  k3s node:  ? unknown (%v)\n", err)
				continue
			}
			if status {
				fmt.Fprintln(w, "  k3s node:  ✓ Ready")
			} else {
				fmt.Fprintln(w, "  k3s node:  ✗ NotReady")
			}
		} else {
			fmt.Fprintln(w, "  k3s node:  - n/a")
		}
	}
	return nil
}

func destroyLocal(w io.Writer, name string) error {

	dir, err := envDir(name)
	if err != nil {
		return err
	}
	state, err := loadState(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("homelab %q not found", name)
	} else if err != nil {
		return err
	}

	output, err := listInstances()
	if err != nil {
		return err
	}

	for _, vm := range state.VMs {

		exists, err := instanceExists(output, vm.Name)
		if err != nil {
			return err
		}
		if exists {
			if err := deleteVM(vm.Name); err != nil {
				return err
			}
			fmt.Fprintf(w, "✓ VM %q deleted\n", vm.Name)
		} else {
			fmt.Fprintf(w, "• VM %q not found, skipping\n", vm.Name)
		}
	}

	err = os.RemoveAll(dir)
	if err != nil {
		return fmt.Errorf("removing %q: %w", dir, err)
	}
	fmt.Fprintf(w, "✓ Removed %s\n", dir)
	fmt.Fprintf(w, "🧹 Homelab %q destroyed\n", name)
	return nil
}

func checkManagedInstance(dir, vm string) error {
	state, err := loadState(dir)

	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("vm %q exists but was not created by homelab-builder", vm)
	}
	if err != nil {
		return err
	}

	exists := slices.ContainsFunc(state.VMs, func(v VMState) bool { return v.Name == vm })
	if !exists {
		return fmt.Errorf("vm %q exists but was not created by homelab-builder", vm)
	}
	return nil
}

// planVMs returns the VMs for a homelab: one control plane, then nodes-1 workers.
func planVMs(name string, nodes int) []VMState {
	vms := []VMState{{Name: name + "-cp-1", Role: "cp"}}

	for i := 1; i < nodes; i++ {
		vms = append(vms, VMState{Name: fmt.Sprintf("%s-worker-%d", name, i), Role: "worker"})
	}
	return vms
}

// ======================================================================
// Multipass helpers
//
// Thin wrappers around the multipass CLI and parsing of its JSON output.
// ======================================================================

// runMultipass runs a multipass subcommand and returns its stdout. On a
// non-zero exit, the returned error includes multipass's stderr.
func runMultipass(args ...string) ([]byte, error) {
	output, err := exec.Command("multipass", args...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if stderr := strings.TrimSpace(string(exitErr.Stderr)); stderr != "" {
				return nil, fmt.Errorf("%w: %s", err, stderr)
			}
		}
		return nil, err
	}
	return output, nil
}

func listMultipassInstances() ([]byte, error) {
	_, err := exec.LookPath("multipass")
	if err != nil {
		return nil, fmt.Errorf("multipass not found: %w: install it from https://multipass.run/install", err)
	}
	output, err := runMultipass("list", "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("command 'multipass list' failed: %w", err)
	}
	return output, nil
}

func instanceExists(data []byte, vm string) (bool, error) {
	_, found, err := findInstance(data, vm)
	return found, err
}

// findInstance looks up the named instance in `multipass list --format json` output.
func findInstance(data []byte, vm string) (MultipassInstance, bool, error) {
	var list MultipassList
	if err := json.Unmarshal(data, &list); err != nil {
		return MultipassInstance{}, false, fmt.Errorf("parsing multipass list output: %w", err)
	}
	for _, instance := range list.Instances {
		if instance.Name == vm {
			return instance, true, nil
		}
	}
	return MultipassInstance{}, false, nil
}

func buildMultipassLaunchArgs(vm string) []string {
	return []string{
		"launch",
		"24.04",
		"--name",
		vm,
		"--cpus",
		"2",
		"--memory",
		"4G",
		"--disk",
		"15G",
	}
}

func launchInstance(w io.Writer, args []string) error {
	c := exec.Command("multipass", args...)
	c.Stdout = w
	c.Stderr = w
	if err := c.Run(); err != nil {
		return fmt.Errorf("multipass launch failed: %w", err)
	}
	return nil
}

func verifyInstance(vm string) error {
	if _, err := runMultipass("exec", vm, "--", "true"); err != nil {
		return fmt.Errorf("connection to VM %q failed: %w", vm, err)
	}
	return nil
}

func vmInfo(vm string) ([]byte, error) {
	output, err := runMultipass("info", vm, "--format", "json")
	if err != nil {
		return nil, fmt.Errorf("command 'multipass info' failed: %w", err)
	}
	return output, nil
}

func parseVMIP(data []byte, name string) (string, error) {
	var info MultipassInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return "", fmt.Errorf("parsing multipass info output: %w", err)
	}
	vm, ok := info.Info[name]
	if !ok {
		return "", fmt.Errorf("VM %q not found in multipass info output", name)
	}
	if len(vm.IPv4) == 0 {
		return "", fmt.Errorf("VM %q has no IPv4 address", name)
	}
	return vm.IPv4[0], nil
}

func deleteInstance(vm string) error {
	_, err := runMultipass("delete", "--purge", vm)
	if err != nil {
		return fmt.Errorf("deleting VM %q: %w", vm, err)
	}
	return nil
}

// ======================================================================
// k3s helpers
//
// Installing k3s, checking node readiness, and fetching the kubeconfig.
// ======================================================================

func verifyK3sExists(vm string) (bool, error) {
	_, err := runMultipass("exec", vm, "--", "which", "k3s")
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}

	return false, fmt.Errorf("checking for k3s on VM %q: %w", vm, err)
}

func installK3sOnVm(w io.Writer, vm string) error {
	downloadCmd := `curl -sfL https://get.k3s.io -o /tmp/k3s-install.sh`
	installCmd := `INSTALL_K3S_EXEC="server --disable traefik" sh /tmp/k3s-install.sh`

	// Pass "sh", "-c", and the full command string as separate arguments to multipass exec
	cmd := exec.Command("multipass", "exec", vm, "--", "sh", "-c", downloadCmd+" && "+installCmd)

	cmd.Stdout = w
	cmd.Stderr = w

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to install k3s on %q: %w", vm, err)
	}

	return nil
}

func installK3sAgentOnVm(w io.Writer, vm, cpIP, token string) error {
	downloadCmd := `curl -sfL https://get.k3s.io -o /tmp/k3s-install.sh`
	installCmd := fmt.Sprintf("K3S_URL=https://%s:6443 K3S_TOKEN='%s' sh /tmp/k3s-install.sh", cpIP, token)

	// Pass "sh", "-c", and the full command string as separate arguments to multipass exec
	cmd := exec.Command("multipass", "exec", vm, "--", "sh", "-c", downloadCmd+" && "+installCmd)
	cmd.Stdout = w
	cmd.Stderr = w

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to install k3s agent on %q: %w", vm, err)
	}

	return nil
}

func fetchK3sNodeToken(vm string) (string, error) {
	token, err := runMultipass("exec", vm, "--", "sudo", "cat", "/var/lib/rancher/k3s/server/node-token")
	if err != nil {
		return "", fmt.Errorf("retrieving k3s token from VM %q: %w", vm, err)
	}

	return strings.TrimSpace(string(token)), nil
}

// waitForNodeReady polls the control plane until every node is Ready. A node
// that has not registered yet makes checkNodeReady error, which counts as not
// Ready. On timeout the error names the nodes that never became Ready.
func waitForNodeReady(cp string, nodes []string) error {
	attempts := 10
	var notReady []string
	for range attempts {
		notReady = nil
		for _, node := range nodes {
			ready, err := checkNodeReady(cp, node)
			if err != nil || !ready {
				notReady = append(notReady, node)
			}
		}
		if len(notReady) == 0 {
			return nil
		}
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("nodes not ready after %d attempts: %s", attempts, strings.Join(notReady, ", "))
}

func nodeReady(cp, node string) (bool, error) {
	output, err := runMultipass("exec", cp, "--", "sudo", "k3s", "kubectl", "get", "node", node, "-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`)
	if err != nil {
		return false, fmt.Errorf("checking node readiness on %q: %w", node, err)
	}
	if strings.TrimSpace(string(output)) == "True" {
		return true, nil
	}
	return false, nil
}

func fetchKubeconfig(vm string) ([]byte, error) {
	output, err := runMultipass("exec", vm, "--", "sudo", "cat", "/etc/rancher/k3s/k3s.yaml")
	if err != nil {
		return nil, fmt.Errorf("reading kubeconfig from VM %q: %w", vm, err)
	}
	return output, nil
}

func setKubeconfigServer(data []byte, ip string) []byte {
	return bytes.ReplaceAll(data, []byte("127.0.0.1"), []byte(ip))
}

// ======================================================================
// Multipass JSON types
//
// Structs matching `multipass list` and `multipass info` --format json.
// ======================================================================

type MultipassList struct {
	Instances []MultipassInstance `json:"list"`
}

type MultipassInstance struct {
	Name  string   `json:"name"`
	State string   `json:"state"`
	IPv4  []string `json:"ipv4"`
}

type MultipassInfo struct {
	Info map[string]MultipassVMInfo `json:"info"`
}

type MultipassVMInfo struct {
	IPv4  []string `json:"ipv4"`
	State string   `json:"state"`
}
