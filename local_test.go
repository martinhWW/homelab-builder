package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// stubLaunch replaces launch with a fake that records its args and returns err,
// so tests never start a real VM. The original is restored when the test ends.
func stubLaunch(t *testing.T, err error) *[]string {
	t.Helper()
	var gotArgs []string
	orig := launch
	launch = func(w io.Writer, args []string) error {
		gotArgs = args
		return err
	}
	t.Cleanup(func() { launch = orig })
	return &gotArgs
}

// stubVerify replaces verify with a fake that records the instance name and
// returns err, so tests never run `multipass exec`. Restored when the test ends.
func stubVerify(t *testing.T, err error) *string {
	t.Helper()
	var gotName string
	orig := verify
	verify = func(name string) error {
		gotName = name
		return err
	}
	t.Cleanup(func() { verify = orig })
	return &gotName
}

// stubVerifyK3s replaces verifyK3s with a fake that records the instance name
// and returns installed and err, so tests never run `multipass exec`.
func stubVerifyK3s(t *testing.T, installed bool, err error) *string {
	t.Helper()
	var gotName string
	orig := verifyK3s
	verifyK3s = func(name string) (bool, error) {
		gotName = name
		return installed, err
	}
	t.Cleanup(func() { verifyK3s = orig })
	return &gotName
}

// stubInstallK3s replaces installK3s with a fake that records the instance name
// and returns err, so tests never install k3s. Restored when the test ends.
// The returned bool reports whether it was called.
func stubInstallK3s(t *testing.T, err error) (*string, *bool) {
	t.Helper()
	var gotName string
	var called bool
	orig := installK3s
	installK3s = func(w io.Writer, name string) error {
		gotName = name
		called = true
		return err
	}
	t.Cleanup(func() { installK3s = orig })
	return &gotName, &called
}

// fakeKubeconfig is what k3s writes inside the VM: the server points at
// localhost, which createLocal must rewrite to the VM's IP.
const fakeKubeconfig = "clusters:\n- cluster:\n    server: https://127.0.0.1:6443\n  name: default\n"

// stubGetVMInfo replaces getVmInfo with a fake that returns data and err,
// so tests never run `multipass info`. Restored when the test ends.
func stubGetVMInfo(t *testing.T, data string, err error) {
	t.Helper()
	orig := getVmInfo
	getVmInfo = func(name string) ([]byte, error) {
		return []byte(data), err
	}
	t.Cleanup(func() { getVmInfo = orig })
}

// stubGetKubeconfig replaces getKubeconfig with a fake that returns data and
// err, so tests never read from a VM. Restored when the test ends.
func stubGetKubeconfig(t *testing.T, data string, err error) {
	t.Helper()
	orig := getKubeconfig
	getKubeconfig = func(name string) ([]byte, error) {
		return []byte(data), err
	}
	t.Cleanup(func() { getKubeconfig = orig })
}

// stubWaitForNodeReady replaces waitForNodeReadyCheck with a fake that returns
// err immediately, so tests never poll a real VM. Restored when the test ends.
func stubWaitForNodeReady(t *testing.T, err error) {
	t.Helper()
	orig := waitForNodeReadyCheck
	waitForNodeReadyCheck = func(cp string, nodes []string) error {
		return err
	}
	t.Cleanup(func() { waitForNodeReadyCheck = orig })
}

// stubKubeconfigSteps stubs the happy path for fetching the kubeconfig and
// waiting for the node, and points HOME at a temp dir so tests never write to
// the real ~/.homelab. It returns the temp home dir.
func stubKubeconfigSteps(t *testing.T, vm string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	stubGetVMInfo(t, `{"info": {"`+vm+`": {"ipv4": ["192.168.64.5"]}}}`, nil)
	stubGetKubeconfig(t, fakeKubeconfig, nil)
	stubWaitForNodeReady(t, nil)
	return home
}

func TestBuildMultipassLaunchArgs(t *testing.T) {
	got := buildMultipassLaunchArgs("homelab-node-1")
	want := []string{
		"launch", "24.04",
		"--name", "homelab-node-1",
		"--cpus", "2",
		"--memory", "4G",
		"--disk", "15G",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Expected args: %q, got: %q", want, got)
	}
}

