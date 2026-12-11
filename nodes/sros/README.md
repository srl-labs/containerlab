# SR OS Node Implementation for Containerlab

This directory contains the implementation of two kinds that deploy Nokia SR OS containers:

- **`nokia_srsim`**: SR-SIM, the SR OS simulator. Covered by the [SR-SIM](#sr-sim) section.
- **`nokia_cvsr`**: the cVSR, the VSR-I (integrated) platform as a single container. Covered by the [cVSR](#cvsr-nokia_cvsr) section.

Both kinds share the node lifecycle in `sros.go`, the SR OS configuration handling, and the credentials. A cVSR node is an `*sros` with `cvsrPlatform`, so most of the code paths below apply to both.

## Overview

The `nokia_srsim` kind handles these SR OS platform families:

- **SR routers** (sr-, vsr- series) - Traditional service routers and virtual service routers
- **IXR routers** (ixr- series) - IP/MPLS routers for datacenter interconnect and edge applications
- **SAR routers** (sar- series, including sar-hm variants) - Service Aggregation Routers

The `nokia_cvsr` kind runs the VSR-I platform only.

## Key Components

Shared by both kinds:

- **`sros.go`**: Node lifecycle (Init, PreDeploy, Deploy, PostDeploy, Delete), distributed fabric deployment, TLS bootstrap and config save
- **`config.go`**: Startup config generation, template data, version helpers, admin credentials
- **`template.go`**: Embedded templates, `srosTemplateData`, and template selection
- **`variant.go`**: Config variant (mode, family, secure gRPC) and snippet selection; node type helpers
- **`configs_embed.go`**: Embedded config snippets under `configs/`
- **`version.go`**: SR OS version detection from image labels, image layers, or the running container
- **`platform.go`**: Per-kind values (`srosPlatform`): image title, ready timeout, fallback version, and the `cvsr` flag

SR-SIM only:

- **`component.go`**: Component model, slot checks, and environment precedence
- **`component_config.go`**: Generated card, SFM, XIOM, and MDA configuration, including integrated defaults
- **`chassis_info.go`**: Parses `chassis_info.json` and returns advisory compatibility warnings

cVSR only:

- **`cvsr.go`**: Init and validation, cpu-set and lab checks, and writes `values.cfg` and the license
- **`cvsr_netns.go`**: Namespace holder and native cVSR startup after local link attachment
- **`vsr_values.go`**: Builds the `values.cfg` JSON the cVSR entrypoint reads, validates the MDA list, and maps ports to `ethN` interfaces
- **`cvsr_host.go`**: Host checks: kernel modules, cpu-set placement on the host, hyper-threading, and macvlan MTU

---

## SR-SIM

### Chassis info and component checks

During PreDeploy, `createSROSFiles` reads `/opt/nokia/chassis_info.json` from the node image and writes it to `n.Cfg.LabDir/chassis_info.json`, prefixed with the license header. Failure to read the file is logged and does not stop deployment.

The same file is then compared with the effective component configuration. Aliases such as `SAR-Mx` to `SAR-Hx` are followed. Unsupported slots, CPM/IOM types, SFM, XIOM, direct MDAs, and fixed-hardware mismatches produce warnings only. MDAs nested under an XIOM are not checked, because the file does not say which MDA types a given XIOM accepts.

### Environment precedence

Node `env` overrides per-component `env`, which overrides `type`, `xiom`, `mda`, and `sfm`. When a node environment variable replaces a different component value, containerlab logs that the component value will not be used and names the variable. `NOKIA_SROS_SLOT` still comes from each component in a distributed node, because one node-level slot cannot identify every card.

### Node Type Detection

`variant.go` matches `type` case-insensitively with package-level regular expressions:

```go
sarRegexp   = regexp.MustCompile(`(?i)\bsar-`)
sarHmRegexp = regexp.MustCompile(`(?i)\b(sar-hm|sar-hmc)\b`)
ixrRegexp   = regexp.MustCompile(`(?i)\bixr-`)
```

`resolveConfigVariant` turns the node into a `ConfigVariant` (mode, family `sr`/`ixr`/`sar`, secure gRPC, forced classic). Everything else selects templates and snippets from that variant.

### Configuration Modes

The `config-mode` kind-specific key selects the mode:

```yaml
config-mode: model-driven  # default
config-mode: classic
config-mode: mixed         # rendered with the classic template
```

SAR-Hm nodes only support classic mode. `resolveConfigVariant` sets `ForceClassic`, and `prepareConfigTemplateData` logs a warning and overrides the mode.

### Version Detection

`createSROSConfigFiles` calls `srosVersionFromImage` before rendering:

1. If the image has `org.opencontainers.image.vendor=Nokia`, `org.opencontainers.image.title` equal to the platform's image title (`srsim` for SR-SIM, `vsr` for cVSR) and `org.opencontainers.image.version`, that label is parsed.
2. Otherwise `/etc/sros-version` is read from the image graph driver (`UpperDir`, then `MergedDir`).
3. If both fail, the platform's fallback version is used: `srosDefaultVersion` (25.7.R1) for SR-SIM, `cvsrDefaultVersion` (26.10.R1) for cVSR.

`parseVersionString` uses `v?(\d+)\.(\d+)\.([A-Za-z0-9]+)` and returns `0.0.0` when nothing matches. Development images such as `0.0.0-I8646` parse as `0.0.0`, which is treated as the latest release. PostDeploy replaces the version with the running container's `/etc/sros-version`.

## Startup Configuration

```
createSROSConfigFiles()
  ├─ srosVersionFromImage()
  └─ buildStartupConfig()
       ├─ full startup-config: read file, substitute env/template vars, use as-is
       └─ otherwise:
            ├─ addDefaultConfig()
            │    ├─ prepareConfigTemplateData()   variant → snippets, version flags, credentials
            │    ├─ selectConfigTemplate()        variant + version → template
            │    └─ execute template              append to startupCliCfg
            └─ addPartialConfig()                 append *.partial* file (CPM only)
  → GenerateConfig(<labdir>/<slot>/config/cf3/config.cfg)
```

A startup config is "full" when it is set and its name does not contain `.partial`. Full configs skip generated config, component config, and the PostDeploy save. The cVSR uses the same flow for `cf3/config.cfg`.

### Templates

| Mode | Family | Version | Template |
|------|--------|---------|----------|
| Model-driven | any | SR OS <= 26.3 | `configs/sros_config_le_26_3.go.tpl` |
| Model-driven | any | SR OS 26.7, later, or `0.0.0` | `configs/sros_config.go.tpl` |
| Classic / mixed | SR | any | `configs/sros_config_classic.go.tpl` |
| Classic / mixed | IXR | any | `configs/ixr/ixr_config_classic.go.tpl` |
| Classic / mixed | SAR | any | `configs/sar/sar_config_classic.go.tpl` |

The two model-driven files share the same body. The <= 26.3 file adds the CCM8 cipher and the obsolete gRPC MD-CLI lines. A change to the shared user, banner, or SSH block has to be made in both files.

Version-dependent content:

- **`tls-aes128-ccm8-sha256`**: rendered only for SR OS <= 26.3 when `certificate.issue` is true. SR OS 26.7 rejects it as obsolete, which fails the whole startup config. Model-driven gets it from the le-26.3 template; classic templates use the `srosLe26_3` template function.
- **gRPC MD-CLI** (`system grpc md-cli` and `md-cli-session permit`): rendered only when `SrosLe25_10` is true (SR OS <= 25.10; obsolete in 26.3).

Templates are parsed with `srosTemplateFuncs`, which adds `srosLe26_3` to `clabutils.CreateFuncs()`.

### Snippets

Model-driven templates include flat MD-CLI snippets from `configs/`, chosen by `getFullSnippetSet`:

- `10_snmpv2.cfg`, `11_logging.cfg`, `13_netconf.cfg`, `15_ssh.cfg`: shared by all families
- `12_grpc.cfg` / `12_grpc_insecure.cfg`: secure or insecure gRPC, with `ixr/` and `sar/` variants
- `14_system.cfg`: system and AAA profiles, with `ixr/` and `sar/` variants

### Admin Credentials

The admin user and password come from `credentials` (default `admin` / `NokiaSros1!`), already filled by topology loading. They are CLI-quoted by `cliQuoted` and rendered by every template, including model-driven console, gRPC, and NETCONF access. PostDeploy SSH and NETCONF use the same credentials.

### Component configuration

`generateComponentConfig` runs for integrated nodes and for the CPM of a distributed node, unless the user supplied a full startup config, selected classic mode, or set `gen-component-config: false`.

Known integrated types (`sr-1`, `sr-1s`, `ixr-r6`, and the `ixr-e*` pizza boxes) get built-in card and MDA lines. One `components` entry is accepted, with the slot omitted or set to `A`. `ixr-r6` also accepts `B`, and two entries (`A` and `B`) deploy a dual-CPIOM node. A component `type` sets `NOKIA_SROS_CARD` and skips generated card and MDA lines.

Distributed line cards produce one line per card, SFM, XIOM, and direct MDA. The values are the effective ones after environment precedence, so `NOKIA_SROS_MDA_*` and `NOKIA_SROS_XIOM_*` change the generated lines.

```
/configure card 1 card-type xcm-2s admin-state enable
/configure card 1 xiom x1 xiom-type iom-s-3.0t admin-state enable
/configure card 1 xiom x1 mda 1 mda-type ms18-100gb-qsfp28 admin-state enable
```

### PostDeploy

On the active CPM, once NETCONF (TCP 830) is reachable:

1. If `certificate.issue` is true, `tlsCertBootstrap` imports the node key and certificate written to `config/cf3` and enables the `clab-grpc-certs` cert-profile.
2. Unless a full startup config was used, `saveConfigWithAddr` saves the running config (NETCONF in model-driven mode, SSH in classic mode).

If the boot log reports `Configuration load failed - using default configuration`, the startup config was rejected and postdeploy actions are skipped. The factory `admin`/`admin` login is then active instead of the configured credentials.

---

## cVSR (nokia_cvsr)

The cVSR differs from SR-SIM in how the hardware is described. The container reads `/nokia/config/values.cfg` at boot instead of the `NOKIA_SROS_*` variables, the data interfaces are plain `ethN` interfaces, and the card is a single `iom-v` with up to four MDAs. The user-facing behavior is documented in [`docs/manual/kinds/nokia_cvsr.md`](../../docs/manual/kinds/nokia_cvsr.md).

### Platform and Init

`cvsrPlatform` sets the image title `vsr`, a 3 minute ready timeout, `LinkApplyModeRecreate`, the `cvsr` flag, and `preferIPv4Mgmt`. `initCVSR` then:

- sets a 24 GB default memory and `NodeType` `vsr-i`, and preserves the image entrypoint;
- disables the certificate issue by default and maps the SR OS sysctls;
- sets a default healthcheck that runs `/opt/nokia/liveness_probe` every 10 seconds, with a start period equal to the ready timeout. A healthcheck set in the topology is kept.

`validateCVSRConfig` rejects SR-SIM-only settings before any file is written: classic or mixed config modes, an SFM, more than one component, component fields other than `mda`, `NOKIA_SROS_*` variables, a malformed `VSR_BASE_MAC`, an invalid `VSR_DEPLOYMENT_MODEL`, and a malformed `VSR_SECRET`.

### Management address

The cVSR reads its management address from `values.cfg` at boot, so the address has to be known before the container starts. `checkCVSRMgmtAddress` fails when the node has none. The containerlab IPAM provider fills it in before `PreDeploy`, so `mgmt-ipv4` is optional. The runtime IPAM provider, and Docker's default `bridge` network, leave it empty, and the check then fails with an error that names both options.

### CPU checks

`checkCVSRCPUSet` requires between 2 and 62 CPUs. `cvsrCPUTuning` applies the entrypoint rules to `VSR_CONTROL_CORES` and `VSR_DISPATCHER_CORES`: controlCores must be below the core count of the cpu-set, which is halved when the host has hyper-threading, and dispatcherCores must be 0 or 1. Init checks these rules without the host's hyper-threading state, and `checkCVSRHost` repeats them with the real value at deploy.

`CheckLabConditions` runs before any node of the lab is created. It rejects overlapping cpu-sets between cVSR nodes of the same lab. It does not check other labs or other kinds that pin CPUs.

### Host checks

`checkCVSRHost` runs in `CheckDeploymentConditions` and warns only. It covers:

- control cores against the host's hyper-threading;
- the cpu-set against the host's sysfs: CPUs that are not online, a cpu-set that spans NUMA nodes, and hyper-thread siblings that are split. These are read from `/sys/devices/system`, and a missing file is skipped;
- a deployment model other than `route-reflector`;
- a macvlan endpoint whose link MTU is below 9000.

`warnCVSRLab` warns once per lab, from the first cVSR node, when the `vrf` or `cpuid` kernel module is not loaded (`clabutils.IsKernelModuleLoaded`).

### values.cfg, license and BOF

`writeVSRValues` runs after local link attachment, before the cVSR container is created. It builds `values.cfg` first (step 3), so a rejected value leaves `cf3` untouched:

1. Removes `cf3/bof.cfg`. The entrypoint writes it only when it is missing, and the BOF is generated from `values.cfg` on every deploy.
2. Copies the license to `cf3/license.txt` on every deploy. The entrypoint only copies a license when cf3 has none, so a renewed license would otherwise never reach the node.
3. Builds `values.cfg` with `vsrValuesParams` and `buildVSRValues`. It holds the hostname, the `eth0` management interface with the IPv4 address and prefix (and the IPv6 address when set), the default route through the management gateway, DNS, the base MAC and emulated secret (derived per node by `vsrDeriveIdentity`, or set with the `VSR_*` variables), the deployment model, the MDA list, `worker.resources.cpu` set to the cpu-set size, and `system.cpus` when the control or dispatcher cores are set.
4. Writes `values.cfg` into the lab directory and bind-mounts it read-only.

`buildVSRValues` always writes the `network` key, even with no data links. Without it the entrypoint switches to DPDK mode, which does not work with veth interfaces.

### Interfaces and MDAs

`vsrValidMDAs` lists the MDA types the image accepts. `checkVSRMDAs` allows four slots and one of each ISA type. `vsrPortToIndex` maps a port `1/<mda>/<port>` to `ethN`: the ports of the m20-v MDAs are numbered in order across the slots. `vsrDataInterfaces` requires the linked interfaces to be contiguous from `eth1`.

`cvsrComponentConfig` writes the card and MDA lines of the generated configuration. An `isa-ms-v` MDA is left unprovisioned.

### Readiness

`Ready` uses `/opt/nokia/startup_probe` instead of the SR-SIM CPM and IOM checks. The namespace holder owns management and the local dataplane links. Containerlab starts the cVSR with the stock entrypoint after those interfaces exist; neither peer carrier nor a shell wrapper is needed.

### Image check and Podman

`verifyImage` compares the image title with the kind. The cVSR `vsr` title is rejected for SR-SIM and the other way round. The check is skipped when the runtime does not implement `InspectImage`. Podman does not implement it yet, so Podman skips the check and reads the version from the fallback.

---

## Testing

```bash
go test ./nodes/sros/ -count=1
```

`admin_credentials_test.go` renders the templates and checks credentials and the version-dependent lines. `cvsr_test.go` and `vsr_values_test.go` cover the cVSR validation, cpu-set and host checks, and `values.cfg` output. Integration suites for SR-SIM live in `tests/13-srsim/`. The cVSR has no integration suite yet.

## Troubleshooting

- **Wrong template**: run `clab deploy --debug` and look for `Prepare SR OS config template`, which logs the template name, mode, node type, secure gRPC, and version.
- **Startup config rejected**: run `docker logs <node> 2>&1 | grep -E "MGMT_CORE|Configuration load failed"`. Errors such as obsolete enumeration values usually mean a version-dependent line was rendered for the wrong release.
- **Generated config**: see `<labdir>/<node>/<slot>/config/cf3/config.cfg`.
- **cVSR does not boot**: check `<labdir>/<node>/config/cf3/bootlog.txt` and the container logs. `Could not find a license matching version` means the license is for another release. `values.cfg` is in `<labdir>/<node>/values.cfg`.
