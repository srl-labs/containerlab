//go:build linux && podman
// +build linux,podman

package podman

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	clabconstants "github.com/srl-labs/containerlab/constants"
	"github.com/srl-labs/containerlab/exec"
	"github.com/srl-labs/containerlab/labruntime"
	"github.com/srl-labs/containerlab/links"
	"github.com/srl-labs/containerlab/runtime"
	"github.com/srl-labs/containerlab/types"
	"github.com/srl-labs/containerlab/utils"
	netTypes "go.podman.io/common/libnetwork/types"
	"go.podman.io/podman/v6/pkg/api/handlers"
	"go.podman.io/podman/v6/pkg/bindings"
	"go.podman.io/podman/v6/pkg/bindings/containers"
	"go.podman.io/podman/v6/pkg/bindings/images"
	"go.podman.io/podman/v6/pkg/bindings/network"
	"golang.org/x/term"
)

const (
	RuntimeName    = "podman"
	defaultTimeout = 120 * time.Second
)

type PodmanRuntime struct {
	config *runtime.RuntimeConfig
	mgmt   *types.MgmtNet
}

func init() {
	runtime.Register(RuntimeName, func() runtime.ContainerRuntime {
		return &PodmanRuntime{
			config: &runtime.RuntimeConfig{},
			mgmt:   &types.MgmtNet{},
		}
	})
}

// Init is used to initialize our runtime struct by calling all methods received from the caller
// Invokes methods such as WithConfig, WithMgmtNet etc to populate the fields.
func (r *PodmanRuntime) Init(opts ...runtime.RuntimeOption) error {
	for _, f := range opts {
		f(r)
	}
	r.config.VerifyLinkParams = links.NewVerifyLinkParams()
	r.config.VerifyLinkParams.RunBridgeExistsCheck = false

	return nil
}

func (r *PodmanRuntime) Mgmt() *types.MgmtNet { return r.mgmt }

func (r *PodmanRuntime) WithConfig(cfg *runtime.RuntimeConfig) {
	log.Debugf("Podman method WithConfig was called with cfg params: %+v", cfg)
	// Check for nil pointers on input
	if cfg == nil {
		log.Errorf("Method WithConfig has received a nil pointer")
		return
	}
	r.config = cfg
	if r.config.Timeout <= 0 {
		r.config.Timeout = defaultTimeout
	}
}

// WithMgmtNet assigns struct mgmt net parameters to the runtime struct.
func (r *PodmanRuntime) WithMgmtNet(net *types.MgmtNet) {
	// Check for nil pointers on input
	if net == nil {
		log.Errorf("Method WithMgmtNet has received a nil pointer")
		return
	}
	log.Debugf("Podman method WithMgmtNet was called with net params: %+v", net)
	r.mgmt = net
}

// WithKeepMgmtNet defines that we shouldn't delete mgmt network(s).
func (r *PodmanRuntime) WithKeepMgmtNet() {
	r.config.KeepMgmtNet = true
}

// MgmtNetworkExists reports whether the management network bound to the runtime exists.
var _ runtime.MgmtNetworkChecker = (*PodmanRuntime)(nil)

func (r *PodmanRuntime) MgmtNetworkExists(ctx context.Context) (bool, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return false, err
	}

	return network.Exists(ctx, r.mgmt.Network, &network.ExistsOptions{})
}