func TestPlanVMs(t *testing.T) {
	tests := []struct {
		name  string
		nodes int
		want  []VMState
	}{
		{"single node", 1, []VMState{
			{Name: "dev-cp-1", Role: "cp"},
		}},
		{"two nodes", 2, []VMState{
			{Name: "dev-cp-1", Role: "cp"},
			{Name: "dev-worker-1", Role: "worker"},
		}},
		{"three nodes", 3, []VMState{
			{Name: "dev-cp-1", Role: "cp"},
			{Name: "dev-worker-1", Role: "worker"},
			{Name: "dev-worker-2", Role: "worker"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := planVMs("dev", tt.nodes)
			if !slices.Equal(got, tt.want) {
				t.Errorf("Expected VMs: %+v, got: %+v", tt.want, got)
			}
		})
	}
}

func TestInstanceExists(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		lookup  string
		want    bool
		wantErr bool
	}{
		{"empty list", `{"list": []}`, "homelab", false, false},
		{"match", `{"list": [{"name": "homelab", "state": "Running"}]}`, "homelab", true, false},
		{"no match", `{"list": [{"name": "other"}]}`, "homelab", false, false},
		{"match among several", `{"list": [{"name": "a"}, {"name": "homelab"}]}`, "homelab", true, false},
		{"prefix is not a match", `{"list": [{"name": "homelab-2"}]}`, "homelab", false, false},
		{"invalid json", `not json`, "homelab", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := instanceExists([]byte(tt.data), tt.lookup)
			if (err != nil) != tt.wantErr {
				t.Fatalf("instanceExists() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("instanceExists() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFindInstance(t *testing.T) {
	tests := []struct {
		name      string
		data      string
		lookup    string
		wantFound bool
		wantState string
		wantIPv4  []string
		wantErr   bool
	}{
		{"running with ip", `{"list": [{"name": "homelab", "state": "Running", "ipv4": ["192.168.64.5"]}]}`, "homelab", true, "Running", []string{"192.168.64.5"}, false},
		{"stopped without ip", `{"list": [{"name": "homelab", "state": "Stopped", "ipv4": []}]}`, "homelab", true, "Stopped", []string{}, false},
		{"picks the named instance", `{"list": [{"name": "other", "state": "Running"}, {"name": "homelab", "state": "Suspended"}]}`, "homelab", true, "Suspended", nil, false},
		{"missing", `{"list": [{"name": "other", "state": "Running"}]}`, "homelab", false, "", nil, false},
		{"invalid json", `not json`, "homelab", false, "", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found, err := findInstance([]byte(tt.data), tt.lookup)
			if (err != nil) != tt.wantErr {
				t.Fatalf("findInstance() error = %v, wantErr %v", err, tt.wantErr)
			}
			if found != tt.wantFound {
				t.Fatalf("findInstance() found = %v, want %v", found, tt.wantFound)
			}
			if got.State != tt.wantState {
				t.Errorf("findInstance() State = %q, want %q", got.State, tt.wantState)
			}
			if !slices.Equal(got.IPv4, tt.wantIPv4) {
				t.Errorf("findInstance() IPv4 = %v, want %v", got.IPv4, tt.wantIPv4)
			}
		})
	}
}

func TestParseVMIP(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		lookup  string
		want    string
		wantErr bool
	}{
		{"single ip", `{"errors": [], "info": {"mylab": {"ipv4": ["192.168.64.5"], "state": "Running"}}}`, "mylab", "192.168.64.5", false},
		{"first of several ips", `{"info": {"mylab": {"ipv4": ["192.168.64.5", "10.42.0.0"]}}}`, "mylab", "192.168.64.5", false},
		{"vm not in output", `{"info": {"other": {"ipv4": ["192.168.64.9"]}}}`, "mylab", "", true},
		{"no ipv4 addresses", `{"info": {"mylab": {"ipv4": []}}}`, "mylab", "", true},
		{"invalid json", `not json`, "mylab", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseVMIP([]byte(tt.data), tt.lookup)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseVMIP() error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("parseVMIP() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSetKubeconfigServer(t *testing.T) {
	data := []byte("clusters:\n- cluster:\n    certificate-authority-data: LS0tLS1CRUdJTg==\n    server: https://127.0.0.1:6443\n  name: default\n")
	want := "clusters:\n- cluster:\n    certificate-authority-data: LS0tLS1CRUdJTg==\n    server: https://192.168.64.5:6443\n  name: default\n"
	got := setKubeconfigServer(data, "192.168.64.5")
	if string(got) != want {
		t.Errorf("setKubeconfigServer() = %q, want %q", got, want)
	}
}

// stubListInstances replaces listInstances with a fake that returns data and
// err, so tests never run `multipass list`. Restored when the test ends.
func stubListInstances(t *testing.T, data string, err error) {
	t.Helper()
	orig := listInstances
	listInstances = func() ([]byte, error) {
		return []byte(data), err
	}
	t.Cleanup(func() { listInstances = orig })
}

// stubCheckNodeReady replaces checkNodeReady with a fake that returns ready and
// err, so tests never run kubectl in a VM. The returned bool reports whether it
// was called. Restored when the test ends.
func stubCheckNodeReady(t *testing.T, ready bool, err error) *bool {
	t.Helper()
	var called bool
	orig := checkNodeReady
	checkNodeReady = func(cp, node string) (bool, error) {
		called = true
		return ready, err
	}
	t.Cleanup(func() { checkNodeReady = orig })
	return &called
}

func TestStatusLocal(t *testing.T) {
	const running = `{"list": [{"name": "homelab-cp-1", "state": "Running", "ipv4": ["192.168.64.5"]}]}`
	const cpLine = "  VM:        homelab-cp-1 (cp)\n"
	tests := []struct {
		name          string
		noState       bool
		nodes         int // VMs recorded in state via planVMs; 0 means 1
		list          string
		listErr       error
		ready         bool
		readyErr      error
		want          string
		wantErr       string
		wantNodeCheck bool
	}{
		{
			name:          "running and ready",
			list:          running,
			ready:         true,
			want:          cpLine + "  State:     Running\n  IP:        192.168.64.5\n  k3s node:  ✓ Ready\n",
			wantNodeCheck: true,
		},
		{
			name:          "running but not ready",
			list:          running,
			ready:         false,
			want:          cpLine + "  State:     Running\n  IP:        192.168.64.5\n  k3s node:  ✗ NotReady\n",
			wantNodeCheck: true,
		},
		{
			name:          "running but unreachable",
			list:          running,
			readyErr:      errors.New("no route to host"),
			want:          cpLine + "  State:     Running\n  IP:        192.168.64.5\n  k3s node:  ? unknown (no route to host)\n",
			wantNodeCheck: true,
		},
		{
			name: "stopped skips node check",
			list: `{"list": [{"name": "homelab-cp-1", "state": "Stopped", "ipv4": []}]}`,
			want: cpLine + "  State:     Stopped\n  IP:        none\n  k3s node:  - n/a\n",
		},
		{
			// The VM is in state but gone from Multipass: report it, don't error.
			name: "vm missing",
			list: `{"list": [{"name": "other", "state": "Running"}]}`,
			want: cpLine + "  State:     missing\n",
		},
		{
			// Every VM in state is reported, each under its own VM line.
			name:  "multiple vms",
			nodes: 3,
			list: `{"list": [
				{"name": "homelab-cp-1", "state": "Running", "ipv4": ["192.168.64.5"]},
				{"name": "homelab-worker-1", "state": "Stopped", "ipv4": []}
			]}`,
			ready: true,
			want: cpLine + "  State:     Running\n  IP:        192.168.64.5\n  k3s node:  ✓ Ready\n" +
				"  VM:        homelab-worker-1 (worker)\n  State:     Stopped\n  IP:        none\n  k3s node:  - n/a\n" +
				"  VM:        homelab-worker-2 (worker)\n  State:     missing\n",
			wantNodeCheck: true,
		},
		{
			// Ownership comes from state: a matching VM without state is not a homelab.
			name:    "no state file",
			noState: true,
			list:    running,
			wantErr: `homelab "homelab" not found`,
		},
		{
			name:    "multipass list fails",
			listErr: errors.New("multipass not found"),
			wantErr: "multipass not found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			if !tt.noState {
				nodes := tt.nodes
				if nodes == 0 {
					nodes = 1
				}
				state := HomelabState{Name: "homelab", Provider: "local", CreatedAt: time.Now(), VMs: planVMs("homelab", nodes)}
				if err := saveState(filepath.Join(home, ".homelab", "homelab"), state); err != nil {
					t.Fatalf("saveState() error = %v", err)
				}
			}
			stubListInstances(t, tt.list, tt.listErr)
			called := stubCheckNodeReady(t, tt.ready, tt.readyErr)
			var buf bytes.Buffer

			err := statusLocal(&buf, "homelab")

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("statusLocal() error = %v, want it to contain %q", err, tt.wantErr)
				}
				if buf.Len() != 0 {
					t.Errorf("Expected no output on error, got: %q", buf.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("statusLocal() unexpected error: %v", err)
			}
			if buf.String() != tt.want {
				t.Errorf("statusLocal() output = %q, want %q", buf.String(), tt.want)
			}
			if *called != tt.wantNodeCheck {
				t.Errorf("node readiness checked = %v, want %v", *called, tt.wantNodeCheck)
			}
		})
	}
}

func TestStatusLocalChecksEveryNodeViaControlPlane(t *testing.T) {
	// Readiness is always asked of the control plane, once per node, and
	// reported per node: here worker-2 is the only one not Ready.
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := HomelabState{Name: "homelab", Provider: "local", CreatedAt: time.Now(), VMs: planVMs("homelab", 3)}
	if err := saveState(filepath.Join(home, ".homelab", "homelab"), state); err != nil {
		t.Fatalf("saveState() error = %v", err)
	}
	stubListInstances(t, `{"list": [
		{"name": "homelab-cp-1", "state": "Running", "ipv4": ["192.168.64.5"]},
		{"name": "homelab-worker-1", "state": "Running", "ipv4": ["192.168.64.6"]},
		{"name": "homelab-worker-2", "state": "Running", "ipv4": ["192.168.64.7"]}
	]}`, nil)
	var checks [][2]string
	orig := checkNodeReady
	checkNodeReady = func(cp, node string) (bool, error) {
		checks = append(checks, [2]string{cp, node})
		return node != "homelab-worker-2", nil
	}
	t.Cleanup(func() { checkNodeReady = orig })

	var buf bytes.Buffer
	if err := statusLocal(&buf, "homelab"); err != nil {
		t.Fatalf("statusLocal() error = %v", err)
	}

	wantChecks := [][2]string{
		{"homelab-cp-1", "homelab-cp-1"},
		{"homelab-cp-1", "homelab-worker-1"},
		{"homelab-cp-1", "homelab-worker-2"},
	}
	if !slices.Equal(checks, wantChecks) {
		t.Errorf("readiness checks = %v, want %v", checks, wantChecks)
	}
	want := "  VM:        homelab-cp-1 (cp)\n  State:     Running\n  IP:        192.168.64.5\n  k3s node:  ✓ Ready\n" +
		"  VM:        homelab-worker-1 (worker)\n  State:     Running\n  IP:        192.168.64.6\n  k3s node:  ✓ Ready\n" +
		"  VM:        homelab-worker-2 (worker)\n  State:     Running\n  IP:        192.168.64.7\n  k3s node:  ✗ NotReady\n"
	if buf.String() != want {
		t.Errorf("statusLocal() output = %q, want %q", buf.String(), want)
	}
}

func TestStatusLocalNoControlPlane(t *testing.T) {
	// State without a cp VM must error instead of panicking.
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := HomelabState{Name: "homelab", Provider: "local", CreatedAt: time.Now(), VMs: []VMState{{Name: "homelab-worker-1", Role: "worker"}}}
	if err := saveState(filepath.Join(home, ".homelab", "homelab"), state); err != nil {
		t.Fatalf("saveState() error = %v", err)
	}
	stubListInstances(t, `{"list": []}`, nil)

	err := statusLocal(io.Discard, "homelab")
	if err == nil || !strings.Contains(err.Error(), "has no control plane") {
		t.Fatalf("statusLocal() error = %v, want no control plane error", err)
	}
}

// stubCreateSteps stubs every multipass step after the existence check so
// createLocal can run end to end. It returns the fake HOME and the launch args.
func stubCreateSteps(t *testing.T, name, list string) (string, *[]string) {
	t.Helper()
	stubListInstances(t, list, nil)
	gotArgs := stubLaunch(t, nil)
	stubVerify(t, nil)
	stubVerifyK3s(t, true, nil)
	stubInstallK3s(t, nil)
	stubJoinSteps(t, "fake-token", nil)
	home := stubKubeconfigSteps(t, name+"-cp-1")
	return home, gotArgs
}

// agentInstall records one call to installK3sAgent.
type agentInstall struct {
	VM, CPIP, Token string
}

// joinCalls records what the worker-join stubs were called with.
type joinCalls struct {
	TokenReads []string
	Agents     []agentInstall
}

// stubJoinSteps replaces getK3sNodeToken and installK3sAgent with fakes that
// record their calls, so tests never read a real token or install an agent.
// The token fake returns token; the agent fake returns agentErr.
func stubJoinSteps(t *testing.T, token string, agentErr error) *joinCalls {
	t.Helper()
	calls := &joinCalls{}
	origToken, origAgent := getK3sNodeToken, installK3sAgent
	getK3sNodeToken = func(vm string) (string, error) {
		calls.TokenReads = append(calls.TokenReads, vm)
		return token, nil
	}
	installK3sAgent = func(w io.Writer, vm, cpIP, tok string) error {
		if agentErr != nil {
			return agentErr
		}
		calls.Agents = append(calls.Agents, agentInstall{vm, cpIP, tok})
		return nil
	}
	t.Cleanup(func() { getK3sNodeToken, installK3sAgent = origToken, origAgent })
	return calls
}

// stubVerifyK3sFor replaces verifyK3s with a fake that reports k3s installed
// only on the named VMs.
func stubVerifyK3sFor(t *testing.T, installed ...string) {
	t.Helper()
	orig := verifyK3s
	verifyK3s = func(name string) (bool, error) {
		return slices.Contains(installed, name), nil
	}
	t.Cleanup(func() { verifyK3s = orig })
}

func TestCreateLocalJoinsWorkers(t *testing.T) {
	stubCreateSteps(t, "mylab", `{"list": []}`)
	stubLaunchNames(t, "")
	stubVerifyK3sFor(t)
	calls := stubJoinSteps(t, "secret-token", nil)

	var buf bytes.Buffer
	if err := createLocal(&buf, "mylab", 3); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	if want := []string{"mylab-cp-1"}; !slices.Equal(calls.TokenReads, want) {
		t.Errorf("token read from %v, want %v", calls.TokenReads, want)
	}
	want := []agentInstall{
		{"mylab-worker-1", "192.168.64.5", "secret-token"},
		{"mylab-worker-2", "192.168.64.5", "secret-token"},
	}
	if !slices.Equal(calls.Agents, want) {
		t.Errorf("agent installs = %+v, want %+v", calls.Agents, want)
	}
	if strings.Contains(buf.String(), "secret-token") {
		t.Errorf("output contains the node token: %q", buf.String())
	}
}

func TestCreateLocalWaitsForAllNodes(t *testing.T) {
	stubCreateSteps(t, "mylab", `{"list": []}`)
	stubLaunchNames(t, "")
	var gotCP string
	var gotNodes []string
	orig := waitForNodeReadyCheck
	waitForNodeReadyCheck = func(cp string, nodes []string) error {
		gotCP, gotNodes = cp, nodes
		return nil
	}
	t.Cleanup(func() { waitForNodeReadyCheck = orig })

	if err := createLocal(io.Discard, "mylab", 3); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	wantNodes := []string{"mylab-cp-1", "mylab-worker-1", "mylab-worker-2"}
	if gotCP != "mylab-cp-1" || !slices.Equal(gotNodes, wantNodes) {
		t.Errorf("waited on cp %q nodes %v, want cp %q nodes %v", gotCP, gotNodes, "mylab-cp-1", wantNodes)
	}
}

func TestWaitForNodeReadyAllReady(t *testing.T) {
	var checked []string
	orig := checkNodeReady
	checkNodeReady = func(cp, node string) (bool, error) {
		checked = append(checked, node)
		return true, nil
	}
	t.Cleanup(func() { checkNodeReady = orig })

	nodes := []string{"mylab-cp-1", "mylab-worker-1"}
	if err := waitForNodeReady("mylab-cp-1", nodes); err != nil {
		t.Fatalf("waitForNodeReady() error = %v", err)
	}
	if !slices.Equal(checked, nodes) {
		t.Errorf("checked %v, want %v", checked, nodes)
	}
}

func TestCreateLocalSkipsJoinedWorkers(t *testing.T) {
	stubCreateSteps(t, "mylab", `{"list": []}`)
	stubLaunchNames(t, "")
	stubVerifyK3sFor(t, "mylab-cp-1", "mylab-worker-1")
	calls := stubJoinSteps(t, "secret-token", nil)

	var buf bytes.Buffer
	if err := createLocal(&buf, "mylab", 3); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	want := []agentInstall{{"mylab-worker-2", "192.168.64.5", "secret-token"}}
	if !slices.Equal(calls.Agents, want) {
		t.Errorf("agent installs = %+v, want %+v", calls.Agents, want)
	}
	if !strings.Contains(buf.String(), `• k3s agent already installed on "mylab-worker-1", skipping`) {
		t.Errorf("output missing skip-agent message, got: %q", buf.String())
	}
}

func TestCreateLocalSingleNodeSkipsJoin(t *testing.T) {
	stubCreateSteps(t, "mylab", `{"list": []}`)
	calls := stubJoinSteps(t, "secret-token", nil)

	if err := createLocal(io.Discard, "mylab", 1); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	if calls.TokenReads != nil || calls.Agents != nil {
		t.Errorf("join steps called for single node: %+v", *calls)
	}
}

func TestCreateLocalAgentInstallFails(t *testing.T) {
	stubCreateSteps(t, "mylab", `{"list": []}`)
	stubLaunchNames(t, "")
	stubVerifyK3sFor(t)
	stubJoinSteps(t, "secret-token", errors.New("agent install failed"))

	err := createLocal(io.Discard, "mylab", 2)
	if err == nil || !strings.Contains(err.Error(), "agent install failed") {
		t.Fatalf("createLocal() error = %v, want agent install error", err)
	}
}

func TestCreateLocalSavesState(t *testing.T) {
	home, _ := stubCreateSteps(t, "mylab", `{"list": []}`)

	before := time.Now()
	if err := createLocal(io.Discard, "mylab", 1); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	got, err := loadState(filepath.Join(home, ".homelab", "mylab"))
	if err != nil {
		t.Fatalf("loadState() error = %v", err)
	}
	if got.Name != "mylab" || got.Provider != "local" {
		t.Errorf("state = %+v, want name %q and provider %q", got, "mylab", "local")
	}
	if got.CreatedAt.Before(before) {
		t.Errorf("state CreatedAt = %v, want at or after %v", got.CreatedAt, before)
	}
	if got.Nodes != 1 {
		t.Errorf("state Nodes = %d, want 1", got.Nodes)
	}
	wantVMs := []VMState{{Name: "mylab-cp-1", Role: "cp"}}
	if !slices.Equal(got.VMs, wantVMs) {
		t.Errorf("state VMs = %+v, want %+v", got.VMs, wantVMs)
	}
}

// stubLaunchNames replaces launch with a fake that records the name of every VM
// it is asked to launch, and fails (without recording) when asked for failOn.
func stubLaunchNames(t *testing.T, failOn string) *[]string {
	t.Helper()
	var names []string
	orig := launch
	launch = func(w io.Writer, args []string) error {
		name := args[slices.Index(args, "--name")+1]
		if name == failOn {
			return errors.New("launch failed")
		}
		names = append(names, name)
		return nil
	}
	t.Cleanup(func() { launch = orig })
	return &names
}

func TestCreateLocalMultiNode(t *testing.T) {
	home, _ := stubCreateSteps(t, "mylab", `{"list": []}`)
	launched := stubLaunchNames(t, "")

	if err := createLocal(io.Discard, "mylab", 3); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	wantNames := []string{"mylab-cp-1", "mylab-worker-1", "mylab-worker-2"}
	if !slices.Equal(*launched, wantNames) {
		t.Errorf("launched %v, want %v", *launched, wantNames)
	}
	got, err := loadState(filepath.Join(home, ".homelab", "mylab"))
	if err != nil {
		t.Fatalf("loadState() error = %v", err)
	}
	if got.Nodes != 3 {
		t.Errorf("state Nodes = %d, want 3", got.Nodes)
	}
	wantVMs := []VMState{
		{Name: "mylab-cp-1", Role: "cp"},
		{Name: "mylab-worker-1", Role: "worker"},
		{Name: "mylab-worker-2", Role: "worker"},
	}
	if !slices.Equal(got.VMs, wantVMs) {
		t.Errorf("state VMs = %+v, want %+v", got.VMs, wantVMs)
	}
}

func TestCreateLocalLaunchFailureKeepsLaunchedVMs(t *testing.T) {
	// A launch failure partway through must leave every VM launched so far tracked.
	home, _ := stubCreateSteps(t, "mylab", `{"list": []}`)
	stubLaunchNames(t, "mylab-worker-2")

	if err := createLocal(io.Discard, "mylab", 3); err == nil {
		t.Fatal("createLocal() error = nil, want launch error")
	}

	got, err := loadState(filepath.Join(home, ".homelab", "mylab"))
	if err != nil {
		t.Fatalf("loadState() error = %v", err)
	}
	wantVMs := []VMState{
		{Name: "mylab-cp-1", Role: "cp"},
		{Name: "mylab-worker-1", Role: "worker"},
	}
	if !slices.Equal(got.VMs, wantVMs) {
		t.Errorf("state VMs = %+v, want %+v", got.VMs, wantVMs)
	}
}

func TestCreateLocalRerunSkipsManagedVMs(t *testing.T) {
	// Rerun after a partial create: the managed control plane is kept, the missing worker launched.
	home, _ := stubCreateSteps(t, "mylab", `{"list": [{"name": "mylab-cp-1", "state": "Running"}]}`)
	launched := stubLaunchNames(t, "")
	dir := filepath.Join(home, ".homelab", "mylab")
	if err := saveState(dir, HomelabState{Name: "mylab", Provider: "local", Nodes: 2, CreatedAt: time.Now(), VMs: []VMState{{Name: "mylab-cp-1", Role: "cp"}}}); err != nil {
		t.Fatalf("saveState() error = %v", err)
	}

	if err := createLocal(io.Discard, "mylab", 2); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	if want := []string{"mylab-worker-1"}; !slices.Equal(*launched, want) {
		t.Errorf("launched %v, want %v", *launched, want)
	}
	got, err := loadState(dir)
	if err != nil {
		t.Fatalf("loadState() error = %v", err)
	}
	wantVMs := []VMState{
		{Name: "mylab-cp-1", Role: "cp"},
		{Name: "mylab-worker-1", Role: "worker"},
	}
	if !slices.Equal(got.VMs, wantVMs) {
		t.Errorf("state VMs = %+v, want %+v", got.VMs, wantVMs)
	}
}

func TestCreateLocalRerunAllVMsExist(t *testing.T) {
	// Rerun of a complete homelab: nothing is launched and state keeps every VM.
	list := `{"list": [{"name": "mylab-cp-1", "state": "Running"}, {"name": "mylab-worker-1", "state": "Running"}, {"name": "mylab-worker-2", "state": "Running"}]}`
	home, _ := stubCreateSteps(t, "mylab", list)
	launched := stubLaunchNames(t, "")
	dir := filepath.Join(home, ".homelab", "mylab")
	wantVMs := []VMState{
		{Name: "mylab-cp-1", Role: "cp"},
		{Name: "mylab-worker-1", Role: "worker"},
		{Name: "mylab-worker-2", Role: "worker"},
	}
	if err := saveState(dir, HomelabState{Name: "mylab", Provider: "local", Nodes: 3, CreatedAt: time.Now(), VMs: wantVMs}); err != nil {
		t.Fatalf("saveState() error = %v", err)
	}

	if err := createLocal(io.Discard, "mylab", 3); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}

	if *launched != nil {
		t.Errorf("launched %v, want no launches", *launched)
	}
	got, err := loadState(dir)
	if err != nil {
		t.Fatalf("loadState() error = %v", err)
	}
	if !slices.Equal(got.VMs, wantVMs) {
		t.Errorf("state VMs = %+v, want %+v", got.VMs, wantVMs)
	}
}

func TestCreateLocalRejectsUnmanagedWorker(t *testing.T) {
	// A hand-made VM matching a worker name must not be adopted, even once state exists.
	home, _ := stubCreateSteps(t, "mylab", `{"list": [{"name": "mylab-worker-1", "state": "Running"}]}`)
	stubLaunchNames(t, "")

	err := createLocal(io.Discard, "mylab", 2)
	if err == nil || !strings.Contains(err.Error(), "not created by homelab-builder") {
		t.Fatalf("createLocal() error = %v, want unmanaged VM error", err)
	}

	got, err := loadState(filepath.Join(home, ".homelab", "mylab"))
	if err != nil {
		t.Fatalf("loadState() error = %v", err)
	}
	wantVMs := []VMState{{Name: "mylab-cp-1", Role: "cp"}}
	if !slices.Equal(got.VMs, wantVMs) {
		t.Errorf("state VMs = %+v, want %+v", got.VMs, wantVMs)
	}
}

func TestCreateLocalRejectsUnmanagedVM(t *testing.T) {
	// A VM with this name exists, but homelab-builder never wrote state for it.
	_, gotArgs := stubCreateSteps(t, "mylab", `{"list": [{"name": "mylab-cp-1", "state": "Running"}]}`)

	err := createLocal(io.Discard, "mylab", 1)
	if err == nil || !strings.Contains(err.Error(), "not created by homelab-builder") {
		t.Fatalf("createLocal() error = %v, want unmanaged VM error", err)
	}
	if *gotArgs != nil {
		t.Errorf("launch called with %v, want no launch", *gotArgs)
	}
}

func TestCreateLocalAcceptsManagedVM(t *testing.T) {
	home, gotArgs := stubCreateSteps(t, "mylab", `{"list": [{"name": "mylab-cp-1", "state": "Running"}]}`)
	dir := filepath.Join(home, ".homelab", "mylab")
	if err := saveState(dir, HomelabState{Name: "mylab", Provider: "local", CreatedAt: time.Now(), VMs: []VMState{{Name: "mylab-cp-1", Role: "cp"}}}); err != nil {
		t.Fatalf("saveState() error = %v", err)
	}

	var buf bytes.Buffer
	if err := createLocal(&buf, "mylab", 1); err != nil {
		t.Fatalf("createLocal() error = %v", err)
	}
	if !strings.Contains(buf.String(), `• VM "mylab-cp-1" already exists, skipping launch`) {
		t.Errorf("output missing skip-launch message, got: %q", buf.String())
	}
	if *gotArgs != nil {
		t.Errorf("launch called with %v, want no launch", *gotArgs)
	}
}

func TestCreateLocalCorruptState(t *testing.T) {
	// A corrupt state file must stop create, not be treated as managed.
	home, _ := stubCreateSteps(t, "mylab", `{"list": [{"name": "mylab-cp-1", "state": "Running"}]}`)
	gotVerify := stubVerify(t, nil)
	dir := filepath.Join(home, ".homelab", "mylab")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}

	err := createLocal(io.Discard, "mylab", 1)
	if err == nil || !strings.Contains(err.Error(), "parsing homelab state") {
		t.Fatalf("createLocal() error = %v, want state parse error", err)
	}
	if *gotVerify != "" {
		t.Errorf("verify called with %q, want create to stop before verify", *gotVerify)
	}
}

// stubDeleteVM replaces deleteVM with a fake that records every VM name it is
// called with and returns err, so tests never delete a real VM.
func stubDeleteVM(t *testing.T, err error) *[]string {
	t.Helper()
	var gotNames []string
	orig := deleteVM
	deleteVM = func(vm string) error {
		gotNames = append(gotNames, vm)
		return err
	}
	t.Cleanup(func() { deleteVM = orig })
	return &gotNames
}

// setupDestroy fakes HOME and the multipass list, and optionally writes a state
// file for "mylab" owning the single VM "mylab-cp-1". It returns the env dir.
func setupDestroy(t *testing.T, list string, withState bool) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	stubListInstances(t, list, nil)
	dir := filepath.Join(home, ".homelab", "mylab")
	if withState {
		state := HomelabState{
			Name:      "mylab",
			Provider:  "local",
			CreatedAt: time.Now(),
			VMs:       []VMState{{Name: "mylab-cp-1", Role: "cp"}},
		}
		if err := saveState(dir, state); err != nil {
			t.Fatalf("saveState() error = %v", err)
		}
	}
	return dir
}

const listWithMylab = `{"list": [{"name": "mylab-cp-1", "state": "Stopped"}]}`

func TestDestroyLocalManagedVM(t *testing.T) {
	dir := setupDestroy(t, listWithMylab, true)
	gotDelete := stubDeleteVM(t, nil)

	var buf bytes.Buffer
	if err := destroyLocal(&buf, "mylab"); err != nil {
		t.Fatalf("destroyLocal() error = %v", err)
	}
	if want := []string{"mylab-cp-1"}; !slices.Equal(*gotDelete, want) {
		t.Errorf("deleteVM called with %q, want %q", *gotDelete, want)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("env dir still exists after destroy (stat err = %v)", err)
	}
	if !strings.Contains(buf.String(), "✓ VM \"mylab-cp-1\" deleted\n") {
		t.Errorf("output missing delete message, got: %q", buf.String())
	}
}

func TestDestroyLocalIgnoresUnmanagedVM(t *testing.T) {
	// A VM matching the naming convention exists, but there is no state file:
	// ownership comes from state, so destroy must not touch it.
	setupDestroy(t, listWithMylab, false)
	gotDelete := stubDeleteVM(t, nil)

	err := destroyLocal(io.Discard, "mylab")
	if err == nil || !strings.Contains(err.Error(), `homelab "mylab" not found`) {
		t.Fatalf("destroyLocal() error = %v, want homelab not found", err)
	}
	if len(*gotDelete) != 0 {
		t.Errorf("deleteVM called with %q on an unmanaged VM", *gotDelete)
	}
}

func TestDestroyLocalMultipleVMs(t *testing.T) {
	// Every VM in state is deleted; one already gone is skipped, not an error.
	// VMs that are not in state are never touched, even with a matching name.
	home := t.TempDir()
	t.Setenv("HOME", home)
	stubListInstances(t, `{"list": [
		{"name": "mylab-cp-1", "state": "Running"},
		{"name": "mylab-worker-2", "state": "Running"},
		{"name": "mylab-worker-3", "state": "Running"}
	]}`, nil)
	dir := filepath.Join(home, ".homelab", "mylab")
	state := HomelabState{Name: "mylab", Provider: "local", CreatedAt: time.Now(), VMs: planVMs("mylab", 3)}
	if err := saveState(dir, state); err != nil {
		t.Fatalf("saveState() error = %v", err)
	}
	gotDelete := stubDeleteVM(t, nil)

	var buf bytes.Buffer
	if err := destroyLocal(&buf, "mylab"); err != nil {
		t.Fatalf("destroyLocal() error = %v", err)
	}
	if want := []string{"mylab-cp-1", "mylab-worker-2"}; !slices.Equal(*gotDelete, want) {
		t.Errorf("deleteVM called with %q, want %q", *gotDelete, want)
	}
	if !strings.Contains(buf.String(), `VM "mylab-worker-1" not found`) {
		t.Errorf("output missing not-found message for mylab-worker-1, got: %q", buf.String())
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("env dir still exists after destroy (stat err = %v)", err)
	}
}

func TestDestroyLocalVMAlreadyGone(t *testing.T) {
	// State exists but the VM was deleted outside the tool: clean up local files.
	dir := setupDestroy(t, `{"list": []}`, true)
	gotDelete := stubDeleteVM(t, nil)

	var buf bytes.Buffer
	if err := destroyLocal(&buf, "mylab"); err != nil {
		t.Fatalf("destroyLocal() error = %v", err)
	}
	if len(*gotDelete) != 0 {
		t.Errorf("deleteVM called with %q, want no delete for a missing VM", *gotDelete)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("env dir still exists after destroy (stat err = %v)", err)
	}
	if !strings.Contains(buf.String(), "not found, skipping\n") {
		t.Errorf("output missing cleanup warning, got: %q", buf.String())
	}
}

func TestDestroyLocalNothingToDestroy(t *testing.T) {
	setupDestroy(t, `{"list": []}`, false)
	stubDeleteVM(t, nil)

	err := destroyLocal(io.Discard, "mylab")
	if err == nil || !strings.Contains(err.Error(), `homelab "mylab" not found`) {
		t.Fatalf("destroyLocal() error = %v, want homelab not found", err)
	}
}

func TestDestroyLocalDeleteFails(t *testing.T) {
	// If the VM delete fails, the state file must survive so destroy can be retried.
	dir := setupDestroy(t, listWithMylab, true)
	stubDeleteVM(t, errors.New("multipass exploded"))

	err := destroyLocal(io.Discard, "mylab")
	if err == nil || !strings.Contains(err.Error(), "multipass exploded") {
		t.Fatalf("destroyLocal() error = %v, want delete error", err)
	}
	if _, err := loadState(dir); err != nil {
		t.Errorf("state file gone after failed delete: %v", err)
	}
}

func TestDestroyLocalCorruptStateVMGone(t *testing.T) {
	dir := setupDestroy(t, `{"list": []}`, false)
	stubDeleteVM(t, nil)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}

	err := destroyLocal(io.Discard, "mylab")
	if err == nil || !strings.Contains(err.Error(), "parsing homelab state") {
		t.Fatalf("destroyLocal() error = %v, want state parse error", err)
	}
	if _, statErr := os.Stat(dir); statErr != nil {
		t.Errorf("env dir removed despite corrupt state: %v", statErr)
	}
}

