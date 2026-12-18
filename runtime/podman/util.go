//go:build linux && podman
// +build linux,podman

package podman

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/dustin/go-humanize"
	"github.com/opencontainers/runtime-spec/specs-go"
	netTypes "go.podman.io/common/libnetwork/types"
	netUtil "go.podman.io/common/libnetwork/util"
	"go.podman.io/image/v5/manifest"
	"go.podman.io/podman/v6/libpod/define"
	"go.podman.io/podman/v6/pkg/bindings/containers"
	"go.podman.io/podman/v6/pkg/domain/entities"
	"go.podman.io/podman/v6/pkg/specgen"

	"github.com/charmbracelet/log"
	"github.com/google/shlex"
	"github.com/srl-labs/containerlab/runtime"
	"github.com/srl-labs/containerlab/types"
	"github.com/srl-labs/containerlab/utils"
	"go.podman.io/podman/v6/pkg/bindings"
)

type podmanWriterCloser struct {
	bytes.Buffer
}

func (*podmanWriterCloser) Close() error {
	return nil
}

func (*PodmanRuntime) connect(ctx context.Context) (context.Context, error) {
	return bindings.NewConnection(ctx, "unix://run/podman/podman.sock")
}

func (r *PodmanRuntime) createContainerSpec(
	ctx context.Context,
	cfg *types.NodeConfig,
) (specgen.SpecGenerator, error) {
	sg := specgen.SpecGenerator{}
	var err error
	var cmd []string
	if strings.TrimSpace(cfg.Cmd) != "" {
		cmd, err = shlex.Split(cfg.Cmd)
		if err != nil {
			return sg, err
		}
	}
	var entrypoint []string
	if strings.TrimSpace(cfg.Entrypoint) != "" {
		entrypoint, err = shlex.Split(cfg.Entrypoint)
		if err != nil {
			return sg, err
		}
	}
	// Main container specs
	labels := cfg.Labels
	// encode a mgmt net name as an extra label
	labels["clab-net-mgmt"] = r.mgmt.Network
	specBasicConfig := specgen.ContainerBasicConfig{
		Name:       cfg.LongName,
		Entrypoint: entrypoint,
		Command:    cmd,
		EnvHost:    new(false),
		HTTPProxy:  new(false),
		Env:        cfg.Env,
		Terminal:   new(true),
		Stdin:      new(true),
		Labels:     cfg.Labels,
		Hostname:   cfg.GetHostname(),
		Sysctl:     cfg.Sysctls,
		Remove:     new(false),
	}
	// Storage, image and mounts
	mounts, volumes, err := r.convertMounts(ctx, cfg.Binds, cfg.Volumes)
	if err != nil {
		return sg, fmt.Errorf("failed to convert mounts: %w", err)
	}
	mounts = append(mounts, convertTmpfsMounts(cfg.Tmpfs)...)
	devices := make([]specs.LinuxDevice, 0, len(cfg.Devices))
	for _, device := range cfg.Devices {
		devices = append(devices, specs.LinuxDevice{Path: device})
	}
	specStorageConfig := specgen.ContainerStorageConfig{
		Image:   cfg.Image,
		Devices: devices,
		// Rootfs:            "",
		// ImageVolumeMode:   "",
		// VolumesFrom:       nil,
		// Init:              false,
		// InitPath:          "",
		Mounts:  mounts,
		Volumes: volumes,
		// OverlayVolumes:    nil,
		// ImageVolumes:      nil,
		// DeviceCGroupRule:  nil,
		// IpcNS:             specgen.Namespace{},
		// ShmSize:           nil,
		// WorkDir:           "",
		// RootfsPropagation: "",
		// Secrets:           nil,
		// Volatile:          false,
	}
	if cfg.ShmSize != "" {
		shmSize, err := humanize.ParseBytes(cfg.ShmSize)
		if err != nil {
			return sg, fmt.Errorf(
				"failed to parse shm-size %q for container %q: %w",
				cfg.ShmSize,
				cfg.LongName,
				err,
			)
		}
		shmSizeInt := int64(shmSize)
		specStorageConfig.ShmSize = &shmSizeInt
	}
	// Security
	specSecurityConfig := specgen.ContainerSecurityConfig{
		Privileged: new(cfg.Privileged),
		User:       cfg.User,
		CapAdd:     cfg.CapAdd,
	}
	if err := applySecurityOpts(cfg.SecurityOpts, &specSecurityConfig); err != nil {
		return sg, err
	}

	specCgroupConfig := specgen.ContainerCgroupConfig{
		CgroupNS:     specgen.Namespace{},
		CgroupParent: cfg.CgroupParent,
	}
	if cfg.CgroupnsMode != "" {
		specCgroupConfig.CgroupNS, err = specgen.ParseCgroupNamespace(cfg.CgroupnsMode)
		if err != nil {
			return sg, err
		}
	}
	// Resource limits
	var (
		resLimits specs.LinuxResources
		lMem      specs.LinuxMemory
		lCPU      specs.LinuxCPU
	)
	// Memory limits
	if cfg.Memory != "" {
		mem, err := humanize.ParseBytes(cfg.Memory)
		mem64 := int64(mem)
		if err != nil {
			log.FromContext(ctx).Warnf(
				"Unable to parse memory limit %q for node %q",
				cfg.Memory,
				cfg.LongName,
			)
		}
		lMem.Limit = &mem64
	}
	resLimits.Memory = &lMem
	// CPU resources limits
	if cfg.CPU != 0 {
		quota := int64(cfg.CPU * 100000)
		lCPU.Quota = &quota
		period := uint64(100000)
		lCPU.Period = &period
	}
	if cfg.CPUSet != "" {
		lCPU.Cpus = cfg.CPUSet
	}
	resLimits.CPU = &lCPU

	specResConfig := specgen.ContainerResourceConfig{
		ResourceLimits: &resLimits,
		// Rlimits:                 nil,
		// OOMScoreAdj:             nil,
		// WeightDevice:            nil,
		// ThrottleReadBpsDevice:   nil,
		// ThrottleWriteBpsDevice:  nil,
		// ThrottleReadIOPSDevice:  nil,
		// ThrottleWriteIOPSDevice: nil,
		// CgroupConf:              nil,
		// CPUPeriod:               0,
		// CPUQuota:                0,
	}
	// Defaults for health checks
	specHCheckConfig := specgen.ContainerHealthCheckConfig{
		HealthLogDestination: "local",
	}

	if cfg.Healthcheck != nil {
		specHCheckConfig.HealthConfig = &manifest.Schema2HealthConfig{}
		specHCheckConfig.HealthConfig.Test = cfg.Healthcheck.Test
		specHCheckConfig.HealthConfig.Retries = cfg.Healthcheck.Retries
		specHCheckConfig.HealthConfig.Interval = cfg.Healthcheck.GetIntervalDuration()
		specHCheckConfig.HealthConfig.StartPeriod =
			cfg.Healthcheck.GetStartPeriodDuration()
		specHCheckConfig.HealthConfig.Timeout = cfg.Healthcheck.GetTimeoutDuration()
	}

	// Everything below is related to network spec of a container
	specNetConfig := specgen.ContainerNetworkConfig{}

	netMode := strings.SplitN(cfg.NetworkMode, ":", 2)
	switch netMode[0] {
	case "container":
		// We expect exactly two arguments in this case ("container" keyword & cont. name/ID)
		if len(netMode) != 2 {
			return sg, fmt.Errorf(
				"container network mode was specified for container %q, but no container name was found: %q",
				cfg.ShortName,
				netMode,
			)
		}
		// also cont. ID shouldn't be empty
		if netMode[1] == "" {
			return sg, fmt.Errorf(
				"container network mode was specified for container %q, but no container name was found: %q",
				cfg.ShortName,
				netMode,
			)
		}
		target, ok := runtime.NetworkTarget(ctx, netMode[1])
		if !ok {
			target = cfg.LabContainerName(netMode[1])
		}

		specNetConfig = specgen.ContainerNetworkConfig{
			NetNS: specgen.Namespace{
				NSMode: "container",
				Value:  target,
			},
		}
	case "host":
		specNetConfig = specgen.ContainerNetworkConfig{
			NetNS: specgen.Namespace{NSMode: specgen.Host},
			// UseImageResolvConf:  false,
			UseImageHosts: new(false),
			HostAdd:       cfg.ExtraHosts,
			// NetworkOptions:      nil,
		}
	case "none":
		specNetConfig = specgen.ContainerNetworkConfig{
			NetNS:         specgen.Namespace{NSMode: specgen.NoNetwork},
			UseImageHosts: new(false),
			HostAdd:       cfg.ExtraHosts,
		}
	// Bridge will be used if none provided
	case "bridge", "":
		netName := r.mgmt.Network

		var hwAddr netTypes.HardwareAddr
		if cfg.MacAddress != "" {
			mac, err := net.ParseMAC(cfg.MacAddress)
			if err != nil && cfg.MacAddress != "" {
				return sg, err
			}
			// Podman uses a custom type for mac addresses, so we need to convert it first
			hwAddr = netTypes.HardwareAddr(mac)
		}
		staticIPs := make([]net.IP, 0)
		if mgmtv4Addr := net.ParseIP(cfg.MgmtIPv4Address); mgmtv4Addr != nil {
			staticIPs = append(staticIPs, mgmtv4Addr)
		}
		if mgmtv6Addr := net.ParseIP(cfg.MgmtIPv6Address); mgmtv6Addr != nil {
			staticIPs = append(staticIPs, mgmtv6Addr)
		}
		// Static IPs & Macs are properties of a network attachment
		nets := map[string]netTypes.PerNetworkOptions{netName: {
			StaticIPs:     staticIPs,
			Aliases:       cfg.Aliases,
			StaticMAC:     hwAddr,
			InterfaceName: "",
		}}
		portmap, err := r.convertPortMap(ctx, cfg.PortBindings)
		if err != nil {
			return sg, err
		}
		expose, err := r.convertExpose(ctx, cfg.PortSet)
		if err != nil {
			return sg, err
		}
		specNetConfig = specgen.ContainerNetworkConfig{
			NetNS:               specgen.Namespace{NSMode: "bridge"},
			PortMappings:        portmap,
			PublishExposedPorts: new(false),
			Expose:              expose,
			Networks:            nets,
			// UseImageResolvConf:  false,
			UseImageHosts: new(false),
			HostAdd:       cfg.ExtraHosts,
			// NetworkOptions:      nil,
		}
		if cfg.DNS != nil {
			var dnsServers []net.IP
			// DNS Servers need to be provided as net.IP so we need to convert the strings.
			for _, servip := range cfg.DNS.Servers {
				netip := net.ParseIP(servip)
				if netip != nil {
					dnsServers = append(dnsServers, netip)
				} else {
					log.FromContext(ctx).Errorf("%q given as DNS server is not a valid IP", servip)
				}
			}
			specNetConfig.DNSServers = dnsServers
			specNetConfig.DNSSearch = cfg.DNS.Search
			specNetConfig.DNSOptions = cfg.DNS.Options
		}

	default:
		return sg, fmt.Errorf("network Mode %q is not currently supported with Podman", netMode)
	}

	// process pid namespace mode
	specBasicConfig.PidNS, err = specgen.ParseNamespace(cfg.PidMode)
	if err != nil {
		return sg, err
	}

	// Compile the final spec
	sg = specgen.SpecGenerator{
		ContainerBasicConfig:       specBasicConfig,
		ContainerStorageConfig:     specStorageConfig,
		ContainerSecurityConfig:    specSecurityConfig,
		ContainerCgroupConfig:      specCgroupConfig,
		ContainerNetworkConfig:     specNetConfig,
		ContainerResourceConfig:    specResConfig,
		ContainerHealthCheckConfig: specHCheckConfig,
	}
	return sg, nil
}