// NetworkAddresses returns occupied addresses in the requested subnets.
// Only networks with overlapping IPAM pools are inspected.
func (r *PodmanRuntime) NetworkAddresses(
	ctx context.Context,
	subnets []netip.Prefix,
) ([]runtime.NetworkAddress, error) {
	if len(subnets) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, r.config.Timeout)
	defer cancel()
	if _, err := bindings.GetClient(ctx); err != nil {
		var connectErr error
		ctx, connectErr = r.connect(ctx)
		if connectErr != nil {
			return nil, connectErr
		}
	}
	networks, err := network.List(ctx, &network.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Podman network pools: %w", err)
	}
	var addresses []runtime.NetworkAddress
	for _, listed := range networks {
		matches := false
		for _, pool := range listed.Subnets {
			prefix, err := netip.ParsePrefix(pool.Subnet.String())
			if err != nil {
				return nil, fmt.Errorf("network %s subnet: %w", listed.Name, err)
			}
			for _, subnet := range subnets {
				if prefix.Overlaps(subnet) {
					matches = true
				}
			}
		}
		if !matches {
			continue
		}
		details, err := network.Inspect(ctx, listed.ID, &network.InspectOptions{})
		if err != nil {
			return nil, fmt.Errorf(
				"inspect occupied addresses on Podman network %s: %w",
				listed.Name,
				err,
			)
		}
		add := func(ip netip.Addr, containerID string) {
			ip = ip.Unmap()
			for _, subnet := range subnets {
				if subnet.Contains(ip) {
					addresses = append(
						addresses,
						runtime.NetworkAddress{
							NetworkName: details.Name,
							ContainerID: containerID,
							Address:     ip,
						},
					)
					break
				}
			}
		}
		for _, pool := range details.Subnets {
			if ip, ok := netip.AddrFromSlice(pool.Gateway); ok {
				add(ip, "")
			}
		}
		for id, container := range details.Containers {
			for _, iface := range container.Interfaces {
				for _, address := range iface.Subnets {
					if ip, ok := netip.AddrFromSlice(address.IPNet.IP); ok {
						add(ip, id)
					}
				}
			}
		}
	}
	return addresses, nil
}

func (*PodmanRuntime) SyncMgmtHostRoutes(context.Context) error {
	return fmt.Errorf("macvlan management host routes are not implemented for Podman runtime")
}

// CreateNet used to create a new bridge for clab mgmt network.
func (r *PodmanRuntime) CreateNet(
	ctx context.Context,
	_ ...runtime.NetworkCreateOptions,
) error {
	if err := r.mgmt.Validate(); err != nil {
		return err
	}
	if r.mgmt.Driver == types.MgmtDriverMacvlan {
		return fmt.Errorf("macvlan management networks are not implemented for Podman runtime")
	}

	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}
	log.FromContext(ctx).Debugf("Trying to create a management network with params %+v", r.mgmt)
	// check the network existence first
	b, err := network.Exists(ctx, r.mgmt.Network, &network.ExistsOptions{})
	if err != nil {
		return err
	}
	// Create if the network doesn't exist
	if !b {
		netopts, err := r.netOpts(ctx)
		if err != nil {
			return err
		}
		log.FromContext(ctx).Debugf("Trying to create mgmt network with params: %+v", netopts)
		resp, err := network.Create(ctx, &netopts)
		if err != nil {
			return err
		}
		log.FromContext(ctx).Debugf("Create network response was: %+v", resp)
	}
	details, err := network.Inspect(ctx, r.mgmt.Network, &network.InspectOptions{})
	if err != nil {
		return err
	}
	if r.mgmt.Bridge == "" {
		r.mgmt.Bridge = details.NetworkInterface
	}
	if err := setMgmtIPAMFromPodmanSubnets(r.mgmt, details.Subnets); err != nil {
		return err
	}

	return nil
}

func setMgmtIPAMFromPodmanSubnets(m *types.MgmtNet, subnets []netTypes.Subnet) error {
	m.IPv4Subnet, m.IPv6Subnet = "", ""
	m.IPv4Gw, m.IPv6Gw = "", ""
	m.IPv4Range, m.IPv6Range = "", ""
	for _, subnet := range subnets {
		gateway := ""
		if subnet.Gateway != nil {
			gateway = subnet.Gateway.String()
		}
		ipRange, err := podmanLeaseRangePrefix(subnet.LeaseRange)
		if err != nil {
			return err
		}
		if subnet.Subnet.IP.To4() != nil {
			m.IPv4Subnet, m.IPv4Gw, m.IPv4Range = subnet.Subnet.String(), gateway, ipRange
		} else {
			m.IPv6Subnet, m.IPv6Gw, m.IPv6Range = subnet.Subnet.String(), gateway, ipRange
		}
	}
	return nil
}