// fakeHost is an in-memory Multipass + k3s that remembers which VMs exist and
// which have k3s installed, so a test can run create, fail, and run it again.
// failOn names the step ("launch", "install", "agent") and VM that fail once.
type fakeHost struct {
	vms        []string
	k3s        []string
	failStep   string
	failVM     string
	agentsDone []string
}

func (h *fakeHost) fail(step, vm string) error {
	if h.failStep == step && h.failVM == vm {
		h.failStep, h.failVM = "", ""
		return fmt.Errorf("%s failed on %s", step, vm)
	}
	return nil
}

// stubFakeHost wires every Multipass and k3s step of createLocal and
// destroyLocal to h, and points HOME at a temp dir. It returns the env dir.
func stubFakeHost(t *testing.T, h *fakeHost, name string) string {
	t.Helper()
	home := stubKubeconfigSteps(t, name+"-cp-1")
	stubVerify(t, nil)
	stubJoinSteps(t, "fake-token", nil)

	origList, origLaunch, origVerifyK3s := listInstances, launch, verifyK3s
	origInstall, origAgent, origDelete := installK3s, installK3sAgent, deleteVM
	t.Cleanup(func() {
		listInstances, launch, verifyK3s = origList, origLaunch, origVerifyK3s
		installK3s, installK3sAgent, deleteVM = origInstall, origAgent, origDelete
	})

	listInstances = func() ([]byte, error) {
		entries := make([]string, len(h.vms))
		for i, vm := range h.vms {
			entries[i] = fmt.Sprintf(`{"name": %q, "state": "Running"}`, vm)
		}
		return []byte(`{"list": [` + strings.Join(entries, ",") + `]}`), nil
	}
	launch = func(w io.Writer, args []string) error {
		vm := args[slices.Index(args, "--name")+1]
		if err := h.fail("launch", vm); err != nil {
			return err
		}
		h.vms = append(h.vms, vm)
		return nil
	}
	verifyK3s = func(vm string) (bool, error) {
		return slices.Contains(h.k3s, vm), nil
	}
	installK3s = func(w io.Writer, vm string) error {
		if err := h.fail("install", vm); err != nil {
			return err
		}
		h.k3s = append(h.k3s, vm)
		return nil
	}
	installK3sAgent = func(w io.Writer, vm, cpIP, token string) error {
		if err := h.fail("agent", vm); err != nil {
			return err
		}
		h.k3s = append(h.k3s, vm)
		h.agentsDone = append(h.agentsDone, vm)
		return nil
	}
	deleteVM = func(vm string) error {
		h.vms = slices.DeleteFunc(h.vms, func(v string) bool { return v == vm })
		return nil
	}
	return filepath.Join(home, ".homelab", name)
}