// convertMounts separates host binds and managed volumes into Podman's corresponding storage
// configuration fields.
func (*PodmanRuntime) convertMounts(
	ctx context.Context,
	binds []string,
	volumes []string,
) ([]specs.Mount, []*specgen.NamedVolume, error) {
	if len(binds) == 0 && len(volumes) == 0 {
		return nil, nil, nil
	}
	mntSpec := make([]specs.Mount, 0, len(binds))
	volumeSpec := make([]*specgen.NamedVolume, 0, len(volumes))
	for _, mnt := range binds {
		bind, err := types.NewBindFromString(mnt)
		if err != nil {
			return nil, nil, err
		}

		mntSpec = append(mntSpec, specs.Mount{
			Destination: bind.Dst(),
			Type:        "bind",
			Source:      bind.Src(),
		})

		// when options are provided in the bind mount spec
		if bind.Mode() != "" {
			mntSpec[len(mntSpec)-1].Options = strings.Split(bind.Mode(), ",")
		}
	}

	for _, vol := range volumes {
		v, err := types.NewVolumeFromString(vol)
		if err != nil {
			return nil, nil, err
		}

		opts := types.ParseVolumeOptions(v.Options())
		if len(opts.Unknown) > 0 {
			return nil, nil, fmt.Errorf("unsupported volume option(s) %q in %q", opts.Unknown, vol)
		}

		namedVolume := &specgen.NamedVolume{
			Name:        v.Src(),
			Dest:        v.Dst(),
			IsAnonymous: v.Src() == "",
		}
		if opts.ReadOnly {
			namedVolume.Options = append(namedVolume.Options, "ro")
		}
		if opts.NoCopy {
			namedVolume.Options = append(namedVolume.Options, "nocopy")
		}
		volumeSpec = append(volumeSpec, namedVolume)
	}

	log.FromContext(ctx).Debugf(
		"convertMounts method received mounts %v (volumes %v) and produced %+v as a result",
		binds,
		volumes,
		struct {
			Mounts  []specs.Mount
			Volumes []*specgen.NamedVolume
		}{
			Mounts:  mntSpec,
			Volumes: volumeSpec,
		},
	)
	return mntSpec, volumeSpec, nil
}