// DeleteNet deletes a clab mgmt bridge.
func (r *PodmanRuntime) DeleteNet(ctx context.Context) error {
	// Skip if "keep mgmt" is set
	log.FromContext(ctx).Debugf(
		"Method DeleteNet was called with runtime inputs %+v and net settings %+v",
		r,
		r.mgmt,
	)
	if r.config.KeepMgmtNet {
		return nil
	}
	if _, err := bindings.GetClient(ctx); err != nil {
		var connectErr error
		ctx, connectErr = r.connect(ctx)
		if connectErr != nil {
			return connectErr
		}
	}

	// Like on docker, only networks carrying the containerlab label are deleted, so
	// a destroy keeps a network the user created and named in the topology.
	details, err := network.Inspect(ctx, r.mgmt.Network, &network.InspectOptions{})
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, ok := details.Labels[clabconstants.Containerlab]; !ok {
		log.FromContext(ctx).Debugf(
			"network %q was not created by containerlab, deletion skipped",
			r.mgmt.Network,
		)
		return nil
	}
	log.FromContext(ctx).Debugf("trying to delete mgmt network %v", r.mgmt.Network)

	// Removal can fail with "network is being used" right after destroy has
	// deleted all lab containers, because podman can briefly still consider
	// them associated with the network. A short retry rides out that window.
	// Force is deliberately not set: it would also delete any containers
	// still attached to the network, such as those of another lab sharing
	// the default mgmt network.
	const (
		netInUseRetries      = 3
		netInUseRetryBackoff = time.Second
	)

	for attempt := range netInUseRetries {
		_, err = network.Remove(ctx, r.mgmt.Network, &network.RemoveOptions{})
		if err == nil || !isNetworkInUseErr(err) || attempt == netInUseRetries-1 {
			break
		}
		log.FromContext(ctx).Debugf(
			"transient in-use error removing network %q (attempt %d/%d): %v",
			r.mgmt.Network,
			attempt+1,
			netInUseRetries,
			err,
		)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(netInUseRetryBackoff):
		}
	}
	if err != nil {
		return fmt.Errorf("error while trying to remove a mgmt network %w", err)
	}
	return nil
}

// isNetworkInUseErr reports whether err is podman's "network is being used"
// error, raised while any container is still associated with the network.
func isNetworkInUseErr(err error) bool {
	return strings.Contains(err.Error(), "network is being used")
}

func (r *PodmanRuntime) PullImage(
	ctx context.Context,
	image string,
	pullPolicy types.PullPolicyValue,
) error {
	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}
	// avoid short-hand image names
	// https://www.redhat.com/sysadmin/container-image-short-names
	canonicalImage := utils.GetCanonicalImageName(image)

	// Check the existence
	ex, err := images.Exists(ctx, canonicalImage, &images.ExistsOptions{})
	if err != nil {
		return err
	}

	if pullPolicy == types.PullPolicyNever {
		if ex {
			// image present, all good
			log.FromContext(ctx).Debugf("Image %s present, skip pulling", image)
			return nil
		} else {
			// image not found but pull policy = never
			return fmt.Errorf(
				"image %s not found locally, but image-pull-policy is %s",
				image,
				pullPolicy,
			)
		}
	}
	if pullPolicy == types.PullPolicyIfNotPresent && ex == true {
		// pull policy == IfNotPresent and image is present
		log.FromContext(ctx).Debugf("Image %s present, skip pulling", image)
		return nil
	}

	// Pull the image if it doesn't exist
	if !ex || pullPolicy == types.PullPolicyAlways {
		_, err = images.Pull(ctx, canonicalImage, &images.PullOptions{})
	}
	return err
}

// CreateContainer creates a container, but does not start it.
func (r *PodmanRuntime) CreateContainer(
	ctx context.Context,
	cfg *types.NodeConfig,
) (string, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return "", err
	}
	sg, err := r.createContainerSpec(ctx, cfg)
	if err != nil {
		return "", fmt.Errorf(
			"error while trying to create a container spec for node %q: %w",
			cfg.LongName,
			err,
		)
	}
	res, err := containers.CreateWithSpec(ctx, &sg, &containers.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("failed to create container %q: %w", cfg.LongName, err)
	}
	log.FromContext(ctx).Debugf(
		"Created a container with ID %v, warnings %v",
		res.ID,
		res.Warnings,
	)
	return res.ID, nil
}