func TestCreateLocalRerunResumesAfterFailure(t *testing.T) {
	// A create that fails partway, then a rerun, must end with every VM
	// launched, tracked in state, running k3s, and each worker joined once.
	all := []string{"mylab-cp-1", "mylab-worker-1", "mylab-worker-2"}
	tests := []struct {
		name, step, vm string
	}{
		{"launch fails on cp", "launch", "mylab-cp-1"},
		{"launch fails on worker", "launch", "mylab-worker-2"},
		{"k3s install fails", "install", "mylab-cp-1"},
		{"agent join fails", "agent", "mylab-worker-2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := &fakeHost{failStep: tt.step, failVM: tt.vm}
			dir := stubFakeHost(t, h, "mylab")

			err := createLocal(io.Discard, "mylab", 3)
			if err == nil || !strings.Contains(err.Error(), tt.step+" failed on "+tt.vm) {
				t.Fatalf("first createLocal() error = %v, want %s failure on %s", err, tt.step, tt.vm)
			}

			if err := createLocal(io.Discard, "mylab", 3); err != nil {
				t.Fatalf("rerun createLocal() error = %v", err)
			}

			if !slices.Equal(h.vms, all) {
				t.Errorf("VMs = %v, want %v", h.vms, all)
			}
			if !slices.Equal(h.k3s, all) {
				t.Errorf("k3s installed on %v, want %v", h.k3s, all)
			}
			if want := all[1:]; !slices.Equal(h.agentsDone, want) {
				t.Errorf("agents joined %v, want %v (each exactly once)", h.agentsDone, want)
			}
			state, err := loadState(dir)
			if err != nil {
				t.Fatalf("loadState() error = %v", err)
			}
			if !slices.Equal(state.VMs, planVMs("mylab", 3)) {
				t.Errorf("state VMs = %+v, want %+v", state.VMs, planVMs("mylab", 3))
			}
		})
	}
}