func convertTmpfsMounts(tmpfs map[string]string) []specs.Mount {
	mounts := make([]specs.Mount, 0, len(tmpfs))

	for dst, options := range tmpfs {
		mount := specs.Mount{
			Destination: dst,
			Type:        "tmpfs",
			Source:      "tmpfs",
		}
		if options != "" {
			mount.Options = strings.Split(options, ",")
		}
		mounts = append(mounts, mount)
	}

	return mounts
}

func applySecurityOpts(
	opts []string,
	securityConfig *specgen.ContainerSecurityConfig,
) error {
	for _, opt := range opts {
		key, val, ok := strings.Cut(opt, "=")
		if !ok {
			key = opt
		}

		switch key {
		case "label":
			securityConfig.SelinuxOpts = append(securityConfig.SelinuxOpts, val)
		case "apparmor":
			securityConfig.ApparmorProfile = val
		case "seccomp":
			securityConfig.SeccompProfilePath = val
		case "no-new-privileges":
			noNewPrivileges := val == "" || val == "true"
			securityConfig.NoNewPrivileges = &noNewPrivileges
		default:
			return fmt.Errorf("unsupported podman security option %q", opt)
		}
	}

	return nil
}

// produceGenericContainerList takes a list of containers in a podman entities.ListContainer format
// and transforms it into a GenericContainer type.
func (r *PodmanRuntime) produceGenericContainerList(ctx context.Context,
	cList []entities.ListContainer,
) ([]runtime.GenericContainer, error) {
	genericList := make([]runtime.GenericContainer, len(cList))
	for i, v := range cList {
		netSettings, netMode, err := r.extractNetworkInfo(ctx, v.ID)
		if err != nil {
			return nil, err
		}
		genericList[i] = runtime.GenericContainer{
			Names:           v.Names,
			ID:              v.ID,
			ShortID:         v.ID[:12],
			Image:           v.Image,
			State:           v.State,
			Status:          v.Status,
			Labels:          v.Labels,
			Pid:             v.Pid,
			NetworkMode:     netMode,
			NetworkSettings: netSettings,
			Ports:           []*types.GenericPortBinding{},
		}

		// Extract network name from labels
		if netName, ok := v.Labels["clab-net-mgmt"]; ok && netName != "" {
			genericList[i].NetworkName = netName
		} else {
			genericList[i].NetworkName = "unknown"
		}

		// convert the exposed ports the GenericPorts and add them to the GenericContainer
		for _, p := range cList[i].Ports {
			genericList[i].Ports = append(genericList[i].Ports,
				netTypesPortMappingToGenericPortBinding(p)...)
		}

		genericList[i].SetRuntime(r)
	}
	log.FromContext(ctx).Debugf("Method produceGenericContainerList returns %+v", genericList)
	return genericList, nil
}