// StartContainer starts a previously created container by ID or its name and executes post-start
// actions method.
func (r *PodmanRuntime) StartContainer(
	ctx context.Context,
	cID string,
	node runtime.Node,
) (any, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	cfg := node.Config()

	err = containers.Start(ctx, cID, &containers.StartOptions{})
	if err != nil {
		return nil, fmt.Errorf("error while starting a container %q: %w", cfg.LongName, err)
	}
	err = r.postStartActions(ctx, cID, cfg)
	if err != nil {
		return nil, fmt.Errorf("error while starting a container %q: %w", cfg.LongName, err)
	}
	return nil, nil
}

func (r *PodmanRuntime) PauseContainer(ctx context.Context, cID string) error {
	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}
	return containers.Pause(ctx, cID, &containers.PauseOptions{})
}

func (r *PodmanRuntime) UnpauseContainer(ctx context.Context, cID string) error {
	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}
	return containers.Unpause(ctx, cID, &containers.UnpauseOptions{})
}

func (r *PodmanRuntime) StopContainer(
	ctx context.Context,
	cID string,
	stopSignal types.Signal,
) error {
	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}

	stopTimeout := uint(r.config.Timeout.Seconds())
	if stopSignal == "" {
		return containers.Stop(ctx, cID, &containers.StopOptions{Timeout: &stopTimeout})
	}

	signal := string(stopSignal)
	log.FromContext(ctx).Debugf("using custom stop signal %q for container %q", signal, cID)
	if err := containers.Kill(ctx, cID, &containers.KillOptions{Signal: &signal}); err != nil {
		return err
	}

	waitCtx, cancel := context.WithTimeout(ctx, r.config.Timeout)
	defer cancel()

	_, err = containers.Wait(waitCtx, cID, &containers.WaitOptions{})
	if err != nil {
		return err
	}

	return nil
}

// ListContainers returns a list of all available containers in the system in a
// containerlab-specific struct.
func (r *PodmanRuntime) ListContainers(
	ctx context.Context,
	filters []*types.GenericFilter,
) ([]runtime.GenericContainer, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	filter := r.buildFilterString(ctx, filters)
	listOpts := new(containers.ListOptions).WithAll(true).WithFilters(filter)
	cList, err := containers.List(ctx, listOpts)
	if err != nil {
		return nil, err
	}
	return r.produceGenericContainerList(ctx, cList)
}

func (r *PodmanRuntime) GetNSPath(ctx context.Context, cID string) (string, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return "", err
	}
	inspect, err := containers.Inspect(ctx, cID, &containers.InspectOptions{})
	if err != nil {
		return "", err
	}
	// Prefer podman's reported sandbox key when it exists, but fall back to /run/netns/<name>
	// to support stopped containers and containerlab-managed netns links.
	nspath := inspect.NetworkSettings.SandboxKey
	if nspath != "" && utils.FileOrDirExists(nspath) {
		log.FromContext(ctx).Debugf(
			"Method GetNSPath was called with a resulting nspath %q",
			nspath,
		)
		return nspath, nil
	}

	runNetns := filepath.Join("/run/netns", cID)
	if utils.FileOrDirExists(runNetns) {
		log.FromContext(ctx).Debugf("Method GetNSPath falling back to %q", runNetns)
		return runNetns, nil
	}

	// For host network containers sandbox key is typically empty.
	if nspath == "" {
		log.FromContext(ctx).Debugf(
			"Method GetNSPath was called with a resulting nspath %q",
			nspath,
		)
		return "", nil
	}

	return "", fmt.Errorf("namespace path not available for container %s", cID)
}

// LogNonRunningContainerOutput implements runtime.ContainerRuntime (no-op for Podman).
func (*PodmanRuntime) LogNonRunningContainerOutput(context.Context, string) {}