func TestDestroyLocalAfterPartialCreate(t *testing.T) {
	// A homelab left half built by a failed create is fully removed by destroy,
	// including a recorded VM that has since disappeared.
	h := &fakeHost{failStep: "launch", failVM: "mylab-worker-2"}
	dir := stubFakeHost(t, h, "mylab")

	if err := createLocal(io.Discard, "mylab", 3); err == nil {
		t.Fatal("createLocal() error = nil, want launch failure")
	}
	// mylab-worker-1 was deleted outside the tool after the failed create.
	h.vms = slices.DeleteFunc(h.vms, func(v string) bool { return v == "mylab-worker-1" })
	h.vms = append(h.vms, "unrelated-vm")

	var buf bytes.Buffer
	if err := destroyLocal(&buf, "mylab"); err != nil {
		t.Fatalf("destroyLocal() error = %v", err)
	}

	if want := []string{"unrelated-vm"}; !slices.Equal(h.vms, want) {
		t.Errorf("VMs left = %v, want %v", h.vms, want)
	}
	if !strings.Contains(buf.String(), `VM "mylab-worker-1" not found, skipping`) {
		t.Errorf("output missing skip message for mylab-worker-1, got: %q", buf.String())
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("env dir still exists after destroy (stat err = %v)", err)
	}
}