func netTypesPortMappingToGenericPortBinding(pm netTypes.PortMapping) []*types.GenericPortBinding {
	// convert netTypes.PortMapping to types.GenericPort
	// resolving the ranges into single port entries
	result := make([]*types.GenericPortBinding, pm.Range)
	for offset := uint16(0); offset < pm.Range; offset++ {
		result[offset] = &types.GenericPortBinding{
			HostIP:        pm.HostIP,
			HostPort:      int(pm.HostPort),
			ContainerPort: int(pm.ContainerPort),
			Protocol:      pm.Protocol,
		}
	}

	return result
}

// extractNetworkInfo returns the mgmt IPs and the network mode of a container.
func (*PodmanRuntime) extractNetworkInfo(
	ctx context.Context,
	cID string,
) (runtime.GenericMgmtIPs, string, error) {
	inspectRes, err := containers.Inspect(ctx, cID, &containers.InspectOptions{})
	if err != nil || inspectRes == nil {
		log.FromContext(ctx).Debugf("Couldn't inspect container %q, %v", cID, err)
		return runtime.GenericMgmtIPs{}, "", nil
	}

	var netMode string
	if inspectRes.HostConfig != nil {
		netMode = inspectRes.HostConfig.NetworkMode
	}

	return mgmtIPsFromInspect(ctx, cID, inspectRes), netMode, nil
}