func (r *PodmanRuntime) Exec(
	ctx context.Context,
	cID string,
	execCmd *exec.ExecCmd,
) (*exec.ExecResult, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return nil, err
	}
	execCreateConf := handlers.ExecCreateConfig{}
	execCreateConf.User = "root"
	execCreateConf.AttachStderr = true
	execCreateConf.AttachStdout = true
	execCreateConf.Cmd = execCmd.GetCmd()
	execID, err := containers.ExecCreate(ctx, cID, &execCreateConf)
	if err != nil {
		log.FromContext(ctx).Errorf("failed to create exec in container %q: %v", cID, err)
		return nil, err
	}
	var sOut, sErr podmanWriterCloser
	execSAAOpts := new(
		containers.ExecStartAndAttachOptions,
	).WithOutputStream(&sOut).
		WithErrorStream(
			&sErr).
		WithAttachOutput(true).
		WithAttachError(true)

	err = containers.ExecStartAndAttach(ctx, execID, execSAAOpts)
	if err != nil {
		log.FromContext(ctx).Errorf("failed to start/attach exec in container %q: %v", cID, err)
		return nil, err
	}
	// perform inspection to retrieve the exitcode
	inspectOut, err := containers.ExecInspect(ctx, execID, nil)
	if err != nil {
		return nil, err
	}
	log.FromContext(ctx).Debugf(
		"Exec attached to the container %q and got stdout %q and stderr %q",
		cID,
		sOut.Bytes(),
		sErr.Bytes(),
	)

	// fill the execution result
	execResult := exec.NewExecResult(execCmd)
	execResult.SetStdErr(sErr.Bytes())
	execResult.SetStdOut(sOut.Bytes())
	execResult.SetReturnCode(inspectOut.ExitCode)

	return execResult, nil
}

func (r *PodmanRuntime) ExecNotWait(ctx context.Context, cID string, exec *exec.ExecCmd) error {
	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}
	execCreateConf := handlers.ExecCreateConfig{}
	execCreateConf.Tty = false
	execCreateConf.AttachStderr = false
	execCreateConf.AttachStdout = false
	execCreateConf.Cmd = exec.GetCmd()
	execID, err := containers.ExecCreate(ctx, cID, &execCreateConf)
	if err != nil {
		log.FromContext(ctx).Errorf("failed to create exec in container %q: %v", cID, err)
		return err
	}
	execSAAOpts := new(containers.ExecStartAndAttachOptions)
	err = containers.ExecStartAndAttach(ctx, execID, execSAAOpts)
	return err
}

// DeleteContainer removes a given container from the system (if it exists).
func (r *PodmanRuntime) DeleteContainer(ctx context.Context, contName string) error {
	force := !r.config.GracefulShutdown
	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}
	if !force {
		// Try to stop the containers first in case of graceful shutdown
		err = containers.Stop(ctx, contName, &containers.StopOptions{})
		if err != nil {
			log.FromContext(ctx).Warnf("Unable to stop %q gracefully: %v", contName, err)
		}
	}
	// and do a force removal in the end
	force = true
	depend := true
	_, err = containers.Remove(
		ctx,
		contName,
		&containers.RemoveOptions{Force: &force, Depend: &depend},
	)
	// The netns symlink created on start goes away with the container, also when the container
	// was already gone. A container that could not be removed keeps it.
	if err == nil || isNotFound(err) {
		_ = utils.DeleteNetnsSymlink(ctx, contName)
	}
	return err
}

// isNotFound reports whether the podman API answered that the requested object does not exist.
func isNotFound(err error) bool {
	code, codeErr := bindings.CheckResponseCode(err)
	return codeErr == nil && code == http.StatusNotFound
}

// Config returns the runtime configuration options.
func (r *PodmanRuntime) Config() runtime.RuntimeConfig {
	return *r.config
}

// GetName returns runtime name as a string.
func (r *PodmanRuntime) GetName() string {
	return RuntimeName
}