// mgmtIPsFromInspect extracts the mgmt IPs of a container from its inspect data. The mgmt
// network name is taken from a container's label.
func mgmtIPsFromInspect(
	ctx context.Context,
	cID string,
	inspectRes *define.InspectContainerData,
) runtime.GenericMgmtIPs {
	if inspectRes.Config == nil || inspectRes.NetworkSettings == nil {
		return runtime.GenericMgmtIPs{}
	}

	netName, ok := inspectRes.Config.Labels["clab-net-mgmt"]
	if !ok || netName == "" {
		log.FromContext(ctx).Debugf("Couldn't extract mgmt net data for container %q", cID)
		return runtime.GenericMgmtIPs{}
	}

	mgmtData, ok := inspectRes.NetworkSettings.Networks[netName]
	if !ok || mgmtData == nil {
		log.FromContext(ctx).Debugf(
			"Couldn't extract mgmt IPs for container %q and net %q",
			cID,
			netName,
		)

		return runtime.GenericMgmtIPs{}
	}

	log.FromContext(ctx).Debugf(
		"extractNetworkInfo was called and we got a struct %T %+v",
		mgmtData,
		mgmtData,
	)

	return runtime.GenericMgmtIPs{
		IPv4addr: mgmtData.IPAddress,
		IPv4pLen: mgmtData.IPPrefixLen,
		IPv6addr: mgmtData.GlobalIPv6Address,
		IPv6pLen: mgmtData.GlobalIPv6PrefixLen,
		IPv4Gw:   mgmtData.Gateway,
	}
}

func (r *PodmanRuntime) disableTXOffload(ctx context.Context) error {
	// TX checksum disabling will be done here since the mgmt bridge
	// may not exist in netlink before a container is attached to it
	brName := r.mgmt.Bridge
	log.FromContext(ctx).Debugf("Got a bridge name %q", brName)
	// Disable checksum calculation hw offload
	err := utils.EthtoolTXOff(brName)
	if err != nil {
		log.FromContext(ctx).Warnf(
			"failed to disable TX checksum offload for interface %q: %v",
			brName,
			err,
		)
		return nil
	}
	log.FromContext(ctx).Debugf(
		"Successfully disabled Tx checksum offload for interface %q",
		brName,
	)
	return nil
}

// netOpts is an accessory function that returns a network.CreateOptions struct
// filled with all parameters for CreateNet function.
func (r *PodmanRuntime) netOpts(ctx context.Context) (netTypes.Network, error) {
	var (
		name        = r.mgmt.Network
		intName     = r.mgmt.Bridge
		driver      = "bridge"
		internal    = false
		ipv6        = false
		dnsEnabled  = false
		options     = map[string]string{}
		labels      = map[string]string{"containerlab": ""}
		err         error
		ipamOptions = map[string]string{}
		v4subnet    = netTypes.Subnet{}
		v6subnet    = netTypes.Subnet{}
		subnets     = make([]netTypes.Subnet, 0)
	)
	// parse mgmt subnets
	// check if v4 is defined
	if r.mgmt.IPv4Subnet != "" && r.mgmt.IPv4Subnet != "auto" {
		v4subnet.Subnet, err = netTypes.ParseCIDR(r.mgmt.IPv4Subnet)
		if err != nil {
			return netTypes.Network{}, err
		}
		if err := setPodmanLeaseRange(&v4subnet, r.mgmt.IPv4Range); err != nil {
			return netTypes.Network{}, err
		}
		// add a custom gw address if specified
		if r.mgmt.IPv4Gw != "" && r.mgmt.IPv4Gw != "0.0.0.0" {
			v4subnet.Gateway = net.ParseIP(r.mgmt.IPv4Gw)
		}
		subnets = append(subnets, v4subnet)
		log.FromContext(ctx).Debugf(
			"Added v4 subnet info to the net definion: \n%v, \n%v\n",
			subnets,
			v4subnet,
		)
	}
	// check if v6 is defined
	if r.mgmt.IPv6Subnet != "" && r.mgmt.IPv6Subnet != "auto" {
		v6subnet.Subnet, err = netTypes.ParseCIDR(r.mgmt.IPv6Subnet)
		if err != nil {
			return netTypes.Network{}, err
		}
		if err := setPodmanLeaseRange(&v6subnet, r.mgmt.IPv6Range); err != nil {
			return netTypes.Network{}, err
		}
		ipv6 = true
		// add a custom gw address if specified
		if r.mgmt.IPv6Gw != "" && r.mgmt.IPv6Gw != "::" {
			v6subnet.Gateway = net.ParseIP(r.mgmt.IPv6Gw)
		}
		subnets = append(subnets, v6subnet)
		log.FromContext(ctx).Debugf(
			"Added v6 subnet info to the net definion: \n%v, \n%v\n",
			subnets,
			v6subnet,
		)
	}

	// add custom mtu if defined
	if r.mgmt.MTU != 0 {
		options["mtu"] = strconv.Itoa(r.mgmt.MTU)
	}

	// Merge in bridge network driver options from topology file
	for k, v := range r.mgmt.DriverOpts {
		log.FromContext(ctx).Debugf("Adding bridge network driver option %s=%s", k, v)
		options[k] = v
	}

	// compile the resulting struct
	toReturn := netTypes.Network{
		DNSEnabled:       dnsEnabled,
		Driver:           driver,
		Internal:         internal,
		Labels:           labels,
		Subnets:          subnets,
		IPv6Enabled:      ipv6,
		Options:          options,
		Name:             name,
		IPAMOptions:      ipamOptions,
		NetworkInterface: intName,
	}
	return toReturn, nil
}

func setPodmanLeaseRange(subnet *netTypes.Subnet, value string) error {
	if value == "" {
		return nil
	}
	_, pool, err := net.ParseCIDR(value)
	if err != nil {
		return fmt.Errorf("invalid Podman IP range %q: %w", value, err)
	}
	start, err := netUtil.FirstIPInSubnet(pool)
	if err != nil {
		return err
	}
	end, err := netUtil.LastIPInSubnet(pool)
	if err != nil {
		return err
	}
	if !subnet.Subnet.Contains(start) || !subnet.Subnet.Contains(end) {
		return fmt.Errorf("Podman IP range %q is outside subnet %s", value, subnet.Subnet.String())
	}
	subnet.LeaseRange = &netTypes.LeaseRange{StartIP: start, EndIP: end}
	return nil
}