// GetHostsPath returns fs path to a file which is mounted as /etc/hosts into a given container.
func (r *PodmanRuntime) GetHostsPath(ctx context.Context, cID string) (string, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return "", err
	}
	inspect, err := containers.Inspect(ctx, cID, &containers.InspectOptions{})
	if err != nil {
		return "", err
	}
	hostsPath := inspect.HostsPath
	log.FromContext(ctx).Debugf(
		"Method GetHostsPath was called with a resulting path %q",
		hostsPath,
	)
	return hostsPath, nil
}

// GetContainerStatus retrieves the ContainerStatus of the named container.
func (r *PodmanRuntime) GetContainerStatus(
	ctx context.Context,
	cID string,
) runtime.ContainerStatus {
	ctx, err := r.connect(ctx)
	if err != nil {
		return runtime.NotFound
	}
	icd, err := containers.Inspect(ctx, cID, nil)
	if err != nil {
		return runtime.NotFound
	}
	if icd.State == nil {
		return runtime.NotFound
	}
	st := icd.State
	if st.Paused {
		return runtime.Paused
	}
	if st.Running {
		return runtime.Running
	}
	if st.Restarting {
		return runtime.Restarting
	}
	if st.Dead {
		return runtime.Stopped
	}
	switch strings.ToLower(st.Status) {
	case "configured":
		return runtime.Created
	case "removing":
		return runtime.Removing
	case "exited", "stopped", "stopping":
		return runtime.Stopped
	default:
		// Unknown non-running state: treat as no joinable netns (align with historical Stopped).
		return runtime.Stopped
	}
}

// IsHealthy returns true is the container is reported as being healthy, false otherwise.
func (r *PodmanRuntime) IsHealthy(ctx context.Context, cID string) (bool, error) {
	ctx, err := r.connect(ctx)
	if err != nil {
		return false, err
	}
	icd, err := containers.Inspect(ctx, cID, nil)
	if err != nil {
		return false, err
	}
	return icd.State.Health.Status == "healthy", nil
}

func (*PodmanRuntime) WriteToStdinNoWait(ctx context.Context, cID string, data []byte) error {
	log.FromContext(ctx).Infof("WriteToStdinNoWait is not yet implemented for Podman runtime")
	return nil
}

func (r *PodmanRuntime) CheckConnection(ctx context.Context) error {
	_, err := r.connect(ctx)
	if err != nil {
		return fmt.Errorf("could not connect to Podman runtime: %w", err)
	}

	return nil
}

func (r *PodmanRuntime) GetRuntimeSocket() (string, error) {
	socket := "/run/podman/podman.sock"

	// For rootless podman, check if XDG_RUNTIME_DIR is set
	if os.Getenv("XDG_RUNTIME_DIR") != "" {
		userID := os.Getenv("UID")
		if userID == "" {
			userID = strconv.Itoa(os.Getuid())
		}
		nonRootSocket := fmt.Sprintf("/run/user/%s/podman/podman.sock", userID)
		if _, err := os.Stat(nonRootSocket); err == nil {
			socket = nonRootSocket
		}
	}
	return socket, nil
}

func (*PodmanRuntime) StreamLogs(ctx context.Context, containerName string) (io.ReadCloser, error) {
	return nil, fmt.Errorf("StreamLogs not implemented for Podman runtime")
}

// WriteContainerLogs writes a container's log through the Podman API.
func (r *PodmanRuntime) WriteContainerLogs(
	ctx context.Context,
	containerName string,
	opts runtime.ContainerLogOptions,
	stdout, stderr io.Writer,
) error {
	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}

	stdoutCh := make(chan string)
	stderrCh := make(chan string)
	done := make(chan error, 1)

	go func() {
		logOpts := new(containers.LogOptions).
			WithStdout(true).
			WithStderr(true).
			WithFollow(opts.Follow).
			WithTimestamps(opts.Timestamps).
			WithTail(runtime.LogTail(opts.Tail))
		done <- containers.Logs(ctx, containerName, logOpts, stdoutCh, stderrCh)
	}()

	// the bindings send on the channels without watching the context; keep draining them
	// after an early return so the sender can finish
	drain := func() {
		go func() {
			for {
				select {
				case <-stdoutCh:
				case <-stderrCh:
				case <-done:
					return
				}
			}
		}()
	}

	for {
		select {
		case line := <-stdoutCh:
			if _, err := io.WriteString(stdout, line); err != nil {
				drain()
				return err
			}
		case line := <-stderrCh:
			if _, err := io.WriteString(stderr, line); err != nil {
				drain()
				return err
			}
		case err := <-done:
			if err != nil && ctx.Err() == nil {
				return fmt.Errorf("failed to get container logs: %w", err)
			}

			return nil
		}
	}
}