func podmanLeaseRangePrefix(lease *netTypes.LeaseRange) (string, error) {
	if lease == nil {
		return "", nil
	}
	start, startOK := netip.AddrFromSlice(lease.StartIP)
	end, endOK := netip.AddrFromSlice(lease.EndIP)
	if !startOK || !endOK {
		return "", fmt.Errorf("Podman lease range requires valid start and end addresses")
	}
	start, end = start.Unmap(), end.Unmap()
	if start.Is4() != end.Is4() {
		return "", fmt.Errorf("Podman lease range uses different address families")
	}
	for bits := 0; bits <= start.BitLen(); bits++ {
		prefix := netip.PrefixFrom(start, bits).Masked()
		network := &net.IPNet{
			IP:   net.IP(prefix.Addr().AsSlice()),
			Mask: net.CIDRMask(prefix.Bits(), prefix.Addr().BitLen()),
		}
		first, err := netUtil.FirstIPInSubnet(network)
		if err != nil {
			return "", err
		}
		last, err := netUtil.LastIPInSubnet(network)
		if err != nil {
			return "", err
		}
		if first.Equal(lease.StartIP) && last.Equal(lease.EndIP) {
			return prefix.String(), nil
		}
	}
	return "", fmt.Errorf(
		"Podman lease range %s-%s cannot be represented as a CIDR",
		lease.StartIP,
		lease.EndIP,
	)
}

func (*PodmanRuntime) buildFilterString(
	ctx context.Context,
	gFilters []*types.GenericFilter,
) map[string][]string {
	filters := map[string][]string{}
	for _, gF := range gFilters {
		filterType := gF.FilterType
		filterStr := ""
		if gF.Operator == "exists" {
			filterStr = gF.Field + "="
		} else if filterType == "name" {
			filterStr = fmt.Sprintf(
				"^%s$",
				gF.Match,
			) // this regexp ensure we have an exact match for name
		} else if gF.Operator != "=" {
			log.FromContext(ctx).Warnf("received a filter with unsupported match type: %+v", gF)
			continue
		} else {
			filterStr = gF.Field + "=" + gF.Match
		}
		log.FromContext(ctx).Debugf("produced a filterStr %q from inputs %+v", filterStr, gF)
		_, ok := filters[filterType]
		if !ok {
			filters[filterType] = []string{}
		}
		filters[filterType] = append(filters[filterType], filterStr)
	}
	log.FromContext(ctx).Debugf(
		"Method buildFilterString was called with inputs %+v\n and results %+v",
		gFilters,
		filters,
	)
	return filters
}

// postStartActions performs misc. tasks that are needed after the container starts.
func (r *PodmanRuntime) postStartActions(
	ctx context.Context,
	cID string,
	cfg *types.NodeConfig,
) error {
	// skip if hostnetwork or none
	if cfg.NetworkMode == "host" || cfg.NetworkMode == "none" {
		return nil
	}
	var err error

	// And setup netns alias. Not really needed with podman
	// But currently (Oct 2021) clab depends on the specific naming scheme of veth aliases.
	nspath, err := r.GetNSPath(ctx, cID)
	if err != nil {
		return err
	}
	err = utils.LinkContainerNS(nspath, cfg.LongName)
	if err != nil {
		return err
	}
	// TX checksum disabling will be done here since the mgmt bridge
	// may not exist in netlink before a container is attached to it
	err = r.disableTXOffload(ctx)
	return err
}

func (r *PodmanRuntime) GetCooCBindMounts() types.Binds {
	return types.Binds{
		types.NewBind("/var/lib/containers", "/var/lib/containers", "Z,rshared"),
		types.NewBind("/run/containers/storage", "/run/containers/storage", "Z,rshared"),
		types.NewBind("/run/netns", "/run/netns", "Z,rshared"),
	}
}