// AttachContainer runs an interactive command in a container through a Podman exec session.
// The Podman bindings run a terminal session from the process's own terminal, which they set
// to raw mode and take the size from, so streams.Resize is not used.
func (r *PodmanRuntime) AttachContainer(
	ctx context.Context,
	containerName string,
	cmd []string,
	tty bool,
	streams labruntime.AttachStreams,
) error {
	if tty && term.IsTerminal(int(os.Stdin.Fd())) && streams.Stdin != os.Stdin {
		return errors.New("podman connects a terminal session to containerlab's terminal, " +
			"so the session needs containerlab's stdin")
	}

	ctx, err := r.connect(ctx)
	if err != nil {
		return err
	}

	execCreateConf := handlers.ExecCreateConfig{}
	execCreateConf.User = "root"
	execCreateConf.Tty = tty
	execCreateConf.AttachStdin = streams.Stdin != nil
	execCreateConf.AttachStdout = streams.Stdout != nil
	execCreateConf.AttachStderr = streams.Stderr != nil
	execCreateConf.Cmd = cmd
	execID, err := containers.ExecCreate(ctx, containerName, &execCreateConf)
	if err != nil {
		return fmt.Errorf("failed to create exec in container %q: %w", containerName, err)
	}

	execSAAOpts := new(containers.ExecStartAndAttachOptions)
	if streams.Stdin != nil {
		execSAAOpts.WithInputStream(*bufio.NewReader(streams.Stdin)).WithAttachInput(true)
	}
	if streams.Stdout != nil {
		execSAAOpts.WithOutputStream(streams.Stdout).WithAttachOutput(true)
	}
	if streams.Stderr != nil {
		execSAAOpts.WithErrorStream(streams.Stderr).WithAttachError(true)
	}

	if err := containers.ExecStartAndAttach(ctx, execID, execSAAOpts); err != nil {
		return fmt.Errorf("failed to start/attach exec in container %q: %w", containerName, err)
	}

	inspectOut, err := containers.ExecInspect(ctx, execID, nil)
	if err != nil {
		return err
	}
	if inspectOut.ExitCode != 0 {
		return &labruntime.CommandExitError{Code: inspectOut.ExitCode}
	}

	return nil
}

func (*PodmanRuntime) StreamEvents(
	context.Context,
	runtime.EventStreamOptions,
) (<-chan runtime.ContainerEvent, <-chan error, error) {
	return nil, nil, fmt.Errorf("StreamEvents is not implemented for Podman runtime")
}

func (p *PodmanRuntime) InspectImage(
	ctx context.Context,
	imageName string,
) (*runtime.ImageInspect, error) {
	return nil, fmt.Errorf("InspectImage not implemented for Podman runtime")
}

func (p *PodmanRuntime) CopyToContainer(
	ctx context.Context,
	cID string,
	dstPath string,
	srcPath string,
) error {
	ctx, err := p.connect(ctx)
	if err != nil {
		return err
	}

	tarBuf, err := utils.FileToTarStream(dstPath, srcPath)
	if err != nil {
		return fmt.Errorf("error creating tar stream from source file %s: %w", srcPath, err)
	}

	opts := &containers.CopyOptions{
		NoOverwriteDirNonDir: new(true),
	}

	log.FromContext(ctx).Debugf("copying path %v -> %v to container %v", srcPath, dstPath, cID)
	_, err = containers.CopyFromArchiveWithOptions(ctx, cID, filepath.Dir(dstPath), tarBuf, opts)
	if err != nil {
		return fmt.Errorf(
			"error copying path %v -> %v to container (%v): %w",
			srcPath,
			dstPath,
			cID,
			err,
		)
	}

	return nil
}
